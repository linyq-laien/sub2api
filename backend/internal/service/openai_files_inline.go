package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// OpenAIFileInputsUnsupportedReason 标记「账号上游无法理解文件输入」的本地能力不匹配：
// 请求不会发往上游，也不计入上游失败，换号重试，全部账号都不支持时返回 400。
const OpenAIFileInputsUnsupportedReason GatewayFailureReason = "openai_file_inputs_unsupported"

// SetOpenAIFileService 接入 Files API；nil 表示未启用，带 file_id 的请求会被拒绝。
func (s *OpenAIGatewayService) SetOpenAIFileService(files *OpenAIFileService) {
	s.openAIFiles = files
}

// OpenAIFiles 返回 Files API 服务（可能为 nil）。
func (s *OpenAIGatewayService) OpenAIFiles() *OpenAIFileService {
	if s == nil {
		return nil
	}
	return s.openAIFiles
}

// InlineOpenAIFileReferences 把请求体中属于 userID 的 file_id 内联为 data URL。
// 没有 file_id 引用时原样返回同一个切片，不做任何重新编码。
func (s *OpenAIGatewayService) InlineOpenAIFileReferences(ctx context.Context, userID int64, body []byte) ([]byte, error) {
	return s.OpenAIFiles().InlineFileReferences(ctx, userID, body)
}

type openAIFilePartKind int

const (
	openAIFilePartResponsesFile openAIFilePartKind = iota
	openAIFilePartResponsesImage
	openAIFilePartChatFile
)

type openAIFileRef struct {
	path   string
	raw    string
	kind   openAIFilePartKind
	fileID string
}

// InlineFileReferences 处理两种形状：
//   - Responses：input[].content[]（以及 function_call_output 的 output[]）里的
//     input_file / input_image 的 file_id；
//   - Chat Completions：messages[].content[] 里 {"type":"file","file":{"file_id"}}。
//
// 未知、过期或不属于 userID 的 file_id 返回 400，且发生在任何上游调用之前。
func (s *OpenAIFileService) InlineFileReferences(ctx context.Context, userID int64, body []byte) ([]byte, error) {
	if !bytes.Contains(body, []byte("file_id")) {
		return body, nil
	}
	refs := collectOpenAIFileRefs(body)
	if len(refs) == 0 {
		return body, nil
	}
	if !s.Enabled() {
		return nil, openAIFileInvalidRequest("file_id references are not supported: the Files API is disabled")
	}
	files := make(map[string]*OpenAIFile, len(refs))
	for _, ref := range refs {
		if _, ok := files[ref.fileID]; ok {
			continue
		}
		file, err := s.GetContent(ctx, userID, ref.fileID)
		if err != nil {
			var fileErr *OpenAIFileError
			if errors.As(err, &fileErr) && fileErr.Status == http.StatusNotFound {
				return nil, openAIFileInvalidRequest("%s", fileErr.Message)
			}
			return nil, err
		}
		files[ref.fileID] = file
	}
	out := body
	for _, ref := range refs {
		file := files[ref.fileID]
		part, err := inlineOpenAIFilePart(ref, file)
		if err != nil {
			return nil, err
		}
		out, err = sjson.SetRawBytes(out, ref.path, []byte(part))
		if err != nil {
			return nil, fmt.Errorf("inline file %s: %w", ref.fileID, err)
		}
	}
	return out, nil
}

func inlineOpenAIFilePart(ref openAIFileRef, file *OpenAIFile) (string, error) {
	part := ref.raw
	var err error
	switch ref.kind {
	case openAIFilePartResponsesFile:
		if part, err = sjson.Delete(part, "file_id"); err != nil {
			return "", err
		}
		if !gjson.Get(part, "filename").Exists() {
			if part, err = sjson.Set(part, "filename", file.Filename); err != nil {
				return "", err
			}
		}
		return sjson.Set(part, "file_data", openAIFileDataURL(file))
	case openAIFilePartResponsesImage:
		if !strings.HasPrefix(strings.ToLower(file.ContentType), "image/") {
			return "", openAIFileInvalidRequest("File %s is not an image and cannot be used as input_image", file.ID)
		}
		if part, err = sjson.Delete(part, "file_id"); err != nil {
			return "", err
		}
		return sjson.Set(part, "image_url", openAIFileDataURL(file))
	default:
		if part, err = sjson.Delete(part, "file.file_id"); err != nil {
			return "", err
		}
		if !gjson.Get(part, "file.filename").Exists() {
			if part, err = sjson.Set(part, "file.filename", file.Filename); err != nil {
				return "", err
			}
		}
		return sjson.Set(part, "file.file_data", openAIFileDataURL(file))
	}
}

func openAIFileDataURL(file *OpenAIFile) string {
	mediaType := file.ContentType
	if mediaType == "" {
		mediaType = openAIFileDefaultMime
	}
	var sb strings.Builder
	sb.Grow(len("data:;base64,") + len(mediaType) + base64.StdEncoding.EncodedLen(len(file.Data)))
	_, _ = sb.WriteString("data:")
	_, _ = sb.WriteString(mediaType)
	_, _ = sb.WriteString(";base64,")
	_, _ = sb.WriteString(base64.StdEncoding.EncodeToString(file.Data))
	return sb.String()
}

// walkOpenAIContentParts 对请求里所有内容 part 调用 fn(path, part)。
func walkOpenAIContentParts(body []byte, fn func(path string, part gjson.Result)) {
	if input := gjson.GetBytes(body, "input"); input.IsArray() {
		input.ForEach(func(idx, item gjson.Result) bool {
			itemPath := "input." + strconv.Itoa(int(idx.Int()))
			if !item.IsObject() {
				return true
			}
			// 兼容把 part 直接放在 input 数组里的写法。
			fn(itemPath, item)
			for _, key := range [...]string{"content", "output"} {
				if parts := item.Get(key); parts.IsArray() {
					walkOpenAIPartArray(itemPath+"."+key, parts, fn)
				}
			}
			return true
		})
	}
	if messages := gjson.GetBytes(body, "messages"); messages.IsArray() {
		messages.ForEach(func(idx, msg gjson.Result) bool {
			if parts := msg.Get("content"); parts.IsArray() {
				walkOpenAIPartArray("messages."+strconv.Itoa(int(idx.Int()))+".content", parts, fn)
			}
			return true
		})
	}
}

func walkOpenAIPartArray(path string, parts gjson.Result, fn func(path string, part gjson.Result)) {
	parts.ForEach(func(idx, part gjson.Result) bool {
		if part.IsObject() {
			fn(path+"."+strconv.Itoa(int(idx.Int())), part)
		}
		return true
	})
}

func collectOpenAIFileRefs(body []byte) []openAIFileRef {
	var refs []openAIFileRef
	walkOpenAIContentParts(body, func(path string, part gjson.Result) {
		var kind openAIFilePartKind
		var fileID string
		switch part.Get("type").String() {
		case "input_file":
			kind, fileID = openAIFilePartResponsesFile, part.Get("file_id").String()
		case "input_image":
			kind, fileID = openAIFilePartResponsesImage, part.Get("file_id").String()
		case "file":
			kind, fileID = openAIFilePartChatFile, part.Get("file.file_id").String()
		}
		if fileID = strings.TrimSpace(fileID); fileID != "" {
			refs = append(refs, openAIFileRef{path: path, raw: part.Raw, kind: kind, fileID: fileID})
		}
	})
	return refs
}

// RequestHasOpenAIFileInputs 报告请求是否携带文件输入（Responses input_file 或
// Chat Completions file part，无论来自 file_id、file_data 还是 file_url）。
// input_image 不算：图片是各上游普遍支持的输入。
func RequestHasOpenAIFileInputs(body []byte) bool {
	if !bytes.Contains(body, []byte("input_file")) && !bytes.Contains(body, []byte(`"file"`)) {
		return false
	}
	found := false
	walkOpenAIContentParts(body, func(_ string, part gjson.Result) {
		if found {
			return
		}
		switch part.Get("type").String() {
		case "input_file", "file":
			found = true
		}
	})
	return found
}

// accountSupportsOpenAIFileInputs 判定账号上游是否能理解文件输入：仅限直连 OpenAI
// Responses 的 OpenAI 平台账号（API Key 与 OAuth/Codex）。Chat Completions 上游、
// 国产供应商（含其原生 Responses/Anthropic 端点）与 Grok 都不接收文件。
func accountSupportsOpenAIFileInputs(account *Account) bool {
	if account == nil || account.Platform != PlatformOpenAI {
		return false
	}
	return !shouldForwardOpenAIResponsesViaRawChatCompletions(account)
}

// rejectOpenAIFileInputsForAccount 在转发前检查本次请求的文件输入能否发往 account。
// 返回的 failover 错误让调用方换号；所有账号都不支持时由 handler 映射为 400。
func rejectOpenAIFileInputsForAccount(account *Account, body []byte) error {
	if accountSupportsOpenAIFileInputs(account) || !RequestHasOpenAIFileInputs(body) {
		return nil
	}
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	return &UpstreamFailoverError{
		StatusCode:        http.StatusBadRequest,
		Stage:             GatewayFailureStageRequestCompatibility,
		Scope:             GatewayFailureScopeRequest,
		Reason:            OpenAIFileInputsUnsupportedReason,
		NextAccountAction: NextAccountRetry,
		ClientStatusCode:  http.StatusBadRequest,
		ClientMessage:     fmt.Sprintf("File inputs are not supported for model %s", model),
	}
}

// rejectOpenAIFileInputsOrWriteError 供没有 failover 选号器的直连调用方使用：
// 无 accountRepo 时直接写 400，与工具能力不匹配的处理一致。
func (s *OpenAIGatewayService) rejectOpenAIFileInputsOrWriteError(c *gin.Context, account *Account, body []byte) error {
	err := rejectOpenAIFileInputsForAccount(account, body)
	if err == nil {
		return nil
	}
	if s.accountRepo != nil {
		return err
	}
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) && c != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": failover.ClientMessage}})
	}
	return err
}

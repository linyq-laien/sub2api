package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const (
	// OpenAIFilesDefaultMaxBytes 是 gateway.openai_files.max_file_bytes 未配置时的上限。
	OpenAIFilesDefaultMaxBytes int64 = 32 * 1024 * 1024
	// OpenAIFileMultipartOverheadBytes 是 multipart 边界与表单字段在文件之外的余量。
	OpenAIFileMultipartOverheadBytes int64 = 1 << 20

	openAIFileIDPrefix       = "file-"
	openAIFileMaxFilenameLen = 512
	openAIFileListMaxLimit   = 10000
	// 与官方 expires_after.seconds 的取值范围一致（1 小时 ~ 30 天）。
	openAIFileMinExpiresSeconds = 3600
	openAIFileMaxExpiresSeconds = 30 * 24 * 3600
	openAIFileDefaultMime       = "application/octet-stream"

	OpenAIFileListOrderAsc  = "asc"
	OpenAIFileListOrderDesc = "desc"
)

// openAIFileUploadPurposes 是 POST /v1/files 接受的 purpose（输出类 purpose 不可上传）。
var openAIFileUploadPurposes = map[string]struct{}{
	"assistants": {}, "batch": {}, "fine-tune": {}, "vision": {}, "user_data": {}, "evals": {},
}

// OpenAIFileError 是可直接映射为客户端错误响应的 Files API 错误。
type OpenAIFileError struct {
	Status  int
	Type    string
	Message string
}

func (e *OpenAIFileError) Error() string { return e.Message }

func openAIFileInvalidRequest(format string, args ...any) *OpenAIFileError {
	return &OpenAIFileError{Status: http.StatusBadRequest, Type: "invalid_request_error", Message: fmt.Sprintf(format, args...)}
}

// NewOpenAIFileNotFoundError 对不存在与不属于调用者的文件使用同一个错误，避免成为存在性探针。
func NewOpenAIFileNotFoundError(id string) *OpenAIFileError {
	return &OpenAIFileError{Status: http.StatusNotFound, Type: "invalid_request_error", Message: "No such File object: " + id}
}

// ErrOpenAIFileNotFound 由仓储层返回，表示文件不存在、已过期或不属于该用户。
var ErrOpenAIFileNotFound = errors.New("openai file not found")

// OpenAIFile 是持久化的上传文件。Data 仅在显式请求内容时填充。
type OpenAIFile struct {
	ID          string
	UserID      int64
	APIKeyID    int64
	GroupID     *int64
	Filename    string
	Purpose     string
	Bytes       int64
	ContentType string
	Data        []byte
	CreatedAt   time.Time
	ExpiresAt   *time.Time
}

// OpenAIFileListFilter 是列表查询条件；After 是上一页最后一个文件 ID。
type OpenAIFileListFilter struct {
	Purpose string
	Limit   int
	Order   string
	After   string
}

// OpenAIFileRepository 抽象 Files API 的持久化。所有读写都按 user_id 限定归属，
// 过期文件对 Get/List 不可见。
type OpenAIFileRepository interface {
	CreateOpenAIFile(ctx context.Context, file *OpenAIFile) error
	// GetOpenAIFile 返回文件；withData=false 时不读取 Data 列。
	GetOpenAIFile(ctx context.Context, userID int64, id string, withData bool) (*OpenAIFile, error)
	// ListOpenAIFiles 按 filter 返回至多 Limit 个文件（不含 Data）以及是否还有更多。
	ListOpenAIFiles(ctx context.Context, userID int64, filter OpenAIFileListFilter) ([]*OpenAIFile, bool, error)
	DeleteOpenAIFile(ctx context.Context, userID int64, id string) (bool, error)
	// DeleteExpiredOpenAIFiles 删除至多 limit 个已过期文件，返回删除数量。
	DeleteExpiredOpenAIFiles(ctx context.Context, limit int) (int64, error)
}

// OpenAIFileOwner 标识上传者；归属判定只看 UserID。
type OpenAIFileOwner struct {
	UserID   int64
	APIKeyID int64
	GroupID  *int64
}

// OpenAIFileUpload 是已解析的上传请求。
type OpenAIFileUpload struct {
	Filename    string
	Purpose     string
	ContentType string
	Data        []byte
	// ExpiresAfterAnchor/Seconds 对应 expires_after[anchor]/[seconds]；两者都为空表示不过期。
	ExpiresAfterAnchor  string
	ExpiresAfterSeconds *int64
}

// OpenAIFileService 实现 /v1/files 的业务规则与 file_id 内联。
type OpenAIFileService struct {
	repo OpenAIFileRepository
	cfg  *config.Config
}

func NewOpenAIFileService(repo OpenAIFileRepository, cfg *config.Config) *OpenAIFileService {
	return &OpenAIFileService{repo: repo, cfg: cfg}
}

// Enabled 报告 Files API 是否可用；未接线（nil）视为关闭。
func (s *OpenAIFileService) Enabled() bool {
	return s != nil && s.repo != nil && s.cfg != nil && s.cfg.Gateway.OpenAIFiles.Enabled
}

func (s *OpenAIFileService) MaxFileBytes() int64 {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIFiles.MaxFileBytes > 0 {
		return s.cfg.Gateway.OpenAIFiles.MaxFileBytes
	}
	return OpenAIFilesDefaultMaxBytes
}

func newOpenAIFileID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return openAIFileIDPrefix + hex.EncodeToString(b[:]), nil
}

// Upload 校验并保存文件。
func (s *OpenAIFileService) Upload(ctx context.Context, owner OpenAIFileOwner, in OpenAIFileUpload) (*OpenAIFile, error) {
	if len(in.Data) == 0 {
		return nil, openAIFileInvalidRequest("The uploaded file is empty")
	}
	if max := s.MaxFileBytes(); int64(len(in.Data)) > max {
		return nil, openAIFileTooLarge(max)
	}
	purpose := strings.TrimSpace(in.Purpose)
	if _, ok := openAIFileUploadPurposes[purpose]; !ok {
		return nil, openAIFileInvalidRequest("Invalid value for purpose: %q. Supported values are: assistants, batch, fine-tune, vision, user_data, evals", in.Purpose)
	}
	now := time.Now().UTC()
	var expiresAt *time.Time
	if in.ExpiresAfterAnchor != "" || in.ExpiresAfterSeconds != nil {
		if in.ExpiresAfterAnchor != "created_at" {
			return nil, openAIFileInvalidRequest("expires_after[anchor] must be 'created_at'")
		}
		if in.ExpiresAfterSeconds == nil || *in.ExpiresAfterSeconds < openAIFileMinExpiresSeconds || *in.ExpiresAfterSeconds > openAIFileMaxExpiresSeconds {
			return nil, openAIFileInvalidRequest("expires_after[seconds] must be between %d and %d", openAIFileMinExpiresSeconds, openAIFileMaxExpiresSeconds)
		}
		t := now.Add(time.Duration(*in.ExpiresAfterSeconds) * time.Second)
		expiresAt = &t
	}
	id, err := newOpenAIFileID()
	if err != nil {
		return nil, err
	}
	filename := sanitizeOpenAIFilename(in.Filename)
	file := &OpenAIFile{
		ID:          id,
		UserID:      owner.UserID,
		APIKeyID:    owner.APIKeyID,
		GroupID:     owner.GroupID,
		Filename:    filename,
		Purpose:     purpose,
		Bytes:       int64(len(in.Data)),
		ContentType: resolveOpenAIFileContentType(in.ContentType, filename, in.Data),
		Data:        in.Data,
		CreatedAt:   now,
		ExpiresAt:   expiresAt,
	}
	if err := s.repo.CreateOpenAIFile(ctx, file); err != nil {
		return nil, err
	}
	return file, nil
}

func openAIFileTooLarge(max int64) *OpenAIFileError {
	return &OpenAIFileError{
		Status:  http.StatusRequestEntityTooLarge,
		Type:    "invalid_request_error",
		Message: fmt.Sprintf("File is too large: the maximum upload size is %d bytes", max),
	}
}

// NewOpenAIFileTooLargeError 供 handler 在流式读取超限时复用同一错误。
func (s *OpenAIFileService) NewOpenAIFileTooLargeError() *OpenAIFileError {
	return openAIFileTooLarge(s.MaxFileBytes())
}

func sanitizeOpenAIFilename(name string) string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	name = path.Base(name)
	if name == "." || name == "/" || name == "" {
		return "upload"
	}
	if len(name) > openAIFileMaxFilenameLen {
		name = name[:openAIFileMaxFilenameLen]
	}
	return strings.ToValidUTF8(name, "_")
}

// resolveOpenAIFileContentType 优先采用客户端声明的类型；缺失或泛化时按扩展名、
// 再按内容嗅探，保证内联为 data URL 时 mime 可用。
func resolveOpenAIFileContentType(declared, filename string, data []byte) string {
	declared = strings.TrimSpace(declared)
	if mediaType, _, err := mime.ParseMediaType(declared); err == nil && mediaType != openAIFileDefaultMime {
		if len(declared) > 255 {
			return mediaType
		}
		return declared
	}
	if byExt := mime.TypeByExtension(strings.ToLower(path.Ext(filename))); byExt != "" {
		return byExt
	}
	sniff := data
	if len(sniff) > 512 {
		sniff = sniff[:512]
	}
	return http.DetectContentType(sniff)
}

// Get 返回文件元数据；不存在、已过期、非本人均为同一 404。
func (s *OpenAIFileService) Get(ctx context.Context, userID int64, id string) (*OpenAIFile, error) {
	return s.get(ctx, userID, id, false)
}

// GetContent 返回带 Data 的文件。
func (s *OpenAIFileService) GetContent(ctx context.Context, userID int64, id string) (*OpenAIFile, error) {
	return s.get(ctx, userID, id, true)
}

func (s *OpenAIFileService) get(ctx context.Context, userID int64, id string, withData bool) (*OpenAIFile, error) {
	file, err := s.repo.GetOpenAIFile(ctx, userID, id, withData)
	if errors.Is(err, ErrOpenAIFileNotFound) {
		return nil, NewOpenAIFileNotFoundError(id)
	}
	if err != nil {
		return nil, err
	}
	return file, nil
}

// List 返回当前用户的文件页。
func (s *OpenAIFileService) List(ctx context.Context, userID int64, filter OpenAIFileListFilter) ([]*OpenAIFile, bool, error) {
	if filter.Limit == 0 {
		filter.Limit = openAIFileListMaxLimit
	}
	if filter.Limit < 1 || filter.Limit > openAIFileListMaxLimit {
		return nil, false, openAIFileInvalidRequest("limit must be between 1 and %d", openAIFileListMaxLimit)
	}
	switch filter.Order {
	case "":
		filter.Order = OpenAIFileListOrderDesc
	case OpenAIFileListOrderAsc, OpenAIFileListOrderDesc:
	default:
		return nil, false, openAIFileInvalidRequest("order must be 'asc' or 'desc'")
	}
	return s.repo.ListOpenAIFiles(ctx, userID, filter)
}

// Delete 删除文件；不存在与非本人同为 404。
func (s *OpenAIFileService) Delete(ctx context.Context, userID int64, id string) error {
	deleted, err := s.repo.DeleteOpenAIFile(ctx, userID, id)
	if err != nil {
		return err
	}
	if !deleted {
		return NewOpenAIFileNotFoundError(id)
	}
	return nil
}

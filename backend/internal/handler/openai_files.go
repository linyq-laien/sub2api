package handler

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// openAIFileObject 与官方 SDK 的 FileObject 同形。
type openAIFileObject struct {
	ID            string  `json:"id"`
	Object        string  `json:"object"`
	Bytes         int64   `json:"bytes"`
	CreatedAt     int64   `json:"created_at"`
	ExpiresAt     *int64  `json:"expires_at"`
	Filename      string  `json:"filename"`
	Purpose       string  `json:"purpose"`
	Status        string  `json:"status"`
	StatusDetails *string `json:"status_details"`
}

func newOpenAIFileObject(f *service.OpenAIFile) openAIFileObject {
	obj := openAIFileObject{
		ID:        f.ID,
		Object:    "file",
		Bytes:     f.Bytes,
		CreatedAt: f.CreatedAt.Unix(),
		Filename:  f.Filename,
		Purpose:   f.Purpose,
		Status:    "processed",
	}
	if f.ExpiresAt != nil {
		v := f.ExpiresAt.Unix()
		obj.ExpiresAt = &v
	}
	return obj
}

// filesRequestContext 完成鉴权并取出 Files 服务；未启用时返回 404。
func (h *OpenAIGatewayHandler) filesRequestContext(c *gin.Context) (*service.OpenAIFileService, service.OpenAIFileOwner, bool) {
	var owner service.OpenAIFileOwner
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return nil, owner, false
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return nil, owner, false
	}
	files := h.gatewayService.OpenAIFiles()
	if !files.Enabled() {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Files API is not enabled")
		return nil, owner, false
	}
	owner = service.OpenAIFileOwner{UserID: subject.UserID, APIKeyID: apiKey.ID, GroupID: apiKey.GroupID}
	return files, owner, true
}

func (h *OpenAIGatewayHandler) writeFilesError(c *gin.Context, err error, op string) {
	var fileErr *service.OpenAIFileError
	if errors.As(err, &fileErr) {
		h.errorResponse(c, fileErr.Status, fileErr.Type, fileErr.Message)
		return
	}
	requestLogger(c, "handler.openai_gateway.files").Error("openai.files_"+op+"_failed", zap.Error(err))
	h.errorResponse(c, http.StatusInternalServerError, "api_error", "Internal error while processing the file request")
}

// FilesUpload handles POST /v1/files (multipart: file, purpose, expires_after[...]).
func (h *OpenAIGatewayHandler) FilesUpload(c *gin.Context) {
	files, owner, ok := h.filesRequestContext(c)
	if !ok {
		return
	}
	maxBytes := files.MaxFileBytes()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+service.OpenAIFileMultipartOverheadBytes)
	reader, err := c.Request.MultipartReader()
	if err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request must be multipart/form-data")
		return
	}

	var (
		upload  service.OpenAIFileUpload
		hasFile bool
	)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			h.writeMultipartError(c, files, err)
			return
		}
		switch part.FormName() {
		case "file":
			// 读到 max+1 字节即可判定超限，不必读完整个请求。
			data, err := io.ReadAll(io.LimitReader(part, maxBytes+1))
			if err != nil {
				h.writeMultipartError(c, files, err)
				return
			}
			if int64(len(data)) > maxBytes {
				e := files.NewOpenAIFileTooLargeError()
				h.errorResponse(c, e.Status, e.Type, e.Message)
				return
			}
			upload.Filename = part.FileName()
			upload.ContentType = part.Header.Get("Content-Type")
			upload.Data = data
			hasFile = true
		case "purpose", "expires_after[anchor]", "expires_after[seconds]":
			value, err := io.ReadAll(io.LimitReader(part, 256))
			if err != nil {
				h.writeMultipartError(c, files, err)
				return
			}
			text := strings.TrimSpace(string(value))
			switch part.FormName() {
			case "purpose":
				upload.Purpose = text
			case "expires_after[anchor]":
				upload.ExpiresAfterAnchor = text
			default:
				seconds, parseErr := strconv.ParseInt(text, 10, 64)
				if parseErr != nil {
					h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "expires_after[seconds] must be an integer")
					return
				}
				upload.ExpiresAfterSeconds = &seconds
			}
		default:
			if _, err := io.Copy(io.Discard, io.LimitReader(part, maxBytes+1)); err != nil {
				h.writeMultipartError(c, files, err)
				return
			}
		}
	}
	if !hasFile {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "file is required")
		return
	}
	if upload.Purpose == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "purpose is required")
		return
	}

	file, err := files.Upload(c.Request.Context(), owner, upload)
	if err != nil {
		h.writeFilesError(c, err, "upload")
		return
	}
	c.JSON(http.StatusOK, newOpenAIFileObject(file))
}

func (h *OpenAIGatewayHandler) writeMultipartError(c *gin.Context, files *service.OpenAIFileService, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		e := files.NewOpenAIFileTooLargeError()
		h.errorResponse(c, e.Status, e.Type, e.Message)
		return
	}
	if handleRequestBodyReadError(c, requestLogger(c, "handler.openai_gateway.files"), err) {
		return
	}
	h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to read multipart request body")
}

// FilesList handles GET /v1/files.
func (h *OpenAIGatewayHandler) FilesList(c *gin.Context) {
	files, owner, ok := h.filesRequestContext(c)
	if !ok {
		return
	}
	filter := service.OpenAIFileListFilter{
		Purpose: strings.TrimSpace(c.Query("purpose")),
		Order:   strings.TrimSpace(c.Query("order")),
		After:   strings.TrimSpace(c.Query("after")),
	}
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "limit must be an integer")
			return
		}
		if limit < 1 {
			// The service treats 0 as "unset"; an explicit limit must be positive.
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "limit must be between 1 and 10000")
			return
		}
		filter.Limit = limit
	}
	list, hasMore, err := files.List(c.Request.Context(), owner.UserID, filter)
	if err != nil {
		h.writeFilesError(c, err, "list")
		return
	}
	data := make([]openAIFileObject, 0, len(list))
	for _, f := range list {
		data = append(data, newOpenAIFileObject(f))
	}
	var firstID, lastID *string
	if len(list) > 0 {
		firstID, lastID = &list[0].ID, &list[len(list)-1].ID
	}
	c.JSON(http.StatusOK, gin.H{
		"object":   "list",
		"data":     data,
		"first_id": firstID,
		"last_id":  lastID,
		"has_more": hasMore,
	})
}

// FilesRetrieve handles GET /v1/files/:file_id.
func (h *OpenAIGatewayHandler) FilesRetrieve(c *gin.Context) {
	files, owner, ok := h.filesRequestContext(c)
	if !ok {
		return
	}
	file, err := files.Get(c.Request.Context(), owner.UserID, c.Param("file_id"))
	if err != nil {
		h.writeFilesError(c, err, "retrieve")
		return
	}
	c.JSON(http.StatusOK, newOpenAIFileObject(file))
}

// FilesContent handles GET /v1/files/:file_id/content.
func (h *OpenAIGatewayHandler) FilesContent(c *gin.Context) {
	files, owner, ok := h.filesRequestContext(c)
	if !ok {
		return
	}
	file, err := files.GetContent(c.Request.Context(), owner.UserID, c.Param("file_id"))
	if err != nil {
		h.writeFilesError(c, err, "content")
		return
	}
	// 用户上传的任意内容不得被浏览器当作页面渲染。
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox")
	c.Data(http.StatusOK, file.ContentType, file.Data)
}

// FilesDelete handles DELETE /v1/files/:file_id.
func (h *OpenAIGatewayHandler) FilesDelete(c *gin.Context) {
	files, owner, ok := h.filesRequestContext(c)
	if !ok {
		return
	}
	id := c.Param("file_id")
	if err := files.Delete(c.Request.Context(), owner.UserID, id); err != nil {
		h.writeFilesError(c, err, "delete")
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "object": "file", "deleted": true})
}

// inlineOpenAIFileRefs replaces owned file_id references in body with inline
// data before any upstream call. On failure it writes the client error and
// returns ok=false.
func (h *OpenAIGatewayHandler) inlineOpenAIFileRefs(c *gin.Context, userID int64, body []byte) ([]byte, bool) {
	out, err := h.gatewayService.InlineOpenAIFileReferences(c.Request.Context(), userID, body)
	if err != nil {
		h.writeFilesError(c, err, "inline")
		return nil, false
	}
	return out, true
}

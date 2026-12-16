package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// memOpenAIFileRepo is an in-memory service.OpenAIFileRepository.
type memOpenAIFileRepo struct {
	mu    sync.Mutex
	files []*service.OpenAIFile
}

func (r *memOpenAIFileRepo) CreateOpenAIFile(_ context.Context, f *service.OpenAIFile) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *f
	r.files = append(r.files, &cp)
	return nil
}

func (r *memOpenAIFileRepo) GetOpenAIFile(_ context.Context, userID int64, id string, withData bool) (*service.OpenAIFile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.files {
		if f.ID == id && f.UserID == userID {
			cp := *f
			if !withData {
				cp.Data = nil
			}
			return &cp, nil
		}
	}
	return nil, service.ErrOpenAIFileNotFound
}

func (r *memOpenAIFileRepo) ListOpenAIFiles(_ context.Context, userID int64, filter service.OpenAIFileListFilter) ([]*service.OpenAIFile, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*service.OpenAIFile
	for i := range r.files {
		idx := len(r.files) - 1 - i
		if filter.Order == service.OpenAIFileListOrderAsc {
			idx = i
		}
		f := r.files[idx]
		if f.UserID != userID || (filter.Purpose != "" && f.Purpose != filter.Purpose) {
			continue
		}
		cp := *f
		cp.Data = nil
		out = append(out, &cp)
	}
	if filter.After != "" {
		for i, f := range out {
			if f.ID == filter.After {
				out = out[i+1:]
				break
			}
		}
	}
	hasMore := len(out) > filter.Limit
	if hasMore {
		out = out[:filter.Limit]
	}
	return out, hasMore, nil
}

func (r *memOpenAIFileRepo) DeleteOpenAIFile(_ context.Context, userID int64, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, f := range r.files {
		if f.ID == id && f.UserID == userID {
			r.files = append(r.files[:i], r.files[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (r *memOpenAIFileRepo) DeleteExpiredOpenAIFiles(context.Context, int) (int64, error) {
	return 0, nil
}

func newOpenAIFilesTestRouter(t *testing.T, maxFileBytes int64, enabled bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIFiles = config.GatewayOpenAIFilesConfig{Enabled: enabled, MaxFileBytes: maxFileBytes}
	gatewayService := &service.OpenAIGatewayService{}
	gatewayService.SetOpenAIFileService(service.NewOpenAIFileService(&memOpenAIFileRepo{}, cfg))
	h := &OpenAIGatewayHandler{gatewayService: gatewayService}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		userID := int64(1)
		if raw := c.GetHeader("X-Test-User"); raw != "" {
			userID = int64(raw[0] - '0')
		}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 100 + userID, User: &service.User{ID: userID}})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})
		c.Next()
	})
	router.POST("/v1/files", h.FilesUpload)
	router.GET("/v1/files", h.FilesList)
	router.GET("/v1/files/:file_id", h.FilesRetrieve)
	router.GET("/v1/files/:file_id/content", h.FilesContent)
	router.DELETE("/v1/files/:file_id", h.FilesDelete)
	return router
}

type multipartField struct {
	name, value string
}

func uploadRequest(t *testing.T, user string, fields []multipartField, filename, contentType string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		require.NoError(t, w.WriteField(f.name, f.value))
	}
	if data != nil {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
		header.Set("Content-Type", contentType)
		part, err := w.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	req := httptest.NewRequest(http.MethodPost, "/v1/files", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-Test-User", user)
	return req
}

func doRequest(router *gin.Engine, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func getRequest(method, target, user string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("X-Test-User", user)
	return req
}

func TestOpenAIFilesLifecycle(t *testing.T) {
	router := newOpenAIFilesTestRouter(t, 1024, true)
	payload := []byte("%PDF-1.4 binary \x00\x01\x02 payload")

	// upload
	rec := doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "user_data"}, {"expires_after[anchor]", "created_at"}, {"expires_after[seconds]", "7200"}}, "doc.pdf", "application/pdf", payload))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var created map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	id, ok := created["id"].(string)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(id, "file-"))
	require.Equal(t, "file", created["object"])
	require.EqualValues(t, len(payload), created["bytes"])
	require.Equal(t, "doc.pdf", created["filename"])
	require.Equal(t, "user_data", created["purpose"])
	require.Equal(t, "processed", created["status"])
	require.Contains(t, created, "status_details")
	require.Nil(t, created["status_details"])
	createdAt, ok := created["created_at"].(float64)
	require.True(t, ok)
	require.EqualValues(t, createdAt+7200, created["expires_at"])

	// second file with another purpose, to exercise list filtering
	rec = doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "assistants"}}, "b.txt", "text/plain", []byte("b")))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var second map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &second))
	require.Nil(t, second["expires_at"])

	// retrieve
	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files/"+id, "1"))
	require.Equal(t, http.StatusOK, rec.Code)
	var retrieved map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &retrieved))
	require.Equal(t, created, retrieved)

	// list (default desc) and purpose filter
	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files", "1"))
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct {
		Object  string           `json:"object"`
		Data    []map[string]any `json:"data"`
		FirstID *string          `json:"first_id"`
		LastID  *string          `json:"last_id"`
		HasMore bool             `json:"has_more"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Equal(t, "list", list.Object)
	require.Len(t, list.Data, 2)
	require.Equal(t, second["id"], *list.FirstID)
	require.Equal(t, id, *list.LastID)
	require.False(t, list.HasMore)

	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files?purpose=user_data&limit=1&order=asc", "1"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	require.Equal(t, id, list.Data[0]["id"])

	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files?limit=1&order=asc", "1"))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.True(t, list.HasMore)

	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files?limit=0", "1"))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// content: byte-exact with the stored content type
	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files/"+id+"/content", "1"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, payload, rec.Body.Bytes())
	require.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))

	// delete, then it is gone
	rec = doRequest(router, getRequest(http.MethodDelete, "/v1/files/"+id, "1"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"id":"`+id+`","object":"file","deleted":true}`, rec.Body.String())

	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files/"+id, "1"))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"No such File object: `+id+`"}}`, rec.Body.String())
}

func TestOpenAIFilesAreOwnedByUser(t *testing.T) {
	router := newOpenAIFilesTestRouter(t, 1024, true)
	rec := doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "user_data"}}, "a.txt", "text/plain", []byte("secret")))
	require.Equal(t, http.StatusOK, rec.Code)
	var created map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	id, ok := created["id"].(string)
	require.True(t, ok)

	missing := doRequest(router, getRequest(http.MethodGet, "/v1/files/file-nope", "2"))
	require.Equal(t, http.StatusNotFound, missing.Code)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/files/" + id},
		{http.MethodGet, "/v1/files/" + id + "/content"},
		{http.MethodDelete, "/v1/files/" + id},
	} {
		rec := doRequest(router, getRequest(tc.method, tc.path, "2"))
		require.Equal(t, http.StatusNotFound, rec.Code, tc.method+" "+tc.path)
		require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"No such File object: `+id+`"}}`, rec.Body.String())
	}

	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files", "2"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"data":[]`)

	// still intact for the owner
	rec = doRequest(router, getRequest(http.MethodGet, "/v1/files/"+id+"/content", "1"))
	require.Equal(t, "secret", rec.Body.String())
}

func TestOpenAIFilesUploadValidation(t *testing.T) {
	router := newOpenAIFilesTestRouter(t, 16, true)

	rec := doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "user_data"}}, "big.bin", "application/octet-stream", bytes.Repeat([]byte("x"), 17)))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Contains(t, rec.Body.String(), "maximum upload size is 16 bytes")

	rec = doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "user_data"}}, "ok.bin", "application/octet-stream", bytes.Repeat([]byte("x"), 16)))
	require.Equal(t, http.StatusOK, rec.Code)

	rec = doRequest(router, uploadRequest(t, "1", nil, "a.txt", "text/plain", []byte("x")))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "purpose is required")

	rec = doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "user_data"}}, "", "", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "file is required")

	rec = doRequest(router, uploadRequest(t, "1", []multipartField{{"purpose", "nonsense"}}, "a.txt", "text/plain", []byte("x")))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	req := httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader(`{"purpose":"user_data"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = doRequest(router, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestOpenAIFilesDisabledReturns404(t *testing.T) {
	router := newOpenAIFilesTestRouter(t, 1024, false)
	rec := doRequest(router, getRequest(http.MethodGet, "/v1/files", "1"))
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestHandleFailoverExhaustedReportsFileInputsAs400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	(&OpenAIGatewayHandler{}).handleFailoverExhausted(c, &service.UpstreamFailoverError{
		StatusCode:       http.StatusBadRequest,
		Reason:           service.OpenAIFileInputsUnsupportedReason,
		ClientStatusCode: http.StatusBadRequest,
		ClientMessage:    "File inputs are not supported for model glm-5",
	}, false)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"File inputs are not supported for model glm-5"}}`, rec.Body.String())
}

func TestOpenAIEndpointsRejectUnknownFileIDsBeforeScheduling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const fileID = "file-notmine"
	for name, tc := range map[string]struct {
		path string
		body string
		call func(*OpenAIGatewayHandler, *gin.Context)
	}{
		"responses": {
			path: "/v1/responses",
			body: `{"model":"gpt-5.1","input":[{"role":"user","content":[{"type":"input_file","file_id":"` + fileID + `"}]}]}`,
			call: (*OpenAIGatewayHandler).Responses,
		},
		"chat": {
			path: "/v1/chat/completions",
			body: `{"model":"gpt-5.1","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"` + fileID + `"}}]}]}`,
			call: (*OpenAIGatewayHandler).ChatCompletions,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			groupID := int64(2)
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 101, GroupID: &groupID, User: &service.User{ID: 1}})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

			h := newOpenAIHandlerForPreviousResponseIDValidation(t, nil)
			cfg := &config.Config{}
			cfg.Gateway.OpenAIFiles = config.GatewayOpenAIFilesConfig{Enabled: true, MaxFileBytes: 1024}
			h.gatewayService.SetOpenAIFileService(service.NewOpenAIFileService(&memOpenAIFileRepo{}, cfg))

			tc.call(h, c)

			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"No such File object: `+fileID+`"}}`, w.Body.String())
		})
	}
}

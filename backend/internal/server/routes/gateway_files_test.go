package routes

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newFilesRoutesTestRouter(group *service.Group, cfg *config.Config) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{
			Gateway:       &handler.GatewayHandler{},
			OpenAIGateway: &handler.OpenAIGatewayHandler{},
			AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			groupID := int64(1)
			c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{GroupID: &groupID, Group: group})
			// Upload routes stream their multipart body in the handler, so drain it
			// here to observe the route-level body limit.
			if c.Request.Method == http.MethodPost {
				var tooLarge *http.MaxBytesError
				if _, err := io.Copy(io.Discard, c.Request.Body); errors.As(err, &tooLarge) {
					c.AbortWithStatus(http.StatusRequestEntityTooLarge)
					return
				}
			}
			c.Next()
		}),
		nil, nil, nil, nil, nil, cfg,
	)
	return router
}

func TestFilesRoutesAreOpenAIGatewayOnly(t *testing.T) {
	router := newFilesRoutesTestRouter(allowlistGroup(service.PlatformAnthropic, false), &config.Config{
		Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20},
	})
	for _, prefix := range []string{"/v1", ""} {
		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, "/files"},
			{http.MethodGet, "/files"},
			{http.MethodGet, "/files/file-x"},
			{http.MethodGet, "/files/file-x/content"},
			{http.MethodDelete, "/files/file-x"},
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, prefix+tc.path, nil))
			require.Equal(t, http.StatusNotFound, w.Code, tc.method+" "+prefix+tc.path)
			require.Contains(t, w.Body.String(), "Files API is not supported for this platform", tc.method+" "+prefix+tc.path)
		}
	}
}

// Uploads are cut off at max_file_bytes (+ framing), not at the much larger
// generic gateway body limit.
func TestFilesUploadRouteUsesDedicatedBodyLimit(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{
		MaxBodySize:     64 << 20,
		TextMaxBodySize: 1 << 20,
		OpenAIFiles:     config.GatewayOpenAIFilesConfig{Enabled: true, MaxFileBytes: 1 << 20},
	}}
	router := newFilesRoutesTestRouter(allowlistGroup(service.PlatformOpenAI, false), cfg)

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", "big.bin")
	require.NoError(t, err)
	_, err = part.Write(bytes.Repeat([]byte("x"), 3<<20)) // above 1 MiB file limit + 1 MiB framing
	require.NoError(t, err)
	require.NoError(t, w.Close())

	for _, path := range []string{"/v1/files", "/files"} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(buf.Bytes()))
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, path+": "+rec.Body.String())
	}
}

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// fakeOpenAIFileRepo is an in-memory OpenAIFileRepository.
type fakeOpenAIFileRepo struct {
	mu    sync.Mutex
	files []*OpenAIFile
}

func (r *fakeOpenAIFileRepo) CreateOpenAIFile(_ context.Context, f *OpenAIFile) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *f
	r.files = append(r.files, &cp)
	return nil
}

func (r *fakeOpenAIFileRepo) find(userID int64, id string) (int, *OpenAIFile) {
	for i, f := range r.files {
		if f.ID == id && f.UserID == userID && (f.ExpiresAt == nil || f.ExpiresAt.After(time.Now())) {
			return i, f
		}
	}
	return -1, nil
}

func (r *fakeOpenAIFileRepo) GetOpenAIFile(_ context.Context, userID int64, id string, withData bool) (*OpenAIFile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, f := r.find(userID, id)
	if f == nil {
		return nil, ErrOpenAIFileNotFound
	}
	cp := *f
	if !withData {
		cp.Data = nil
	}
	return &cp, nil
}

func (r *fakeOpenAIFileRepo) ListOpenAIFiles(_ context.Context, userID int64, filter OpenAIFileListFilter) ([]*OpenAIFile, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*OpenAIFile
	for i := range r.files {
		idx := i
		if filter.Order != OpenAIFileListOrderAsc {
			idx = len(r.files) - 1 - i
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

func (r *fakeOpenAIFileRepo) DeleteOpenAIFile(_ context.Context, userID int64, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, f := r.find(userID, id)
	if f == nil {
		return false, nil
	}
	r.files = append(r.files[:i], r.files[i+1:]...)
	return true, nil
}

func (r *fakeOpenAIFileRepo) DeleteExpiredOpenAIFiles(_ context.Context, limit int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var kept []*OpenAIFile
	var deleted int64
	for _, f := range r.files {
		if f.ExpiresAt != nil && !f.ExpiresAt.After(time.Now()) && deleted < int64(limit) {
			deleted++
			continue
		}
		kept = append(kept, f)
	}
	r.files = kept
	return deleted, nil
}

func newTestOpenAIFileService() (*OpenAIFileService, *fakeOpenAIFileRepo) {
	repo := &fakeOpenAIFileRepo{}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIFiles = config.GatewayOpenAIFilesConfig{Enabled: true, MaxFileBytes: 1024}
	return NewOpenAIFileService(repo, cfg), repo
}

func uploadTestFile(t *testing.T, svc *OpenAIFileService, userID int64, name, contentType string, data []byte) *OpenAIFile {
	t.Helper()
	file, err := svc.Upload(context.Background(), OpenAIFileOwner{UserID: userID, APIKeyID: 9}, OpenAIFileUpload{
		Filename: name, Purpose: "user_data", ContentType: contentType, Data: data,
	})
	require.NoError(t, err)
	return file
}

func TestOpenAIFileInlineResponsesReplacesFileIDs(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	pdf := uploadTestFile(t, svc, 1, "report.pdf", "application/pdf", []byte("%PDF-1.4 fake"))
	png := uploadTestFile(t, svc, 1, "pic.png", "image/png", []byte{0x89, 'P', 'N', 'G'})

	body := []byte(`{"model":"gpt-5.5","input":[{"role":"user","content":[` +
		`{"type":"input_text","text":"summarise"},` +
		`{"type":"input_file","file_id":"` + pdf.ID + `"},` +
		`{"type":"input_image","file_id":"` + png.ID + `","detail":"high"}]}]}`)

	out, err := svc.InlineFileReferences(context.Background(), 1, body)
	require.NoError(t, err)
	require.NotContains(t, string(out), "file_id")

	filePart := gjson.GetBytes(out, "input.0.content.1")
	require.Equal(t, "input_file", filePart.Get("type").String())
	require.Equal(t, "report.pdf", filePart.Get("filename").String())
	require.Equal(t, "data:application/pdf;base64,"+base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake")), filePart.Get("file_data").String())

	imgPart := gjson.GetBytes(out, "input.0.content.2")
	require.Equal(t, "high", imgPart.Get("detail").String())
	require.Equal(t, "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G'}), imgPart.Get("image_url").String())
	require.Equal(t, "summarise", gjson.GetBytes(out, "input.0.content.0.text").String())
}

func TestOpenAIFileInlineChatFilePart(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	file := uploadTestFile(t, svc, 1, "notes.txt", "text/plain", []byte("hello"))

	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"file","file":{"file_id":"` + file.ID + `"}}]}]}`)
	out, err := svc.InlineFileReferences(context.Background(), 1, body)
	require.NoError(t, err)

	part := gjson.GetBytes(out, "messages.0.content.1.file")
	require.False(t, part.Get("file_id").Exists())
	require.Equal(t, "notes.txt", part.Get("filename").String())
	require.Equal(t, "data:text/plain;base64,aGVsbG8=", part.Get("file_data").String())
}

func TestOpenAIFileInlineRejectsUnknownAndForeignFileIDs(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	mine := uploadTestFile(t, svc, 1, "a.txt", "text/plain", []byte("x"))

	for name, id := range map[string]string{"foreign": mine.ID, "missing": "file-doesnotexist"} {
		t.Run(name, func(t *testing.T) {
			body := []byte(`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_id":"` + id + `"}]}]}`)
			out, err := svc.InlineFileReferences(context.Background(), 2, body)
			require.Nil(t, out)
			var fileErr *OpenAIFileError
			require.ErrorAs(t, err, &fileErr)
			require.Equal(t, http.StatusBadRequest, fileErr.Status)
			require.Equal(t, "invalid_request_error", fileErr.Type)
			require.Equal(t, "No such File object: "+id, fileErr.Message)
		})
	}
}

func TestOpenAIFileInlineWithoutRefsReturnsSameBody(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	body := []byte(`{"model":"m","input":"plain text mentioning file_id but not as a part"}`)
	out, err := svc.InlineFileReferences(context.Background(), 1, body)
	require.NoError(t, err)
	require.Same(t, &body[0], &out[0], "no reference must mean no re-encoding")

	// A nil/disabled service only matters once a real reference is present.
	var disabled *OpenAIFileService
	out, err = disabled.InlineFileReferences(context.Background(), 1, body)
	require.NoError(t, err)
	require.Same(t, &body[0], &out[0])
	_, err = disabled.InlineFileReferences(context.Background(), 1, []byte(`{"input":[{"content":[{"type":"input_file","file_id":"file-x"}]}]}`))
	var fileErr *OpenAIFileError
	require.ErrorAs(t, err, &fileErr)
	require.Equal(t, http.StatusBadRequest, fileErr.Status)
}

func TestOpenAIFileInlineRejectsNonImageForInputImage(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	file := uploadTestFile(t, svc, 1, "a.txt", "text/plain", []byte("x"))
	body := []byte(`{"input":[{"content":[{"type":"input_image","file_id":"` + file.ID + `"}]}]}`)
	_, err := svc.InlineFileReferences(context.Background(), 1, body)
	var fileErr *OpenAIFileError
	require.ErrorAs(t, err, &fileErr)
	require.Contains(t, fileErr.Message, "not an image")
}

func TestOpenAIFileUploadValidation(t *testing.T) {
	svc, _ := newTestOpenAIFileService()
	owner := OpenAIFileOwner{UserID: 1}

	_, err := svc.Upload(context.Background(), owner, OpenAIFileUpload{Filename: "a", Purpose: "user_data", Data: make([]byte, 1025)})
	var fileErr *OpenAIFileError
	require.ErrorAs(t, err, &fileErr)
	require.Equal(t, http.StatusRequestEntityTooLarge, fileErr.Status)

	_, err = svc.Upload(context.Background(), owner, OpenAIFileUpload{Filename: "a", Purpose: "bogus", Data: []byte("x")})
	require.ErrorAs(t, err, &fileErr)
	require.Equal(t, http.StatusBadRequest, fileErr.Status)

	seconds := int64(10)
	_, err = svc.Upload(context.Background(), owner, OpenAIFileUpload{Filename: "a", Purpose: "user_data", Data: []byte("x"), ExpiresAfterAnchor: "created_at", ExpiresAfterSeconds: &seconds})
	require.ErrorAs(t, err, &fileErr)
	require.Contains(t, fileErr.Message, "expires_after[seconds]")

	seconds = 3600
	file, err := svc.Upload(context.Background(), owner, OpenAIFileUpload{Filename: "../x/a.txt", Purpose: "user_data", Data: []byte("x"), ExpiresAfterAnchor: "created_at", ExpiresAfterSeconds: &seconds})
	require.NoError(t, err)
	require.Equal(t, "a.txt", file.Filename)
	require.NotNil(t, file.ExpiresAt)
	require.WithinDuration(t, file.CreatedAt.Add(time.Hour), *file.ExpiresAt, time.Second)
	require.True(t, strings.HasPrefix(file.ID, "file-"))
}

func TestOpenAIFileCleanupDeletesExpiredFiles(t *testing.T) {
	svc, repo := newTestOpenAIFileService()
	keep := uploadTestFile(t, svc, 1, "keep.txt", "text/plain", []byte("k"))
	past := time.Now().Add(-time.Minute)
	repo.files = append(repo.files, &OpenAIFile{ID: "file-expired", UserID: 1, ExpiresAt: &past})

	deleted, err := NewOpenAIFileCleanupService(repo, svc.cfg).RunOnce(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	require.Len(t, repo.files, 1)
	require.Equal(t, keep.ID, repo.files[0].ID)
}

// fileTestAccountRepo only marks the service as having a failover selector.
type fileTestAccountRepo struct{ AccountRepository }

func fileInputTestAccounts() map[string]*Account {
	chatCompat := &Account{
		ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
		Status:      StatusActive, Schedulable: true,
	}
	return map[string]*Account{
		"chat-completions upstream": chatCompat,
		"grok": {
			ID: 12, Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "xai-test"}, Status: StatusActive, Schedulable: true,
		},
		"domestic": {
			ID: 13, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-ds"}, Status: StatusActive, Schedulable: true,
		},
	}
}

func TestOpenAIFileInputsRejectedLocallyForIncapableAccounts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	responsesBody := []byte(`{"model":"deepseek-chat","input":[{"role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,AAAA"}]}]}`)
	chatBody := []byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,AAAA"}}]}]}`)

	for name, account := range fileInputTestAccounts() {
		for endpoint, call := range map[string]func(*OpenAIGatewayService, *gin.Context) (*OpenAIForwardResult, error){
			"responses": func(s *OpenAIGatewayService, c *gin.Context) (*OpenAIForwardResult, error) {
				return s.Forward(context.Background(), c, account, responsesBody)
			},
			"chat": func(s *OpenAIGatewayService, c *gin.Context) (*OpenAIForwardResult, error) {
				return s.ForwardAsChatCompletions(context.Background(), c, account, chatBody, "", "")
			},
		} {
			t.Run(name+"/"+endpoint, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, bytes.NewReader(responsesBody))
				upstream := &httpUpstreamRecorder{}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: fileTestAccountRepo{}, httpUpstream: upstream}

				result, err := call(svc, c)

				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, OpenAIFileInputsUnsupportedReason, failover.Reason)
				require.True(t, failover.ShouldRetryNextAccount())
				require.False(t, failover.ShouldReportAccountScheduleFailure(), "a local capability mismatch is not an upstream failure")
				require.Equal(t, http.StatusBadRequest, failover.ClientStatusCode)
				require.Equal(t, "File inputs are not supported for model deepseek-chat", failover.ClientMessage)
				require.Empty(t, upstream.requests, "no upstream request may be sent")
				require.False(t, c.Writer.Written(), "another account must still be able to answer")
			})
		}
	}
}

func TestOpenAIFileInputsForwardedInlineToCapableOpenAIAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	files, _ := newTestOpenAIFileService()
	pdf := uploadTestFile(t, files, 7, "report.pdf", "application/pdf", []byte("%PDF-1.4 fake"))

	clientBody := []byte(`{"model":"gpt-5.5","stream":false,"input":[{"role":"user","content":[{"type":"input_file","file_id":"` + pdf.ID + `"}]}]}`)
	body, err := files.InlineFileReferences(context.Background(), 7, clientBody)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"stop"}}`)),
	}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist = config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 456, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
			openai_compat.ExtraKeyResponsesSupported: true,
		},
		Status: StatusActive, Schedulable: true,
	}

	_, err = svc.Forward(context.Background(), c, account, body)
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) {
		require.NotEqual(t, OpenAIFileInputsUnsupportedReason, failover.Reason)
	}
	require.NotNil(t, upstream.lastReq, "capable account must receive the request")
	require.NotContains(t, string(upstream.lastBody), "file_id")
	part := gjson.GetBytes(upstream.lastBody, "input.0.content.0")
	require.Equal(t, "input_file", part.Get("type").String())
	require.Equal(t, "report.pdf", part.Get("filename").String())
	require.Equal(t, "data:application/pdf;base64,"+base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake")), part.Get("file_data").String())
}

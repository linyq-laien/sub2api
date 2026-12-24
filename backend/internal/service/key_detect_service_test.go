package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

type fakeKeyDetectRunner struct {
	builtAt string
	gotCfg  []lmfpd.DetectConfig
	result  *lmfpd.DetectResult
	err     error
}

func (f *fakeKeyDetectRunner) BuiltAt() string { return f.builtAt }

func (f *fakeKeyDetectRunner) Detect(ctx context.Context, cfg lmfpd.DetectConfig, opts ...lmfpd.DetectOption) (*lmfpd.DetectResult, error) {
	f.gotCfg = append(f.gotCfg, cfg)
	return f.result, f.err
}

func newTestKeyDetectService(t *testing.T, serverURL string, runner keyDetectRunner) *KeyDetectService {
	t.Helper()
	s := NewKeyDetectService(&config.Config{})
	s.baseURL = serverURL
	if serverURL != "" {
		s.httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	s.loadRunner = func(ctx context.Context) (keyDetectRunner, error) {
		return runner, nil
	}
	return s
}

func TestKeyDetectServiceDetectPassesPlaintextKeyAndLoopbackConfig(t *testing.T) {
	runner := &fakeKeyDetectRunner{
		builtAt: "2026-12-20T00:00:00Z",
		result: &lmfpd.DetectResult{
			Analysis: &lmfpd.Analysis{
				Decision:   "scored",
				Prediction: "gpt-5",
			},
		},
	}
	s := newTestKeyDetectService(t, "http://127.0.0.1:18080", runner)

	key := &APIKey{ID: 7, UserID: 42, Key: "sk-plaintext-secret", Group: &Group{Platform: PlatformAnthropic}}
	resp, err := s.Detect(context.Background(), key, KeyDetectRequest{Model: " claude-sonnet-4-5 "})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, "claude-sonnet-4-5", resp.Model)
	require.Equal(t, KeyDetectAPIMessages, resp.API, "empty api defaults from group platform")
	require.Equal(t, "2026-12-20T00:00:00Z", resp.BankBuiltAt)
	require.Equal(t, "gpt-5", resp.Result.Analysis.Prediction)

	require.Len(t, runner.gotCfg, 1)
	cfg := runner.gotCfg[0]
	require.Equal(t, "http://127.0.0.1:18080", cfg.BaseURL)
	require.Equal(t, "sk-plaintext-secret", cfg.APIKey)
	require.Equal(t, "claude-sonnet-4-5", cfg.Model)
	require.Equal(t, lmfpd.APIMessages, cfg.API)
	require.Equal(t, 3, cfg.Count)
	require.Equal(t, 3, cfg.Parallel)
}

func TestKeyDetectServiceDetectRejectsInvalidInputWithoutCallingRunner(t *testing.T) {
	runner := &fakeKeyDetectRunner{}
	s := newTestKeyDetectService(t, "http://127.0.0.1:18080", runner)
	key := &APIKey{Key: "sk-test"}

	for _, tc := range []KeyDetectRequest{
		{Model: "   "},
		{Model: "bad model with spaces"},
		{Model: "model", API: "not-an-api"},
	} {
		_, err := s.Detect(context.Background(), key, tc)
		require.ErrorIs(t, err, ErrInvalidKeyDetectRequest)
	}
	_, err := s.Detect(context.Background(), &APIKey{}, KeyDetectRequest{Model: "m"})
	require.ErrorIs(t, err, ErrInvalidKeyDetectRequest)
	require.Empty(t, runner.gotCfg)
}

func TestKeyDetectServiceDetectReturnsUpstreamFailureResult(t *testing.T) {
	errMsg := "HTTP 403: model not allowed"
	runner := &fakeKeyDetectRunner{
		builtAt: "build-1",
		result: &lmfpd.DetectResult{
			Error: &errMsg,
			Samples: []lmfpd.Sample{
				{State: "failed", Error: &errMsg, ExpectedCount: 300},
			},
		},
	}
	s := newTestKeyDetectService(t, "http://127.0.0.1:18080", runner)

	resp, err := s.Detect(context.Background(), &APIKey{Key: "sk-test"}, KeyDetectRequest{Model: "gpt-5", API: "chat_completions"})
	require.NoError(t, err, "upstream request failures are reported inside result, not as HTTP 500")
	require.NotNil(t, resp.Result.Error)
	require.Equal(t, errMsg, *resp.Result.Error)
}

func TestKeyDetectServiceListModelsParsesGatewayListAndPlatformDefaults(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/models", r.URL.Path)
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "gemini-2.5-pro"},
				{"id": "gemini-2.5-flash"},
				{"id": "gemini-2.5-flash"},
				{"id": "gemini-2.5-flash-image"},
				{"id": "gpt-image-1"},
			},
		})
	}))
	defer srv.Close()

	s := newTestKeyDetectService(t, srv.URL, &fakeKeyDetectRunner{})
	opts, err := s.ListModels(context.Background(), &APIKey{
		Key:   "sk-list-key",
		Group: &Group{Platform: PlatformGemini},
	})
	require.NoError(t, err)
	require.Equal(t, "Bearer sk-list-key", gotAuth)
	require.Equal(t, []string{"gemini-2.5-flash", "gemini-2.5-pro"}, opts.Models)
	require.Equal(t, "gemini-2.5-flash", opts.DefaultModel)
	require.Equal(t, KeyDetectAPIGemini, opts.DefaultAPI)
	require.Equal(t, PlatformGemini, opts.Platform)
	require.Empty(t, opts.Warning)
}

func TestKeyDetectServiceListModelsDegradesGracefullyWhenModelsEndpointFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()

	s := newTestKeyDetectService(t, srv.URL, &fakeKeyDetectRunner{})
	opts, err := s.ListModels(context.Background(), &APIKey{
		Key: "sk-blocked",
		Group: &Group{
			Platform:       PlatformAnthropic,
			ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-sonnet-4-5"}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"claude-sonnet-4-5"}, opts.Models, "falls back to group allowlist")
	require.Equal(t, "claude-sonnet-4-5", opts.DefaultModel)
	require.Contains(t, opts.Warning, "403")
}

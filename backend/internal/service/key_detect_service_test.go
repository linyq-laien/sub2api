package service

import (
	"context"
	"encoding/json"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
)

type fakeKeyDetectRunner struct {
	gotCfg []lmfpd.DetectConfig
	result *lmfpd.DetectResult
}

func (f *fakeKeyDetectRunner) BuiltAt() string { return "2026-12-22T00:00:00Z" }

func (f *fakeKeyDetectRunner) Detect(ctx context.Context, cfg lmfpd.DetectConfig, opts ...lmfpd.DetectOption) (*lmfpd.DetectResult, error) {
	f.gotCfg = append(f.gotCfg, cfg)
	return f.result, nil
}

type stubDetectKeyRepo struct {
	APIKeyRepository
	t      *testing.T
	byUser map[int64][]APIKey
}

func (r *stubDetectKeyRepo) ListByUserID(_ context.Context, userID int64, _ pagination.PaginationParams, filters APIKeyListFilters) ([]APIKey, *pagination.PaginationResult, error) {
	if r.t != nil {
		require.Equal(r.t, StatusAPIKeyActive, filters.Status)
	}
	out := make([]APIKey, 0, len(r.byUser[userID]))
	for _, k := range r.byUser[userID] {
		if k.Status == StatusAPIKeyActive {
			out = append(out, k)
		}
	}
	return out, nil, nil
}

type stubDetectUserRepo struct {
	UserRepository
	firstAdmin *User
}

func (r *stubDetectUserRepo) GetFirstAdmin(context.Context) (*User, error) {
	return r.firstAdmin, nil
}

func newTestKeyDetectService(t *testing.T, keyRepo *stubDetectKeyRepo, userRepo *stubDetectUserRepo, runner *fakeKeyDetectRunner) *KeyDetectService {
	t.Helper()
	keyRepo.t = t
	s := NewKeyDetectService(&config.Config{}, keyRepo, userRepo)
	s.baseURL = "http://127.0.0.1:18080"
	s.loadRunner = func(context.Context) (keyDetectRunner, error) { return runner, nil }
	return s
}

func TestResolveAdminAPIKeyPrefersCurrentAdminThenFirstAdmin(t *testing.T) {
	keyRepo := &stubDetectKeyRepo{byUser: map[int64][]APIKey{
		5: {
			{ID: 50, Name: "disabled", Status: StatusAPIKeyDisabled, Key: "sk-disabled"},
		},
		9: {
			{ID: 90, Name: "first-admin-active", Status: StatusAPIKeyActive, Key: "sk-first-admin-secret"},
		},
	}}
	s := newTestKeyDetectService(t, keyRepo, &stubDetectUserRepo{firstAdmin: &User{ID: 9}}, &fakeKeyDetectRunner{})

	key, err := s.ResolveAdminAPIKey(context.Background(), 5)
	require.NoError(t, err)
	require.Equal(t, "first-admin-active", key.Name)
	require.Equal(t, "sk-first-admin-secret", key.Key)

	keyRepo.byUser[5] = append(keyRepo.byUser[5], APIKey{ID: 51, Name: "current-admin-active", Status: StatusAPIKeyActive, Key: "sk-current-admin"})
	key, err = s.ResolveAdminAPIKey(context.Background(), 5)
	require.NoError(t, err)
	require.Equal(t, "current-admin-active", key.Name)
	require.Equal(t, "sk-current-admin", key.Key)
}

func TestResolveAdminAPIKeyReturnsClearErrorWhenNoActiveAdminKey(t *testing.T) {
	s := newTestKeyDetectService(t, &stubDetectKeyRepo{byUser: map[int64][]APIKey{}}, &stubDetectUserRepo{}, &fakeKeyDetectRunner{})
	_, err := s.ResolveAdminAPIKey(context.Background(), 5)
	require.ErrorIs(t, err, ErrNoAdminAPIKeyAvailable)
}

func TestBuildOptionsFiltersNonTextModelsAndNeverLeaksPlaintextKey(t *testing.T) {
	secret := "sk-super-secret-admin-key-1234567890"
	keyRepo := &stubDetectKeyRepo{byUser: map[int64][]APIKey{
		7: {{ID: 1, Name: "admin-key", Status: StatusAPIKeyActive, Key: secret}},
	}}
	s := newTestKeyDetectService(t, keyRepo, &stubDetectUserRepo{}, &fakeKeyDetectRunner{})

	opts, err := s.BuildOptions(context.Background(), PlatformOpenAI, []string{
		"gpt-image-1", "codex-auto-review", "gpt-5.4", "gpt-5.2", "gpt-5.4", "gpt-4o-realtime-preview",
	}, 7)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5.2", "gpt-5.4"}, opts.Models)
	require.Equal(t, "gpt-5.2", opts.DefaultModel)
	require.Equal(t, KeyDetectAPIResponses, opts.DefaultAPI)
	require.Equal(t, "admin-key", opts.APIKeyName)
	require.NotEmpty(t, opts.APIKeyHint)
	require.NotContains(t, opts.APIKeyHint, secret)

	raw, err := json.Marshal(opts)
	require.NoError(t, err)
	require.NotContains(t, string(raw), secret, "options JSON must never contain plaintext admin key")
}

func TestKeyDetectServiceDetectUsesResolvedAdminKeyAndPlatformDefaultAPI(t *testing.T) {
	secret := "sk-runtime-admin-secret-abcdef123456"
	keyRepo := &stubDetectKeyRepo{byUser: map[int64][]APIKey{
		3: {{ID: 3, Name: "admin-runtime", Status: StatusAPIKeyActive, Key: secret}},
	}}
	runner := &fakeKeyDetectRunner{
		result: &lmfpd.DetectResult{Analysis: &lmfpd.Analysis{Decision: "scored", Prediction: "claude-sonnet-4-5"}},
	}
	s := newTestKeyDetectService(t, keyRepo, &stubDetectUserRepo{}, runner)

	resp, err := s.Detect(context.Background(), 3, PlatformAnthropic, KeyDetectRequest{Model: "claude-sonnet-4-5"})
	require.NoError(t, err)
	require.Equal(t, "claude-sonnet-4-5", resp.Model)
	require.Equal(t, KeyDetectAPIMessages, resp.API)
	require.Equal(t, "admin-runtime", resp.APIKeyName)

	raw, err := json.Marshal(resp)
	require.NoError(t, err)
	require.NotContains(t, string(raw), secret)

	require.Len(t, runner.gotCfg, 1)
	cfg := runner.gotCfg[0]
	require.Equal(t, "http://127.0.0.1:18080", cfg.BaseURL)
	require.Equal(t, secret, cfg.APIKey)
	require.Equal(t, lmfpd.APIMessages, cfg.API)
	require.Equal(t, 3, cfg.Count)
}

func TestKeyDetectServiceDetectValidationAndNoKeyErrors(t *testing.T) {
	runner := &fakeKeyDetectRunner{result: &lmfpd.DetectResult{}}
	keyRepo := &stubDetectKeyRepo{byUser: map[int64][]APIKey{
		3: {{ID: 3, Status: StatusAPIKeyActive, Key: "sk-valid"}},
	}}
	s := newTestKeyDetectService(t, keyRepo, &stubDetectUserRepo{}, runner)

	for _, req := range []KeyDetectRequest{
		{Model: ""},
		{Model: "has space"},
		{Model: "m", API: "invalid"},
	} {
		_, err := s.Detect(context.Background(), 3, PlatformOpenAI, req)
		require.ErrorIs(t, err, ErrInvalidKeyDetectRequest)
	}
	_, err := s.Detect(context.Background(), 99, PlatformOpenAI, KeyDetectRequest{Model: "gpt-5"})
	require.ErrorIs(t, err, ErrNoAdminAPIKeyAvailable)
	require.Empty(t, runner.gotCfg, "runner must not run without a valid admin key")
}

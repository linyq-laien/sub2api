//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const oauthOverloadPayload = `{"type":"response.failed","response":{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}}`

type oauthOverloadStore struct {
	tempUnschedCacheStub
	seen map[int64]map[string]bool
}

func (s *oauthOverloadStore) RecordOpenAI503(ctx context.Context, id int64, request string, window, threshold int) (int64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if s.seen[id] == nil {
		s.seen[id] = map[string]bool{}
	}
	s.seen[id][request] = true
	return int64(len(s.seen[id])), nil
}

func TestOpenAI503SettingsPreserveOlderClientsAndInvalidateCachedPolicy(t *testing.T) {
	ctx := context.Background()
	svc := NewSettingService(newMockSettingRepo(), &config.Config{})
	p, err := svc.openAI503Policy(ctx)
	require.NoError(t, err)
	require.False(t, p.Enabled)
	p.Enabled = true
	p.FailureThreshold = 1
	require.Error(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAI503: &p}))
	p.FailureThreshold, p.CooldownHours = 20, 72
	require.NoError(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAI503: &p}))
	got, err := svc.openAI503Policy(ctx)
	require.NoError(t, err)
	require.Equal(t, p, got)
	require.NoError(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{Enabled: true, CooldownMinutes: 12}))
	updated, err := svc.GetOverloadCooldownSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, p, *updated.OpenAI503)
}

func TestOpenAI503StopsReplayAndExcludesEvenLastAccount(t *testing.T) {
	ctx := context.Background()
	repo := &openAIAPIKeyHealthAccountRepo{}
	cache := &oauthOverloadStore{seen: map[int64]map[string]bool{}}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	settings := NewSettingService(newMockSettingRepo(), &config.Config{})
	svc.SetSettingService(settings)
	gateway := &OpenAIGatewayService{rateLimitService: svc}
	svc.SetAccountRuntimeBlocker(gateway)
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 4}
	first := context.WithValue(ctx, ctxkey.ClientRequestID, "req-1")
	payload := []byte(oauthOverloadPayload)
	require.False(t, gateway.handleOpenAIAccountUpstreamError(first, account, 503, nil, payload))
	require.Empty(t, cache.seen)
	policy := &OpenAI503Settings{Enabled: true, WindowMinutes: 15, FailureThreshold: 2, CooldownHours: 48}
	require.NoError(t, settings.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAI503: policy}))
	for _, exclude := range []*Account{{ID: 1, Platform: PlatformOpenCodeGo, Type: AccountTypeOAuth}, openAIHealthPoolAccount()} {
		require.False(t, gateway.handleOpenAIAccountUpstreamError(first, exclude, 503, nil, payload))
	}
	for _, status := range []int{400, 429, 502, 529} {
		require.False(t, gateway.handleOpenAIAccountUpstreamError(first, account, status, nil, payload))
	}
	require.False(t, gateway.handleOpenAIAccountUpstreamError(first, account, 503, nil, []byte(`{"error":{"code":"slow_down"}}`)))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(first, account, 503, nil, []byte(`{"error":{"message":"maintenance"}}`)))
	require.Empty(t, cache.seen)
	for range 5 {
		require.False(t, gateway.handleOpenAIAccountUpstreamError(first, account, 503, nil, []byte(`{"error":{"message":"Our servers are currently overloaded. Please try again later."}}`)))
	}
	require.Zero(t, repo.setCalls)
	other := *account
	other.ID++
	require.False(t, gateway.handleOpenAIAccountUpstreamError(first, &other, 503, nil, payload))
	second, cancel := context.WithCancel(context.WithValue(ctx, ctxkey.ClientRequestID, "req-2"))
	cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(second)
	failure := gateway.newOpenAIStreamFailoverErrorWithModel(c, account, false, "upstream", payload, "overloaded", "gpt-6.3-astra")
	require.False(t, failure.RetryableOnSameAccount)
	require.Equal(t, 1, repo.setCalls)
	require.True(t, gateway.isOpenAIAccountRuntimeBlocked(account))
	require.False(t, gateway.isOpenAIAccountRuntimeBlocked(&other))
	var state TempUnschedState
	require.NoError(t, json.Unmarshal([]byte(repo.reason), &state))
	require.Equal(t, int64(2), state.TriggerCount)
	require.Equal(t, 15, state.TriggerWindowMinutes)
	require.Equal(t, 503, state.StatusCode)
	require.Equal(t, TempUnschedScopeAccount, state.Scope)
	require.Equal(t, &state, cache.lastState)
	until := time.Unix(state.UntilUnix, 0)
	require.WithinDuration(t, time.Now().Add(48*time.Hour), until, 2*time.Second)
	account.TempUnschedulableUntil = &until
	account.TempUnschedulableReason = repo.reason
	require.True(t, gateway.OpenAIOverloadPauseActive(ctx, account, "gpt-6.3-astra"))
	gateway.accountRepo = stubOpenAIAccountRepo{accounts: []Account{*account}}
	sel, err := gateway.SelectAccountWithLoadAwareness(ctx, nil, "", "gpt-6.3-astra", nil)
	require.Error(t, err)
	require.Nil(t, sel)
	until = time.Now().Add(-time.Minute)
	require.False(t, openAI503Paused(account))
	sel, err = gateway.SelectAccountWithLoadAwareness(ctx, nil, "", "gpt-6.3-astra", nil)
	require.NoError(t, err)
	require.Equal(t, account.ID, sel.Account.ID)
}

func TestOpenAI503TurnAndBackgroundProtection(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "socket")
	settings := NewSettingService(newMockSettingRepo(), &config.Config{})
	require.NoError(t, settings.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAI503: &OpenAI503Settings{Enabled: true, WindowMinutes: 10, FailureThreshold: 2, CooldownHours: 24}}))
	repo := &openAIAPIKeyHealthAccountRepo{}
	cache := &oauthOverloadStore{seen: map[int64]map[string]bool{}}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	svc.SetSettingService(settings)
	gw := &OpenAIGatewayService{rateLimitService: svc}
	a := &Account{ID: 71, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	for _, turn := range []int{1, 1, 2} {
		gw.handleOpenAIWSFailureAccountSideEffects(withOverloadTurn(ctx, turn), a, "gpt-6.3-astra", nil, []byte(oauthOverloadPayload))
		require.Equal(t, turn-1, repo.setCalls)
	}
	until := time.Now().Add(time.Hour)
	a.TempUnschedulableUntil = &until
	a.TempUnschedulableReason = repo.reason
	probe := &AccountTestService{accountRepo: &accountTestLoggingRepo{account: a}}
	_, err := probe.RunTestBackground(ctx, a.ID, "gpt-6.3-astra")
	require.ErrorIs(t, err, errOpenAI503ProbeSkipped)
	recovery := &rateLimitClearRepoStub{getByIDAccount: a}
	svc.accountRepo = recovery
	result, err := svc.RecoverAccountAfterSuccessfulTest(ctx, a.ID)
	require.NoError(t, err)
	require.False(t, result.ClearedRateLimit)
	require.Zero(t, recovery.clearTempUnschedCalls)
	refreshRepo := &tokenRefreshAccountRepo{}
	refresh := NewTokenRefreshService(refreshRepo, nil, nil, nil, nil, nil, nil, &config.Config{}, cache)
	refresh.postRefreshActions(ctx, a)
	require.Zero(t, refreshRepo.clearTempCalls)
	require.Zero(t, cache.deleteCalls)
	require.NoError(t, svc.ClearTempUnschedulable(ctx, a.ID))
	require.Equal(t, 1, recovery.clearTempUnschedCalls)
	require.Equal(t, 1, cache.deleteCalls)
}

type failedOAuthPauseRepo struct{ AccountRepository }

func (failedOAuthPauseRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return errors.New("unavailable")
}

func TestOpenAI503PersistenceFailureDoesNotFakePause(t *testing.T) {
	cache := &oauthOverloadStore{seen: map[int64]map[string]bool{}}
	svc := NewRateLimitService(failedOAuthPauseRepo{}, nil, &config.Config{}, nil, cache)
	settings := NewSettingService(newMockSettingRepo(), &config.Config{})
	svc.SetSettingService(settings)
	require.NoError(t, settings.SetOverloadCooldownSettings(context.Background(), &OverloadCooldownSettings{OpenAI503: &OpenAI503Settings{Enabled: true, WindowMinutes: 10, FailureThreshold: 2, CooldownHours: 24}}))
	blocker := &openAIAPIKeyHealthRuntimeBlocker{}
	svc.SetAccountRuntimeBlocker(blocker)
	for _, req := range []string{"1", "2"} {
		require.False(t, svc.observeOpenAI503(context.WithValue(context.Background(), ctxkey.ClientRequestID, req), &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, 503, []byte(oauthOverloadPayload)))
	}
	require.Zero(t, blocker.calls)
	require.Zero(t, cache.setCalls)
}

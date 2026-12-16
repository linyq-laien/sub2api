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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	overloadedModel         = "gpt-6.3-astra"
	overloadRetryAfter355   = `{"error":{"code":"server_is_overloaded","headers":{"retry-after":"355","retry-after-ms":"355000"},"message":"Our servers are currently overloaded. Please try again later."}}`
	overloadRetryAfter5     = `{"error":{"code":"server_is_overloaded","headers":{"retry-after":"5"},"message":"Our servers are currently overloaded. Please try again later."}}`
	slowDownRetryAfter355   = `{"error":{"code":"slow_down","headers":{"retry-after":"355"},"message":"Our servers are currently overloaded. Please try again later."}}`
	overloadWithoutWaitBody = `{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`
)

type overloadCooldownRepo struct {
	AccountRepository
	scopes  []string
	untils  []time.Time
	reasons []string
	err     error
}

func (r *overloadCooldownRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, resetAt time.Time, reason ...string) error {
	if r.err != nil {
		return r.err
	}
	r.scopes = append(r.scopes, scope)
	r.untils = append(r.untils, resetAt)
	r.reasons = append(r.reasons, reason[0])
	return nil
}

type overloadNoticeRecorder chan OpenAIOverloadNotice

func (r overloadNoticeRecorder) NotifyOpenAIOverloadAtLimit(_ context.Context, notice OpenAIOverloadNotice) {
	r <- notice
}

type slotLimitCapturingCache struct {
	ConcurrencyCache
	limits []int
}

func (c *slotLimitCapturingCache) AcquireAccountSlot(_ context.Context, _ int64, maxConcurrency int, _ string) (bool, error) {
	c.limits = append(c.limits, maxConcurrency)
	return true, nil
}

func newOverloadCooldownGateway(repo AccountRepository) (*OpenAIGatewayService, *RateLimitService, *SettingService) {
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	settings := NewSettingService(newMockSettingRepo(), &config.Config{})
	svc.SetSettingService(settings)
	return &OpenAIGatewayService{rateLimitService: svc}, svc, settings
}

func overloadedOAuthAccount(id int64) *Account {
	return &Account{ID: id, Name: "oauth", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 5}
}

func TestOpenAIOverloadBackoffDoublesRepeatsUpToTheLimit(t *testing.T) {
	var backoff openAIOverloadBackoff
	policy := OpenAIOverloadBackoffSettings{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: 3}
	key := openAIAccountModelKey{AccountID: 64, Model: overloadedModel}
	wait := 340 * time.Second
	now := time.Date(2026, 12, 16, 6, 10, 21, 0, time.UTC)

	first := backoff.begin(key, wait, policy, now)
	require.Equal(t, openAIOverloadCooldown{until: now.Add(wait), streak: 1, started: true}, first)

	// A request dispatched before the cooldown reports the same overload with
	// its own wait: the running cooldown is neither restarted nor escalated.
	inFlight := backoff.begin(key, 375*time.Second, policy, now.Add(5*time.Second))
	require.Equal(t, openAIOverloadCooldown{until: first.until, streak: 1}, inFlight)

	now = first.until.Add(time.Minute)
	for i, want := range []time.Duration{680 * time.Second, 1360 * time.Second, 2720 * time.Second} {
		repeat := backoff.begin(key, wait, policy, now)
		require.Equal(t, openAIOverloadCooldown{until: now.Add(want), streak: i + 2, started: true}, repeat)
		now = repeat.until.Add(time.Minute)
	}

	// 5440s would exceed the hour: the cooldown stops growing and says so.
	for _, streak := range []int{5, 6} {
		capped := backoff.begin(key, wait, policy, now)
		require.Equal(t, openAIOverloadCooldown{until: now.Add(time.Hour), streak: streak, started: true, atLimit: true}, capped)
		now = capped.until.Add(59 * time.Minute)
	}

	// Another model on the account has its own streak.
	other := backoff.begin(openAIAccountModelKey{AccountID: 64, Model: "gpt-6.1-sol"}, wait, policy, now)
	require.Equal(t, 1, other.streak)

	// Quiet for longer than the limit: the next overload starts over.
	now = now.Add(2 * time.Hour)
	fresh := backoff.begin(key, wait, policy, now)
	require.Equal(t, openAIOverloadCooldown{until: now.Add(wait), streak: 1, started: true}, fresh)
}

func TestOpenAIOverloadBackoffReturnsConcurrencyOneSlotPerStep(t *testing.T) {
	var backoff openAIOverloadBackoff
	policy := OpenAIOverloadBackoffSettings{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: 3}
	now := time.Date(2026, 12, 16, 6, 10, 21, 0, time.UTC)
	end := backoff.begin(openAIAccountModelKey{AccountID: 64, Model: overloadedModel}, 340*time.Second, policy, now).until

	// While the model cools, the account keeps its concurrency for other models.
	require.Equal(t, 5, backoff.slotLimit(64, 5, end.Add(-time.Second)))
	for step, want := range []int{1, 2, 3, 4} {
		require.Equal(t, want, backoff.slotLimit(64, 5, end.Add(time.Duration(step)*3*time.Minute)))
	}
	require.Equal(t, 4, backoff.slotLimit(64, 5, end.Add(12*time.Minute-time.Second)))
	// Accounts without a limit, or already at one slot, have nothing to ramp.
	require.Equal(t, 0, backoff.slotLimit(64, 0, end))
	require.Equal(t, 1, backoff.slotLimit(64, 1, end))
	require.Equal(t, 5, backoff.slotLimit(65, 5, end))

	require.Equal(t, 5, backoff.slotLimit(64, 5, end.Add(12*time.Minute)))
	require.Zero(t, backoff.recovering.Load(), "a finished ramp must stop costing slot acquisitions a lock")

	// An administrator clearing the account drops the ramp with the cooldown.
	end = backoff.begin(openAIAccountModelKey{AccountID: 66, Model: overloadedModel}, 340*time.Second, policy, now).until
	require.Equal(t, 1, backoff.slotLimit(66, 5, end))
	backoff.reset(66)
	require.Equal(t, 5, backoff.slotLimit(66, 5, end))
	require.Equal(t, 1, backoff.begin(openAIAccountModelKey{AccountID: 66, Model: overloadedModel}, 340*time.Second, policy, end.Add(time.Minute)).streak)

	// A zero step restores the full concurrency as soon as the cooldown ends.
	policy.RecoveryStepMinutes = 0
	end = backoff.begin(openAIAccountModelKey{AccountID: 67, Model: overloadedModel}, 340*time.Second, policy, now).until
	require.Equal(t, 5, backoff.slotLimit(67, 5, end))
}

func TestOpenAIOverloadRetryAfterCoolsOnlyTheOverloadedModel(t *testing.T) {
	ctx := context.Background()
	repo := &overloadCooldownRepo{}
	gateway, _, settings := newOverloadCooldownGateway(repo)
	account := overloadedOAuthAccount(64)

	// None of these is an explicit long wait for a known model on an OAuth account.
	apiKeyAccount := overloadedOAuthAccount(70)
	apiKeyAccount.Type = AccountTypeAPIKey
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, []byte(overloadRetryAfter355)))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, []byte(overloadRetryAfter5), overloadedModel))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, []byte(overloadWithoutWaitBody), overloadedModel))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, []byte(slowDownRetryAfter355), overloadedModel))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, apiKeyAccount, 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	require.Empty(t, repo.scopes)

	require.True(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	require.Equal(t, []string{overloadedModel}, repo.scopes)
	require.Equal(t, []string{openAIOverloadCooldownReason}, repo.reasons)
	require.WithinDuration(t, time.Now().Add(355*time.Second), repo.untils[0], 2*time.Second)

	// The wait may arrive as a response header, and a second overload of the
	// same episode keeps the cooldown where it is.
	header := http.Header{"Retry-After": []string{"301"}}
	require.True(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, 503, header, []byte(overloadWithoutWaitBody), overloadedModel))
	require.Equal(t, repo.untils[0], repo.untils[1])

	// What the scheduler and the stale-selection recheck see once it is stored.
	setAccountModelRateLimitSnapshot(account, overloadedModel, repo.untils[0], openAIOverloadCooldownReason, time.Now())
	require.False(t, account.IsSchedulableForModelWithContext(ctx, overloadedModel))
	require.True(t, account.IsSchedulableForModelWithContext(ctx, "gpt-6.1-sol"))
	require.True(t, gateway.OpenAIOverloadPauseActive(ctx, account, overloadedModel))
	require.False(t, gateway.OpenAIOverloadPauseActive(ctx, account, "gpt-6.1-sol"))
	diagnostic, found := account.activeModelRateLimitDiagnostic(ctx, overloadedModel)
	require.True(t, found)
	require.Equal(t, openAIOverloadCooldownReason, diagnostic.Reason)

	// A cooldown that failed to persist is not reported as active, and the
	// next overload of the episode writes it again.
	other := overloadedOAuthAccount(65)
	repo.err = errors.New("unavailable")
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, other, 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	repo.err = nil
	require.True(t, gateway.handleOpenAIAccountUpstreamError(ctx, other, 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	require.Len(t, repo.scopes, 3)

	// Switched off, overloads go back to plain failover.
	require.NoError(t, settings.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{
		OpenAIBackoff: &OpenAIOverloadBackoffSettings{MaxCooldownMinutes: 60, RecoveryStepMinutes: 3},
	}))
	require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, overloadedOAuthAccount(66), 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	require.Len(t, repo.scopes, 3)
}

func TestOpenAIOverloadAtTheLimitCapsTheCooldownAndTellsTheAdministrator(t *testing.T) {
	ctx := context.Background()
	repo := &overloadCooldownRepo{}
	gateway, svc, settings := newOverloadCooldownGateway(repo)
	notices := make(overloadNoticeRecorder, 1)
	svc.SetOpenAIOverloadNotifier(notices)
	// The upstream asks for 355s, more than the five minutes the administrator allows.
	require.NoError(t, settings.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{
		OpenAIBackoff: &OpenAIOverloadBackoffSettings{Enabled: true, MaxCooldownMinutes: 5, RecoveryStepMinutes: 3},
	}))

	require.True(t, gateway.handleOpenAIAccountUpstreamError(ctx, overloadedOAuthAccount(64), 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	require.WithinDuration(t, time.Now().Add(5*time.Minute), repo.untils[0], 2*time.Second)
	select {
	case notice := <-notices:
		require.Equal(t, int64(64), notice.AccountID)
		require.Equal(t, overloadedModel, notice.Model)
		require.Equal(t, 5, notice.CooldownMinutes)
		require.Equal(t, repo.untils[0], notice.Until)
	case <-time.After(2 * time.Second):
		t.Fatal("no notice for an overload at the cooldown limit")
	}

	// Requests still in flight for the same episode do not notify again.
	require.True(t, gateway.handleOpenAIAccountUpstreamError(ctx, overloadedOAuthAccount(64), 503, nil, []byte(overloadRetryAfter355), overloadedModel))
	select {
	case notice := <-notices:
		t.Fatalf("unexpected second notice: %+v", notice)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOpenAIOverloadRampLowersTheSlotLimitUsedForAcquisition(t *testing.T) {
	ctx := context.Background()
	_, svc, _ := newOverloadCooldownGateway(&overloadCooldownRepo{})
	cache := &slotLimitCapturingCache{}
	concurrency := NewConcurrencyService(cache)
	concurrency.SetAccountSlotLimiter(svc.openAIOverloadSlotLimit)

	_, err := concurrency.AcquireAccountSlot(ctx, 64, 5)
	require.NoError(t, err)

	// A cooldown that ended a minute ago: the account is on its first slot.
	policy := OpenAIOverloadBackoffSettings{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: 3}
	svc.openAIOverload.begin(openAIAccountModelKey{AccountID: 64, Model: overloadedModel}, 9*time.Minute, policy, time.Now().Add(-10*time.Minute))
	for _, accountID := range []int64{64, 65} {
		_, err = concurrency.AcquireAccountSlot(ctx, accountID, 5)
		require.NoError(t, err)
	}
	require.Equal(t, []int{5, 1, 5}, cache.limits)

	// Clearing the account's scheduling blocks ends the ramp.
	(&OpenAIGatewayService{rateLimitService: svc}).ClearAccountSchedulingBlock(64)
	_, err = concurrency.AcquireAccountSlot(ctx, 64, 5)
	require.NoError(t, err)
	require.Equal(t, 5, cache.limits[3])
}

func TestOpenAIOverloadBackoffSettingsValidateAndSurviveOlderClients(t *testing.T) {
	ctx := context.Background()
	svc := NewSettingService(newMockSettingRepo(), &config.Config{})
	policy, err := svc.openAIOverloadBackoffPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, OpenAIOverloadBackoffSettings{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: 3}, policy)

	for _, invalid := range []OpenAIOverloadBackoffSettings{
		{Enabled: true, MaxCooldownMinutes: 4, RecoveryStepMinutes: 3},
		{Enabled: true, MaxCooldownMinutes: 181, RecoveryStepMinutes: 3},
		{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: -1},
		{Enabled: true, MaxCooldownMinutes: 60, RecoveryStepMinutes: 61},
	} {
		require.Error(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAIBackoff: &invalid}), "%+v", invalid)
	}

	want := OpenAIOverloadBackoffSettings{Enabled: false, MaxCooldownMinutes: 30, RecoveryStepMinutes: 0}
	require.NoError(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{OpenAIBackoff: &want}))
	policy, err = svc.openAIOverloadBackoffPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, want, policy, "a saved rule must replace the cached one at once")

	// A client that only knows the 529 and 503 rules must not reset this one.
	require.NoError(t, svc.SetOverloadCooldownSettings(ctx, &OverloadCooldownSettings{
		Enabled: true, CooldownMinutes: 12,
		OpenAI503: &OpenAI503Settings{Enabled: true, WindowMinutes: 15, FailureThreshold: 20, CooldownHours: 48},
	}))
	stored, err := svc.GetOverloadCooldownSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, want, *stored.OpenAIBackoff)
}

func TestOpsUpstreamErrorCarriesTheServiceTierSentToThatAccount(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	priority := OpenAIFastTierPriority
	setOpsUpstreamServiceTier(c, &Account{ID: 64, Platform: PlatformOpenAI}, &priority)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 64, UpstreamStatusCode: 503})
	// Failover reached the next account, which failed before its body was prepared.
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 73, UpstreamStatusCode: 401})
	setOpsUpstreamServiceTier(c, &Account{ID: 73, Platform: PlatformOpenAI}, nil)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 73, UpstreamStatusCode: 503})
	// Other platforms have no OpenAI service tier to record.
	setOpsUpstreamServiceTier(c, &Account{ID: 90, Platform: PlatformGrok}, &priority)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 90, UpstreamStatusCode: 503})

	value, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events := value.([]*OpsUpstreamErrorEvent)
	require.Len(t, events, 4)
	tiers := make([]string, len(events))
	for i, event := range events {
		tiers[i] = event.ServiceTier
	}
	require.Equal(t, []string{"priority", "", "none", ""}, tiers)

	// The tier is stored with the attempt, and left out when it is unknown.
	stored, err := json.Marshal(events[:2])
	require.NoError(t, err)
	var persisted []map[string]any
	require.NoError(t, json.Unmarshal(stored, &persisted))
	require.Equal(t, "priority", persisted[0]["service_tier"])
	require.NotContains(t, persisted[1], "service_tier")
}

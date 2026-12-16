//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// capacityTestSessionCache keeps sessions and tokens in memory with the
// admission rule of the Redis cache: a session already on the account is
// always allowed, a new one only below maxSessions.
type capacityTestSessionCache struct {
	SessionLimitCache
	sessions map[int64]map[string]struct{}
	tokens   map[int64]int64
}

func (c *capacityTestSessionCache) RegisterSession(_ context.Context, accountID int64, session string, maxSessions int, _ time.Duration) (bool, error) {
	active := c.sessions[accountID]
	if _, ok := active[session]; !ok && len(active) >= maxSessions {
		return false, nil
	}
	if active == nil {
		active = make(map[string]struct{})
		c.sessions[accountID] = active
	}
	active[session] = struct{}{}
	return true, nil
}

func (c *capacityTestSessionCache) UnregisterSession(_ context.Context, accountID int64, session string) error {
	delete(c.sessions[accountID], session)
	return nil
}

func (c *capacityTestSessionCache) IsSessionActive(_ context.Context, accountID int64, session string) (bool, error) {
	_, ok := c.sessions[accountID][session]
	return ok, nil
}

func (c *capacityTestSessionCache) GetActiveSessionCountBatch(_ context.Context, accountIDs []int64, _ map[int64]time.Duration) (map[int64]int, error) {
	counts := make(map[int64]int, len(accountIDs))
	for _, id := range accountIDs {
		counts[id] = len(c.sessions[id])
	}
	return counts, nil
}

func (c *capacityTestSessionCache) AddInputTokens(_ context.Context, accountID int64, tokens int64) error {
	c.tokens[accountID] += tokens
	return nil
}

func (c *capacityTestSessionCache) GetInputTokensBatch(_ context.Context, accountIDs []int64) (map[int64]int64, error) {
	used := make(map[int64]int64, len(accountIDs))
	for _, id := range accountIDs {
		used[id] = c.tokens[id]
	}
	return used, nil
}

func capacityTestAccount(id int64, priority int, extra map[string]any) Account {
	return Account{
		ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Schedulable: true, Concurrency: 5, Priority: priority, Extra: extra,
	}
}

func newCapacityTestGateway(accounts ...Account) (*OpenAIGatewayService, *capacityTestSessionCache) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	cfg := &config.Config{}
	cfg.Gateway.Scheduling.LoadBatchEnabled = false
	sessions := &capacityTestSessionCache{sessions: make(map[int64]map[string]struct{}), tokens: make(map[int64]int64)}
	concurrency := NewConcurrencyService(schedulerTestConcurrencyCache{})
	concurrency.SetSessionLimitCache(sessions)
	return &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              &schedulerTestGatewayCache{},
		cfg:                cfg,
		concurrencyService: concurrency,
	}, sessions
}

// selectForSession schedules one request of the session and frees its slot, so
// only the capacity limits decide where the next one lands. failed lists the
// accounts that already failed this request.
func selectForSession(t *testing.T, svc *OpenAIGatewayService, session string, failed ...int64) (int64, error) {
	t.Helper()
	groupID := int64(92001)
	var excluded map[int64]struct{}
	for _, id := range failed {
		if excluded == nil {
			excluded = make(map[int64]struct{})
		}
		excluded[id] = struct{}{}
	}
	selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", session, "gpt-5.4", excluded, OpenAIUpstreamTransportAny, false)
	if err != nil {
		return 0, err
	}
	require.NotNil(t, selection)
	require.NotNil(t, selection.Account)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	return selection.Account.ID, nil
}

func TestSessionLimitSendsNewSessionsOnAndRefusesThemWhenThePoolIsFull(t *testing.T) {
	svc, _ := newCapacityTestGateway(
		capacityTestAccount(1, 0, map[string]any{"max_sessions": 2}),
		capacityTestAccount(2, 1, map[string]any{"max_sessions": 1}),
	)

	for _, session := range []string{"s1", "s2"} {
		account, err := selectForSession(t, svc, session)
		require.NoError(t, err)
		require.Equal(t, int64(1), account, "the preferred account has room for %s", session)
	}
	account, err := selectForSession(t, svc, "s3")
	require.NoError(t, err)
	require.Equal(t, int64(2), account, "a full account passes a new session on")

	_, err = selectForSession(t, svc, "s4")
	require.ErrorIs(t, err, ErrAccountSessionCapacityFull)
	require.ErrorIs(t, err, ErrNoAvailableAccounts, "handlers recognise the failure as a selection failure")

	for session, want := range map[string]int64{"s1": 1, "s2": 1, "s3": 2} {
		account, err := selectForSession(t, svc, session)
		require.NoError(t, err, "a session already on a full account keeps running")
		require.Equal(t, want, account)
	}

	// The refused session was not counted anywhere, so it gets in as soon as a
	// session ends.
	svc.concurrencyService.ForgetAccountSession(context.Background(), 2, "s3")
	account, err = selectForSession(t, svc, "s4")
	require.NoError(t, err)
	require.Equal(t, int64(2), account)
}

func TestSessionThatFailsOverFreesItsPlaceOnTheFailedAccount(t *testing.T) {
	svc, sessions := newCapacityTestGateway(
		capacityTestAccount(1, 0, map[string]any{"max_sessions": 1}),
		capacityTestAccount(2, 1, map[string]any{"max_sessions": 1}),
	)

	account, err := selectForSession(t, svc, "s1")
	require.NoError(t, err)
	require.Equal(t, int64(1), account)

	account, err = selectForSession(t, svc, "s1", 1)
	require.NoError(t, err)
	require.Equal(t, int64(2), account)
	require.Empty(t, sessions.sessions[1], "the session moved, it must not hold a place on both accounts")

	account, err = selectForSession(t, svc, "s2")
	require.NoError(t, err)
	require.Equal(t, int64(1), account)
}

func TestInputTokenLimitRefusesOnlyNewSessions(t *testing.T) {
	svc, _ := newCapacityTestGateway(
		capacityTestAccount(1, 0, map[string]any{"input_token_window_limit": 1000}),
		capacityTestAccount(2, 1, map[string]any{"input_token_window_limit": 1000}),
	)
	ctx := context.Background()
	first := capacityTestAccount(1, 0, nil)
	second := capacityTestAccount(2, 1, nil)

	account, err := selectForSession(t, svc, "s1")
	require.NoError(t, err)
	require.Equal(t, int64(1), account)

	svc.concurrencyService.RecordAccountInputTokens(ctx, &first, 999)
	account, err = selectForSession(t, svc, "s2")
	require.NoError(t, err)
	require.Equal(t, int64(1), account, "below the limit the account still takes new sessions")

	svc.concurrencyService.RecordAccountInputTokens(ctx, &first, 1)
	account, err = selectForSession(t, svc, "s3")
	require.NoError(t, err)
	require.Equal(t, int64(2), account, "at the limit a new session goes elsewhere")

	account, err = selectForSession(t, svc, "s1")
	require.NoError(t, err)
	require.Equal(t, int64(1), account, "a session already on the account is not cut off")

	svc.concurrencyService.RecordAccountInputTokens(ctx, &second, 5000)
	_, err = selectForSession(t, svc, "s4")
	require.ErrorIs(t, err, ErrAccountSessionCapacityFull)
}

func TestAccountsWithoutLimitsAreCountedAndNeverRefuse(t *testing.T) {
	svc, _ := newCapacityTestGateway(capacityTestAccount(1, 0, nil))
	ctx := context.Background()
	account := capacityTestAccount(1, 0, nil)

	for _, session := range []string{"a", "b", "c", "a"} {
		_, err := selectForSession(t, svc, session)
		require.NoError(t, err)
	}
	svc.concurrencyService.RecordAccountInputTokens(ctx, &account, 1200)
	svc.concurrencyService.RecordAccountInputTokens(ctx, &account, 300)

	loads := svc.concurrencyService.AccountSessionLoads(ctx, []Account{account})
	require.Equal(t, AccountSessionLoad{ActiveSessions: 3, InputTokens: 1500}, loads[1])
}

func TestSessionCapacityAppliesOnlyToOpenAIOAuthAccounts(t *testing.T) {
	apiKey := capacityTestAccount(1, 0, map[string]any{"max_sessions": 1, "input_token_window_limit": 10})
	apiKey.Type = AccountTypeAPIKey
	svc, sessions := newCapacityTestGateway(apiKey)
	ctx := context.Background()

	svc.concurrencyService.RecordAccountInputTokens(ctx, &apiKey, 500)
	for _, session := range []string{"s1", "s2"} {
		account, err := selectForSession(t, svc, session)
		require.NoError(t, err)
		require.Equal(t, int64(1), account)
	}
	require.Empty(t, sessions.sessions)
	require.Empty(t, sessions.tokens)
	require.Empty(t, svc.concurrencyService.AccountSessionLoads(ctx, []Account{apiKey}))
}

func TestRequestPinnedToAnAccountIsAdmittedOverItsLimits(t *testing.T) {
	svc, _ := newCapacityTestGateway()
	ctx := context.Background()
	account := capacityTestAccount(1, 0, map[string]any{"max_sessions": 1, "input_token_window_limit": 100})
	concurrency := svc.concurrencyService

	require.True(t, concurrency.AdmitAccountSession(ctx, &account, "s1", false))
	concurrency.RecordAccountInputTokens(ctx, &account, 100)
	require.False(t, concurrency.AdmitAccountSession(ctx, &account, "s2", false))

	// Only this account holds the response the request continues.
	require.True(t, concurrency.AdmitAccountSession(ctx, &account, "s2", true))
	require.True(t, concurrency.AdmitAccountSession(ctx, &account, "s2", false), "once admitted the session stays")
}

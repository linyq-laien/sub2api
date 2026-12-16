package service

import (
	"context"
	"errors"
	"math"
	"time"
)

// AccountInputTokenWindow is the span an account's input token limit is
// measured over.
const AccountInputTokenWindow = 10 * time.Minute

// ErrAccountSessionCapacityFull marks a selection that ran out of accounts
// because the remaining ones were at their session or input token limit. It is
// always joined with ErrNoAvailableAccounts.
var ErrAccountSessionCapacityFull = errors.New("accounts at session capacity")

// AccountSessionLoad is an account's live load, the values its capacity limits
// are compared against.
type AccountSessionLoad struct {
	ActiveSessions int
	InputTokens    int64 // new input tokens over AccountInputTokenWindow
}

// tracksSessionCapacity reports whether sessions and input tokens are counted
// for the account. They are counted with or without limits, so an administrator
// can read the load before choosing them.
func (a *Account) tracksSessionCapacity() bool {
	return a != nil && a.IsOpenAIOAuth()
}

func (a *Account) sessionIdleTimeout() time.Duration {
	return time.Duration(a.GetSessionIdleTimeoutMinutes()) * time.Minute
}

// SetSessionLimitCache sets the store session and input token counts live in.
// It is set once while the services are wired, before any request runs.
func (s *ConcurrencyService) SetSessionLimitCache(cache SessionLimitCache) {
	s.sessionLimits = cache
}

// AdmitAccountSession counts the session on the account and reports whether the
// account may serve it. A session already active on the account is always
// admitted. A new one is refused while the account is at its session limit, or
// took its input token limit within AccountInputTokenWindow. pinned admits a
// request that continues a response only this account holds.
//
// Counting is best effort: without a session hash or when the store fails, the
// session is admitted.
func (s *ConcurrencyService) AdmitAccountSession(ctx context.Context, account *Account, sessionHash string, pinned bool) bool {
	if s == nil || s.sessionLimits == nil || sessionHash == "" || !account.tracksSessionCapacity() {
		return true
	}
	maxSessions := account.GetMaxSessions()
	if pinned || maxSessions <= 0 {
		maxSessions = math.MaxInt32
	}
	if limit := account.GetInputTokenWindowLimit(); limit > 0 && !pinned {
		used, err := s.sessionLimits.GetInputTokensBatch(ctx, []int64{account.ID})
		if err == nil && used[account.ID] >= limit {
			if active, err := s.sessionLimits.IsSessionActive(ctx, account.ID, sessionHash); err == nil && !active {
				return false
			}
		}
	}
	allowed, err := s.sessionLimits.RegisterSession(ctx, account.ID, sessionHash, maxSessions, account.sessionIdleTimeout())
	return err != nil || allowed
}

// ForgetAccountSession stops counting the session on an account it left, e.g.
// one that failed the request before another account took it over.
func (s *ConcurrencyService) ForgetAccountSession(ctx context.Context, accountID int64, sessionHash string) {
	if s == nil || s.sessionLimits == nil || sessionHash == "" || accountID <= 0 {
		return
	}
	_ = s.sessionLimits.UnregisterSession(ctx, accountID, sessionHash)
}

// RecordAccountInputTokens adds the new input tokens of a finished request to
// the account's window.
func (s *ConcurrencyService) RecordAccountInputTokens(ctx context.Context, account *Account, tokens int) {
	if s == nil || s.sessionLimits == nil || tokens <= 0 || !account.tracksSessionCapacity() {
		return
	}
	_ = s.sessionLimits.AddInputTokens(ctx, account.ID, int64(tokens))
}

// AccountSessionLoads returns the live load of the accounts whose sessions are
// counted. Accounts that are not counted, or whose lookup failed, are absent.
func (s *ConcurrencyService) AccountSessionLoads(ctx context.Context, accounts []Account) map[int64]AccountSessionLoad {
	if s == nil || s.sessionLimits == nil {
		return nil
	}
	ids := make([]int64, 0, len(accounts))
	idle := make(map[int64]time.Duration, len(accounts))
	for i := range accounts {
		if a := &accounts[i]; a.tracksSessionCapacity() {
			ids = append(ids, a.ID)
			idle[a.ID] = a.sessionIdleTimeout()
		}
	}
	if len(ids) == 0 {
		return nil
	}
	sessions, err := s.sessionLimits.GetActiveSessionCountBatch(ctx, ids, idle)
	if err != nil {
		return nil
	}
	tokens, err := s.sessionLimits.GetInputTokensBatch(ctx, ids)
	if err != nil {
		return nil
	}
	loads := make(map[int64]AccountSessionLoad, len(ids))
	for _, id := range ids {
		active, counted := sessions[id]
		if !counted {
			continue
		}
		loads[id] = AccountSessionLoad{ActiveSessions: active, InputTokens: tokens[id]}
	}
	return loads
}

package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const openAI503PauseReason = "openai_oauth_503_overload"

type openAI503Counter interface {
	RecordOpenAI503(ctx context.Context, accountID int64, requestID string, windowMinutes, threshold int) (int64, error)
}

type overloadTurnKey struct{}

// The first WS turn may be replayed over HTTP. Give it the same identity as
// the initial request, but keep subsequent turns on the socket independent.
func withOverloadTurn(ctx context.Context, turn int) context.Context {
	if turn <= 1 {
		return ctx
	}
	return context.WithValue(ctx, overloadTurnKey{}, turn)
}

func openAI503Paused(a *Account) bool {
	if a == nil || !a.IsOpenAIOAuth() || a.TempUnschedulableUntil == nil || !time.Now().Before(*a.TempUnschedulableUntil) {
		return false
	}
	var state TempUnschedState
	return json.Unmarshal([]byte(a.TempUnschedulableReason), &state) == nil && state.MatchedKeyword == openAI503PauseReason
}

// observeOpenAI503 runs only for upstream capacity signals. It is independent
// of Ops logging and observes the account that actually failed, even if a
// later attempt succeeds. Background tasks do not have a gateway request ID.
func (s *RateLimitService) observeOpenAI503(ctx context.Context, a *Account, status int, body []byte) bool {
	if s == nil || s.settingService == nil || s.accountRepo == nil || ctx == nil || a == nil || a.ID <= 0 || !a.IsOpenAIOAuth() || status != http.StatusServiceUnavailable {
		return false
	}
	if openAIStreamFailedEventErrorCode(body) == "slow_down" {
		return false
	}
	if openAI503Paused(a) {
		return true
	}
	requestID, _ := ctx.Value(ctxkey.ClientRequestID).(string)
	if requestID == "" {
		return false
	}
	if turn, _ := ctx.Value(overloadTurnKey{}).(int); turn > 1 {
		requestID += ":turn:" + strconv.Itoa(turn)
	}
	counter, ok := s.tempUnschedCache.(openAI503Counter)
	if !ok {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	p, err := s.settingService.openAI503Policy(stateCtx)
	if err != nil {
		slog.Warn("openai_503_settings_failed", "account_id", a.ID, "error", err)
		return false
	}
	if !p.Enabled {
		return false
	}
	count, err := counter.RecordOpenAI503(stateCtx, a.ID, requestID, p.WindowMinutes, p.FailureThreshold)
	if err != nil {
		slog.Warn("openai_503_count_failed", "account_id", a.ID, "error", err)
		return false
	}
	if count < int64(p.FailureThreshold) {
		return false
	}
	now := time.Now()
	until := now.Add(time.Duration(p.CooldownHours) * time.Hour)
	state := &TempUnschedState{
		UntilUnix: until.Unix(), TriggeredAtUnix: now.Unix(), Scope: TempUnschedScopeAccount,
		StatusCode: status, MatchedKeyword: openAI503PauseReason, RuleIndex: -1,
		ErrorMessage: "OpenAI OAuth: repeated upstream 503 (server_is_overloaded)",
		TriggerCount: count, TriggerThreshold: p.FailureThreshold, TriggerWindowMinutes: p.WindowMinutes,
	}
	reason, _ := json.Marshal(state)
	if err := s.accountRepo.SetTempUnschedulable(stateCtx, a.ID, until, string(reason)); err != nil {
		slog.Warn("openai_503_pause_failed", "account_id", a.ID, "error", err)
		return false
	}
	s.notifyAccountSchedulingBlocked(a, until, openAI503PauseReason)
	if err := s.tempUnschedCache.SetTempUnsched(stateCtx, a.ID, state); err != nil {
		slog.Warn("openai_503_pause_cache_failed", "account_id", a.ID, "error", err)
	}
	slog.Warn("openai_503_account_paused", "account_id", a.ID, "requests", count, "window_minutes", p.WindowMinutes, "until", until)
	return true
}

// OpenAIOverloadPauseActive rechecks stale selections after waiting for a slot
// or starting a new turn on a connection pinned before the pause: the account
// may have been paused for repeated 503s, or the requested model cooled on the
// upstream's Retry-After, since it was selected.
func (s *OpenAIGatewayService) OpenAIOverloadPauseActive(ctx context.Context, account *Account, requestedModel string) bool {
	if s == nil || account == nil || !account.IsOpenAIOAuth() {
		return false
	}
	if openAI503Paused(account) || openAIOverloadModelCooling(ctx, account, requestedModel) {
		return true
	}
	if s.schedulerSnapshot != nil {
		fresh, err := s.schedulerSnapshot.GetAccount(ctx, account.ID)
		if err == nil && fresh != nil {
			return openAI503Paused(fresh) || openAIOverloadModelCooling(ctx, fresh, requestedModel)
		}
	}
	if s.rateLimitService != nil && s.rateLimitService.tempUnschedCache != nil {
		state, err := s.rateLimitService.tempUnschedCache.GetTempUnsched(ctx, account.ID)
		return err == nil && state != nil && state.MatchedKeyword == openAI503PauseReason && state.UntilUnix > time.Now().Unix()
	}
	return false
}

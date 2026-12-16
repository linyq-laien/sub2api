package service

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// openAIOverloadCooldownReason marks a model cooldown that an OpenAI OAuth
// upstream asked for: server_is_overloaded with a Retry-After longer than the
// same-account replay window.
const openAIOverloadCooldownReason = "openai_overload_retry_after"

// openAIOverloadEpisodeLimit bounds the escalation memory. Episodes whose
// streak has expired are dropped before the map grows past it.
const openAIOverloadEpisodeLimit = 4096

// OpenAIOverloadNotice describes an account model that overloaded again while
// its cooldown was already at the configured limit. Longer pauses are left to
// the administrator, so the gateway only reports it.
type OpenAIOverloadNotice struct {
	AccountID       int64
	AccountName     string
	Model           string
	Streak          int
	CooldownMinutes int
	Until           time.Time
}

// OpenAIOverloadNotifier delivers OpenAIOverloadNotice to administrators.
type OpenAIOverloadNotifier interface {
	NotifyOpenAIOverloadAtLimit(ctx context.Context, notice OpenAIOverloadNotice)
}

type openAIOverloadEpisode struct {
	until  time.Time // end of the latest cooldown
	streak int       // cooldowns in a row, each starting within the limit of the previous end
}

type openAIOverloadRecovery struct {
	from time.Time     // end of the cooldown; concurrency restarts at one slot here
	step time.Duration // time before each further slot returns
}

type openAIOverloadCooldown struct {
	until   time.Time
	streak  int
	started bool // false when an earlier request already started this cooldown
	atLimit bool
}

// openAIOverloadBackoff holds what the persisted cooldown cannot express: how
// often a model overloaded in a row and how far an account has ramped back up.
// It is process-local. A restart forgets the streak and a ramp in progress; the
// cooldown itself lives in the account's model rate limits.
type openAIOverloadBackoff struct {
	mu       sync.Mutex
	episodes map[openAIAccountModelKey]openAIOverloadEpisode
	recovery map[int64]openAIOverloadRecovery
	// recovering mirrors len(recovery) so slot acquisitions for accounts that
	// never overloaded skip the lock.
	recovering atomic.Int32
}

// begin starts a cooldown for the model, or returns the running one. The first
// cooldown lasts as long as the upstream asked; each repeat within the limit of
// the previous end doubles it, up to the limit.
func (b *openAIOverloadBackoff) begin(key openAIAccountModelKey, retryAfter time.Duration, policy OpenAIOverloadBackoffSettings, now time.Time) openAIOverloadCooldown {
	limit := time.Duration(policy.MaxCooldownMinutes) * time.Minute
	b.mu.Lock()
	defer b.mu.Unlock()

	previous, seen := b.episodes[key]
	if seen && now.Before(previous.until) {
		// Requests dispatched before the cooldown report the same overload.
		return openAIOverloadCooldown{until: previous.until, streak: previous.streak}
	}
	streak := 1
	if seen && now.Sub(previous.until) <= limit {
		streak = previous.streak + 1
	}
	cooldown := retryAfter
	for i := 1; i < streak && cooldown < limit; i++ {
		cooldown *= 2
	}
	atLimit := cooldown >= limit
	if atLimit {
		cooldown = limit
	}
	until := now.Add(cooldown)

	if b.episodes == nil {
		b.episodes = make(map[openAIAccountModelKey]openAIOverloadEpisode)
	}
	if len(b.episodes) >= openAIOverloadEpisodeLimit {
		for stale, episode := range b.episodes {
			if now.Sub(episode.until) > limit {
				delete(b.episodes, stale)
			}
		}
	}
	b.episodes[key] = openAIOverloadEpisode{until: until, streak: streak}

	if step := time.Duration(policy.RecoveryStepMinutes) * time.Minute; step > 0 {
		current, recovering := b.recovery[key.AccountID]
		if !recovering || until.After(current.from) {
			if b.recovery == nil {
				b.recovery = make(map[int64]openAIOverloadRecovery)
			}
			b.recovery[key.AccountID] = openAIOverloadRecovery{from: until, step: step}
			if !recovering {
				b.recovering.Add(1)
			}
		}
	}
	return openAIOverloadCooldown{until: until, streak: streak, started: true, atLimit: atLimit}
}

// slotLimit returns the concurrency the account may use at now. While a model
// is cooling the scheduler already withholds it, so the account keeps its full
// concurrency for other models. Once the cooldown ends the account restarts at
// one slot and gains one more per step until maxConcurrency is back.
func (b *openAIOverloadBackoff) slotLimit(accountID int64, maxConcurrency int, now time.Time) int {
	if maxConcurrency <= 1 {
		return maxConcurrency
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	recovery, ok := b.recovery[accountID]
	if !ok || now.Before(recovery.from) {
		return maxConcurrency
	}
	if allowed := 1 + int(now.Sub(recovery.from)/recovery.step); allowed < maxConcurrency {
		return allowed
	}
	delete(b.recovery, accountID)
	b.recovering.Add(-1)
	return maxConcurrency
}

// reset forgets the account's streaks and ramp.
func (b *openAIOverloadBackoff) reset(accountID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.recovery[accountID]; ok {
		delete(b.recovery, accountID)
		b.recovering.Add(-1)
	}
	for key := range b.episodes {
		if key.AccountID == accountID {
			delete(b.episodes, key)
		}
	}
}

// SetOpenAIOverloadNotifier sets who is told about overloads at the cooldown limit.
func (s *RateLimitService) SetOpenAIOverloadNotifier(notifier OpenAIOverloadNotifier) {
	s.openAIOverloadNotifier = notifier
}

// openAIOverloadSlotLimit is the ConcurrencyService limiter: it lowers the
// concurrency of an account that is ramping back up after an overload cooldown.
func (s *RateLimitService) openAIOverloadSlotLimit(accountID int64, maxConcurrency int) int {
	if s == nil || s.openAIOverload.recovering.Load() == 0 {
		return maxConcurrency
	}
	return s.openAIOverload.slotLimit(accountID, maxConcurrency, time.Now())
}

// resetOpenAIOverloadBackoff runs when an administrator clears the account's
// scheduling blocks: the cooldown is gone, so its streak and ramp go with it.
func (s *RateLimitService) resetOpenAIOverloadBackoff(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.openAIOverload.reset(accountID)
}

// cooldownOpenAIOverloadedModel honors the wait an OpenAI OAuth upstream
// attached to server_is_overloaded. Waits short enough for the same-account
// replay are left to it. A longer wait cools only the overloaded model on this
// account: the scheduler stops offering it, failover no longer lands on it, and
// once every account is cooling the client gets the remaining time instead of
// another upstream attempt. It reports whether the model is cooling.
func (s *RateLimitService) cooldownOpenAIOverloadedModel(ctx context.Context, account *Account, headers http.Header, body []byte, model string) bool {
	if s == nil || s.settingService == nil || s.accountRepo == nil || account == nil || !account.IsOpenAIOAuth() {
		return false
	}
	if openAIStreamFailedEventErrorCode(body) != "server_is_overloaded" {
		return false
	}
	retryAfter, ok := parseUpstreamRetryAfterDelay(headers, body)
	if !ok || openAICapacityShedAllowsSameAccountRetry(retryAfter) {
		return false
	}
	model = strings.TrimSpace(model)
	key, ok := openAIAccountModelTransientKey(account.ID, model)
	if !ok {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	policy, err := s.settingService.openAIOverloadBackoffPolicy(stateCtx)
	if err != nil {
		slog.Warn("openai_overload_backoff_settings_failed", "account_id", account.ID, "error", err)
		return false
	}
	if !policy.Enabled {
		return false
	}

	cooldown := s.openAIOverload.begin(key, retryAfter, policy, time.Now())
	// Written for every overload of the episode, not only the first: the
	// requests already in flight are few, and it repairs a cooldown that failed
	// to persist or was removed without resetting the backoff.
	if err := s.accountRepo.SetModelRateLimit(stateCtx, account.ID, model, cooldown.until, openAIOverloadCooldownReason); err != nil {
		slog.Warn("openai_overload_cooldown_failed", "account_id", account.ID, "model", model, "error", err)
		return false
	}
	if !cooldown.started {
		return true
	}
	slog.Warn("openai_overload_model_cooled",
		"account_id", account.ID,
		"model", model,
		"retry_after", retryAfter.Round(time.Second).String(),
		"streak", cooldown.streak,
		"until", cooldown.until,
		"at_limit", cooldown.atLimit,
	)
	if cooldown.atLimit && s.openAIOverloadNotifier != nil {
		notice := OpenAIOverloadNotice{
			AccountID:       account.ID,
			AccountName:     account.Name,
			Model:           model,
			Streak:          cooldown.streak,
			CooldownMinutes: policy.MaxCooldownMinutes,
			Until:           cooldown.until,
		}
		go s.openAIOverloadNotifier.NotifyOpenAIOverloadAtLimit(context.WithoutCancel(ctx), notice)
	}
	return true
}

// openAIOverloadModelCooling reports whether the account is cooling the
// requested model because the upstream reported it overloaded.
func openAIOverloadModelCooling(ctx context.Context, account *Account, requestedModel string) bool {
	if account == nil || strings.TrimSpace(requestedModel) == "" {
		return false
	}
	for _, key := range account.modelRateLimitKeysForRequest(ctx, requestedModel) {
		if account.modelRateLimitReason(key) == openAIOverloadCooldownReason && account.isRateLimitActiveForKey(key) {
			return true
		}
	}
	return false
}

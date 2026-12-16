package service

import (
	"context"
	"sort"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Terminal and upstream outcomes are separate: a successful failover can
// contribute to both. SLA failures omit business limits, just like overview.
type OpsTrafficMetrics struct {
	Success       int64      `json:"success"`
	Failed        int64      `json:"failed"`
	SLAFailed     int64      `json:"sla_failed"`
	AvgDurationMs *int64     `json:"avg_duration_ms"`
	AvgTTFTMs     *int64     `json:"avg_ttft_ms"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastFailureAt *time.Time `json:"last_failure_at"`
	LastFailureID *int64     `json:"last_failure_id"`
	Final502      int64      `json:"final_502"`
	Final503      int64      `json:"final_503"`
	Upstream502   int64      `json:"upstream_502"`
	Upstream503   int64      `json:"upstream_503"`
	Affected502   int64      `json:"affected_502"`
	Affected503   int64      `json:"affected_503"`
	Last502At     *time.Time `json:"last_502_at,omitempty"`
	Last503At     *time.Time `json:"last_503_at,omitempty"`
	Last502ID     *int64     `json:"last_502_id,omitempty"`
	Last503ID     *int64     `json:"last_503_id,omitempty"`
}

type OpsTrafficBucket struct {
	AccountID int64
	Model     string
	OpsTrafficMetrics
}

type OpsAccountTraffic struct {
	AccountID   int64      `json:"account_id"`
	AccountName string     `json:"account_name"`
	Concurrency int        `json:"concurrency"`
	InUse       *int       `json:"in_use"`
	State       string     `json:"state"`
	PauseUntil  *time.Time `json:"pause_until,omitempty"`
	// Live load against the account's capacity limits. The two counts are null
	// for accounts whose sessions are not counted; a limit of 0 means none.
	ActiveSessions  *int   `json:"active_sessions"`
	MaxSessions     int    `json:"max_sessions"`
	InputTokens10m  *int64 `json:"input_tokens_10m"`
	InputTokenLimit int64  `json:"input_token_limit"`
	OpsTrafficMetrics
}

type OpsModelTraffic struct {
	Model          string     `json:"model"`
	MappedModel    string     `json:"mapped_model,omitempty"`
	CooldownUntil  *time.Time `json:"cooldown_until,omitempty"`
	RuntimeBlocked bool       `json:"runtime_blocked,omitempty"`
	OpsTrafficMetrics
}

func (s *OpsService) validateTrafficScope(ctx context.Context, filter *OpsDashboardFilter) error {
	if err := s.RequireMonitoringEnabled(ctx); err != nil {
		return err
	}
	if filter == nil || filter.StartTime.IsZero() || !filter.StartTime.Before(filter.EndTime) || filter.EndTime.Sub(filter.StartTime) > 30*24*time.Hour {
		return infraerrors.BadRequest("OPS_TIME_RANGE_INVALID", "Invalid time range")
	}
	if !isConcreteRequestPlatform(filter.Platform) || (filter.GroupID != nil && *filter.GroupID <= 0) {
		return infraerrors.BadRequest("OPS_SCOPE_INVALID", "Invalid account scope")
	}
	if s.opsRepo == nil || s.accountRepo == nil {
		return infraerrors.ServiceUnavailable("OPS_REPO_UNAVAILABLE", "Ops repository not available")
	}
	return nil
}

func (s *OpsService) GetAccountTraffic(ctx context.Context, filter *OpsDashboardFilter) ([]OpsAccountTraffic, error) {
	if err := s.validateTrafficScope(ctx, filter); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	accounts, err := s.listAllAccountsForOps(ctx, filter.Platform, filter.GroupID)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return []OpsAccountTraffic{}, nil
	}
	ids := make([]int64, len(accounts))
	byID := make(map[int64]*Account, len(accounts))
	for i := range accounts {
		ids[i] = accounts[i].ID
		byID[ids[i]] = &accounts[i]
	}
	buckets, err := s.opsRepo.GetAccountTraffic(ctx, filter, ids, false)
	if err != nil {
		return nil, err
	}
	var loads map[int64]*AccountLoadInfo
	var sessionLoads map[int64]AccountSessionLoad
	if s.IsRealtimeMonitoringEnabled(ctx) {
		loads = s.getAccountsLoadMapBestEffort(ctx, accounts)
		sessionLoads = s.concurrencyService.AccountSessionLoads(ctx, accounts)
	}
	rows := make([]OpsAccountTraffic, len(buckets))
	for i := range buckets {
		b := &buckets[i]
		a := byID[b.AccountID]
		row := &rows[i]
		row.AccountID, row.AccountName, row.Concurrency = a.ID, a.Name, a.Concurrency
		row.OpsTrafficMetrics = b.OpsTrafficMetrics
		if load := loads[a.ID]; load != nil {
			row.InUse = &load.CurrentConcurrency
		}
		if load, counted := sessionLoads[a.ID]; counted {
			row.ActiveSessions, row.InputTokens10m = &load.ActiveSessions, &load.InputTokens
			row.MaxSessions, row.InputTokenLimit = a.GetMaxSessions(), a.GetInputTokenWindowLimit()
		}
		switch {
		case openAI503Paused(a):
			row.State, row.PauseUntil = "paused_503", a.TempUnschedulableUntil
		case a.TempUnschedulableUntil != nil && time.Now().Before(*a.TempUnschedulableUntil):
			row.State, row.PauseUntil = "paused", a.TempUnschedulableUntil
		case a.IsRateLimited():
			row.State, row.PauseUntil = "limited", a.RateLimitResetAt
		case a.IsOverloaded():
			row.State, row.PauseUntil = "paused", a.OverloadUntil
		case !a.IsSchedulable():
			row.State = "disabled"
		default:
			row.State = "enabled"
			if a.IsOpenAI() {
				if block := s.openAIGatewayService.peekOpenAIAccountRuntimeBlock(a); block.blocked {
					row.State, row.PauseUntil = "paused", &block.until
				}
			}
		}
	}
	return rows, nil
}

func (s *OpsService) GetAccountModelTraffic(ctx context.Context, filter *OpsDashboardFilter, accountID int64) ([]OpsModelTraffic, error) {
	if err := s.validateTrafficScope(ctx, filter); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	a, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if a.Platform != filter.Platform || (filter.GroupID != nil && !a.matchesSchedulingGroup(filter.GroupID)) {
		return nil, ErrAccountNotFound
	}
	buckets, err := s.opsRepo.GetAccountTraffic(ctx, filter, []int64{accountID}, true)
	if err != nil {
		return nil, err
	}
	return s.accountModelRows(ctx, a, buckets), nil
}

// Never probe the provider from the dashboard. A configured but idle model
// must remain distinguishable from an observed healthy model.
func (s *OpsService) accountModelRows(ctx context.Context, a *Account, buckets []OpsTrafficBucket) []OpsModelTraffic {
	a.PrepareSharedSnapshot()
	rows := make([]OpsModelTraffic, 0, len(buckets))
	seen := make(map[string]bool, len(buckets))
	add := func(name string, metrics OpsTrafficMetrics) {
		if seen[name] {
			return
		}
		seen[name] = true
		row := OpsModelTraffic{Model: name, OpsTrafficMetrics: metrics}
		if name != "" {
			if mapped := canonicalOpenAIAccountSchedulingModel(a, name); mapped != name {
				row.MappedModel = mapped
			}
			if limit, ok := a.activeModelRateLimitDiagnostic(ctx, name); ok {
				row.CooldownUntil = a.modelRateLimitResetAt(limit.Scope)
			}
			row.RuntimeBlocked = a.IsOpenAI() && s.openAIGatewayService.isOpenAIAccountModelRuntimeBlocked(a, name)
		}
		rows = append(rows, row)
	}
	for i := range buckets {
		add(buckets[i].Model, buckets[i].OpsTrafficMetrics)
	}
	candidate := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] && !strings.Contains(name, "*") && a.IsModelSupported(name) {
			add(name, OpsTrafficMetrics{})
		}
	}
	for name := range a.GetModelMapping() {
		candidate(name)
	}
	if snap := a.GetUpstreamModelMetadataSnapshot(); snap != nil {
		for name := range snap.Models {
			candidate(name)
		}
	}
	switch a.Platform {
	case PlatformOpenAI, PlatformGrok, PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformOpenCodeGo, PlatformTypeSafe:
		for _, name := range defaultModelsListCandidateIDs(a.Platform) {
			candidate(name)
		}
	case PlatformOllamaCloud:
		for _, name := range a.GetOllamaCloudOutboundModels() {
			candidate(name)
		}
	default:
		candidate(a.providerDefaultTestModel())
	}
	sort.Slice(rows, func(i, j int) bool {
		left, right := &rows[i], &rows[j]
		x, y := left.Success+left.Failed, right.Success+right.Failed
		if x != y {
			return x > y
		}
		return left.Model < right.Model
	})
	return rows
}

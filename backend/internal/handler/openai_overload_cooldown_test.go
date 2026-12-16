//go:build unit

package handler

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const overloadCooldownRequestBody = `{"model":"gpt-6.3-astra","stream":false,"input":"hello"}`

type overloadCooldownSettingRepo struct{ service.SettingRepository }

func (overloadCooldownSettingRepo) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

// overloadCooldownAccountRepo stores model cooldowns on the accounts that the
// scheduler and the availability diagnosis read back.
type overloadCooldownAccountRepo struct {
	openAIImagesSizeRoutingAccountRepo
}

func (r overloadCooldownAccountRepo) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	for i := range r.accounts {
		if r.accounts[i].ID != id {
			continue
		}
		r.accounts[i].Extra = map[string]any{"model_rate_limits": map[string]any{scope: map[string]any{
			"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
			"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
			"reason":              reason[0],
		}}}
	}
	return nil
}

func newOpenAIOverloadCooldownTestHandler(t *testing.T, upstream service.HTTPUpstream) *OpenAIGatewayHandler {
	t.Helper()
	accounts := make([]service.Account, 2)
	for i := range accounts {
		accounts[i] = service.Account{
			ID:          int64(i + 1),
			Name:        "overload-account-" + strconv.Itoa(i+1),
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Priority:    i,
			Credentials: map[string]any{"access_token": "token-" + strconv.Itoa(i+1)},
		}
	}
	repo := overloadCooldownAccountRepo{openAIImagesSizeRoutingAccountRepo{openAIImagesFailoverAccountRepo{accounts: accounts}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	rateLimit := service.NewRateLimitService(repo, nil, cfg, nil, nil)
	rateLimit.SetSettingService(service.NewSettingService(overloadCooldownSettingRepo{}, cfg))
	gatewayService := service.NewOpenAIGatewayService(
		repo,
		nil, nil, nil, nil, nil, nil,
		cfg,
		nil, nil, nil,
		rateLimit,
		nil,
		upstream,
		nil, nil, nil, nil, nil, nil, nil, nil,
	)
	billingService := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingService.Stop)
	handler := NewOpenAIGatewayHandler(
		gatewayService,
		service.NewConcurrencyService(nil),
		billingService,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil,
		cfg,
	)
	handler.maxAccountSwitches = 10
	return handler
}

// The 16 December incident in miniature: every account answers with
// server_is_overloaded and a wait of several minutes. Each account is asked
// once, then the gateway stops sending and tells clients when to come back.
func TestOpenAIGatewayHandlerResponses_OverloadRetryAfterStopsFurtherUpstreamAttempts(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := newAstraProCapturedUpstream(
		capacityShedSSEOverloadResponse("315"),
		capacityShedSSEOverloadResponse("335"),
		astra200(),
	)
	handler := newOpenAIOverloadCooldownTestHandler(t, upstream)

	c, rec := newAstraProFailoverContext(t, overloadCooldownRequestBody)
	handler.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "servers are currently overloaded")
	requireRetryAfterBetween(t, rec.Header().Get("Retry-After"), 290, 300)

	// The upstream would answer 200 now, but its wait has not passed.
	c, rec = newAstraProFailoverContext(t, overloadCooldownRequestBody)
	handler.Responses(c)

	_, accountIDs, _ = upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs, "a cooling model must not be sent upstream again")
	// 429 or 503 depending on which scheduler reports the empty pool; either
	// way the client is told to come back, and when.
	require.Contains(t, []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}, rec.Code)
	requireRetryAfterBetween(t, rec.Header().Get("Retry-After"), 290, 300)
}

// One overloaded account must not take the model away from the group: the
// request moves on, and the next one goes straight to the healthy account.
func TestOpenAIGatewayHandlerResponses_OverloadRetryAfterKeepsHealthyAccountsServing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := newAstraProCapturedUpstream(capacityShedSSEOverloadResponse("315"), astra200(), astra200())
	handler := newOpenAIOverloadCooldownTestHandler(t, upstream)

	for range 2 {
		c, rec := newAstraProFailoverContext(t, overloadCooldownRequestBody)
		handler.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, rec.Header().Get("Retry-After"))
	}

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2, 2}, accountIDs)
}

func requireRetryAfterBetween(t *testing.T, header string, low, high int) {
	t.Helper()
	seconds, err := strconv.Atoi(header)
	require.NoError(t, err, "Retry-After %q", header)
	require.GreaterOrEqual(t, seconds, low)
	require.LessOrEqual(t, seconds, high)
}

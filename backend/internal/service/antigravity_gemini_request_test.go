//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const heliumTestModel = "gemini-helium-medium"

func heliumTestAccount() *Account {
	a := newAntigravityCompatAccount(AccountTypeOAuth)
	a.Schedulable = true
	a.Credentials["model_mapping"] = map[string]any{heliumTestModel: heliumTestModel, "gemini-4-neon-high": "gemini-4-neon-high", "alias": heliumTestModel}
	return a
}

func TestAntigravityGeminiGeneric429(t *testing.T) {
	setupBare429Test(t)
	a := heliumTestAccount()
	generic := []byte(bareAntigravity429Body)
	for _, tt := range []struct {
		model  string
		header http.Header
		body   []byte
		match  bool
	}{
		{heliumTestModel, nil, generic, true},
		{"gemini-4-image", nil, generic, false},
		{"claude-sonnet-4-5", nil, generic, false},
		{heliumTestModel, http.Header{"Retry-After": {"120"}}, generic, false},
		{heliumTestModel, nil, []byte(quotaExhaustedAntigravity429Body), false},
		{heliumTestModel, nil, []byte(strings.Replace(bareAntigravity429Body, `"code":429`, `"code":429,"details":[{"reason":"RATE_LIMIT_EXCEEDED"}]`, 1)), false},
	} {
		require.Equal(t, tt.match, genericGemini429(a, tt.model, 429, tt.header, tt.body))
	}
	repo := &stubAntigravityAccountRepo{}
	upstream := &fixed429Upstream{body: bareAntigravity429Body}
	svc := newAntigravityCompatService(config.GatewayConfig{AntigravityFallbackCooldownMinutes: 1}, upstream)
	svc.accountRepo = repo
	body := []byte(`{"model":"alias","messages":[{"role":"user","content":"hello"}]}`)
	c, _ := newAntigravityCompatContext(http.MethodPost, "/chat/completions", body)
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, a, body, nil)
	var fail *UpstreamFailoverError
	require.ErrorAs(t, err, &fail)
	require.Equal(t, 429, fail.StatusCode)
	require.JSONEq(t, bareAntigravity429Body, string(fail.ResponseBody))
	require.Equal(t, 1, upstream.calls)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Empty(t, repo.rateCalls)
	call := repo.modelRateLimitCalls[0]
	require.Equal(t, heliumTestModel, call.modelKey)
	require.InDelta(t, 60, time.Until(call.resetAt).Seconds(), 2)
	a.Extra = map[string]any{modelRateLimitsKey: map[string]any{call.modelKey: map[string]any{"rate_limit_reset_at": call.resetAt.Format(time.RFC3339)}}}
	require.True(t, a.isModelRateLimitedWithContext(context.Background(), "alias"))
	require.False(t, a.isModelRateLimitedWithContext(context.Background(), "gemini-4-neon-high"))

	repo.modelRateLimitCalls = nil
	svc.handleUpstreamError(context.Background(), "[test]", heliumTestAccount(), 429, http.Header{"Retry-After": {"120"}}, generic, heliumTestModel, 0, "", false)
	require.Len(t, repo.modelRateLimitCalls, 2)
	require.Equal(t, antigravityGeminiModelRateLimitKey, repo.modelRateLimitCalls[1].modelKey)
	require.GreaterOrEqual(t, time.Until(repo.modelRateLimitCalls[1].resetAt).Seconds(), 119.0)
}

func TestAntigravityGeminiPoolCooldown(t *testing.T) {
	group := int64(29)
	a := heliumTestAccount()
	a.AccountGroups = []AccountGroup{{GroupID: group}}
	a.Extra = map[string]any{modelRateLimitsKey: map[string]any{heliumTestModel: map[string]any{"rate_limit_reset_at": time.Now().Add(time.Minute).Format(time.RFC3339)}}}
	check := func(model string, accounts ...Account) ModelAvailabilityDiagnosis {
		repo := &mockAccountRepoForPlatform{accounts: accounts, accountsByID: map[int64]*Account{}}
		svc := &GatewayService{accountRepo: repo, cfg: testConfig()}
		return svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &group, model, PlatformAntigravity)
	}
	diag := check(heliumTestModel, *a)
	require.True(t, diag.AllModelRateLimited)
	require.InDelta(t, 60, diag.RetryAfterSeconds, 2)
	require.False(t, check("gemini-4-neon-high", *a).AllModelRateLimited)
	b := heliumTestAccount()
	b.ID++
	b.AccountGroups = a.AccountGroups
	mixed := check(heliumTestModel, *a, *b)
	require.False(t, mixed.AllModelRateLimited)
	require.Zero(t, mixed.RetryAfterSeconds)
}

// Equal-sized synthetic requests isolate the contribution of each section.
// The upstream is a local stub. Its 200/429 responses do not predict Google policy.
func TestAntigravityGeminiRequestSizes(t *testing.T) {
	setupBare429Test(t)
	for _, tt := range []struct {
		name   string
		size   int
		status int
	}{
		{"small", 834, 200}, {"history", 39628, 200}, {"system", 41537, 429}, {"tools", 73183, 429}, {"history", 73183, 200}, {"system", 73183, 200},
	} {
		t.Run(fmt.Sprintf("%s_%d", tt.name, tt.size), func(t *testing.T) {
			core, logs := observer.New(zap.InfoLevel)
			ctx := logger.IntoContext(context.Background(), zap.New(core))
			const marker = "SENSITIVE_SENTINEL"
			makeBody := func(padding int) []byte {
				system, user, description := "system", "question", "tool"
				payload := marker + strings.Repeat("x", padding)
				switch tt.name {
				case "system":
					system = payload
				case "tools":
					description = payload
				default:
					user = payload
				}
				obj := map[string]any{"model": heliumTestModel, "messages": []any{map[string]string{"role": "system", "content": system}, map[string]string{"role": "user", "content": user}}}
				if tt.name == "tools" {
					obj["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "private_lookup", "description": description, "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}}
				}
				raw, err := json.Marshal(obj)
				require.NoError(t, err)
				return raw
			}
			body := makeBody(tt.size - len(makeBody(0)))
			require.Len(t, body, tt.size)
			resp := antigravityCompatSuccessResponse()
			if tt.status == 429 {
				resp = &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(bareAntigravity429Body))}
			}
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{resp}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			svc.accountRepo = &stubAntigravityAccountRepo{}
			c, _ := newAntigravityCompatContext(http.MethodPost, "/chat/completions", body)
			_, err := svc.ForwardAsChatCompletions(ctx, c, heliumTestAccount(), body, nil)
			if tt.status == 200 {
				require.NoError(t, err)
			} else {
				var fail *UpstreamFailoverError
				require.ErrorAs(t, err, &fail)
				require.Equal(t, 429, fail.StatusCode)
			}
			require.Len(t, upstream.requestBodies, 1)
			sent := upstream.requestBodies[0]
			require.Equal(t, heliumTestModel, gjson.GetBytes(sent, "model").String())
			require.Equal(t, 1, strings.Count(string(sent), marker))
			entries := logs.FilterMessage("antigravity.gemini_request_sizes").All()
			require.Len(t, entries, 1)
			m := entries[0].ContextMap()
			require.NotContains(t, fmt.Sprint(m), marker)
			require.NotContains(t, fmt.Sprint(m), "private_lookup")
			require.EqualValues(t, tt.status, m["upstream_status"])
			require.EqualValues(t, tt.size, m["input_bytes"])
			require.EqualValues(t, len(sent), m["upstream_bytes"])
			for key, path := range map[string]string{"contents_bytes": "contents", "system_bytes": "systemInstruction", "tools_bytes": "tools"} {
				require.EqualValues(t, len(gjson.GetBytes(sent, "request."+path).Raw), m[key])
			}
			if tt.name == "tools" {
				require.EqualValues(t, 1, m["functions"])
			}
			t.Logf("sample %s %v", tt.name, m)
		})
	}
}

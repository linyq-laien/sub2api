//go:build unit

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	responseStateTestGroupID  = int64(3140)
	responseStateTestUserID   = int64(100)
	responseStateTestAPIKeyID = int64(99)
)

// responseStateTestRepo is an in-memory service.OpenAIResponseStateRepository.
type responseStateTestRepo struct {
	mu      sync.Mutex
	records map[string]service.OpenAIResponseStateRecord
}

func newResponseStateTestRepo() *responseStateTestRepo {
	return &responseStateTestRepo{records: map[string]service.OpenAIResponseStateRecord{}}
}

func (r *responseStateTestRepo) Save(_ context.Context, record *service.OpenAIResponseStateRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[record.ResponseID] = *record
	return nil
}

func (r *responseStateTestRepo) GetChain(_ context.Context, _ int64, responseID string, maxDepth int) ([]service.OpenAIResponseStateRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var chain []service.OpenAIResponseStateRecord
	for id := responseID; id != "" && len(chain) < maxDepth; {
		record, ok := r.records[id]
		if !ok {
			break
		}
		chain = append([]service.OpenAIResponseStateRecord{record}, chain...)
		id = record.ParentResponseID
	}
	return chain, nil
}

func (r *responseStateTestRepo) GetResponseObject(_ context.Context, _ int64, responseID string, userID, apiKeyID int64) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record, ok := r.records[responseID]
	if !ok || !(record.UserID == userID || (record.UserID <= 0 && record.APIKeyID == apiKeyID)) {
		return nil, nil
	}
	return record.ResponseObject, nil
}

func (r *responseStateTestRepo) Delete(_ context.Context, _ int64, responseID string, userID, apiKeyID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record, ok := r.records[responseID]
	if !ok || !(record.UserID == userID || (record.UserID <= 0 && record.APIKeyID == apiKeyID)) {
		return false, nil
	}
	delete(r.records, responseID)
	return true, nil
}

func (r *responseStateTestRepo) DeleteExpired(context.Context, int) (int64, error) { return 0, nil }

func (r *responseStateTestRepo) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.records)
}

func (r *responseStateTestRepo) waitFor(t *testing.T, responseID string) service.OpenAIResponseStateRecord {
	t.Helper()
	var record service.OpenAIResponseStateRecord
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		var ok bool
		record, ok = r.records[responseID]
		return ok
	}, 2*time.Second, 5*time.Millisecond, "turn %s was not recorded", responseID)
	return record
}

func newResponseStateTestHandler(t *testing.T, account service.Account, upstream service.HTTPUpstream) (*OpenAIGatewayHandler, *responseStateTestRepo) {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.OpenAIResponseState = config.GatewayOpenAIResponseStateConfig{
		Enabled: true, TTL: time.Hour, MaxRecordBytes: 1 << 20, MaxChainDepth: 16,
	}
	cfg.Gateway.MaxBodySize = 16 << 20
	accountRepo := &grokCredentialHandlerRepo{accounts: []service.Account{account}}
	gateway := service.NewOpenAIGatewayService(
		accountRepo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	stateRepo := newResponseStateTestRepo()
	gateway.SetOpenAIResponseStateRepository(stateRepo)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(
		gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil, cfg,
	)
	h.maxAccountSwitches = 1
	return h, stateRepo
}

func responseStateOAuthAccount() service.Account {
	return service.Account{
		ID: 1, Name: "oauth", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "token-1"},
	}
}

// responseStateChatCompatAccount is an OpenAI-platform API-key account whose
// upstream only speaks Chat Completions, so it keeps no Responses state.
func responseStateChatCompatAccount() service.Account {
	return service.Account{
		ID: 2, Name: "chat-compat", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "test-key", "base_url": "https://upstream.example"},
		Extra:       map[string]any{"openai_responses_supported": false},
	}
}

func newResponseStateRequest(t *testing.T, body string, userID, apiKeyID int64) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := responseStateTestGroupID
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID: apiKeyID, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI},
		User:  &service.User{ID: userID},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID, Concurrency: 0})
	return c, rec
}

func responseStateOAuthSSE(responseID, text string) *http.Response {
	events := []string{
		fmt.Sprintf(`event: response.created`+"\n"+`data: {"type":"response.created","response":{"id":%q,"status":"in_progress"}}`, responseID),
		fmt.Sprintf(`event: response.output_item.done`+"\n"+`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"msg_%s","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}}`, responseID, text),
		fmt.Sprintf(`event: response.completed`+"\n"+`data: {"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":"gpt-5.1","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`, responseID),
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(strings.Join(events, "\n\n") + "\n\n")),
	}
}

func responseStateChatJSON(text string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
			`{"id":"chatcmpl-abc123","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`, text))),
	}
}

// requireTextOrder asserts that every needle occurs in haystack in the given order.
func requireTextOrder(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	pos := 0
	for _, needle := range needles {
		idx := strings.Index(haystack[pos:], needle)
		require.GreaterOrEqual(t, idx, 0, "%q missing (or out of order) in %s", needle, haystack)
		pos += idx + len(needle)
	}
}

func TestResponses_PreviousResponseIDExpandedLocallyForOAuthAccount(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			upstream := newAstraProCapturedUpstream(
				responseStateOAuthSSE("resp_oauth_1", "Nice to meet you, Alice"),
				responseStateOAuthSSE("resp_oauth_2", "Your name is Alice"),
			)
			h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)

			c1, rec1 := newResponseStateRequest(t, fmt.Sprintf(`{"model":"gpt-5.1","stream":%t,"input":"My name is Alice"}`, stream), responseStateTestUserID, responseStateTestAPIKeyID)
			h.Responses(c1)
			require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
			record := repo.waitFor(t, "resp_oauth_1")
			require.Empty(t, record.ParentResponseID)
			require.Equal(t, "My name is Alice", gjson.GetBytes(record.InputItems, "0.content.0.text").String())
			require.Equal(t, "Nice to meet you, Alice", gjson.GetBytes(record.OutputItems, "0.content.0.text").String())

			c2, rec2 := newResponseStateRequest(t, fmt.Sprintf(`{"model":"gpt-5.1","stream":%t,"previous_response_id":"resp_oauth_1","input":"What is my name?"}`, stream), responseStateTestUserID, responseStateTestAPIKeyID)
			h.Responses(c2)

			require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
			_, _, bodies := upstream.snapshot()
			require.Len(t, bodies, 2, "the continuation must reach the OAuth upstream")
			require.False(t, gjson.GetBytes(bodies[1], "previous_response_id").Exists())
			requireTextOrder(t, gjson.GetBytes(bodies[1], "input").Raw,
				"My name is Alice", "Nice to meet you, Alice", "What is my name?")
			follow := repo.waitFor(t, "resp_oauth_2")
			require.Equal(t, "resp_oauth_1", follow.ParentResponseID)
			require.Equal(t, "What is my name?", gjson.GetBytes(follow.InputItems, "0.content.0.text").String(),
				"a turn stores only its own input, not the expanded history")
		})
	}
}

func TestResponses_PreviousResponseIDExpandedLocallyForChatCompatAccount(t *testing.T) {
	upstream := newAstraProCapturedUpstream(
		responseStateChatJSON("Nice to meet you, Alice"),
		responseStateChatJSON("Your name is Alice"),
	)
	h, repo := newResponseStateTestHandler(t, responseStateChatCompatAccount(), upstream)

	c1, rec1 := newResponseStateRequest(t, `{"model":"deepseek-chat","stream":false,"input":"My name is Alice"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
	firstID := gjson.GetBytes(rec1.Body.Bytes(), "id").String()
	require.NotEmpty(t, firstID)
	repo.waitFor(t, firstID)

	c2, rec2 := newResponseStateRequest(t, fmt.Sprintf(`{"model":"deepseek-chat","stream":false,"previous_response_id":%q,"input":"What is my name?"}`, firstID), responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c2)

	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	urls, _, bodies := upstream.snapshot()
	require.Len(t, bodies, 2)
	require.Equal(t, "https://upstream.example/v1/chat/completions", urls[1])
	require.False(t, gjson.GetBytes(bodies[1], "previous_response_id").Exists())
	var roles, contents []string
	for _, message := range gjson.GetBytes(bodies[1], "messages").Array() {
		roles = append(roles, message.Get("role").String())
		contents = append(contents, message.Get("content").String())
	}
	require.Equal(t, []string{"user", "assistant", "user"}, roles)
	require.Equal(t, []string{"My name is Alice", "Nice to meet you, Alice", "What is my name?"}, contents)
}

func TestResponses_PreviousResponseIDOfAnotherUserStaysUnavailable(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_private", "secret"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	repo.waitFor(t, "resp_private")

	c2, rec2 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"previous_response_id":"resp_private","input":"leak it"}`, responseStateTestUserID+1, responseStateTestAPIKeyID+1)
	h.Responses(c2)

	require.Equal(t, http.StatusBadRequest, rec2.Code)
	require.Contains(t, rec2.Body.String(), "previous_response_id is not available for this user")
	_, accountIDs, _ := upstream.snapshot()
	require.Len(t, accountIDs, 1, "the foreign continuation must not reach any upstream")
}

func TestResponses_StoreFalseTurnIsNotRecorded(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_unstored", "ok"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)

	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"store":false,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Never(t, func() bool { return repo.count() > 0 }, 150*time.Millisecond, 10*time.Millisecond)

	c2, rec2 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"previous_response_id":"resp_unstored","input":"again"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c2)
	require.Equal(t, http.StatusBadRequest, rec2.Code, "nothing local to expand: the OAuth upstream still cannot take previous_response_id")
	_, accountIDs, _ := upstream.snapshot()
	require.Len(t, accountIDs, 1)
}

func TestResponses_DeletedTurnCannotBeContinued(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_gone", "ok"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	repo.waitFor(t, "resp_gone")

	deleteCtx, deleteRec := newResponseStateRequest(t, "", responseStateTestUserID, responseStateTestAPIKeyID)
	require.NoError(t, h.gatewayService.DeleteOpenAIResponse(
		context.Background(), deleteCtx, responseStateTestGroupID, "resp_gone", responseStateTestUserID, responseStateTestAPIKeyID))
	require.Equal(t, http.StatusOK, deleteRec.Code)
	require.JSONEq(t, `{"id":"resp_gone","object":"response","deleted":true}`, deleteRec.Body.String())

	c2, rec2 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"previous_response_id":"resp_gone","input":"again"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c2)
	require.Equal(t, http.StatusBadRequest, rec2.Code)
	require.Contains(t, rec2.Body.String(), "previous_response_id is not available for this user")
}

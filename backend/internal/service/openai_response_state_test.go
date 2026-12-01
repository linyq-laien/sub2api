package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// fakeOpenAIResponseStateRepo mirrors the SQL repository contract in memory.
type fakeOpenAIResponseStateRepo struct {
	mu      sync.Mutex
	records map[string]OpenAIResponseStateRecord
}

func newFakeOpenAIResponseStateRepo() *fakeOpenAIResponseStateRepo {
	return &fakeOpenAIResponseStateRepo{records: map[string]OpenAIResponseStateRecord{}}
}

func fakeStateKey(groupID int64, responseID string) string {
	return fmt.Sprintf("%d|%s", groupID, responseID)
}

func (r *fakeOpenAIResponseStateRepo) Save(_ context.Context, record *OpenAIResponseStateRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[fakeStateKey(record.GroupID, record.ResponseID)] = *record
	return nil
}

func (r *fakeOpenAIResponseStateRepo) GetChain(_ context.Context, groupID int64, responseID string, maxDepth int) ([]OpenAIResponseStateRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var chain []OpenAIResponseStateRecord
	for id := responseID; id != "" && len(chain) < maxDepth; {
		record, ok := r.records[fakeStateKey(groupID, id)]
		if !ok || !record.ExpiresAt.After(time.Now()) {
			break
		}
		chain = append([]OpenAIResponseStateRecord{record}, chain...)
		id = record.ParentResponseID
	}
	return chain, nil
}

func (r *fakeOpenAIResponseStateRepo) GetResponseObject(_ context.Context, groupID int64, responseID string, userID, apiKeyID int64) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record, ok := r.records[fakeStateKey(groupID, responseID)]
	if !ok || !record.ExpiresAt.After(time.Now()) || !openAIResponseStateOwnedBy(record, userID, apiKeyID) {
		return nil, nil
	}
	return record.ResponseObject, nil
}

func (r *fakeOpenAIResponseStateRepo) Delete(_ context.Context, groupID int64, responseID string, userID, apiKeyID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fakeStateKey(groupID, responseID)
	record, ok := r.records[key]
	if !ok || !openAIResponseStateOwnedBy(record, userID, apiKeyID) {
		return false, nil
	}
	delete(r.records, key)
	return true, nil
}

func (r *fakeOpenAIResponseStateRepo) DeleteExpired(_ context.Context, limit int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var deleted int64
	for key, record := range r.records {
		if deleted >= int64(limit) {
			break
		}
		if !record.ExpiresAt.After(time.Now()) {
			delete(r.records, key)
			deleted++
		}
	}
	return deleted, nil
}

func (r *fakeOpenAIResponseStateRepo) get(groupID int64, responseID string) (OpenAIResponseStateRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record, ok := r.records[fakeStateKey(groupID, responseID)]
	return record, ok
}

const (
	stateTestGroupID  = int64(7)
	stateTestUserID   = int64(501)
	stateTestAPIKeyID = int64(601)
)

func newOpenAIResponseStateTestService(repo OpenAIResponseStateRepository) *OpenAIGatewayService {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		MaxBodySize: 1 << 20,
		OpenAIResponseState: config.GatewayOpenAIResponseStateConfig{
			Enabled: true, TTL: time.Hour, MaxRecordBytes: 4096, MaxChainDepth: 8,
		},
	}}}
	svc.SetOpenAIResponseStateRepository(repo)
	return svc
}

func seedStateRecord(t *testing.T, repo *fakeOpenAIResponseStateRepo, id, parent, input, output string) {
	t.Helper()
	require.NoError(t, repo.Save(context.Background(), &OpenAIResponseStateRecord{
		GroupID: stateTestGroupID, ResponseID: id, UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID,
		ParentResponseID: parent, Model: "m",
		InputItems: json.RawMessage(input), OutputItems: json.RawMessage(output),
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}))
}

const (
	stateTestTurn1Input  = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn one"}]}]`
	stateTestTurn1Output = `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer one"}]}]`
	stateTestTurn2Input  = `[{"role":"user","content":"turn two"}]`
	stateTestTurn2Output = `[{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`
)

func TestExpandOpenAIResponseContinuation_ConcatenatesChainRootToLeaf(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedStateRecord(t, repo, "resp_1", "", stateTestTurn1Input, stateTestTurn1Output)
	seedStateRecord(t, repo, "resp_2", "resp_1", stateTestTurn2Input, stateTestTurn2Output)
	svc := newOpenAIResponseStateTestService(repo)

	body := []byte(`{"model":"m","instructions":"keep me","previous_response_id":"resp_2","input":"turn three"}`)
	expanded, ok, err := svc.ExpandOpenAIResponseContinuation(context.Background(), stateTestGroupID, "resp_2", stateTestUserID, stateTestAPIKeyID, body)

	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, gjson.GetBytes(expanded, "previous_response_id").Exists())
	require.Equal(t, "keep me", gjson.GetBytes(expanded, "instructions").String())
	items := gjson.GetBytes(expanded, "input").Array()
	require.Len(t, items, 5)
	require.Equal(t, "turn one", items[0].Get("content.0.text").String())
	require.Equal(t, "answer one", items[1].Get("content.0.text").String())
	require.Equal(t, "turn two", items[2].Get("content").String())
	require.Equal(t, "call_1", items[3].Get("call_id").String())
	require.Equal(t, "turn three", items[4].Get("content.0.text").String(), "a string input becomes one user message")
	require.Equal(t, "user", items[4].Get("role").String())
}

func TestExpandOpenAIResponseContinuation_FallsBackWhenChainCannotServe(t *testing.T) {
	body := []byte(`{"model":"m","previous_response_id":"resp_2","input":"next"}`)
	expand := func(svc *OpenAIGatewayService, userID, apiKeyID int64) bool {
		out, ok, err := svc.ExpandOpenAIResponseContinuation(context.Background(), stateTestGroupID, "resp_2", userID, apiKeyID, body)
		require.NoError(t, err)
		if !ok {
			require.JSONEq(t, string(body), string(out), "the body must stay untouched on fallback")
		}
		return ok
	}

	t.Run("foreign owner", func(t *testing.T) {
		repo := newFakeOpenAIResponseStateRepo()
		seedStateRecord(t, repo, "resp_2", "", stateTestTurn1Input, stateTestTurn1Output)
		require.False(t, expand(newOpenAIResponseStateTestService(repo), stateTestUserID+1, stateTestAPIKeyID+1))
	})
	t.Run("same user, other key", func(t *testing.T) {
		repo := newFakeOpenAIResponseStateRepo()
		seedStateRecord(t, repo, "resp_2", "", stateTestTurn1Input, stateTestTurn1Output)
		require.True(t, expand(newOpenAIResponseStateTestService(repo), stateTestUserID, stateTestAPIKeyID+1))
	})
	t.Run("missing ancestor", func(t *testing.T) {
		repo := newFakeOpenAIResponseStateRepo()
		seedStateRecord(t, repo, "resp_2", "resp_1", stateTestTurn2Input, stateTestTurn2Output)
		require.False(t, expand(newOpenAIResponseStateTestService(repo), stateTestUserID, stateTestAPIKeyID))
	})
	t.Run("expired", func(t *testing.T) {
		repo := newFakeOpenAIResponseStateRepo()
		require.NoError(t, repo.Save(context.Background(), &OpenAIResponseStateRecord{
			GroupID: stateTestGroupID, ResponseID: "resp_2", UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID,
			InputItems: json.RawMessage("[]"), OutputItems: json.RawMessage("[]"), ExpiresAt: time.Now().Add(-time.Minute),
		}))
		require.False(t, expand(newOpenAIResponseStateTestService(repo), stateTestUserID, stateTestAPIKeyID))
	})
	t.Run("feature off without repository", func(t *testing.T) {
		require.False(t, expand(newOpenAIResponseStateTestService(nil), stateTestUserID, stateTestAPIKeyID))
	})
	t.Run("native state on an API-key account wins", func(t *testing.T) {
		repo := newFakeOpenAIResponseStateRepo()
		seedStateRecord(t, repo, "resp_2", "", stateTestTurn1Input, stateTestTurn1Output)
		svc := newOpenAIResponseStateTestService(repo)
		svc.accountRepo = stubOpenAIAccountRepo{accounts: []Account{{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}}
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), stateTestGroupID, "resp_2", 12, time.Hour))
		require.False(t, expand(svc, stateTestUserID, stateTestAPIKeyID))
	})
}

func TestExpandOpenAIResponseContinuation_RejectsOversizedConversation(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedStateRecord(t, repo, "resp_1", "", stateTestTurn1Input, stateTestTurn1Output)
	svc := newOpenAIResponseStateTestService(repo)
	svc.cfg.Gateway.MaxBodySize = 64

	_, ok, err := svc.ExpandOpenAIResponseContinuation(context.Background(), stateTestGroupID, "resp_1", stateTestUserID, stateTestAPIKeyID,
		[]byte(`{"model":"m","previous_response_id":"resp_1","input":"next"}`))

	require.ErrorIs(t, err, ErrOpenAIResponseChainTooLarge)
	require.False(t, ok)
}

func newStateCaptureTestContext(t *testing.T, svc *OpenAIGatewayService, body string, contentType string) (*gin.Context, *OpenAIResponseStateCapture) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	capture := svc.BeginOpenAIResponseStateCapture(c, stateTestGroupID, stateTestUserID, stateTestAPIKeyID, "resp_parent", "gpt-x", []byte(body))
	if capture != nil {
		c.Writer.Header().Set("Content-Type", contentType)
	}
	return c, capture
}

func oauthStateTestAccount() *Account {
	return &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
}

func waitForStateRecord(t *testing.T, repo *fakeOpenAIResponseStateRepo, id string) OpenAIResponseStateRecord {
	t.Helper()
	var record OpenAIResponseStateRecord
	require.Eventually(t, func() bool {
		var ok bool
		record, ok = repo.get(stateTestGroupID, id)
		return ok
	}, 2*time.Second, 5*time.Millisecond)
	return record
}

func TestOpenAIResponseStateCapture_SSEAcrossArbitraryChunkBoundaries(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "text/event-stream")
	require.NotNil(t, capture)

	stream := ": keepalive\n\n" +
		"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_sse\"}}\n\n" +
		// Out-of-order completion: index 1 finishes before index 0.
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"type\":\"function_call\",\"call_id\":\"call_9\",\"name\":\"f\",\"arguments\":\"{}\"}}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"héllo\"}]}}\n\n" +
		// The terminal event carries an empty output (ChatGPT backend behaviour).
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sse\",\"status\":\"completed\",\"output\":[]}}\n\n" +
		"data: [DONE]\n\n"
	for i := 0; i < len(stream); i += 7 {
		end := min(i+7, len(stream))
		_, err := c.Writer.WriteString(stream[i:end])
		require.NoError(t, err)
	}
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_sse")
	require.Equal(t, "resp_parent", record.ParentResponseID)
	require.Equal(t, "gpt-x", record.Model)
	require.Equal(t, stateTestUserID, record.UserID)
	require.Equal(t, stateTestAPIKeyID, record.APIKeyID)
	require.WithinDuration(t, time.Now().Add(time.Hour), record.ExpiresAt, time.Minute)
	require.Equal(t, "hi", gjson.GetBytes(record.InputItems, "0.content.0.text").String())
	require.Equal(t, "message", gjson.GetBytes(record.OutputItems, "0.type").String())
	require.Equal(t, "héllo", gjson.GetBytes(record.OutputItems, "0.content.0.text").String())
	require.Equal(t, "call_9", gjson.GetBytes(record.OutputItems, "1.call_id").String())
	require.Equal(t, int64(2), gjson.GetBytes(record.OutputItems, "#").Int())
}

func TestOpenAIResponseStateCapture_SSEPrefersCompletedOutput(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "text/event-stream")

	_, err := c.Writer.WriteString(
		"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"content\":\"partial\"}}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_c\",\"output\":[{\"type\":\"message\",\"content\":\"final\"}]}}\n\n")
	require.NoError(t, err)
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_c")
	require.Equal(t, "final", gjson.GetBytes(record.OutputItems, "0.content").String())
	require.Equal(t, int64(1), gjson.GetBytes(record.OutputItems, "#").Int())
}

func TestOpenAIResponseStateCapture_JSONBody(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":[{"role":"user","content":"hi"}]}`, "application/json")

	_, err := c.Writer.Write([]byte(`{"id":"resp_json","status":"completed","output":[{"type":"message","content":"ok"}]}`))
	require.NoError(t, err)
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_json")
	require.Equal(t, "hi", gjson.GetBytes(record.InputItems, "0.content").String(), "array input is stored as sent")
	require.Equal(t, "ok", gjson.GetBytes(record.OutputItems, "0.content").String())
}

func TestOpenAIResponseStateCapture_NotRecorded(t *testing.T) {
	completedJSON := `{"id":"resp_x","status":"completed","output":[]}`
	tests := []struct {
		name    string
		body    string
		account *Account
		write   string
		status  int
		mutate  func(*OpenAIGatewayService)
	}{
		{name: "store false", body: `{"model":"m","input":"hi","store":false}`, account: oauthStateTestAccount(), write: completedJSON, status: 200},
		{name: "native API-key account keeps state upstream", body: `{"model":"m","input":"hi"}`,
			account: &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"openai_responses_supported": true}},
			write:   completedJSON, status: 200},
		{name: "error status", body: `{"model":"m","input":"hi"}`, account: oauthStateTestAccount(), write: completedJSON, status: 502},
		{name: "in-progress response", body: `{"model":"m","input":"hi"}`, account: oauthStateTestAccount(), write: `{"id":"resp_x","status":"in_progress","output":[]}`, status: 200},
		{name: "oversized record", body: `{"model":"m","input":"hi"}`, account: oauthStateTestAccount(), status: 200,
			write: `{"id":"resp_x","status":"completed","output":[{"type":"message","content":"` + strings.Repeat("a", 5000) + `"}]}`},
		{name: "oversized input", body: `{"model":"m","input":"` + strings.Repeat("a", 5000) + `"}`, account: oauthStateTestAccount(), write: completedJSON, status: 200},
		{name: "feature disabled", body: `{"model":"m","input":"hi"}`, account: oauthStateTestAccount(), write: completedJSON, status: 200,
			mutate: func(svc *OpenAIGatewayService) { svc.cfg.Gateway.OpenAIResponseState.Enabled = false }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeOpenAIResponseStateRepo()
			svc := newOpenAIResponseStateTestService(repo)
			if tt.mutate != nil {
				tt.mutate(svc)
			}
			c, capture := newStateCaptureTestContext(t, svc, tt.body, "application/json")
			if capture == nil {
				return
			}
			c.Writer.WriteHeader(tt.status)
			_, err := c.Writer.WriteString(tt.write)
			require.NoError(t, err)
			capture.Commit(tt.account)

			require.Never(t, func() bool { _, ok := repo.get(stateTestGroupID, "resp_x"); return ok }, 100*time.Millisecond, 10*time.Millisecond)
		})
	}
}

func TestOpenAIResponseStateCapture_ChatCompatAPIKeyAccountIsRecorded(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"m","input":"hi"}`, "application/json")
	_, err := c.Writer.WriteString(`{"id":"resp_chat","status":"completed","output":[]}`)
	require.NoError(t, err)

	capture.Commit(&Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"openai_responses_supported": false}})

	waitForStateRecord(t, repo, "resp_chat")
}

func TestOpenAIResponseStateCleanupService_RunOnceDeletesOnlyExpired(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedStateRecord(t, repo, "resp_live", "", "[]", "[]")
	require.NoError(t, repo.Save(context.Background(), &OpenAIResponseStateRecord{
		GroupID: stateTestGroupID, ResponseID: "resp_old", ExpiresAt: time.Now().Add(-time.Minute),
	}))

	deleted, err := NewOpenAIResponseStateCleanupService(repo, time.Hour).RunOnce(context.Background())

	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)
	_, live := repo.get(stateTestGroupID, "resp_live")
	_, old := repo.get(stateTestGroupID, "resp_old")
	require.True(t, live)
	require.False(t, old)
}

func TestDeleteOpenAIResponse_LocallyRecordedTurnIsDeletable(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedStateRecord(t, repo, deleteResponseTestID, "", stateTestTurn1Input, stateTestTurn1Output)
	svc := newOpenAIResponseStateTestService(repo)

	c, rec := newDeleteResponseTestContext()
	require.NoError(t, svc.DeleteOpenAIResponse(context.Background(), c, stateTestGroupID, deleteResponseTestID, stateTestUserID, stateTestAPIKeyID))

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"id":"`+deleteResponseTestID+`","object":"response","deleted":true}`, rec.Body.String())
	_, still := repo.get(stateTestGroupID, deleteResponseTestID)
	require.False(t, still)
	_, ok, err := svc.ExpandOpenAIResponseContinuation(context.Background(), stateTestGroupID, deleteResponseTestID, stateTestUserID, stateTestAPIKeyID,
		[]byte(`{"model":"m","previous_response_id":"`+deleteResponseTestID+`","input":"next"}`))
	require.NoError(t, err)
	require.False(t, ok, "a deleted turn can no longer be continued")
}

func TestDeleteOpenAIResponse_LocalRecordOfAnotherUserStaysAndGetsNotFound(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedStateRecord(t, repo, deleteResponseTestID, "", stateTestTurn1Input, stateTestTurn1Output)
	svc := newOpenAIResponseStateTestService(repo)

	c, rec := newDeleteResponseTestContext()
	require.NoError(t, svc.DeleteOpenAIResponse(context.Background(), c, stateTestGroupID, deleteResponseTestID, stateTestUserID+1, stateTestAPIKeyID+1))

	require.Equal(t, http.StatusNotFound, rec.Code)
	_, still := repo.get(stateTestGroupID, deleteResponseTestID)
	require.True(t, still)
}

func TestDeleteOpenAIResponse_UnknownIDWithStateRepoIsNotFound(t *testing.T) {
	svc := newOpenAIResponseStateTestService(newFakeOpenAIResponseStateRepo())

	c, rec := newDeleteResponseTestContext()
	require.NoError(t, svc.DeleteOpenAIResponse(context.Background(), c, stateTestGroupID, deleteResponseTestID, stateTestUserID, stateTestAPIKeyID))

	require.Equal(t, http.StatusNotFound, rec.Code)
}

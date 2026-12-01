package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newGetResponseTestContext(query string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	target := "/v1/responses/" + deleteResponseTestID
	if query != "" {
		target += "?" + query
	}
	c.Request = httptest.NewRequest(http.MethodGet, target, nil)
	return c, rec
}

func getResponseJSONUpstream(status int, body string) *httpUpstreamRecorder {
	return &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}}
}

func saveGetResponseTestRecord(t *testing.T, repo *fakeOpenAIResponseStateRepo, userID, apiKeyID int64, object string) {
	t.Helper()
	record := &OpenAIResponseStateRecord{
		GroupID: deleteResponseTestGroupID, ResponseID: deleteResponseTestID, UserID: userID, APIKeyID: apiKeyID,
		Model:      "m",
		InputItems: json.RawMessage(`[]`), OutputItems: json.RawMessage(`[]`),
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}
	if object != "" {
		record.ResponseObject = json.RawMessage(object)
	}
	require.NoError(t, repo.Save(context.Background(), record))
}

func TestGetOpenAIResponse_APIKeyAccountForwardsGetUpstream(t *testing.T) {
	upstreamBody := `{"id":"resp_delete_target","object":"response","status":"completed"}`
	upstream := getResponseJSONUpstream(http.StatusOK, upstreamBody)
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newGetResponseTestContext("include=reasoning.encrypted_content&include=message.output_text.logprobs&starting_after=3&stream=false&bogus=1")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.MethodGet, upstream.lastReq.Method)
	require.Equal(t, "https://relay.example.com/v1/responses/resp_delete_target", upstream.lastReq.URL.Scheme+"://"+upstream.lastReq.URL.Host+upstream.lastReq.URL.Path)
	query := upstream.lastReq.URL.Query()
	require.Equal(t, []string{"reasoning.encrypted_content", "message.output_text.logprobs"}, query["include"])
	require.Equal(t, "3", query.Get("starting_after"))
	require.False(t, query.Has("bogus"), "unlisted query parameters must not reach the upstream")
	require.Equal(t, "Bearer sk-delete-test", upstream.lastReq.Header.Get("Authorization"))
	require.Equal(t, "application/json", upstream.lastReq.Header.Get("Accept"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, upstreamBody, rec.Body.String())
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestGetOpenAIResponse_APIKeyAccountStreamsEventsUpstream(t *testing.T) {
	events := "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(events)),
	}}
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newGetResponseTestContext("stream=true")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, "text/event-stream", upstream.lastReq.Header.Get("Accept"))
	require.Equal(t, "true", upstream.lastReq.URL.Query().Get("stream"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, events, rec.Body.String())
}

func TestGetOpenAIResponse_ForeignOwnerGetsNotFoundWithoutUpstreamCall(t *testing.T) {
	upstream := getResponseJSONUpstream(http.StatusOK, `{"id":"resp_delete_target"}`)
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID+1, deleteResponseTestAPIKeyID+1)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Empty(t, upstream.requests)
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestGetOpenAIResponse_UnknownIDGetsSameNotFound(t *testing.T) {
	upstream := getResponseJSONUpstream(http.StatusOK, `{}`)
	svc := newDeleteResponseAPIKeyTestService(upstream)
	svc.SetOpenAIResponseStateRepository(newFakeOpenAIResponseStateRepo())
	cOwned, recOwned := newGetResponseTestContext("")
	bindDeleteResponseTestState(t, svc, 12)
	require.NoError(t, svc.GetOpenAIResponse(context.Background(), cOwned, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID+1, deleteResponseTestAPIKeyID+1))
	cMissing, recMissing := newGetResponseTestContext("")

	require.NoError(t, svc.GetOpenAIResponse(context.Background(), cMissing, deleteResponseTestGroupID, deleteResponseTestID+"_missing", deleteResponseTestUserID, deleteResponseTestAPIKeyID))

	require.Equal(t, http.StatusNotFound, recMissing.Code)
	require.Equal(t, http.StatusNotFound, recOwned.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(recMissing.Body.String(), "error.type").String())
	require.Empty(t, upstream.requests)
}

func TestGetOpenAIResponse_UpstreamNotFoundKeepsStateAndReturnsNotFound(t *testing.T) {
	upstream := getResponseJSONUpstream(http.StatusNotFound, `{"error":{"message":"upstream detail"}}`)
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.NotContains(t, rec.Body.String(), "upstream detail")
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestGetOpenAIResponse_UpstreamFailureIsSanitizedBadGateway(t *testing.T) {
	upstream := getResponseJSONUpstream(http.StatusInternalServerError, `{"error":{"message":"secret upstream detail"}}`)
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.Error(t, err)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.NotContains(t, rec.Body.String(), "secret upstream detail")
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestGetOpenAIResponse_StatelessUpstreamServesStoredResponseObject(t *testing.T) {
	object := `{"id":"resp_delete_target","object":"response","status":"completed","output":[{"type":"message"}]}`
	upstream := &httpUpstreamRecorder{}
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	svc.httpUpstream = upstream
	svc.accountRepo = stubOpenAIAccountRepo{accounts: []Account{{
		ID: 11, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-token"},
	}}}
	bindDeleteResponseTestState(t, svc, 11)
	saveGetResponseTestRecord(t, repo, deleteResponseTestUserID, deleteResponseTestAPIKeyID, object)
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, object, rec.Body.String())
	require.Equal(t, "application/json", strings.Split(rec.Header().Get("Content-Type"), ";")[0])
	require.Empty(t, upstream.requests)
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestGetOpenAIResponse_StoredResponseOfAnotherOwnerGetsNotFound(t *testing.T) {
	object := `{"id":"resp_delete_target","object":"response","output":[{"secret":"private"}]}`
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	saveGetResponseTestRecord(t, repo, deleteResponseTestUserID, deleteResponseTestAPIKeyID, object)
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID+1, deleteResponseTestAPIKeyID+1)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.NotContains(t, rec.Body.String(), "private")
}

func TestGetOpenAIResponse_StoredTurnWithoutResponseObjectGetsNotFound(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	saveGetResponseTestRecord(t, repo, deleteResponseTestUserID, deleteResponseTestAPIKeyID, "")
	c, rec := newGetResponseTestContext("")

	err := svc.GetOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

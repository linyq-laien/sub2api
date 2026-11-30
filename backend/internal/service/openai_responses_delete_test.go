package service

import (
	"context"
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

const (
	deleteResponseTestGroupID  = int64(77)
	deleteResponseTestUserID   = int64(501)
	deleteResponseTestAPIKeyID = int64(601)
	deleteResponseTestID       = "resp_delete_target"
)

func newDeleteResponseTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodDelete, "/v1/responses/"+deleteResponseTestID, nil)
	return c, rec
}

func bindDeleteResponseTestState(t *testing.T, svc *OpenAIGatewayService, accountID int64) {
	t.Helper()
	store := svc.getOpenAIWSStateStore()
	ctx := context.Background()
	require.NoError(t, store.BindResponseAccount(ctx, deleteResponseTestGroupID, deleteResponseTestID, accountID, time.Hour))
	require.NoError(t, store.BindHTTPResponseOwner(ctx, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID, time.Hour))
}

func requireDeleteResponseTestOwned(t *testing.T, svc *OpenAIGatewayService, want bool) {
	t.Helper()
	owned, err := svc.ValidateOpenAIHTTPResponseOwner(context.Background(), deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)
	require.NoError(t, err)
	require.Equal(t, want, owned)
}

func TestDeleteOpenAIResponse_ForeignOwnerGetsNotFoundAndKeepsState(t *testing.T) {
	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	bindDeleteResponseTestState(t, svc, 1)
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID+1, deleteResponseTestAPIKeyID+1)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Empty(t, upstream.requests)
	requireDeleteResponseTestOwned(t, svc, true)
}

func TestDeleteOpenAIResponse_StatelessUpstreamClearsContinuationBindings(t *testing.T) {
	upstream := &httpUpstreamRecorder{}
	repo := stubOpenAIAccountRepo{accounts: []Account{{
		ID:          11,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-token"},
	}}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo}
	bindDeleteResponseTestState(t, svc, 11)
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"id":"resp_delete_target","object":"response","deleted":true}`, rec.Body.String())
	require.Empty(t, upstream.requests)
	requireDeleteResponseTestOwned(t, svc, false)
	accountID, err := svc.getOpenAIWSStateStore().GetResponseAccount(context.Background(), deleteResponseTestGroupID, deleteResponseTestID)
	require.NoError(t, err)
	require.Zero(t, accountID)
}

func newDeleteResponseAPIKeyTestService(upstream *httpUpstreamRecorder) *OpenAIGatewayService {
	repo := stubOpenAIAccountRepo{accounts: []Account{{
		ID:       12,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-delete-test",
			"base_url": "https://relay.example.com/v1",
		},
	}}}
	return &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo}
}

func TestDeleteOpenAIResponse_APIKeyAccountForwardsDeleteUpstream(t *testing.T) {
	upstreamBody := `{"id":"resp_delete_target","object":"response","deleted":true}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.MethodDelete, upstream.lastReq.Method)
	require.Equal(t, "https://relay.example.com/v1/responses/resp_delete_target", upstream.lastReq.URL.String())
	require.Equal(t, "Bearer sk-delete-test", upstream.lastReq.Header.Get("Authorization"))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, upstreamBody, rec.Body.String())
	requireDeleteResponseTestOwned(t, svc, false)
}

func TestDeleteOpenAIResponse_UpstreamFailureKeepsStateForRetry(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusInternalServerError,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"boom"}}`)),
	}}
	svc := newDeleteResponseAPIKeyTestService(upstream)
	bindDeleteResponseTestState(t, svc, 12)
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.Error(t, err)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	requireDeleteResponseTestOwned(t, svc, true)
}

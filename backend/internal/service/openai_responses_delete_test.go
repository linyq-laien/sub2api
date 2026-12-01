package service

import (
	"context"
	"encoding/json"
	"errors"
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

// newDeleteResponseSentinelCacheService backs the state store with a cache that
// reports a miss as ErrStickySessionNotFound, exactly like the Redis repository.
// Tests without a cache never exercise that path.
func newDeleteResponseSentinelCacheService(repo *fakeOpenAIResponseStateRepo, cache GatewayCache) *OpenAIGatewayService {
	svc := newOpenAIResponseStateTestService(repo)
	svc.cache = cache
	return svc
}

func seedDeleteResponseStateRecord(t *testing.T, repo *fakeOpenAIResponseStateRepo, userID, apiKeyID int64) {
	t.Helper()
	require.NoError(t, repo.Save(context.Background(), &OpenAIResponseStateRecord{
		GroupID: deleteResponseTestGroupID, ResponseID: deleteResponseTestID, UserID: userID, APIKeyID: apiKeyID,
		Model: "m", InputItems: json.RawMessage("[]"), OutputItems: json.RawMessage("[]"),
		ResponseObject: json.RawMessage(`{"id":"resp_delete_target"}`),
		CreatedAt:      time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}))
}

func TestDeleteOpenAIResponse_SentinelOwnerMissIsNotFoundNotUnavailable(t *testing.T) {
	svc := newDeleteResponseSentinelCacheService(newFakeOpenAIResponseStateRepo(), &schedulerTestGatewayCache{})
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
}

func TestDeleteOpenAIResponse_SentinelOwnerMissDeletesLocallyStoredTurn(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedDeleteResponseStateRecord(t, repo, deleteResponseTestUserID, deleteResponseTestAPIKeyID)
	svc := newDeleteResponseSentinelCacheService(repo, &schedulerTestGatewayCache{})
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"id":"resp_delete_target","object":"response","deleted":true}`, rec.Body.String())
	_, stillStored := repo.get(deleteResponseTestGroupID, deleteResponseTestID)
	require.False(t, stillStored)
}

func TestDeleteOpenAIResponse_SentinelOwnerMissKeepsForeignStoredTurn(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	seedDeleteResponseStateRecord(t, repo, deleteResponseTestUserID, deleteResponseTestAPIKeyID)
	svc := newDeleteResponseSentinelCacheService(repo, &schedulerTestGatewayCache{})
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID+1, deleteResponseTestAPIKeyID+1)

	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	_, stillStored := repo.get(deleteResponseTestGroupID, deleteResponseTestID)
	require.True(t, stillStored)
}

func TestDeleteOpenAIResponse_OwnerBoundByAnotherInstanceViaCacheIsDeleted(t *testing.T) {
	cache := &schedulerTestGatewayCache{}
	writer := newDeleteResponseSentinelCacheService(newFakeOpenAIResponseStateRepo(), cache)
	bindDeleteResponseTestState(t, writer, 11)
	reader := newDeleteResponseSentinelCacheService(newFakeOpenAIResponseStateRepo(), cache)
	c, rec := newDeleteResponseTestContext()

	err := reader.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	requireDeleteResponseTestOwned(t, reader, false)
	require.Empty(t, cache.sessionBindings, "owner and account bindings must be gone from the shared cache")
}

type failingOwnerLookupGatewayCache struct {
	schedulerTestGatewayCache
}

func (c *failingOwnerLookupGatewayCache) GetSessionAccountID(context.Context, int64, string) (int64, error) {
	return 0, errors.New("redis unavailable")
}

func TestDeleteOpenAIResponse_OwnerLookupCacheFailureStaysUnavailable(t *testing.T) {
	svc := newDeleteResponseSentinelCacheService(newFakeOpenAIResponseStateRepo(), &failingOwnerLookupGatewayCache{})
	c, rec := newDeleteResponseTestContext()

	err := svc.DeleteOpenAIResponse(context.Background(), c, deleteResponseTestGroupID, deleteResponseTestID, deleteResponseTestUserID, deleteResponseTestAPIKeyID)

	require.ErrorContains(t, err, "owner lookup")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newGetResponseRequest(t *testing.T, responseID string, userID, apiKeyID int64) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	c, rec := newResponseStateRequest(t, "", userID, apiKeyID)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses/"+responseID, nil)
	c.Params = gin.Params{{Key: "response_id", Value: responseID}}
	return c, rec
}

func TestGetResponse_StatelessUpstreamServesStoredFinalResponse(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_get_1", "Nice to meet you, Alice"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"input":"My name is Alice"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
	repo.waitFor(t, "resp_get_1")

	c, rec := newGetResponseRequest(t, "resp_get_1", responseStateTestUserID, responseStateTestAPIKeyID)
	h.GetResponse(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "resp_get_1", gjson.Get(rec.Body.String(), "id").String())
	require.Equal(t, "response", gjson.Get(rec.Body.String(), "object").String())
	require.Equal(t, "Nice to meet you, Alice", gjson.Get(rec.Body.String(), "output.0.content.0.text").String())
	_, accountIDs, _ := upstream.snapshot()
	require.Len(t, accountIDs, 1, "retrieval of a locally stored response must not reach any upstream")
}

func TestGetResponse_ForeignUserAndUnknownIDShareNotFound(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_get_private", "secret"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	repo.waitFor(t, "resp_get_private")

	cForeign, recForeign := newGetResponseRequest(t, "resp_get_private", responseStateTestUserID+1, responseStateTestAPIKeyID+1)
	h.GetResponse(cForeign)
	cMissing, recMissing := newGetResponseRequest(t, "resp_get_unknown", responseStateTestUserID, responseStateTestAPIKeyID)
	h.GetResponse(cMissing)

	require.Equal(t, http.StatusNotFound, recForeign.Code)
	require.Equal(t, http.StatusNotFound, recMissing.Code)
	require.NotContains(t, recForeign.Body.String(), "secret")
	require.Equal(t, gjson.Get(recMissing.Body.String(), "error.type").String(), gjson.Get(recForeign.Body.String(), "error.type").String())
}

func TestGetResponse_StoreFalseResponseIsNotRetrievable(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_get_unstored", "ok"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c1, rec1 := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"store":false,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Never(t, func() bool { return repo.count() > 0 }, 150*time.Millisecond, 10*time.Millisecond)

	c, rec := newGetResponseRequest(t, "resp_get_unstored", responseStateTestUserID, responseStateTestAPIKeyID)
	h.GetResponse(c)

	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGetResponse_RejectsMissingAuthenticationContext(t *testing.T) {
	h, _ := newResponseStateTestHandler(t, responseStateOAuthAccount(), newAstraProCapturedUpstream())
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses/resp_x", nil)
	c.Params = gin.Params{{Key: "response_id", Value: "resp_x"}}

	h.GetResponse(c)

	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func getStoredResponseObject(t *testing.T, h *OpenAIGatewayHandler, responseID string, userID, apiKeyID int64) (string, bool) {
	t.Helper()
	object, found, err := h.gatewayService.GetOpenAIResponseObject(context.Background(), responseStateTestGroupID, responseID, userID, apiKeyID)
	require.NoError(t, err)
	return string(object), found
}

func TestResponses_FinalResponseObjectIsRetrievableForOAuthAccount(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_obj_1", "Nice to meet you, Alice"))
			h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)

			c, rec := newResponseStateRequest(t, fmt.Sprintf(`{"model":"gpt-5.1","stream":%t,"input":"My name is Alice"}`, stream), responseStateTestUserID, responseStateTestAPIKeyID)
			h.Responses(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			repo.waitFor(t, "resp_obj_1")

			object, found := getStoredResponseObject(t, h, "resp_obj_1", responseStateTestUserID, responseStateTestAPIKeyID)
			require.True(t, found)
			require.Equal(t, "resp_obj_1", gjson.Get(object, "id").String())
			require.Equal(t, "response", gjson.Get(object, "object").String())
			require.Equal(t, "completed", gjson.Get(object, "status").String())
			require.Equal(t, int64(5), gjson.Get(object, "usage.total_tokens").Int())
			require.Equal(t, "Nice to meet you, Alice", gjson.Get(object, "output.0.content.0.text").String(),
				"output items streamed before the terminal event belong in the object")

			_, found = getStoredResponseObject(t, h, "resp_obj_1", responseStateTestUserID+1, responseStateTestAPIKeyID+1)
			require.False(t, found, "another user must not read the object")
		})
	}
}

func TestResponses_FinalResponseObjectMatchesClientBodyForChatCompatAccount(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateChatJSON("Nice to meet you, Alice"))
	h, repo := newResponseStateTestHandler(t, responseStateChatCompatAccount(), upstream)

	c, rec := newResponseStateRequest(t, `{"model":"deepseek-chat","stream":false,"input":"My name is Alice"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	id := gjson.GetBytes(rec.Body.Bytes(), "id").String()
	require.NotEmpty(t, id)
	repo.waitFor(t, id)

	object, found := getStoredResponseObject(t, h, id, responseStateTestUserID, responseStateTestAPIKeyID)
	require.True(t, found)
	require.JSONEq(t, rec.Body.String(), object, "retrieval must return what the client received from POST")
}

func TestResponses_StoreFalseLeavesNoRetrievableObject(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_obj_unstored", "ok"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)

	c, rec := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"store":false,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Never(t, func() bool { return repo.count() > 0 }, 150*time.Millisecond, 10*time.Millisecond)

	_, found := getStoredResponseObject(t, h, "resp_obj_unstored", responseStateTestUserID, responseStateTestAPIKeyID)
	require.False(t, found)
}

func TestResponses_DeletedTurnObjectIsNotRetrievable(t *testing.T) {
	upstream := newAstraProCapturedUpstream(responseStateOAuthSSE("resp_obj_gone", "ok"))
	h, repo := newResponseStateTestHandler(t, responseStateOAuthAccount(), upstream)
	c, rec := newResponseStateRequest(t, `{"model":"gpt-5.1","stream":true,"input":"hello"}`, responseStateTestUserID, responseStateTestAPIKeyID)
	h.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code)
	repo.waitFor(t, "resp_obj_gone")
	_, found := getStoredResponseObject(t, h, "resp_obj_gone", responseStateTestUserID, responseStateTestAPIKeyID)
	require.True(t, found)

	deleteCtx, deleteRec := newResponseStateRequest(t, "", responseStateTestUserID, responseStateTestAPIKeyID)
	require.NoError(t, h.gatewayService.DeleteOpenAIResponse(
		context.Background(), deleteCtx, responseStateTestGroupID, "resp_obj_gone", responseStateTestUserID, responseStateTestAPIKeyID))
	require.Equal(t, http.StatusOK, deleteRec.Code)

	_, found = getStoredResponseObject(t, h, "resp_obj_gone", responseStateTestUserID, responseStateTestAPIKeyID)
	require.False(t, found)
}

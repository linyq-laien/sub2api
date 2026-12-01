package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponseStateCapture_IncompleteTerminal(t *testing.T) {
	const object = `{"id":"resp_limit","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`
	for _, ct := range []string{"application/json", "text/event-stream"} {
		t.Run(ct, func(t *testing.T) {
			repo := newFakeOpenAIResponseStateRepo()
			svc := newOpenAIResponseStateTestService(repo)
			c, capture := newStateCaptureTestContext(t, svc, `{"model":"m","input":"hi"}`, ct)
			body := object
			if ct == "text/event-stream" {
				body = `data: {"type":"response.incomplete","response":` + object + "}\n\n"
			}
			_, err := c.Writer.WriteString(body)
			require.NoError(t, err)
			capture.Commit(oauthStateTestAccount())
			require.JSONEq(t, object, string(waitForStateRecord(t, repo, "resp_limit").ResponseObject))
		})
	}
}

func TestOpenAIResponseStateCapture_SSEStoresFinalResponseObjectWithFilledOutput(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "text/event-stream")
	require.NotNil(t, capture)

	// ChatGPT backend behaviour: the terminal event carries an empty output.
	stream := "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"héllo\"}]}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_obj\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-x\",\"output\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":2,\"total_tokens\":5}}}\n\n" +
		"data: [DONE]\n\n"
	for i := 0; i < len(stream); i += 11 {
		_, err := c.Writer.WriteString(stream[i:min(i+11, len(stream))])
		require.NoError(t, err)
	}
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_obj")
	object := record.ResponseObject
	require.True(t, gjson.ValidBytes(object))
	require.Equal(t, "resp_obj", gjson.GetBytes(object, "id").String())
	require.Equal(t, "completed", gjson.GetBytes(object, "status").String())
	require.Equal(t, int64(5), gjson.GetBytes(object, "usage.total_tokens").Int())
	require.Equal(t, "héllo", gjson.GetBytes(object, "output.0.content.0.text").String())
	require.JSONEq(t, string(record.OutputItems), gjson.GetBytes(object, "output").Raw,
		"the retrievable object and the continuation output must agree")
}

func TestOpenAIResponseStateCapture_SSEKeepsTerminalEventOutputInObject(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "text/event-stream")

	_, err := c.Writer.WriteString(
		"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"content\":\"partial\"}}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_term\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":\"final\"}]}}\n\n")
	require.NoError(t, err)
	capture.Commit(oauthStateTestAccount())

	object := waitForStateRecord(t, repo, "resp_term").ResponseObject
	require.Equal(t, "final", gjson.GetBytes(object, "output.0.content").String())
	require.Equal(t, int64(1), gjson.GetBytes(object, "output.#").Int())
}

func TestOpenAIResponseStateCapture_JSONStoresBodyAsFinalResponseObject(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "application/json")
	body := `{"id":"resp_json_obj","object":"response","created_at":1700000000,"status":"completed","model":"gpt-x","output":[{"type":"message","content":"ok"}],"usage":{"total_tokens":4}}`

	_, err := c.Writer.WriteString(body + "\n")
	require.NoError(t, err)
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_json_obj")
	require.JSONEq(t, body, string(record.ResponseObject))
}

func TestOpenAIResponseStateCapture_ObjectAboveRecordLimitKeepsContinuationOnly(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo) // MaxRecordBytes: 4096
	c, capture := newStateCaptureTestContext(t, svc, `{"model":"gpt-x","input":"hi"}`, "text/event-stream")

	// The output fits the record bound; the terminal event echoes a large
	// instructions field, so the filled-in object does not.
	item := `{"type":"message","content":"` + strings.Repeat("a", 2500) + `"}`
	_, err := c.Writer.WriteString(
		"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":" + item + "}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_big\",\"status\":\"completed\",\"instructions\":\"" + strings.Repeat("i", 1800) + "\",\"output\":[]}}\n\n")
	require.NoError(t, err)
	capture.Commit(oauthStateTestAccount())

	record := waitForStateRecord(t, repo, "resp_big")
	require.Len(t, gjson.GetBytes(record.OutputItems, "0.content").String(), 2500, "continuation state is still saved")
	require.Empty(t, record.ResponseObject)
	object, found, err := svc.GetOpenAIResponseObject(context.Background(), stateTestGroupID, "resp_big", stateTestUserID, stateTestAPIKeyID)
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, object)
}

func TestGetOpenAIResponseObject_OwnerScopedAndNeverLeaks(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	save := func(record OpenAIResponseStateRecord) {
		record.GroupID = stateTestGroupID
		record.Model = "m"
		record.CreatedAt = time.Now()
		if record.ExpiresAt.IsZero() {
			record.ExpiresAt = time.Now().Add(time.Hour)
		}
		require.NoError(t, repo.Save(context.Background(), &record))
	}
	object := json.RawMessage(`{"id":"resp_own","object":"response","status":"completed"}`)
	save(OpenAIResponseStateRecord{ResponseID: "resp_own", UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID, ResponseObject: object})
	save(OpenAIResponseStateRecord{ResponseID: "resp_expired", UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID, ResponseObject: object, ExpiresAt: time.Now().Add(-time.Minute)})
	save(OpenAIResponseStateRecord{ResponseID: "resp_legacy", UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID})
	save(OpenAIResponseStateRecord{ResponseID: "resp_keyonly", UserID: 0, APIKeyID: stateTestAPIKeyID, ResponseObject: object})

	tests := []struct {
		name             string
		groupID          int64
		id               string
		userID, apiKeyID int64
		found            bool
		disableFeature   bool
	}{
		{name: "owner", groupID: stateTestGroupID, id: "resp_own", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID, found: true},
		{name: "same user other key", groupID: stateTestGroupID, id: "resp_own", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID + 1, found: true},
		{name: "other user", groupID: stateTestGroupID, id: "resp_own", userID: stateTestUserID + 1, apiKeyID: stateTestAPIKeyID + 1},
		{name: "other group", groupID: stateTestGroupID + 1, id: "resp_own", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID},
		{name: "expired", groupID: stateTestGroupID, id: "resp_expired", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID},
		{name: "recorded before object column", groupID: stateTestGroupID, id: "resp_legacy", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID},
		{name: "unknown id", groupID: stateTestGroupID, id: "resp_nope", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID},
		{name: "blank id", groupID: stateTestGroupID, id: "  ", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID},
		{name: "unknown owner user", groupID: stateTestGroupID, id: "resp_own", userID: 0, apiKeyID: stateTestAPIKeyID},
		{name: "unknown owner key", groupID: stateTestGroupID, id: "resp_own", userID: stateTestUserID, apiKeyID: 0},
		{name: "key-only record matches its key", groupID: stateTestGroupID, id: "resp_keyonly", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID, found: true},
		{name: "key-only record other key", groupID: stateTestGroupID, id: "resp_keyonly", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID + 1},
		{name: "feature disabled", groupID: stateTestGroupID, id: "resp_own", userID: stateTestUserID, apiKeyID: stateTestAPIKeyID, disableFeature: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc.cfg.Gateway.OpenAIResponseState.Enabled = !tt.disableFeature
			got, found, err := svc.GetOpenAIResponseObject(context.Background(), tt.groupID, tt.id, tt.userID, tt.apiKeyID)
			require.NoError(t, err)
			require.Equal(t, tt.found, found)
			if tt.found {
				require.JSONEq(t, string(object), string(got))
			} else {
				require.Nil(t, got, "a miss must not carry any record data")
			}
		})
	}
}

func TestGetOpenAIResponseObject_DeletedTurnIsGone(t *testing.T) {
	repo := newFakeOpenAIResponseStateRepo()
	svc := newOpenAIResponseStateTestService(repo)
	require.NoError(t, repo.Save(context.Background(), &OpenAIResponseStateRecord{
		GroupID: stateTestGroupID, ResponseID: "resp_del", UserID: stateTestUserID, APIKeyID: stateTestAPIKeyID,
		ResponseObject: json.RawMessage(`{"id":"resp_del"}`), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}))
	_, found, err := svc.GetOpenAIResponseObject(context.Background(), stateTestGroupID, "resp_del", stateTestUserID, stateTestAPIKeyID)
	require.NoError(t, err)
	require.True(t, found)

	deleted, err := svc.DeleteOpenAIResponseState(context.Background(), stateTestGroupID, "resp_del", stateTestUserID, stateTestAPIKeyID)
	require.NoError(t, err)
	require.True(t, deleted)

	_, found, err = svc.GetOpenAIResponseObject(context.Background(), stateTestGroupID, "resp_del", stateTestUserID, stateTestAPIKeyID)
	require.NoError(t, err)
	require.False(t, found)
}

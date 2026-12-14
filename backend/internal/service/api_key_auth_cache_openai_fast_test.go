package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCrossPlatformRouteAuthRoundtrip(t *testing.T) {
	const id = int64(7)
	group := &Group{ID: id, Platform: PlatformOpenAI, CrossPlatformRoutes: CrossPlatformRoutesForGroup(id, []CompositeModelRoute{
		{GroupID: id, Enabled: true, PublicModel: "gpt-6.", MatchType: "prefix", Endpoint: "responses", TargetPlatform: PlatformGrok, UpstreamModel: "grok-4.7"},
		{GroupID: id, Enabled: true, PublicModel: "gpt-6-astra", MatchType: "exact", Endpoint: "any", TargetPlatform: PlatformOpenCodeGo, UpstreamModel: "kimi-k3"},
		{GroupID: id + 1, Enabled: true, PublicModel: "gpt-6.1-sol", MatchType: "exact", Endpoint: "any", TargetPlatform: PlatformOpenCodeGo, UpstreamModel: "wrong-group"},
	})}
	svc := &APIKeyService{}
	key := &APIKey{ID: 1, User: &User{ID: 1}, GroupID: &group.ID, Group: group}
	payload, err := json.Marshal(svc.snapshotFromAPIKey(context.Background(), key))
	require.NoError(t, err)
	var snapshot APIKeyAuthSnapshot
	require.NoError(t, json.Unmarshal(payload, &snapshot))
	g := svc.snapshotToAPIKey("test", &snapshot).Group
	require.Equal(t, PlatformGrok, g.ResolveCrossPlatformRoute("gpt-6.1-sol", "responses").TargetPlatform)
	require.False(t, g.ResolveCrossPlatformRoute("gpt-6.1-sol", "chat_completions").Matched)
	require.Equal(t, []string{"gpt-6-astra"}, openAIConfiguredCodexModelIDsForGroup(nil, g))
}

func TestAPIKeyAuthSnapshotGroupForceOpenAIFastRoundtrip(t *testing.T) {
	groupID := int64(50)
	apiKey := &APIKey{
		ID: 82, UserID: 40, GroupID: &groupID, Key: "sk-fast-roundtrip", Status: StatusActive,
		User: &User{ID: 40, Status: StatusActive},
		Group: &Group{
			ID: groupID, Name: "fast-roundtrip", Platform: PlatformOpenAI, Status: StatusActive,
			Hydrated: true, ForceOpenAIFast: true, FreeOpenAIFast: true,
		},
	}
	svc := &APIKeyService{}

	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.NotNil(t, materialized.Group)
	require.True(t, materialized.Group.Hydrated)
	require.True(t, materialized.Group.ForceOpenAIFast)
	require.True(t, materialized.Group.FreeOpenAIFast)
	require.Equal(t, apiKeyAuthSnapshotVersion, cached.Snapshot.Version)
}

func TestAPIKeyAuthSnapshotGroupForceOpenAIUltrafastRoundtrip(t *testing.T) {
	groupID := int64(51)
	apiKey := &APIKey{
		ID: 83, UserID: 40, GroupID: &groupID, Key: "sk-ultrafast-roundtrip", Status: StatusActive,
		User: &User{ID: 40, Status: StatusActive},
		Group: &Group{
			ID: groupID, Name: "ultrafast-roundtrip", Platform: PlatformOpenAI, Status: StatusActive,
			Hydrated: true, ForceOpenAIUltrafast: true,
		},
	}
	svc := &APIKeyService{}

	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	require.Contains(t, string(payload), `"force_openai_ultrafast":true`)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.NotNil(t, materialized.Group)
	require.True(t, materialized.Group.ForceOpenAIUltrafast)
	require.False(t, materialized.Group.ForceOpenAIFast)
}

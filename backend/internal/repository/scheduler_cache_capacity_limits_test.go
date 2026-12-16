//go:build unit

package repository

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// The scheduler admits sessions against the account it reads back from the
// scheduler cache. A capacity limit the projection drops reads as "no limit"
// there, so the limit an administrator saved would never apply.
func TestFilterSchedulerExtra_KeepsCapacityLimits(t *testing.T) {
	filtered := filterSchedulerExtra(map[string]any{
		"max_sessions":                 8,
		"session_idle_timeout_minutes": 7,
		"input_token_window_limit":     1_000_000,
		"unknown_key":                  "dropped",
	})

	raw, err := json.Marshal(filtered)
	require.NoError(t, err)
	var extra map[string]any
	require.NoError(t, json.Unmarshal(raw, &extra))

	account := &service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Extra: extra}
	require.Equal(t, 8, account.GetMaxSessions())
	require.Equal(t, 7, account.GetSessionIdleTimeoutMinutes())
	require.Equal(t, int64(1_000_000), account.GetInputTokenWindowLimit())
	require.NotContains(t, extra, "unknown_key")
}

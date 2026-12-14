package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpsAccountModelTrafficIdleMappedCooldown(t *testing.T) {
	until := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"model_mapping": map[string]any{"alias": "gpt-6.3-astra", "second": "gpt-6.1-sol"}},
	}
	setAccountModelRateLimitSnapshot(a, "gpt-6.3-astra", until, "temp_unschedulable", time.Now())
	setAccountModelRateLimitSnapshot(a, "gpt-6.1-sol", until.Add(-2*time.Hour), "temp_unschedulable", time.Now())
	rows := (&OpsService{}).accountModelRows(context.Background(), a, []OpsTrafficBucket{{AccountID: 1, Model: "second", OpsTrafficMetrics: OpsTrafficMetrics{Success: 7}}})
	byModel := map[string]OpsModelTraffic{}
	for _, row := range rows {
		byModel[row.Model] = row
	}
	require.Equal(t, "gpt-6.3-astra", byModel["alias"].MappedModel)
	require.Equal(t, &until, byModel["alias"].CooldownUntil)
	require.Zero(t, byModel["alias"].Success)
	require.EqualValues(t, 7, byModel["second"].Success)
	require.Nil(t, byModel["second"].CooldownUntil)
}

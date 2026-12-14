//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsOpenAIAccountTraffic(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{})
	group := mustCreateGroup(t, client, &service.Group{Name: "ops-traffic", Platform: service.PlatformOpenAI})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID})
	add := func(name, platform string) int64 {
		a := mustCreateAccount(t, client, &service.Account{Name: name, Platform: platform})
		mustBindAccountToGroup(t, client, a.ID, group.ID, 1)
		return a.ID
	}
	a := add("retry", service.PlatformOpenAI)
	b := add("winner", service.PlatformOpenAI)
	idle := add("idle", service.PlatformOpenAI)
	other := add("other", service.PlatformGrok)
	t.Cleanup(func() {
		for _, stmt := range []string{"DELETE FROM usage_logs WHERE group_id=$1", "DELETE FROM ops_error_logs WHERE group_id=$1", "DELETE FROM account_groups WHERE group_id=$1", "DELETE FROM groups WHERE id=$1"} {
			_, err := integrationDB.ExecContext(ctx, stmt, group.ID)
			require.NoError(t, err)
		}
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id IN ($1,$2,$3,$4)", a, b, idle, other)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM api_keys WHERE id=$1", key.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM users WHERE id=$1", user.ID)
		require.NoError(t, err)
	})
	now := time.Now().UTC().Truncate(time.Second)
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET temp_unschedulable_until=$1,
	 temp_unschedulable_reason='{"matched_keyword":"openai_oauth_503_overload"}' WHERE id=$2`, now.Add(time.Hour), idle)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO usage_logs(user_id,api_key_id,group_id,account_id,model,created_at)
	 VALUES ($1,$2,$3,$4,'gpt-test',$6),($1,$2,$3,$5,'gpt-test',$6),($1,$2,$3,$4,'gpt-test',$6::timestamptz + interval '1 hour')`, user.ID, key.ID, group.ID, b, other, now)
	require.NoError(t, err)
	chain := fmt.Sprintf(`[{"account_id":%d,"upstream_status_code":503},{"account_id":%d,"upstream_status_code":503},{"account_id":%d,"upstream_status_code":502}]`, a, a, b)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO ops_error_logs(group_id,account_id,request_id,status_code,upstream_status_code,upstream_errors,is_count_tokens,created_at,error_phase,error_type) VALUES
	 ($1,$3,'recovered',200,502,$5,false,$4,'upstream','upstream_error'),
	 ($1,$2,'terminal',503,503,NULL,false,$4::timestamptz + interval '1 minute','upstream','upstream_error'),
	 ($1,$2,NULL,502,502,'[]',false,$4,'upstream','upstream_error'),
	 ($1,$2,NULL,502,502,'null',false,$4,'upstream','upstream_error'),
	 ($1,$2,'other',429,429,NULL,false,$4,'upstream','upstream_error'),
	 ($1,$2,'skip',503,503,NULL,true,$4,'upstream','upstream_error'),
	 ($1,NULL,'unassigned',503,NULL,NULL,false,$4,'request','api_error'),
	 ($1,$3,'outside',503,503,NULL,false,$4::timestamptz - interval '1 minute','upstream','upstream_error')`, group.ID, a, b, now, chain)
	require.NoError(t, err)
	svc := service.NewOpsService(NewOpsRepository(integrationDB), nil, nil, NewAccountRepository(client, integrationDB, nil), nil, nil, nil, nil, nil, nil, nil)
	filter := &service.OpsDashboardFilter{StartTime: now, EndTime: now.Add(time.Hour), GroupID: &group.ID, Platform: service.PlatformOpenAI}
	out, err := svc.GetAccountTraffic(ctx, filter)
	require.NoError(t, err)
	byID := make(map[int64]service.OpsAccountTraffic)
	for _, row := range out {
		byID[row.AccountID] = row
	}
	require.NotContains(t, byID, other)
	require.Equal(t, "paused_503", byID[idle].State)
	require.NotNil(t, byID[idle].PauseUntil)
	require.EqualValues(t, 0, byID[idle].Success+byID[idle].Failed)
	require.EqualValues(t, 4, byID[a].Failed)
	require.EqualValues(t, 1, byID[a].Final503)
	require.EqualValues(t, 3, byID[a].Upstream503)
	require.EqualValues(t, 2, byID[a].Affected503)
	require.EqualValues(t, 2, byID[a].Final502)
	require.EqualValues(t, 2, byID[a].Affected502)
	require.NotNil(t, byID[a].Last503ID)
	require.True(t, now.Add(time.Minute).Equal(*byID[a].Last503At))
	require.EqualValues(t, 1, byID[b].Success)
	require.EqualValues(t, 0, byID[b].Failed)
	require.EqualValues(t, 1, byID[b].Upstream502)
	require.EqualValues(t, 0, byID[b].Upstream503)

	// Two accounts share the incoming model; retries are not charged to the winner.
	_, err = integrationDB.ExecContext(ctx, `UPDATE ops_error_logs SET requested_model='public-alias', model='actual' WHERE group_id=$1 AND request_id='recovered'`, group.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE usage_logs SET requested_model='public-alias',duration_ms=431,first_token_ms=95 WHERE group_id=$1 AND account_id=$2`, group.ID, b)
	require.NoError(t, err)
	model := func(id int64, name string) service.OpsModelTraffic {
		t.Helper()
		rows, err := svc.GetAccountModelTraffic(ctx, filter, id)
		require.NoError(t, err)
		for _, row := range rows {
			if row.Model == name {
				return row
			}
		}
		t.Fatalf("missing model %s", name)
		return service.OpsModelTraffic{}
	}
	retried := model(a, "public-alias")
	require.EqualValues(t, 2, retried.Upstream503)
	require.EqualValues(t, 1, retried.Affected503)
	require.Zero(t, retried.Success+retried.Failed)
	require.EqualValues(t, 1, model(a, "").Final503)
	won := model(b, "public-alias")
	require.EqualValues(t, 1, won.Success)
	require.EqualValues(t, 1, won.Upstream502)
	require.Zero(t, won.Upstream503)
	require.EqualValues(t, 431, *won.AvgDurationMs)
	require.EqualValues(t, 95, *won.AvgTTFTMs)
	_, err = svc.GetAccountModelTraffic(ctx, filter, other)
	require.ErrorIs(t, err, service.ErrAccountNotFound)
	filter.Platform = service.PlatformGrok
	require.EqualValues(t, 1, model(other, "gpt-test").Success)
	unbound := group.ID + 1
	filter.GroupID = &unbound
	_, err = svc.GetAccountModelTraffic(ctx, filter, other)
	require.ErrorIs(t, err, service.ErrAccountNotFound)
}

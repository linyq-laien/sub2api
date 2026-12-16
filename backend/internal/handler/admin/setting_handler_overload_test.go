package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type overloadSettingsRepo struct{ settingHandlerRepoStub }

func (s *overloadSettingsRepo) Set(ctx context.Context, key, value string) error {
	return s.SetMultiple(ctx, map[string]string{key: value})
}

func TestOpenAI503AdminSettings(t *testing.T) {
	svc := service.NewSettingService(&overloadSettingsRepo{}, &config.Config{})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	request := func(body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPut, "/admin/settings/overload-cooldown", strings.NewReader(body))
		if body == "" {
			h.GetOverloadCooldownSettings(c)
		} else {
			h.UpdateOverloadCooldownSettings(c)
		}
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	good := `{"enabled":false,"cooldown_minutes":10,"openai_503":{"enabled":true,"window_minutes":15,"failure_threshold":20,"cooldown_hours":48}}`
	require.True(t, gjson.Get(request(good, 200), "data.openai_503.enabled").Bool())
	request(strings.Replace(good, `"cooldown_hours":48`, `"cooldown_hours":0`, 1), 400)
	request(`{"enabled":true,"cooldown_minutes":5}`, 200)
	stored := request("", 200)
	require.Equal(t, int64(48), gjson.Get(stored, "data.openai_503.cooldown_hours").Int())
	require.True(t, gjson.Get(stored, "data.openai_503.enabled").Bool())
	require.Equal(t, int64(5), gjson.Get(stored, "data.cooldown_minutes").Int())
}

func TestOpenAIBackoffAdminSettings(t *testing.T) {
	svc := service.NewSettingService(&overloadSettingsRepo{}, &config.Config{})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	request := func(body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPut, "/admin/settings/overload-cooldown", strings.NewReader(body))
		if body == "" {
			h.GetOverloadCooldownSettings(c)
		} else {
			h.UpdateOverloadCooldownSettings(c)
		}
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	// Honoring the upstream wait is on until an administrator switches it off.
	require.JSONEq(t, `{"enabled":true,"max_cooldown_minutes":60,"recovery_step_minutes":3}`, gjson.Get(request("", 200), "data.openai_backoff").Raw)

	good := `{"enabled":false,"cooldown_minutes":10,"openai_backoff":{"enabled":false,"max_cooldown_minutes":30,"recovery_step_minutes":0}}`
	require.JSONEq(t, `{"enabled":false,"max_cooldown_minutes":30,"recovery_step_minutes":0}`, gjson.Get(request(good, 200), "data.openai_backoff").Raw)
	request(strings.Replace(good, `"max_cooldown_minutes":30`, `"max_cooldown_minutes":181`, 1), 400)
	request(`{"enabled":true,"cooldown_minutes":5}`, 200)
	require.JSONEq(t, `{"enabled":false,"max_cooldown_minutes":30,"recovery_step_minutes":0}`, gjson.Get(request("", 200), "data.openai_backoff").Raw)
}

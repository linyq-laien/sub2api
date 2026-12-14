package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsAccountTrafficRejectsInvalidScope(t *testing.T) {
	for _, tc := range []struct {
		query   string
		enabled bool
		status  int
	}{
		{"time_range=1h", false, http.StatusNotFound},
		{"group_id=0", true, http.StatusBadRequest},
		{"group_id=abc", true, http.StatusBadRequest},
		{"account_id=0", true, http.StatusBadRequest},
		{"account_id=abc", true, http.StatusBadRequest},
		{"account_id=2&platform=composite", true, http.StatusBadRequest},
		{"account_id=2", false, http.StatusNotFound},
		{"start_time=2026-01-01T00:00:00Z&end_time=2026-02-01T00:00:00Z", true, http.StatusBadRequest},
	} {
		t.Run(tc.query, func(t *testing.T) {
			svc := service.NewOpsService(nil, nil, &config.Config{Ops: config.OpsConfig{Enabled: tc.enabled}}, nil, nil, nil, nil, nil, nil, nil, nil)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/traffic?"+tc.query, nil)
			NewOpsHandler(svc).GetAccountTraffic(c)
			require.Equal(t, tc.status, w.Code)
		})
	}
}

//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubAccountDetectAdminSvc struct {
	service.AdminService
	account *service.Account
}

func (s *stubAccountDetectAdminSvc) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	if s.account == nil || s.account.ID != id {
		return nil, service.ErrAccountNotFound
	}
	return s.account, nil
}

func TestAdminAccountDetectHandlersGuardAuthAndAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	adminSvc := &stubAccountDetectAdminSvc{account: &service.Account{ID: 11, Name: "acc", Platform: service.PlatformOpenAI}}
	h := &AccountHandler{adminService: adminSvc}

	// nil keyDetectService -> 500 after auth/id, no panic.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "abc"}}
	h.GetKeyDetectOptions(c)
	require.Equal(t, http.StatusInternalServerError, rec.Code)

	h.SetKeyDetectService(service.NewKeyDetectService(&config.Config{}, nil, nil))

	run := func(method, body string, withSubject bool, paramID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(method, "/admin/accounts/"+paramID, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx.Request = req
		ctx.Params = gin.Params{{Key: "id", Value: paramID}}
		if withSubject {
			ctx.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 77})
		}
		if method == http.MethodGet {
			h.GetKeyDetectOptions(ctx)
		} else {
			h.DetectKeyModel(ctx)
		}
		return w
	}

	require.Equal(t, http.StatusBadRequest, run(http.MethodGet, "", true, "bad-id").Code)
	require.Equal(t, http.StatusNotFound, run(http.MethodGet, "", true, "999").Code)
	require.Equal(t, http.StatusUnauthorized, run(http.MethodGet, "", false, "11").Code)
	// No active admin key in repo (nil repo) -> clean 400 ErrNoAdminAPIKeyAvailable message, never plaintext leak.
	w := run(http.MethodPost, `{"model":"gpt-6.1-sol"}`, true, "11")
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "no active API key")
}

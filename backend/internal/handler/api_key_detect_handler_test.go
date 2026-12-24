//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type detectStubKeyRepo struct {
	service.APIKeyRepository
	key *service.APIKey
}

func (r *detectStubKeyRepo) GetByID(_ context.Context, _ int64) (*service.APIKey, error) {
	return r.key, nil
}

func TestAPIKeyDetectHandlersEnforceOwnershipAndAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &detectStubKeyRepo{key: &service.APIKey{ID: 10, UserID: 1, Key: "sk-owner-key"}}
	h := NewAPIKeyHandler(service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, nil), nil)

	routes := []struct {
		method string
		path   string
		body   string
		fn     gin.HandlerFunc
	}{
		{http.MethodGet, "/keys/10/detect/options", "", h.GetKeyDetectOptions},
		{http.MethodPost, "/keys/10/detect", `{"model":"gpt-5"}`, h.DetectKeyModel},
	}

	for _, rt := range routes {
		run := func(userID int64, withAuth bool, paramID string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			c.Params = gin.Params{{Key: "id", Value: paramID}}
			if withAuth {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})
			}
			rt.fn(c)
			return rec
		}

		require.Equal(t, http.StatusUnauthorized, run(0, false, "10").Code)
		require.Equal(t, http.StatusBadRequest, run(1, true, "abc").Code)
		require.Equal(t, http.StatusNotFound, run(2, true, "10").Code, "other user's key must look like 404")
		require.Equal(t, http.StatusInternalServerError, run(1, true, "10").Code, "owner passes ownership check and reaches service layer")
	}
}

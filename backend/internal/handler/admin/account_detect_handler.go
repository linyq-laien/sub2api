package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// SetKeyDetectService attaches the Dubias model check service (wired in ProvideAdminHandlers).
func (h *AccountHandler) SetKeyDetectService(s *service.KeyDetectService) {
	h.keyDetectService = s
}

// accountCandidateModelIDs returns request-side model IDs from the account's model_mapping
// or platform catalog, following GetAvailableModels conventions.
func (h *AccountHandler) accountCandidateModelIDs(ctx context.Context, account *service.Account) []string {
	if mapping := account.GetModelMapping(); len(mapping) > 0 {
		ids := make([]string, 0, len(mapping))
		for id := range mapping {
			if strings.Contains(id, "*") || strings.TrimSpace(id) == "" {
				continue
			}
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			return ids
		}
	}

	if account.IsOpenAI() && h.accountTestService != nil {
		fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		models, err := h.accountTestService.FetchOpenAIAccountModels(fetchCtx, account)
		cancel()
		if err == nil && len(models) > 0 {
			ids := make([]string, 0, len(models))
			for _, m := range models {
				if m.ID != "" {
					ids = append(ids, m.ID)
				}
			}
			if len(ids) > 0 {
				return ids
			}
		}
	}

	switch {
	case account.IsGemini():
		ids := make([]string, 0, len(geminicli.DefaultModels))
		for _, m := range geminicli.DefaultModels {
			ids = append(ids, m.ID)
		}
		return ids
	case account.Platform == service.PlatformGrok:
		models := xai.DefaultModels()
		ids := make([]string, 0, len(models))
		for _, m := range models {
			ids = append(ids, m.ID)
		}
		return ids
	case account.IsAnthropic():
		ids := make([]string, 0, len(claude.DefaultModels))
		for _, m := range claude.DefaultModels {
			ids = append(ids, m.ID)
		}
		return ids
	default:
		ids := make([]string, 0, len(openai.DefaultModels))
		for _, m := range openai.DefaultModels {
			ids = append(ids, m.ID)
		}
		return ids
	}
}

func (h *AccountHandler) loadAccountForDetect(c *gin.Context) (*service.Account, bool) {
	if h.keyDetectService == nil {
		response.InternalError(c, "Key detect service is not configured")
		return nil, false
	}

	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return nil, false
	}

	account, err := h.adminService.GetAccount(c.Request.Context(), accountID)
	if err != nil || account == nil {
		response.NotFound(c, "Account not found")
		return nil, false
	}
	return account, true
}

// GetKeyDetectOptions returns account model candidates, default protocol and masked admin key info.
// GET /api/v1/admin/accounts/:id/detect/options
func (h *AccountHandler) GetKeyDetectOptions(c *gin.Context) {
	account, ok := h.loadAccountForDetect(c)
	if !ok {
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}

	models := h.accountCandidateModelIDs(c.Request.Context(), account)
	opts, err := h.keyDetectService.BuildOptions(c.Request.Context(), account.Platform, models, subject.UserID)
	if err != nil {
		if errors.Is(err, service.ErrNoAdminAPIKeyAvailable) {
			response.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, opts)
}

// DetectKeyModel runs one Dubias fingerprint round against loopback gateway using an admin API key.
// POST /api/v1/admin/accounts/:id/detect
func (h *AccountHandler) DetectKeyModel(c *gin.Context) {
	account, ok := h.loadAccountForDetect(c)
	if !ok {
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}

	var req service.KeyDetectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}

	result, err := h.keyDetectService.Detect(c.Request.Context(), subject.UserID, account.Platform, req)
	if err != nil {
		if c.Request.Context().Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		switch {
		case errors.Is(err, service.ErrInvalidKeyDetectRequest), errors.Is(err, service.ErrNoAdminAPIKeyAvailable):
			response.BadRequest(c, err.Error())
		case errors.Is(err, service.ErrKeyDetectBusy):
			response.Error(c, http.StatusTooManyRequests, err.Error())
		default:
			response.ErrorFrom(c, err)
		}
		return
	}

	response.Success(c, result)
}

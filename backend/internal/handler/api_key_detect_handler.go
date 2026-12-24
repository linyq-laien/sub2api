package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

func (h *APIKeyHandler) getOwnedKeyForDetect(c *gin.Context) (*service.APIKey, bool) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return nil, false
	}

	keyID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid key ID")
		return nil, false
	}

	key, err := h.apiKeyService.GetByID(c.Request.Context(), keyID)
	if err != nil {
		response.ErrorFrom(c, err)
		return nil, false
	}
	if key == nil || key.UserID != subject.UserID {
		response.NotFound(c, "API key not found")
		return nil, false
	}
	return key, true
}

// GetKeyDetectOptions returns candidate models and default protocol for Dubias detection.
// GET /api/v1/keys/:id/detect/options
func (h *APIKeyHandler) GetKeyDetectOptions(c *gin.Context) {
	key, ok := h.getOwnedKeyForDetect(c)
	if !ok {
		return
	}
	if h.keyDetectService == nil {
		response.InternalError(c, "Key detect service is not configured")
		return
	}

	opts, err := h.keyDetectService.ListModels(c.Request.Context(), key)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, opts)
}

// DetectKeyModel runs one Dubias fingerprint round for the user's API key via the local gateway.
// POST /api/v1/keys/:id/detect
func (h *APIKeyHandler) DetectKeyModel(c *gin.Context) {
	key, ok := h.getOwnedKeyForDetect(c)
	if !ok {
		return
	}
	if h.keyDetectService == nil {
		response.InternalError(c, "Key detect service is not configured")
		return
	}

	var req service.KeyDetectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}

	result, err := h.keyDetectService.Detect(c.Request.Context(), key, req)
	if err != nil {
		if c.Request.Context().Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		switch {
		case errors.Is(err, service.ErrInvalidKeyDetectRequest):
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

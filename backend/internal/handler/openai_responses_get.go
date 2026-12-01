package handler

import (
	"net/http"
	"strings"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// GetResponse handles GET /v1/responses/{response_id}. Like DeleteResponse it
// neither selects an account through the scheduler nor records usage: reads are
// not billed and must reach the account that served the response (or the
// gateway's own stored copy).
func (h *OpenAIGatewayHandler) GetResponse(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.get_response",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}
	responseID := strings.TrimSpace(c.Param("response_id"))
	if responseID == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "response_id is required")
		return
	}
	groupID := int64(0)
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	if err := h.gatewayService.GetOpenAIResponse(c.Request.Context(), c, groupID, responseID, subject.UserID, apiKey.ID); err != nil {
		reqLog.Warn("openai.get_response_failed", zap.Error(err))
	}
}

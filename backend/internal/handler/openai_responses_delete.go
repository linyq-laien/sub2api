package handler

import (
	"net/http"
	"strings"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// DeleteResponse handles DELETE /v1/responses/{response_id}. It neither
// selects an account through the scheduler nor records usage: deletion is not
// billed and must reach the account that served the response.
func (h *OpenAIGatewayHandler) DeleteResponse(c *gin.Context) {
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
		"handler.openai_gateway.delete_response",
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
	if err := h.gatewayService.DeleteOpenAIResponse(c.Request.Context(), c, groupID, responseID, subject.UserID, apiKey.ID); err != nil {
		reqLog.Warn("openai.delete_response_failed", zap.Error(err))
	}
}

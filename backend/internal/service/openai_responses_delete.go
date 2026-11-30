package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const openAIResponseDeleteBodyLimitBytes = 64 << 10

// DeleteOpenAIResponse handles DELETE /v1/responses/{response_id}.
//
// Only the downstream owner recorded when the response was created (an owner
// binding or a locally stored turn) may delete it. Missing and foreign IDs share
// one 404 so the endpoint is not an existence oracle. Responses served by an
// OpenAI API-key account keep state upstream, so the delete is forwarded to that
// account. Other upstreams (ChatGPT OAuth, Chat Completions providers, stateless
// native Responses) keep nothing retrievable, so removing the gateway's
// continuation state (local record and bindings) is the whole deletion.
func (s *OpenAIGatewayService) DeleteOpenAIResponse(
	ctx context.Context,
	c *gin.Context,
	groupID int64,
	responseID string,
	userID, apiKeyID int64,
) error {
	responseID = strings.TrimSpace(responseID)
	owned, err := s.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, userID, apiKeyID)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusServiceUnavailable, "api_error", "Response state is temporarily unavailable")
		return fmt.Errorf("delete response: owner lookup: %w", err)
	}
	if owned {
		accountID, _ := s.getOpenAIWSStateStore().GetResponseAccount(ctx, groupID, responseID)
		if account := s.openAIResponseDeleteAccount(ctx, accountID); account != nil && account.IsOpenAIApiKey() {
			return s.forwardOpenAIResponseDelete(ctx, c, groupID, account, responseID)
		}
	}

	// Turns recorded locally for stateless upstreams carry no owner binding;
	// the record itself proves ownership.
	recordDeleted, err := s.DeleteOpenAIResponseState(ctx, groupID, responseID, userID, apiKeyID)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusServiceUnavailable, "api_error", "Response state is temporarily unavailable")
		return fmt.Errorf("delete response: delete state record: %w", err)
	}
	if !owned && !recordDeleted {
		writeOpenAIResponseNotFound(c, responseID)
		return nil
	}

	if err := s.forgetOpenAIResponse(ctx, groupID, responseID); err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusServiceUnavailable, "api_error", "Response state is temporarily unavailable")
		return fmt.Errorf("delete response: clear bindings: %w", err)
	}
	c.JSON(http.StatusOK, gin.H{"id": responseID, "object": "response", "deleted": true})
	return nil
}

// openAIResponseDeleteAccount loads the account that served a response without
// the scheduling-threshold filter: a busy or throttled account still owns the
// upstream state that has to be deleted.
func (s *OpenAIGatewayService) openAIResponseDeleteAccount(ctx context.Context, accountID int64) *Account {
	if accountID <= 0 {
		return nil
	}
	var (
		account *Account
		err     error
	)
	switch {
	case s.schedulerSnapshot != nil:
		account, err = s.schedulerSnapshot.GetAccount(ctx, accountID)
	case s.accountRepo != nil:
		account, err = s.accountRepo.GetByID(ctx, accountID)
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	return account
}

func (s *OpenAIGatewayService) forwardOpenAIResponseDelete(
	ctx context.Context,
	c *gin.Context,
	groupID int64,
	account *Account,
	responseID string,
) error {
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to get access token")
		return fmt.Errorf("delete response: get access token: %w", err)
	}
	baseURL, err := s.validateUpstreamBaseURL(account.GetOpenAIBaseURL())
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to build request")
		return fmt.Errorf("delete response: %w", err)
	}
	targetURL := buildOpenAIResponsesURLForPlatform(account.Platform, baseURL) + "/" + url.PathEscape(responseID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, targetURL, nil)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusInternalServerError, "api_error", "Failed to build request")
		return fmt.Errorf("delete response: build upstream request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to build request")
		return fmt.Errorf("delete response: build authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	req.Header.Set("accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.doOpenAIUpstream(req, proxyURL, account)
	if err != nil {
		safeErr := sanitizeUpstreamErrorMessage(err.Error())
		setOpsUpstreamError(c, 0, safeErr, "")
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
		return fmt.Errorf("delete response: upstream request failed: %s", safeErr)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, openAIResponseDeleteBodyLimitBytes))
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to read response")
		return fmt.Errorf("delete response: read upstream response: %w", err)
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		s.forgetOpenAIResponseAfterUpstreamDelete(ctx, groupID, account.ID, responseID)
		contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
		if contentType == "" {
			contentType = "application/json"
		}
		c.Data(resp.StatusCode, contentType, respBody)
		return nil
	case resp.StatusCode == http.StatusNotFound:
		// Upstream already dropped it (expired or deleted elsewhere): the
		// gateway bindings now point at nothing.
		s.forgetOpenAIResponseAfterUpstreamDelete(ctx, groupID, account.ID, responseID)
		writeOpenAIResponseNotFound(c, responseID)
		return nil
	default:
		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
		setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
		return fmt.Errorf("delete response: upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
	}
}

// forgetOpenAIResponseAfterUpstreamDelete clears bindings once upstream has
// confirmed the deletion. A failure only leaves bindings to expire by TTL; the
// next continuation then reaches upstream, which reports the ID as missing.
func (s *OpenAIGatewayService) forgetOpenAIResponseAfterUpstreamDelete(ctx context.Context, groupID, accountID int64, responseID string) {
	if err := s.forgetOpenAIResponse(ctx, groupID, responseID); err != nil {
		logger.L().Warn("openai.delete_response_clear_bindings_failed",
			zap.Int64("group_id", groupID),
			zap.Int64("account_id", accountID),
			zap.String("response_id", truncateOpenAIWSLogValue(responseID, openAIWSIDValueMaxLen)),
			zap.Error(err),
		)
	}
}

func (s *OpenAIGatewayService) forgetOpenAIResponse(ctx context.Context, groupID int64, responseID string) error {
	store := s.getOpenAIWSStateStore()
	// A client that disconnects right after sending DELETE must not leave the
	// owner binding half-removed.
	ctx = context.WithoutCancel(ctx)
	store.DeleteResponseConn(responseID)
	return errors.Join(
		store.DeleteResponseAccount(ctx, groupID, responseID),
		store.DeleteHTTPResponseOwner(ctx, groupID, responseID),
	)
}

func writeOpenAIResponseNotFound(c *gin.Context, responseID string) {
	writeOpenAIResponseDeleteError(c, http.StatusNotFound, "invalid_request_error", fmt.Sprintf("Response with id '%s' not found.", responseID))
}

func writeOpenAIResponseDeleteError(c *gin.Context, status int, errType, message string) {
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

const openAIResponseGetBodyLimitBytes = 32 << 20

// openAIResponseGetForwardedQuery lists the query parameters of
// GET /v1/responses/{response_id} that reach the upstream. Anything else is
// dropped so the caller cannot steer the upstream request.
var openAIResponseGetForwardedQuery = []string{"include", "include_obfuscation", "starting_after", "stream"}

// GetOpenAIResponse handles GET /v1/responses/{response_id}.
//
// Ownership rules match DeleteOpenAIResponse: only the downstream owner may read
// a response, and missing, expired and foreign IDs share one 404 so the endpoint
// is not an existence oracle. Responses served by an OpenAI API-key account keep
// state upstream, so the read is forwarded to that account with its own
// credentials. Other upstreams keep nothing retrievable; their final Response
// object is served from the gateway's locally stored turn.
func (s *OpenAIGatewayService) GetOpenAIResponse(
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
		return fmt.Errorf("get response: owner lookup: %w", err)
	}
	if owned {
		accountID, _ := s.getOpenAIWSStateStore().GetResponseAccount(ctx, groupID, responseID)
		if account := s.openAIResponseDeleteAccount(ctx, accountID); openAIResponseStateKeptUpstream(account) {
			return s.forwardOpenAIResponseGet(ctx, c, account, responseID)
		}
	}

	// Turns recorded locally for stateless upstreams carry no owner binding;
	// the record itself proves ownership.
	object, found, err := s.GetOpenAIResponseObject(ctx, groupID, responseID, userID, apiKeyID)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusServiceUnavailable, "api_error", "Response state is temporarily unavailable")
		return fmt.Errorf("get response: load stored response: %w", err)
	}
	if !found {
		writeOpenAIResponseNotFound(c, responseID)
		return nil
	}
	c.Data(http.StatusOK, "application/json", object)
	return nil
}

func (s *OpenAIGatewayService) forwardOpenAIResponseGet(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	responseID string,
) error {
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to get access token")
		return fmt.Errorf("get response: get access token: %w", err)
	}
	baseURL, err := s.validateUpstreamBaseURL(account.GetOpenAIBaseURL())
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to build request")
		return fmt.Errorf("get response: %w", err)
	}
	query := url.Values{}
	if c.Request != nil {
		clientQuery := c.Request.URL.Query()
		for _, key := range openAIResponseGetForwardedQuery {
			if values := clientQuery[key]; len(values) > 0 {
				query[key] = values
			}
		}
	}
	targetURL := buildOpenAIResponsesURLForPlatform(account.Platform, baseURL) + "/" + url.PathEscape(responseID)
	if encoded := query.Encode(); encoded != "" {
		targetURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusInternalServerError, "api_error", "Failed to build request")
		return fmt.Errorf("get response: build upstream request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to build request")
		return fmt.Errorf("get response: build authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	if strings.EqualFold(query.Get("stream"), "true") {
		req.Header.Set("accept", "text/event-stream")
	} else {
		req.Header.Set("accept", "application/json")
	}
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
		return fmt.Errorf("get response: upstream request failed: %s", safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
		if strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
			return streamOpenAIResponseGet(c, resp, contentType)
		}
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, openAIResponseGetBodyLimitBytes+1))
		if err != nil {
			writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to read response")
			return fmt.Errorf("get response: read upstream response: %w", err)
		}
		if len(respBody) > openAIResponseGetBodyLimitBytes {
			writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Upstream response too large")
			return fmt.Errorf("get response: upstream response exceeds %d bytes", openAIResponseGetBodyLimitBytes)
		}
		if contentType == "" {
			contentType = "application/json"
		}
		c.Data(resp.StatusCode, contentType, respBody)
		return nil
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, openAIResponseDeleteBodyLimitBytes))
	if err != nil {
		writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Failed to read response")
		return fmt.Errorf("get response: read upstream response: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		writeOpenAIResponseNotFound(c, responseID)
		return nil
	}
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
	writeOpenAIResponseDeleteError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
	return fmt.Errorf("get response: upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
}

// streamOpenAIResponseGet relays an upstream event stream (stream=true replay)
// chunk by chunk.
func streamOpenAIResponseGet(c *gin.Context, resp *http.Response, contentType string) error {
	c.Header("Content-Type", contentType)
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	c.Status(resp.StatusCode)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := c.Writer.Write(buf[:n]); writeErr != nil {
				return nil
			}
			c.Writer.Flush()
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("get response: relay upstream stream: %w", readErr)
		}
	}
}

package service

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	grokForbiddenAttemptKey = "grok_ambiguous_403_seen"
	grokForbiddenWindow     = 5 * time.Minute
	grokForbiddenCooldown   = 2 * time.Minute
	grokForbiddenThreshold  = 3
)

// Each gateway learns transient failures locally. Only the short cooldown
// is durable. Keep at most two timestamps per account, never response bodies.
type grokForbiddenTracker struct {
	mu   sync.Mutex
	hits map[int64][grokForbiddenThreshold - 1]time.Time
}

func (t *grokForbiddenTracker) reset(id int64) {
	t.mu.Lock()
	delete(t.hits, id)
	t.mu.Unlock()
}

func (t *grokForbiddenTracker) record(id int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hits == nil {
		t.hits = make(map[int64][grokForbiddenThreshold - 1]time.Time)
	}
	hits := t.hits[id]
	if hits[0].After(now.Add(-grokForbiddenWindow)) {
		delete(t.hits, id)
		return true
	}
	copy(hits[:], hits[1:])
	hits[len(hits)-1] = now
	t.hits[id] = hits
	return false
}

// processGrokUpstreamError is called once per attempt, before recording its
// failover decision. A second ambiguous 403 is evidence against the request,
// not the follow-up account. Never let one request build a streak on multiple
// accounts. Use the request context, not a caller-controlled X-Request-ID.
func (s *OpenAIGatewayService) processGrokUpstreamError(ctx context.Context, c *gin.Context, account *Account, status int, headers http.Header, body []byte) bool {
	if status == http.StatusForbidden && grokForbiddenScopeOf(body) == grokForbiddenUnknown &&
		classifyGrokUpstreamFailure(status, body, "").Class == GrokFailureNone && c != nil {
		if c.GetBool(grokForbiddenAttemptKey) {
			// Explicit administrator rules still take precedence.
			s.applyGrokForbiddenPolicy(ctx, account, body)
			return false
		}
		c.Set(grokForbiddenAttemptKey, true)
	}
	s.handleGrokAccountUpstreamError(ctx, account, status, headers, body)
	return s.shouldFailoverGrokUpstreamError(status, body)
}

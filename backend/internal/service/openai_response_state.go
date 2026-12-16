package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// Local continuation state for HTTP POST /v1/responses.
//
// ChatGPT OAuth, Chat Completions providers and stateless native Responses
// upstreams keep no server-side response state, so previous_response_id cannot
// be forwarded. The gateway stores every successful turn (the request's own
// input plus the client-facing output) and, on a continuation, expands the
// chain back into the request input. OpenAI API-key accounts keep native state
// and are left alone.

const (
	defaultOpenAIResponseStateTTL            = 7 * 24 * time.Hour
	defaultOpenAIResponseStateMaxRecordBytes = int64(8 << 20)
	defaultOpenAIResponseStateMaxChainDepth  = 256
	defaultOpenAIResponseStateCleanupEvery   = time.Hour
	openAIResponseStateCleanupBatchSize      = 500
	openAIResponseStateSaveTimeout           = 10 * time.Second
	openAIResponseStateFallbackMaxChainBytes = int64(256 << 20)
)

// ErrOpenAIResponseChainTooLarge is returned when the expanded conversation
// would exceed the gateway request body limit.
var ErrOpenAIResponseChainTooLarge = errors.New("openai response chain too large")

// OpenAIResponseStateRecord is one stored conversation turn.
type OpenAIResponseStateRecord struct {
	GroupID int64
	// ResponseID is the id the client received for this turn.
	ResponseID string
	// UserID is 0 when the owner user is unknown; continuations then match by APIKeyID.
	UserID   int64
	APIKeyID int64
	// ParentResponseID is the previous_response_id of the request, empty for the first turn.
	ParentResponseID string
	Model            string
	// InputItems is the request's own input only, normalized to a JSON array.
	InputItems json.RawMessage
	// OutputItems is the client-facing output of the response, a JSON array.
	OutputItems json.RawMessage
	// ResponseObject is the client-facing final Response object, served by
	// GET /v1/responses/{id}. Empty when it was not stored (turns recorded
	// before it existed, or an object above the record size limit); such a turn
	// still continues but cannot be retrieved.
	ResponseObject json.RawMessage
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

// OpenAIResponseStateRepository persists conversation turns.
type OpenAIResponseStateRepository interface {
	// Save inserts or replaces a turn.
	Save(ctx context.Context, record *OpenAIResponseStateRecord) error
	// GetChain returns the non-expired turns from the root ancestor to
	// responseID (inclusive), following parent links up to maxDepth turns.
	// It stops at the first missing or expired ancestor, so a returned root with a
	// non-empty ParentResponseID means the chain is incomplete.
	GetChain(ctx context.Context, groupID int64, responseID string, maxDepth int) ([]OpenAIResponseStateRecord, error)
	// GetResponseObject returns the stored final Response object of one
	// non-expired turn owned by the caller (same ownership rule as Delete), or
	// nil when there is none: missing, expired, foreign, or recorded without an
	// object.
	GetResponseObject(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (json.RawMessage, error)
	// Delete removes one turn owned by the caller and reports whether it existed.
	// Ownership follows ValidateOpenAIHTTPResponseOwner: same user, or same API
	// key when the stored user is unknown.
	Delete(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (bool, error)
	// DeleteExpired removes up to limit expired turns and returns how many were removed.
	DeleteExpired(ctx context.Context, limit int) (int64, error)
}

// SetOpenAIResponseStateRepository enables local previous_response_id
// continuation. A nil repository (the default) keeps the feature off.
func (s *OpenAIGatewayService) SetOpenAIResponseStateRepository(repo OpenAIResponseStateRepository) {
	s.responseStateRepo = repo
}

type openAIResponseStateSettings struct {
	ttl            time.Duration
	maxRecordBytes int64
	maxChainDepth  int
	maxChainBytes  int64
}

// openAIResponseStateSettings reports whether local continuation is active and
// its limits. Unset limits fall back to the documented defaults.
func (s *OpenAIGatewayService) openAIResponseStateSettings() (openAIResponseStateSettings, bool) {
	if s == nil || s.responseStateRepo == nil || s.cfg == nil || !s.cfg.Gateway.OpenAIResponseState.Enabled {
		return openAIResponseStateSettings{}, false
	}
	cfg := s.cfg.Gateway.OpenAIResponseState
	settings := openAIResponseStateSettings{
		ttl:            cfg.TTL,
		maxRecordBytes: cfg.MaxRecordBytes,
		maxChainDepth:  cfg.MaxChainDepth,
		maxChainBytes:  s.cfg.Gateway.MaxBodySize,
	}
	if settings.ttl <= 0 {
		settings.ttl = defaultOpenAIResponseStateTTL
	}
	if settings.maxRecordBytes <= 0 {
		settings.maxRecordBytes = defaultOpenAIResponseStateMaxRecordBytes
	}
	if settings.maxChainDepth <= 0 {
		settings.maxChainDepth = defaultOpenAIResponseStateMaxChainDepth
	}
	if settings.maxChainBytes <= 0 {
		settings.maxChainBytes = openAIResponseStateFallbackMaxChainBytes
	}
	return settings, true
}

// openAIResponseStateKeptUpstream reports whether the account keeps response
// state itself, so native previous_response_id works and no local copy is needed.
func openAIResponseStateKeptUpstream(account *Account) bool {
	return account != nil && account.IsOpenAIApiKey() && !shouldForwardOpenAIResponsesViaRawChatCompletions(account)
}

// normalizeOpenAIResponseInputItems turns a Responses `input` value into a JSON
// array of items. A string becomes one user message, as the API defines it.
func normalizeOpenAIResponseInputItems(input gjson.Result) (json.RawMessage, bool) {
	switch {
	case !input.Exists() || input.Type == gjson.Null:
		return json.RawMessage("[]"), true
	case input.Type == gjson.String:
		item, err := json.Marshal([]any{map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": input.String(),
			}},
		}})
		if err != nil {
			return nil, false
		}
		return item, true
	case input.IsArray():
		return json.RawMessage(input.Raw), true
	case input.IsObject():
		return json.RawMessage("[" + input.Raw + "]"), true
	default:
		return nil, false
	}
}

// ExpandOpenAIResponseContinuation replaces previous_response_id with the
// stored conversation so the request can go to an upstream that keeps no state.
// ok=false means the local chain cannot serve this continuation (feature off,
// no or incomplete chain, foreign owner, or the response lives on an OpenAI
// API-key account); the caller then keeps the existing behaviour with the
// untouched body. instructions and tools are not inherited, matching OpenAI.
func (s *OpenAIGatewayService) ExpandOpenAIResponseContinuation(
	ctx context.Context,
	groupID int64,
	previousResponseID string,
	userID, apiKeyID int64,
	body []byte,
) (expanded []byte, ok bool, err error) {
	settings, enabled := s.openAIResponseStateSettings()
	previousResponseID = strings.TrimSpace(previousResponseID)
	if !enabled || previousResponseID == "" || userID <= 0 || apiKeyID <= 0 {
		return body, false, nil
	}
	chain, err := s.responseStateRepo.GetChain(ctx, groupID, previousResponseID, settings.maxChainDepth)
	if err != nil {
		return body, false, err
	}
	if len(chain) == 0 {
		return body, false, nil
	}
	root, leaf := chain[0], chain[len(chain)-1]
	if leaf.ResponseID != previousResponseID || !openAIResponseStateOwnedBy(leaf, userID, apiKeyID) {
		return body, false, nil
	}
	if root.ParentResponseID != "" {
		// An ancestor expired or was deleted: replaying a partial conversation
		// would silently change the model's context.
		return body, false, nil
	}
	if accountID, _ := s.getOpenAIWSStateStore().GetResponseAccount(ctx, groupID, previousResponseID); accountID > 0 {
		if account := s.openAIResponseDeleteAccount(ctx, accountID); openAIResponseStateKeptUpstream(account) {
			return body, false, nil
		}
	}

	current, valid := normalizeOpenAIResponseInputItems(gjson.GetBytes(body, "input"))
	if !valid {
		return body, false, nil
	}
	var input bytes.Buffer
	_ = input.WriteByte('[')
	total := int64(len(current))
	for _, record := range chain {
		total += int64(len(record.InputItems)) + int64(len(record.OutputItems))
		if total > settings.maxChainBytes {
			return body, false, ErrOpenAIResponseChainTooLarge
		}
		appendOpenAIResponseItems(&input, record.InputItems)
		appendOpenAIResponseItems(&input, record.OutputItems)
	}
	appendOpenAIResponseItems(&input, current)
	_ = input.WriteByte(']')

	expanded, err = sjson.SetRawBytes(body, "input", input.Bytes())
	if err != nil {
		return body, false, err
	}
	expanded, err = sjson.DeleteBytes(expanded, "previous_response_id")
	if err != nil {
		return body, false, err
	}
	return expanded, true, nil
}

func openAIResponseStateOwnedBy(record OpenAIResponseStateRecord, userID, apiKeyID int64) bool {
	return record.UserID == userID || (record.UserID <= 0 && record.APIKeyID == apiKeyID)
}

// appendOpenAIResponseItems appends the elements of a JSON array to buf as
// comma-separated items inside an enclosing array being built.
func appendOpenAIResponseItems(buf *bytes.Buffer, items json.RawMessage) {
	gjson.ParseBytes(items).ForEach(func(_, item gjson.Result) bool {
		if buf.Len() > 1 {
			_ = buf.WriteByte(',')
		}
		_, _ = buf.WriteString(item.Raw)
		return true
	})
}

// GetOpenAIResponseObject returns the stored final Response object of a turn
// owned by the caller. found=false covers every case the caller must not tell
// apart: feature off, unknown owner, missing, expired, foreign owner, and a turn
// recorded without an object.
func (s *OpenAIGatewayService) GetOpenAIResponseObject(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (json.RawMessage, bool, error) {
	responseID = strings.TrimSpace(responseID)
	if _, enabled := s.openAIResponseStateSettings(); !enabled || responseID == "" || userID <= 0 || apiKeyID <= 0 {
		return nil, false, nil
	}
	object, err := s.responseStateRepo.GetResponseObject(ctx, groupID, responseID, userID, apiKeyID)
	if err != nil {
		return nil, false, err
	}
	return object, len(object) > 0, nil
}

// DeleteOpenAIResponseState removes a locally stored turn owned by the caller.
func (s *OpenAIGatewayService) DeleteOpenAIResponseState(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (bool, error) {
	if _, enabled := s.openAIResponseStateSettings(); !enabled || userID <= 0 || apiKeyID <= 0 {
		return false, nil
	}
	// A client that disconnects right after sending DELETE must not leave the
	// record behind.
	return s.responseStateRepo.Delete(context.WithoutCancel(ctx), groupID, strings.TrimSpace(responseID), userID, apiKeyID)
}

// OpenAIResponseStateCapture records the client-facing result of one HTTP
// Responses request so the turn can be continued later.
type OpenAIResponseStateCapture struct {
	svc      *OpenAIGatewayService
	c        *gin.Context
	settings openAIResponseStateSettings
	record   OpenAIResponseStateRecord
	writer   *openAIResponseStateWriter
}

// BeginOpenAIResponseStateCapture installs a tee on c.Writer. body is the
// request as the client sent it (before any previous_response_id expansion).
// It returns nil when the turn must not be recorded: feature off, store=false,
// unknown owner, or an input that cannot be normalized or is too large.
func (s *OpenAIGatewayService) BeginOpenAIResponseStateCapture(
	c *gin.Context,
	groupID, userID, apiKeyID int64,
	parentResponseID, model string,
	body []byte,
) *OpenAIResponseStateCapture {
	settings, enabled := s.openAIResponseStateSettings()
	if !enabled || c == nil || userID <= 0 || apiKeyID <= 0 {
		return nil
	}
	if gjson.GetBytes(body, "store").Type == gjson.False {
		return nil
	}
	input, valid := normalizeOpenAIResponseInputItems(gjson.GetBytes(body, "input"))
	if !valid || int64(len(input)) > settings.maxRecordBytes {
		return nil
	}
	capture := &OpenAIResponseStateCapture{
		svc:      s,
		c:        c,
		settings: settings,
		record: OpenAIResponseStateRecord{
			GroupID:          groupID,
			UserID:           userID,
			APIKeyID:         apiKeyID,
			ParentResponseID: strings.TrimSpace(parentResponseID),
			Model:            model,
			InputItems:       input,
		},
		writer: &openAIResponseStateWriter{ResponseWriter: c.Writer, maxBytes: settings.maxRecordBytes},
	}
	c.Writer = capture.writer
	return capture
}

// Commit saves the turn when the request completed successfully on an account
// that keeps no upstream state.
func (capture *OpenAIResponseStateCapture) Commit(account *Account) {
	if capture == nil || account == nil || openAIResponseStateKeptUpstream(account) {
		return
	}
	if status := capture.writer.Status(); status < http.StatusOK || status >= http.StatusMultipleChoices {
		return
	}
	responseID, output, object, ok := capture.writer.result()
	if !ok || int64(len(capture.record.InputItems))+int64(len(output)) > capture.settings.maxRecordBytes {
		return
	}
	record := capture.record
	record.ResponseID = responseID
	record.OutputItems = output
	if int64(len(object)) <= capture.settings.maxRecordBytes {
		record.ResponseObject = object
	}
	record.CreatedAt = time.Now()
	record.ExpiresAt = record.CreatedAt.Add(capture.settings.ttl)
	ctx := context.Background()
	if capture.c.Request != nil {
		ctx = capture.c.Request.Context()
	}
	capture.svc.saveOpenAIResponseState(ctx, &record)
}

// saveOpenAIResponseState persists a turn before the handler returns. net/http
// only finishes the response (final chunk, or the whole body when it fits the
// write buffer) after the handler returns, so a client that reads the response
// to the end cannot continue the conversation before the turn is stored. The
// request context is detached: the client may already be closing the stream.
func (s *OpenAIGatewayService) saveOpenAIResponseState(ctx context.Context, record *OpenAIResponseStateRecord) {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIResponseStateSaveTimeout)
	defer cancel()
	if err := s.responseStateRepo.Save(saveCtx, record); err != nil {
		logger.L().Warn("openai.response_state_save_failed",
			zap.Int64("group_id", record.GroupID),
			zap.String("response_id", truncateOpenAIWSLogValue(record.ResponseID, openAIWSIDValueMaxLen)),
			zap.Error(err),
		)
	}
}

// openAIResponseStateWriter tees the response body into a bounded capture.
// JSON bodies are buffered; SSE streams are parsed line by line so only the
// output items and the terminal event are retained.
type openAIResponseStateWriter struct {
	gin.ResponseWriter
	maxBytes int64

	mu       sync.Mutex
	disabled bool
	started  bool
	sse      bool

	// JSON mode.
	body []byte

	// SSE mode.
	line        []byte
	skipLine    bool
	items       []openAIResponseStateItem
	itemBytes   int64
	completed   bool
	completedID string
	// completedOutput is response.output of the terminal event when non-empty.
	completedOutput json.RawMessage
	// completedResponse is the response object of the terminal event.
	completedResponse json.RawMessage
}

type openAIResponseStateItem struct {
	index int64
	raw   json.RawMessage
}

func (w *openAIResponseStateWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.observe(p[:n])
	}
	return n, err
}

func (w *openAIResponseStateWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	if n > 0 {
		w.observe([]byte(s[:n]))
	}
	return n, err
}

func (w *openAIResponseStateWriter) observe(p []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.disabled {
		return
	}
	if !w.started {
		w.started = true
		mediaType, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
		w.sse = mediaType == "text/event-stream"
	}
	if !w.sse {
		if int64(len(w.body))+int64(len(p)) > w.maxBytes {
			w.drop()
			return
		}
		w.body = append(w.body, p...)
		return
	}
	for len(p) > 0 {
		newline := bytes.IndexByte(p, '\n')
		segment := p
		if newline >= 0 {
			segment = p[:newline]
			p = p[newline+1:]
		} else {
			p = nil
		}
		if !w.skipLine {
			if int64(len(w.line))+int64(len(segment)) > w.maxBytes {
				// A single oversized event (typically the terminal event echoing a
				// huge payload) is ignored; output items are collected separately.
				w.skipLine = true
				w.line = w.line[:0]
			} else {
				w.line = append(w.line, segment...)
			}
		}
		if newline < 0 {
			return
		}
		if !w.skipLine {
			w.handleLine(w.line)
		}
		w.line = w.line[:0]
		w.skipLine = false
		if w.disabled {
			return
		}
	}
}

func (w *openAIResponseStateWriter) drop() {
	w.disabled = true
	w.body, w.line, w.items, w.completedOutput, w.completedResponse = nil, nil, nil, nil, nil
}

func (w *openAIResponseStateWriter) handleLine(line []byte) {
	line = bytes.TrimSpace(line)
	payload, found := bytes.CutPrefix(line, []byte("data:"))
	if !found {
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || payload[0] != '{' || !gjson.ValidBytes(payload) {
		return
	}
	switch gjson.GetBytes(payload, "type").String() {
	case "response.output_item.done":
		item := gjson.GetBytes(payload, "item")
		if !item.IsObject() {
			return
		}
		w.itemBytes += int64(len(item.Raw))
		if w.itemBytes > w.maxBytes {
			w.drop()
			return
		}
		index := gjson.GetBytes(payload, "output_index")
		order := int64(len(w.items))
		if index.Exists() {
			order = index.Int()
		}
		w.items = append(w.items, openAIResponseStateItem{index: order, raw: json.RawMessage(item.Raw)})
	case "response.completed", "response.incomplete", "response.done":
		response := gjson.GetBytes(payload, "response")
		if !response.IsObject() {
			return
		}
		w.completed = true
		w.completedID = strings.TrimSpace(response.Get("id").String())
		if output := response.Get("output"); output.IsArray() && len(output.Array()) > 0 {
			w.completedOutput = json.RawMessage(output.Raw)
		}
		w.completedResponse = json.RawMessage(response.Raw)
	}
}

// result returns the id, output items and final Response object of a terminal
// response. The object's output is filled from the collected items when the
// terminal event carried none (ChatGPT backend behaviour).
func (w *openAIResponseStateWriter) result() (id string, output, object json.RawMessage, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.disabled || !w.started {
		return "", nil, nil, false
	}
	if !w.sse {
		if !gjson.ValidBytes(w.body) {
			return "", nil, nil, false
		}
		root := gjson.ParseBytes(w.body)
		if status := root.Get("status"); status.Exists() && status.String() != "completed" && status.String() != "incomplete" {
			return "", nil, nil, false
		}
		id := strings.TrimSpace(root.Get("id").String())
		out := root.Get("output")
		if id == "" || !out.IsArray() {
			return "", nil, nil, false
		}
		return id, json.RawMessage(out.Raw), json.RawMessage(bytes.TrimSpace(w.body)), true
	}
	if !w.completed || w.completedID == "" {
		return "", nil, nil, false
	}
	object = w.completedResponse
	if len(w.completedOutput) > 0 {
		return w.completedID, w.completedOutput, object, true
	}
	sort.SliceStable(w.items, func(i, j int) bool { return w.items[i].index < w.items[j].index })
	var out bytes.Buffer
	_ = out.WriteByte('[')
	for i, item := range w.items {
		if i > 0 {
			_ = out.WriteByte(',')
		}
		_, _ = out.Write(item.raw)
	}
	_ = out.WriteByte(']')
	if filled, err := sjson.SetRawBytes(object, "output", out.Bytes()); err == nil {
		object = filled
	} else {
		object = nil
	}
	return w.completedID, out.Bytes(), object, true
}

// OpenAIResponseStateCleanupService periodically deletes expired turns.
type OpenAIResponseStateCleanupService struct {
	repo     OpenAIResponseStateRepository
	interval time.Duration

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewOpenAIResponseStateCleanupService builds the cleanup loop; Start launches it.
func NewOpenAIResponseStateCleanupService(repo OpenAIResponseStateRepository, interval time.Duration) *OpenAIResponseStateCleanupService {
	if interval <= 0 {
		interval = defaultOpenAIResponseStateCleanupEvery
	}
	return &OpenAIResponseStateCleanupService{repo: repo, interval: interval}
}

// RunOnce deletes every expired turn, one batch at a time.
func (s *OpenAIResponseStateCleanupService) RunOnce(ctx context.Context) (int64, error) {
	var total int64
	for ctx.Err() == nil {
		deleted, err := s.repo.DeleteExpired(ctx, openAIResponseStateCleanupBatchSize)
		total += deleted
		if err != nil {
			return total, err
		}
		if deleted < openAIResponseStateCleanupBatchSize {
			break
		}
	}
	return total, ctx.Err()
}

func (s *OpenAIResponseStateCleanupService) Start() {
	if s == nil || s.repo == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			if _, err := s.RunOnce(ctx); err != nil && ctx.Err() == nil {
				logger.L().Warn("openai.response_state_cleanup_failed", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *OpenAIResponseStateCleanupService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

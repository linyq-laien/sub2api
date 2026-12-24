package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const (
	KeyDetectAPIChatCompletions = "chat_completions"
	KeyDetectAPIResponses       = "responses"
	KeyDetectAPIMessages        = "messages"
	KeyDetectAPIGemini          = "gemini"

	keyDetectMaxConcurrent    = 4
	keyDetectPerSampleTimeout = 90 * time.Second
	keyDetectRoundTimeout     = 4 * time.Minute
	keyDetectModelsTimeout    = 15 * time.Second
	keyDetectReferenceDataTTL = 24 * time.Hour
	keyDetectMaxModelIDLen    = 200
)

var (
	ErrInvalidKeyDetectRequest = errors.New("invalid key detect request")
	ErrKeyDetectBusy           = errors.New("too many model detections in progress, please retry shortly")
)

// KeyDetectOptions describes selectable models and default protocol for a key's detect run.
type KeyDetectOptions struct {
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	DefaultAPI   string   `json:"default_api"`
	Platform     string   `json:"platform"`
	APIs         []string `json:"apis"`
	Warning      string   `json:"warning,omitempty"`
}

// KeyDetectRequest is the client payload for one Dubias detection round.
type KeyDetectRequest struct {
	Model string `json:"model"`
	API   string `json:"api"`
}

// KeyDetectResponse wraps Dubias's canonical snake_case round result with run metadata.
type KeyDetectResponse struct {
	Model       string              `json:"model"`
	API         string              `json:"api"`
	DurationMs  int64               `json:"duration_ms"`
	BankBuiltAt string              `json:"bank_built_at"`
	Result      *lmfpd.DetectResult `json:"result"`
}

type keyDetectRunner interface {
	BuiltAt() string
	Detect(ctx context.Context, config lmfpd.DetectConfig, options ...lmfpd.DetectOption) (*lmfpd.DetectResult, error)
}

// KeyDetectService runs Dubias fingerprint detection against this gateway's own loopback
// endpoints using an owned key's plaintext credential. Reference bank data is loaded via
// the official Dubias Go SDK and cached on disk under DATA_DIR so the container's read-only
// home directory is never touched.
type KeyDetectService struct {
	baseURL    string
	cachePath  string
	httpClient *http.Client
	sem        chan struct{}

	runnerMu       sync.Mutex
	runner         keyDetectRunner
	runnerLoadedAt time.Time
	loadRunner     func(ctx context.Context) (keyDetectRunner, error)
}

// NewKeyDetectService creates a KeyDetectService wired by Wire.
func NewKeyDetectService(cfg *config.Config) *KeyDetectService {
	port := 8080
	host := "127.0.0.1"
	if cfg != nil {
		if cfg.Server.Port > 0 {
			port = cfg.Server.Port
		}
		trimmedHost := strings.TrimSpace(cfg.Server.Host)
		if ip := net.ParseIP(trimmedHost); ip != nil && !ip.IsUnspecified() {
			host = trimmedHost
		}
	}

	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" && cfg != nil {
		dataDir = strings.TrimSpace(cfg.Pricing.DataDir)
	}
	if dataDir == "" {
		dataDir = "./data"
	}

	s := &KeyDetectService{
		baseURL:    fmt.Sprintf("http://%s:%d", host, port),
		cachePath:  filepath.Join(dataDir, "lmfpd", "data.bin"),
		httpClient: newLoopbackHTTPClient(keyDetectModelsTimeout),
		sem:        make(chan struct{}, keyDetectMaxConcurrent),
	}
	s.loadRunner = s.loadDefaultRunner
	return s
}

func (s *KeyDetectService) loadDefaultRunner(ctx context.Context) (keyDetectRunner, error) {
	cachePath := s.cachePath
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		cachePath = filepath.Join(os.TempDir(), "lmfpd", "data.bin")
		_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
	}
	return lmfpd.Load(ctx, lmfpd.LoadOptions{
		Cache: cachePath,
		TTL:   keyDetectReferenceDataTTL,
	})
}

func (s *KeyDetectService) getRunner(ctx context.Context) (keyDetectRunner, error) {
	s.runnerMu.Lock()
	defer s.runnerMu.Unlock()
	if s.runner != nil && time.Since(s.runnerLoadedAt) < keyDetectReferenceDataTTL {
		return s.runner, nil
	}
	loadFn := s.loadRunner
	if loadFn == nil {
		loadFn = s.loadDefaultRunner
	}
	runner, err := loadFn(ctx)
	if err != nil {
		return nil, err
	}
	s.runner = runner
	s.runnerLoadedAt = time.Now()
	return runner, nil
}

// DefaultKeyDetectAPI picks Dubias's request protocol best suited to a group platform.
func DefaultKeyDetectAPI(platform string) string {
	switch platform {
	case PlatformAnthropic:
		return KeyDetectAPIMessages
	case PlatformGemini:
		return KeyDetectAPIGemini
	case PlatformOpenAI:
		return KeyDetectAPIResponses
	default:
		return KeyDetectAPIChatCompletions
	}
}

func isValidKeyDetectAPI(api string) bool {
	switch api {
	case KeyDetectAPIChatCompletions, KeyDetectAPIResponses, KeyDetectAPIMessages, KeyDetectAPIGemini:
		return true
	default:
		return false
	}
}

func isNonTextModelForDetect(id string) bool {
	lower := strings.ToLower(id)
	for _, token := range []string{
		"image", "audio", "realtime", "tts", "embedding", "moderation",
		"transcribe", "whisper", "video", "sora", "dall-e", "rerank", "codex-auto-review",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func (s *KeyDetectService) ListModels(ctx context.Context, key *APIKey) (*KeyDetectOptions, error) {
	platform := ""
	if key != nil && key.Group != nil {
		platform = key.Group.Platform
	}
	opts := &KeyDetectOptions{
		Models:     []string{},
		DefaultAPI: DefaultKeyDetectAPI(platform),
		Platform:   platform,
		APIs: []string{
			KeyDetectAPIChatCompletions,
			KeyDetectAPIResponses,
			KeyDetectAPIMessages,
			KeyDetectAPIGemini,
		},
	}

	seen := make(map[string]struct{})
	add := func(id string) {
		id = strings.TrimPrefix(strings.TrimSpace(id), "models/")
		if id == "" || isNonTextModelForDetect(id) {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		opts.Models = append(opts.Models, id)
	}

	if key != nil && strings.TrimSpace(key.Key) != "" {
		models, warning := s.fetchGatewayModels(ctx, key.Key)
		for _, m := range models {
			add(m)
		}
		opts.Warning = warning
	}

	if len(opts.Models) == 0 && key != nil && key.Group != nil && key.Group.ModelAllowlistEnabled() {
		for _, m := range key.Group.ModelAllowlist.Models {
			add(m)
		}
	}

	sort.Strings(opts.Models)
	if len(opts.Models) > 0 {
		opts.DefaultModel = opts.Models[0]
	}
	return opts, nil
}

func newLoopbackHTTPClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{}
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	}
	// Loopback self-calls must never be sent through an outbound HTTP proxy.
	transport.Proxy = nil
	return &http.Client{Timeout: timeout, Transport: transport}
}

func (s *KeyDetectService) fetchGatewayModels(ctx context.Context, apiKey string) ([]string, string) {
	client := s.httpClient
	if client == nil {
		client = newLoopbackHTTPClient(keyDetectModelsTimeout)
	}

	reqCtx, cancel := context.WithTimeout(ctx, keyDetectModelsTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.baseURL+"/v1/models", nil)
	if err != nil {
		return nil, err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err.Error()
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Sprintf("GET /v1/models returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, "invalid models response"
	}

	models := make([]string, 0, len(payload.Data)+len(payload.Models))
	for _, item := range payload.Data {
		if item.ID != "" {
			models = append(models, item.ID)
		}
	}
	for _, item := range payload.Models {
		if item.ID != "" {
			models = append(models, item.ID)
		} else if item.Name != "" {
			models = append(models, item.Name)
		}
	}
	return models, ""
}

func (s *KeyDetectService) Detect(ctx context.Context, key *APIKey, req KeyDetectRequest) (*KeyDetectResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" || len(model) > keyDetectMaxModelIDLen || strings.IndexFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, fmt.Errorf("%w: model must be a non-empty model ID (<= %d chars, no whitespace)", ErrInvalidKeyDetectRequest, keyDetectMaxModelIDLen)
	}

	api := strings.TrimSpace(req.API)
	if api == "" {
		platform := ""
		if key != nil && key.Group != nil {
			platform = key.Group.Platform
		}
		api = DefaultKeyDetectAPI(platform)
	}
	if !isValidKeyDetectAPI(api) {
		return nil, fmt.Errorf("%w: api must be chat_completions, responses, messages, or gemini", ErrInvalidKeyDetectRequest)
	}
	if key == nil || strings.TrimSpace(key.Key) == "" {
		return nil, fmt.Errorf("%w: api key is unavailable", ErrInvalidKeyDetectRequest)
	}

	if s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			return nil, ErrKeyDetectBusy
		}
	}

	runner, err := s.getRunner(ctx)
	if err != nil {
		return nil, fmt.Errorf("load dubias reference data: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, keyDetectRoundTimeout)
	defer cancel()

	start := time.Now()
	result, err := runner.Detect(runCtx, lmfpd.DetectConfig{
		BaseURL:  s.baseURL,
		APIKey:   key.Key,
		Model:    model,
		API:      lmfpd.API(api),
		Count:    3,
		Parallel: 3,
		Timeout:  keyDetectPerSampleTimeout,
	})
	if err != nil {
		return nil, err
	}

	return &KeyDetectResponse{
		Model:       model,
		API:         api,
		DurationMs:  time.Since(start).Milliseconds(),
		BankBuiltAt: runner.BuiltAt(),
		Result:      result,
	}, nil
}

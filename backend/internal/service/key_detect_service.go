package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
)

const (
	KeyDetectAPIChatCompletions = "chat_completions"
	KeyDetectAPIResponses       = "responses"
	KeyDetectAPIMessages        = "messages"
	KeyDetectAPIGemini          = "gemini"

	keyDetectMaxConcurrent    = 4
	keyDetectPerSampleTimeout = 90 * time.Second
	keyDetectRoundTimeout     = 4 * time.Minute
	keyDetectReferenceDataTTL = 24 * time.Hour
	keyDetectMaxModelIDLen    = 200
)

var (
	ErrInvalidKeyDetectRequest = errors.New("invalid key detect request")
	ErrKeyDetectBusy           = errors.New("too many model detections in progress, please retry shortly")
	ErrNoAdminAPIKeyAvailable  = errors.New("no active API key found for an admin user; please create an active API key in API Keys first")
)

// KeyDetectOptions describes selectable models, protocol and masked key metadata for one check.
type KeyDetectOptions struct {
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	DefaultAPI   string   `json:"default_api"`
	Platform     string   `json:"platform"`
	APIs         []string `json:"apis"`
	APIKeyName   string   `json:"api_key_name,omitempty"`
	APIKeyHint   string   `json:"api_key_hint,omitempty"`
}

// KeyDetectRequest is the client payload for one Dubias detection round.
type KeyDetectRequest struct {
	Model string `json:"model"`
	API   string `json:"api"`
}

// KeyDetectResponse wraps Dubias's canonical snake_case round result with run metadata.
// It never contains the plaintext API key.
type KeyDetectResponse struct {
	Model       string              `json:"model"`
	API         string              `json:"api"`
	APIKeyName  string              `json:"api_key_name,omitempty"`
	DurationMs  int64               `json:"duration_ms"`
	BankBuiltAt string              `json:"bank_built_at"`
	Result      *lmfpd.DetectResult `json:"result"`
}

type keyDetectRunner interface {
	BuiltAt() string
	Detect(ctx context.Context, config lmfpd.DetectConfig, options ...lmfpd.DetectOption) (*lmfpd.DetectResult, error)
}

// KeyDetectService runs Dubias fingerprint detection against this gateway's own loopback
// endpoints. Credentials are resolved server-side from an admin user's active API key:
// the current admin's active key first, falling back to the first admin's active key.
type KeyDetectService struct {
	baseURL    string
	cachePath  string
	apiKeyRepo APIKeyRepository
	userRepo   UserRepository
	sem        chan struct{}

	runnerMu       sync.Mutex
	runner         keyDetectRunner
	runnerLoadedAt time.Time
	loadRunner     func(ctx context.Context) (keyDetectRunner, error)
}

// NewKeyDetectService creates a KeyDetectService wired by Wire.
func NewKeyDetectService(cfg *config.Config, apiKeyRepo APIKeyRepository, userRepo UserRepository) *KeyDetectService {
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

	return &KeyDetectService{
		baseURL:    fmt.Sprintf("http://%s:%d", host, port),
		cachePath:  filepath.Join(dataDir, "lmfpd", "data.bin"),
		apiKeyRepo: apiKeyRepo,
		userRepo:   userRepo,
		sem:        make(chan struct{}, keyDetectMaxConcurrent),
	}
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

// ResolveAdminAPIKey resolves an active API key belonging to an admin user, preferring
// currentAdminUserID's own active key, then the first admin user's active key.
func (s *KeyDetectService) ResolveAdminAPIKey(ctx context.Context, currentAdminUserID int64) (*APIKey, error) {
	if s.apiKeyRepo == nil {
		return nil, ErrNoAdminAPIKeyAvailable
	}

	seenUsers := make(map[int64]struct{})
	tryUser := func(userID int64) (*APIKey, error) {
		if userID <= 0 {
			return nil, nil
		}
		if _, dup := seenUsers[userID]; dup {
			return nil, nil
		}
		seenUsers[userID] = struct{}{}

		keys, _, err := s.apiKeyRepo.ListByUserID(
			ctx,
			userID,
			pagination.PaginationParams{Page: 1, PageSize: 50},
			APIKeyListFilters{Status: StatusAPIKeyActive},
		)
		if err != nil {
			return nil, err
		}
		for i := range keys {
			candidate := &keys[i]
			if candidate.Status == StatusAPIKeyActive && strings.TrimSpace(candidate.Key) != "" {
				return candidate, nil
			}
		}
		return nil, nil
	}

	if currentAdminUserID > 0 {
		key, err := tryUser(currentAdminUserID)
		if err != nil {
			return nil, err
		}
		if key != nil {
			return key, nil
		}
	}

	if s.userRepo != nil {
		firstAdmin, err := s.userRepo.GetFirstAdmin(ctx)
		if err == nil && firstAdmin != nil {
			key, keyErr := tryUser(firstAdmin.ID)
			if keyErr != nil {
				return nil, keyErr
			}
			if key != nil {
				return key, nil
			}
		}
	}

	return nil, ErrNoAdminAPIKeyAvailable
}

// DefaultKeyDetectAPI picks Dubias's request protocol best suited to an account platform.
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

// BuildOptions assembles model/protocol options plus masked admin key metadata (never plaintext).
func (s *KeyDetectService) BuildOptions(ctx context.Context, platform string, candidateModels []string, currentAdminUserID int64) (*KeyDetectOptions, error) {
	key, err := s.ResolveAdminAPIKey(ctx, currentAdminUserID)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(candidateModels))
	models := make([]string, 0, len(candidateModels))
	for _, raw := range candidateModels {
		id := strings.TrimPrefix(strings.TrimSpace(raw), "models/")
		if id == "" || isNonTextModelForDetect(id) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, id)
	}
	sort.Strings(models)

	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0]
	}

	return &KeyDetectOptions{
		Models:       models,
		DefaultModel: defaultModel,
		DefaultAPI:   DefaultKeyDetectAPI(platform),
		Platform:     platform,
		APIs: []string{
			KeyDetectAPIChatCompletions,
			KeyDetectAPIResponses,
			KeyDetectAPIMessages,
			KeyDetectAPIGemini,
		},
		APIKeyName: key.Name,
		APIKeyHint: MaskAuditCredential(key.Key),
	}, nil
}

// Detect resolves an admin API key server-side and runs one Dubias round on loopback gateway.
func (s *KeyDetectService) Detect(ctx context.Context, currentAdminUserID int64, platform string, req KeyDetectRequest) (*KeyDetectResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" || len(model) > keyDetectMaxModelIDLen || strings.IndexFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, fmt.Errorf("%w: model must be a non-empty model ID (<= %d chars, no whitespace)", ErrInvalidKeyDetectRequest, keyDetectMaxModelIDLen)
	}

	api := strings.TrimSpace(req.API)
	if api == "" {
		api = DefaultKeyDetectAPI(platform)
	}
	if !isValidKeyDetectAPI(api) {
		return nil, fmt.Errorf("%w: api must be chat_completions, responses, messages, or gemini", ErrInvalidKeyDetectRequest)
	}

	key, err := s.ResolveAdminAPIKey(ctx, currentAdminUserID)
	if err != nil {
		return nil, err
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
		APIKeyName:  key.Name,
		DurationMs:  time.Since(start).Milliseconds(),
		BankBuiltAt: runner.BuiltAt(),
		Result:      result,
	}, nil
}

package service

import (
	"context"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const (
	defaultOpenAIFileCleanupInterval  = 30 * time.Minute
	defaultOpenAIFileCleanupBatchSize = 200
)

// OpenAIFileCleanupService 周期性删除已过期的上传文件（expires_at 已过）。
type OpenAIFileCleanupService struct {
	repo OpenAIFileRepository
	cfg  *config.Config

	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
}

func NewOpenAIFileCleanupService(repo OpenAIFileRepository, cfg *config.Config) *OpenAIFileCleanupService {
	return &OpenAIFileCleanupService{repo: repo, cfg: cfg}
}

func (s *OpenAIFileCleanupService) interval() time.Duration {
	if s.cfg != nil && s.cfg.Gateway.OpenAIFiles.CleanupIntervalMinutes > 0 {
		return time.Duration(s.cfg.Gateway.OpenAIFiles.CleanupIntervalMinutes) * time.Minute
	}
	return defaultOpenAIFileCleanupInterval
}

// RunOnce 删除所有已过期文件（分批），返回删除总数。
func (s *OpenAIFileCleanupService) RunOnce(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := s.repo.DeleteExpiredOpenAIFiles(ctx, defaultOpenAIFileCleanupBatchSize)
		total += n
		if err != nil {
			return total, err
		}
		if n < defaultOpenAIFileCleanupBatchSize {
			return total, nil
		}
	}
}

func (s *OpenAIFileCleanupService) Start() {
	if s == nil || s.repo == nil || s.cfg == nil || !s.cfg.Gateway.OpenAIFiles.Enabled {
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
		ticker := time.NewTicker(s.interval())
		defer ticker.Stop()
		for {
			if n, err := s.RunOnce(ctx); err != nil {
				logger.L().Warn("openai_files.cleanup_failed", zap.Int64("deleted", n), zap.Error(err))
			} else if n > 0 {
				logger.L().Info("openai_files.cleanup_done", zap.Int64("deleted", n))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *OpenAIFileCleanupService) Stop() {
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

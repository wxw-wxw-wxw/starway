package service

import (
	"context" // 传递后台清理任务的取消信号。
	"errors"  // 校验清理服务的依赖和时间配置。
	"time"    // 计算 pending 运行的过期边界。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 清理运行后失效受影响的上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 区分主线和旁路运行缓存范围。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 执行过期运行的批量状态更新。
)

const DefaultAgentRunCleanupBatchSize = 100

var ErrInvalidAgentRunCleanupConfig = errors.New(
	"invalid agent run cleanup configuration",
)

// AgentRunCleanupRepository 定义 pending 过期清理所需的仓储能力。
type AgentRunCleanupRepository interface {
	CleanupExpiredPending(
		ctx context.Context,
		input repository.CleanupExpiredPendingInput,
	) ([]repository.CleanedPendingRunScope, error)
}

// AgentRunCleanupService 负责周期性回收未及时启动的 Agent 运行。
type AgentRunCleanupService struct {
	repository AgentRunCleanupRepository

	pendingStartTTL time.Duration

	batchSize int

	now func() time.Time

	contextCache cache.ContextCache
}

// NewAgentRunCleanupService 创建 pending 清理服务。
func NewAgentRunCleanupService(
	repository AgentRunCleanupRepository,
	pendingStartTTL time.Duration,
	batchSize int,
	contextCaches ...cache.ContextCache,
) (*AgentRunCleanupService, error) {
	if repository == nil || pendingStartTTL <= 0 || batchSize <= 0 {
		return nil, ErrInvalidAgentRunCleanupConfig
	}

	cleanupService := &AgentRunCleanupService{
		repository:      repository,
		pendingStartTTL: pendingStartTTL,
		batchSize:       batchSize,
		now:             time.Now,
	}
	if len(contextCaches) > 0 {
		cleanupService.contextCache = contextCaches[0]
	}
	return cleanupService, nil
}

// Cleanup 清理一批已超过启动期限的 pending 运行。
func (s *AgentRunCleanupService) Cleanup(ctx context.Context) (int, error) {
	if s == nil || s.repository == nil || s.pendingStartTTL <= 0 || s.batchSize <= 0 {
		return 0, ErrInvalidAgentRunCleanupConfig
	}

	now := s.now()
	cleanedRuns, err := s.repository.CleanupExpiredPending(
		ctx,
		repository.CleanupExpiredPendingInput{
			CutoffAt:   now.Add(-s.pendingStartTTL),
			FinishedAt: now,
			Limit:      s.batchSize,
		},
	)
	if err != nil {
		return 0, err
	}
	for _, run := range cleanedRuns {
		switch run.Mode {
		case model.AgentRunModeMain:
			cache.InvalidateScopeBestEffort(
				ctx,
				s.contextCache,
				cache.ContextCacheScope{
					Kind:           cache.ContextCacheKindMainRecent,
					UserID:         run.UserID,
					ConversationID: run.ConversationID,
				},
			)
		case model.AgentRunModeSide:
			if run.SideThreadID != nil {
				cache.InvalidateSideThreadBestEffort(
					ctx,
					s.contextCache,
					run.UserID,
					run.ConversationID,
					*run.SideThreadID,
				)
			} else {
				cache.InvalidateConversationBestEffort(
					ctx,
					s.contextCache,
					run.UserID,
					run.ConversationID,
				)
			}
		}
	}
	return len(cleanedRuns), nil
}

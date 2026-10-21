package service

import (
	"context" // 运行清理服务的测试调用。
	"errors"  // 校验无效配置错误。
	"testing" // 提供 Go 测试能力。
	"time"    // 固定清理边界时间。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 验证过期运行状态变更后的缓存失效。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造主线和旁路运行缓存作用域。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 检查仓储层收到的清理参数。
)

func TestAgentRunCleanupService_Cleanup(t *testing.T) {
	now := time.Date(2026, time.September, 10, 12, 0, 0, 0, time.UTC)
	sideThreadID := "side-thread-a"
	repositoryFake := &agentRunCleanupRepositoryFake{
		cleanedRuns: []repository.CleanedPendingRunScope{
			{UserID: "user-a", ConversationID: "conversation-a", Mode: model.AgentRunModeMain},
			{UserID: "user-b", ConversationID: "conversation-b", Mode: model.AgentRunModeMain},
			{UserID: "user-c", ConversationID: "conversation-c", Mode: model.AgentRunModeSide, SideThreadID: &sideThreadID},
		},
	}
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	cleanup, err := NewAgentRunCleanupService(
		repositoryFake,
		2*time.Minute,
		25,
		cacheSpy,
	)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	count, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("清理数量不正确：%d", count)
	}

	if !repositoryFake.called ||
		!repositoryFake.input.CutoffAt.Equal(now.Add(-2*time.Minute)) ||
		!repositoryFake.input.FinishedAt.Equal(now) ||
		repositoryFake.input.Limit != 25 {
		t.Fatalf("清理边界参数不正确：%+v", repositoryFake.input)
	}
	if len(cacheSpy.scopes) != 4 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindMainRecent ||
		cacheSpy.scopes[0].ConversationID != "conversation-a" ||
		cacheSpy.scopes[1].Kind != cache.ContextCacheKindMainRecent ||
		cacheSpy.scopes[1].ConversationID != "conversation-b" ||
		cacheSpy.scopes[2].Kind != cache.ContextCacheKindSideOverview ||
		cacheSpy.scopes[3].Kind != cache.ContextCacheKindSideRecent ||
		cacheSpy.scopes[2].SideThreadID != sideThreadID {
		t.Fatalf("成功清理后应失效主线及旁路缓存且忽略 Redis 错误：%+v", cacheSpy.scopes)
	}
}

func TestAgentRunCleanupService_RepositoryError(t *testing.T) {
	wantErr := errors.New("database unavailable")
	repositoryFake := &agentRunCleanupRepositoryFake{err: wantErr}
	cleanup, err := NewAgentRunCleanupService(
		repositoryFake,
		time.Minute,
		10,
	)
	if err != nil {
		t.Fatal(err)
	}

	count, err := cleanup.Cleanup(context.Background())
	if !errors.Is(err, wantErr) || count != 0 {
		t.Fatalf("仓储错误没有透传：数量=%d 错误=%v", count, err)
	}
}

func TestAgentRunCleanupService_InvalidConfiguration(t *testing.T) {
	tests := []struct {
		name       string
		repository AgentRunCleanupRepository
		ttl        time.Duration
		batchSize  int
	}{
		{name: "缺少仓储", ttl: time.Minute, batchSize: 1},
		{name: "期限无效", repository: &agentRunCleanupRepositoryFake{}, ttl: 0, batchSize: 1},
		{name: "批次无效", repository: &agentRunCleanupRepositoryFake{}, ttl: time.Minute, batchSize: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cleanup, err := NewAgentRunCleanupService(test.repository, test.ttl, test.batchSize)
			if !errors.Is(err, ErrInvalidAgentRunCleanupConfig) || cleanup != nil {
				t.Fatal("无效清理配置应被拒绝")
			}
		})
	}
}

type agentRunCleanupRepositoryFake struct {
	called bool

	input repository.CleanupExpiredPendingInput

	cleanedRuns []repository.CleanedPendingRunScope

	err error
}

func (f *agentRunCleanupRepositoryFake) CleanupExpiredPending(
	ctx context.Context,
	input repository.CleanupExpiredPendingInput,
) ([]repository.CleanedPendingRunScope, error) {
	f.called = true
	f.input = input
	if f.err != nil {
		return nil, f.err
	}
	return f.cleanedRuns, nil
}

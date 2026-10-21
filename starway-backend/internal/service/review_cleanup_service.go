package service

import (
	"context" // 传递后台回收任务的取消信号。
	"errors"  // 校验回收服务的时间与批量配置。
	"time"    // 计算复习运行的过期边界。

	"github.com/wxw-wxw-wxw/starway/internal/repository" // 执行超时复习运行的批量状态修正。
)

// DefaultReviewCleanupBatchSize 是单次回收允许修正的最大运行数。
const DefaultReviewCleanupBatchSize = 100

var ErrInvalidReviewCleanupConfig = errors.New(
	"invalid review cleanup configuration",
)

// ReviewCleanupRepository 定义回收超时复习运行所需的仓储能力。
//
// 回收要在同一个事务里修正运行、题目和会话三者的状态，因此这里暴露的是聚合
// 写法的一条用例，而不是三条各自可用的更新：拆开调用就会留下"运行终结了但
// 会话还停在 generating"的中间状态。
type ReviewCleanupRepository interface {
	RecoverStaleRuns(
		ctx context.Context,
		input repository.RecoverStaleReviewRunsInput,
	) (int64, error)
}

// ReviewCleanupService 负责把卡死的复习运行收回成可恢复状态。
//
// 它只修正状态，不删除任何学习证据：超时的运行、题目和会话一律转成
// retryable_failed，学生可以显式重试或取消；复习计划的阶段和下次复习时间
// 由结算事务推进，回收流程不碰。
//
// 回收不依赖 Agent Runtime 和 Redis：Runtime 停机、向量不可用都不会让学生
// 卡在 generating，这正是它即使在 Runtime 停用时也必须照常运行的原因。
type ReviewCleanupService struct {
	repository ReviewCleanupRepository

	runStaleTTL time.Duration

	batchSize int

	now func() time.Time
}

// NewReviewCleanupService 创建复习过期回收服务。
func NewReviewCleanupService(
	repository ReviewCleanupRepository,
	runStaleTTL time.Duration,
	batchSize int,
) (*ReviewCleanupService, error) {
	if repository == nil || runStaleTTL <= 0 || batchSize <= 0 {
		return nil, ErrInvalidReviewCleanupConfig
	}

	return &ReviewCleanupService{
		repository:  repository,
		runStaleTTL: runStaleTTL,
		batchSize:   batchSize,
		now:         time.Now,
	}, nil
}

// Cleanup 回收一批超过过期判定的复习运行，返回本轮修正条数。
//
// 幂等由仓储保证：已经终结的运行不再匹配，重复扫描不会产生第二次写入，因此
// 多个实例同时扫描也不会互相破坏。返回条数等于批次上限说明这一轮还没扫完，
// 下一轮继续；调用方据此记录日志计数，不在这里循环到表空——后台任务每轮必须
// 有确定的上限。
func (s *ReviewCleanupService) Cleanup(ctx context.Context) (int, error) {
	if s == nil || s.repository == nil || s.runStaleTTL <= 0 || s.batchSize <= 0 {
		return 0, ErrInvalidReviewCleanupConfig
	}

	now := s.now()

	recovered, err := s.repository.RecoverStaleRuns(
		ctx,
		repository.RecoverStaleReviewRunsInput{
			Cutoff:      now.Add(-s.runStaleTTL),
			RecoveredAt: now,
			Limit:       s.batchSize,
		},
	)
	if err != nil {
		return 0, err
	}

	return int(recovered), nil
}

package service

import (
	"context" // 运行复习回收服务的测试调用。
	"errors"  // 校验无效配置与仓储错误透传。
	"testing" // 提供 Go 测试能力。
	"time"    // 固定回收边界时间。

	"github.com/wxw-wxw-wxw/starway/internal/repository" // 检查仓储层收到的回收参数。
)

func TestReviewCleanupService_Cleanup(t *testing.T) {
	now := time.Date(2026, time.September, 15, 10, 30, 0, 0, time.UTC)
	repositoryFake := &reviewCleanupRepositoryFake{recovered: 3}
	cleanup, err := NewReviewCleanupService(
		repositoryFake,
		5*time.Minute,
		50,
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
		t.Fatalf("回收数量不正确：%d", count)
	}
	if !repositoryFake.called ||
		!repositoryFake.input.Cutoff.Equal(now.Add(-5*time.Minute)) ||
		!repositoryFake.input.RecoveredAt.Equal(now) ||
		repositoryFake.input.Limit != 50 {
		t.Fatalf("回收边界参数不正确：%+v", repositoryFake.input)
	}
}

// TestReviewCleanupService_RepeatedScanIsIdempotent 验证重复扫描不产生额外修正。
//
// 仓储用"已经终结的运行不再匹配"实现幂等：第二轮扫描扫描到 0 条，回收服务
// 只如实上报条数，不自己维护第二份去重状态。
func TestReviewCleanupService_RepeatedScanIsIdempotent(t *testing.T) {
	repositoryFake := &reviewCleanupRepositoryFake{recovered: 2}
	cleanup, err := NewReviewCleanupService(repositoryFake, 5*time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}

	first, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	repositoryFake.recovered = 0

	second, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if first != 2 || second != 0 || repositoryFake.calls != 2 {
		t.Fatalf("重复扫描不幂等：第一次=%d 第二次=%d 调用=%d", first, second, repositoryFake.calls)
	}
}

// TestReviewCleanupService_RespectsBatchLimit 验证单轮扫描有确定上限。
//
// 回收服务不循环到表空：腾空整张表会让一次扫描无界地持有锁，批次上限由配置
// 决定，剩下的留给下一轮。
func TestReviewCleanupService_RespectsBatchLimit(t *testing.T) {
	repositoryFake := &reviewCleanupRepositoryFake{recovered: 25}
	cleanup, err := NewReviewCleanupService(repositoryFake, 5*time.Minute, 25)
	if err != nil {
		t.Fatal(err)
	}

	count, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if count != 25 || repositoryFake.input.Limit != 25 || repositoryFake.calls != 1 {
		t.Fatalf("单轮扫描应只按上限回收一次：%d %+v", count, repositoryFake.input)
	}
}

func TestReviewCleanupService_RepositoryError(t *testing.T) {
	wantErr := errors.New("database unavailable")
	repositoryFake := &reviewCleanupRepositoryFake{err: wantErr}
	cleanup, err := NewReviewCleanupService(repositoryFake, 5*time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}

	count, err := cleanup.Cleanup(context.Background())
	if !errors.Is(err, wantErr) || count != 0 {
		t.Fatalf("仓储错误没有透传：数量=%d 错误=%v", count, err)
	}
}

func TestReviewCleanupService_InvalidConfiguration(t *testing.T) {
	tests := []struct {
		name       string
		repository ReviewCleanupRepository
		ttl        time.Duration
		batchSize  int
	}{
		{name: "缺少仓储", ttl: 5 * time.Minute, batchSize: 1},
		{name: "期限无效", repository: &reviewCleanupRepositoryFake{}, ttl: 0, batchSize: 1},
		{name: "批次无效", repository: &reviewCleanupRepositoryFake{}, ttl: 5 * time.Minute, batchSize: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cleanup, err := NewReviewCleanupService(test.repository, test.ttl, test.batchSize)
			if !errors.Is(err, ErrInvalidReviewCleanupConfig) || cleanup != nil {
				t.Fatal("无效回收配置应被拒绝")
			}
		})
	}
}

// TestReviewCleanupService_CleanupRejectsIncompleteService 验证零值服务不会误扫。
//
// 依赖不完整时必须返回稳定错误而不是 panic 或"回收 0 条"：把配置错误伪装成
// 正常空扫描，会让卡死的复习一直没人恢复而日志上什么都看不出来。
func TestReviewCleanupService_CleanupRejectsIncompleteService(t *testing.T) {
	var empty *ReviewCleanupService
	if count, err := empty.Cleanup(context.Background()); !errors.Is(err, ErrInvalidReviewCleanupConfig) || count != 0 {
		t.Fatalf("零值服务应返回配置错误：%d %v", count, err)
	}

	withoutTTL := &ReviewCleanupService{repository: &reviewCleanupRepositoryFake{}, batchSize: 10}
	if count, err := withoutTTL.Cleanup(context.Background()); !errors.Is(err, ErrInvalidReviewCleanupConfig) || count != 0 {
		t.Fatalf("缺少过期判定应返回配置错误：%d %v", count, err)
	}
}

type reviewCleanupRepositoryFake struct {
	called bool

	calls int

	input repository.RecoverStaleReviewRunsInput

	recovered int64

	err error
}

func (f *reviewCleanupRepositoryFake) RecoverStaleRuns(
	ctx context.Context,
	input repository.RecoverStaleReviewRunsInput,
) (int64, error) {
	f.called = true
	f.calls++
	f.input = input
	if f.err != nil {
		return 0, f.err
	}

	return f.recovered, nil
}

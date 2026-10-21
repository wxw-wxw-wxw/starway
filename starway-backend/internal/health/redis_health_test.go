package health

import (
	"context" // 为 Redis 健康探测测试提供上下文。
	"errors"  // 构造模拟 Redis 失败并检查稳定错误。
	"testing" // 验证 Redis 健康状态转换。
)

func TestRedisHealth_CheckHealthTracksFailureAndRecovery(t *testing.T) {
	pinger := &redisPingerFake{err: errors.New("connection refused")}
	redisHealth := NewRedisHealth(pinger, true)

	if redisHealth.Status() != "unavailable" || redisHealth.Available() {
		t.Fatal("首次探测前 Redis 应保持不可用")
	}
	if err := redisHealth.CheckHealth(context.Background()); !errors.Is(err, ErrRedisUnavailable) {
		t.Fatalf("Redis 探测失败应返回稳定不可用错误，实际为：%v", err)
	}
	if redisHealth.Status() != "unavailable" || redisHealth.Available() {
		t.Fatal("Redis 探测失败后状态应为 unavailable")
	}

	pinger.err = nil
	if err := redisHealth.CheckHealth(context.Background()); err != nil {
		t.Fatalf("Redis 恢复后探测应成功：%v", err)
	}
	if redisHealth.Status() != "available" || !redisHealth.Available() {
		t.Fatal("Redis 探测成功后状态应恢复为 available")
	}
	if pinger.calls != 2 {
		t.Fatalf("健康状态应执行两次探测，实际为：%d", pinger.calls)
	}
}

func TestRedisHealth_DisabledDoesNotProbe(t *testing.T) {
	pinger := &redisPingerFake{}
	redisHealth := NewRedisHealth(pinger, false)

	if redisHealth.Status() != "disabled" || redisHealth.Enabled() || redisHealth.Available() {
		t.Fatal("未配置 Redis 时状态应为 disabled 且不影响可用性")
	}
	if err := redisHealth.CheckHealth(context.Background()); err != nil {
		t.Fatalf("已禁用 Redis 不应产生探测错误：%v", err)
	}
	if pinger.calls != 0 {
		t.Fatalf("已禁用 Redis 不应执行探测，实际调用：%d", pinger.calls)
	}
}

func TestRedisHealth_RejectsMissingProbe(t *testing.T) {
	redisHealth := NewRedisHealth(nil, true)

	if err := redisHealth.CheckHealth(context.Background()); !errors.Is(err, ErrRedisUnavailable) {
		t.Fatalf("缺少 Redis 探测器时应返回稳定不可用错误，实际为：%v", err)
	}
	if redisHealth.Status() != "unavailable" {
		t.Fatal("缺少 Redis 探测器时健康状态应为 unavailable")
	}
}

func TestRedisHealth_RecordsCacheOperationFailureAndRecovery(t *testing.T) {
	redisHealth := NewRedisHealth(nil, true)
	redisHealth.MarkAvailable()
	if redisHealth.Status() != "available" {
		t.Fatal("成功的 Redis 缓存操作应立即标记为 available")
	}
	redisHealth.MarkUnavailable()
	if redisHealth.Status() != "unavailable" {
		t.Fatal("Redis 缓存操作失败应立即标记为 unavailable")
	}
	redisHealth.MarkAvailable()
	if redisHealth.Status() != "available" {
		t.Fatal("后续成功的 Redis 操作应恢复 available")
	}
}

type redisPingerFake struct {
	err   error
	calls int
}

func (f *redisPingerFake) Ping(context.Context) error {
	f.calls++
	return f.err
}

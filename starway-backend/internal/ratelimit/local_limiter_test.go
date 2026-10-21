package ratelimit

import (
	"context"     // 构造已取消的请求上下文。
	"errors"      // 断言上下文错误。
	"sync"        // 并发用例的等待组。
	"sync/atomic" // 统计并发用例的放行次数。
	"testing"     // 编写本地回退测试。
	"time"        // 用假时钟推进恢复周期。
)

// testClock 是可推进的注入时钟，测试不使用 Sleep。
type testClock struct {
	mu sync.Mutex

	now time.Time
}

func newTestClock() *testClock {
	return &testClock{
		now: time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
	}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) Advance(duration time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(duration)
}

// mustEvaluate 执行一次本地判定并要求不返回错误。
func mustEvaluate(
	t *testing.T,
	limiter *LocalLimiter,
	buckets ...Bucket,
) Decision {
	t.Helper()

	decision, err := limiter.Evaluate(context.Background(), buckets)
	if err != nil {
		t.Fatalf("本地判定不应返回错误：%v", err)
	}

	return decision
}

// TestLocalTokenBucketBurstAndRefill 验证初始突发、按恢复速度增加与边界恢复。
func TestLocalTokenBucketBurstAndRefill(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	bucket := testBucket("login:principal:hash", 5, 2*time.Minute, 1)

	for attempt := 1; attempt <= 5; attempt++ {
		if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
			t.Fatalf("第 %d 次突发应放行：%+v", attempt, decision)
		}
	}

	decision := mustEvaluate(t, limiter, bucket)
	if decision.Allowed || decision.RetryAfter != 2*time.Minute {
		t.Fatalf("容量耗尽后应拒绝并建议等待 2 分钟：%+v", decision)
	}

	clock.Advance(30 * time.Second)
	decision = mustEvaluate(t, limiter, bucket)
	if decision.Allowed {
		t.Fatalf("只恢复四分之一枚额度时仍应拒绝：%+v", decision)
	}
	if decision.RetryAfter != 90*time.Second {
		t.Fatalf(
			"按恢复速度推算的剩余等待应为 1 分 30 秒，实际为 %s",
			decision.RetryAfter,
		)
	}

	clock.Advance(90 * time.Second)
	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("累计满 2 分钟后应刚好恢复一枚额度：%+v", decision)
	}

	decision = mustEvaluate(t, limiter, bucket)
	if decision.Allowed || decision.RetryAfter != 2*time.Minute {
		t.Fatalf("刚恢复的额度被消耗后应重新等待 2 分钟：%+v", decision)
	}
}

// TestLocalTokenBucketMultipleBucketsAllOrNothing 验证多桶同时扣减。
func TestLocalTokenBucketMultipleBucketsAllOrNothing(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	first := testBucket("login:principal:hash", 2, time.Hour, 1)
	second := testBucket("login:ip:hash", 2, time.Hour, 1)

	for attempt := 1; attempt <= 2; attempt++ {
		if decision := mustEvaluate(t, limiter, first, second); !decision.Allowed {
			t.Fatalf("第 %d 次多桶判定应放行：%+v", attempt, decision)
		}
	}

	if decision := mustEvaluate(t, limiter, first, second); decision.Allowed {
		t.Fatalf("两个桶同时耗尽后应拒绝：%+v", decision)
	}
	if decision := mustEvaluate(t, limiter, first); decision.Allowed {
		t.Fatalf("第一个桶应确实被扣减过：%+v", decision)
	}
	if decision := mustEvaluate(t, limiter, second); decision.Allowed {
		t.Fatalf("第二个桶应确实被扣减过：%+v", decision)
	}
}

// TestLocalTokenBucketRejectionKeepsOtherBuckets 验证拒绝请求不消耗任何桶。
func TestLocalTokenBucketRejectionKeepsOtherBuckets(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	exhausted := testBucket("login:principal:hash", 1, time.Hour, 1)
	fresh := testBucket("login:ip:hash", 1, time.Hour, 1)

	if decision := mustEvaluate(t, limiter, exhausted); !decision.Allowed {
		t.Fatalf("先用掉唯一一枚额度：%+v", decision)
	}

	if decision := mustEvaluate(t, limiter, exhausted, fresh); decision.Allowed {
		t.Fatalf("任一桶不足时应整体拒绝：%+v", decision)
	}

	if decision := mustEvaluate(t, limiter, fresh); !decision.Allowed {
		t.Fatalf("被拒绝的请求不得扣减其他桶：%+v", decision)
	}
}

// TestLocalTokenBucketRejectionReportsLongestWait 验证等待时间取所有不足桶中的最大值。
func TestLocalTokenBucketRejectionReportsLongestWait(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	fast := testBucket("refresh:ip:hash", 1, time.Minute, 1)
	slow := testBucket("refresh:session:hash", 1, 10*time.Minute, 1)

	if decision := mustEvaluate(t, limiter, fast); !decision.Allowed {
		t.Fatalf("先用掉快桶额度：%+v", decision)
	}
	if decision := mustEvaluate(t, limiter, slow); !decision.Allowed {
		t.Fatalf("先用掉慢桶额度：%+v", decision)
	}

	decision := mustEvaluate(t, limiter, fast, slow)
	if decision.Allowed {
		t.Fatalf("两个桶都不足时应拒绝：%+v", decision)
	}
	if decision.RetryAfter != 10*time.Minute {
		t.Fatalf(
			"等待时间应取最长恢复时间 10 分钟，实际为 %s",
			decision.RetryAfter,
		)
	}
}

// TestLocalTokenBucketConcurrentSameKey 验证并发下成功数不超过容量。
func TestLocalTokenBucketConcurrentSameKey(t *testing.T) {
	limiter := mustLocalLimiter(t, 64, time.Now)
	bucket := testBucket("login:ip:hash", 100, time.Hour, 1)

	const attempts = 300

	var allowed int64

	var waitGroup sync.WaitGroup
	waitGroup.Add(attempts)

	for attempt := 0; attempt < attempts; attempt++ {
		go func() {
			defer waitGroup.Done()

			decision, err := limiter.Evaluate(
				context.Background(),
				[]Bucket{bucket},
			)
			if err == nil && decision.Allowed {
				atomic.AddInt64(&allowed, 1)
			}
		}()
	}

	waitGroup.Wait()

	if allowed != 100 {
		t.Fatalf("并发放行次数应等于容量 100，实际为 %d", allowed)
	}
}

// TestLocalTokenBucketClockRollback 验证时钟回拨不增加额度也不产生负等待。
func TestLocalTokenBucketClockRollback(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	bucket := testBucket("login:ip:hash", 2, time.Minute, 1)

	for attempt := 1; attempt <= 2; attempt++ {
		if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
			t.Fatalf("第 %d 次应放行：%+v", attempt, decision)
		}
	}

	clock.Advance(-time.Hour)

	decision := mustEvaluate(t, limiter, bucket)
	if decision.Allowed {
		t.Fatalf("时钟回拨不得凭空增加额度：%+v", decision)
	}
	if decision.RetryAfter != time.Minute {
		t.Fatalf("等待时间不得为负或失真，实际为 %s", decision.RetryAfter)
	}

	clock.Advance(30 * time.Second)
	if decision := mustEvaluate(t, limiter, bucket); decision.Allowed {
		t.Fatalf("回拨后即使前进 30 秒也仍未恢复：%+v", decision)
	}

	clock.Advance(2 * time.Hour)
	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("时钟赶上后应恢复额度：%+v", decision)
	}
}

// TestLocalTokenBucketExpiredEntriesEvicted 验证只清理已安全过期的状态。
func TestLocalTokenBucketExpiredEntriesEvicted(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	// 长周期桶保持活跃：容量 1、恢复周期 1 小时。
	longLived := testBucket("ai:user:hash", 1, time.Hour, 1)
	if decision := mustEvaluate(t, limiter, longLived); !decision.Allowed {
		t.Fatalf("长周期桶首次应放行：%+v", decision)
	}

	// 用 63 个短周期键把状态表填满：每条记录容量 1、恢复周期 1 秒。
	for index := 0; index < 63; index++ {
		bucket := testBucket(
			"login:ip:"+string(rune('a'+index%26))+string(rune('a'+index/26)),
			1,
			time.Second,
			1,
		)
		if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
			t.Fatalf("第 %d 个短周期键应放行：%+v", index, decision)
		}
	}

	if count := localEntryCount(limiter); count != 64 {
		t.Fatalf("状态表应刚好填满 64 条，实际为 %d", count)
	}

	clock.Advance(2 * time.Second)

	// 新键在表满时才触发有界清理：短周期条目已到期可删，长周期条目必须保留。
	fresh := testBucket("login:ip:fresh", 1, time.Hour, 1)
	if decision := mustEvaluate(t, limiter, fresh); !decision.Allowed {
		t.Fatalf("清理过期条目后新键应放行：%+v", decision)
	}
	if count := localEntryCount(limiter); count > 64 {
		t.Fatalf("状态表必须保持有界，实际为 %d", count)
	}

	if decision := mustEvaluate(t, limiter, longLived); decision.Allowed {
		t.Fatalf("活跃桶不得被当作过期状态重置：%+v", decision)
	}
}

// TestLocalTokenBucketMaxEntries 验证达到条目上限时不放行新键且状态有界。
func TestLocalTokenBucketMaxEntries(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	// 全部是活跃状态：容量 1、恢复周期 1 小时，且各自都在首次调用中用掉额度。
	for index := 0; index < 64; index++ {
		bucket := testBucket(
			"login:ip:"+string(rune('a'+index%26))+string(rune('a'+index/26)),
			1,
			time.Hour,
			1,
		)
		if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
			t.Fatalf("第 %d 个键应放行：%+v", index, decision)
		}
	}

	fresh := testBucket("login:ip:fresh", 1, time.Hour, 1)

	decision, err := limiter.Evaluate(context.Background(), []Bucket{fresh})
	if !errors.Is(err, ErrRateLimitUnavailable) {
		t.Fatalf("条目上限且无可清理状态时应返回不可用，实际为：%v", err)
	}
	if decision.Allowed {
		t.Fatal("不能为新键初始化满桶并放行")
	}
	if count := localEntryCount(limiter); count != 64 {
		t.Fatalf("状态表不得越界增长，实际为 %d", count)
	}
}

// TestLocalTokenBucketContextCanceled 验证取消的请求不消耗本地额度。
func TestLocalTokenBucketContextCanceled(t *testing.T) {
	limiter := mustLocalLimiter(t, 64, time.Now)
	bucket := testBucket("login:ip:hash", 1, time.Minute, 1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回上下文错误，实际为：%v", err)
	}
	if decision.Allowed {
		t.Fatal("上下文已取消时绝不能放行")
	}
	if count := localEntryCount(limiter); count != 0 {
		t.Fatalf("上下文已取消时不得建立状态，实际条目数 %d", count)
	}

	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("取消的请求不得消耗额度：%+v", decision)
	}
}

// TestLocalTokenBucketDegradedOnly 验证只判定带降级策略的桶。
func TestLocalTokenBucketDegradedOnly(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	globalOnly := testPrimaryOnlyBucket("ai:global", 12, 5*time.Second, 1)
	degradable := testBucket("ai:user:hash", 1, 5*time.Minute, 1)

	decision, err := limiter.Evaluate(context.Background(), []Bucket{globalOnly})
	if !errors.Is(err, ErrRateLimitUnavailable) {
		t.Fatalf("缺省降级作用域时应返回不可用，实际为：%v", err)
	}
	if decision.Allowed {
		t.Fatal("缺省降级作用域时绝不能放行")
	}
	if count := localEntryCount(limiter); count != 0 {
		t.Fatalf("没有降级策略的桶不得建立本地状态，实际条目数 %d", count)
	}
	if decision := mustEvaluate(t, limiter, globalOnly, degradable); !decision.Allowed {
		t.Fatalf("可降级桶应能放行：%+v", decision)
	}
	if count := localEntryCount(limiter); count != 1 {
		t.Fatalf("只有可降级桶应建立状态，实际条目数 %d", count)
	}
}

// TestLocalTokenBucketRejectsInvalidMaxEntries 验证非法条目上限直接报错。
//
// 构造函数不做静默兜底：把越界值悄悄换成默认值，会让一个写错的配置看起来完全
// 正常，直到线上才以"状态表大小和预期不符"的形式暴露。
func TestLocalTokenBucketRejectsInvalidMaxEntries(t *testing.T) {
	for _, maxEntries := range []int{
		0,
		-1,
		minLocalMaxEntries - 1,
		maxLocalMaxEntries + 1,
	} {
		limiter, err := NewLocalLimiter(maxEntries)
		if err == nil {
			t.Fatalf("越界上限 %d 必须返回错误", maxEntries)
		}
		if limiter != nil {
			t.Fatalf("越界上限 %d 不得返回可用的限流器", maxEntries)
		}
	}

	for _, maxEntries := range []int{
		minLocalMaxEntries,
		maxLocalMaxEntries,
		10_000, // 配置层默认值也必须落在合法区间内。
	} {
		limiter, err := NewLocalLimiter(maxEntries)
		if err != nil {
			t.Fatalf("合法上限 %d 不应报错：%v", maxEntries, err)
		}
		if limiter.maxEntries != maxEntries {
			t.Fatalf(
				"上限应原样保存，期望 %d，实际为 %d",
				maxEntries,
				limiter.maxEntries,
			)
		}
	}

	// 可注入时钟的测试构造函数同样不接受非法输入，包括缺失的时钟。
	if _, err := newLocalLimiterWithClock(0, time.Now); err == nil {
		t.Fatal("可注入时钟的构造函数也必须拒绝越界上限")
	}
	if _, err := newLocalLimiterWithClock(64, nil); err == nil {
		t.Fatal("缺失时钟必须返回错误，而不是悄悄换成 time.Now")
	}
}

// TestLocalTokenBucketDoesNotBankTimeWhileFull 验证满桶期间的时间不被累积。
//
// 只按"实际补进的额度"推进基准时刻时，桶满之后经过的时间会留在状态里；下一次
// 扣减会立刻把它兑换成额度，等于让桶存多久就能连放多久。满桶必须把基准时刻钉在
// 当前时间：容量 2 的桶在长时间空闲后仍然只能连续放行 2 次。
func TestLocalTokenBucketDoesNotBankTimeWhileFull(t *testing.T) {
	clock := newTestClock()
	limiter := mustLocalLimiter(t, 64, clock.Now)

	// 容量 2、每 1 秒恢复一枚：满桶恢复时间是 2 秒。
	bucket := testBucket("login:ip:hash", 2, time.Second, 1)

	for attempt := 1; attempt <= 2; attempt++ {
		if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
			t.Fatalf("第 %d 次应放行：%+v", attempt, decision)
		}
	}

	// 推进 10 分钟：远超满桶恢复时间，桶在这段时间里一直是满的。
	clock.Advance(10 * time.Minute)

	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("完全恢复后第一次应放行：%+v", decision)
	}
	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("满桶恢复出的第二枚额度应放行：%+v", decision)
	}

	decision := mustEvaluate(t, limiter, bucket)
	if decision.Allowed {
		t.Fatalf("满桶期间的时间不得兑换成额度，第三次必须拒绝：%+v", decision)
	}
	if decision.RetryAfter != time.Second {
		t.Fatalf("重新积攒一枚额度应等待 1 秒，实际为 %s", decision.RetryAfter)
	}

	// 对照：不满桶的等待时间照常可以兑换额度。
	clock.Advance(time.Second)
	if decision := mustEvaluate(t, limiter, bucket); !decision.Allowed {
		t.Fatalf("等待满一枚额度的恢复时间后应放行：%+v", decision)
	}
}

// TestLocalTokenBucketRestoreArithmetic 验证毫额度换算在极端参数下不溢出。
func TestLocalTokenBucketRestoreArithmetic(t *testing.T) {
	// 恢复周期 24 小时、经过 30 天：商余拆分把每一步都限制在安全范围内。
	if gained := localGainedMilli(
		int64(maxPolicyFullRefill/time.Millisecond),
		int64(maxPolicyRefillEvery/time.Millisecond),
	); gained != 30*milliTokensPerToken {
		t.Fatalf("30 天应按 24 小时一枚恢复 30 枚额度，实际为 %d 毫额度", gained)
	}

	// 合法上限组合：容量最大、满桶恢复时间刚好 30 天时，换算必须精确往返。
	fullRefillMilli := int64(maxPolicyFullRefill / time.Millisecond)
	refillMilli := fullRefillMilli / maxPolicyCapacity

	if gained := localGainedMilli(fullRefillMilli, refillMilli); gained !=
		maxPolicyCapacity*milliTokensPerToken {

		t.Fatalf("合法上限组合应恰好补满容量，实际为 %d 毫额度", gained)
	}

	if spent := localSpentMilliseconds(
		maxPolicyCapacity*milliTokensPerToken,
		refillMilli,
	); spent != fullRefillMilli {
		t.Fatalf("额度与时间的往返应精确到毫秒，实际为 %d", spent)
	}

	if gained := localGainedMilli(-time.Hour.Milliseconds(), 1000); gained != 0 {
		t.Fatalf("负的经过时间应恢复 0 毫额度，实际为 %d", gained)
	}

	if spent := localSpentMilliseconds(1, 1000); spent != 1 {
		t.Fatalf("恢复 1 毫额度应消耗 1 毫秒（向上取整），实际为 %d", spent)
	}

	if spent := localSpentMilliseconds(0, 1000); spent != 0 {
		t.Fatalf("没有恢复额度就不消耗时间，实际为 %d", spent)
	}
}

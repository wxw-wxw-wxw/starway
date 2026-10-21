package ratelimit

import (
	"context" // 构造已取消的请求上下文。
	"errors"  // 断言稳定错误与上下文错误。
	"strings" // 校验错误文本不泄露桶键内容。
	"sync"    // 让假执行器与假状态可安全复用。
	"testing" // 编写参数、等待时间与降级编排测试。
	"time"    // 表达恢复周期、成本与等待时间。
)

// testBucket 构造同时具备正常与降级策略的桶。
func testBucket(
	key string,
	capacity int64,
	refillEvery time.Duration,
	cost int64,
) Bucket {
	policy := BucketPolicy{
		Capacity:    capacity,
		RefillEvery: refillEvery,
		Cost:        cost,
	}

	return Bucket{Key: key, Primary: policy, Degraded: &policy}
}

// testPrimaryOnlyBucket 构造没有进程内降级策略的桶（跨实例总量作用域）。
func testPrimaryOnlyBucket(
	key string,
	capacity int64,
	refillEvery time.Duration,
	cost int64,
) Bucket {
	return Bucket{
		Key: key,
		Primary: BucketPolicy{
			Capacity:    capacity,
			RefillEvery: refillEvery,
			Cost:        cost,
		},
	}
}

// primaryEvaluatorFake 是一个可编排的 Redis 判定替身。
type primaryEvaluatorFake struct {
	mu sync.Mutex

	calls int

	decisions []Decision

	err error
}

func (f *primaryEvaluatorFake) Evaluate(
	ctx context.Context,
	buckets []Bucket,
) (Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++

	if f.err != nil {
		return Decision{}, f.err
	}

	if len(f.decisions) == 0 {
		return Decision{Allowed: true}, nil
	}

	decision := f.decisions[0]
	f.decisions = f.decisions[1:]

	return decision, nil
}

func (f *primaryEvaluatorFake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

// mustLocalLimiter 构造可注入时钟的本地限流器，构造失败直接失败用例。
//
// 它只接受已经合法的条目上限：构造函数不再把非法值悄悄换成默认值，因此测试也
// 必须显式给出合法值，避免用例依赖一个生产代码里不存在的兜底行为。
func mustLocalLimiter(
	t *testing.T,
	maxEntries int,
	now func() time.Time,
) *LocalLimiter {
	t.Helper()

	limiter, err := newLocalLimiterWithClock(maxEntries, now)
	if err != nil {
		t.Fatalf("构造本地限流器失败：%v", err)
	}

	return limiter
}

// localEntryCount 读取本地状态表的条目数，用于验证有界性。
func localEntryCount(limiter *LocalLimiter) int {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()

	return len(limiter.buckets)
}

func TestRateLimitBucketValidation(t *testing.T) {
	tooLongKey := strings.Repeat("k", bucketKeyMaxLength+1)

	cases := []struct {
		name    string
		buckets []Bucket
	}{
		{"没有桶", nil},
		{"超过桶数量上限", makeBuckets(MaxBuckets + 1)},
		{"键为空", []Bucket{testBucket("", 5, time.Minute, 1)}},
		{"键含空格", []Bucket{testBucket("login ip", 5, time.Minute, 1)}},
		{"键含斜杠", []Bucket{testBucket("login/ip", 5, time.Minute, 1)}},
		{"键含非 ASCII", []Bucket{testBucket("登录:主体", 5, time.Minute, 1)}},
		{"键超长", []Bucket{testBucket(tooLongKey, 5, time.Minute, 1)}},
		{"重复键", []Bucket{
			testBucket("login:ip", 5, time.Minute, 1),
			testBucket("login:ip", 5, time.Minute, 1),
		}},
		{"容量为零", []Bucket{testBucket("login:ip", 0, time.Minute, 1)}},
		{"容量为负", []Bucket{testBucket("login:ip", -1, time.Minute, 1)}},
		{"成本为零", []Bucket{testBucket("login:ip", 5, time.Minute, 0)}},
		{"成本大于容量", []Bucket{testBucket("login:ip", 2, time.Minute, 3)}},
		{"恢复周期为零", []Bucket{testBucket("login:ip", 5, 0, 1)}},
		{"恢复周期为负", []Bucket{testBucket("login:ip", 5, -time.Second, 1)}},
		{"恢复周期超过上限", []Bucket{
			testBucket("login:ip", 5, 25*time.Hour, 1),
		}},
		{"恢复周期不是整毫秒", []Bucket{
			testBucket("login:ip", 5, 1500*time.Microsecond, 1),
		}},
		{"恢复周期带纳秒余数", []Bucket{
			testBucket("login:ip", 5, time.Second+time.Nanosecond, 1),
		}},
		{"满桶恢复时间超过上限", []Bucket{
			testBucket("login:ip", 10, 7*24*time.Hour, 1),
		}},
		{"降级策略非法", []Bucket{{
			Key:     "login:ip",
			Primary: BucketPolicy{Capacity: 5, RefillEvery: time.Minute, Cost: 1},
			Degraded: &BucketPolicy{
				Capacity:    0,
				RefillEvery: time.Minute,
				Cost:        1,
			},
		}}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if err := validateBuckets(testCase.buckets); !errors.Is(
				err,
				ErrInvalidBucket,
			) {
				t.Fatalf("非法参数应返回 ErrInvalidBucket，实际为：%v", err)
			}
		})
	}

	valid := []Bucket{testBucket("login:ip", 5, time.Minute, 1)}
	if err := validateBuckets(valid); err != nil {
		t.Fatalf("合法参数不应报错：%v", err)
	}
}

// TestRateLimitInvalidBucketFailsBeforeState 验证非法参数在访问任何状态前就被拒绝。
func TestRateLimitInvalidBucketFailsBeforeState(t *testing.T) {
	invalid := []Bucket{testBucket("login:ip", 2, time.Minute, 3)}

	redis := &primaryEvaluatorFake{}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	if _, err := limiter.Allow(
		context.Background(),
		invalid...,
	); !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("非法参数应返回 ErrInvalidBucket，实际为：%v", err)
	}

	if redis.callCount() != 0 {
		t.Fatalf("非法参数不得触达 Redis 判定，实际调用 %d 次", redis.callCount())
	}
	if count := localEntryCount(local); count != 0 {
		t.Fatalf("非法参数不得建立本地状态，实际条目数 %d", count)
	}
}

// TestRateLimitErrorTextKeepsKeySecret 验证错误文本不含桶键内容。
func TestRateLimitErrorTextKeepsKeySecret(t *testing.T) {
	secretKey := "login:principal:0123456789abcdef"

	_, err := NewFallbackLimiter(nil, mustLocalLimiter(t, 64, time.Now)).Allow(
		context.Background(),
		Bucket{Key: secretKey, Primary: BucketPolicy{Capacity: 0, Cost: 1}},
	)
	if err == nil {
		t.Fatal("非法容量应返回错误")
	}
	if strings.Contains(err.Error(), secretKey) {
		t.Fatalf("校验错误不得包含桶键内容：%v", err)
	}
}

// TestRateLimitSubMillisecondRefillRejected 验证非整毫秒恢复周期在访问状态前被拒绝。
//
// 运行时按毫秒换算恢复速度，1500us 会被截断成 1ms，实际额度比配置宽松三分之一；
// 这类策略必须在碰任何状态之前就作为参数错误暴露出来。
func TestRateLimitSubMillisecondRefillRejected(t *testing.T) {
	executor := &scriptExecutorFake{result: []any{int64(1), int64(0), int64(1)}}
	status := &statusFake{}

	redisLimiter, err := NewRedisTokenBucket(
		executor,
		status,
		"starway:ratelimit:test",
	)
	if err != nil {
		t.Fatalf("构造共享令牌桶失败：%v", err)
	}

	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redisLimiter, local)

	bucket := testBucket("login:ip:hash", 5, 1500*time.Microsecond, 1)

	_, err = limiter.Allow(context.Background(), bucket)
	if !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("非整毫秒恢复周期应返回 ErrInvalidBucket，实际为：%v", err)
	}

	if strings.Contains(err.Error(), bucket.Key) {
		t.Fatalf("校验错误不得包含桶键内容：%v", err)
	}
	if executor.callCount() != 0 {
		t.Fatalf("非法策略不得触达 Redis，实际调用 %d 次", executor.callCount())
	}
	if count := localEntryCount(local); count != 0 {
		t.Fatalf("非法策略不得建立本地状态，实际条目数 %d", count)
	}
	if status.availableCount() != 0 || status.unavailableCount() != 0 {
		t.Fatalf(
			"配置错误不是依赖故障，不得改动健康状态：available=%d unavailable=%d",
			status.availableCount(),
			status.unavailableCount(),
		)
	}
}

// TestRateLimitFallbackDoesNotHideConfigErrors 验证配置错误不会被本地回退吞掉。
func TestRateLimitFallbackDoesNotHideConfigErrors(t *testing.T) {
	redis := &primaryEvaluatorFake{
		err: invalidBucket("redis token bucket is not constructed"),
	}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	decision, err := limiter.Allow(
		context.Background(),
		testBucket("login:ip:hash", 1, time.Minute, 1),
	)
	if !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("配置错误应原样上报，实际为：%v", err)
	}
	if decision.Allowed || decision.Degraded {
		t.Fatalf("配置错误不得降级放行：%+v", decision)
	}
	if count := localEntryCount(local); count != 0 {
		t.Fatalf("配置错误不得消耗本地额度，实际条目数 %d", count)
	}
}

func TestRateLimitRetryAfterSeconds(t *testing.T) {
	cases := []struct {
		name     string
		decision Decision
		expected int64
	}{
		{"放行", Decision{Allowed: true, RetryAfter: 5 * time.Second}, 0},
		{"拒绝但无等待", Decision{Allowed: false}, 1},
		{"毫秒级等待向上取整", Decision{Allowed: false, RetryAfter: time.Millisecond}, 1},
		{"整秒", Decision{Allowed: false, RetryAfter: time.Second}, 1},
		{"超过整秒向上取整", Decision{Allowed: false, RetryAfter: time.Second + time.Millisecond}, 2},
		{"分钟级", Decision{Allowed: false, RetryAfter: 90 * time.Second}, 90},
		{"负等待按最小 1 秒", Decision{Allowed: false, RetryAfter: -time.Minute}, 1},
		{"超大等待被截断", Decision{Allowed: false, RetryAfter: 100 * 24 * time.Hour}, maxRetryAfterSeconds},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if actual := testCase.decision.RetryAfterSeconds(); actual != testCase.expected {
				t.Fatalf(
					"等待秒数应为 %d，实际为 %d",
					testCase.expected,
					actual,
				)
			}
		})
	}
}

// TestRateLimitNamespaceAndLocalBounds 验证命名空间与本地条目上限的校验。
func TestRateLimitNamespaceAndLocalBounds(t *testing.T) {
	namespace, err := ValidateNamespace("  starway:ratelimit:v1  ")
	if err != nil || namespace != "starway:ratelimit:v1" {
		t.Fatalf("合法命名空间应去掉首尾空白：namespace=%q err=%v", namespace, err)
	}

	for _, invalidNamespace := range []string{
		"",
		"   ",
		"starway ratelimit",
		"starway/ratelimit",
		strings.Repeat("n", namespaceMaxLength+1),
	} {
		if _, err := ValidateNamespace(invalidNamespace); err == nil {
			t.Fatalf("非法命名空间应被拒绝：%q", invalidNamespace)
		}
	}

	for _, maxEntries := range []int{0, minLocalMaxEntries - 1, maxLocalMaxEntries + 1} {
		if _, err := ValidateLocalMaxEntries(maxEntries); err == nil {
			t.Fatalf("越界的本地条目上限应被拒绝：%d", maxEntries)
		}
	}
	for _, maxEntries := range []int{minLocalMaxEntries, maxLocalMaxEntries} {
		if _, err := ValidateLocalMaxEntries(maxEntries); err != nil {
			t.Fatalf("边界值应合法：%d err=%v", maxEntries, err)
		}
	}
}

// TestRateLimitFallbackWithoutRedis 验证 Redis 未配置时从第一次请求起就走本地收紧额度。
func TestRateLimitFallbackWithoutRedis(t *testing.T) {
	clock := newTestClock()
	local := mustLocalLimiter(t, 64, clock.Now)
	limiter := NewFallbackLimiter(nil, local)

	bucket := testBucket("login:principal:hash", 2, 5*time.Minute, 1)

	for attempt := 1; attempt <= 2; attempt++ {
		decision, err := limiter.Allow(context.Background(), bucket)
		if err != nil || !decision.Allowed || !decision.Degraded {
			t.Fatalf(
				"第 %d 次应放行并标记降级：decision=%+v err=%v",
				attempt,
				decision,
				err,
			)
		}
	}

	decision, err := limiter.Allow(context.Background(), bucket)
	if err != nil {
		t.Fatalf("本地拒绝不应返回错误：%v", err)
	}
	if decision.Allowed || !decision.Degraded {
		t.Fatalf("超过本地额度应拒绝并标记降级：%+v", decision)
	}
	if decision.RetryAfter != 5*time.Minute {
		t.Fatalf("本地拒绝的等待时间应为 5 分钟，实际为 %s", decision.RetryAfter)
	}
}

// TestRateLimitFallbackOnRedisFailure 验证 Redis 故障时改用严格本地额度且不泄露原始错误。
func TestRateLimitFallbackOnRedisFailure(t *testing.T) {
	redis := &primaryEvaluatorFake{err: errors.New("redis 连接中断")}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	bucket := testBucket("refresh:session:hash", 1, 5*time.Minute, 1)

	decision, err := limiter.Allow(context.Background(), bucket)
	if err != nil {
		t.Fatalf("Redis 故障应由本地接管，不应把原始错误交给调用方：%v", err)
	}
	if !decision.Allowed || !decision.Degraded {
		t.Fatalf("本地接管应放行并标记降级：%+v", decision)
	}

	decision, err = limiter.Allow(context.Background(), bucket)
	if err != nil || decision.Allowed || !decision.Degraded {
		t.Fatalf("本地额度耗尽后应拒绝：decision=%+v err=%v", decision, err)
	}

	if redis.callCount() != 2 {
		t.Fatalf("每次判定都应先尝试 Redis，实际调用 %d 次", redis.callCount())
	}
}

// TestRateLimitFallbackRedisSuccessSkipsLocal 验证 Redis 成功时不再扣本地额度。
func TestRateLimitFallbackRedisSuccessSkipsLocal(t *testing.T) {
	redis := &primaryEvaluatorFake{
		decisions: []Decision{{Allowed: true}, {Allowed: true}},
	}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	bucket := testBucket("ai:user:hash", 1, time.Minute, 1)

	for attempt := 1; attempt <= 2; attempt++ {
		decision, err := limiter.Allow(context.Background(), bucket)
		if err != nil || !decision.Allowed || decision.Degraded {
			t.Fatalf(
				"Redis 成功时应放行且不标记降级：decision=%+v err=%v",
				decision,
				err,
			)
		}
	}

	if count := localEntryCount(local); count != 0 {
		t.Fatalf("Redis 成功时不得建立本地状态，实际条目数 %d", count)
	}
}

// TestRateLimitFallbackKeepsRedisRejection 验证 Redis 的正常拒绝不会被本地额度覆盖。
func TestRateLimitFallbackKeepsRedisRejection(t *testing.T) {
	redis := &primaryEvaluatorFake{
		decisions: []Decision{{Allowed: false, RetryAfter: 42 * time.Second}},
	}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	bucket := testBucket("ai:user:hash", 5, time.Minute, 1)

	decision, err := limiter.Allow(context.Background(), bucket)
	if err != nil {
		t.Fatalf("共享额度拒绝不是依赖故障：%v", err)
	}
	if decision.Allowed || decision.Degraded {
		t.Fatalf("Redis 拒绝应原样返回且不标记降级：%+v", decision)
	}
	if decision.RetryAfter != 42*time.Second {
		t.Fatalf("等待时间应来自 Redis 判定，实际为 %s", decision.RetryAfter)
	}
	if count := localEntryCount(local); count != 0 {
		t.Fatalf("共享额度拒绝不得消耗本地额度，实际条目数 %d", count)
	}
}

// TestRateLimitFallbackProtocolViolation 验证非法 Redis 返回进入本地回退而不是放行。
func TestRateLimitFallbackProtocolViolation(t *testing.T) {
	executor := &scriptExecutorFake{result: "not-a-table"}
	status := &statusFake{}

	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(
		mustRedisTokenBucket(t, executor, status, "starway:ratelimit:test"),
		local,
	)

	bucket := testBucket("login:ip:hash", 1, time.Minute, 1)

	decision, err := limiter.Allow(context.Background(), bucket)
	if err != nil {
		t.Fatalf("非法返回应由本地接管，不应把协议错误交给调用方：%v", err)
	}
	if !decision.Allowed || !decision.Degraded {
		t.Fatalf("非法返回应走本地收紧额度：%+v", decision)
	}
	if status.availableCount() != 0 || status.unavailableCount() == 0 {
		t.Fatalf(
			"非法返回应标记 Redis 不可用：available=%d unavailable=%d",
			status.availableCount(),
			status.unavailableCount(),
		)
	}
}

// TestRateLimitFallbackWithoutLocalScope 验证没有本地作用域时返回不可用而不是放行。
func TestRateLimitFallbackWithoutLocalScope(t *testing.T) {
	globalOnly := testPrimaryOnlyBucket("ai:global", 12, 5*time.Second, 1)

	t.Run("Redis 未配置", func(t *testing.T) {
		limiter := NewFallbackLimiter(nil, mustLocalLimiter(t, 64, time.Now))

		decision, err := limiter.Allow(context.Background(), globalOnly)
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("应返回 ErrRateLimitUnavailable，实际为：%v", err)
		}
		if decision.Allowed {
			t.Fatal("无法安全判定时绝不能放行")
		}
	})

	t.Run("Redis 判定失败", func(t *testing.T) {
		redis := &primaryEvaluatorFake{err: errors.New("redis 超时")}
		limiter := NewFallbackLimiter(redis, mustLocalLimiter(t, 64, time.Now))

		decision, err := limiter.Allow(context.Background(), globalOnly)
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("应返回 ErrRateLimitUnavailable，实际为：%v", err)
		}
		if decision.Allowed {
			t.Fatal("无法安全判定时绝不能放行")
		}
	})

	t.Run("混合作用域只判定可降级桶", func(t *testing.T) {
		clock := newTestClock()
		local := mustLocalLimiter(t, 64, clock.Now)
		limiter := NewFallbackLimiter(nil, local)

		degradable := testBucket("login:principal:hash", 1, time.Minute, 1)

		decision, err := limiter.Allow(
			context.Background(),
			globalOnly,
			degradable,
		)
		if err != nil || !decision.Allowed {
			t.Fatalf("可降级的桶应放行：decision=%+v err=%v", decision, err)
		}
		if count := localEntryCount(local); count != 1 {
			t.Fatalf("缺省降级策略的桶不得建立本地状态，实际条目数 %d", count)
		}

		decision, err = limiter.Allow(
			context.Background(),
			globalOnly,
			degradable,
		)
		if err != nil || decision.Allowed {
			t.Fatalf("可降级桶耗尽后应拒绝：decision=%+v err=%v", decision, err)
		}
	})
}

// TestRateLimitFallbackContextCanceled 验证上下文取消不消耗本地额度且不被当作降级。
func TestRateLimitFallbackContextCanceled(t *testing.T) {
	t.Run("判定前已取消", func(t *testing.T) {
		redis := &primaryEvaluatorFake{}
		local := mustLocalLimiter(t, 64, time.Now)
		limiter := NewFallbackLimiter(redis, local)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		decision, err := limiter.Allow(ctx, testBucket("login:ip:hash", 1, time.Minute, 1))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应返回上下文错误，实际为：%v", err)
		}
		if decision.Allowed {
			t.Fatal("上下文已取消时绝不能放行")
		}
		if redis.callCount() != 0 || localEntryCount(local) != 0 {
			t.Fatalf(
				"上下文已取消时不得访问任何状态：redis=%d local=%d",
				redis.callCount(),
				localEntryCount(local),
			)
		}
	})

	t.Run("Redis 调用期间取消", func(t *testing.T) {
		executor := &scriptExecutorFake{err: context.Canceled}
		local := mustLocalLimiter(t, 64, time.Now)
		limiter := NewFallbackLimiter(
			mustRedisTokenBucket(t, executor, nil, "starway:ratelimit:test"),
			local,
		)

		ctx, cancel := context.WithCancel(context.Background())
		executor.onCall = cancel

		decision, err := limiter.Allow(ctx, testBucket("login:ip:hash", 1, time.Minute, 1))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("上下文错误应原样返回，实际为：%v", err)
		}
		if decision.Allowed || localEntryCount(local) != 0 {
			t.Fatalf("上下文取消不得降级放行：decision=%+v", decision)
		}
	})
}

// TestRateLimitFallbackRecoversToRedis 验证 Redis 恢复后回到共享额度。
func TestRateLimitFallbackRecoversToRedis(t *testing.T) {
	redis := &primaryEvaluatorFake{err: errors.New("redis 暂时不可用")}
	local := mustLocalLimiter(t, 64, time.Now)
	limiter := NewFallbackLimiter(redis, local)

	bucket := testBucket("refresh:session:hash", 1, 5*time.Minute, 1)

	if decision, err := limiter.Allow(context.Background(), bucket); err != nil ||
		!decision.Allowed || !decision.Degraded {

		t.Fatalf("Redis 故障时应由本地放行：decision=%+v err=%v", decision, err)
	}

	redis.mu.Lock()
	redis.err = nil
	redis.decisions = []Decision{
		{Allowed: true},
		{Allowed: false, RetryAfter: 30 * time.Second},
	}
	redis.mu.Unlock()

	decision, err := limiter.Allow(context.Background(), bucket)
	if err != nil || !decision.Allowed || decision.Degraded {
		t.Fatalf("Redis 恢复后应回到共享额度：decision=%+v err=%v", decision, err)
	}

	decision, err = limiter.Allow(context.Background(), bucket)
	if err != nil || decision.Allowed || decision.Degraded {
		t.Fatalf("共享额度的拒绝不得落到本地：decision=%+v err=%v", decision, err)
	}
	if decision.RetryAfter != 30*time.Second {
		t.Fatalf("等待时间应来自 Redis，实际为 %s", decision.RetryAfter)
	}
}

// TestRateLimitFallbackWithoutLimiter 验证编排层缺少本地限流器时返回不可用。
func TestRateLimitFallbackWithoutLimiter(t *testing.T) {
	limiter := NewFallbackLimiter(nil, nil)

	decision, err := limiter.Allow(
		context.Background(),
		testBucket("login:ip:hash", 1, time.Minute, 1),
	)
	if !errors.Is(err, ErrRateLimitUnavailable) || decision.Allowed {
		t.Fatalf("缺少本地限流器应返回不可用：decision=%+v err=%v", decision, err)
	}
}

// makeBuckets 生成指定数量的互不相同的合法桶。
func makeBuckets(count int) []Bucket {
	buckets := make([]Bucket, 0, count)

	for index := 0; index < count; index++ {
		buckets = append(
			buckets,
			testBucket("login:ip:"+string(rune('a'+index)), 5, time.Minute, 1),
		)
	}

	return buckets
}

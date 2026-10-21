package ratelimit

import (
	"context" // 构造已取消的请求上下文。
	"errors"  // 断言协议错误与不可用错误。
	"strings" // 生成超长命名空间验证构造期校验。
	"sync"    // 让假执行器与假状态可安全复用。
	"testing" // 编写 Redis 令牌桶协议与健康标记测试。
	"time"    // 表达恢复周期、成本与等待时间。

	"github.com/redis/go-redis/v9" // 复用项目已有的 Redis 客户端类型。
)

// scriptExecutorFake 是 redis.Scripter 的替身。
//
// 必须实现接口的全部六个方法：go-redis v9 的 redis.Scripter 包含 Eval、EvalSha、
// EvalRO、EvalShaRO、ScriptExists 和 ScriptLoad，缺一个都无法通过编译。
type scriptExecutorFake struct {
	mu sync.Mutex

	calls int

	lastKeys []string
	lastArgs []any

	result any
	err    error

	// onCall 在每次脚本调用返回前执行，用来模拟"调用期间上下文被取消"。
	onCall func()
}

var _ redis.Scripter = (*scriptExecutorFake)(nil)

func (f *scriptExecutorFake) record(keys []string, args ...any) {
	f.mu.Lock()
	f.calls++
	f.lastKeys = append([]string(nil), keys...)
	f.lastArgs = append([]any(nil), args...)
	onCall := f.onCall
	f.mu.Unlock()

	if onCall != nil {
		onCall()
	}
}

func (f *scriptExecutorFake) Eval(
	ctx context.Context,
	script string,
	keys []string,
	args ...interface{},
) *redis.Cmd {
	f.record(keys, args...)

	return redis.NewCmdResult(f.result, f.err)
}

func (f *scriptExecutorFake) EvalSha(
	ctx context.Context,
	sha1 string,
	keys []string,
	args ...interface{},
) *redis.Cmd {
	f.record(keys, args...)

	return redis.NewCmdResult(f.result, f.err)
}

func (f *scriptExecutorFake) EvalRO(
	ctx context.Context,
	script string,
	keys []string,
	args ...interface{},
) *redis.Cmd {
	f.record(keys, args...)

	return redis.NewCmdResult(f.result, f.err)
}

func (f *scriptExecutorFake) EvalShaRO(
	ctx context.Context,
	sha1 string,
	keys []string,
	args ...interface{},
) *redis.Cmd {
	f.record(keys, args...)

	return redis.NewCmdResult(f.result, f.err)
}

// ScriptExists 与 ScriptLoad 不在 Script.Run 的执行路径上（Run 只用
// EvalSha，脚本未加载时回退 EVAL），这里返回零值命令即可。
func (f *scriptExecutorFake) ScriptExists(
	ctx context.Context,
	hashes ...string,
) *redis.BoolSliceCmd {
	return &redis.BoolSliceCmd{}
}

func (f *scriptExecutorFake) ScriptLoad(
	ctx context.Context,
	script string,
) *redis.StringCmd {
	return &redis.StringCmd{}
}

func (f *scriptExecutorFake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

func (f *scriptExecutorFake) recordedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.lastKeys...)
}

func (f *scriptExecutorFake) recordedArgs() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.lastArgs...)
}

// mustRedisTokenBucket 构造共享令牌桶，构造失败直接失败用例。
func mustRedisTokenBucket(
	t *testing.T,
	executor redis.Scripter,
	status RedisStatusReporter,
	namespace string,
) *RedisTokenBucket {
	t.Helper()

	limiter, err := NewRedisTokenBucket(executor, status, namespace)
	if err != nil {
		t.Fatalf("构造共享令牌桶失败：%v", err)
	}

	return limiter
}

// statusFake 记录健康上报调用次数。
type statusFake struct {
	mu sync.Mutex

	available   int
	unavailable int
}

func (f *statusFake) MarkAvailable() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.available++
}

func (f *statusFake) MarkUnavailable() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.unavailable++
}

func (f *statusFake) availableCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.available
}

func (f *statusFake) unavailableCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.unavailable
}

// TestRedisTokenBucketScriptInvocation 验证一次判定只执行一个脚本，且参数与键正确。
func TestRedisTokenBucketScriptInvocation(t *testing.T) {
	executor := &scriptExecutorFake{result: []any{int64(1), int64(0), int64(2)}}
	status := &statusFake{}
	limiter := mustRedisTokenBucket(t, executor, status, "starway:ratelimit:test")

	principal := testBucket("login:principal:hash", 5, 2*time.Minute, 1)
	ip := testBucket("login:ip:hash", 30, 2*time.Second, 2)

	decision, err := limiter.Evaluate(
		context.Background(),
		[]Bucket{principal, ip},
	)
	if err != nil || !decision.Allowed || decision.Degraded {
		t.Fatalf("合法返回应放行：decision=%+v err=%v", decision, err)
	}

	if executor.callCount() != 1 {
		t.Fatalf("一次判定只能执行一个脚本，实际调用 %d 次", executor.callCount())
	}

	expectedKeys := []string{
		"starway:ratelimit:test:login:principal:hash",
		"starway:ratelimit:test:login:ip:hash",
	}
	keys := executor.recordedKeys()
	if len(keys) != len(expectedKeys) {
		t.Fatalf("键数量应为 %d，实际为 %d", len(expectedKeys), len(keys))
	}
	for index, expected := range expectedKeys {
		if keys[index] != expected {
			t.Fatalf("第 %d 个键应为 %q，实际为 %q", index+1, expected, keys[index])
		}
	}

	// 每桶四个参数：容量(毫额度)、恢复间隔(毫秒)、成本(毫额度)、TTL(毫秒)。
	// TTL = 满桶恢复时间 + 五分之一余量（下限 1 分钟）：
	// 第一个桶满桶 10 分钟、余量 2 分钟；第二个桶满桶 1 分钟、余量取 1 分钟下限。
	expectedArgs := []int64{
		5000, 120000, 1000, 720000,
		30000, 2000, 2000, 120000,
	}
	args := executor.recordedArgs()
	if len(args) != len(expectedArgs) {
		t.Fatalf("参数数量应为 %d，实际为 %d", len(expectedArgs), len(args))
	}
	for index, expected := range expectedArgs {
		actual, ok := args[index].(int64)
		if !ok || actual != expected {
			t.Fatalf(
				"第 %d 个参数应为 %d，实际为 %v",
				index+1,
				expected,
				args[index],
			)
		}
	}

	if status.availableCount() != 1 || status.unavailableCount() != 0 {
		t.Fatalf(
			"脚本成功应标记 available：available=%d unavailable=%d",
			status.availableCount(),
			status.unavailableCount(),
		)
	}
}

// TestRedisTokenBucketAcceptsValidReplies 验证合法返回被正确解释。
func TestRedisTokenBucketAcceptsValidReplies(t *testing.T) {
	t.Run("放行", func(t *testing.T) {
		status := &statusFake{}
		limiter := mustRedisTokenBucket(t,
			&scriptExecutorFake{result: []any{int64(1), int64(0), int64(1)}},
			status,
			"starway:ratelimit:test",
		)

		decision, err := limiter.Evaluate(
			context.Background(),
			[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
		)
		if err != nil || !decision.Allowed {
			t.Fatalf("应放行：decision=%+v err=%v", decision, err)
		}
		if decision.RetryAfter != 0 || decision.Degraded {
			t.Fatalf("放行不应带等待时间或降级标记：%+v", decision)
		}
		if status.availableCount() != 1 {
			t.Fatal("脚本成功应标记 available")
		}
	})

	t.Run("额度不足", func(t *testing.T) {
		status := &statusFake{}
		limiter := mustRedisTokenBucket(t,
			&scriptExecutorFake{result: []any{int64(0), int64(1200), int64(0)}},
			status,
			"starway:ratelimit:test",
		)

		decision, err := limiter.Evaluate(
			context.Background(),
			[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
		)
		if err != nil {
			t.Fatalf("额度不足是业务拒绝，不应返回错误：%v", err)
		}
		if decision.Allowed || decision.Degraded {
			t.Fatalf("额度不足应拒绝且不标记降级：%+v", decision)
		}
		if decision.RetryAfter != 1200*time.Millisecond {
			t.Fatalf("等待时间应为 1.2 秒，实际为 %s", decision.RetryAfter)
		}
		if status.availableCount() != 1 || status.unavailableCount() != 0 {
			t.Fatal("额度不足不是依赖故障，仍应标记 available")
		}
	})
}

// TestRedisTokenBucketReplyProtocol 验证非法返回不 panic、不放行、标记不可用。
func TestRedisTokenBucketReplyProtocol(t *testing.T) {
	cases := []struct {
		name   string
		result any
	}{
		{"空返回", nil},
		{"元素不足", []any{int64(1), int64(0)}},
		{"元素过多", []any{int64(1), int64(0), int64(1), int64(1)}},
		{"允许标记是字符串", []any{"1", int64(0), int64(1)}},
		{"允许标记越界", []any{int64(2), int64(0), int64(1)}},
		{"放行却带等待时间", []any{int64(1), int64(5), int64(1)}},
		{"放行却没有写状态", []any{int64(1), int64(0), int64(0)}},
		{"拒绝却没有等待时间", []any{int64(0), int64(0), int64(0)}},
		{"拒绝却声称写了状态", []any{int64(0), int64(1200), int64(1)}},
		{"等待时间超过上限", []any{
			int64(0),
			int64(maxPolicyFullRefill/time.Millisecond) + 1,
			int64(0),
		}},
		{"数值是浮点", []any{float64(1), float64(0), float64(1)}},
		{"返回的不是数组", map[string]any{"allowed": int64(1)}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			status := &statusFake{}
			limiter := mustRedisTokenBucket(t,
				&scriptExecutorFake{result: testCase.result},
				status,
				"starway:ratelimit:test",
			)

			decision, err := limiter.Evaluate(
				context.Background(),
				[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
			)
			if !errors.Is(err, errRedisProtocol) {
				t.Fatalf("应返回协议错误，实际为：%v", err)
			}
			if decision.Allowed {
				t.Fatal("非法返回绝不能放行")
			}
			if status.unavailableCount() != 1 || status.availableCount() != 0 {
				t.Fatalf(
					"非法返回应标记 unavailable：available=%d unavailable=%d",
					status.availableCount(),
					status.unavailableCount(),
				)
			}
		})
	}
}

// TestRedisTokenBucketMarksUnavailableOnFailure 验证执行失败标记不可用并返回错误。
func TestRedisTokenBucketMarksUnavailableOnFailure(t *testing.T) {
	status := &statusFake{}
	executor := &scriptExecutorFake{err: errors.New("redis 连接被拒绝")}
	limiter := mustRedisTokenBucket(t, executor, status, "starway:ratelimit:test")

	decision, err := limiter.Evaluate(
		context.Background(),
		[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
	)
	if err == nil {
		t.Fatal("执行失败应返回错误，由编排层转成本地判定")
	}
	if decision.Allowed {
		t.Fatal("执行失败绝不能放行")
	}
	if status.unavailableCount() != 1 || status.availableCount() != 0 {
		t.Fatalf(
			"执行失败应标记 unavailable：available=%d unavailable=%d",
			status.availableCount(),
			status.unavailableCount(),
		)
	}
}

// TestRedisTokenBucketCanceledContextKeepsStatus 验证请求取消不算依赖故障。
func TestRedisTokenBucketCanceledContextKeepsStatus(t *testing.T) {
	status := &statusFake{}
	executor := &scriptExecutorFake{err: context.Canceled}
	limiter := mustRedisTokenBucket(t, executor, status, "starway:ratelimit:test")

	ctx, cancel := context.WithCancel(context.Background())
	executor.onCall = cancel

	decision, err := limiter.Evaluate(
		ctx,
		[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回上下文错误，实际为：%v", err)
	}
	if decision.Allowed {
		t.Fatal("上下文取消时绝不能放行")
	}
	if status.unavailableCount() != 0 {
		t.Fatalf(
			"请求被取消不代表 Redis 故障，不应标记不可用，实际标记 %d 次",
			status.unavailableCount(),
		)
	}
}

// TestRedisTokenBucketConstructorValidation 验证装配错误在构造期暴露。
//
// 非法命名空间与空执行器都不能构造出"看起来可用"的对象：一个会带着坏前缀建键，
// 另一个会在运行期被当成 Redis 故障悄悄降级。
func TestRedisTokenBucketConstructorValidation(t *testing.T) {
	status := &statusFake{}
	executor := &scriptExecutorFake{}

	cases := []struct {
		name      string
		executor  redis.Scripter
		namespace string
	}{
		{"没有执行器", nil, "starway:ratelimit:test"},
		{"命名空间为空", executor, ""},
		{"命名空间只有空白", executor, "   "},
		{"命名空间含非法字符", executor, "starway/ratelimit"},
		{"命名空间超长", executor, strings.Repeat("n", namespaceMaxLength+1)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			limiter, err := NewRedisTokenBucket(
				testCase.executor,
				status,
				testCase.namespace,
			)
			if err == nil {
				t.Fatal("装配错误必须返回错误")
			}
			if limiter != nil {
				t.Fatal("装配失败时不得返回可用的限流器")
			}
		})
	}

	if status.unavailableCount() != 0 || status.availableCount() != 0 {
		t.Fatalf(
			"构造失败不是 Redis 故障，不应改动健康状态：available=%d unavailable=%d",
			status.availableCount(),
			status.unavailableCount(),
		)
	}

	// 合法参数应构造成功，并且已经按校验后的前缀保存命名空间。
	limiter, err := NewRedisTokenBucket(executor, status, "  starway:ratelimit:test  ")
	if err != nil {
		t.Fatalf("合法参数应构造成功：%v", err)
	}
	if limiter.namespace != "starway:ratelimit:test" {
		t.Fatalf("命名空间应去掉首尾空白，实际为 %q", limiter.namespace)
	}
}

// TestRedisTokenBucketNilReceiverIsConfigError 验证空指针接收者是配置错误。
//
// 它必须以参数错误上报，而不是 ErrRateLimitUnavailable：后者会让编排层把它当成
// Redis 故障降级成本地限流，把一个装配缺陷永远藏起来。
func TestRedisTokenBucketNilReceiverIsConfigError(t *testing.T) {
	status := &statusFake{}
	limiter := (*RedisTokenBucket)(nil)

	decision, err := limiter.Evaluate(
		context.Background(),
		[]Bucket{testBucket("login:ip:hash", 5, time.Minute, 1)},
	)
	if !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("应返回 ErrInvalidBucket，实际为：%v", err)
	}
	if decision.Allowed {
		t.Fatal("无法判定时绝不能放行")
	}
	if status.unavailableCount() != 0 {
		t.Fatalf("装配缺陷不应改动健康状态，实际标记 %d 次", status.unavailableCount())
	}
}

// TestRedisTokenBucketRejectsInvalidBucket 验证非法参数不触达 Redis。
func TestRedisTokenBucketRejectsInvalidBucket(t *testing.T) {
	executor := &scriptExecutorFake{result: []any{int64(1), int64(0), int64(1)}}
	limiter := mustRedisTokenBucket(t, executor, nil, "starway:ratelimit:test")

	_, err := limiter.Evaluate(
		context.Background(),
		[]Bucket{testBucket("login:ip:hash", 1, time.Minute, 2)},
	)
	if !errors.Is(err, ErrInvalidBucket) {
		t.Fatalf("应返回 ErrInvalidBucket，实际为：%v", err)
	}
	if executor.callCount() != 0 {
		t.Fatalf("非法参数不得触达 Redis，实际调用 %d 次", executor.callCount())
	}
}

// TestRedisTokenBucketStateTTL 验证状态键 TTL 覆盖满桶恢复时间并有安全余量。
func TestRedisTokenBucketStateTTL(t *testing.T) {
	cases := []struct {
		name     string
		policy   BucketPolicy
		expected int64
	}{
		{
			name: "余量下限生效",
			policy: BucketPolicy{
				Capacity:    30,
				RefillEvery: 2 * time.Second,
				Cost:        1,
			},
			expected: 120000,
		},
		{
			// 满桶恢复 10 分钟，余量取其五分之一（2 分钟），TTL 共 12 分钟。
			name: "余量按比例",
			policy: BucketPolicy{
				Capacity:    5,
				RefillEvery: 2 * time.Minute,
				Cost:        1,
			},
			expected: 720000,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ttl := stateTTLMilliseconds(testCase.policy)
			if ttl != testCase.expected {
				t.Fatalf("TTL 应为 %d 毫秒，实际为 %d", testCase.expected, ttl)
			}
			if ttl <= fullRefillMilliseconds(testCase.policy) {
				t.Fatal("TTL 必须严格覆盖满桶恢复时间")
			}
		})
	}
}

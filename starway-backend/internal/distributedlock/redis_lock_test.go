package distributedlock

import (
	"bytes"           // 换算固定随机源对应的持有者标识。
	"context"         // 断言上下文取消与超时的分类行为。
	"crypto/rand"     // 并发用例沿用生产默认随机源。
	"encoding/base64" // 计算已知持有者标识。
	"encoding/json"   // 断言序列化结果同样不暴露租约内部信息。
	"errors"          // 构造并断言稳定错误。
	"fmt"             // 验证格式化输出不泄露租约内部信息。
	"io"              // 定义可控随机源与构造短读。
	"strconv"         // 构造期望的毫秒 TTL 参数。
	"strings"         // 构造边界长度与断言文本内容。
	"sync"            // 并发用例与并发安全替身。
	"testing"         // 编写单元测试。
	"time"            // 构造租期并断言 TTL。

	"github.com/redis/go-redis/v9" // 构造假执行器返回的命令对象。
)

const (
	// 单测使用的命名空间与资源名，都不含凭据、对象键或生产前缀。
	testLockNamespace = "starway:g8:test:locks:v1"

	testLockResource = "orphan-cleanup-test"

	// 假执行器哨兵：任何格式化或错误文本出现它，都说明客户端内部状态被输出。
	testLockExecutorSecret = "redis://lock-user:lock-pass@lock-host:6379"

	// 固定随机源图案，用于换算已知的 43 字符持有者标识。
	testLockOwnerByte = 0x2a

	// 持有者标识的固定长度字符数（32 字节无填充 Base64URL）。
	testLockOwnerLength = 43
)

// testLockOwner 返回固定 32 字节图案对应的持有者标识。
func testLockOwner() string {

	return base64.RawURLEncoding.EncodeToString(
		bytes.Repeat([]byte{testLockOwnerByte}, lockOwnerBytes),
	)
}

// testLockFullKey 返回给定资源的完整锁键。
func testLockFullKey(namespace string, resource string) string {

	return namespace + ":" + resource
}

// repeatingLockRandom 是并发安全的确定性随机源：每次读取都返回同一段固定图案。
type repeatingLockRandom struct {
	pattern []byte
}

// Read 用固定图案填满 p。
func (r repeatingLockRandom) Read(p []byte) (int, error) {

	if len(p) == 0 {
		return 0, nil
	}

	for index := range p {
		p[index] = r.pattern[index%len(r.pattern)]
	}

	return len(p), nil
}

// failingLockRandom 是读取即失败的随机源，用来证明校验发生在访问随机源之前。
type failingLockRandom struct {
	err error
}

// Read 直接返回故障。
func (r failingLockRandom) Read(p []byte) (int, error) {

	return 0, r.err
}

// shortLockRandom 每次只返回固定长度的字节，用来覆盖短读。
type shortLockRandom struct {
	length int
}

// Read 只写入 length 个字节就报告读取结束，用来覆盖源在读取过程中结束。
func (r shortLockRandom) Read(p []byte) (int, error) {

	limit := r.length
	if limit > len(p) {
		limit = len(p)
	}

	for index := 0; index < limit; index++ {
		p[index] = testLockOwnerByte
	}

	if limit >= len(p) {
		return limit, nil
	}

	return limit, io.EOF
}

// fakeLockExecutor 是并发安全的假执行器：记录收到的键、值、租期与脚本参数，
// 并返回可配置的结果，核心断言全部落在这些记录上。
type fakeLockExecutor struct {
	secret string

	mutex sync.Mutex

	setNXKeys   []string
	setNXValues []string
	setNXTTLs   []time.Duration

	scriptKeys  [][]string
	scriptArgs  [][]string
	scriptTexts []string

	evalCalls    int
	evalShaCalls int
	scriptLoads  int

	setNXResult bool
	setNXErr    error

	scriptReply interface{}
	scriptErr   error

	noScriptOnce bool
}

// String 让任何试图打印执行器的格式化或错误文本都暴露哨兵。
func (e *fakeLockExecutor) String() string {

	return e.secret
}

// SetNX 记录参数并返回配置的结果。
func (e *fakeLockExecutor) SetNX(
	ctx context.Context,
	key string,
	value interface{},
	expiration time.Duration,
) *redis.BoolCmd {

	e.mutex.Lock()
	e.setNXKeys = append(e.setNXKeys, key)
	e.setNXValues = append(e.setNXValues, fmt.Sprint(value))
	e.setNXTTLs = append(e.setNXTTLs, expiration)
	result := e.setNXResult
	failure := e.setNXErr
	e.mutex.Unlock()

	return redis.NewBoolResult(result, failure)
}

// Eval 记录调用并返回配置的脚本回复。
func (e *fakeLockExecutor) Eval(
	ctx context.Context,
	script string,
	keys []string,
	args ...interface{},
) *redis.Cmd {

	e.mutex.Lock()
	e.evalCalls++
	e.scriptTexts = append(e.scriptTexts, script)
	e.recordScriptLocked(keys, args)
	e.mutex.Unlock()

	return e.scriptCommand(ctx)
}

// EvalSha 记录调用并返回配置的脚本回复，可选地先返回一次 NOSCRIPT。
func (e *fakeLockExecutor) EvalSha(
	ctx context.Context,
	sha1 string,
	keys []string,
	args ...interface{},
) *redis.Cmd {

	e.mutex.Lock()
	e.evalShaCalls++
	e.recordScriptLocked(keys, args)
	noScript := e.noScriptOnce
	e.noScriptOnce = false
	e.mutex.Unlock()

	if noScript {
		command := redis.NewCmd(ctx)
		command.SetErr(redis.ErrNoScript)

		return command
	}

	return e.scriptCommand(ctx)
}

// EvalRO 与 Eval 等价：组件不使用只读脚本路径。
func (e *fakeLockExecutor) EvalRO(
	ctx context.Context,
	script string,
	keys []string,
	args ...interface{},
) *redis.Cmd {

	return e.Eval(ctx, script, keys, args...)
}

// EvalShaRO 与 EvalSha 等价：组件不使用只读脚本路径。
func (e *fakeLockExecutor) EvalShaRO(
	ctx context.Context,
	sha1 string,
	keys []string,
	args ...interface{},
) *redis.Cmd {

	return e.EvalSha(ctx, sha1, keys, args...)
}

// ScriptExists 记录调用：组件必须只走 Run，不显式探测脚本缓存。
func (e *fakeLockExecutor) ScriptExists(
	ctx context.Context,
	hashes ...string,
) *redis.BoolSliceCmd {

	e.mutex.Lock()
	e.scriptLoads++
	e.mutex.Unlock()

	return redis.NewBoolSliceResult([]bool{true}, nil)
}

// ScriptLoad 记录调用：组件必须只走 Run，不显式加载脚本。
func (e *fakeLockExecutor) ScriptLoad(
	ctx context.Context,
	script string,
) *redis.StringCmd {

	e.mutex.Lock()
	e.scriptLoads++
	e.mutex.Unlock()

	return redis.NewStringResult("", nil)
}

// recordScriptLocked 记录一次脚本调用的键与参数，调用方必须已持有互斥锁。
func (e *fakeLockExecutor) recordScriptLocked(keys []string, args []interface{}) {

	keyCopy := append([]string(nil), keys...)
	argCopies := make([]string, 0, len(args))
	for _, arg := range args {
		argCopies = append(argCopies, fmt.Sprint(arg))
	}

	e.scriptKeys = append(e.scriptKeys, keyCopy)
	e.scriptArgs = append(e.scriptArgs, argCopies)
}

// scriptCommand 按配置构造脚本回复命令。
func (e *fakeLockExecutor) scriptCommand(ctx context.Context) *redis.Cmd {

	e.mutex.Lock()
	reply := e.scriptReply
	failure := e.scriptErr
	e.mutex.Unlock()

	command := redis.NewCmd(ctx)

	if failure != nil {
		command.SetErr(failure)
	} else if reply != nil {
		command.SetVal(reply)
	}

	return command
}

// setNXSnapshot 返回 SetNX 收到的参数副本。
func (e *fakeLockExecutor) setNXSnapshot() (keys []string, values []string, ttls []time.Duration) {

	e.mutex.Lock()
	defer e.mutex.Unlock()

	keys = append([]string(nil), e.setNXKeys...)
	values = append([]string(nil), e.setNXValues...)
	ttls = append([]time.Duration(nil), e.setNXTTLs...)

	return keys, values, ttls
}

// scriptSnapshot 返回脚本调用记录与调用计数副本。
func (e *fakeLockExecutor) scriptSnapshot() (
	keys [][]string,
	args [][]string,
	texts []string,
	evalCalls int,
	evalShaCalls int,
	scriptLoads int,
) {

	e.mutex.Lock()
	defer e.mutex.Unlock()

	keys = append([][]string(nil), e.scriptKeys...)
	args = append([][]string(nil), e.scriptArgs...)
	texts = append([]string(nil), e.scriptTexts...)

	return keys, args, texts, e.evalCalls, e.evalShaCalls, e.scriptLoads
}

// fakeLockStatus 是并发安全的健康状态假对象，只统计标记次数。
type fakeLockStatus struct {
	mutex sync.Mutex

	availableCalls   int
	unavailableCalls int
}

// MarkAvailable 记录一次可用标记。
func (s *fakeLockStatus) MarkAvailable() {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.availableCalls++
}

// MarkUnavailable 记录一次不可用标记。
func (s *fakeLockStatus) MarkUnavailable() {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.unavailableCalls++
}

// counts 返回可用与不可用标记次数。
func (s *fakeLockStatus) counts() (available int, unavailable int) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.availableCalls, s.unavailableCalls
}

// newAcquiringExecutor 返回默认可获取成功、脚本回复为整数 1 的假执行器。
func newAcquiringExecutor() *fakeLockExecutor {

	return &fakeLockExecutor{
		secret:      testLockExecutorSecret,
		setNXResult: true,
		scriptReply: int64(1),
	}
}

// newTestLock 构造使用固定随机源的锁，便于断言已知的持有者标识。
func newTestLock(t *testing.T, executor RedisLockExecutor, status RedisStatusReporter) *RedisLeaseLock {

	t.Helper()

	lock, err := NewRedisLeaseLock(executor, testLockNamespace, status)
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	lock.random = repeatingLockRandom{pattern: bytes.Repeat([]byte{testLockOwnerByte}, lockOwnerBytes)}

	return lock
}

// requireAcquired 断言获取成功并返回租约。
func requireAcquired(
	t *testing.T,
	lock *RedisLeaseLock,
	resource string,
	ttl time.Duration,
) *Lease {

	t.Helper()

	result, err := lock.TryAcquire(context.Background(), resource, ttl)
	if err != nil {
		t.Fatalf("获取租约失败：%v", err)
	}

	if !result.Acquired || result.Lease == nil {
		t.Fatalf("期望获取成功，实际 %+v", result)
	}

	return result.Lease
}

// requireIdleStatus 断言健康状态假对象从未被标记。
func requireIdleStatus(t *testing.T, status *fakeLockStatus, scene string) {

	t.Helper()

	available, unavailable := status.counts()
	if available != 0 || unavailable != 0 {
		t.Fatalf("%s 不得改变健康状态，实际 available=%d unavailable=%d", scene, available, unavailable)
	}
}

// ---------------------------------------------------------------------------
// 12.1 构造与参数
// ---------------------------------------------------------------------------

// TestRedisLeaseLock_NewRedisLeaseLock_AcceptsValidExecutor 覆盖矩阵 12.1.1：
// 合法执行器、默认命名空间与 nil 健康上报都可构造，且构造过程零 Redis 调用。
func TestRedisLeaseLock_NewRedisLeaseLock_AcceptsValidExecutor(t *testing.T) {

	executor := newAcquiringExecutor()

	lock, err := NewRedisLeaseLock(executor, DefaultNamespace)
	if err != nil {
		t.Fatalf("不传健康上报也应构造成功：%v", err)
	}

	if lock == nil {
		t.Fatal("合法参数必须返回非空锁")
	}

	withNilStatus, err := NewRedisLeaseLock(executor, DefaultNamespace, nil)
	if err != nil {
		t.Fatalf("显式 nil 健康上报也应构造成功：%v", err)
	}

	if withNilStatus == nil {
		t.Fatal("显式 nil 健康上报必须返回非空锁")
	}

	// 边界：128 字节命名空间合法。
	if _, err := NewRedisLeaseLock(executor, strings.Repeat("a", 128)); err != nil {
		t.Fatalf("128 字节命名空间应当合法：%v", err)
	}

	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != 0 {
		t.Fatalf("构造函数不得访问 Redis，实际收到键：%v", keys)
	}

	_, _, _, evalCalls, evalShaCalls, scriptLoads := executor.scriptSnapshot()
	if evalCalls != 0 || evalShaCalls != 0 || scriptLoads != 0 {
		t.Fatalf("构造函数不得执行脚本：eval=%d evalsha=%d load=%d", evalCalls, evalShaCalls, scriptLoads)
	}
}

// TestRedisLeaseLock_Defaults_AreFrozen 断言公开默认值与本卡冻结设计一致。
func TestRedisLeaseLock_Defaults_AreFrozen(t *testing.T) {

	if DefaultNamespace != "starway:g8:locks:v1" {
		t.Fatalf("默认命名空间不符合冻结设计：%q", DefaultNamespace)
	}

	if DefaultLeaseTTL != 2*time.Minute {
		t.Fatalf("默认租期不符合冻结设计：%v", DefaultLeaseTTL)
	}

	if DefaultRenewInterval != 30*time.Second {
		t.Fatalf("默认续租间隔不符合冻结设计：%v", DefaultRenewInterval)
	}

	if _, err := NewRedisLeaseLock(newAcquiringExecutor(), DefaultNamespace); err != nil {
		t.Fatalf("默认命名空间必须通过校验：%v", err)
	}
}

// TestRedisLeaseLock_NewRedisLeaseLock_RejectsNilExecutor 覆盖矩阵 12.1.2 的 nil 执行器分支。
func TestRedisLeaseLock_NewRedisLeaseLock_RejectsNilExecutor(t *testing.T) {

	lock, err := NewRedisLeaseLock(nil, DefaultNamespace)
	if !errors.Is(err, ErrInvalidLockConfig) {
		t.Fatalf("nil 执行器必须返回参数错误，实际：%v", err)
	}

	if lock != nil {
		t.Fatal("参数非法时不得返回锁")
	}
}

// TestRedisLeaseLock_NewRedisLeaseLock_RejectsInvalidNamespace 覆盖矩阵 12.1.2 的命名空间分支。
func TestRedisLeaseLock_NewRedisLeaseLock_RejectsInvalidNamespace(t *testing.T) {

	cases := []struct {
		name      string
		namespace string
	}{
		{"空字符串", ""},
		{"只有空白", "   "},
		{"超长 129 字节", strings.Repeat("a", 129)},
		{"含空格", "starway g8 locks"},
		{"含制表符", "starway\tg8"},
		{"含换行", "starway\ng8"},
		{"含回车", "starway\rg8"},
		{"含斜杠", "starway/g8"},
		{"含反斜杠", `starway\g8`},
		{"含通配符星号", "starway*g8"},
		{"含问号", "starway?g8"},
		{"含方括号", "starway[0]"},
		{"含点号", "starway.g8"},
		{"非 ASCII", "星路:g8"},
		{"首尾有空白", " starway:g8 "},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()

			lock, err := NewRedisLeaseLock(executor, testCase.namespace)
			if !errors.Is(err, ErrInvalidLockConfig) {
				t.Fatalf("非法命名空间 %q 必须返回参数错误，实际：%v", testCase.namespace, err)
			}

			if lock != nil {
				t.Fatal("参数非法时不得返回锁")
			}

			keys, _, _ := executor.setNXSnapshot()
			if len(keys) != 0 {
				t.Fatalf("参数校验不得访问 Redis，实际收到键：%v", keys)
			}
		})
	}
}

// TestRedisLeaseLock_TryAcquire_NilAndZeroReceiverAreRejectedSafely 覆盖矩阵 12.1.3。
func TestRedisLeaseLock_TryAcquire_NilAndZeroReceiverAreRejectedSafely(t *testing.T) {

	receivers := []struct {
		name string
		lock *RedisLeaseLock
	}{
		{"nil 接收者", nil},
		{"零值接收者", &RedisLeaseLock{}},
	}

	for _, testCase := range receivers {
		t.Run(testCase.name, func(t *testing.T) {

			result, err := testCase.lock.TryAcquire(
				context.Background(),
				testLockResource,
				DefaultLeaseTTL,
			)

			if !errors.Is(err, ErrInvalidLockConfig) {
				t.Fatalf("不可用接收者必须返回参数错误，实际：%v", err)
			}

			if result.Acquired || result.Lease != nil {
				t.Fatalf("不可用接收者不得返回租约：%+v", result)
			}
		})
	}
}

// TestRedisLeaseLock_TryAcquire_RejectsInvalidResource 覆盖矩阵 12.1.4 的资源分支，
// 同时覆盖 12.1.5：参数错误发生在随机源与 Redis 之前（随机源是读取即失败的替身，
// 若被访问会返回 ErrLockUnavailable 而不是参数错误）。
func TestRedisLeaseLock_TryAcquire_RejectsInvalidResource(t *testing.T) {

	cases := []struct {
		name     string
		resource string
	}{
		{"空字符串", ""},
		{"只有空白", " "},
		{"超长 129 字节", strings.Repeat("r", 129)},
		{"含空格", "orphan cleanup"},
		{"含制表符", "orphan\tcleanup"},
		{"含换行", "orphan\ncleanup"},
		{"含斜杠", "orphan/cleanup"},
		{"含反斜杠", `orphan\cleanup`},
		{"含通配符星号", "orphan*cleanup"},
		{"含问号", "orphan?cleanup"},
		{"含方括号", "orphan[0]"},
		{"非 ASCII", "孤儿清理"},
		{"首尾有空白", " orphan-cleanup "},
		{"含逗号", "orphan,cleanup"},
		{"含百分号", "orphan%cleanup"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)

			// 读取即失败的随机源：只要参数校验真的在访问随机源之前完成，
			// 就绝不会出现随机源故障的稳定错误。
			lock.random = failingLockRandom{err: errors.New("随机源不应被访问")}

			result, err := lock.TryAcquire(
				context.Background(),
				testCase.resource,
				DefaultLeaseTTL,
			)

			if !errors.Is(err, ErrInvalidLockConfig) {
				t.Fatalf("非法资源名 %q 必须返回参数错误，实际：%v", testCase.resource, err)
			}

			if errors.Is(err, ErrLockUnavailable) {
				t.Fatal("参数校验必须先于随机源访问")
			}

			if result.Acquired || result.Lease != nil {
				t.Fatalf("参数非法时不得返回租约：%+v", result)
			}

			keys, _, _ := executor.setNXSnapshot()
			if len(keys) != 0 {
				t.Fatalf("参数校验不得访问 Redis，实际收到键：%v", keys)
			}

			requireIdleStatus(t, status, "参数校验失败")
		})
	}
}

// TestRedisLeaseLock_TryAcquire_RejectsInvalidTTL 覆盖矩阵 12.1.4 的租期分支。
func TestRedisLeaseLock_TryAcquire_RejectsInvalidTTL(t *testing.T) {

	cases := []struct {
		name string
		ttl  time.Duration
	}{
		{"零租期", 0},
		{"负租期", -time.Second},
		{"亚毫秒租期", 500 * time.Microsecond},
		{"超过 24 小时", 24*time.Hour + time.Millisecond},
		{"远超 24 小时", 48 * time.Hour},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)

			result, err := lock.TryAcquire(context.Background(), testLockResource, testCase.ttl)

			if !errors.Is(err, ErrInvalidLockConfig) {
				t.Fatalf("非法租期 %v 必须返回参数错误，实际：%v", testCase.ttl, err)
			}

			if result.Acquired || result.Lease != nil {
				t.Fatalf("参数非法时不得返回租约：%+v", result)
			}

			keys, _, _ := executor.setNXSnapshot()
			if len(keys) != 0 {
				t.Fatalf("参数校验不得访问 Redis，实际收到键：%v", keys)
			}

			requireIdleStatus(t, status, "参数校验失败")
		})
	}
}

// TestRedisLeaseLock_TryAcquire_AcceptsTTLBoundaries 覆盖矩阵 12.1.4 的租期边界。
func TestRedisLeaseLock_TryAcquire_AcceptsTTLBoundaries(t *testing.T) {

	for _, ttl := range []time.Duration{time.Millisecond, 24 * time.Hour} {
		t.Run(ttl.String(), func(t *testing.T) {

			executor := newAcquiringExecutor()
			lock := newTestLock(t, executor, nil)

			if _, err := lock.TryAcquire(context.Background(), testLockResource, ttl); err != nil {
				t.Fatalf("边界租期 %v 应当合法：%v", ttl, err)
			}

			_, _, ttls := executor.setNXSnapshot()
			if len(ttls) != 1 || ttls[0] != ttl {
				t.Fatalf("应当把调用方租期原样交给执行器：%v", ttls)
			}
		})
	}
}

// TestRedisLeaseLock_TryAcquire_RejectsNilContext 覆盖矩阵 12.1.5 的上下文分支。
func TestRedisLeaseLock_TryAcquire_RejectsNilContext(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)

	// 显式传 nil 上下文是本用例要覆盖的非法输入。
	result, err := lock.TryAcquire(nil, testLockResource, DefaultLeaseTTL)

	if !errors.Is(err, ErrInvalidLockConfig) {
		t.Fatalf("nil 上下文必须返回参数错误，实际：%v", err)
	}

	if result.Acquired || result.Lease != nil {
		t.Fatalf("参数非法时不得返回租约：%+v", result)
	}

	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != 0 {
		t.Fatalf("参数校验不得访问 Redis，实际收到键：%v", keys)
	}

	requireIdleStatus(t, status, "参数校验失败")
}

// TestRedisLeaseLock_TryAcquire_KeyFormatIsExact 覆盖矩阵 12.1.6：完整键格式准确，
// 且不做静默 Trim 或改写。
func TestRedisLeaseLock_TryAcquire_KeyFormatIsExact(t *testing.T) {

	namespace := "starway:g8:test:locks:v2"
	executor := newAcquiringExecutor()
	lock, err := NewRedisLeaseLock(executor, namespace, &fakeLockStatus{})
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	lock.random = repeatingLockRandom{pattern: bytes.Repeat([]byte{testLockOwnerByte}, lockOwnerBytes)}

	resource := "orphan-cleanup:ab12cd"
	if _, err := lock.TryAcquire(context.Background(), resource, DefaultLeaseTTL); err != nil {
		t.Fatalf("获取租约失败：%v", err)
	}

	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != 1 {
		t.Fatalf("期望一次 SET NX，实际：%v", keys)
	}

	if want := namespace + ":" + resource; keys[0] != want {
		t.Fatalf("锁键格式不符：期望 %q 实际 %q", want, keys[0])
	}
}

// ---------------------------------------------------------------------------
// 12.2 获取
// ---------------------------------------------------------------------------

// TestRedisLeaseLock_TryAcquire_SuccessStoresOwnerAndKey 覆盖矩阵 12.2.1 与结果不变量。
func TestRedisLeaseLock_TryAcquire_SuccessStoresOwnerAndKey(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)

	result, err := lock.TryAcquire(context.Background(), testLockResource, DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("获取租约失败：%v", err)
	}

	// 不变量：获取成功时 Acquired=true、Lease 非空、error=nil。
	if !result.Acquired {
		t.Fatal("获取成功必须满足 Acquired=true")
	}

	if result.Lease == nil {
		t.Fatal("获取成功必须满足 Lease!=nil")
	}

	owner := result.Lease.owner
	if len(owner) != testLockOwnerLength {
		t.Fatalf("持有者标识必须是 %d 字符，实际 %d：%q", testLockOwnerLength, len(owner), owner)
	}

	if owner != testLockOwner() {
		t.Fatal("持有者标识必须来自随机源读取的 32 字节")
	}

	if result.Lease.lockKey != testLockFullKey(testLockNamespace, testLockResource) {
		t.Fatalf("租约必须保存完整锁键，实际：%q", result.Lease.lockKey)
	}

	keys, values, ttls := executor.setNXSnapshot()
	if len(keys) != 1 || keys[0] != testLockFullKey(testLockNamespace, testLockResource) {
		t.Fatalf("执行器收到的键不符：%v", keys)
	}

	if len(values) != 1 || values[0] != owner {
		t.Fatal("写入 Redis 的值必须是本次随机源生成的持有者标识")
	}

	if len(ttls) != 1 || ttls[0] != DefaultLeaseTTL {
		t.Fatalf("执行器收到的租期不符：%v", ttls)
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 0 {
		t.Fatalf("成功获取必须标记一次可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_TryAcquire_CompetingHolderIsNotAnError 覆盖矩阵 12.2.2。
func TestRedisLeaseLock_TryAcquire_CompetingHolderIsNotAnError(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.setNXResult = false

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)

	result, err := lock.TryAcquire(context.Background(), testLockResource, DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("正常竞争失败不得返回错误：%v", err)
	}

	// 不变量：竞争失败时 Acquired=false、Lease=nil、error=nil。
	if result.Acquired {
		t.Fatal("竞争失败必须满足 Acquired=false")
	}

	if result.Lease != nil {
		t.Fatal("竞争失败不得返回租约")
	}

	// 不重试、不睡眠：执行器只收到一次调用。
	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != 1 {
		t.Fatalf("竞争失败不得重试，实际调用 %d 次", len(keys))
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 0 {
		t.Fatalf("正常竞争失败必须标记一次可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_TryAcquire_UsesIndependentSecureOwners 覆盖矩阵 12.2.3：
// 两次获取使用不同的持有者标识，且都来自生产默认随机源。
func TestRedisLeaseLock_TryAcquire_UsesIndependentSecureOwners(t *testing.T) {

	executor := newAcquiringExecutor()
	lock, err := NewRedisLeaseLock(executor, testLockNamespace, &fakeLockStatus{})
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	// 不替换随机源：断言生产默认就是 crypto/rand.Reader。
	// 用 %T 比较具体类型而不是直接比较接口值：rand.Reader 的具体类型是内部结构体，
	// 直接比较会依赖它的可比较性。
	if lock.random == nil || fmt.Sprintf("%T", lock.random) != fmt.Sprintf("%T", rand.Reader) {
		t.Fatalf("生产默认随机源必须是 crypto/rand.Reader，实际 %T", lock.random)
	}

	first := requireAcquired(t, lock, "orphan-cleanup-test-a", DefaultLeaseTTL)
	second := requireAcquired(t, lock, "orphan-cleanup-test-b", DefaultLeaseTTL)

	if first.owner == second.owner {
		t.Fatal("两次获取必须使用不同持有者标识")
	}

	for _, lease := range []*Lease{first, second} {
		owner := lease.owner

		if len(owner) != testLockOwnerLength {
			t.Fatalf("持有者标识长度不符：%d", len(owner))
		}

		if strings.Trim(owner, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			t.Fatal("持有者标识必须是 URL 安全的 Base64 字符集")
		}
	}

	_, values, _ := executor.setNXSnapshot()
	if len(values) != 2 || values[0] == values[1] {
		t.Fatal("写入 Redis 的两次持有者标识必须不同")
	}
}

// TestRedisLeaseLock_TryAcquire_RandomSourceFailureSkipsRedis 覆盖矩阵 12.2.4。
func TestRedisLeaseLock_TryAcquire_RandomSourceFailureSkipsRedis(t *testing.T) {

	cases := []struct {
		name   string
		random io.Reader
	}{
		{"读取失败", failingLockRandom{err: errors.New("随机源故障")}},
		{"短读 31 字节", shortLockRandom{length: lockOwnerBytes - 1}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)
			lock.random = testCase.random

			result, err := lock.TryAcquire(context.Background(), testLockResource, DefaultLeaseTTL)

			if !errors.Is(err, ErrLockUnavailable) {
				t.Fatalf("随机源故障必须返回稳定错误，实际：%v", err)
			}

			if result.Acquired || result.Lease != nil {
				t.Fatalf("随机源故障不得返回租约：%+v", result)
			}

			keys, _, _ := executor.setNXSnapshot()
			if len(keys) != 0 {
				t.Fatalf("随机源故障不得访问 Redis，实际收到键：%v", keys)
			}

			requireIdleStatus(t, status, "随机源故障")
		})
	}
}

// TestRedisLeaseLock_TryAcquire_RedisFailureIsStableAndUnavailable 覆盖矩阵 12.2.5。
func TestRedisLeaseLock_TryAcquire_RedisFailureIsStableAndUnavailable(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.setNXErr = errors.New("dial " + testLockExecutorSecret + ": connection refused")

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)

	result, err := lock.TryAcquire(context.Background(), testLockResource, DefaultLeaseTTL)
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("Redis 故障必须返回稳定错误，实际：%v", err)
	}

	if result.Acquired || result.Lease != nil {
		t.Fatalf("Redis 故障绝不能返回租约：%+v", result)
	}

	forbidden := map[string]string{
		"连接串":  testLockExecutorSecret,
		"用户名":  "lock-user",
		"密码":   "lock-pass",
		"完整锁键": testLockFullKey(testLockNamespace, testLockResource),
		"资源名":  testLockResource,
		"命名空间": testLockNamespace,
	}

	for label, text := range forbidden {
		if strings.Contains(err.Error(), text) {
			t.Fatalf("错误文本不得包含%s：%v", label, err)
		}
	}

	available, unavailable := status.counts()
	if available != 0 || unavailable != 1 {
		t.Fatalf("Redis 故障必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_TryAcquire_CanceledContextSkipsRedis 覆盖矩阵 12.2.6。
func TestRedisLeaseLock_TryAcquire_CanceledContextSkipsRedis(t *testing.T) {

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	expired, expire := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer expire()

	cases := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"已取消", canceled, context.Canceled},
		{"已超时", expired, context.DeadlineExceeded},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)

			result, err := lock.TryAcquire(testCase.ctx, testLockResource, DefaultLeaseTTL)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("必须返回原上下文错误，实际：%v", err)
			}

			if result.Acquired || result.Lease != nil {
				t.Fatalf("上下文已完成不得返回租约：%+v", result)
			}

			keys, _, _ := executor.setNXSnapshot()
			if len(keys) != 0 {
				t.Fatalf("上下文已完成不得访问 Redis，实际收到键：%v", keys)
			}

			requireIdleStatus(t, status, "上下文已完成")
		})
	}
}

// TestRedisLeaseLock_TryAcquire_WrappedContextErrorMarksUnavailable 覆盖矩阵 12.2.7。
func TestRedisLeaseLock_TryAcquire_WrappedContextErrorMarksUnavailable(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.setNXErr = fmt.Errorf("redis: failed to dial: %w", context.DeadlineExceeded)

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)

	result, err := lock.TryAcquire(context.Background(), testLockResource, DefaultLeaseTTL)
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("调用方上下文仍有效时必须按 Redis 故障处理，实际：%v", err)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("不得把底层上下文错误透传给调用方")
	}

	if result.Acquired || result.Lease != nil {
		t.Fatalf("Redis 故障不得返回租约：%+v", result)
	}

	available, unavailable := status.counts()
	if available != 0 || unavailable != 1 {
		t.Fatalf("必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_TryAcquire_DoesNotKeepProcessLocalHolderState 覆盖矩阵 12.4.4：
// 组件不维护“本进程当前持锁”的共享状态，两次获取都真实访问 Redis。
func TestRedisLeaseLock_TryAcquire_DoesNotKeepProcessLocalHolderState(t *testing.T) {

	executor := newAcquiringExecutor()

	firstLock, err := NewRedisLeaseLock(executor, testLockNamespace, &fakeLockStatus{})
	if err != nil {
		t.Fatalf("构造第一个锁失败：%v", err)
	}

	secondLock, err := NewRedisLeaseLock(executor, testLockNamespace, &fakeLockStatus{})
	if err != nil {
		t.Fatalf("构造第二个锁失败：%v", err)
	}

	first := requireAcquired(t, firstLock, testLockResource, DefaultLeaseTTL)
	second := requireAcquired(t, secondLock, testLockResource, DefaultLeaseTTL)

	if first == second {
		t.Fatal("两次获取必须返回各自的租约")
	}

	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != 2 {
		t.Fatalf("组件不得用进程内状态短路，实际 SET NX 调用 %d 次", len(keys))
	}
}

// ---------------------------------------------------------------------------
// 12.3 续租与释放
// ---------------------------------------------------------------------------

// TestRedisLeaseLock_LeaseRenew_ExtendsOwnLeaseWhenScriptReturnsOne 覆盖矩阵 12.3.1。
func TestRedisLeaseLock_LeaseRenew_ExtendsOwnLeaseWhenScriptReturnsOne(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	extended, err := lease.Renew(context.Background(), 90*time.Second)
	if err != nil {
		t.Fatalf("续租成功不得返回错误：%v", err)
	}

	if !extended {
		t.Fatal("脚本返回 1 时必须返回 true")
	}

	keys, args, _, evalCalls, evalShaCalls, scriptLoads := executor.scriptSnapshot()
	if len(keys) != 1 || len(keys[0]) != 1 {
		t.Fatalf("续租脚本必须只带一个键，实际：%v", keys)
	}

	if keys[0][0] != testLockFullKey(testLockNamespace, testLockResource) {
		t.Fatal("续租 KEYS[1] 必须是租约保存的完整锁键")
	}

	if len(args) != 1 || len(args[0]) != 2 {
		t.Fatalf("续租必须传两个参数，实际：%v", args)
	}

	if args[0][0] != testLockOwner() {
		t.Fatal("续租 ARGV[1] 必须是租约保存的持有者标识")
	}

	if args[0][1] != strconv.FormatInt((90*time.Second).Milliseconds(), 10) {
		t.Fatalf("续租 ARGV[2] 必须是整数毫秒 TTL，实际：%q", args[0][1])
	}

	if args[0][1] != "90000" {
		t.Fatalf("90 秒必须换算成 90000 毫秒，实际：%q", args[0][1])
	}

	if scriptLoads != 0 {
		t.Fatal("续租必须由驱动处理 EVALSHA 与回退，不显式加载脚本")
	}

	if evalCalls != 0 || evalShaCalls != 1 {
		t.Fatalf("首次续租必须只走 EVALSHA，实际 eval=%d evalsha=%d", evalCalls, evalShaCalls)
	}

	available, unavailable := status.counts()
	if available != 2 || unavailable != 0 {
		t.Fatalf("获取与续租各标记一次可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRenew_LostLeaseIsNotAnError 覆盖矩阵 12.3.2。
func TestRedisLeaseLock_LeaseRenew_LostLeaseIsNotAnError(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.scriptReply = int64(0)

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	extended, err := lease.Renew(context.Background(), DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("租约已丢失不得返回错误：%v", err)
	}

	if extended {
		t.Fatal("脚本返回 0 时必须返回 false")
	}

	available, unavailable := status.counts()
	if available != 2 || unavailable != 0 {
		t.Fatalf("租约丢失必须标记可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRenew_FallsBackToEvalAfterNoScript 覆盖矩阵 12.3.1 的驱动回退路径。
func TestRedisLeaseLock_LeaseRenew_FallsBackToEvalAfterNoScript(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.noScriptOnce = true

	lock := newTestLock(t, executor, &fakeLockStatus{})
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	extended, err := lease.Renew(context.Background(), DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("NOSCRIPT 回退后应当续租成功：%v", err)
	}

	if !extended {
		t.Fatal("回退到 EVAL 后必须返回 true")
	}

	keys, args, _, evalCalls, evalShaCalls, _ := executor.scriptSnapshot()
	if evalShaCalls != 1 || evalCalls != 1 {
		t.Fatalf("必须恰好一次 EVALSHA 加一次回退 EVAL，实际 evalsha=%d eval=%d", evalShaCalls, evalCalls)
	}

	if len(keys) != 2 || keys[0][0] != keys[1][0] {
		t.Fatalf("回退前后必须使用同一个锁键：%v", keys)
	}

	if len(args) != 2 || len(args[0]) != 2 || len(args[1]) != 2 {
		t.Fatalf("回退前后必须各传两个参数：%v", args)
	}

	if args[0][0] != args[1][0] || args[0][1] != args[1][1] {
		t.Fatalf("回退前后必须使用同一组参数：%v", args)
	}
}

// TestRedisLeaseLock_LeaseRenew_RejectsInvalidTTL 覆盖矩阵 12.3.6。
func TestRedisLeaseLock_LeaseRenew_RejectsInvalidTTL(t *testing.T) {

	cases := []struct {
		name string
		ttl  time.Duration
	}{
		{"零租期", 0},
		{"负租期", -time.Second},
		{"超过 24 小时", 24*time.Hour + time.Millisecond},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)
			lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

			extended, err := lease.Renew(context.Background(), testCase.ttl)
			if !errors.Is(err, ErrInvalidLockConfig) {
				t.Fatalf("非法续租租期必须返回参数错误，实际：%v", err)
			}

			if extended {
				t.Fatal("参数非法不得返回续租成功")
			}

			_, _, _, evalCalls, evalShaCalls, scriptLoads := executor.scriptSnapshot()
			if evalCalls != 0 || evalShaCalls != 0 || scriptLoads != 0 {
				t.Fatalf("非法租期必须脚本零调用：eval=%d evalsha=%d load=%d", evalCalls, evalShaCalls, scriptLoads)
			}

			available, unavailable := status.counts()
			if available != 1 || unavailable != 0 {
				t.Fatalf("参数错误不得改变健康状态，实际 available=%d unavailable=%d", available, unavailable)
			}
		})
	}
}

// TestRedisLeaseLock_LeaseRenew_RejectsProtocolReplies 覆盖矩阵 12.3.3。
func TestRedisLeaseLock_LeaseRenew_RejectsProtocolReplies(t *testing.T) {

	cases := []struct {
		name  string
		reply interface{}
		err   error
	}{
		{"字符串 1", "1", nil},
		{"字符串 0", "0", nil},
		{"空回复", nil, redis.Nil},
		{"负数 -1", int64(-1), nil},
		{"整数 2", int64(2), nil},
		{"浮点数", float64(1), nil},
		{"布尔真", true, nil},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			executor.scriptReply = testCase.reply
			executor.scriptErr = testCase.err

			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)
			lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

			extended, err := lease.Renew(context.Background(), DefaultLeaseTTL)
			if !errors.Is(err, ErrLockUnavailable) {
				t.Fatalf("协议错误必须返回稳定错误，实际：%v", err)
			}

			if extended {
				t.Fatal("协议错误不得返回续租成功")
			}

			available, unavailable := status.counts()
			if available != 1 || unavailable != 1 {
				t.Fatalf("协议错误必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
			}
		})
	}
}

// TestRedisLeaseLock_LeaseRenew_RedisFailureIsStable 覆盖矩阵 12.3.4。
func TestRedisLeaseLock_LeaseRenew_RedisFailureIsStable(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.scriptErr = errors.New("dial " + testLockExecutorSecret + ": connection refused")

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	extended, err := lease.Renew(context.Background(), DefaultLeaseTTL)
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("Redis 故障必须返回稳定错误，实际：%v", err)
	}

	if extended {
		t.Fatal("Redis 故障不得返回续租成功")
	}

	if strings.Contains(err.Error(), testLockExecutorSecret) {
		t.Fatal("错误文本不得泄露连接串")
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 1 {
		t.Fatalf("必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRenew_CanceledContextKeepsHealth 覆盖矩阵 12.3.5 的续租分支。
func TestRedisLeaseLock_LeaseRenew_CanceledContextKeepsHealth(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	extended, err := lease.Renew(canceled, DefaultLeaseTTL)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("必须返回原上下文错误，实际：%v", err)
	}

	if extended {
		t.Fatal("上下文已完成不得返回续租成功")
	}

	_, _, _, evalCalls, evalShaCalls, scriptLoads := executor.scriptSnapshot()
	if evalCalls != 0 || evalShaCalls != 0 || scriptLoads != 0 {
		t.Fatalf("上下文已完成必须脚本零调用：eval=%d evalsha=%d load=%d", evalCalls, evalShaCalls, scriptLoads)
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 0 {
		t.Fatalf("上下文取消不得改变健康状态，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRenew_NilLeaseIsRejectedSafely 覆盖矩阵 12.1.3 的租约分支。
func TestRedisLeaseLock_LeaseRenew_NilLeaseIsRejectedSafely(t *testing.T) {

	var lease *Lease

	extended, err := lease.Renew(context.Background(), DefaultLeaseTTL)
	if !errors.Is(err, ErrInvalidLockConfig) {
		t.Fatalf("nil 租约必须返回参数错误，实际：%v", err)
	}

	if extended {
		t.Fatal("nil 租约不得返回续租成功")
	}

	released, err := lease.Release(context.Background())
	if !errors.Is(err, ErrInvalidLockConfig) {
		t.Fatalf("nil 租约必须返回参数错误，实际：%v", err)
	}

	if released {
		t.Fatal("nil 租约不得返回释放成功")
	}
}

// TestRedisLeaseLock_LeaseRelease_DeletesOwnLockWhenScriptReturnsOne 覆盖矩阵 12.3.1 的释放分支。
func TestRedisLeaseLock_LeaseRelease_DeletesOwnLockWhenScriptReturnsOne(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	released, err := lease.Release(context.Background())
	if err != nil {
		t.Fatalf("释放成功不得返回错误：%v", err)
	}

	if !released {
		t.Fatal("脚本返回 1 时必须返回 true")
	}

	keys, args, _, _, evalShaCalls, scriptLoads := executor.scriptSnapshot()
	if len(keys) != 1 || len(keys[0]) != 1 {
		t.Fatalf("释放脚本必须只带一个键，实际：%v", keys)
	}

	if keys[0][0] != testLockFullKey(testLockNamespace, testLockResource) {
		t.Fatal("释放 KEYS[1] 必须是租约保存的完整锁键")
	}

	// 覆盖矩阵 12.3.7：释放脚本不接收 TTL。
	if len(args) != 1 || len(args[0]) != 1 {
		t.Fatalf("释放必须只传持有者标识，实际：%v", args)
	}

	if args[0][0] != testLockOwner() {
		t.Fatal("释放 ARGV[1] 必须是租约保存的持有者标识")
	}

	if evalShaCalls != 1 || scriptLoads != 0 {
		t.Fatalf("释放必须恰好一次 EVALSHA：evalsha=%d load=%d", evalShaCalls, scriptLoads)
	}

	available, unavailable := status.counts()
	if available != 2 || unavailable != 0 {
		t.Fatalf("获取与释放各标记一次可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRelease_RepeatedReleaseConsultsRedis 覆盖矩阵 12.3.2 与第十节：
// 重复释放仍由 Redis 当前状态决定，组件不在内存里短路。
func TestRedisLeaseLock_LeaseRelease_RepeatedReleaseConsultsRedis(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.scriptReply = int64(0)

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	for round := 0; round < 2; round++ {
		released, err := lease.Release(context.Background())
		if err != nil {
			t.Fatalf("第 %d 次释放不得返回错误：%v", round+1, err)
		}

		if released {
			t.Fatalf("第 %d 次释放必须返回 false", round+1)
		}
	}

	_, _, _, _, evalShaCalls, _ := executor.scriptSnapshot()
	if evalShaCalls != 2 {
		t.Fatalf("重复释放必须每次都询问 Redis，实际 EVALSHA %d 次", evalShaCalls)
	}

	available, unavailable := status.counts()
	if available != 3 || unavailable != 0 {
		t.Fatalf("获取与两次释放各标记一次可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRelease_RejectsProtocolReplies 覆盖矩阵 12.3.3 的释放分支。
func TestRedisLeaseLock_LeaseRelease_RejectsProtocolReplies(t *testing.T) {

	cases := []struct {
		name  string
		reply interface{}
		err   error
	}{
		{"字符串 1", "1", nil},
		{"空回复", nil, redis.Nil},
		{"负数 -1", int64(-1), nil},
		{"整数 2", int64(2), nil},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			executor := newAcquiringExecutor()
			executor.scriptReply = testCase.reply
			executor.scriptErr = testCase.err

			status := &fakeLockStatus{}
			lock := newTestLock(t, executor, status)
			lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

			released, err := lease.Release(context.Background())
			if !errors.Is(err, ErrLockUnavailable) {
				t.Fatalf("协议错误必须返回稳定错误，实际：%v", err)
			}

			if released {
				t.Fatal("协议错误不得返回释放成功")
			}

			available, unavailable := status.counts()
			if available != 1 || unavailable != 1 {
				t.Fatalf("协议错误必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
			}
		})
	}
}

// TestRedisLeaseLock_LeaseRelease_RedisFailureIsStable 覆盖矩阵 12.3.4 的释放分支。
func TestRedisLeaseLock_LeaseRelease_RedisFailureIsStable(t *testing.T) {

	executor := newAcquiringExecutor()
	executor.scriptErr = errors.New("dial " + testLockExecutorSecret + ": connection refused")

	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	released, err := lease.Release(context.Background())
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("Redis 故障必须返回稳定错误，实际：%v", err)
	}

	if released {
		t.Fatal("Redis 故障不得返回释放成功")
	}

	for _, hidden := range []string{testLockExecutorSecret, testLockResource, testLockNamespace} {
		if strings.Contains(err.Error(), hidden) {
			t.Fatalf("错误文本不得包含 %q：%v", hidden, err)
		}
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 1 {
		t.Fatalf("必须标记一次不可用，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_LeaseRelease_CanceledContextKeepsHealth 覆盖矩阵 12.3.5 的释放分支。
func TestRedisLeaseLock_LeaseRelease_CanceledContextKeepsHealth(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	released, err := lease.Release(canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("必须返回原上下文错误，实际：%v", err)
	}

	if released {
		t.Fatal("上下文已完成不得返回释放成功")
	}

	_, _, _, evalCalls, evalShaCalls, scriptLoads := executor.scriptSnapshot()
	if evalCalls != 0 || evalShaCalls != 0 || scriptLoads != 0 {
		t.Fatalf("上下文已完成必须脚本零调用：eval=%d evalsha=%d load=%d", evalCalls, evalShaCalls, scriptLoads)
	}

	available, unavailable := status.counts()
	if available != 1 || unavailable != 0 {
		t.Fatalf("上下文取消不得改变健康状态，实际 available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_Lease_CarriesOwnerOfItsOwnAcquire 覆盖矩阵 12.4.3 的语义补充：
// 每个租约只使用自己获取时得到的键与持有者，绝不串用其他租约的持有者。
func TestRedisLeaseLock_Lease_CarriesOwnerOfItsOwnAcquire(t *testing.T) {

	executor := newAcquiringExecutor()
	lock, err := NewRedisLeaseLock(executor, testLockNamespace, &fakeLockStatus{})
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	firstResource := "orphan-cleanup-test-a"
	secondResource := "orphan-cleanup-test-b"

	first := requireAcquired(t, lock, firstResource, DefaultLeaseTTL)
	second := requireAcquired(t, lock, secondResource, DefaultLeaseTTL)

	if _, err := first.Renew(context.Background(), DefaultLeaseTTL); err != nil {
		t.Fatalf("第一个租约续租失败：%v", err)
	}

	if _, err := second.Release(context.Background()); err != nil {
		t.Fatalf("第二个租约释放失败：%v", err)
	}

	if first.owner == second.owner {
		t.Fatal("两个租约必须携带各自的持有者标识")
	}

	keys, args, _, _, _, _ := executor.scriptSnapshot()
	if len(keys) != 2 || len(args) != 2 {
		t.Fatalf("期望两次脚本调用，实际键 %v 参数 %v", keys, args)
	}

	if keys[0][0] != testLockFullKey(testLockNamespace, firstResource) {
		t.Fatalf("第一个租约必须使用自己的锁键：%v", keys[0])
	}

	if args[0][0] != first.owner {
		t.Fatal("第一个租约必须使用自己的持有者标识")
	}

	if keys[1][0] != testLockFullKey(testLockNamespace, secondResource) {
		t.Fatalf("第二个租约必须使用自己的锁键：%v", keys[1])
	}

	if args[1][0] != second.owner {
		t.Fatal("第二个租约必须使用自己的持有者标识")
	}
}

// ---------------------------------------------------------------------------
// 12.3.8 与 12.4 的格式化和序列化保护
// ---------------------------------------------------------------------------

// TestRedisLeaseLock_FormattingNeverLeaksSecrets 覆盖矩阵 12.3.8：
// 已知持有者字符串在全部格式化结果里都不出现，完整锁键、资源名与客户端内部状态同样不出现。
func TestRedisLeaseLock_FormattingNeverLeaksSecrets(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}
	lock := newTestLock(t, executor, status)
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	owner := testLockOwner()
	fullKey := testLockFullKey(testLockNamespace, testLockResource)

	targets := []struct {
		name  string
		value interface{}
	}{
		{"租约指针", lease},
		{"租约值", *lease},
		{"获取结果值", AcquireResult{Acquired: true, Lease: lease}},
		{"获取结果指针", &AcquireResult{Acquired: true, Lease: lease}},
		{"nil 租约的获取结果", AcquireResult{}},
		{"nil 租约的获取结果指针", &AcquireResult{}},
	}

	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t", "%f"}

	forbidden := []string{
		owner,
		fullKey,
		testLockResource,
		testLockNamespace,
		testLockExecutorSecret,
		"lock-user",
		"lock-pass",
		"lock-host",
	}

	for _, target := range targets {
		for _, verb := range verbs {
			rendered := fmt.Sprintf(verb, target.value)

			for _, text := range forbidden {
				if strings.Contains(rendered, text) {
					t.Fatalf("格式化 %s（%s）泄露了 %q：%s", target.name, verb, text, rendered)
				}
			}

			if strings.Contains(rendered, "PANIC") {
				t.Fatalf("格式化 %s（%s）触发 panic：%s", target.name, verb, rendered)
			}
		}
	}
}

// TestRedisLeaseLock_JSONDoesNotExposeLease 覆盖矩阵 12.3.8 的序列化分支。
func TestRedisLeaseLock_JSONDoesNotExposeLease(t *testing.T) {

	executor := newAcquiringExecutor()
	lock := newTestLock(t, executor, &fakeLockStatus{})
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	encodedLease, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("租约序列化不得失败：%v", err)
	}

	encodedResult, err := json.Marshal(AcquireResult{Acquired: true, Lease: lease})
	if err != nil {
		t.Fatalf("结果序列化不得失败：%v", err)
	}

	forbidden := []string{
		testLockOwner(),
		testLockFullKey(testLockNamespace, testLockResource),
		testLockResource,
		testLockNamespace,
	}

	for name, payload := range map[string]string{
		"租约": string(encodedLease),
		"结果": string(encodedResult),
	} {
		for _, text := range forbidden {
			if strings.Contains(payload, text) {
				t.Fatalf("%s 序列化结果泄露了 %q：%s", name, text, payload)
			}
		}
	}
}

// TestRedisLeaseLock_NilLeaseFormattingDoesNotLeak 记录 nil 租约指针的格式化行为。
//
// Lease 的格式化是值接收者：这样租约值与租约指针都被覆盖，按值格式化不会逐字段
// 泄露。代价是 nil 指针会走 fmt 的 panic 恢复路径，输出里只有 fmt 自己的提示文本，
// 不含锁键、资源名、命名空间或持有者标识，也不会让程序崩溃。
func TestRedisLeaseLock_NilLeaseFormattingDoesNotLeak(t *testing.T) {

	var lease *Lease

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		rendered := fmt.Sprintf(verb, lease)

		for _, hidden := range []string{
			testLockOwner(),
			testLockFullKey(testLockNamespace, testLockResource),
			testLockResource,
			testLockNamespace,
		} {
			if strings.Contains(rendered, hidden) {
				t.Fatalf("nil 租约用 %s 格式化泄露了 %q：%s", verb, hidden, rendered)
			}
		}
	}
}

// TestRedisLeaseLock_ScriptsCompareOwnerBeforeMutating 是辅助审查用例（核心证明在集成用例）：
// 借助一次 NOSCRIPT 回退拿到组件真实下发的脚本源码，确认续租与释放都先比较持有者再操作，
// 释放脚本不接受 TTL 参数，也不存在无条件删除路径。
func TestRedisLeaseLock_ScriptsCompareOwnerBeforeMutating(t *testing.T) {

	executor := newAcquiringExecutor()
	lock := newTestLock(t, executor, &fakeLockStatus{})
	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	// 回退时驱动才会把脚本源码下发给 EVAL，同时顺带覆盖 EVALSHA 缺失路径。
	executor.noScriptOnce = true

	if _, err := lease.Renew(context.Background(), DefaultLeaseTTL); err != nil {
		t.Fatalf("续租失败：%v", err)
	}

	executor.noScriptOnce = true

	if _, err := lease.Release(context.Background()); err != nil {
		t.Fatalf("释放失败：%v", err)
	}

	_, _, texts, evalCalls, _, _ := executor.scriptSnapshot()
	if evalCalls != 2 || len(texts) != 2 {
		t.Fatalf("必须通过回退拿到两次脚本源码：eval=%d texts=%d", evalCalls, len(texts))
	}

	guards := []struct {
		name     string
		source   string
		mutation string
	}{
		{"续租", texts[0], "PEXPIRE"},
		{"释放", texts[1], "DEL"},
	}

	for _, guard := range guards {
		for _, fragment := range []string{"GET", "ARGV[1]", guard.mutation} {
			if !strings.Contains(guard.source, fragment) {
				t.Fatalf("%s脚本缺少 %q：%s", guard.name, fragment, guard.source)
			}
		}
	}

	if strings.Contains(texts[1], "PEXPIRE") {
		t.Fatalf("释放脚本不得涉及 TTL 改写：%s", texts[1])
	}
}

// ---------------------------------------------------------------------------
// 12.4 并发安全
// ---------------------------------------------------------------------------

// TestRedisLeaseLock_TryAcquire_ConcurrentAcquiresAreRaceFree 覆盖矩阵 12.4.1：
// 同一个锁组件并发获取不产生数据竞态，且每个租约携带独立持有者。
func TestRedisLeaseLock_TryAcquire_ConcurrentAcquiresAreRaceFree(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}

	lock, err := NewRedisLeaseLock(executor, testLockNamespace, status)
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	// 并发场景沿用生产默认随机源：crypto/rand.Reader 明确支持并发读取。
	lock.random = rand.Reader

	const workers = 16

	var waitGroup sync.WaitGroup

	results := make([]AcquireResult, workers)
	failures := make([]error, workers)

	for index := 0; index < workers; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			results[slot], failures[slot] = lock.TryAcquire(
				context.Background(),
				fmt.Sprintf("orphan-cleanup-test-%02d", slot),
				DefaultLeaseTTL,
			)
		}(index)
	}

	waitGroup.Wait()

	owners := make(map[string]bool, workers)

	for index := 0; index < workers; index++ {
		if failures[index] != nil {
			t.Fatalf("第 %d 个并发获取失败：%v", index, failures[index])
		}

		if !results[index].Acquired || results[index].Lease == nil {
			t.Fatalf("第 %d 个并发获取必须返回租约：%+v", index, results[index])
		}

		owner := results[index].Lease.owner
		if owners[owner] {
			t.Fatalf("第 %d 个并发获取的持有者重复：%q", index, owner)
		}

		owners[owner] = true
	}

	keys, _, _ := executor.setNXSnapshot()
	if len(keys) != workers {
		t.Fatalf("期望 %d 次 SET NX，实际 %d", workers, len(keys))
	}

	available, unavailable := status.counts()
	if available != workers || unavailable != 0 {
		t.Fatalf("并发获取健康状态不符：available=%d unavailable=%d", available, unavailable)
	}
}

// TestRedisLeaseLock_Lease_ConcurrentRenewAndReleaseAreRaceFree 覆盖矩阵 12.4.2 与 12.4.3：
// 租约字段在构造后只读，并发续租与释放都使用同一组键与持有者。
func TestRedisLeaseLock_Lease_ConcurrentRenewAndReleaseAreRaceFree(t *testing.T) {

	executor := newAcquiringExecutor()
	status := &fakeLockStatus{}

	lock, err := NewRedisLeaseLock(executor, testLockNamespace, status)
	if err != nil {
		t.Fatalf("构造锁失败：%v", err)
	}

	lock.random = rand.Reader

	lease := requireAcquired(t, lock, testLockResource, DefaultLeaseTTL)

	const renewers = 8
	const releasers = 8

	var waitGroup sync.WaitGroup

	extended := make([]bool, renewers)
	released := make([]bool, releasers)
	renewFailures := make([]error, renewers)
	releaseFailures := make([]error, releasers)

	for index := 0; index < renewers; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			extended[slot], renewFailures[slot] = lease.Renew(context.Background(), DefaultLeaseTTL)
		}(index)
	}

	for index := 0; index < releasers; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			released[slot], releaseFailures[slot] = lease.Release(context.Background())
		}(index)
	}

	waitGroup.Wait()

	for index := 0; index < renewers; index++ {
		if renewFailures[index] != nil {
			t.Fatalf("第 %d 个并发续租失败：%v", index, renewFailures[index])
		}

		if !extended[index] {
			t.Fatalf("第 %d 个并发续租必须成功", index)
		}
	}

	for index := 0; index < releasers; index++ {
		if releaseFailures[index] != nil {
			t.Fatalf("第 %d 个并发释放失败：%v", index, releaseFailures[index])
		}

		if !released[index] {
			t.Fatalf("第 %d 个并发释放必须成功", index)
		}
	}

	keys, args, _, _, evalShaCalls, scriptLoads := executor.scriptSnapshot()

	if evalShaCalls != renewers+releasers || scriptLoads != 0 {
		t.Fatalf("期望 %d 次 EVALSHA，实际 %d（load=%d）", renewers+releasers, evalShaCalls, scriptLoads)
	}

	if len(keys) != renewers+releasers || len(args) != renewers+releasers {
		t.Fatalf("脚本调用记录不完整：keys=%d args=%d", len(keys), len(args))
	}

	// 租约字段在构造后不可变：所有并发调用使用完全相同的键与持有者。
	for index := range keys {
		if len(keys[index]) != 1 || keys[index][0] != testLockFullKey(testLockNamespace, testLockResource) {
			t.Fatalf("第 %d 次脚本调用的键漂移：%v", index, keys[index])
		}

		if len(args[index]) < 1 || args[index][0] != lease.owner {
			t.Fatalf("第 %d 次脚本调用的持有者漂移：%v", index, args[index])
		}
	}

	available, unavailable := status.counts()
	if available != 1+renewers+releasers || unavailable != 0 {
		t.Fatalf("并发健康状态不符：available=%d unavailable=%d", available, unavailable)
	}
}

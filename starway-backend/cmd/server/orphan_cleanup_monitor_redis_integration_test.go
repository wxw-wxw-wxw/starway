package main

import (
	"context"      // 限定每一步 Redis 操作与测试整体时长。
	"crypto/rand"  // 生成随机唯一的测试命名空间后缀。
	"encoding/hex" // 编码随机后缀。
	"errors"       // 构造不触网的合成拨号失败。
	"net"          // 实现自定义拨号器签名。
	"os"           // 读取独立的测试 Redis 连接地址。
	"strconv"      // 生成唯一的测试对象存储身份与替换值。
	"strings"      // 守卫精确键清理不越出当前测试命名空间。
	"sync"         // 保护切换型假锁协调器的调用计数与测试命名空间登记。
	"testing"      // 编写真实 Redis 集成测试。
	"time"         // 设置短周期、短租期与有界等待。

	"github.com/redis/go-redis/v9" // 创建真实客户端、替换精确键并回收测试键。

	"github.com/wxw-wxw-wxw/starway/internal/distributedlock" // 复用真实锁组件与默认租期。
	"github.com/wxw-wxw-wxw/starway/internal/health"          // 复用生产 Redis 健康跟踪器。

	"go.uber.org/zap/zapcore" // 断言日志级别。
)

// integrationOrphanCleanupNamespacePrefix 是集成测试专用命名空间前缀：每个子场景在它之后
// 追加随机唯一的十六进制后缀，得到形如 starway:g8:test:orphan-cleanup:v1:<后缀> 的命名空间。
// 测试不使用生产命名空间 distributedlock.DefaultNamespace，因此真实锁键与生产键完全隔离。
const integrationOrphanCleanupNamespacePrefix = "starway:g8:test:orphan-cleanup:v1"

// integrationOrphanCleanupNamespaceBytes 是随机后缀的字节数：16 字节即 32 位十六进制。
const integrationOrphanCleanupNamespaceBytes = 16

// integrationOrphanCleanupNamespaces 登记本次运行已经用过的测试命名空间，
// 用于证明不同子场景不会复用同一个命名空间。
var integrationOrphanCleanupNamespaces = struct {
	mutex sync.Mutex

	used map[string]struct{}
}{used: map[string]struct{}{}}

// integrationOrphanCleanupIsolation 是单个子场景的隔离三元组：测试命名空间、资源名与完整锁键。
type integrationOrphanCleanupIsolation struct {
	namespace string

	resource string

	lockKey string
}

// TestMonitorOrphanObjects_RedisIntegration 用真实 Redis 与真实锁组件验证接入的三个场景。
//
// 只从 TEST_REDIS_URL 读取地址。每个子场景使用独立、随机且唯一的测试命名空间
// （starway:g8:test:orphan-cleanup:v1:<随机十六进制后缀>，不等于生产命名空间），
// 并只删除当前子场景自己命名空间下的精确键（不使用 FLUSHDB、KEYS 或 SCAN），
// 也不触碰 G7 上下文缓存与 G8 限流、鉴权键。任何输出、日志与错误信息都不打印锁键、
// 锁值与持有者标识。
//
// 三个子场景覆盖：两个实例同时竞争、租约丢失后取消本轮清理、Redis 故障跳过本轮并在同一
// 个监控循环里自动恢复。
func TestMonitorOrphanObjects_RedisIntegration(
	t *testing.T,
) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 集成测试")
	}

	options, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal("解析 TEST_REDIS_URL 失败，请检查是否为有效 Redis URL")
	}

	options.DialTimeout = 2 * time.Second
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second

	// 两个独立客户端模拟两个 Go 实例。
	clientA := redis.NewClient(options)
	clientB := redis.NewClient(options)

	t.Cleanup(func() {
		_ = clientA.Close()
		_ = clientB.Close()
	})

	t.Run("同时竞争", func(t *testing.T) {
		testOrphanCleanupRedisCompetition(t, clientA, clientB)
	})

	t.Run("锁丢失取消", func(t *testing.T) {
		testOrphanCleanupRedisLockLoss(t, clientA)
	})

	t.Run("Redis 故障与恢复", func(t *testing.T) {
		testOrphanCleanupRedisFailureRecovery(t, clientA, options)
	})
}

// newIntegrationOrphanCleanupIsolation 为单个子场景生成独立、随机且唯一的测试命名空间，
// 并用它构造资源名与完整锁键。
//
// 命名空间与生产命名空间的隔离在这里显式断言：随机后缀结构上不可能等于生产命名空间，
// 但边界仍然被检查；同一个命名空间被两个子场景复用同样在这里失败。
func newIntegrationOrphanCleanupIsolation(
	t *testing.T,
) integrationOrphanCleanupIsolation {
	t.Helper()

	var suffix [integrationOrphanCleanupNamespaceBytes]byte

	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal("生成测试命名空间随机后缀失败")
	}

	namespace := integrationOrphanCleanupNamespacePrefix +
		":" + hex.EncodeToString(suffix[:])

	if namespace == distributedlock.DefaultNamespace {
		t.Fatal("随机测试命名空间不得等于生产命名空间")
	}

	integrationOrphanCleanupNamespaces.mutex.Lock()

	_, reused := integrationOrphanCleanupNamespaces.used[namespace]
	integrationOrphanCleanupNamespaces.used[namespace] = struct{}{}

	integrationOrphanCleanupNamespaces.mutex.Unlock()

	if reused {
		t.Fatal("不同子场景必须使用不同的测试命名空间")
	}

	// 生产资源名只由对象存储身份决定：唯一性来自这里的唯一桶名。
	bucket := "starway-g8-test-orphan-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	resource := orphanCleanupLockResource(
		"integration.invalid:9000",
		bucket,
		"integration-region",
		true,
	)

	isolation := integrationOrphanCleanupIsolation{
		namespace: namespace,
		resource:  resource,
		lockKey:   integrationOrphanCleanupFullKey(namespace, resource),
	}

	requireIntegrationOrphanCleanupIsolation(t, isolation)

	return isolation
}

// integrationOrphanCleanupFullKey 按真实锁组件的键格式拼出完整锁键：命名空间、冒号、资源名。
func integrationOrphanCleanupFullKey(namespace string, resource string) string {

	return namespace + ":" + resource
}

// requireIntegrationOrphanCleanupIsolation 断言三元组自洽，并保证锁键严格落在当前随机测试
// 命名空间之下：既不在生产命名空间里，也不是任何别的命名空间下的键。
func requireIntegrationOrphanCleanupIsolation(
	t *testing.T,
	isolation integrationOrphanCleanupIsolation,
) {
	t.Helper()

	if isolation.namespace == distributedlock.DefaultNamespace {
		t.Fatal("测试命名空间不得等于生产命名空间")
	}

	if strings.HasPrefix(
		isolation.lockKey,
		distributedlock.DefaultNamespace+":",
	) {
		t.Fatal("测试锁键不得落在生产命名空间下")
	}

	if isolation.lockKey != integrationOrphanCleanupFullKey(
		isolation.namespace,
		isolation.resource,
	) {
		t.Fatal("完整锁键必须严格等于命名空间加冒号加资源名")
	}

	if !strings.HasPrefix(isolation.lockKey, isolation.namespace+":") {
		t.Fatal("完整锁键必须以当前测试命名空间开头")
	}

	if strings.TrimPrefix(isolation.lockKey, isolation.namespace+":") != isolation.resource {
		t.Fatal("完整锁键去掉命名空间后必须正好是资源名")
	}
}

// integrationCleanupLockKey 注册精确键清理：只删除当前随机测试命名空间下的那一个键。
func integrationCleanupLockKey(
	t *testing.T,
	client *redis.Client,
	isolation integrationOrphanCleanupIsolation,
) {
	t.Helper()

	if isolation.namespace == distributedlock.DefaultNamespace {
		t.Fatal("拒绝用生产命名空间登记清理")
	}

	if !strings.HasPrefix(isolation.lockKey, isolation.namespace+":") {
		t.Fatal("拒绝删除不在当前测试命名空间下的键")
	}

	lockKey := isolation.lockKey

	t.Cleanup(func() {
		deleteCtx, cancelDelete := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancelDelete()

		if err := client.Del(deleteCtx, lockKey).Err(); err != nil {
			// 不打印底层错误：它可能带上连接地址等环境信息。
			t.Error("清理测试键失败")
		}
	})
}

// newIntegrationOrphanCleanupLocker 是集成测试专用的构造辅助：用随机测试命名空间复用真实
// 锁组件，再包装成生产同款适配器。它不修改生产函数 newOrphanCleanupLocker。
//
// 不打印命名空间、资源名与锁键；命名空间为生产命名空间时直接失败。
func newIntegrationOrphanCleanupLocker(
	t *testing.T,
	client *redis.Client,
	namespace string,
	status distributedlock.RedisStatusReporter,
) orphanCleanupLocker {
	t.Helper()

	if namespace == distributedlock.DefaultNamespace {
		t.Fatal("集成测试不得使用生产命名空间构造锁")
	}

	lock, err := distributedlock.NewRedisLeaseLock(client, namespace, status)
	if err != nil {
		t.Fatal("用测试命名空间构造真实锁组件失败")
	}

	return redisLeaseLocker{lock: lock}
}

// integrationMonitorConfig 用生产默认租期与短周期构造集成测试配置。
func integrationMonitorConfig(resource string) orphanCleanupMonitorConfig {
	config := testOrphanCleanupMonitorConfig()
	config.resource = resource
	config.cleanupInterval = 20 * time.Millisecond
	config.leaseTTL = distributedlock.DefaultLeaseTTL
	config.renewInterval = 20 * time.Millisecond

	return config
}

// testOrphanCleanupRedisCompetition 覆盖 16.1：A 先取得锁并进入阻塞清理，B 同时开始同一
// 资源的一轮必须跳过且清理零调用，A 释放后 B 的下一轮才取得锁并执行清理。
//
// 两个模拟实例使用同一个测试命名空间与同一个资源名，锁键因此完全相同。
func testOrphanCleanupRedisCompetition(
	t *testing.T,
	clientA *redis.Client,
	clientB *redis.Client,
) {
	start := time.Now()

	isolation := newIntegrationOrphanCleanupIsolation(t)

	integrationCleanupLockKey(t, clientA, isolation)

	// 两个实例各有自己的健康状态，命名空间与资源身份完全相同。
	lockerA := newIntegrationOrphanCleanupLocker(
		t,
		clientA,
		isolation.namespace,
		health.NewRedisHealth(nil, true),
	)

	lockerB := newIntegrationOrphanCleanupLocker(
		t,
		clientB,
		isolation.namespace,
		health.NewRedisHealth(nil, true),
	)

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()

	runnerA := newOrphanCleanupRunnerFake()
	runnerA.hold = make(chan struct{})

	loggerA, _ := newOrphanCleanupTestLogger()

	doneA := startOrphanCleanupMonitor(
		ctxA,
		runnerA,
		lockerA,
		integrationMonitorConfig(isolation.resource),
		loggerA,
	)

	// A 必须先进入清理：这证明锁确实在 A 手里，而不是靠调度运气。
	waitOrphanCleanupSignal(t, runnerA.started, "A 进入清理")

	// 真实锁键必须正好是当前测试命名空间加资源名。
	held, err := clientA.Exists(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("检查 A 持有的锁键失败")
	}

	if held != 1 {
		t.Fatal("A 进入清理时必须持有当前测试命名空间下的真实锁键")
	}

	runnerB := newOrphanCleanupRunnerFake()
	loggerB, logsB := newOrphanCleanupTestLogger()

	doneB := startOrphanCleanupMonitor(
		ctxB,
		runnerB,
		lockerB,
		integrationMonitorConfig(isolation.resource),
		loggerB,
	)

	// A 持锁期间 B 必须跳过本轮，且清理零调用。
	waitOrphanCleanupLogCount(
		t,
		logsB,
		zapcore.DebugLevel,
		"orphan object cleanup skipped; lock held by another instance",
		1,
	)

	if calls := runnerB.callCount(); calls != 0 {
		t.Fatalf("A 持锁期间 B 不得执行清理：%d", calls)
	}

	// A 退出并释放后，B 的下一轮才取得锁并执行清理。
	cancelA()

	waitOrphanCleanupSignal(t, runnerA.cancelled, "A 的清理观察到上下文取消")
	waitOrphanCleanupSignal(t, doneA, "A 监控退出（含释放锁）")
	waitOrphanCleanupSignal(t, runnerB.started, "B 恢复后的清理开始")

	if calls := runnerB.callCount(); calls < 1 {
		t.Fatalf("A 释放后 B 必须执行清理：%d", calls)
	}

	cancelB()

	waitOrphanCleanupSignal(t, doneB, "B 监控退出")

	// 整轮远快于 2 分钟租期：B 拿到锁只能来自 A 的主动释放，而不是租约自然过期。
	if elapsed := time.Since(start); elapsed >= distributedlock.DefaultLeaseTTL {
		t.Fatalf("子场景耗时 %v，无法排除租约自然过期：%v", elapsed, distributedlock.DefaultLeaseTTL)
	}
}

// testOrphanCleanupRedisLockLoss 覆盖 16.2：测试通过精确键替换持有者，模拟租约已经丢失
// 或被其他实例接管（这是故障注入，不是真实 Redis 客户端的正常接管流程）。
//
// 必须证明：旧租约的下一次续租失败、清理上下文被取消、旧租约退出时不能删除替代持有者的键。
func testOrphanCleanupRedisLockLoss(
	t *testing.T,
	client *redis.Client,
) {
	isolation := newIntegrationOrphanCleanupIsolation(t)

	integrationCleanupLockKey(t, client, isolation)

	status := health.NewRedisHealth(nil, true)

	locker := newIntegrationOrphanCleanupLocker(
		t,
		client,
		isolation.namespace,
		status,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runner := newOrphanCleanupRunnerFake()
	runner.hold = make(chan struct{})

	logger, logs := newOrphanCleanupTestLogger()

	config := integrationMonitorConfig(isolation.resource)

	done := startOrphanCleanupMonitor(ctx, runner, locker, config, logger)

	waitOrphanCleanupSignal(t, runner.started, "清理开始")

	// 故障注入：直接用精确键把锁值替换为另一个测试持有者，并保留正的租期。
	replacement := "integration-replacement-holder-" +
		strconv.FormatInt(time.Now().UnixNano(), 10)

	if err := client.Set(ctx, isolation.lockKey, replacement, 2*time.Second).Err(); err != nil {
		t.Fatal("替换锁持有者失败")
	}

	// 旧租约的下一次续租必须失败，并因此取消本轮清理上下文。
	waitOrphanCleanupSignal(t, runner.cancelled, "清理观察到上下文取消")

	// 锁丢失警告在释放之后才写：它出现即证明本轮已经完成释放，锁键不会再被旧租约改动。
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup cancelled; distributed lock lost",
		1,
	)

	// 替代持有者的键必须仍然存在，且持有者标识没有被旧租约改写或删除。
	value, err := client.Get(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("替代持有者的键必须仍然存在")
	}

	if value != replacement {
		t.Fatal("替代持有者的键值被改写")
	}

	// 续租返回 false 是正常结果，不是 Redis 故障：健康状态仍为可用。
	if status.Status() != "available" {
		t.Fatalf("租约丢失不得被上报为 Redis 故障：%s", status.Status())
	}

	// 续租失败只取消本轮，监控继续运行；父上下文结束后才退出。
	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出（含释放旧租约）")

	// 监控完全退出后再核对一次：旧租约的释放始终不能删除替代持有者的键。
	value, err = client.Get(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("监控退出后替代持有者的键必须仍然存在")
	}

	if value != replacement {
		t.Fatal("监控退出后替代持有者的键值被改写")
	}

	// 释放时锁已不属于旧租约：只记录释放警告，不影响替代持有者。
	requireOrphanCleanupLogAtLeast(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup lock no longer owned at release",
		1,
	)
}

// orphanCleanupSwitchingLocker 按调用次序切换真实的锁适配器：第一轮用故障客户端，
// 之后每一轮用健康客户端。切换只发生在真实抢锁路径上，不使用本地锁，也不直接调用清理。
type orphanCleanupSwitchingLocker struct {
	mutex sync.Mutex

	calls int

	first orphanCleanupLocker

	rest orphanCleanupLocker

	// restGate 非 nil 时，第二次及以后的抢锁会先等待放行，便于确定性断言故障轮的结果。
	restGate chan struct{}
}

func (l *orphanCleanupSwitchingLocker) TryAcquire(
	ctx context.Context,
	resource string,
	ttl time.Duration,
) (orphanCleanupLease, bool, error) {
	l.mutex.Lock()

	l.calls++
	index := l.calls
	first := l.first
	rest := l.rest
	gate := l.restGate

	l.mutex.Unlock()

	if index == 1 {
		return first.TryAcquire(ctx, resource, ttl)
	}

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}

	return rest.TryAcquire(ctx, resource, ttl)
}

func (l *orphanCleanupSwitchingLocker) callCount() int {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	return l.calls
}

// testOrphanCleanupRedisFailureRecovery 覆盖 16.3：故障客户端抢锁失败时清理零调用，
// 健康的下一轮在同一个监控循环里抢锁成功并执行清理，同一个健康状态从 unavailable 恢复 available。
//
// 两个客户端使用同一个测试命名空间与同一个资源名，因此切换前后竞争的是同一把真实锁。
func testOrphanCleanupRedisFailureRecovery(
	t *testing.T,
	healthyClient *redis.Client,
	options *redis.Options,
) {
	isolation := newIntegrationOrphanCleanupIsolation(t)

	integrationCleanupLockKey(t, healthyClient, isolation)

	// 同一个健康状态对象：先被故障客户端标成不可用，再被健康客户端标回可用。
	status := health.NewRedisHealth(nil, true)

	// 故障客户端用不触网的合成拨号失败：抢锁走的是真实锁组件的故障分支，
	// 但驱动不会打印任何真实地址，也不需要等待连接超时。
	brokenOptions := *options
	brokenOptions.MaxRetries = -1
	brokenOptions.DialTimeout = 500 * time.Millisecond
	brokenOptions.ReadTimeout = 500 * time.Millisecond
	brokenOptions.WriteTimeout = 500 * time.Millisecond
	brokenOptions.Dialer = func(
		context.Context,
		string,
		string,
	) (net.Conn, error) {
		return nil, errors.New("synthetic dial failure")
	}

	brokenClient := redis.NewClient(&brokenOptions)

	t.Cleanup(func() {
		_ = brokenClient.Close()
	})

	brokenLocker := newIntegrationOrphanCleanupLocker(
		t,
		brokenClient,
		isolation.namespace,
		status,
	)

	healthyLocker := newIntegrationOrphanCleanupLocker(
		t,
		healthyClient,
		isolation.namespace,
		status,
	)

	gate := make(chan struct{})

	locker := &orphanCleanupSwitchingLocker{
		first:    brokenLocker,
		rest:     healthyLocker,
		restGate: gate,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runner := newOrphanCleanupRunnerFake()
	runner.hold = make(chan struct{})

	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		integrationMonitorConfig(isolation.resource),
		logger,
	)

	// 故障轮：抢锁失败，清理零调用，健康状态被标成不可用。
	//
	// 先等故障日志出现，因为日志在抢锁返回错误之后才写；此时第二轮仍被 restGate 挡住，
	// 所以「清理零调用」与「状态不可用」都还是稳定的。
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup skipped; distributed lock unavailable",
		1,
	)

	if calls := runner.callCount(); calls != 0 {
		t.Fatalf("抢锁失败时不得执行清理：%d", calls)
	}

	if status.Status() != "unavailable" {
		t.Fatalf("抢锁失败必须把共享健康状态标成不可用：%s", status.Status())
	}

	// 故障日志必须只有固定消息，不带任何字段（锁键、资源名、地址都不出现）。
	entry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup skipped; distributed lock unavailable",
		1,
	)

	if fields := entry.ContextMap(); len(fields) != 0 {
		t.Fatalf("故障日志不得带任何字段：%v", fields)
	}

	// 放行：同一个监控循环的下一轮用健康客户端抢锁，真实取得 Redis 锁后执行清理。
	close(gate)

	waitOrphanCleanupSignal(t, runner.started, "恢复后的清理开始")

	if status.Status() != "available" {
		t.Fatalf("成功抢锁必须把共享健康状态恢复为可用：%s", status.Status())
	}

	exists, err := healthyClient.Exists(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("检查恢复后的锁键失败")
	}

	if exists != 1 {
		t.Fatal("恢复后的清理必须持有当前测试命名空间下的真实锁键")
	}

	cancel()

	waitOrphanCleanupSignal(t, runner.cancelled, "清理观察到上下文取消")
	waitOrphanCleanupSignal(t, done, "监控退出（含释放锁）")

	// 监控退出必须已经释放真实锁。
	released, err := healthyClient.Exists(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("检查释放后的锁键失败")
	}

	if released != 0 {
		t.Fatal("监控退出后不得仍持有真实 Redis 锁")
	}
}

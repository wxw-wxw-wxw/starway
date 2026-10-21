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
	"sync"         // 保护测试命名空间登记。
	"testing"      // 编写真实 Redis 集成测试。
	"time"         // 设置短周期、短租期与有界等待。

	"github.com/redis/go-redis/v9" // 创建真实客户端、替换精确键并回收测试键。

	"github.com/wxw-wxw-wxw/starway/internal/distributedlock" // 复用真实锁组件与默认租期。
	"github.com/wxw-wxw-wxw/starway/internal/health"          // 复用生产 Redis 健康跟踪器。

	"go.uber.org/zap/zapcore" // 断言日志级别。
)

// 本文件是本任务 15 的真实 Redis 集成测试：用真实 Redis 与真实锁组件验证图片清理
// 监控接入的五个场景。只从 TEST_REDIS_URL 读取地址；每个子场景使用独立、随机且唯一
// 的测试命名空间（starway:g8:test:ai-image-cleanup:v1:<随机十六进制后缀>，不等于生产
// 命名空间），并只删除当前子场景自己命名空间下的精确键（不使用 FLUSHDB、KEYS 或
// SCAN），也不触碰 G7 上下文缓存与 G8 限流、鉴权键。任何输出、日志与错误信息都不
// 打印锁键、锁值与持有者标识。
//
// 五个子场景覆盖：两个实例同时竞争同一 AI 资源、租约丢失取消本轮（孤儿通道不启动）、
// 本测试私有 Redis 故障与同一个循环里的自动恢复、AI 与附件资源可同时取得且互不阻塞、
// 退出后真实锁键被精确释放。

// integrationAIImageCleanupNamespacePrefix 是集成测试专用命名空间前缀：每个子场景在它
// 之后追加随机唯一的十六进制后缀，得到形如
// starway:g8:test:ai-image-cleanup:v1:<后缀> 的命名空间。测试不使用生产命名空间
// distributedlock.DefaultNamespace，因此真实锁键与生产键完全隔离。
const integrationAIImageCleanupNamespacePrefix = "starway:g8:test:ai-image-cleanup:v1"

// integrationAIImageCleanupNamespaceBytes 是随机后缀的字节数：16 字节即 32 位十六进制。
const integrationAIImageCleanupNamespaceBytes = 16

// integrationAIImageCleanupNamespaces 登记本次运行已经用过的测试命名空间，
// 用于证明不同子场景不会复用同一个命名空间。
var integrationAIImageCleanupNamespaces = struct {
	mutex sync.Mutex

	used map[string]struct{}
}{used: map[string]struct{}{}}

// integrationAIImageCleanupIsolation 是单个子场景的隔离三元组：测试命名空间、资源名
// 与完整锁键。
type integrationAIImageCleanupIsolation struct {
	namespace string

	resource string

	lockKey string
}

// TestMonitorAIImageCleanup_RedisIntegration 用真实 Redis 与真实锁组件验证图片清理
// 监控接入的五个场景。
func TestMonitorAIImageCleanup_RedisIntegration(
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
		testAIImageCleanupRedisCompetition(t, clientA, clientB)
	})

	t.Run("锁丢失取消", func(t *testing.T) {
		testAIImageCleanupRedisLockLoss(t, clientA)
	})

	t.Run("Redis 故障与恢复", func(t *testing.T) {
		testAIImageCleanupRedisFailureRecovery(t, clientA, options)
	})

	t.Run("与附件资源互不阻塞", func(t *testing.T) {
		testAIImageCleanupRedisCoexistsWithAttachment(t, clientA, clientB)
	})
}

// newIntegrationAIImageCleanupNamespace 为单个子场景生成独立、随机且唯一的测试命名空间。
//
// 命名空间与生产命名空间的隔离在这里显式断言：随机后缀结构上不可能等于生产命名空间，
// 但边界仍然被检查；同一个命名空间被两个子场景复用同样在这里失败。
func newIntegrationAIImageCleanupNamespace(
	t *testing.T,
) string {
	t.Helper()

	var suffix [integrationAIImageCleanupNamespaceBytes]byte

	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal("生成测试命名空间随机后缀失败")
	}

	namespace := integrationAIImageCleanupNamespacePrefix +
		":" + hex.EncodeToString(suffix[:])

	if namespace == distributedlock.DefaultNamespace {
		t.Fatal("随机测试命名空间不得等于生产命名空间")
	}

	integrationAIImageCleanupNamespaces.mutex.Lock()

	_, reused := integrationAIImageCleanupNamespaces.used[namespace]
	integrationAIImageCleanupNamespaces.used[namespace] = struct{}{}

	integrationAIImageCleanupNamespaces.mutex.Unlock()

	if reused {
		t.Fatal("不同子场景必须使用不同的测试命名空间")
	}

	return namespace
}

// newIntegrationAIImageCleanupIsolation 用唯一命名空间构造图片清理的隔离三元组。
//
// 生产资源名只由对象存储身份决定：唯一性来自这里的唯一桶名。
func newIntegrationAIImageCleanupIsolation(
	t *testing.T,
) integrationAIImageCleanupIsolation {
	t.Helper()

	namespace := newIntegrationAIImageCleanupNamespace(t)

	bucket := "starway-g8-test-ai-image-" +
		strconv.FormatInt(time.Now().UnixNano(), 10)

	resource := aiImageCleanupLockResource(
		"integration.invalid:9000",
		bucket,
		"integration-region",
		true,
	)

	isolation := integrationAIImageCleanupIsolation{
		namespace: namespace,
		resource:  resource,
		lockKey:   integrationAIImageCleanupFullKey(namespace, resource),
	}

	requireIntegrationAIImageCleanupIsolation(t, isolation)

	return isolation
}

// integrationAIImageCleanupFullKey 按真实锁组件的键格式拼出完整锁键：命名空间、冒号、
// 资源名。
func integrationAIImageCleanupFullKey(
	namespace string,
	resource string,
) string {
	return namespace + ":" + resource
}

// requireIntegrationAIImageCleanupIsolation 断言三元组自洽，并保证锁键严格落在当前
// 随机测试命名空间之下：既不在生产命名空间里，也不是任何别的命名空间下的键。
func requireIntegrationAIImageCleanupIsolation(
	t *testing.T,
	isolation integrationAIImageCleanupIsolation,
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

	if isolation.lockKey != integrationAIImageCleanupFullKey(
		isolation.namespace,
		isolation.resource,
	) {
		t.Fatal("完整锁键必须严格等于命名空间加冒号加资源名")
	}

	if !strings.HasPrefix(isolation.lockKey, isolation.namespace+":") {
		t.Fatal("完整锁键必须以当前测试命名空间开头")
	}

	if strings.TrimPrefix(
		isolation.lockKey,
		isolation.namespace+":",
	) != isolation.resource {
		t.Fatal("完整锁键去掉命名空间后必须正好是资源名")
	}
}

// integrationCleanupAIImageLockKey 注册精确键清理：只删除当前随机测试命名空间下的
// 那一个键。
func integrationCleanupAIImageLockKey(
	t *testing.T,
	client *redis.Client,
	isolation integrationAIImageCleanupIsolation,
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

// newIntegrationAIImageCleanupLocker 是集成测试专用的构造辅助：用随机测试命名空间复用
// 真实锁组件，再包装成生产同款适配器。它不修改生产函数 newOrphanCleanupLocker。
//
// 不打印命名空间、资源名与锁键；命名空间为生产命名空间时直接失败。
func newIntegrationAIImageCleanupLocker(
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

// integrationAIImageCleanupMonitorConfig 用生产默认租期与短周期构造集成测试配置。
func integrationAIImageCleanupMonitorConfig(
	resource string,
) aiImageCleanupMonitorConfig {
	config := testAIImageCleanupMonitorConfig()
	config.resource = resource
	config.cleanupInterval = 20 * time.Millisecond
	config.leaseTTL = distributedlock.DefaultLeaseTTL
	config.renewInterval = 20 * time.Millisecond

	return config
}

// testAIImageCleanupRedisCompetition 覆盖场景一：A 先取得锁并进入阻塞清理，B 同时开始
// 同一资源的一轮必须跳过且两条通道零调用，A 释放后 B 的下一轮才取得锁并执行清理；
// B 退出后真实锁键必须被精确释放。
//
// 两个模拟实例使用同一个测试命名空间与同一个资源名，锁键因此完全相同。
func testAIImageCleanupRedisCompetition(
	t *testing.T,
	clientA *redis.Client,
	clientB *redis.Client,
) {
	start := time.Now()

	isolation := newIntegrationAIImageCleanupIsolation(t)

	integrationCleanupAIImageLockKey(t, clientA, isolation)

	// 两个实例各有自己的健康状态，命名空间与资源身份完全相同。
	lockerA := newIntegrationAIImageCleanupLocker(
		t,
		clientA,
		isolation.namespace,
		health.NewRedisHealth(nil, true),
	)

	lockerB := newIntegrationAIImageCleanupLocker(
		t,
		clientB,
		isolation.namespace,
		health.NewRedisHealth(nil, true),
	)

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()

	databaseRunnerA := newAIImageDatabaseRunnerFake()
	databaseRunnerA.hold = make(chan struct{})

	orphanRunnerA := newAIImageOrphanRunnerFake()

	loggerA, _ := newOrphanCleanupTestLogger()

	doneA := startAIImageCleanupMonitor(
		ctxA,
		databaseRunnerA,
		orphanRunnerA,
		lockerA,
		integrationAIImageCleanupMonitorConfig(isolation.resource),
		loggerA,
	)

	// A 必须先进入清理：这证明锁确实在 A 手里，而不是靠调度运气。
	waitOrphanCleanupSignal(t, databaseRunnerA.started, "A 进入清理")

	// 真实锁键必须正好是当前测试命名空间加资源名。
	held, err := clientA.Exists(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("检查 A 持有的锁键失败")
	}

	if held != 1 {
		t.Fatal("A 进入清理时必须持有当前测试命名空间下的真实锁键")
	}

	databaseRunnerB := newAIImageDatabaseRunnerFake()
	orphanRunnerB := newAIImageOrphanRunnerFake()

	loggerB, logsB := newOrphanCleanupTestLogger()

	doneB := startAIImageCleanupMonitor(
		ctxB,
		databaseRunnerB,
		orphanRunnerB,
		lockerB,
		integrationAIImageCleanupMonitorConfig(isolation.resource),
		loggerB,
	)

	// A 持锁期间 B 必须跳过本轮，且两条通道零调用。
	waitOrphanCleanupLogCount(
		t,
		logsB,
		zapcore.DebugLevel,
		"ai image cleanup skipped; lock held by another instance",
		1,
	)

	if calls := databaseRunnerB.callCount(); calls != 0 {
		t.Fatalf("A 持锁期间 B 不得执行数据库清理：%d", calls)
	}

	if calls := orphanRunnerB.callCount(); calls != 0 {
		t.Fatalf("A 持锁期间 B 不得执行孤儿扫描：%d", calls)
	}

	// A 退出并释放后，B 的下一轮才取得锁并执行清理。
	cancelA()

	waitOrphanCleanupSignal(t, databaseRunnerA.cancelled, "A 的清理观察到上下文取消")
	waitOrphanCleanupSignal(t, doneA, "A 监控退出（含释放锁）")
	waitOrphanCleanupSignal(t, databaseRunnerB.started, "B 恢复后的清理开始")

	if calls := databaseRunnerB.callCount(); calls < 1 {
		t.Fatalf("A 释放后 B 必须执行清理：%d", calls)
	}

	cancelB()

	waitOrphanCleanupSignal(t, doneB, "B 监控退出")

	// 场景五（本子场景内的收尾）：退出后真实锁键必须被精确释放。
	released, err := clientB.Exists(context.Background(), isolation.lockKey).Result()
	if err != nil {
		t.Fatal("检查 B 释放后的锁键失败")
	}

	if released != 0 {
		t.Fatal("监控退出后不得仍持有真实 Redis 锁")
	}

	// 整轮远快于 2 分钟租期：B 拿到锁只能来自 A 的主动释放，而不是租约自然过期。
	if elapsed := time.Since(start); elapsed >= distributedlock.DefaultLeaseTTL {
		t.Fatalf("子场景耗时 %v，无法排除租约自然过期：%v", elapsed, distributedlock.DefaultLeaseTTL)
	}
}

// testAIImageCleanupRedisLockLoss 覆盖场景二：测试通过精确键替换持有者，模拟租约已经
// 丢失或被其他实例接管（这是故障注入，不是真实 Redis 客户端的正常接管流程）。
//
// 必须证明：旧租约的下一次续租失败、本轮数据库通道被取消、孤儿通道不启动、旧租约
// 退出时不能删除替代持有者的键。
func testAIImageCleanupRedisLockLoss(
	t *testing.T,
	client *redis.Client,
) {
	isolation := newIntegrationAIImageCleanupIsolation(t)

	integrationCleanupAIImageLockKey(t, client, isolation)

	status := health.NewRedisHealth(nil, true)

	locker := newIntegrationAIImageCleanupLocker(
		t,
		client,
		isolation.namespace,
		status,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.hold = make(chan struct{})

	orphanRunner := newAIImageOrphanRunnerFake()

	logger, logs := newOrphanCleanupTestLogger()

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		integrationAIImageCleanupMonitorConfig(isolation.resource),
		logger,
	)

	waitOrphanCleanupSignal(t, databaseRunner.started, "清理开始")

	// 故障注入：直接用精确键把锁值替换为另一个测试持有者，并保留正的租期。
	replacement := "integration-ai-replacement-holder-" +
		strconv.FormatInt(time.Now().UnixNano(), 10)

	if err := client.Set(ctx, isolation.lockKey, replacement, 2*time.Second).Err(); err != nil {
		t.Fatal("替换锁持有者失败")
	}

	// 旧租约的下一次续租必须失败，并因此取消本轮数据库通道。
	waitOrphanCleanupSignal(t, databaseRunner.cancelled, "数据库通道观察到上下文取消")

	// 锁丢失警告在释放之后才写：它出现即证明本轮已经完成释放，锁键不会再被旧租约改动。
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup cancelled; distributed lock lost",
		1,
	)

	// 孤儿通道必须没有被启动。
	if calls := orphanRunner.callCount(); calls != 0 {
		t.Fatalf("租约丢失后不得启动孤儿扫描：%d", calls)
	}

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
		"ai image cleanup lock no longer owned at release",
		1,
	)
}

// testAIImageCleanupRedisFailureRecovery 覆盖场景三：故障客户端抢锁失败时两条通道零调用，
// 健康的下一轮在同一个监控循环里抢锁成功并执行清理，同一个健康状态从 unavailable 恢复
// available；退出后真实锁键被精确释放。
//
// 两个客户端使用同一个测试命名空间与同一个资源名，因此切换前后竞争的是同一把真实锁。
func testAIImageCleanupRedisFailureRecovery(
	t *testing.T,
	healthyClient *redis.Client,
	options *redis.Options,
) {
	isolation := newIntegrationAIImageCleanupIsolation(t)

	integrationCleanupAIImageLockKey(t, healthyClient, isolation)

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

	brokenLocker := newIntegrationAIImageCleanupLocker(
		t,
		brokenClient,
		isolation.namespace,
		status,
	)

	healthyLocker := newIntegrationAIImageCleanupLocker(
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

	databaseRunner := newAIImageDatabaseRunnerFake()

	// 孤儿通道在数据库通道成功之后才启动：由它阻塞来维持持锁状态。
	orphanRunner := newAIImageOrphanRunnerFake()
	orphanRunner.hold = make(chan struct{})

	logger, logs := newOrphanCleanupTestLogger()

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		integrationAIImageCleanupMonitorConfig(isolation.resource),
		logger,
	)

	// 故障轮：抢锁失败，两条通道零调用，健康状态被标成不可用。
	//
	// 先等故障日志出现，因为日志在抢锁返回错误之后才写；此时第二轮仍被 restGate 挡住，
	// 所以「两条通道零调用」与「状态不可用」都还是稳定的。
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup skipped; distributed lock unavailable",
		1,
	)

	if calls := databaseRunner.callCount(); calls != 0 {
		t.Fatalf("抢锁失败时不得执行数据库清理：%d", calls)
	}

	if calls := orphanRunner.callCount(); calls != 0 {
		t.Fatalf("抢锁失败时不得执行孤儿扫描：%d", calls)
	}

	if status.Status() != "unavailable" {
		t.Fatalf("抢锁失败必须把共享健康状态标成不可用：%s", status.Status())
	}

	// 故障日志必须只有固定消息，不带任何字段（锁键、资源名、地址都不出现）。
	entry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup skipped; distributed lock unavailable",
		1,
	)

	if fields := entry.ContextMap(); len(fields) != 0 {
		t.Fatalf("故障日志不得带任何字段：%v", fields)
	}

	// 放行：同一个监控循环的下一轮用健康客户端抢锁，真实取得 Redis 锁后执行清理。
	close(gate)

	waitOrphanCleanupSignal(t, databaseRunner.started, "恢复后的数据库清理开始")
	waitOrphanCleanupSignal(t, orphanRunner.started, "恢复后的孤儿扫描开始")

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

	waitOrphanCleanupSignal(t, orphanRunner.cancelled, "孤儿扫描观察到上下文取消")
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

// testAIImageCleanupRedisCoexistsWithAttachment 覆盖场景四：同一个测试命名空间下，
// 图片清理资源与附件孤儿清理资源使用完全相同的对象存储身份（相同摘要），只靠
// ai-image-cleanup: 与 orphan-cleanup: 两个前缀区分，因此两把真实锁可以同时被取得，
// 两个监控互不阻塞；各自退出后只释放自己的键。
func testAIImageCleanupRedisCoexistsWithAttachment(
	t *testing.T,
	clientA *redis.Client,
	clientB *redis.Client,
) {
	namespace := newIntegrationAIImageCleanupNamespace(t)

	// 同一对象存储身份：摘要相同，前缀不同。
	endpoint := "integration.invalid:9000"
	bucket := "starway-g8-test-shared-" +
		strconv.FormatInt(time.Now().UnixNano(), 10)
	region := "integration-region"

	imageResource := aiImageCleanupLockResource(endpoint, bucket, region, true)
	attachmentResource := orphanCleanupLockResource(endpoint, bucket, region, true)

	if imageResource == attachmentResource {
		t.Fatal("两条业务线必须靠资源前缀区分，不得共用同一个资源名")
	}

	if strings.TrimPrefix(imageResource, "ai-image-cleanup:") !=
		strings.TrimPrefix(attachmentResource, "orphan-cleanup:") {
		t.Fatal("相同身份与相同编码必须得到相同摘要")
	}

	imageIsolation := integrationAIImageCleanupIsolation{
		namespace: namespace,
		resource:  imageResource,
		lockKey:   integrationAIImageCleanupFullKey(namespace, imageResource),
	}
	requireIntegrationAIImageCleanupIsolation(t, imageIsolation)
	integrationCleanupAIImageLockKey(t, clientA, imageIsolation)

	attachmentIsolation := integrationAIImageCleanupIsolation{
		namespace: namespace,
		resource:  attachmentResource,
		lockKey:   integrationAIImageCleanupFullKey(namespace, attachmentResource),
	}
	requireIntegrationAIImageCleanupIsolation(t, attachmentIsolation)
	integrationCleanupAIImageLockKey(t, clientA, attachmentIsolation)

	imageLocker := newIntegrationAIImageCleanupLocker(
		t,
		clientA,
		namespace,
		health.NewRedisHealth(nil, true),
	)
	attachmentLocker := newIntegrationAIImageCleanupLocker(
		t,
		clientB,
		namespace,
		health.NewRedisHealth(nil, true),
	)

	imageCtx, cancelImage := context.WithCancel(context.Background())
	defer cancelImage()

	attachmentCtx, cancelAttachment := context.WithCancel(context.Background())
	defer cancelAttachment()

	imageDatabaseRunner := newAIImageDatabaseRunnerFake()
	imageDatabaseRunner.hold = make(chan struct{})
	imageOrphanRunner := newAIImageOrphanRunnerFake()
	imageLogger, _ := newOrphanCleanupTestLogger()

	imageDone := startAIImageCleanupMonitor(
		imageCtx,
		imageDatabaseRunner,
		imageOrphanRunner,
		imageLocker,
		integrationAIImageCleanupMonitorConfig(imageResource),
		imageLogger,
	)

	waitOrphanCleanupSignal(t, imageDatabaseRunner.started, "图片清理取得自己的锁")

	// 附件孤儿监控用的是生产整轮助手：它与图片清理共用命名空间，但资源前缀不同。
	attachmentRunner := newOrphanCleanupRunnerFake()
	attachmentRunner.hold = make(chan struct{})
	attachmentLogger, _ := newOrphanCleanupTestLogger()

	attachmentDone := startOrphanCleanupMonitor(
		attachmentCtx,
		attachmentRunner,
		attachmentLocker,
		integrationMonitorConfig(attachmentResource),
		attachmentLogger,
	)

	waitOrphanCleanupSignal(t, attachmentRunner.started, "附件孤儿清理同时取得自己的锁")

	// 两把真实锁必须同时存在：相同摘要、不同前缀，互不阻塞。
	for name, lockKey := range map[string]string{
		"图片清理": imageIsolation.lockKey,
		"附件孤儿": attachmentIsolation.lockKey,
	} {
		held, err := clientA.Exists(context.Background(), lockKey).Result()
		if err != nil {
			t.Fatalf("检查%s锁键失败", name)
		}

		if held != 1 {
			t.Fatalf("%s必须同时持有自己的真实锁键", name)
		}
	}

	// 图片清理退出只释放图片资源的键，附件孤儿的键必须保留。
	cancelImage()

	waitOrphanCleanupSignal(t, imageDatabaseRunner.cancelled, "图片清理观察到上下文取消")
	waitOrphanCleanupSignal(t, imageDone, "图片清理监控退出（含释放锁）")

	releasedImage, err := clientA.Exists(
		context.Background(),
		imageIsolation.lockKey,
	).Result()
	if err != nil {
		t.Fatal("检查图片清理释放后的锁键失败")
	}

	if releasedImage != 0 {
		t.Fatal("图片清理退出后必须释放自己的锁键")
	}

	stillHeld, err := clientA.Exists(
		context.Background(),
		attachmentIsolation.lockKey,
	).Result()
	if err != nil {
		t.Fatal("检查附件孤儿锁键失败")
	}

	if stillHeld != 1 {
		t.Fatal("图片清理退出不得影响附件孤儿的锁键")
	}

	// 附件孤儿退出后释放自己的键。
	cancelAttachment()

	waitOrphanCleanupSignal(t, attachmentRunner.cancelled, "附件孤儿观察到上下文取消")
	waitOrphanCleanupSignal(t, attachmentDone, "附件孤儿监控退出（含释放锁）")

	releasedAttachment, err := clientB.Exists(
		context.Background(),
		attachmentIsolation.lockKey,
	).Result()
	if err != nil {
		t.Fatal("检查附件孤儿释放后的锁键失败")
	}

	if releasedAttachment != 0 {
		t.Fatal("附件孤儿退出后必须释放自己的锁键")
	}
}

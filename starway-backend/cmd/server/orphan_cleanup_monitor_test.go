package main

import (
	"context" // 驱动监控循环的取消与超时。
	"errors"  // 构造抢锁、续租、释放与清理的稳定失败。
	"regexp"  // 断言资源名固定形状。
	"strings" // 断言资源名不含原始配置值。
	"sync"    // 保护假对象的并发安全计数。
	"testing" // 编写监控单元测试。
	"time"    // 设置短周期、短租期与整体超时。

	"github.com/wxw-wxw-wxw/starway/internal/config"          // 用真实配置结构证明凭据不参与资源名。
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock" // 构造违反不变量的获取结果。
	"github.com/wxw-wxw-wxw/starway/internal/service"         // 复用清理结果结构。

	"go.uber.org/zap"                  // 构造只进内存的测试日志器。
	"go.uber.org/zap/zapcore"          // 断言日志级别。
	"go.uber.org/zap/zaptest/observer" // 观察日志消息与字段。
)

// orphanCleanupMonitorTestTimeout 是所有等待的上限，避免用例挂死。
const orphanCleanupMonitorTestTimeout = 5 * time.Second

// orphanCleanupTestResource 是一个符合任务 14 字符限制的测试资源名。
var orphanCleanupTestResource = "orphan-cleanup:" + strings.Repeat("a", 64)

// testOrphanCleanupMonitorConfig 返回只在测试里使用的监控配置：周期与超时都很短，
// 默认租期足够长且续租间隔足够远，因此不需要续租的用例绝不会意外触发续租。
func testOrphanCleanupMonitorConfig() orphanCleanupMonitorConfig {
	return orphanCleanupMonitorConfig{
		cleanupInterval: 10 * time.Millisecond,
		resource:        orphanCleanupTestResource,
		leaseTTL:        time.Hour,
		renewInterval:   30 * time.Minute,
		releaseTimeout:  200 * time.Millisecond,
	}
}

// testOrphanCleanupMonitorConfigSingleRound 把清理周期拉得很长，保证测试期间只执行一轮，
// 这样「本轮日志」与「本轮统计」可以确定性断言而不受后续周期干扰。
func testOrphanCleanupMonitorConfigSingleRound() orphanCleanupMonitorConfig {
	config := testOrphanCleanupMonitorConfig()
	config.cleanupInterval = time.Hour

	return config
}

// newOrphanCleanupTestLogger 返回只写入内存的日志器与其观察器。
func newOrphanCleanupTestLogger() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.DebugLevel)

	return zap.New(core), logs
}

// orphanCleanupLogCount 返回指定级别与消息的日志条数。
func orphanCleanupLogCount(
	logs *observer.ObservedLogs,
	level zapcore.Level,
	message string,
) int {
	count := 0

	for _, entry := range logs.All() {
		if entry.Level == level && entry.Message == message {
			count++
		}
	}

	return count
}

// waitOrphanCleanupLogCount 等到指定日志至少出现 min 条。
//
// 需要「一轮结束后才有日志」的断言必须先等日志出现再取消父上下文：父上下文一旦结束，
// 本轮主结果按设计保持安静，日志就不会再写了。
func waitOrphanCleanupLogCount(
	t *testing.T,
	logs *observer.ObservedLogs,
	level zapcore.Level,
	message string,
	min int,
) {
	t.Helper()

	waitOrphanCleanupCondition(t, "日志 "+message, func() bool {
		return orphanCleanupLogCount(logs, level, message) >= min
	})
}

// requireOrphanCleanupLogAtLeast 断言指定级别与消息的日志至少出现 min 条。
func requireOrphanCleanupLogAtLeast(
	t *testing.T,
	logs *observer.ObservedLogs,
	level zapcore.Level,
	message string,
	min int,
) {
	t.Helper()

	if count := orphanCleanupLogCount(logs, level, message); count < min {
		t.Fatalf(
			"日志 %q（级别 %v）应至少出现 %d 次，实际 %d 次；全部日志：%v",
			message,
			level,
			min,
			count,
			orphanCleanupLogMessages(logs, zapcore.DebugLevel),
		)
	}
}

// orphanCleanupSignal 非阻塞投递一次信号。
func orphanCleanupSignal(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

// waitOrphanCleanupSignal 等待信号，超过整体超时即判失败。
func waitOrphanCleanupSignal(
	t *testing.T,
	signal <-chan struct{},
	what string,
) {
	t.Helper()

	select {
	case <-signal:
	case <-time.After(orphanCleanupMonitorTestTimeout):
		t.Fatalf("等待 %s 超时", what)
	}
}

// waitOrphanCleanupCondition 轮询条件成立，超过整体超时即判失败。
//
// 计数类断言用它而不用缓冲通道：缓冲信号无法区分「第几次」尝试，重复等待会立即返回，
// 从而变成空证明。
func waitOrphanCleanupCondition(
	t *testing.T,
	what string,
	condition func() bool,
) {
	t.Helper()

	deadline := time.Now().Add(orphanCleanupMonitorTestTimeout)

	for time.Now().Before(deadline) {
		if condition() {
			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatalf("等待 %s 超时", what)
}

// startOrphanCleanupMonitor 按生产启动方式运行监控：defer close(done) 保证完成通道
// 只在监控真正返回后关闭，因此可以断言「监控结束（含释放租约）先于共享 Redis 客户端关闭」。
func startOrphanCleanupMonitor(
	ctx context.Context,
	runner orphanCleanupRunner,
	locker orphanCleanupLocker,
	config orphanCleanupMonitorConfig,
	appLogger *zap.Logger,
) chan struct{} {
	done := make(chan struct{})

	go func() {
		defer close(done)

		monitorOrphanObjects(
			ctx,
			runner,
			locker,
			config,
			appLogger,
		)
	}()

	return done
}

// orphanCleanupLogMessages 返回指定级别及以上的全部日志消息。
func orphanCleanupLogMessages(
	logs *observer.ObservedLogs,
	level zapcore.Level,
) []string {
	messages := make([]string, 0)

	for _, entry := range logs.All() {
		if entry.Level >= level {
			messages = append(messages, entry.Message)
		}
	}

	return messages
}

// requireOrphanCleanupLog 断言指定级别与消息的日志恰好出现 want 次，并返回其中一条。
func requireOrphanCleanupLog(
	t *testing.T,
	logs *observer.ObservedLogs,
	level zapcore.Level,
	message string,
	want int,
) observer.LoggedEntry {
	t.Helper()

	count := 0
	found := observer.LoggedEntry{}

	for _, entry := range logs.All() {
		if entry.Level == level && entry.Message == message {
			count++
			found = entry
		}
	}

	if count != want {
		t.Fatalf(
			"日志 %q（级别 %v）应出现 %d 次，实际 %d 次；全部日志：%v",
			message,
			level,
			want,
			count,
			orphanCleanupLogMessages(logs, zapcore.DebugLevel),
		)
	}

	return found
}

// requireNoOrphanCleanupLogAtOrAbove 断言没有达到指定级别的日志。
func requireNoOrphanCleanupLogAtOrAbove(
	t *testing.T,
	logs *observer.ObservedLogs,
	level zapcore.Level,
) {
	t.Helper()

	if messages := orphanCleanupLogMessages(logs, level); len(messages) != 0 {
		t.Fatalf("不应出现级别 %v 及以上的日志：%v", level, messages)
	}
}

// orphanCleanupRunnerFake 是可观察、可阻塞、响应上下文的假清理执行器。
type orphanCleanupRunnerFake struct {
	mutex sync.Mutex

	calls int

	result service.OrphanCleanupResult

	failure error

	started chan struct{}

	cancelled chan struct{}

	// hold 非 nil 时 Cleanup 会一直阻塞到它被关闭或本轮上下文结束。
	hold chan struct{}

	// onCleanup 在进入 Cleanup 后立即回调，用来驱动续租等时序。
	onCleanup func(ctx context.Context)
}

func newOrphanCleanupRunnerFake() *orphanCleanupRunnerFake {
	return &orphanCleanupRunnerFake{
		started:   make(chan struct{}, 32),
		cancelled: make(chan struct{}, 32),
	}
}

func (f *orphanCleanupRunnerFake) Cleanup(
	ctx context.Context,
) (service.OrphanCleanupResult, error) {
	f.mutex.Lock()

	f.calls++

	hold := f.hold
	onCleanup := f.onCleanup
	result := f.result
	failure := f.failure

	f.mutex.Unlock()

	orphanCleanupSignal(f.started)

	if onCleanup != nil {
		onCleanup(ctx)
	}

	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			orphanCleanupSignal(f.cancelled)

			return service.OrphanCleanupResult{}, ctx.Err()
		}
	}

	if err := ctx.Err(); err != nil {
		orphanCleanupSignal(f.cancelled)

		return service.OrphanCleanupResult{}, err
	}

	return result, failure
}

func (f *orphanCleanupRunnerFake) callCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.calls
}

// orphanCleanupLockerStep 是假锁协调器脚本里的一步。
type orphanCleanupLockerStep struct {
	lease orphanCleanupLease

	acquired bool

	err error

	// block 非 nil 时该步会先阻塞，直到它被关闭或上下文结束。
	block chan struct{}
}

// orphanCleanupLockerFake 按脚本依次返回抢锁结果；脚本用尽后重复最后一步。
type orphanCleanupLockerFake struct {
	mutex sync.Mutex

	calls int

	steps []orphanCleanupLockerStep

	// failed 只在脚本步返回错误时投递一次，用来精确定位「第一周期失败」这一时刻。
	failed chan struct{}
}

func newOrphanCleanupLockerFake(
	steps ...orphanCleanupLockerStep,
) *orphanCleanupLockerFake {
	return &orphanCleanupLockerFake{
		steps:  steps,
		failed: make(chan struct{}, 32),
	}
}

func (f *orphanCleanupLockerFake) TryAcquire(
	ctx context.Context,
	_ string,
	_ time.Duration,
) (orphanCleanupLease, bool, error) {
	f.mutex.Lock()

	index := f.calls
	f.calls++

	if len(f.steps) == 0 {
		f.mutex.Unlock()

		return nil, false, errors.New("fake locker has no step")
	}

	if index >= len(f.steps) {
		index = len(f.steps) - 1
	}

	step := f.steps[index]

	f.mutex.Unlock()

	if step.block != nil {
		select {
		case <-step.block:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}

	if step.err != nil {
		orphanCleanupSignal(f.failed)

		return nil, false, step.err
	}

	return step.lease, step.acquired, nil
}

func (f *orphanCleanupLockerFake) callCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.calls
}

// orphanCleanupLeaseSnapshot 是一次取齐的假租约状态，避免逐字段读取时出现竞态。
type orphanCleanupLeaseSnapshot struct {
	renewCalls int

	releaseCalls int

	renewAfterRelease int

	releaseContextErr error

	releaseContextDeadline bool

	events []string
}

// orphanCleanupLeaseFake 是可编程、可观测的假租约：能按脚本返回续租结果，能阻塞释放，
// 并记录续租与释放的先后顺序、释放收到的上下文状态以及是否在释放后仍发生续租。
type orphanCleanupLeaseFake struct {
	mutex sync.Mutex

	renewResults []bool

	renewErrors []error

	renewCalls int

	releaseCalls int

	renewAfterRelease int

	releaseContextErr error

	releaseContextDeadline bool

	events []string

	renewed chan struct{}

	releaseStarted chan struct{}

	// holdRelease 非 nil 时 Release 会一直阻塞到它被关闭或释放上下文结束。
	holdRelease chan struct{}

	releaseResult bool

	releaseErr error
}

func newOrphanCleanupLeaseFake() *orphanCleanupLeaseFake {
	return &orphanCleanupLeaseFake{
		renewed:        make(chan struct{}, 32),
		releaseStarted: make(chan struct{}, 4),
		releaseResult:  true,
	}
}

func (l *orphanCleanupLeaseFake) Renew(
	ctx context.Context,
	_ time.Duration,
) (bool, error) {
	l.mutex.Lock()

	index := l.renewCalls
	l.renewCalls++

	for _, event := range l.events {
		if event == "release" {
			l.renewAfterRelease++

			break
		}
	}

	result := true
	if index < len(l.renewResults) {
		result = l.renewResults[index]
	}

	var failure error
	if index < len(l.renewErrors) {
		failure = l.renewErrors[index]
	}

	l.events = append(l.events, "renew")

	l.mutex.Unlock()

	if failure == nil && result {
		orphanCleanupSignal(l.renewed)
	}

	return result, failure
}

func (l *orphanCleanupLeaseFake) Release(
	ctx context.Context,
) (bool, error) {
	l.mutex.Lock()

	l.releaseCalls++
	l.events = append(l.events, "release")

	_, hasDeadline := ctx.Deadline()
	l.releaseContextDeadline = hasDeadline
	l.releaseContextErr = ctx.Err()

	hold := l.holdRelease
	result := l.releaseResult
	failure := l.releaseErr

	l.mutex.Unlock()

	orphanCleanupSignal(l.releaseStarted)

	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}

	return result, failure
}

func (l *orphanCleanupLeaseFake) snapshot() orphanCleanupLeaseSnapshot {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	events := make([]string, len(l.events))
	copy(events, l.events)

	return orphanCleanupLeaseSnapshot{
		renewCalls:             l.renewCalls,
		releaseCalls:           l.releaseCalls,
		renewAfterRelease:      l.renewAfterRelease,
		releaseContextErr:      l.releaseContextErr,
		releaseContextDeadline: l.releaseContextDeadline,
		events:                 events,
	}
}

// TestOrphanCleanupLockResource_IsStableForSameIdentity 证明相同身份得到相同资源名。
func TestOrphanCleanupLockResource_IsStableForSameIdentity(
	t *testing.T,
) {
	first := orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)
	second := orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)

	if first != second {
		t.Fatalf("相同身份必须得到相同资源名：%s / %s", first, second)
	}
}

// TestOrphanCleanupLockResource_IgnoresEndpointCase 证明端点大小写不影响资源名。
func TestOrphanCleanupLockResource_IgnoresEndpointCase(
	t *testing.T,
) {
	lower := orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)
	upper := orphanCleanupLockResource(
		"MinIO.Internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)

	if lower != upper {
		t.Fatalf("端点大小写差异不得改变资源名：%s / %s", lower, upper)
	}
}

// TestOrphanCleanupLockResource_ChangesWithEachField 证明四项中任意一项变化都会换锁。
func TestOrphanCleanupLockResource_ChangesWithEachField(
	t *testing.T,
) {
	base := orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)

	cases := map[string]string{
		"端点":  orphanCleanupLockResource("minio.internal:9001", "starway-attachments", "cn-north-1", true),
		"桶":   orphanCleanupLockResource("minio.internal:9000", "starway-other", "cn-north-1", true),
		"区域":  orphanCleanupLockResource("minio.internal:9000", "starway-attachments", "cn-north-2", true),
		"SSL": orphanCleanupLockResource("minio.internal:9000", "starway-attachments", "cn-north-1", false),
	}

	for name, changed := range cases {
		if changed == base {
			t.Fatalf("%s 变化后必须得到不同资源名：%s", name, changed)
		}
	}
}

// TestOrphanCleanupLockResource_IgnoresCredentialsAndTimingConfig 证明访问密钥、秘密密钥、
// 公共端点与清理时间配置都不参与资源名：同一对象存储的凭据轮换或调度调整不会换锁。
func TestOrphanCleanupLockResource_IgnoresCredentialsAndTimingConfig(
	t *testing.T,
) {
	first := config.ObjectStorageConfig{
		Endpoint:              "minio.internal:9000",
		Bucket:                "starway-attachments",
		Region:                "cn-north-1",
		UseSSL:                true,
		AccessKey:             "test-access-key-1",
		SecretKey:             "test-secret-key-1",
		PublicEndpoint:        "https://cdn.example.com",
		DownloadTTL:           5 * time.Minute,
		OrphanCleanupInterval: 5 * time.Minute,
		OrphanGracePeriod:     24 * time.Hour,
	}
	second := first
	second.AccessKey = "test-access-key-2"
	second.SecretKey = "test-secret-key-2"
	second.PublicEndpoint = "https://cdn-2.example.com"
	second.DownloadTTL = 15 * time.Minute
	second.OrphanCleanupInterval = time.Hour
	second.OrphanGracePeriod = 72 * time.Hour

	resourceOf := func(value config.ObjectStorageConfig) string {
		return orphanCleanupLockResource(
			value.Endpoint,
			value.Bucket,
			value.Region,
			value.UseSSL,
		)
	}

	if resourceOf(first) != resourceOf(second) {
		t.Fatalf(
			"凭据与清理时间配置不得影响资源名：%s / %s",
			resourceOf(first),
			resourceOf(second),
		)
	}

	// 凭据既不参与资源名，也不得出现在资源名里。
	resource := resourceOf(first)

	for name, credential := range map[string]string{
		"访问密钥一": first.AccessKey,
		"秘密密钥一": first.SecretKey,
		"访问密钥二": second.AccessKey,
		"秘密密钥二": second.SecretKey,
	} {
		if strings.Contains(resource, credential) {
			t.Fatalf("资源名不得包含任何%s：%s", name, resource)
		}
	}
}

// TestOrphanCleanupLockResource_HasFixedShape 证明资源名形状固定为前缀加 64 位小写十六进制，
// 且满足任务 14 的命名限制（128 字节以内、字符集为 ASCII 字母数字与冒号、下划线、连字符——
// 小写十六进制和连字符、冒号都属于该集合的子集）。
//
// 资源名能被真实锁接受这件事由集成测试证明：那里用同一个生成函数的结果调用真实 TryAcquire。
func TestOrphanCleanupLockResource_HasFixedShape(
	t *testing.T,
) {
	resource := orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-attachments",
		"cn-north-1",
		true,
	)
	shape := regexp.MustCompile(`^orphan-cleanup:[0-9a-f]{64}$`)

	if !shape.MatchString(resource) {
		t.Fatalf("资源名形状不符合约定：%s", resource)
	}

	if len(resource) != len("orphan-cleanup:")+64 || len(resource) > 128 {
		t.Fatalf("资源名长度超出任务 14 的限制：%d", len(resource))
	}
}

// TestOrphanCleanupLockResource_DoesNotContainRawConfigValues 证明资源名不泄露原始配置值。
func TestOrphanCleanupLockResource_DoesNotContainRawConfigValues(
	t *testing.T,
) {
	endpoint := "minio.internal:9000"
	bucket := "starway-secret-bucket"
	region := "cn-north-secret"
	resource := orphanCleanupLockResource(endpoint, bucket, region, true)

	for name, raw := range map[string]string{
		"端点": endpoint,
		"桶":  bucket,
		"区域": region,
	} {
		if strings.Contains(resource, raw) {
			t.Fatalf("资源名不得包含原始%s：%s", name, resource)
		}
	}
}

// TestConvertOrphanCleanupAcquireResult_RejectsInvariantViolations 证明适配器收敛三态：
// 一旦任务 14 的结果违反不变量，就变成不可用错误，绝不让监控在没有租约时继续清理。
func TestConvertOrphanCleanupAcquireResult_RejectsInvariantViolations(
	t *testing.T,
) {
	t.Run("成功但不带租约", func(t *testing.T) {
		lease, acquired, err := convertOrphanCleanupAcquireResult(
			distributedlock.AcquireResult{Acquired: true},
		)

		if lease != nil || acquired || !errors.Is(err, errOrphanCleanupLockUnavailable) {
			t.Fatalf("违反不变量必须收敛为不可用错误：lease=%v acquired=%v err=%v", lease, acquired, err)
		}
	})

	t.Run("竞争失败却带租约", func(t *testing.T) {
		lease, acquired, err := convertOrphanCleanupAcquireResult(
			distributedlock.AcquireResult{
				Acquired: false,
				Lease:    &distributedlock.Lease{},
			},
		)

		if lease != nil || acquired || !errors.Is(err, errOrphanCleanupLockUnavailable) {
			t.Fatalf("违反不变量必须收敛为不可用错误：lease=%v acquired=%v err=%v", lease, acquired, err)
		}
	})

	t.Run("正常竞争失败", func(t *testing.T) {
		lease, acquired, err := convertOrphanCleanupAcquireResult(
			distributedlock.AcquireResult{},
		)

		if lease != nil || acquired || err != nil {
			t.Fatalf("竞争失败必须是三态里的空结果：lease=%v acquired=%v err=%v", lease, acquired, err)
		}
	})

	t.Run("成功且带租约", func(t *testing.T) {
		lease, acquired, err := convertOrphanCleanupAcquireResult(
			distributedlock.AcquireResult{
				Acquired: true,
				Lease:    &distributedlock.Lease{},
			},
		)

		if lease == nil || !acquired || err != nil {
			t.Fatalf("成功必须返回租约：lease=%v acquired=%v err=%v", lease, acquired, err)
		}
	})
}

// TestNewOrphanCleanupLocker_RequiresSharedClient 证明没有共享客户端时不会构造出锁适配器：
// 孤儿清理宁可暂停，也不退化成无锁清理。
func TestNewOrphanCleanupLocker_RequiresSharedClient(
	t *testing.T,
) {
	locker, err := newOrphanCleanupLocker(nil, nil)

	if locker != nil || !errors.Is(err, errOrphanCleanupLockUnavailable) {
		t.Fatalf("缺少共享客户端必须返回稳定错误：locker=%v err=%v", locker, err)
	}
}

// TestMonitorOrphanObjects_SkipsRoundWhenLockHeldByAnotherInstance 证明正常竞争失败时
// 不清理、不续租、不释放、不重试，并且只记 Debug。
func TestMonitorOrphanObjects_SkipsRoundWhenLockHeldByAnotherInstance(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{acquired: false},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfig(),
		logger,
	)

	// 等到多次抢锁尝试发生：竞争失败不退出循环，也不做进程内重试。
	waitOrphanCleanupCondition(t, "多次抢锁尝试", func() bool {
		return locker.callCount() >= 3
	})

	// 竞争失败的多轮里，清理、续租、释放都必须保持零调用。
	if runner.callCount() != 0 {
		t.Fatalf("竞争失败时不得执行清理：%d", runner.callCount())
	}

	snapshot := lease.snapshot()
	if snapshot.renewCalls != 0 || snapshot.releaseCalls != 0 {
		t.Fatalf("竞争失败时不得续租或释放：%+v", snapshot)
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	// 每一轮竞争失败都记一次 Debug：断言「至少一次」而不是恰好一次，避免依赖轮数。
	requireOrphanCleanupLogAtLeast(
		t,
		logs,
		zapcore.DebugLevel,
		"orphan object cleanup skipped; lock held by another instance",
		1,
	)
	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
}

// TestMonitorOrphanObjects_LockUnavailableSkipsRoundAndRecoversInSameMonitor 证明同一个监控
// 循环里：第一次周期抢锁失败只跳过本轮，循环不退出，第二次周期自动恢复并真正执行清理。
func TestMonitorOrphanObjects_LockUnavailableSkipsRoundAndRecoversInSameMonitor(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gate := make(chan struct{})

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{err: errors.New("lock backend unavailable")},
		orphanCleanupLockerStep{lease: lease, acquired: true, block: gate},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfig(),
		logger,
	)

	// 第一周期锁不可用：警告在抢锁返回错误之后才写，因此先等它出现。
	// 此时第二周期被脚本里的门挡在抢锁里，所以日志条数与清理计数都还是稳定的。
	waitOrphanCleanupSignal(t, locker.failed, "第一周期抢锁失败")
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup skipped; distributed lock unavailable",
		1,
	)

	if runner.callCount() != 0 {
		t.Fatalf("锁不可用时不得执行清理：%d", runner.callCount())
	}

	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup skipped; distributed lock unavailable",
		1,
	)

	// 第二周期被第二步阻塞在抢锁里，因此此刻的计数仍然稳定。
	waitOrphanCleanupCondition(t, "第二周期抢锁尝试", func() bool {
		return locker.callCount() >= 2
	})

	if runner.callCount() != 0 {
		t.Fatalf("第二周期尚未取得租约时不得执行清理：%d", runner.callCount())
	}

	close(gate)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "第二周期释放租约")

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	// 监控退出后计数不再变化：恢复后的周期确实执行过清理。
	if runner.callCount() < 1 {
		t.Fatalf("恢复后的周期必须执行清理：%d", runner.callCount())
	}
}

// TestMonitorOrphanObjects_ParentCancelledDuringAcquireExitsQuietly 证明父上下文取消导致
// 抢锁失败时安静退出，不记录误导性的依赖故障。
func TestMonitorOrphanObjects_ParentCancelledDuringAcquireExitsQuietly(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())

	gate := make(chan struct{})
	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{acquired: false, block: gate},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfig(),
		logger,
	)

	waitOrphanCleanupCondition(t, "抢锁尝试", func() bool {
		return locker.callCount() >= 1
	})

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	if runner.callCount() != 0 {
		t.Fatalf("取消后不得执行清理：%d", runner.callCount())
	}

	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
}

// TestMonitorOrphanObjects_InvalidConfigStopsWithoutPanic 证明非法配置安全停止监控。
func TestMonitorOrphanObjects_InvalidConfigStopsWithoutPanic(
	t *testing.T,
) {
	cases := map[string]func(orphanCleanupMonitorConfig) orphanCleanupMonitorConfig{
		"周期为零": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.cleanupInterval = 0

			return config
		},
		"租期为零": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.leaseTTL = 0

			return config
		},
		"续租间隔为零": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.renewInterval = 0

			return config
		},
		"续租间隔不小于租期": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.renewInterval = config.leaseTTL

			return config
		},
		"释放超时为零": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.releaseTimeout = 0

			return config
		},
		"资源名为空": func(config orphanCleanupMonitorConfig) orphanCleanupMonitorConfig {
			config.resource = ""

			return config
		},
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			runner := newOrphanCleanupRunnerFake()
			locker := newOrphanCleanupLockerFake(
				orphanCleanupLockerStep{acquired: false},
			)
			logger, logs := newOrphanCleanupTestLogger()

			done := startOrphanCleanupMonitor(
				context.Background(),
				runner,
				locker,
				mutate(testOrphanCleanupMonitorConfig()),
				logger,
			)

			waitOrphanCleanupSignal(t, done, "监控退出")

			if locker.callCount() != 0 || runner.callCount() != 0 {
				t.Fatal("非法配置下不得抢锁或清理")
			}

			requireOrphanCleanupLog(
				t,
				logs,
				zapcore.WarnLevel,
				"orphan object cleanup monitor configuration invalid; monitor stopped",
				1,
			)
		})
	}
}

// TestMonitorOrphanObjects_RunsCleanupAfterAcquiringLock 证明取得租约后执行清理并释放。
func TestMonitorOrphanObjects_RunsCleanupAfterAcquiringLock(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupSignal(t, runner.started, "清理开始")
	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		1,
	)

	if runner.callCount() != 1 {
		t.Fatalf("取得租约后必须执行一次清理：%d", runner.callCount())
	}

	// 短清理在第一次续租之前就结束了，因此租期足够长时续租必须零调用。
	snapshot := lease.snapshot()
	if snapshot.renewCalls != 0 {
		t.Fatalf("短清理不得触发续租：%+v", snapshot)
	}

	if snapshot.releaseCalls != 1 {
		t.Fatalf("每轮必须释放一次租约：%+v", snapshot)
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")
}

// TestMonitorOrphanObjects_LogsCleanupStatsOnSuccess 证明成功日志保留五项统计。
func TestMonitorOrphanObjects_LogsCleanupStatsOnSuccess(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()
	runner.result = service.OrphanCleanupResult{
		Scanned:       11,
		Eligible:      7,
		Referenced:    3,
		RecentSkipped: 1,
		Deleted:       4,
	}
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	entry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		1,
	)
	fields := entry.ContextMap()

	for field, want := range map[string]int64{
		"scanned":        11,
		"eligible":       7,
		"referenced":     3,
		"recent_skipped": 1,
		"deleted":        4,
	} {
		if fields[field] != want {
			t.Fatalf("成功日志字段 %s 应为 %d，实际 %v", field, want, fields[field])
		}
	}
}

// TestMonitorOrphanObjects_LongCleanupRenewsAtLeastOnce 证明长清理至少续租一次，
// 并且续租之后才释放。
func TestMonitorOrphanObjects_LongCleanupRenewsAtLeastOnce(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()

	// 清理等到第一次成功续租之后再返回。
	runner.onCleanup = func(ctx context.Context) {
		select {
		case <-lease.renewed:
		case <-ctx.Done():
		}
	}

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testOrphanCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startOrphanCleanupMonitor(ctx, runner, locker, config, logger)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()
	if snapshot.renewCalls < 1 {
		t.Fatalf("长清理必须至少续租一次：%+v", snapshot)
	}

	if snapshot.releaseCalls != 1 {
		t.Fatalf("每轮必须释放一次租约：%+v", snapshot)
	}

	// 释放开始后不得再续租：主流程必须先等续租器退出。
	if snapshot.renewAfterRelease != 0 {
		t.Fatalf("释放开始后不得再续租：%+v", snapshot)
	}

	// 续租必须发生在释放之前。
	released := false
	for _, event := range snapshot.events {
		if event == "release" {
			released = true

			continue
		}

		if released {
			t.Fatalf("释放之后不得出现续租事件：%v", snapshot.events)
		}
	}
}

// TestMonitorOrphanObjects_CleanupFailureStillReleases 证明清理业务失败仍然释放锁，
// 并保留原有的重试警告。
func TestMonitorOrphanObjects_CleanupFailureStillReleases(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	runner := newOrphanCleanupRunnerFake()
	runner.failure = errors.New("attachment reference check failed")
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup failed; will retry",
		1,
	)

	if snapshot := lease.snapshot(); snapshot.releaseCalls != 1 {
		t.Fatalf("清理失败也必须释放锁：%+v", snapshot)
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.ErrorLevel)
}

// TestMonitorOrphanObjects_LockLostCancelsCleanup 证明续租返回 false 时取消本轮清理上下文，
// 只记录锁丢失，并仍用安全释放路径处理租约。
func TestMonitorOrphanObjects_LockLostCancelsCleanup(
	t *testing.T,
) {
	testOrphanCleanupRenewFailure(
		t,
		func(lease *orphanCleanupLeaseFake) {
			lease.renewResults = []bool{false}
		},
		"orphan object cleanup cancelled; distributed lock lost",
		"orphan object cleanup cancelled; distributed lock renewal failed",
	)
}

// TestMonitorOrphanObjects_RenewFailureCancelsCleanup 证明续租报错时同样取消本轮清理上下文，
// 日志与锁丢失区分。
func TestMonitorOrphanObjects_RenewFailureCancelsCleanup(
	t *testing.T,
) {
	testOrphanCleanupRenewFailure(
		t,
		func(lease *orphanCleanupLeaseFake) {
			lease.renewErrors = []error{errors.New("renew command failed")}
		},
		"orphan object cleanup cancelled; distributed lock renewal failed",
		"orphan object cleanup cancelled; distributed lock lost",
	)
}

// testOrphanCleanupRenewFailure 驱动一轮续租异常：清理必须观察到取消、日志只出现期望的那一条、
// 不得出现通用清理失败，并且租约仍被安全释放。
func testOrphanCleanupRenewFailure(
	t *testing.T,
	driveLease func(lease *orphanCleanupLeaseFake),
	expectedMessage string,
	unexpectedMessage string,
) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	driveLease(lease)

	runner := newOrphanCleanupRunnerFake()
	runner.hold = make(chan struct{})

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testOrphanCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startOrphanCleanupMonitor(ctx, runner, locker, config, logger)

	waitOrphanCleanupSignal(t, runner.cancelled, "清理观察到上下文取消")
	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(t, logs, zapcore.WarnLevel, expectedMessage, 1)

	snapshot := lease.snapshot()
	if snapshot.releaseCalls != 1 {
		t.Fatalf("续租异常后仍必须释放一次租约：%+v", snapshot)
	}

	if snapshot.releaseContextErr != nil {
		t.Fatalf("释放上下文必须独立有效：%+v", snapshot)
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireOrphanCleanupLog(t, logs, zapcore.WarnLevel, expectedMessage, 1)
	requireOrphanCleanupLog(t, logs, zapcore.WarnLevel, unexpectedMessage, 0)
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup failed; will retry",
		0,
	)
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		0,
	)
}

// TestMonitorOrphanObjects_RenewFailureKeepsMonitorRunning 证明续租异常只取消本轮，
// 监控循环继续存在并在下一周期重新尝试。
func TestMonitorOrphanObjects_RenewFailureKeepsMonitorRunning(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.renewErrors = []error{errors.New("renew command failed")}

	runner := newOrphanCleanupRunnerFake()
	runner.hold = make(chan struct{})

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, _ := newOrphanCleanupTestLogger()

	config := testOrphanCleanupMonitorConfig()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startOrphanCleanupMonitor(ctx, runner, locker, config, logger)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "第一轮释放租约")

	// 第二轮进入清理时监控仍在运行：续租异常只取消本轮。
	waitOrphanCleanupCondition(t, "第二轮清理开始", func() bool {
		return runner.callCount() >= 2
	})

	select {
	case <-done:
		t.Fatal("续租异常后监控不得退出")
	default:
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	if runner.callCount() < 2 {
		t.Fatalf("监控必须继续执行下一轮清理：%d", runner.callCount())
	}
}

// TestMonitorOrphanObjects_ReleaseNotOwnedLogsWarning 证明释放时已不再持有锁会记录稳定警告。
func TestMonitorOrphanObjects_ReleaseNotOwnedLogsWarning(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.releaseResult = false

	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup lock no longer owned at release",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.ErrorLevel)
}

// TestMonitorOrphanObjects_ReleaseErrorLogsWarning 证明释放报错会记录稳定警告，
// 但不改写已经完成的清理结果。
func TestMonitorOrphanObjects_ReleaseErrorLogsWarning(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.releaseErr = errors.New("release command failed")

	runner := newOrphanCleanupRunnerFake()
	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startOrphanCleanupMonitor(
		ctx,
		runner,
		locker,
		testOrphanCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup lock release failed; lease will expire",
		1,
	)
	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.ErrorLevel)
}

// TestOrphanCleanupReleaseTimeout_IsFiveSeconds 证明生产释放超时固定为 5 秒。
func TestOrphanCleanupReleaseTimeout_IsFiveSeconds(
	t *testing.T,
) {
	if orphanCleanupReleaseTimeout != 5*time.Second {
		t.Fatalf("生产释放超时必须固定为 5 秒：%v", orphanCleanupReleaseTimeout)
	}
}

// TestMonitorOrphanObjects_ExitWaitsForReleaseAndStaysQuiet 证明进程退出路径：
// 父上下文取消后清理收到取消、续租器先退出、释放阻塞期间监控完成通道不关闭、
// 释放收到独立有效上下文，并且父上下文结束时主结果不记录清理失败或成功。
func TestMonitorOrphanObjects_ExitWaitsForReleaseAndStaysQuiet(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	releaseGate := make(chan struct{})

	lease := newOrphanCleanupLeaseFake()
	lease.holdRelease = releaseGate

	runner := newOrphanCleanupRunnerFake()
	runner.hold = make(chan struct{})

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	// 续租间隔很短：一旦释放与续租发生重叠，renewAfterRelease 会立刻暴露出来。
	config := testOrphanCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startOrphanCleanupMonitor(ctx, runner, locker, config, logger)

	waitOrphanCleanupSignal(t, runner.started, "清理开始")

	cancel()

	waitOrphanCleanupSignal(t, runner.cancelled, "清理观察到上下文取消")
	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")

	// 释放被阻塞期间，监控还没有返回，完成通道不得关闭。
	select {
	case <-done:
		t.Fatal("释放阻塞期间监控完成通道不得关闭")
	default:
	}

	close(releaseGate)

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()
	if snapshot.releaseCalls != 1 {
		t.Fatalf("退出路径必须释放一次租约：%+v", snapshot)
	}

	if snapshot.releaseContextErr != nil {
		t.Fatalf("父上下文已取消时释放仍必须收到独立有效上下文：%+v", snapshot)
	}

	if !snapshot.releaseContextDeadline {
		t.Fatal("释放上下文必须带独立超时")
	}

	if snapshot.renewAfterRelease != 0 {
		t.Fatalf("释放开始后不得再续租：%+v", snapshot)
	}

	// 父上下文正常取消：主结果保持安静，既不报清理失败也不报清理成功。
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"orphan object cleanup failed; will retry",
		0,
	)
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"orphan object cleanup completed",
		0,
	)
	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
}

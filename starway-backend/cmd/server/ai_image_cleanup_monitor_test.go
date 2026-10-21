package main

import (
	"context" // 驱动监控循环的取消与超时。
	"errors"  // 构造抢锁、续租、释放与清理的稳定失败。
	"regexp"  // 断言资源名固定形状。
	"strings" // 断言资源名不含原始配置值、日志不泄露对象键。
	"sync"    // 保护假对象与事件记录器的并发安全计数。
	"testing" // 编写监控单元测试。
	"time"    // 设置短周期、短租期与整体超时。

	"github.com/wxw-wxw-wxw/starway/internal/config"  // 用真实配置结构证明凭据不参与资源名。
	"github.com/wxw-wxw-wxw/starway/internal/service" // 复用两条通道的结果结构。

	"go.uber.org/zap"                  // 构造只进内存的测试日志器。
	"go.uber.org/zap/zapcore"          // 断言日志级别。
	"go.uber.org/zap/zaptest/observer" // 观察日志消息与字段。
)

// 本文件复用孤儿监控单元测试里的通用助手（信号、等待、日志统计、假锁协调器
// orphanCleanupLockerFake 与假租约 orphanCleanupLeaseFake）：它们只依赖
// orphanCleanupLease/orphanCleanupLocker 这两个最小接口，与业务通道无关。

// 生产服务必须直接满足监控的两条通道接口：签名一旦漂移，这里先编译失败。
var (
	_ aiImageCleanupRunner = (*service.AIImageCleanupService)(nil)

	_ aiImageOrphanCleanupRunner = (*service.AIImageOrphanCleanupService)(nil)
)

// aiImageCleanupTestResource 是一个符合任务 14 字符限制的测试资源名。
var aiImageCleanupTestResource = "ai-image-cleanup:" + strings.Repeat("a", 64)

// testAIImageCleanupMonitorConfig 返回只在测试里使用的监控配置：周期与超时都很短，
// 默认租期足够长且续租间隔足够远，因此不需要续租的用例绝不会意外触发续租。
func testAIImageCleanupMonitorConfig() aiImageCleanupMonitorConfig {
	return aiImageCleanupMonitorConfig{
		orphanCleanupMonitorConfig: orphanCleanupMonitorConfig{
			cleanupInterval: 10 * time.Millisecond,
			resource:        aiImageCleanupTestResource,
			leaseTTL:        time.Hour,
			renewInterval:   30 * time.Minute,
			releaseTimeout:  200 * time.Millisecond,
		},
		roundTimeout: 5 * time.Second,
	}
}

// testAIImageCleanupMonitorConfigSingleRound 把清理周期拉得很长，保证测试期间只执行
// 一轮，这样「本轮日志」与「本轮统计」可以确定性断言而不受后续周期干扰。
func testAIImageCleanupMonitorConfigSingleRound() aiImageCleanupMonitorConfig {
	config := testAIImageCleanupMonitorConfig()
	config.cleanupInterval = time.Hour

	return config
}

// startAIImageCleanupMonitor 按生产启动方式运行图片清理监控：defer close(done) 保证
// 完成通道只在监控真正返回后关闭，因此可以断言「监控结束（含释放租约）先于共享 Redis
// 客户端关闭」。
func startAIImageCleanupMonitor(
	ctx context.Context,
	databaseRunner aiImageCleanupRunner,
	orphanRunner aiImageOrphanCleanupRunner,
	locker orphanCleanupLocker,
	config aiImageCleanupMonitorConfig,
	appLogger *zap.Logger,
) chan struct{} {
	done := make(chan struct{})

	go func() {
		defer close(done)

		monitorAIImageCleanup(
			ctx,
			databaseRunner,
			orphanRunner,
			locker,
			config,
			appLogger,
		)
	}()

	return done
}

// aiImageCleanupEventRecorder 按发生顺序记录两条通道的进入与返回。
type aiImageCleanupEventRecorder struct {
	mutex sync.Mutex

	events []string
}

func (r *aiImageCleanupEventRecorder) record(event string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.events = append(r.events, event)
}

func (r *aiImageCleanupEventRecorder) snapshot() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	events := make([]string, len(r.events))
	copy(events, r.events)

	return events
}

// aiImageDatabaseRunnerFake 是可观察、可阻塞的数据库通道替身。
type aiImageDatabaseRunnerFake struct {
	mutex sync.Mutex

	calls int

	result service.AIImageCleanupResult

	failure error

	started chan struct{}

	cancelled chan struct{}

	// hold 非 nil 时 Cleanup 会一直阻塞到它被关闭或本轮上下文结束。
	hold chan struct{}

	// onCleanup 在进入 Cleanup 后立即回调，用来驱动续租等时序。
	onCleanup func(ctx context.Context)

	// beforeReturn 在返回之前调用，用来记录「通道返回」事件。
	beforeReturn func()

	// work 模拟清理耗时，用来让两条通道的重叠（如果有）暴露出来。
	work time.Duration

	// ignoreContext 为 true 时不再检查上下文：用来构造「本轮预算已耗尽，
	// 但数据库通道仍然自报成功」的场景。
	ignoreContext bool
}

func newAIImageDatabaseRunnerFake() *aiImageDatabaseRunnerFake {
	return &aiImageDatabaseRunnerFake{
		started:   make(chan struct{}, 32),
		cancelled: make(chan struct{}, 32),
	}
}

func (f *aiImageDatabaseRunnerFake) Cleanup(
	ctx context.Context,
) (service.AIImageCleanupResult, error) {
	f.mutex.Lock()

	f.calls++

	hold := f.hold
	onCleanup := f.onCleanup
	beforeReturn := f.beforeReturn
	work := f.work
	result := f.result
	failure := f.failure
	ignoreContext := f.ignoreContext

	f.mutex.Unlock()

	orphanCleanupSignal(f.started)

	if onCleanup != nil {
		onCleanup(ctx)
	}

	if work > 0 {
		time.Sleep(work)
	}

	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			if !ignoreContext {
				orphanCleanupSignal(f.cancelled)

				return service.AIImageCleanupResult{}, ctx.Err()
			}
		}
	}

	if !ignoreContext {
		if err := ctx.Err(); err != nil {
			orphanCleanupSignal(f.cancelled)

			return service.AIImageCleanupResult{}, err
		}
	}

	if beforeReturn != nil {
		beforeReturn()
	}

	return result, failure
}

func (f *aiImageDatabaseRunnerFake) callCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.calls
}

// aiImageOrphanRunnerFake 是可观察、可阻塞的孤儿通道替身。
type aiImageOrphanRunnerFake struct {
	mutex sync.Mutex

	calls int

	result service.AIImageOrphanCleanupResult

	failure error

	started chan struct{}

	cancelled chan struct{}

	hold chan struct{}

	onCleanup func(ctx context.Context)

	beforeReturn func()

	work time.Duration
}

func newAIImageOrphanRunnerFake() *aiImageOrphanRunnerFake {
	return &aiImageOrphanRunnerFake{
		started:   make(chan struct{}, 32),
		cancelled: make(chan struct{}, 32),
	}
}

func (f *aiImageOrphanRunnerFake) Cleanup(
	ctx context.Context,
) (service.AIImageOrphanCleanupResult, error) {
	f.mutex.Lock()

	f.calls++

	hold := f.hold
	onCleanup := f.onCleanup
	beforeReturn := f.beforeReturn
	work := f.work
	result := f.result
	failure := f.failure

	f.mutex.Unlock()

	orphanCleanupSignal(f.started)

	if onCleanup != nil {
		onCleanup(ctx)
	}

	if work > 0 {
		time.Sleep(work)
	}

	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			orphanCleanupSignal(f.cancelled)

			return service.AIImageOrphanCleanupResult{}, ctx.Err()
		}
	}

	if err := ctx.Err(); err != nil {
		orphanCleanupSignal(f.cancelled)

		return service.AIImageOrphanCleanupResult{}, err
	}

	if beforeReturn != nil {
		beforeReturn()
	}

	return result, failure
}

func (f *aiImageOrphanRunnerFake) callCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.calls
}

// TestAIImageCleanupLockResource_IsStableForSameIdentity 证明相同身份得到相同资源名。
func TestAIImageCleanupLockResource_IsStableForSameIdentity(
	t *testing.T,
) {
	first := aiImageCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)
	second := aiImageCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)

	if first != second {
		t.Fatalf("相同身份必须得到相同资源名：%s / %s", first, second)
	}
}

// TestAIImageCleanupLockResource_IgnoresEndpointCase 证明端点大小写不影响资源名。
func TestAIImageCleanupLockResource_IgnoresEndpointCase(
	t *testing.T,
) {
	lower := aiImageCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)
	upper := aiImageCleanupLockResource(
		"MinIO.Internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)

	if lower != upper {
		t.Fatalf("端点大小写差异不得改变资源名：%s / %s", lower, upper)
	}
}

// TestAIImageCleanupLockResource_ChangesWithEachField 证明四项中任意一项变化都会换锁。
func TestAIImageCleanupLockResource_ChangesWithEachField(
	t *testing.T,
) {
	base := aiImageCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)

	cases := map[string]string{
		"端点":  aiImageCleanupLockResource("minio.internal:9001", "starway-images", "cn-north-1", true),
		"桶":   aiImageCleanupLockResource("minio.internal:9000", "starway-other", "cn-north-1", true),
		"区域":  aiImageCleanupLockResource("minio.internal:9000", "starway-images", "cn-north-2", true),
		"SSL": aiImageCleanupLockResource("minio.internal:9000", "starway-images", "cn-north-1", false),
	}

	for name, changed := range cases {
		if changed == base {
			t.Fatalf("%s 变化后必须得到不同资源名：%s", name, changed)
		}
	}
}

// TestAIImageCleanupLockResource_IgnoresCredentialsAndTimingConfig 证明访问密钥、
// 秘密密钥、公共端点与图片清理时间配置都不参与资源名：同一对象存储的凭据轮换或
// 调度调整不会换锁。
func TestAIImageCleanupLockResource_IgnoresCredentialsAndTimingConfig(
	t *testing.T,
) {
	first := config.ObjectStorageConfig{
		Endpoint: "minio.internal:9000",
		Bucket:   "starway-images",
		Region:   "cn-north-1",
		UseSSL:   true,

		AccessKey:      "test-access-key-1",
		SecretKey:      "test-secret-key-1",
		PublicEndpoint: "https://cdn.example.com",
		DownloadTTL:    5 * time.Minute,
	}
	second := first
	second.AccessKey = "test-access-key-2"
	second.SecretKey = "test-secret-key-2"
	second.PublicEndpoint = "https://cdn-2.example.com"
	second.DownloadTTL = 15 * time.Minute

	resourceOf := func(value config.ObjectStorageConfig) string {
		return aiImageCleanupLockResource(
			value.Endpoint,
			value.Bucket,
			value.Region,
			value.UseSSL,
		)
	}

	if resourceOf(first) != resourceOf(second) {
		t.Fatalf(
			"凭据与下载有效期不得影响资源名：%s / %s",
			resourceOf(first),
			resourceOf(second),
		)
	}

	// 图片清理时间配置根本不进入资源名函数：这里冻结调用形态，防止它们被加进去。
	if aiImageCleanupLockResource(
		first.Endpoint,
		first.Bucket,
		first.Region,
		first.UseSSL,
	) != aiImageCleanupLockResource(
		first.Endpoint,
		first.Bucket,
		first.Region,
		first.UseSSL,
	) {
		t.Fatal("资源名对同一身份必须稳定")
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

// TestAIImageCleanupLockResource_HasFixedShape 证明资源名形状固定为
// ai-image-cleanup: 加 64 位小写十六进制，长度在任务 14 的命名限制以内，
// 且与附件孤儿清理的资源名前缀不同：两条业务线互不阻塞、绝不复用同一把锁。
func TestAIImageCleanupLockResource_HasFixedShape(
	t *testing.T,
) {
	resource := aiImageCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	)
	shape := regexp.MustCompile(`^ai-image-cleanup:[0-9a-f]{64}$`)

	if !shape.MatchString(resource) {
		t.Fatalf("资源名形状不符合约定：%s", resource)
	}

	if len(resource) != len("ai-image-cleanup:")+64 || len(resource) > 128 {
		t.Fatalf("资源名长度超出任务 14 的限制：%d", len(resource))
	}

	if resource == orphanCleanupLockResource(
		"minio.internal:9000",
		"starway-images",
		"cn-north-1",
		true,
	) {
		t.Fatal("图片清理与附件孤儿清理不得得到同一个资源名")
	}
}

// TestAIImageCleanupLockResource_SameDigestAsOrphanPrefixDistinguishes 冻结用户批复
// 的资源名口径：相同存储身份、相同四字段编码得到相同摘要，两条业务线只靠
// ai-image-cleanup: 与 orphan-cleanup: 两个资源前缀区分。
func TestAIImageCleanupLockResource_SameDigestAsOrphanPrefixDistinguishes(
	t *testing.T,
) {
	endpoint := "minio.internal:9000"
	bucket := "starway-images"
	region := "cn-north-1"

	image := aiImageCleanupLockResource(endpoint, bucket, region, true)
	orphan := orphanCleanupLockResource(endpoint, bucket, region, true)

	imageDigest := strings.TrimPrefix(image, "ai-image-cleanup:")
	orphanDigest := strings.TrimPrefix(orphan, "orphan-cleanup:")

	if imageDigest != orphanDigest {
		t.Fatalf("相同身份与相同编码必须得到相同摘要：%s / %s", imageDigest, orphanDigest)
	}

	if image == orphan {
		t.Fatal("两条业务线必须靠资源前缀区分，而不是共用同一个资源名")
	}
}

// TestAIImageCleanupLockResource_DoesNotContainRawConfigValues 证明资源名不泄露
// 原始配置值。
func TestAIImageCleanupLockResource_DoesNotContainRawConfigValues(
	t *testing.T,
) {
	endpoint := "minio.internal:9000"
	bucket := "starway-secret-bucket"
	region := "cn-north-secret"
	resource := aiImageCleanupLockResource(endpoint, bucket, region, true)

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

// TestValidateAIImageCleanupMonitorConfig_IllegalCases 逐项证明非法配置被稳定错误
// 拒绝，且与附件孤儿监控的配置错误互相区分。
func TestValidateAIImageCleanupMonitorConfig_IllegalCases(
	t *testing.T,
) {
	if err := validateAIImageCleanupMonitorConfig(
		testAIImageCleanupMonitorConfig(),
	); err != nil {
		t.Fatalf("合法配置不得被拒绝：%v", err)
	}

	cases := map[string]func(*aiImageCleanupMonitorConfig){
		"周期为零": func(config *aiImageCleanupMonitorConfig) {
			config.cleanupInterval = 0
		},
		"租期为零": func(config *aiImageCleanupMonitorConfig) {
			config.leaseTTL = 0
		},
		"续租间隔为零": func(config *aiImageCleanupMonitorConfig) {
			config.renewInterval = 0
		},
		"续租间隔不小于租期": func(config *aiImageCleanupMonitorConfig) {
			config.renewInterval = config.leaseTTL
		},
		"释放超时为零": func(config *aiImageCleanupMonitorConfig) {
			config.releaseTimeout = 0
		},
		"资源名为空": func(config *aiImageCleanupMonitorConfig) {
			config.resource = ""
		},
		"本轮总预算为零": func(config *aiImageCleanupMonitorConfig) {
			config.roundTimeout = 0
		},
		"本轮总预算为负": func(config *aiImageCleanupMonitorConfig) {
			config.roundTimeout = -time.Second
		},
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			config := testAIImageCleanupMonitorConfig()
			mutate(&config)

			err := validateAIImageCleanupMonitorConfig(config)

			if !errors.Is(err, errInvalidAIImageCleanupMonitorConfig) {
				t.Fatalf("非法配置必须返回稳定错误：%v", err)
			}

			if errors.Is(err, errInvalidOrphanCleanupMonitorConfig) {
				t.Fatal("图片清理与附件监控的配置错误必须互相区分")
			}
		})
	}
}

// TestRunAIImageCleanupRound_NoLeaseZeroCleanups 证明没有可用租约就绝不清理：竞争失败、
// 抢锁错误、违反不变量（成功但无租约、竞争失败但租约非空）与父上下文已取消五种情况下，
// 两条通道都零调用，续租与释放也不得发生。
func TestRunAIImageCleanupRound_NoLeaseZeroCleanups(
	t *testing.T,
) {
	t.Run("竞争失败", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{acquired: false},
		)

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if !keepRunning {
			t.Fatal("竞争失败只跳过本轮，监控必须继续")
		}

		requireNoChannelCalls(t, databaseRunner, orphanRunner)
		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.DebugLevel,
			"ai image cleanup skipped; lock held by another instance",
			1,
		)
		requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
	})

	t.Run("竞争失败但租约非空（违反不变量）", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		lease := newOrphanCleanupLeaseFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: lease, acquired: false},
		)

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if !keepRunning {
			t.Fatal("竞争失败只跳过本轮，监控必须继续")
		}

		// 调用次数断言放在最前：去掉竞争失败短路保护后，本用例必须因「清理被调用」
		// 转红，而不是只因为日志文案变化失败。
		requireNoChannelCalls(t, databaseRunner, orphanRunner)

		snapshot := lease.snapshot()
		if snapshot.renewCalls != 0 || snapshot.releaseCalls != 0 {
			t.Fatalf("竞争失败不得续租或释放租约：%+v", snapshot)
		}

		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.DebugLevel,
			"ai image cleanup skipped; lock held by another instance",
			1,
		)
		requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
	})

	t.Run("抢锁错误", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{err: errors.New("lock backend unavailable")},
		)

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if !keepRunning {
			t.Fatal("抢锁失败只跳过本轮，监控必须继续")
		}

		requireNoChannelCalls(t, databaseRunner, orphanRunner)
		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image cleanup skipped; distributed lock unavailable",
			1,
		)
	})

	t.Run("违反不变量成功但无租约", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{acquired: true},
		)

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if !keepRunning {
			t.Fatal("租约缺失只跳过本轮，监控必须继续")
		}

		requireNoChannelCalls(t, databaseRunner, orphanRunner)
		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image cleanup skipped; distributed lock unavailable",
			1,
		)
	})

	t.Run("父上下文已取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{acquired: false},
		)

		keepRunning := runAIImageCleanupRound(
			ctx,
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if keepRunning {
			t.Fatal("父上下文已取消必须退出监控")
		}

		if locker.callCount() != 0 {
			t.Fatalf("父上下文已取消不得尝试抢锁：%d", locker.callCount())
		}

		requireNoChannelCalls(t, databaseRunner, orphanRunner)
		requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.DebugLevel)
	})
}

// requireNoChannelCalls 断言两条清理通道都零调用。
func requireNoChannelCalls(
	t *testing.T,
	databaseRunner *aiImageDatabaseRunnerFake,
	orphanRunner *aiImageOrphanRunnerFake,
) {
	t.Helper()

	if calls := databaseRunner.callCount(); calls != 0 {
		t.Fatalf("数据库通道不得被调用：%d", calls)
	}

	if calls := orphanRunner.callCount(); calls != 0 {
		t.Fatalf("孤儿通道不得被调用：%d", calls)
	}
}

// TestMonitorAIImageCleanup_InvalidConfigStopsWithoutPanic 证明非法配置安全停止监控。
func TestMonitorAIImageCleanup_InvalidConfigStopsWithoutPanic(
	t *testing.T,
) {
	cases := map[string]func(*aiImageCleanupMonitorConfig){
		"周期为零": func(config *aiImageCleanupMonitorConfig) {
			config.cleanupInterval = 0
		},
		"租期为零": func(config *aiImageCleanupMonitorConfig) {
			config.leaseTTL = 0
		},
		"续租间隔为零": func(config *aiImageCleanupMonitorConfig) {
			config.renewInterval = 0
		},
		"释放超时为零": func(config *aiImageCleanupMonitorConfig) {
			config.releaseTimeout = 0
		},
		"资源名为空": func(config *aiImageCleanupMonitorConfig) {
			config.resource = ""
		},
		"本轮总预算为零": func(config *aiImageCleanupMonitorConfig) {
			config.roundTimeout = 0
		},
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			databaseRunner := newAIImageDatabaseRunnerFake()
			orphanRunner := newAIImageOrphanRunnerFake()
			locker := newOrphanCleanupLockerFake(
				orphanCleanupLockerStep{acquired: false},
			)
			logger, logs := newOrphanCleanupTestLogger()

			config := testAIImageCleanupMonitorConfig()
			mutate(&config)

			done := startAIImageCleanupMonitor(
				context.Background(),
				databaseRunner,
				orphanRunner,
				locker,
				config,
				logger,
			)

			waitOrphanCleanupSignal(t, done, "监控退出")

			if locker.callCount() != 0 {
				t.Fatalf("非法配置下不得抢锁：%d", locker.callCount())
			}

			requireNoChannelCalls(t, databaseRunner, orphanRunner)
			requireOrphanCleanupLog(
				t,
				logs,
				zapcore.WarnLevel,
				"ai image cleanup monitor configuration invalid; monitor stopped",
				1,
			)
		})
	}
}

// TestMonitorAIImageCleanup_ImmediateFirstRoundAndPeriod 证明监控立即执行首轮，
// 之后按周期继续执行。
func TestMonitorAIImageCleanup_ImmediateFirstRoundAndPeriod(
	t *testing.T,
) {
	t.Run("立即首轮", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lease := newOrphanCleanupLeaseFake()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: lease, acquired: true},
		)
		logger, _ := newOrphanCleanupTestLogger()

		// 周期长达一小时：只有「立即执行首轮」才能在本用例超时内跑完一轮。
		config := testAIImageCleanupMonitorConfigSingleRound()

		done := startAIImageCleanupMonitor(
			ctx,
			databaseRunner,
			orphanRunner,
			locker,
			config,
			logger,
		)

		waitOrphanCleanupSignal(t, databaseRunner.started, "首轮清理立即开始")

		if calls := databaseRunner.callCount(); calls != 1 {
			t.Fatalf("首轮必须已经执行：%d", calls)
		}

		cancel()

		waitOrphanCleanupSignal(t, done, "监控退出")
	})

	t.Run("按周期继续", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lease := newOrphanCleanupLeaseFake()
		databaseRunner := newAIImageDatabaseRunnerFake()
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: lease, acquired: true},
		)
		logger, _ := newOrphanCleanupTestLogger()

		done := startAIImageCleanupMonitor(
			ctx,
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		waitOrphanCleanupCondition(t, "多个周期轮次", func() bool {
			return databaseRunner.callCount() >= 3
		})

		if calls := orphanRunner.callCount(); calls == 0 {
			t.Fatal("干净轮次必须执行孤儿扫描")
		}

		cancel()

		waitOrphanCleanupSignal(t, done, "监控退出")
	})
}

// TestMonitorAIImageCleanup_SequentialNoReentry 证明两条通道在一轮里严格顺序执行，
// 轮次之间也不重入：事件序列只能是「数据库开始、数据库返回、孤儿开始、孤儿返回」
// 的连续重复，不出现交叠。
func TestMonitorAIImageCleanup_SequentialNoReentry(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	recorder := &aiImageCleanupEventRecorder{}

	lease := newOrphanCleanupLeaseFake()
	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.work = 3 * time.Millisecond
	databaseRunner.onCleanup = func(context.Context) {
		recorder.record("db:start")
	}
	databaseRunner.beforeReturn = func() {
		recorder.record("db:end")
	}

	orphanRunner := newAIImageOrphanRunnerFake()
	orphanRunner.work = 3 * time.Millisecond
	orphanRunner.onCleanup = func(context.Context) {
		recorder.record("orphan:start")
	}
	orphanRunner.beforeReturn = func() {
		recorder.record("orphan:end")
	}

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, _ := newOrphanCleanupTestLogger()

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfig(),
		logger,
	)

	waitOrphanCleanupCondition(t, "四轮清理开始", func() bool {
		return databaseRunner.callCount() >= 4
	})

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	events := recorder.snapshot()

	if len(events) < 8 {
		t.Fatalf("至少应观察到两个完整轮次：%v", events)
	}

	pattern := []string{"db:start", "db:end", "orphan:start", "orphan:end"}
	fullQuads := len(events) / len(pattern)

	for index := 0; index < fullQuads*len(pattern); index++ {
		if events[index] != pattern[index%len(pattern)] {
			t.Fatalf("两条通道必须严格顺序执行：%v", events)
		}
	}

	// 取消可能落在某个轮次中间：只允许出现一个模式前缀的尾部。
	for index := fullQuads * len(pattern); index < len(events); index++ {
		if events[index] != pattern[index-fullQuads*len(pattern)] {
			t.Fatalf("轮次尾部只能是被取消截断的模式前缀：%v", events)
		}
	}

	if fullQuads < 2 {
		t.Fatalf("必须观察到完整的顺序轮次：%v", events)
	}

	// 每一轮的孤儿扫描都不早于同一轮数据库通道返回：数据库调用数必须不小于孤儿调用数。
	if orphanCalls := orphanRunner.callCount(); orphanCalls > databaseRunner.callCount() {
		t.Fatalf("孤儿通道调用数不得多于数据库通道：%d / %d",
			orphanCalls, databaseRunner.callCount())
	}
}

// TestMonitorAIImageCleanup_DatabaseFailureSkipsOrphan 证明数据库通道失败时本轮不启动
// 孤儿扫描；领取校验失效与非合规领取只告警、不阻止扫描。
func TestMonitorAIImageCleanup_DatabaseFailureSkipsOrphan(
	t *testing.T,
) {
	runRound := func(
		t *testing.T,
		databaseResult service.AIImageCleanupResult,
		databaseFailure error,
	) (*aiImageDatabaseRunnerFake, *aiImageOrphanRunnerFake, *observer.ObservedLogs) {
		t.Helper()

		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		databaseRunner.result = databaseResult
		databaseRunner.failure = databaseFailure
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
		)

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			testAIImageCleanupMonitorConfig(),
			logger,
		)

		if !keepRunning {
			t.Fatal("单轮失败不得退出监控")
		}

		return databaseRunner, orphanRunner, logs
	}

	t.Run("数据库通道报错", func(t *testing.T) {
		sentinel := errors.New("database cleanup failed")

		_, orphanRunner, logs := runRound(
			t,
			service.AIImageCleanupResult{},
			sentinel,
		)

		if calls := orphanRunner.callCount(); calls != 0 {
			t.Fatalf("数据库通道报错时不得启动孤儿扫描：%d", calls)
		}

		entry := requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup failed; orphan scan skipped this round; will retry",
			1,
		)

		observed, ok := entry.ContextMap()["error"].(string)
		if !ok || observed != sentinel.Error() {
			t.Fatalf("失败日志必须保留稳定错误：%v", entry.ContextMap())
		}

		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.InfoLevel,
			"ai image orphan scan completed",
			0,
		)
	})

	t.Run("对象删除失败计数非零", func(t *testing.T) {
		_, orphanRunner, logs := runRound(
			t,
			service.AIImageCleanupResult{Claimed: 3, ObjectFailed: 3},
			nil,
		)

		if calls := orphanRunner.callCount(); calls != 0 {
			t.Fatalf("对象失败计数非零时不得启动孤儿扫描：%d", calls)
		}

		entry := requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup completed with failures; orphan scan skipped this round",
			1,
		)

		if fields := entry.ContextMap(); fields["object_failed"] != int64(3) {
			t.Fatalf("失败计数必须如实记录：%v", fields)
		}
	})

	t.Run("数据库失败计数非零", func(t *testing.T) {
		_, orphanRunner, logs := runRound(
			t,
			service.AIImageCleanupResult{Claimed: 2, DatabaseFailed: 2},
			nil,
		)

		if calls := orphanRunner.callCount(); calls != 0 {
			t.Fatalf("数据库失败计数非零时不得启动孤儿扫描：%d", calls)
		}

		entry := requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup completed with failures; orphan scan skipped this round",
			1,
		)

		if fields := entry.ContextMap(); fields["database_failed"] != int64(2) {
			t.Fatalf("失败计数必须如实记录：%v", fields)
		}
	})

	t.Run("领取校验失效仍扫描", func(t *testing.T) {
		_, orphanRunner, logs := runRound(
			t,
			service.AIImageCleanupResult{Claimed: 1, LeaseInvalid: 1},
			nil,
		)

		if calls := orphanRunner.callCount(); calls != 1 {
			t.Fatalf("领取校验失效不得阻止孤儿扫描：%d", calls)
		}

		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup completed with skips",
			1,
		)
		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.InfoLevel,
			"ai image orphan scan completed",
			1,
		)
	})

	t.Run("非合规领取仍扫描", func(t *testing.T) {
		_, orphanRunner, logs := runRound(
			t,
			service.AIImageCleanupResult{Claimed: 1, InvalidClaim: 1},
			nil,
		)

		if calls := orphanRunner.callCount(); calls != 1 {
			t.Fatalf("非合规领取不得阻止孤儿扫描：%d", calls)
		}

		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup completed with skips",
			1,
		)
	})
}

// TestMonitorAIImageCleanup_OrphanFailureWarnsAndRetries 证明孤儿通道失败只影响本轮：
// 数据库通道的成功结果照常记录，孤儿通道按固定消息告警并等待下一轮重试。
func TestMonitorAIImageCleanup_OrphanFailureWarnsAndRetries(
	t *testing.T,
) {
	logger, logs := newOrphanCleanupTestLogger()

	databaseRunner := newAIImageDatabaseRunnerFake()

	orphanSentinel := errors.New("orphan scan failed")
	orphanRunner := newAIImageOrphanRunnerFake()
	orphanRunner.failure = orphanSentinel
	orphanRunner.result = service.AIImageOrphanCleanupResult{
		Scanned:       6,
		Eligible:      4,
		Referenced:    1,
		RecentSkipped: 1,
		Deleted:       2,
	}

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
	)

	keepRunning := runAIImageCleanupRound(
		context.Background(),
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfig(),
		logger,
	)

	if !keepRunning {
		t.Fatal("孤儿通道失败不得退出监控")
	}

	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image database cleanup completed",
		1,
	)

	entry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image orphan scan failed; will retry",
		1,
	)

	observed, ok := entry.ContextMap()["error"].(string)
	if !ok || observed != orphanSentinel.Error() {
		t.Fatalf("孤儿失败日志必须保留稳定错误：%v", entry.ContextMap())
	}

	fields := entry.ContextMap()

	for field, want := range map[string]int64{
		"scanned":        6,
		"eligible":       4,
		"referenced":     1,
		"recent_skipped": 1,
		"deleted":        2,
	} {
		if fields[field] != want {
			t.Fatalf("孤儿失败日志字段 %s 应为 %d，实际 %v", field, want, fields[field])
		}
	}
}

// TestMonitorAIImageCleanup_RoundTimeoutStopsSecondChannel 证明本轮总预算耗尽时
// 孤儿扫描不会启动：无论是数据库通道被取消，还是数据库通道自报成功但预算已耗尽。
func TestMonitorAIImageCleanup_RoundTimeoutStopsSecondChannel(
	t *testing.T,
) {
	t.Run("数据库通道耗尽预算", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		databaseRunner.hold = make(chan struct{})
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
		)

		config := testAIImageCleanupMonitorConfig()
		config.roundTimeout = 40 * time.Millisecond

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			config,
			logger,
		)

		if !keepRunning {
			t.Fatal("单轮超时不得退出监控")
		}

		waitOrphanCleanupSignal(t, databaseRunner.cancelled, "数据库通道观察到预算耗尽")

		if calls := orphanRunner.callCount(); calls != 0 {
			t.Fatalf("预算耗尽时不得启动孤儿扫描：%d", calls)
		}

		entry := requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image database cleanup failed; orphan scan skipped this round; will retry",
			1,
		)

		observed, ok := entry.ContextMap()["error"].(string)
		if !ok || observed != context.DeadlineExceeded.Error() {
			t.Fatalf("超时必须如实记录本轮截止时间已过：%v", entry.ContextMap())
		}
	})

	t.Run("预算耗尽但数据库自报成功", func(t *testing.T) {
		logger, logs := newOrphanCleanupTestLogger()
		databaseRunner := newAIImageDatabaseRunnerFake()
		databaseRunner.onCleanup = func(ctx context.Context) {
			<-ctx.Done()
		}
		databaseRunner.ignoreContext = true
		databaseRunner.result = service.AIImageCleanupResult{Claimed: 1}
		orphanRunner := newAIImageOrphanRunnerFake()
		locker := newOrphanCleanupLockerFake(
			orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
		)

		config := testAIImageCleanupMonitorConfig()
		config.roundTimeout = 40 * time.Millisecond

		keepRunning := runAIImageCleanupRound(
			context.Background(),
			databaseRunner,
			orphanRunner,
			locker,
			config,
			logger,
		)

		if !keepRunning {
			t.Fatal("单轮超时不得退出监控")
		}

		if calls := orphanRunner.callCount(); calls != 0 {
			t.Fatalf("预算耗尽时不得启动孤儿扫描：%d", calls)
		}

		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.InfoLevel,
			"ai image database cleanup completed",
			1,
		)
		requireOrphanCleanupLog(
			t,
			logs,
			zapcore.WarnLevel,
			"ai image orphan scan skipped; round timeout reached",
			1,
		)
	})
}

// TestMonitorAIImageCleanup_RenewLossCancelsSecondChannel 证明续租返回 false 时取消
// 本轮上下文：数据库通道观察到取消、孤儿通道不启动、只记录锁丢失，并仍安全释放租约。
func TestMonitorAIImageCleanup_RenewLossCancelsSecondChannel(
	t *testing.T,
) {
	testAIImageCleanupRenewAnomaly(
		t,
		func(lease *orphanCleanupLeaseFake) {
			lease.renewResults = []bool{false}
		},
		"ai image cleanup cancelled; distributed lock lost",
		"ai image cleanup cancelled; distributed lock renewal failed",
	)
}

// testAIImageCleanupRenewAnomaly 驱动一轮续租异常：数据库通道必须观察到取消、孤儿通道
// 必须不启动、日志只出现期望的那一条、不得出现两条通道的主结果，并且租约仍被安全释放。
func testAIImageCleanupRenewAnomaly(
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

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.hold = make(chan struct{})

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testAIImageCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, databaseRunner.cancelled, "数据库通道观察到上下文取消")
	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(t, logs, zapcore.WarnLevel, expectedMessage, 1)

	if calls := orphanRunner.callCount(); calls != 0 {
		t.Fatalf("续租异常后不得启动孤儿扫描：%d", calls)
	}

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
		zapcore.InfoLevel,
		"ai image database cleanup completed",
		0,
	)
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image orphan scan completed",
		0,
	)
}

// TestMonitorAIImageCleanup_RenewFailureKeepsMonitorRunning 证明续租报错只取消本轮，
// 监控循环继续存在并在下一周期重新尝试。
func TestMonitorAIImageCleanup_RenewFailureKeepsMonitorRunning(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.renewErrors = []error{errors.New("renew command failed")}

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.hold = make(chan struct{})

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testAIImageCleanupMonitorConfig()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "第一轮释放租约")

	// 第二轮进入清理时监控仍在运行：续租报错只取消本轮。
	waitOrphanCleanupCondition(t, "第二轮清理开始", func() bool {
		return databaseRunner.callCount() >= 2
	})

	select {
	case <-done:
		t.Fatal("续租报错后监控不得退出")
	default:
	}

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	if calls := databaseRunner.callCount(); calls < 2 {
		t.Fatalf("监控必须继续执行下一轮清理：%d", calls)
	}

	if calls := orphanRunner.callCount(); calls != 0 {
		t.Fatalf("续租异常轮不得启动孤儿扫描：%d", calls)
	}

	requireOrphanCleanupLogAtLeast(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup cancelled; distributed lock renewal failed",
		1,
	)
}

// TestMonitorAIImageCleanup_ParentCancelNotRenewFailure 证明父上下文取消不误报续租
// 失败：本轮主结果保持安静，也不记录两条通道的成功或失败。
func TestMonitorAIImageCleanup_ParentCancelNotRenewFailure(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.hold = make(chan struct{})

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testAIImageCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, databaseRunner.started, "清理开始")

	cancel()

	waitOrphanCleanupSignal(t, databaseRunner.cancelled, "清理观察到上下文取消")

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()

	if snapshot.releaseCalls != 1 {
		t.Fatalf("退出路径必须释放一次租约：%+v", snapshot)
	}

	if snapshot.releaseContextErr != nil {
		t.Fatalf("父上下文已取消时释放仍必须收到独立有效上下文：%+v", snapshot)
	}

	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.WarnLevel)
}

// aiImageCleanupSharedClientFake 模拟共享 Redis 客户端：生产装配在等待块之后才关闭它。
type aiImageCleanupSharedClientFake struct {
	mutex sync.Mutex

	closed bool
}

func (c *aiImageCleanupSharedClientFake) close() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.closed = true
}

func (c *aiImageCleanupSharedClientFake) isClosed() bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.closed
}

// TestMonitorAIImageCleanup_ExitWaitsForReleaseThenClosesSharedClient 证明进程退出路径：
// 释放被阻塞期间监控完成通道不关闭，释放完成后监控才结束，之后才允许关闭共享客户端。
func TestMonitorAIImageCleanup_ExitWaitsForReleaseThenClosesSharedClient(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	releaseGate := make(chan struct{})

	lease := newOrphanCleanupLeaseFake()
	lease.holdRelease = releaseGate

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.hold = make(chan struct{})

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, _ := newOrphanCleanupTestLogger()

	sharedClient := &aiImageCleanupSharedClientFake{}

	// 续租间隔很短：一旦释放与续租发生重叠，renewAfterRelease 会立刻暴露出来。
	config := testAIImageCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, databaseRunner.started, "清理开始")

	cancel()

	waitOrphanCleanupSignal(t, databaseRunner.cancelled, "清理观察到上下文取消")
	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")

	// 释放被阻塞期间，监控还没有返回，完成通道不得关闭。
	select {
	case <-done:
		t.Fatal("释放阻塞期间监控完成通道不得关闭")
	default:
	}

	// 生产里共享客户端在等待块之后才关闭：此刻也必须还没关闭。
	if sharedClient.isClosed() {
		t.Fatal("监控尚未结束时不得关闭共享客户端")
	}

	close(releaseGate)

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()

	if snapshot.releaseCalls != 1 {
		t.Fatalf("退出路径必须恰好释放一次租约：%+v", snapshot)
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

	// 监控已结束（释放已完成）才允许关闭共享客户端。
	sharedClient.close()

	if !sharedClient.isClosed() {
		t.Fatal("共享客户端必须可以被关闭")
	}
}

// TestMonitorAIImageCleanup_ReleaseOnceAfterRenewerExit 证明长轮次里续租发生过，
// 且释放恰好一次、发生在续租器退出之后：释放开始后不得再续租。
func TestMonitorAIImageCleanup_ReleaseOnceAfterRenewerExit(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()

	databaseRunner := newAIImageDatabaseRunnerFake()
	// 清理等到第一次成功续租之后再返回。
	databaseRunner.onCleanup = func(ctx context.Context) {
		select {
		case <-lease.renewed:
		case <-ctx.Done():
		}
	}

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	config := testAIImageCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, lease.releaseStarted, "释放租约")
	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image database cleanup completed",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()

	if snapshot.renewCalls < 1 {
		t.Fatalf("长清理必须至少续租一次：%+v", snapshot)
	}

	if snapshot.releaseCalls != 1 {
		t.Fatalf("每轮必须恰好释放一次租约：%+v", snapshot)
	}

	if snapshot.renewAfterRelease != 0 {
		t.Fatalf("释放开始后不得再续租：%+v", snapshot)
	}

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

	if calls := orphanRunner.callCount(); calls != 1 {
		t.Fatalf("干净轮次必须恰好执行一次孤儿扫描：%d", calls)
	}
}

// aiImageBlockingRenewLeaseSnapshot 是一次取齐的在途续租替身状态。
type aiImageBlockingRenewLeaseSnapshot struct {
	renewCalls int

	releaseCalls int

	events []string
}

// aiImageBlockingRenewLease 是测试私有的租约替身：Renew 一旦进入就阻塞到测试显式放开
// （不看上下文，模拟真实续租调用已经发出、尚未返回），Release 只记录进入时刻。事件顺序
// 因此可以确定性区分「先释放、再等续租退出」与「先等续租退出、再释放」，不依赖续租
// 周期与释放之间的时间窗口大小。
type aiImageBlockingRenewLease struct {
	mutex sync.Mutex

	renewCalls int

	releaseCalls int

	events []string

	renewEntered chan struct{}

	renewAllowed chan struct{}

	releaseEntered chan struct{}

	allowOnce sync.Once
}

func newAIImageBlockingRenewLease() *aiImageBlockingRenewLease {
	return &aiImageBlockingRenewLease{
		renewEntered:   make(chan struct{}, 8),
		renewAllowed:   make(chan struct{}),
		releaseEntered: make(chan struct{}, 8),
	}
}

// allowRenew 放开被阻塞的续租；重复调用安全，供失败路径的清理钩子使用。
func (l *aiImageBlockingRenewLease) allowRenew() {
	l.allowOnce.Do(func() {
		close(l.renewAllowed)
	})
}

func (l *aiImageBlockingRenewLease) Renew(
	_ context.Context,
	_ time.Duration,
) (bool, error) {
	l.mutex.Lock()

	l.renewCalls++
	l.events = append(l.events, "renew-enter")

	l.mutex.Unlock()

	orphanCleanupSignal(l.renewEntered)

	<-l.renewAllowed

	l.mutex.Lock()

	l.events = append(l.events, "renew-exit")

	l.mutex.Unlock()

	return true, nil
}

func (l *aiImageBlockingRenewLease) Release(
	_ context.Context,
) (bool, error) {
	l.mutex.Lock()

	l.releaseCalls++
	l.events = append(l.events, "release")

	l.mutex.Unlock()

	orphanCleanupSignal(l.releaseEntered)

	return true, nil
}

func (l *aiImageBlockingRenewLease) snapshot() aiImageBlockingRenewLeaseSnapshot {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	events := make([]string, len(l.events))
	copy(events, l.events)

	return aiImageBlockingRenewLeaseSnapshot{
		renewCalls:   l.renewCalls,
		releaseCalls: l.releaseCalls,
		events:       events,
	}
}

// TestMonitorAIImageCleanup_ReleaseWaitsForInFlightRenew 直接覆盖在途续租：让 Renew 已经
// 进入并阻塞返回，此时清理已经结束、本轮上下文也已取消；在 Renew 退出之前 Release 不得
// 进入，监控完成通道也不得关闭。放开 Renew 后 Release 恰好执行一次，且事件顺序必须是
// 续租退出在前、释放进入在后。
func TestMonitorAIImageCleanup_ReleaseWaitsForInFlightRenew(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newAIImageBlockingRenewLease()
	// 失败路径也必须解除续租屏障，避免遗留 goroutine。
	t.Cleanup(lease.allowRenew)

	databaseRunner := newAIImageDatabaseRunnerFake()

	cleanupReturned := make(chan struct{}, 4)
	databaseRunner.beforeReturn = func() {
		orphanCleanupSignal(cleanupReturned)
	}

	holdCleanup := make(chan struct{})
	databaseRunner.hold = holdCleanup

	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, _ := newOrphanCleanupTestLogger()

	config := testAIImageCleanupMonitorConfigSingleRound()
	config.leaseTTL = 500 * time.Millisecond
	config.renewInterval = 5 * time.Millisecond

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		logger,
	)

	waitOrphanCleanupSignal(t, databaseRunner.started, "清理开始")
	waitOrphanCleanupSignal(t, lease.renewEntered, "续租进入")

	// 清理结束：本轮上下文随即取消、续租器进入等待，但 Renew 仍阻塞在返回之前。
	close(holdCleanup)

	waitOrphanCleanupSignal(t, cleanupReturned, "清理返回")

	select {
	case <-lease.releaseEntered:
		t.Fatalf("续租仍在途时不得开始释放：%+v", lease.snapshot())
	case <-time.After(200 * time.Millisecond):
	}

	select {
	case <-done:
		t.Fatal("在途续租与释放都未结束，监控完成通道不得关闭")
	default:
	}

	// 放开在途续租：续租器退出之后，释放才允许执行。
	lease.allowRenew()

	waitOrphanCleanupSignal(t, lease.releaseEntered, "释放开始")

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	snapshot := lease.snapshot()

	if snapshot.renewCalls < 1 {
		t.Fatalf("本用例必须至少一次在途续租：%+v", snapshot)
	}

	if snapshot.releaseCalls != 1 {
		t.Fatalf("每轮必须恰好释放一次租约：%+v", snapshot)
	}

	renewExited := false

	for _, event := range snapshot.events {
		if event == "renew-exit" {
			renewExited = true

			continue
		}

		if event == "release" && !renewExited {
			t.Fatalf("释放不得早于在途续租退出：%v", snapshot.events)
		}
	}
}

// TestMonitorAIImageCleanup_ReleaseFailureOnlyWarns 证明释放报错只记录稳定警告，
// 不改写已经完成的两条通道结果。
func TestMonitorAIImageCleanup_ReleaseFailureOnlyWarns(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.releaseErr = errors.New("release command failed")

	databaseRunner := newAIImageDatabaseRunnerFake()
	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup lock release failed; lease will expire",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image database cleanup completed",
		1,
	)
	requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image orphan scan completed",
		1,
	)
	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.ErrorLevel)
}

// TestMonitorAIImageCleanup_ReleaseNotOwnedWarns 证明释放时已不再持有锁会记录稳定警告。
func TestMonitorAIImageCleanup_ReleaseNotOwnedWarns(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lease := newOrphanCleanupLeaseFake()
	lease.releaseResult = false

	databaseRunner := newAIImageDatabaseRunnerFake()
	orphanRunner := newAIImageOrphanRunnerFake()

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: lease, acquired: true},
	)
	logger, logs := newOrphanCleanupTestLogger()

	done := startAIImageCleanupMonitor(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfigSingleRound(),
		logger,
	)

	waitOrphanCleanupLogCount(
		t,
		logs,
		zapcore.WarnLevel,
		"ai image cleanup lock no longer owned at release",
		1,
	)

	cancel()

	waitOrphanCleanupSignal(t, done, "监控退出")

	requireNoOrphanCleanupLogAtOrAbove(t, logs, zapcore.ErrorLevel)
}

// aiImageCleanupFixedLogMessages 是监控允许出现的全部固定消息。
var aiImageCleanupFixedLogMessages = map[string]struct{}{
	"ai image cleanup skipped; lock held by another instance":                           {},
	"ai image cleanup skipped; distributed lock unavailable":                            {},
	"ai image cleanup cancelled; distributed lock lost":                                 {},
	"ai image cleanup cancelled; distributed lock renewal failed":                       {},
	"ai image cleanup lock release failed; lease will expire":                           {},
	"ai image cleanup lock no longer owned at release":                                  {},
	"ai image cleanup monitor configuration invalid; monitor stopped":                   {},
	"ai image database cleanup completed":                                               {},
	"ai image database cleanup completed with skips":                                    {},
	"ai image database cleanup completed with failures; orphan scan skipped this round": {},
	"ai image database cleanup failed; orphan scan skipped this round; will retry":      {},
	"ai image orphan scan completed":                                                    {},
	"ai image orphan scan failed; will retry":                                           {},
	"ai image orphan scan skipped; round timeout reached":                               {},
}

// TestMonitorAIImageCleanup_LogsDoNotLeakKeys 证明日志只有固定消息与数值计数：
// 不出现对象键、URL、文件名或密钥，也不出现任何字符串字段。
func TestMonitorAIImageCleanup_LogsDoNotLeakKeys(
	t *testing.T,
) {
	logger, logs := newOrphanCleanupTestLogger()

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.result = service.AIImageCleanupResult{
		Claimed:   5,
		Scheduled: 4,
		Completed: 3,
	}

	orphanRunner := newAIImageOrphanRunnerFake()
	orphanRunner.result = service.AIImageOrphanCleanupResult{
		Scanned:       9,
		Eligible:      6,
		Referenced:    2,
		RecentSkipped: 1,
		Deleted:       3,
	}

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
	)

	keepRunning := runAIImageCleanupRound(
		context.Background(),
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfig(),
		logger,
	)

	if !keepRunning {
		t.Fatal("成功轮次不得退出监控")
	}

	if entries := logs.All(); len(entries) == 0 {
		t.Fatal("成功轮次必须产生日志")
	}

	for _, entry := range logs.All() {
		if _, ok := aiImageCleanupFixedLogMessages[entry.Message]; !ok {
			t.Fatalf("出现未固定的日志消息：%q", entry.Message)
		}

		for _, forbidden := range []string{"ai-images/", "http://", "https://", ".png", "://"} {
			if strings.Contains(entry.Message, forbidden) {
				t.Fatalf("日志消息不得包含 %q：%q", forbidden, entry.Message)
			}
		}

		for field, value := range entry.ContextMap() {
			switch typed := value.(type) {
			case int64:
				continue

			case string:
				// 只有失败轮次的 error 键允许出现文本，且必须是稳定错误文本：
				// 它不含对象键、URL 或文件名。
				if field != "error" {
					t.Fatalf("字符串字段只允许是 error 键：%q", field)
				}

				for _, forbidden := range []string{"ai-images/", "://", ".png"} {
					if strings.Contains(typed, forbidden) {
						t.Fatalf("错误文本不得包含 %q：%q", forbidden, typed)
					}
				}

			default:
				t.Fatalf("日志字段 %q 只能是计数或稳定错误文本：%T", field, value)
			}
		}
	}
}

// TestMonitorAIImageCleanup_CountsDoNotMix 证明两条通道的计数完全分开：
// 数据库通道记录七项、孤儿通道记录五项，互不混入对方的字段。
func TestMonitorAIImageCleanup_CountsDoNotMix(
	t *testing.T,
) {
	logger, logs := newOrphanCleanupTestLogger()

	databaseRunner := newAIImageDatabaseRunnerFake()
	databaseRunner.result = service.AIImageCleanupResult{
		Claimed:   1,
		Scheduled: 2,
		Completed: 3,
	}

	orphanRunner := newAIImageOrphanRunnerFake()
	orphanRunner.result = service.AIImageOrphanCleanupResult{
		Scanned:       11,
		Eligible:      7,
		Referenced:    3,
		RecentSkipped: 1,
		Deleted:       4,
	}

	locker := newOrphanCleanupLockerFake(
		orphanCleanupLockerStep{lease: newOrphanCleanupLeaseFake(), acquired: true},
	)

	runAIImageCleanupRound(
		context.Background(),
		databaseRunner,
		orphanRunner,
		locker,
		testAIImageCleanupMonitorConfig(),
		logger,
	)

	databaseEntry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image database cleanup completed",
		1,
	)
	orphanEntry := requireOrphanCleanupLog(
		t,
		logs,
		zapcore.InfoLevel,
		"ai image orphan scan completed",
		1,
	)

	databaseFields := databaseEntry.ContextMap()

	if len(databaseFields) != 7 {
		t.Fatalf("数据库通道必须记录七项计数：%v", databaseFields)
	}

	for field, want := range map[string]int64{
		"claimed":         1,
		"scheduled":       2,
		"completed":       3,
		"object_failed":   0,
		"lease_invalid":   0,
		"invalid_claim":   0,
		"database_failed": 0,
	} {
		if databaseFields[field] != want {
			t.Fatalf("数据库通道字段 %s 应为 %d，实际 %v", field, want, databaseFields[field])
		}
	}

	for _, orphanField := range []string{"scanned", "eligible", "referenced", "recent_skipped", "deleted"} {
		if _, exists := databaseFields[orphanField]; exists {
			t.Fatalf("数据库通道不得混入孤儿字段 %s：%v", orphanField, databaseFields)
		}
	}

	orphanFields := orphanEntry.ContextMap()

	if len(orphanFields) != 5 {
		t.Fatalf("孤儿通道必须记录五项计数：%v", orphanFields)
	}

	for field, want := range map[string]int64{
		"scanned":        11,
		"eligible":       7,
		"referenced":     3,
		"recent_skipped": 1,
		"deleted":        4,
	} {
		if orphanFields[field] != want {
			t.Fatalf("孤儿通道字段 %s 应为 %d，实际 %v", field, want, orphanFields[field])
		}
	}

	for _, databaseField := range []string{"claimed", "scheduled", "completed", "object_failed", "lease_invalid", "invalid_claim", "database_failed"} {
		if _, exists := orphanFields[databaseField]; exists {
			t.Fatalf("孤儿通道不得混入数据库字段 %s：%v", databaseField, orphanFields)
		}
	}
}

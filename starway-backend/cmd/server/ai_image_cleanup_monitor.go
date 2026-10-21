package main

import (
	"context"       // 监控循环、续租与释放的上下文。
	"crypto/sha256" // 生成资源名摘要。
	"encoding/hex"  // 编码摘要。
	"errors"        // 定义稳定的配置错误。
	"fmt"           // 拼接资源名的长度前缀。
	"strings"       // 规范化端点大小写并构造摘要输入。
	"time"          // 监控周期、租期与本轮总预算。

	"github.com/wxw-wxw-wxw/starway/internal/service" // 复用两条通道的结果结构。

	"go.uber.org/zap" // 记录固定消息与计数。
)

// 本文件是任务 15 的图片清理监控：把任务 14 的数据库驱动清理与任务 15 的对象
// 孤儿扫描装进同一个 AI 专用租约里顺序执行，绝不并发。
//
// 它复用既有孤儿监控的最小锁接口、真实锁适配器、续租器与独立释放助手（见 main.go
// 的 orphanCleanupLease/orphanCleanupLocker/redisLeaseLocker/newOrphanCleanupLocker/
// startOrphanCleanupRenewer/releaseOrphanCleanupLease），但不复用只接受单一结果
// 类型的整轮助手 runOrphanCleanupRound：图片清理要同时保留数据库通道的七项计数
// 与孤儿通道的五项计数，两条通道的日志、判据与跳过规则也各不相同。

// errInvalidAIImageCleanupMonitorConfig 表示图片清理监控配置非法；它是稳定错误，
// 不携带任何配置值。
var errInvalidAIImageCleanupMonitorConfig = errors.New(
	"invalid ai image cleanup monitor configuration",
)

// aiImageCleanupRunner 是监控需要的数据库通道能力，真实
// *service.AIImageCleanupService 直接满足。
type aiImageCleanupRunner interface {
	Cleanup(ctx context.Context) (service.AIImageCleanupResult, error)
}

// aiImageOrphanCleanupRunner 是监控需要的孤儿通道能力，真实
// *service.AIImageOrphanCleanupService 直接满足。
type aiImageOrphanCleanupRunner interface {
	Cleanup(ctx context.Context) (service.AIImageOrphanCleanupResult, error)
}

// aiImageCleanupRenewOutcome 复用孤儿续租器的最终原因枚举：续租器只依赖租约与两个
// 时长，与业务通道无关，因此这里只做别名，不复制第二套实现。
type aiImageCleanupRenewOutcome = orphanCleanupRenewOutcome

const (
	aiImageCleanupRenewStopped = orphanCleanupRenewStopped

	aiImageCleanupRenewLost = orphanCleanupRenewLost

	aiImageCleanupRenewFailed = orphanCleanupRenewFailed
)

// aiImageCleanupMonitorConfig 是图片清理监控的运行参数：复用既有监控参数
// （周期、资源名、租期、续租间隔、释放超时），另加本轮两个通道共享的总预算。
type aiImageCleanupMonitorConfig struct {
	orphanCleanupMonitorConfig

	// roundTimeout 是本轮总预算：数据库通道与孤儿通道都在它之内顺序执行，
	// 耗尽时本轮不再启动孤儿扫描。
	roundTimeout time.Duration
}

// validateAIImageCleanupMonitorConfig 校验图片清理监控配置；非法时安全停止监控，
// 不 panic。基础参数复用既有校验，另外要求本轮总预算为正。
func validateAIImageCleanupMonitorConfig(
	config aiImageCleanupMonitorConfig,
) error {
	if err := validateOrphanCleanupMonitorConfig(
		config.orphanCleanupMonitorConfig,
	); err != nil {
		return errInvalidAIImageCleanupMonitorConfig
	}

	if config.roundTimeout <= 0 {
		return errInvalidAIImageCleanupMonitorConfig
	}

	return nil
}

// aiImageCleanupLockResource 依据对象存储身份生成图片清理的稳定锁资源名。
//
// 输入与编码算法与 orphanCleanupLockResource 完全一致：端点先转小写，再与桶、区域、
// 是否使用 SSL（安全套接层）一起按「字节数:值」长度前缀拼接后取 SHA-256（安全哈希
// 算法）。因此相同存储身份、相同四字段编码会得到相同摘要，两条业务线只靠资源前缀
// 区分：输出固定为 ai-image-cleanup:<64 位小写十六进制>。AI 清理与附件孤儿清理
// 因此可以同时持有各自的锁、互不阻塞，也绝不复用同一把锁。
//
// 访问密钥、秘密密钥、公共端点、清理周期、宽限期与本轮总预算都不参与。
func aiImageCleanupLockResource(
	endpoint string,
	bucket string,
	region string,
	useSSL bool,
) string {
	var builder strings.Builder

	writeField := func(value string) {
		fmt.Fprintf(&builder, "%d:%s", len(value), value)
	}

	writeField(strings.ToLower(endpoint))
	writeField(bucket)
	writeField(region)

	if useSSL {
		writeField("true")
	} else {
		writeField("false")
	}

	digest := sha256.Sum256([]byte(builder.String()))

	return "ai-image-cleanup:" + hex.EncodeToString(digest[:])
}

// aiImageDatabaseCleanupLogFields 返回数据库通道的七项计数。
//
// 字段名与任务 14 的结果字段一一对应；日志里不出现对象键、URL、文件名与密钥。
func aiImageDatabaseCleanupLogFields(
	result service.AIImageCleanupResult,
) []zap.Field {
	return []zap.Field{
		zap.Int("claimed", result.Claimed),
		zap.Int("scheduled", result.Scheduled),
		zap.Int("completed", result.Completed),
		zap.Int("object_failed", result.ObjectFailed),
		zap.Int("lease_invalid", result.LeaseInvalid),
		zap.Int("invalid_claim", result.InvalidClaim),
		zap.Int("database_failed", result.DatabaseFailed),
	}
}

// aiImageOrphanCleanupLogFields 返回孤儿通道的五项计数。
func aiImageOrphanCleanupLogFields(
	result service.AIImageOrphanCleanupResult,
) []zap.Field {
	return []zap.Field{
		zap.Int("scanned", result.Scanned),
		zap.Int("eligible", result.Eligible),
		zap.Int("referenced", result.Referenced),
		zap.Int("recent_skipped", result.RecentSkipped),
		zap.Int("deleted", result.Deleted),
	}
}

// logAIImageDatabaseChannel 记录数据库通道的一轮结果。
//
// 判据与孤儿扫描的启动条件一致：通道报错，或对象/数据库依赖失败计数非零时，
// 本轮不会启动孤儿扫描，日志因此显式说明跳过；领取校验失效与非合规领取只如实
// 告警，不阻止孤儿扫描。消息固定，字段只有七项计数与（失败时的）稳定错误。
func logAIImageDatabaseChannel(
	appLogger *zap.Logger,
	databaseErr error,
	result service.AIImageCleanupResult,
) {
	if databaseErr != nil {
		appLogger.Warn(
			"ai image database cleanup failed; orphan scan skipped this round; will retry",
			append(
				[]zap.Field{zap.Error(databaseErr)},
				aiImageDatabaseCleanupLogFields(result)...,
			)...,
		)

		return
	}

	fields := aiImageDatabaseCleanupLogFields(result)

	switch {
	case result.ObjectFailed > 0 || result.DatabaseFailed > 0:
		appLogger.Warn(
			"ai image database cleanup completed with failures; orphan scan skipped this round",
			fields...,
		)

	case result.LeaseInvalid > 0 || result.InvalidClaim > 0:
		appLogger.Warn(
			"ai image database cleanup completed with skips",
			fields...,
		)

	default:
		appLogger.Info(
			"ai image database cleanup completed",
			fields...,
		)
	}
}

// logAIImageCleanupRound 按固定优先级记录本轮主结果：
// 父上下文结束就不记录两条通道的失败或成功；续租返回 false 只记锁丢失；续租报错只记
// 续租失败；续租正常停止时才记录数据库通道，再按本轮是否真的跑了孤儿扫描记录孤儿通道。
// 释放警告独立记录，它只影响锁的自然过期时间。
func logAIImageCleanupRound(
	ctx context.Context,
	appLogger *zap.Logger,
	outcome aiImageCleanupRenewOutcome,
	databaseErr error,
	databaseResult service.AIImageCleanupResult,
	orphanRan bool,
	orphanErr error,
	orphanResult service.AIImageOrphanCleanupResult,
	released bool,
	releaseErr error,
) {
	if ctx.Err() == nil {
		switch outcome {
		case aiImageCleanupRenewLost:
			appLogger.Warn(
				"ai image cleanup cancelled; distributed lock lost",
			)

		case aiImageCleanupRenewFailed:
			appLogger.Warn(
				"ai image cleanup cancelled; distributed lock renewal failed",
			)

		default:
			logAIImageDatabaseChannel(appLogger, databaseErr, databaseResult)

			switch {
			case orphanRan && orphanErr != nil:
				appLogger.Warn(
					"ai image orphan scan failed; will retry",
					append(
						[]zap.Field{zap.Error(orphanErr)},
						aiImageOrphanCleanupLogFields(orphanResult)...,
					)...,
				)

			case orphanRan:
				appLogger.Info(
					"ai image orphan scan completed",
					aiImageOrphanCleanupLogFields(orphanResult)...,
				)

			case databaseErr == nil &&
				databaseResult.ObjectFailed == 0 &&
				databaseResult.DatabaseFailed == 0:
				// 数据库通道自报成功，但本轮总预算已经耗尽：孤儿扫描被跳过。
				// 其余跳过原因（通道失败或依赖失败计数非零）已经在上面的数据库
				// 通道日志里说明，这里不重复记录。
				appLogger.Warn(
					"ai image orphan scan skipped; round timeout reached",
				)
			}
		}
	}

	if releaseErr != nil {
		appLogger.Warn(
			"ai image cleanup lock release failed; lease will expire",
		)

		return
	}

	if !released {
		appLogger.Warn(
			"ai image cleanup lock no longer owned at release",
		)
	}
}

// runAIImageCleanupRound 执行一轮图片清理，返回是否应继续监控循环。
//
// 严格顺序：检查父上下文 → 尝试获取 AI 专用租约 → 竞争失败或获取失败都只跳过本轮 →
// 创建带总预算的本轮上下文并启动唯一续租器 → 用本轮上下文执行数据库通道 →
// 只有数据库通道无错误、对象/数据库失败计数为零且本轮上下文仍然有效时才顺序执行
// 孤儿扫描（两条通道绝不并发）→ 取消本轮上下文 → 等待续租器退出 → 用独立上下文
// 释放租约 → 记录两条通道的结果。
//
// 分布式锁只用于尽力减少多实例重复清理：进程长暂停、网络分区、Redis 故障转移或
// 租约过期时仍可能短暂出现两个实例同时清理；数据库引用检查、对象宽限期与删除前的
// 复核顺序才是删除安全依据。
func runAIImageCleanupRound(
	ctx context.Context,
	databaseRunner aiImageCleanupRunner,
	orphanRunner aiImageOrphanCleanupRunner,
	locker orphanCleanupLocker,
	config aiImageCleanupMonitorConfig,
	appLogger *zap.Logger,
) bool {
	if ctx.Err() != nil {
		return false
	}

	lease, acquired, err := locker.TryAcquire(
		ctx,
		config.resource,
		config.leaseTTL,
	)

	if err != nil {
		if ctx.Err() != nil {
			// 父上下文已经结束：安静退出监控，不记录误导性的依赖故障。
			return false
		}

		// Redis 暂不可用或协议失败：跳过本轮，不使用进程内替代锁，下一周期重新尝试。
		appLogger.Warn(
			"ai image cleanup skipped; distributed lock unavailable",
		)

		return true
	}

	if !acquired {
		// 另一个实例正在清理：跳过本轮，不等待、不重试、不启动续租器、不释放。
		appLogger.Debug(
			"ai image cleanup skipped; lock held by another instance",
		)

		return true
	}

	if lease == nil {
		// 适配器已保证不变量，这里是最后一道防线：没有租约绝不清理。
		appLogger.Warn(
			"ai image cleanup skipped; distributed lock unavailable",
		)

		return true
	}

	roundCtx, cancelRound := context.WithTimeout(ctx, config.roundTimeout)

	renewer := startOrphanCleanupRenewer(
		roundCtx,
		lease,
		config.orphanCleanupMonitorConfig,
		cancelRound,
	)

	databaseResult, databaseErr := databaseRunner.Cleanup(roundCtx)

	// 判据：数据库通道出错、对象/数据库依赖失败计数非零或本轮上下文已不可用时，
	// 本轮不启动孤儿扫描；领取校验失效与非合规领取只如实告警，可继续扫描。
	orphanRan := false
	var orphanResult service.AIImageOrphanCleanupResult
	var orphanErr error

	if databaseErr == nil &&
		databaseResult.ObjectFailed == 0 &&
		databaseResult.DatabaseFailed == 0 &&
		roundCtx.Err() == nil {

		orphanRan = true

		orphanResult, orphanErr = orphanRunner.Cleanup(roundCtx)
	}

	// 先通知续租器停止并等它退出，再释放租约：两者不并发操作同一租约。
	cancelRound()

	outcome := renewer.wait()

	released, releaseErr := releaseOrphanCleanupLease(
		lease,
		config.orphanCleanupMonitorConfig,
	)

	logAIImageCleanupRound(
		ctx,
		appLogger,
		outcome,
		databaseErr,
		databaseResult,
		orphanRan,
		orphanErr,
		orphanResult,
		released,
		releaseErr,
	)

	return ctx.Err() == nil
}

// monitorAIImageCleanup 立即执行一轮图片清理，随后按周期执行，直到父上下文结束。
//
// 只有父上下文结束才会退出监控：竞争失败与 Redis 故障都只跳过本轮，因此 Redis 恢复后
// 后续周期会自动继续，不需要重建监控，也不需要重启服务器。
func monitorAIImageCleanup(
	ctx context.Context,
	databaseRunner aiImageCleanupRunner,
	orphanRunner aiImageOrphanCleanupRunner,
	locker orphanCleanupLocker,
	config aiImageCleanupMonitorConfig,
	appLogger *zap.Logger,
) {
	if err := validateAIImageCleanupMonitorConfig(config); err != nil {
		appLogger.Warn(
			"ai image cleanup monitor configuration invalid; monitor stopped",
		)

		return
	}

	ticker := time.NewTicker(config.cleanupInterval)
	defer ticker.Stop()

	if !runAIImageCleanupRound(
		ctx,
		databaseRunner,
		orphanRunner,
		locker,
		config,
		appLogger,
	) {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			if !runAIImageCleanupRound(
				ctx,
				databaseRunner,
				orphanRunner,
				locker,
				config,
				appLogger,
			) {
				return
			}
		}
	}
}

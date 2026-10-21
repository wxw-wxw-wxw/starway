package service

import (
	"context" // 传递列举、数据库查询、复核与删除的取消信号。
	"errors"  // 定义稳定哨兵并识别对象不存在。
	"strings" // 复核列表返回值仍位于图片对象前缀下。
	"time"    // 宽限期与单次 I/O 的有界超时。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 列举、复核与删除对象。
)

const (
	// defaultAIImageOrphanCleanupBatchSize 是单轮允许实际删除的对象数上界。
	// 它只限制删除数量，不截断前面的数据库引用判断：全部有界候选都要先完成
	// 存在性检查，才允许进入删除阶段。
	defaultAIImageOrphanCleanupBatchSize = 100

	// defaultAIImageOrphanCleanupGracePeriod 是孤儿对象的最短年龄：早于
	// 数据库观察时间减去该周期的对象才进入候选。生产装配固定使用 24h，
	// 测试可以显式传入更短的宽限期构造真实删除。
	defaultAIImageOrphanCleanupGracePeriod = 24 * time.Hour

	// defaultAIImageOrphanCleanupIOTimeout 是单次数据库/存储调用的默认短超时，
	// 并继承本轮与进程取消。
	defaultAIImageOrphanCleanupIOTimeout = 30 * time.Second

	// aiImageOrphanBatchSizeMin/Max 与任务 14 的批次约束保持同口径。
	aiImageOrphanBatchSizeMin = 1

	aiImageOrphanBatchSizeMax = 1000
)

var (
	// ErrInvalidAIImageOrphanCleanupConfig 表示孤儿清理服务的依赖或选项不满足
	// 冻结契约。
	ErrInvalidAIImageOrphanCleanupConfig = errors.New(
		"invalid ai image orphan cleanup config",
	)

	// ErrAIImageOrphanCleanupFailed 是孤儿扫描对外的稳定哨兵：部分失败、依赖
	// 失败与观察时间非法都经安全包装对外暴露这个文本，底层原因只参与
	// errors.Is 判定，不进入文案。
	ErrAIImageOrphanCleanupFailed = errors.New(
		"ai image orphan cleanup failed",
	)

	// errAIImageOrphanScanTimeInvalid 表示数据库观察时间为零值；本轮失败关闭，
	// 不使用本机时间来声称对象已满宽限期。
	errAIImageOrphanScanTimeInvalid = errors.New(
		"ai image orphan scan time invalid",
	)
)

// AIImageOrphanScanStore 定义孤儿扫描需要的只读数据库能力。
type AIImageOrphanScanStore interface {
	GetOrphanScanTime(ctx context.Context) (time.Time, error)

	ExistsByObjectKey(ctx context.Context, objectKey string) (bool, error)
}

// AIImageOrphanObjectStore 定义孤儿扫描需要的对象存储能力：列举、复核与删除。
type AIImageOrphanObjectStore interface {
	storage.ObjectLister

	Stat(ctx context.Context, objectKey string) (*storage.ObjectInfo, error)

	Delete(ctx context.Context, objectKey string) error
}

// AIImageOrphanCleanupOptions 是孤儿扫描的批量上限、宽限期与单次 I/O 超时。
// 零值字段取默认值；默认值应用后仍不满足约束时构造器返回
// ErrInvalidAIImageOrphanCleanupConfig。
type AIImageOrphanCleanupOptions struct {
	BatchSize int // 1..1000，默认 100

	GracePeriod time.Duration // > 0，默认 24h；生产装配固定 24h

	IOTimeout time.Duration // > 0，默认 30s
}

// AIImageOrphanCleanupResult 汇总一轮孤儿扫描的五个计数，与任务 14 的数据库
// 清理计数（Claimed/Completed/ObjectFailed 等）完全分开，不混写。
type AIImageOrphanCleanupResult struct {
	Scanned int // 存储列举返回的全部条目（含重复与并不合规的键）

	Eligible int // 通过前缀与严格年龄门槛、进入数据库检查的候选

	Referenced int // 候选检查中发现仍有图片记录，保留

	RecentSkipped int // 近期待跳过：年龄不足、复核时对象变新或复核时出现记录

	Deleted int // 对象已回收（实际删除成功或本就不存在）
}

// AIImageOrphanCleanupService 扫描 ai-images/ 前缀，删除超过宽限期且没有任何
// 图片记录引用的对象。它只读取数据库存在性，不写图片状态、版本或退避。
type AIImageOrphanCleanupService struct {
	store AIImageOrphanScanStore

	objectStore AIImageOrphanObjectStore

	options AIImageOrphanCleanupOptions
}

// NewAIImageOrphanCleanupService 创建孤儿清理服务。依赖与选项非法时返回
// ErrInvalidAIImageOrphanCleanupConfig。
func NewAIImageOrphanCleanupService(
	store AIImageOrphanScanStore,
	objectStore AIImageOrphanObjectStore,
	options AIImageOrphanCleanupOptions,
) (*AIImageOrphanCleanupService, error) {
	if store == nil || objectStore == nil {
		return nil, ErrInvalidAIImageOrphanCleanupConfig
	}

	normalized, err := normalizeAIImageOrphanCleanupOptions(options)
	if err != nil {
		return nil, err
	}

	return &AIImageOrphanCleanupService{
		store:       store,
		objectStore: objectStore,
		options:     normalized,
	}, nil
}

// normalizeAIImageOrphanCleanupOptions 先补默认值，再按冻结约束校验。
func normalizeAIImageOrphanCleanupOptions(
	options AIImageOrphanCleanupOptions,
) (AIImageOrphanCleanupOptions, error) {
	if options.BatchSize == 0 {
		options.BatchSize = defaultAIImageOrphanCleanupBatchSize
	}
	if options.GracePeriod == 0 {
		options.GracePeriod = defaultAIImageOrphanCleanupGracePeriod
	}
	if options.IOTimeout == 0 {
		options.IOTimeout = defaultAIImageOrphanCleanupIOTimeout
	}

	if options.BatchSize < aiImageOrphanBatchSizeMin ||
		options.BatchSize > aiImageOrphanBatchSizeMax ||
		options.GracePeriod <= 0 ||
		options.IOTimeout <= 0 {
		return AIImageOrphanCleanupOptions{}, ErrInvalidAIImageOrphanCleanupConfig
	}

	return options, nil
}

// Cleanup 执行一轮孤儿扫描与回收。
//
// 流程（冻结顺序）：
//
//  1. ctx 已取消：零调用。
//  2. 先取数据库观察时间；失败或为零值：失败关闭，零 List/Stat/Delete。
//  3. 列举 ai-images/；对返回值复核前缀与非空键、按原值去重。
//  4. 只考虑 LastModified 非零且严格早于 观察时间-宽限期 的对象；其余计入
//     RecentSkipped，绝不删除。
//  5. 阶段一：全部有界候选完成数据库存在性检查后才允许进入删除阶段；
//     任一检查失败时本轮 Delete 必须为零，返回部分计数与稳定错误。
//  6. 阶段二：每个候选按 Stat 复核 → 数据库最终存在性查询 → 检查本轮 ctx →
//     Delete 的顺序执行；任一环节不可确认都不得删除。
//  7. 删除阶段失败：停止新增删除，返回部分计数与稳定错误；已完成的删除不
//     声称被回滚。父 ctx 取消同理。
//
// 错误的 Error() 只输出稳定哨兵文本，不含对象键、URL、文件名与驱动原文；
// 底层原因经 Unwrap 保留 errors.Is 可判定性。
func (s *AIImageOrphanCleanupService) Cleanup(
	ctx context.Context,
) (AIImageOrphanCleanupResult, error) {
	var result AIImageOrphanCleanupResult

	if s == nil ||
		s.store == nil ||
		s.objectStore == nil ||
		s.options.BatchSize < aiImageOrphanBatchSizeMin ||
		s.options.BatchSize > aiImageOrphanBatchSizeMax ||
		s.options.GracePeriod <= 0 ||
		s.options.IOTimeout <= 0 {
		return result, ErrInvalidAIImageOrphanCleanupConfig
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	observedAt, err := s.scanTime(ctx)
	if err != nil {
		return result, newAIImageServiceError(ErrAIImageOrphanCleanupFailed, err)
	}
	if observedAt.IsZero() {
		return result, newAIImageServiceError(
			ErrAIImageOrphanCleanupFailed,
			errAIImageOrphanScanTimeInvalid,
		)
	}

	objects, err := s.listOrphanObjects(ctx)
	if err != nil {
		return result, newAIImageServiceError(ErrAIImageOrphanCleanupFailed, err)
	}

	// 截止点只由数据库观察时间决定：对象必须严格早于它才算罕见地超出宽限期，
	// 恰好等于边界的对象不删。
	cutoff := observedAt.Add(-s.options.GracePeriod)

	seen := make(map[string]struct{}, len(objects))
	candidates := make([]string, 0, len(objects))

	for _, object := range objects {
		result.Scanned++

		if object.ObjectKey == "" ||
			!strings.HasPrefix(object.ObjectKey, aiImageObjectKeyPrefix) {
			// 列表返回值越界：既不算候选，也绝不删除。
			continue
		}

		if _, duplicated := seen[object.ObjectKey]; duplicated {
			// 同一键的重复条目只处理一次，避免重复删除。
			continue
		}
		seen[object.ObjectKey] = struct{}{}

		if object.LastModified.IsZero() ||
			!object.LastModified.Before(cutoff) {
			result.RecentSkipped++
			continue
		}

		result.Eligible++

		if err := ctx.Err(); err != nil {
			return result, err
		}

		exists, err := s.existsByObjectKey(ctx, object.ObjectKey)
		if err != nil {
			return result, newAIImageServiceError(
				ErrAIImageOrphanCleanupFailed,
				err,
			)
		}
		if exists {
			result.Referenced++
			continue
		}

		candidates = append(candidates, object.ObjectKey)
	}

	// 只有一个候选都没有（或全部被阶段一保留）时才可能在这里无删除退出；
	// 进入删除阶段前再确认一次本轮仍未取消。
	if err := ctx.Err(); err != nil {
		return result, err
	}

	for _, objectKey := range candidates {
		if result.Deleted >= s.options.BatchSize {
			// 删除数量达到本轮上限：本轮不再新增删除，剩余孤儿下一轮处理。
			break
		}

		if err := ctx.Err(); err != nil {
			return result, err
		}

		info, err := s.statOrphanObject(ctx, objectKey)
		if err != nil {
			if errors.Is(err, storage.ErrObjectNotFound) {
				// 复核时对象已经不存在：按已回收处理，不调用 Delete。
				result.Deleted++
				continue
			}
			return result, newAIImageServiceError(
				ErrAIImageOrphanCleanupFailed,
				err,
			)
		}
		if info == nil ||
			info.ObjectKey != objectKey ||
			info.LastModified.IsZero() ||
			!info.LastModified.Before(cutoff) {
			// 元数据无法确认属于所请求对象，或对象已经变新：失败关闭，不删除。
			result.RecentSkipped++
			continue
		}

		exists, err := s.existsByObjectKey(ctx, objectKey)
		if err != nil {
			return result, newAIImageServiceError(
				ErrAIImageOrphanCleanupFailed,
				err,
			)
		}
		if exists {
			// 复核期间新出现数据库记录：保留对象。
			result.RecentSkipped++
			continue
		}

		if err := ctx.Err(); err != nil {
			return result, err
		}

		deleteErr := s.deleteOrphanObject(ctx, objectKey)
		if deleteErr != nil && !errors.Is(deleteErr, storage.ErrObjectNotFound) {
			// 其他错误不得当成功：停止新增删除，返回部分计数。
			return result, newAIImageServiceError(
				ErrAIImageOrphanCleanupFailed,
				deleteErr,
			)
		}

		result.Deleted++
	}

	return result, nil
}

// scanTime 用有界短上下文读取数据库观察时间。
func (s *AIImageOrphanCleanupService) scanTime(
	ctx context.Context,
) (time.Time, error) {
	ioCtx, cancel := context.WithTimeout(ctx, s.options.IOTimeout)
	defer cancel()

	return s.store.GetOrphanScanTime(ioCtx)
}

// listOrphanObjects 用有界短上下文列举固定 AI 图片前缀；禁止空前缀或全桶扫描。
func (s *AIImageOrphanCleanupService) listOrphanObjects(
	ctx context.Context,
) ([]storage.ObjectInfo, error) {
	ioCtx, cancel := context.WithTimeout(ctx, s.options.IOTimeout)
	defer cancel()

	return s.objectStore.List(
		ioCtx,
		storage.ListObjectsInput{Prefix: aiImageObjectKeyPrefix},
	)
}

// existsByObjectKey 用有界短上下文做一次数据库存在性检查。
func (s *AIImageOrphanCleanupService) existsByObjectKey(
	ctx context.Context,
	objectKey string,
) (bool, error) {
	ioCtx, cancel := context.WithTimeout(ctx, s.options.IOTimeout)
	defer cancel()

	return s.store.ExistsByObjectKey(ioCtx, objectKey)
}

// statOrphanObject 用有界短上下文复核对象仍存在且元数据属于所请求键。
func (s *AIImageOrphanCleanupService) statOrphanObject(
	ctx context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	ioCtx, cancel := context.WithTimeout(ctx, s.options.IOTimeout)
	defer cancel()

	return s.objectStore.Stat(ioCtx, objectKey)
}

// deleteOrphanObject 用有界短上下文删除单个对象；超时只终止本次等待，不保证
// 对象存储侧的操作已经停止，因此结果不确定按失败处理、停止新增删除。
func (s *AIImageOrphanCleanupService) deleteOrphanObject(
	ctx context.Context,
	objectKey string,
) error {
	ioCtx, cancel := context.WithTimeout(ctx, s.options.IOTimeout)
	defer cancel()

	return s.objectStore.Delete(ioCtx, objectKey)
}

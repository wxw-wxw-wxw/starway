package service

import (
	"context" // 传递清理轮次的取消与截止信号。
	"errors"  // 识别非法输入、对象不存在与父上下文取消。
	"strings" // 核对对象键前缀。
	"time"    // 计算删除超时、租约剩余与退避。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 提交后失效受影响的会话缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 重排返回的图片行类型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 批量领取、校验与墓碑。
	"github.com/wxw-wxw-wxw/starway/internal/storage"    // 对象已不存在的稳定判定。
)

const (
	// defaultAIImageCleanupBatchSize 是单轮领取的条数上界（仓储侧同口径 1..1000）。
	defaultAIImageCleanupBatchSize = 100

	// defaultAIImageCleanupLeaseTTL 是领取后独占删除的租约时长。
	defaultAIImageCleanupLeaseTTL = 5 * time.Minute

	// defaultAIImageCleanupDeleteDelay 是全部引用会话软删除后的延迟删除期限。
	defaultAIImageCleanupDeleteDelay = 24 * time.Hour

	// defaultAIImageCleanupRetryBase 是对象删除失败后重排的基础退避。
	defaultAIImageCleanupRetryBase = time.Minute

	// defaultAIImageCleanupRetryMax 是退避饱和上界。
	defaultAIImageCleanupRetryMax = 6 * time.Hour

	// defaultAIImageCleanupDeleteTimeout 是单次对象删除的默认短超时；必须严格小于
	// 租约时长，从而限制客户端等待不超过租约。超时只终止本次等待，不保证对象
	// 存储侧的操作已经停止；重排与墓碑写入仍由仓储按版本与有效租约复核。
	defaultAIImageCleanupDeleteTimeout = 30 * time.Second

	// aiImageCleanupBatchSizeMin/Max 与仓储的批次约束保持同口径。
	aiImageCleanupBatchSizeMin = 1

	aiImageCleanupBatchSizeMax = 1000
)

// ErrInvalidAIImageCleanupConfig 表示清理服务的依赖或选项不满足冻结契约。
var ErrInvalidAIImageCleanupConfig = errors.New(
	"invalid ai image cleanup configuration",
)

// AIImageCleanupStore 定义数据库驱动的图片到期清理所需的仓储能力。
type AIImageCleanupStore interface {
	ClaimDeletionBatch(
		ctx context.Context,
		input repository.ClaimAIImageDeletionBatchInput,
	) (*repository.ClaimAIImageDeletionBatchResult, error)

	ValidateCleanupClaim(
		ctx context.Context,
		imageID string,
		expectedVersion int,
		expectedObjectKey string,
	) (*repository.ValidateAIImageCleanupClaimResult, error)

	RequeueDeletion(
		ctx context.Context,
		imageID string,
		expectedVersion int,
		retryDelay time.Duration,
	) (*model.AIImage, error)

	CompleteDeletion(
		ctx context.Context,
		imageID string,
		expectedVersion int,
	) (*model.AIImage, error)
}

// AIImageCleanupObjectStore 定义清理需要的对象存储能力，只保留删除一个动作。
type AIImageCleanupObjectStore interface {
	Delete(ctx context.Context, objectKey string) error
}

// AIImageCleanupServiceOptions 是清理轮的批次、租约、期限、退避与删除超时。
// 零值字段取默认值；默认值应用后仍不满足约束时构造器返回
// ErrInvalidAIImageCleanupConfig。
type AIImageCleanupServiceOptions struct {
	BatchSize int // 1..1000，默认 100

	LeaseTTL time.Duration // > 0，默认 5m

	DeleteDelay time.Duration // > 0，默认 24h

	RetryBase time.Duration // > 0，默认 1m

	RetryMax time.Duration // > 0，默认 6h

	DeleteTimeout time.Duration // > 0 且 < LeaseTTL，默认 30s
}

// AIImageCleanupResult 汇总一轮清理的领取与处置计数。
type AIImageCleanupResult struct {
	Claimed int // 已领取（含后续失败/失效）

	Scheduled int // 仅排入延迟删除

	Completed int // 数据库已确认的墓碑

	ObjectFailed int // 对象删除失败（已按当前版本尝试重排）

	LeaseInvalid int // 删除前校验失效，零 Delete

	InvalidClaim int // 键前缀/对象键/编号不合规，零 Delete

	DatabaseFailed int // 完成或重排的数据库失败
}

// AIImageCleanupService 执行数据库驱动的图片到期清理：领取到期行、事务外删除
// 对象、完成墓碑或按退避重排。本服务只提供可调用的一轮清理，周期调度属任务 15。
type AIImageCleanupService struct {
	store AIImageCleanupStore

	objectStore AIImageCleanupObjectStore

	contextCache cache.ContextCache

	options AIImageCleanupServiceOptions
}

// NewAIImageCleanupService 创建图片清理服务。contextCache 可为 nil（未装配缓存
// 时跳过失效）；其余依赖与选项非法时返回 ErrInvalidAIImageCleanupConfig。
func NewAIImageCleanupService(
	store AIImageCleanupStore,
	objectStore AIImageCleanupObjectStore,
	contextCache cache.ContextCache,
	options AIImageCleanupServiceOptions,
) (*AIImageCleanupService, error) {
	if store == nil || objectStore == nil {
		return nil, ErrInvalidAIImageCleanupConfig
	}

	normalized, err := normalizeAIImageCleanupOptions(options)
	if err != nil {
		return nil, err
	}

	return &AIImageCleanupService{
		store:        store,
		objectStore:  objectStore,
		contextCache: contextCache,
		options:      normalized,
	}, nil
}

// normalizeAIImageCleanupOptions 先补默认值，再按冻结约束校验。
func normalizeAIImageCleanupOptions(
	options AIImageCleanupServiceOptions,
) (AIImageCleanupServiceOptions, error) {
	if options.BatchSize == 0 {
		options.BatchSize = defaultAIImageCleanupBatchSize
	}
	if options.LeaseTTL == 0 {
		options.LeaseTTL = defaultAIImageCleanupLeaseTTL
	}
	if options.DeleteDelay == 0 {
		options.DeleteDelay = defaultAIImageCleanupDeleteDelay
	}
	if options.RetryBase == 0 {
		options.RetryBase = defaultAIImageCleanupRetryBase
	}
	if options.RetryMax == 0 {
		options.RetryMax = defaultAIImageCleanupRetryMax
	}
	if options.DeleteTimeout == 0 {
		options.DeleteTimeout = defaultAIImageCleanupDeleteTimeout
	}

	if options.BatchSize < aiImageCleanupBatchSizeMin ||
		options.BatchSize > aiImageCleanupBatchSizeMax ||
		options.LeaseTTL <= 0 ||
		options.DeleteDelay <= 0 ||
		options.RetryBase <= 0 ||
		options.RetryMax <= 0 ||
		options.RetryBase > options.RetryMax ||
		options.DeleteTimeout <= 0 ||
		options.DeleteTimeout >= options.LeaseTTL {
		return AIImageCleanupServiceOptions{}, ErrInvalidAIImageCleanupConfig
	}

	return options, nil
}

// Cleanup 执行一轮到期图片清理。ctx 已取消时零领取；领取失败或结果不确定时零
// 对象删除（未领取项靠租约重新发现）。父上下文取消后停止新增调用，返回部分
// 计数与 ctx.Err()；错误只暴露稳定哨兵，对象键、文件名、签名与连接串不外泄。
func (s *AIImageCleanupService) Cleanup(
	ctx context.Context,
) (AIImageCleanupResult, error) {
	var result AIImageCleanupResult

	if s == nil ||
		s.store == nil ||
		s.objectStore == nil ||
		s.options.BatchSize < aiImageCleanupBatchSizeMin ||
		s.options.BatchSize > aiImageCleanupBatchSizeMax ||
		s.options.LeaseTTL <= 0 ||
		s.options.DeleteDelay <= 0 ||
		s.options.RetryBase <= 0 ||
		s.options.RetryMax <= 0 ||
		s.options.RetryBase > s.options.RetryMax ||
		s.options.DeleteTimeout <= 0 ||
		s.options.DeleteTimeout >= s.options.LeaseTTL {
		return result, ErrInvalidAIImageCleanupConfig
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	claims, err := s.store.ClaimDeletionBatch(
		ctx,
		repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   s.options.BatchSize,
			LeaseTTL:    s.options.LeaseTTL,
			DeleteDelay: s.options.DeleteDelay,
		},
	)
	if err != nil {
		return result, newAIImageServiceError(ErrAIImageCleanupFailed, err)
	}

	if claims == nil {
		return result, nil
	}

	// 领取（含排入延迟）已提交、行锁已释放：先按数据库给出的实际引用关系失效
	// 会话缓存，再进入逐项删除。失效是 best-effort，失败不回滚已提交的图片事实。
	result.Claimed = len(claims.Claims)
	result.Scheduled = claims.Scheduled
	for _, scope := range claims.InvalidationScopes {
		cache.InvalidateConversationBestEffort(
			ctx,
			s.contextCache,
			scope.UserID,
			scope.ConversationID,
		)
	}

	for _, claim := range claims.Claims {
		if err := ctx.Err(); err != nil {
			// 停止新增调用；已领取未处理项靠租约到期后的接管重新发现。
			return result, err
		}
		if stopErr := s.cleanupClaim(ctx, claim, &result); stopErr != nil {
			return result, stopErr
		}
	}

	return result, nil
}

// cleanupClaim 处理单个领取项：核对键前缀，删除前校验租约，事务外删除对象，
// 成功完成墓碑，对象失败才按当前版本重排。返回非 nil 表示必须立刻结束本轮。
func (s *AIImageCleanupService) cleanupClaim(
	ctx context.Context,
	claim repository.AIImageCleanupClaim,
	result *AIImageCleanupResult,
) error {
	if !validAIImageCleanupClaim(claim) {
		result.InvalidClaim++
		return nil
	}

	validation, err := s.store.ValidateCleanupClaim(
		ctx,
		claim.ImageID,
		claim.Version,
		claim.ObjectKey,
	)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidAIImageInput) {
			// 领取项自身不合规：零 Delete，不把数据库可用性问题混进来。
			result.InvalidClaim++
			return nil
		}
		return newAIImageServiceError(ErrAIImageCleanupFailed, err)
	}
	if validation == nil || !validation.Valid || validation.RemainingLease <= 0 {
		// 版本或租约已被接管，或剩余租约已耗尽：零 Delete。
		result.LeaseInvalid++
		return nil
	}

	// 删除超时取“默认删除超时”与“当前剩余租约”的较小值，只限制客户端等待不
	// 越过剩余租约；超时不能保证对象存储侧的操作及时停止。重排与墓碑写入仍
	// 由仓储按数据库版本与有效租约复核。
	deleteTimeout := s.options.DeleteTimeout
	if validation.RemainingLease < deleteTimeout {
		deleteTimeout = validation.RemainingLease
	}

	deleteCtx, cancelDelete := context.WithTimeout(ctx, deleteTimeout)
	deleteErr := s.objectStore.Delete(deleteCtx, claim.ObjectKey)
	cancelDelete()

	if deleteErr != nil && !errors.Is(deleteErr, storage.ErrObjectNotFound) {
		// 对象删除失败：先按当前领取版本重排（饱和退避），再继续其余项。
		result.ObjectFailed++
		if err := ctx.Err(); err != nil {
			return err
		}
		_, requeueErr := s.store.RequeueDeletion(
			ctx,
			claim.ImageID,
			claim.Version,
			s.aiImageCleanupRetryDelay(claim.AttemptCount),
		)
		if requeueErr != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			result.DatabaseFailed++
		}
		return nil
	}

	// 对象已删除或本来就不存在：完成墓碑（版本与租约在仓储内复核）。
	if _, completeErr := s.store.CompleteDeletion(
		ctx,
		claim.ImageID,
		claim.Version,
	); completeErr != nil {
		// 保留 deleting 与租约等待接管：不重排、不猜写墓碑。
		if err := ctx.Err(); err != nil {
			return err
		}
		result.DatabaseFailed++
		return nil
	}

	result.Completed++
	return nil
}

// validAIImageCleanupClaim 核对领取项的最小合规性：键前缀固定、编号与版本为正。
func validAIImageCleanupClaim(claim repository.AIImageCleanupClaim) bool {
	if claim.ImageID == "" || claim.Version <= 0 {
		return false
	}
	if !strings.HasPrefix(claim.ObjectKey, aiImageObjectKeyPrefix) {
		return false
	}
	return len(claim.ObjectKey) > len(aiImageObjectKeyPrefix)
}

// aiImageCleanupRetryDelay 计算重排退避 min(RetryMax, RetryBase × 2^(attempt-1))。
// 倍增在达到 RetryMax 时立即饱和返回，迭代次数与 attempt 无关，且逐次做饱和
// 判断，绝不让 time.Duration（int64 纳秒）回绕。
func (s *AIImageCleanupService) aiImageCleanupRetryDelay(
	attemptCount int,
) time.Duration {
	if attemptCount <= 1 {
		return s.options.RetryBase
	}

	delay := s.options.RetryBase
	for step := 1; step < attemptCount; step++ {
		if delay >= s.options.RetryMax {
			return s.options.RetryMax
		}
		if delay > s.options.RetryMax-delay {
			return s.options.RetryMax
		}
		delay *= 2
	}
	return delay
}

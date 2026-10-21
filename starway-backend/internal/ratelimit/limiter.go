// Package ratelimit 提供多桶原子令牌桶判定与严格的进程内回退。
//
// 判定结果只有三种，调用方必须分开处理，不能互相伪装：
//
//   - Decision{Allowed: true}：本次请求放行；
//   - Decision{Allowed: false} 且 err == nil：额度拒绝，用 RetryAfterSeconds()
//     写 HTTP 429 与 Retry-After；
//   - ErrRateLimitUnavailable：无法安全完成判定（Redis 故障且没有可用的本地
//     收紧作用域），属于依赖不可用，应映射成 503，绝不能当成"额度超限"；
//   - ErrInvalidBucket 等其他参数错误：调用方配置或编码缺陷，属于启动期就该
//     暴露的问题，不是限流结论。
//
// 进程内回退只保证单进程限额：多个实例各持一份本地状态，合计额度会按实例数
// 放大，它不是分布式安全限流，只在 Redis 不可用时提供更严格的兜底。
package ratelimit

import (
	"context" // 传递请求取消与超时，并在开始判定前检查。
	"errors"  // 定义稳定的参数错误与不可用错误。
	"fmt"     // 拼装不含敏感键的校验错误文本。
	"strings" // 去掉命名空间首尾空白。
	"time"    // 表达恢复周期、等待时间与策略上限。
)

const (
	// MaxBuckets 限制一次判定涉及的桶数量，防止 Lua 参数与锁内工作无限增长。
	MaxBuckets = 8

	// bucketKeyMaxLength 限制单个桶键的长度。
	bucketKeyMaxLength = 128

	// namespaceMaxLength 限制 Redis 命名空间长度。
	namespaceMaxLength = 64

	// milliTokensPerToken 是本包内部定点单位：1 个额度 = 1000 毫额度。
	//
	// 令牌桶需要按时间连续恢复（例如"每 2 分钟恢复 1 次"在 30 秒后应恢复 1/4 个
	// 额度），只用整数额度会把它截断成 0，导致恢复速度被系统性低估。内部统一用
	// 毫额度做整数运算，正好容纳千分之一的恢复精度。
	milliTokensPerToken = int64(1000)

	// maxPolicyCapacity 是单个桶的容量上限。
	maxPolicyCapacity = int64(1_000_000)

	// maxPolicyRefillEvery 是"恢复 1 个额度"所需时间的上限。
	maxPolicyRefillEvery = 24 * time.Hour

	// minPolicyRefillEvery 是"恢复 1 个额度"所需时间的下限。
	minPolicyRefillEvery = time.Millisecond

	// maxPolicyFullRefill 限制桶从空恢复到满的总时长。
	//
	// 它同时约束两件事：状态键 TTL 不会大到没有意义；以及毫额度换算中用到的
	// 中间乘积始终落在双精度能精确表示的整数范围内（Redis Lua 的数字是
	// 双精度浮点）。
	maxPolicyFullRefill = 30 * 24 * time.Hour

	// ttlSafetyMargin 是状态键 TTL 在"满桶恢复时间"之外的安全余量下限。
	ttlSafetyMargin = time.Minute

	// maxRetryAfterSeconds 是建议等待时间的上限，与满桶恢复时间的上限同量级。
	maxRetryAfterSeconds = int64(maxPolicyFullRefill / time.Second)

	// minLocalMaxEntries 与 maxLocalMaxEntries 是本地状态表的条目数上下界。
	//
	// 本包不持有默认值：默认规模由配置层决定（internal/config 的
	// RateLimitLocalMaxEntries），再显式传给构造函数。构造层既不接受越界值，
	// 也不替调用方猜一个规模。
	minLocalMaxEntries = 64
	maxLocalMaxEntries = 1_000_000
)

var (
	// ErrInvalidBucket 表示调用方给出的桶参数不合法。
	//
	// 配置错误或编码错误必须返回它，不能伪装成"额度耗尽"：后者会让调用方把
	// 程序缺陷当成正常的限流拒绝而放过。
	ErrInvalidBucket = errors.New("ratelimit bucket is invalid")

	// ErrRateLimitUnavailable 表示限流组件无法安全完成判定。
	//
	// 它不等于放行，也不等于额度超限：调用方应按依赖不可用处理（HTTP 503）。
	ErrRateLimitUnavailable = errors.New("ratelimit unavailable")
)

// BucketPolicy 是一个桶在某种模式下的完整策略。
//
// Cost 放进策略而不是调用点，是因为降级额度与正常额度的成本可能不同：把成本
// 和容量、恢复速度放在一起，才能保证"收紧后的额度"是一个整体，不会出现用正常
// 成本扣降级容量的组合。
type BucketPolicy struct {
	// Capacity 是桶容量（可累积的最大额度数）。
	Capacity int64

	// RefillEvery 是恢复 1 个额度所需的时间。
	RefillEvery time.Duration

	// Cost 是本次判定要支付的额度数。
	Cost int64
}

// Bucket 是一次判定中的一个限流作用域。
//
// Primary 是 Redis 正常时的策略；Degraded 是 Redis 不可用时的收紧策略，为 nil
// 表示这个作用域在进程内无法诚实地保证（例如跨实例的 IP 总量、AI 全平台总量），
// 降级时直接不参与判定，而不是用一个假的本地额度冒充全局额度。
type Bucket struct {
	// Key 是调用方给出的安全桶键（已规范化或哈希，不含凭据原文）。
	Key string

	// Primary 是 Redis 正常模式使用的策略。
	Primary BucketPolicy

	// Degraded 是 Redis 故障时使用的收紧策略；nil 表示降级时不参与判定。
	Degraded *BucketPolicy
}

// Decision 是一次限流判定的结果。
type Decision struct {
	// Allowed 表示本次请求是否放行。
	Allowed bool

	// RetryAfter 是拒绝时建议的等待时间；放行时为 0。
	RetryAfter time.Duration

	// Degraded 表示本次判定是否由进程内回退完成（Redis 未配置或判定失败）。
	Degraded bool
}

// RetryAfterSeconds 把建议等待时间向上取整为正整数秒，供 Retry-After 使用。
//
// 放行返回 0；拒绝最小返回 1 秒（小于 1 秒的等待会让客户端立刻重试，没有意义）；
// 上限与桶的满桶恢复时间同量级，避免异常输入产生荒谬的表头。
func (d Decision) RetryAfterSeconds() int64 {
	if d.Allowed {
		return 0
	}

	if d.RetryAfter <= 0 {
		return 1
	}

	seconds := int64(d.RetryAfter / time.Second)
	if d.RetryAfter%time.Second != 0 {
		seconds++
	}

	if seconds < 1 {
		seconds = 1
	}
	if seconds > maxRetryAfterSeconds {
		seconds = maxRetryAfterSeconds
	}

	return seconds
}

// Limiter 是一次限流判定的入口。
type Limiter interface {
	Allow(ctx context.Context, buckets ...Bucket) (Decision, error)
}

// PrimaryEvaluator 按桶的主策略完成一次原子判定。
//
// RedisTokenBucket 是它唯一的生产实现；抽出接口是为了让编排层不直接依赖
// go-redis，也便于用假对象覆盖协议错误与依赖故障。
type PrimaryEvaluator interface {
	Evaluate(ctx context.Context, buckets []Bucket) (Decision, error)
}

// FallbackLimiter 先尝试 Redis 共享额度，失败时改用进程内收紧额度。
//
// 它只负责编排：Redis 优先、把 Redis 判定失败转换成降级策略、调用本地限流器、
// 标记 Decision.Degraded。Lua 执行、Redis 返回协议校验、健康标记和命名空间都
// 由 RedisTokenBucket 独占负责，这里不重复实现。
type FallbackLimiter struct {
	// redis 为 nil 表示 Redis 未配置，从第一次请求起就走本地收紧额度。
	redis PrimaryEvaluator

	local *LocalLimiter
}

// NewFallbackLimiter 组装"Redis 优先、失败转严格本地"的判定入口。
//
// redisLimiter 为 nil 时表示 Redis 未配置：每次判定都走本地收紧额度并标记
// Degraded=true，本地限流器必须非 nil。
func NewFallbackLimiter(
	redisLimiter PrimaryEvaluator,
	localLimiter *LocalLimiter,
) *FallbackLimiter {
	return &FallbackLimiter{
		redis: redisLimiter,
		local: localLimiter,
	}
}

// Allow 完成一次多桶判定。
func (l *FallbackLimiter) Allow(
	ctx context.Context,
	buckets ...Bucket,
) (Decision, error) {
	if err := validateBuckets(buckets); err != nil {
		return Decision{}, err
	}

	// 上下文已经取消或超时时直接返回，不再消耗本地额度：否则一次客户端放弃的
	// 请求也会扣掉它自己的份额。
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}

	if l.redis != nil {
		decision, err := l.redis.Evaluate(ctx, buckets)
		if err == nil {
			return decision, nil
		}

		// 参数与装配错误不是依赖故障：本地回退只接管运行期故障，不能把配置缺陷
		// 静默降级成"照常限流"，否则一个拼错的策略会永远躲在回退后面。
		if errors.Is(err, ErrInvalidBucket) {
			return Decision{}, err
		}

		// Redis 判定失败：原始错误不交给 HTTP 层（它可能包含连接地址等细节），
		// 由本地收紧额度接管。上下文错误必须原样返回：它不是依赖故障，调用方
		// 需要据此区分"请求被取消"和"限流结论"。
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Decision{}, ctxErr
		}
	}

	if l.local == nil {
		return Decision{}, ErrRateLimitUnavailable
	}

	decision, err := l.local.Evaluate(ctx, buckets)
	if err != nil {
		return Decision{}, err
	}

	decision.Degraded = true

	return decision, nil
}

// validateBuckets 校验一次判定的全部桶，且必须在访问任何状态之前完成。
//
// 错误文本只描述字段与位置，不含桶键内容：键由调用方从用户名、IP、会话等信息
// 规范化而来，错误文本会进入日志。
func validateBuckets(buckets []Bucket) error {
	if len(buckets) == 0 {
		return invalidBucket("at least one bucket is required")
	}
	if len(buckets) > MaxBuckets {
		return invalidBucket("at most %d buckets are allowed", MaxBuckets)
	}

	seen := make(map[string]struct{}, len(buckets))

	for index, bucket := range buckets {
		if !isSafeBucketKey(bucket.Key) {
			return invalidBucket(
				"bucket %d: key must be 1..%d safe ASCII characters",
				index+1,
				bucketKeyMaxLength,
			)
		}
		if _, duplicated := seen[bucket.Key]; duplicated {
			return invalidBucket("bucket %d: key is duplicated", index+1)
		}
		seen[bucket.Key] = struct{}{}

		if err := validatePolicy(bucket.Primary); err != nil {
			return invalidBucket(
				"bucket %d primary policy: %s",
				index+1,
				err.Error(),
			)
		}

		if bucket.Degraded != nil {
			if err := validatePolicy(*bucket.Degraded); err != nil {
				return invalidBucket(
					"bucket %d degraded policy: %s",
					index+1,
					err.Error(),
				)
			}
		}
	}

	return nil
}

// validatePolicy 校验单桶策略的容量、恢复周期与成本。
func validatePolicy(policy BucketPolicy) error {
	if policy.Capacity <= 0 || policy.Capacity > maxPolicyCapacity {
		return fmt.Errorf("capacity must be between 1 and %d", maxPolicyCapacity)
	}
	if policy.Cost <= 0 {
		return errors.New("cost must be positive")
	}
	if policy.Cost > policy.Capacity {
		return errors.New("cost must not exceed capacity")
	}
	if policy.RefillEvery < minPolicyRefillEvery ||
		policy.RefillEvery > maxPolicyRefillEvery {

		return fmt.Errorf(
			"refill interval must be between %s and %s",
			minPolicyRefillEvery,
			maxPolicyRefillEvery,
		)
	}

	// 恢复周期必须是整毫秒：运行时按毫秒换算，非整毫秒会在取整时被截断成更短的
	// 周期（1500us 会变成 1ms），实际恢复速度比配置更快，额度也就比配置宽松。
	if policy.RefillEvery%time.Millisecond != 0 {
		return errors.New("refill interval must be a whole number of milliseconds")
	}

	// 用整除去比较，避免 Capacity × RefillEvery 本身溢出。
	if policy.Capacity > int64(maxPolicyFullRefill/policy.RefillEvery) {
		return fmt.Errorf(
			"full refill must not exceed %s",
			maxPolicyFullRefill,
		)
	}

	return nil
}

// isSafeBucketKey 判断桶键是否是约定的安全 ASCII 组合。
//
// 允许字母、数字和 - _ . : 四类分隔符：它们既是 Redis 键的安全字符，也够调用方
// 拼出 login:principal:<hash> 这样可读的复合键。空格、引号、反斜杠、换行、非
// ASCII 与控制字符一律拒绝，避免键被用于注入或产生不可见差异。
func isSafeBucketKey(key string) bool {
	if key == "" || len(key) > bucketKeyMaxLength {
		return false
	}

	for index := 0; index < len(key); index++ {
		character := key[index]

		switch {
		case character >= 'a' && character <= 'z':
		case character >= 'A' && character <= 'Z':
		case character >= '0' && character <= '9':
		case character == '-', character == '_', character == '.':
		case character == ':':
		default:
			return false
		}
	}

	return true
}

// ValidateNamespace 校验 Redis 命名空间并返回去掉首尾空白后的值。
//
// 命名空间是限流键的公共前缀（键形如 namespace + ":" + bucketKey）。同一环境的
// 多个实例必须使用相同命名空间才能共享额度；测试、开发和生产必须使用不同命名
// 空间或不同 Redis 数据库，避免互相污染。
func ValidateNamespace(namespace string) (string, error) {
	trimmed := strings.TrimSpace(namespace)
	if trimmed == "" {
		return "", errors.New("ratelimit namespace must not be empty")
	}
	if len(trimmed) > namespaceMaxLength {
		return "", fmt.Errorf(
			"ratelimit namespace must not exceed %d characters",
			namespaceMaxLength,
		)
	}

	for index := 0; index < len(trimmed); index++ {
		character := trimmed[index]

		switch {
		case character >= 'a' && character <= 'z':
		case character >= 'A' && character <= 'Z':
		case character >= '0' && character <= '9':
		case character == '-', character == '_', character == '.':
		case character == ':':
		default:
			return "", errors.New(
				"ratelimit namespace must use safe ASCII characters",
			)
		}
	}

	return trimmed, nil
}

// ValidateLocalMaxEntries 把本地状态表上限收敛到安全区间。
func ValidateLocalMaxEntries(maxEntries int) (int, error) {
	if maxEntries < minLocalMaxEntries || maxEntries > maxLocalMaxEntries {
		return 0, fmt.Errorf(
			"ratelimit local max entries must be between %d and %d",
			minLocalMaxEntries,
			maxLocalMaxEntries,
		)
	}

	return maxEntries, nil
}

// fullRefillMilliseconds 返回桶从空恢复到满所需的毫秒数。
func fullRefillMilliseconds(policy BucketPolicy) int64 {
	return policy.Capacity * int64(policy.RefillEvery/time.Millisecond)
}

// stateTTLMilliseconds 返回状态键的 TTL：满桶恢复时间加上安全余量。
//
// TTL 至少覆盖桶从空恢复到满，之后键的内容与"新建的满桶"完全等价，删除它不会
// 影响判定结果；余量（满桶恢复时间的五分之一，且不少于 1 分钟）用来吸收 Redis
// 时间精度与配置变更带来的边界误差。限流键一律带 TTL，不允许永久保存。
func stateTTLMilliseconds(policy BucketPolicy) int64 {
	full := fullRefillMilliseconds(policy)

	margin := full / 5
	if margin < int64(ttlSafetyMargin/time.Millisecond) {
		margin = int64(ttlSafetyMargin / time.Millisecond)
	}

	return full + margin
}

// invalidBucket 组装带原因的参数错误，保留 errors.Is(err, ErrInvalidBucket)。
func invalidBucket(format string, arguments ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidBucket, fmt.Sprintf(format, arguments...))
}

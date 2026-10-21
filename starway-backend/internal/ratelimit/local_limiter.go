package ratelimit

import (
	"context" // 判定前检查请求是否已取消。
	"errors"  // 构造构造函数的装配错误。
	"sync"    // 用一个互斥保护全部本地状态，保证同进程多桶原子。
	"time"    // 注入时钟、恢复周期与状态过期时刻。
)

// localCleanupScanLimit 限制一次机会式清理最多检查的条目数。
//
// 清理发生在请求路径上，必须是有界的：Go 的 map 遍历起点随机，单次扫描不完也
// 会在后续请求里继续覆盖到别的条目。清不出空间时宁可返回不可用，也不驱逐活动键。
const localCleanupScanLimit = 64

// localBucketState 是进程内单桶状态。
//
// 与 Redis 用同一套定点单位（毫额度），两种模式的恢复速度、边界行为才对得上，
// 不会出现"Redis 拒绝、本地放行"或反之的口径差异。
type localBucketState struct {
	// tokensMilli 是当前剩余额度（毫额度）。
	tokensMilli int64

	// updatedAt 是本次恢复计算的基准时刻。
	updatedAt time.Time

	// fullAt 是"从 updatedAt 起桶必然已满"的时刻。
	//
	// 到达 fullAt 后，状态与一个全新的满桶完全等价，删除它不改变任何判定结果，
	// 因此它是唯一允许被清理的条件——清理低于满桶的活跃状态等于凭空发放额度。
	fullAt time.Time
}

// LocalLimiter 是进程内严格回退限流器。
//
// 它只保证单进程限额：每个进程各有一份状态，多实例部署时合计额度会按实例数放大。
// 它只在 Redis 不可用时兜底，不是分布式安全限流。
//
// 只使用每个桶的 Degraded 策略：Primary 是共享额度，本地无法诚实保证。Degraded
// 为 nil 的桶（跨实例的 IP 总量、AI 全平台总量）直接不参与判定；一个都不剩时
// 返回 ErrRateLimitUnavailable，而不是无条件放行。
//
// Decision.Degraded 由编排层标记，本类型只负责判定。
type LocalLimiter struct {
	mu sync.Mutex

	maxEntries int

	now func() time.Time

	buckets map[string]*localBucketState
}

// NewLocalLimiter 创建进程内回退限流器。
//
// maxEntries 是状态表条目上限，必须落在 ValidateLocalMaxEntries 允许的区间内：
// 越界值直接返回错误，不做静默兜底——默认值是配置层的决定（见 config 的
// ValidatedRateLimit），构造层不替调用方猜一个规模。
func NewLocalLimiter(maxEntries int) (*LocalLimiter, error) {
	return newLocalLimiterWithClock(maxEntries, time.Now)
}

// newLocalLimiterWithClock 创建可注入时钟的本地限流器，供同包测试使用。
//
// 它接受的前提与导出构造函数完全一致：条目上限必须已经合法、时钟必须存在。
// 非法输入返回错误，不会替换成默认值。
func newLocalLimiterWithClock(
	maxEntries int,
	now func() time.Time,
) (*LocalLimiter, error) {
	validated, err := ValidateLocalMaxEntries(maxEntries)
	if err != nil {
		return nil, err
	}
	if now == nil {
		return nil, errors.New("ratelimit local clock must not be nil")
	}

	return &LocalLimiter{
		maxEntries: validated,
		now:        now,
		buckets:    make(map[string]*localBucketState),
	}, nil
}

// localEntry 是一次判定中参与恢复计算的桶。
type localEntry struct {
	key    string
	policy BucketPolicy

	// state 为 nil 表示这是一个新键，其状态只在放行后才建立。
	state *localBucketState

	// tokensMilli 与 updatedAt 是恢复计算的结果，判定前不写回任何状态。
	tokensMilli int64
	updatedAt   time.Time
}

// Evaluate 在本地完成一次多桶原子判定。
//
// 一个互斥保护下先只读地算出所有桶恢复后的额度与全部决定，再在放行时一次性提交：
// 任一桶不足就整体拒绝，不扣减任何桶，也不会先逐桶修改再回滚。拒绝的请求不会
// 建立新状态，因此不能靠刷拒绝请求撑大状态表。
func (l *LocalLimiter) Evaluate(
	ctx context.Context,
	buckets []Bucket,
) (Decision, error) {
	if err := validateBuckets(buckets); err != nil {
		return Decision{}, err
	}

	// 请求已取消时不能继续消耗本地额度：那份额度属于这次请求，客户端已经不再
	// 等待它的结果。
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}

	entries := make([]localEntry, 0, len(buckets))
	for _, bucket := range buckets {
		if bucket.Degraded == nil {
			continue
		}

		entries = append(entries, localEntry{
			key:    bucket.Key,
			policy: *bucket.Degraded,
		})
	}

	if len(entries) == 0 {
		// 没有可诚实保证的进程内作用域：宁可不可用，也不能用一个假额度放行。
		return Decision{}, ErrRateLimitUnavailable
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()

	if !l.reserveEntriesLocked(entries, now) {
		return Decision{}, ErrRateLimitUnavailable
	}

	var maxWaitMilli int64
	allowed := true

	for index := range entries {
		entry := &entries[index]

		// 已有状态在锁内回填：判定与写回都只操作这一份快照。
		entry.state = l.buckets[entry.key]

		l.restoreLocked(entry, now)

		costMilli := entry.policy.Cost * milliTokensPerToken
		if entry.tokensMilli >= costMilli {
			continue
		}

		allowed = false

		waitMilli := localSpentMilliseconds(
			costMilli-entry.tokensMilli,
			int64(entry.policy.RefillEvery/time.Millisecond),
		)
		if waitMilli > maxWaitMilli {
			maxWaitMilli = waitMilli
		}
	}

	if !allowed {
		// 拒绝路径：不写状态，不建立新键，等待时间取所有不足桶中的最大值。
		return Decision{
			Allowed:    false,
			RetryAfter: time.Duration(maxWaitMilli) * time.Millisecond,
		}, nil
	}

	for index := range entries {
		entry := &entries[index]

		if entry.state == nil {
			entry.state = &localBucketState{}
			l.buckets[entry.key] = entry.state
		}

		entry.state.tokensMilli = entry.tokensMilli -
			entry.policy.Cost*milliTokensPerToken
		entry.state.updatedAt = entry.updatedAt
		entry.state.fullAt = entry.updatedAt.Add(fullRefillDuration(entry.policy))
	}

	return Decision{Allowed: true}, nil
}

// reserveEntriesLocked 确保状态表能为本次判定里的新键留出空间。
//
// 只在放行时才真正插入新键，这里先确认容量：达到上限就先做一次有界的机会式清理，
// 仍然放不下就返回 false，由调用方转成不可用错误。
func (l *LocalLimiter) reserveEntriesLocked(
	entries []localEntry,
	now time.Time,
) bool {
	pending := 0

	for index := range entries {
		if _, exists := l.buckets[entries[index].key]; !exists {
			pending++
		}
	}

	if pending == 0 || len(l.buckets)+pending <= l.maxEntries {
		return true
	}

	l.evictExpiredLocked(now)

	return len(l.buckets)+pending <= l.maxEntries
}

// evictExpiredLocked 删除已经到达满桶时刻的状态。
//
// 单次扫描条目数有上限，避免请求路径上的清理成本随表大小增长。
func (l *LocalLimiter) evictExpiredLocked(now time.Time) {
	scanned := 0

	for key, state := range l.buckets {
		if scanned >= localCleanupScanLimit {
			return
		}
		scanned++

		if !state.fullAt.After(now) {
			delete(l.buckets, key)
		}
	}
}

// restoreLocked 计算单个桶恢复后的额度与基准时刻，暂不写回状态。
//
// 状态只在放行路径上被写回：拒绝时所有桶都必须保持原样。
//
// 满桶语义与 Redis 侧脚本逐字一致：一旦恢复后达到容量上限，额度取满、基准时刻
// 取当前时间，桶满期间经过的时间不参与后续恢复计算。
func (l *LocalLimiter) restoreLocked(entry *localEntry, now time.Time) {
	refillMilli := int64(entry.policy.RefillEvery / time.Millisecond)

	if entry.state == nil {
		// 新键按满桶处理，基准时刻为当前时间：与 Redis 缺失桶的语义一致。
		entry.tokensMilli = entry.policy.Capacity * milliTokensPerToken
		entry.updatedAt = now

		return
	}

	tokensMilli := entry.state.tokensMilli
	updatedAt := entry.state.updatedAt

	elapsedMilli := int64(now.Sub(updatedAt) / time.Millisecond)
	if elapsedMilli < 0 {
		// 时钟回拨：负的经过时间按 0 处理，不能凭空增加额度。
		elapsedMilli = 0
	}

	gainMilli := localGainedMilli(elapsedMilli, refillMilli)

	capacityMilli := entry.policy.Capacity * milliTokensPerToken
	if gainMilli > capacityMilli-tokensMilli {
		gainMilli = capacityMilli - tokensMilli
	}

	if tokensMilli+gainMilli >= capacityMilli {
		// 满桶：把基准时刻钉在现在，桶满期间的时间不留下任何痕迹。
		//
		// 如果只按"实际补进的额度"推进基准时刻，桶满之后的那段时间会继续留在
		// 基准时刻与现在之间；下一次扣减之后它会被立刻兑换成额度，等于把容量
		// 上限抬高（存了多久就能连续放行多久）。满桶状态与"刚建立的满桶"完全
		// 等价，基准时刻取 now 正是这个等价关系的落地。
		entry.tokensMilli = capacityMilli
		entry.updatedAt = now

		return
	}

	if gainMilli > 0 {
		tokensMilli += gainMilli
		updatedAt = updatedAt.Add(
			time.Duration(localSpentMilliseconds(gainMilli, refillMilli)) *
				time.Millisecond,
		)
	}

	entry.tokensMilli = tokensMilli
	entry.updatedAt = updatedAt
}

// localGainedMilli 返回经过 elapsedMilli 毫秒后恢复的毫额度数。
//
// 用商余拆分而不是直接算 elapsedMilli * 1000 / refillMilli：后者在恢复周期很大
// 时中间乘积会溢出，商余拆分把每一步都限制在安全范围内，并且与 Lua 侧保持同一
// 个定义（向下取整）。
func localGainedMilli(elapsedMilli int64, refillMilli int64) int64 {
	if elapsedMilli <= 0 || refillMilli <= 0 {
		return 0
	}

	whole := elapsedMilli / refillMilli
	rest := elapsedMilli - whole*refillMilli

	return whole*milliTokensPerToken +
		rest*milliTokensPerToken/refillMilli
}

// localSpentMilliseconds 返回恢复 gainMilli 毫额度所消耗的毫秒数，向上取整。
//
// 向上取整保证"刚好恢复一枚额度"的边界不会反复允许又拒绝：基准时刻只会被推到
// 与已发放额度真正对应的时间点，剩余不足 1 毫额度的零头留到下次继续累积。
func localSpentMilliseconds(gainMilli int64, refillMilli int64) int64 {
	if gainMilli <= 0 || refillMilli <= 0 {
		return 0
	}

	whole := gainMilli / milliTokensPerToken
	rest := gainMilli - whole*milliTokensPerToken

	spent := whole * refillMilli
	if rest > 0 {
		spent += (rest*refillMilli + milliTokensPerToken - 1) /
			milliTokensPerToken
	}

	return spent
}

// fullRefillDuration 返回桶从空恢复到满所需的时间。
func fullRefillDuration(policy BucketPolicy) time.Duration {
	return time.Duration(fullRefillMilliseconds(policy)) * time.Millisecond
}

package distributedlock

import (
	"context"         // 承载调用方上下文并完成失败分类。
	"crypto/rand"     // 提供生产默认随机源。
	"encoding/base64" // 编码持有者标识。
	"io"              // 读取随机源并表达随机源类型。
	"strconv"         // 构造整数毫秒租期参数。
	"time"            // 表达租期。

	"github.com/redis/go-redis/v9" // 复用项目已有的 Redis 客户端与脚本缓存。
)

// RedisLockExecutor 是组件需要的最小 Redis 依赖：既能执行脚本，也能做 SET NX。
// *redis.Client 直接满足该接口；组件不负责创建、配置或关闭客户端。
type RedisLockExecutor interface {
	redis.Scripter

	SetNX(
		ctx context.Context,
		key string,
		value interface{},
		expiration time.Duration,
	) *redis.BoolCmd
}

// RedisStatusReporter 是与现有健康组件结构兼容的最小上报接口。
// 组件不导入 internal/health，*health.RedisHealth 可直接满足该接口。
type RedisStatusReporter interface {
	MarkAvailable()

	MarkUnavailable()
}

// renewLockScriptSource 是唯一的原子续租脚本：只有锁值仍是本租约的持有者时才延长 TTL。
//
// 判断与续期必须在同一次脚本执行内完成。若拆成 Go 侧的 GET 加 PEXPIRE，两者之间会
// 出现窗口：锁刚好过期并被其他实例接管，此时 PEXPIRE 会把别人刚建立的锁续上。
// 脚本返回 1 表示仍持有且续租成功，返回 0 表示锁已过期、已被接管或持有者不匹配——
// 后者是正常结果，不是故障。
const renewLockScriptSource = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end

return 0
`

// releaseLockScriptSource 是唯一的原子释放脚本：只有锁值仍是本租约的持有者时才删除锁键。
//
// 与续租同理：先 GET 再由 Go 侧决定是否 DEL，会在两者之间留下窗口，导致删除刚刚
// 过期并被其他实例取得的新锁。脚本返回 1 表示删掉了自己的锁，返回 0 表示锁已不存在
// 或已被接管，两种都是正常结果。
const releaseLockScriptSource = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('DEL', KEYS[1])
end

return 0
`

// setWhileOwnedScriptSource 在同一条 Redis 命令内校验租约并写入带 TTL 的缓存页。
const setWhileOwnedScriptSource = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
    return 1
end

return 0
`

// 脚本对象在包级共享：redis.Script 在构造时预计算 SHA，运行期字段只读，
// 由驱动负责 EVALSHA 与 NOSCRIPT 回退，因此并发使用是安全的。
var renewLockScript = redis.NewScript(renewLockScriptSource)

var releaseLockScript = redis.NewScript(releaseLockScriptSource)
var setWhileOwnedScript = redis.NewScript(setWhileOwnedScriptSource)

// defaultLockRandom 是生产默认随机源：crypto/rand.Reader 明确支持并发读取，
// 因此同一个锁组件可以被多个 goroutine 同时使用。
var defaultLockRandom io.Reader = rand.Reader

// acquirePlan 是一次获取尝试在本地准备好的内容：完整锁键与本次持有者标识。
type acquirePlan struct {
	key string

	owner string
}

// TryAcquire 尝试获取 resource 的锁。
//
// 顺序固定为：校验接收者、上下文、资源名、租期与完整锁键 → 生成独立持有者标识 →
// SET <key> <owner> NX <ttl> → 解释结果。校验失败时随机源与 Redis 都是零调用。
// 抢锁失败不重试、不等待、不改写别人的锁，也不创建进程内替代锁。
func (l *RedisLeaseLock) TryAcquire(
	ctx context.Context,
	resource string,
	ttl time.Duration,
) (AcquireResult, error) {

	plan, err := l.prepareAcquire(ctx, resource, ttl)
	if err != nil {
		return AcquireResult{}, err
	}

	// 租期原样交给驱动：go-redis 在 SetNX 内部合成带过期时间的原子 SET
	// （亚秒租期用 PX，整秒租期用 EX，两者语义相同），组件不自己拆成两步。
	acquired, err := l.executor.SetNX(ctx, plan.key, plan.owner, ttl).Result()
	if err != nil {
		return AcquireResult{}, lockFailureError(ctx, l.status)
	}

	markLockAvailable(l.status)

	if !acquired {
		// 其他实例已持有：正常竞争失败，既不是错误，也不返回任何租约。
		return AcquireResult{}, nil
	}

	return AcquireResult{
		Acquired: true,
		Lease: &Lease{
			executor: l.executor,
			status:   l.status,
			lockKey:  plan.key,
			owner:    plan.owner,
		},
	}, nil
}

// Renew 原子续租：只有锁值仍是本租约的持有者时才延长 TTL。
//
// 它只做一次续租，不按 DefaultRenewInterval 自行循环，也不启动定时器。
func (l *Lease) Renew(ctx context.Context, ttl time.Duration) (bool, error) {

	if !l.usable() {
		return false, ErrInvalidLockConfig
	}

	if ctx == nil {
		return false, ErrInvalidLockConfig
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}

	if err := validateLockTTL(ttl); err != nil {
		return false, err
	}

	// ARGV[1] 是租约自己的持有者标识，ARGV[2] 是严格为正的整数毫秒租期：
	// 租期校验保证它至少为 1。
	return l.runOwnerScript(
		ctx,
		renewLockScript,
		[]string{l.lockKey},
		l.owner,
		strconv.FormatInt(ttl.Milliseconds(), 10),
	)
}

// Release 原子释放：只有锁值仍是本租约的持有者时才删除锁键。
//
// 组件不在内存里把租约标成“已释放”再跳过 Redis：重复释放仍由 Redis 当前状态决定，
// 否则会掩盖过期后新持有者的安全问题。
func (l *Lease) Release(ctx context.Context) (bool, error) {

	if !l.usable() {
		return false, ErrInvalidLockConfig
	}

	if ctx == nil {
		return false, ErrInvalidLockConfig
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}

	// 释放不接受 TTL 参数：脚本只比较持有者后删除自己的锁。
	return l.runOwnerScript(ctx, releaseLockScript, []string{l.lockKey}, l.owner)
}

// SetWhileOwned 仅在租约仍归当前持有者时写入目标键，false 表示租约已丢失。
func (l *Lease) SetWhileOwned(
	ctx context.Context,
	key string,
	value []byte,
	ttl time.Duration,
) (bool, error) {
	if !l.usable() || ctx == nil || key == "" || key == l.lockKey {
		return false, ErrInvalidLockConfig
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validateLockTTL(ttl); err != nil {
		return false, err
	}

	return l.runOwnerScript(
		ctx, setWhileOwnedScript, []string{l.lockKey, key}, l.owner, string(value), strconv.FormatInt(ttl.Milliseconds(), 10),
	)
}

// prepareAcquire 完成获取前的全部本地工作：参数校验与持有者标识生成。
//
// 校验全部先于随机源与 Redis：非法参数只返回 ErrInvalidLockConfig，随机源故障只返回
// ErrLockUnavailable，两者都不触碰 Redis，也不改变健康状态。
func (l *RedisLeaseLock) prepareAcquire(
	ctx context.Context,
	resource string,
	ttl time.Duration,
) (acquirePlan, error) {

	if !l.usable() {
		return acquirePlan{}, ErrInvalidLockConfig
	}

	if ctx == nil {
		return acquirePlan{}, ErrInvalidLockConfig
	}

	if err := ctx.Err(); err != nil {
		return acquirePlan{}, err
	}

	if err := validateLockName(resource); err != nil {
		return acquirePlan{}, err
	}

	if err := validateLockTTL(ttl); err != nil {
		return acquirePlan{}, err
	}

	key := l.namespace + ":" + resource

	if err := validateLockKey(key); err != nil {
		return acquirePlan{}, err
	}

	owner, err := generateLockOwner(l.random)
	if err != nil {
		return acquirePlan{}, err
	}

	return acquirePlan{key: key, owner: owner}, nil
}

// runOwnerScript 执行持有者校验脚本，并把回复严格解释为布尔结果。
//
// 只接受整数 0 或 1：返回 0 表示锁已不是自己的，是正常结果，仍标记 Redis 可用；
// 字符串、空回复、浮点、布尔、负数、大于 1 的整数以及命令失败都属于协议错误或
// Redis 故障。这里刻意不用驱动提供的宽松取整方法，避免字符串回复被静默当成整数。
func (l *Lease) runOwnerScript(
	ctx context.Context,
	script *redis.Script,
	keys []string,
	args ...string,
) (bool, error) {

	argumentValues := make([]interface{}, 0, len(args))
	for _, arg := range args {
		argumentValues = append(argumentValues, arg)
	}

	reply, err := script.Run(
		ctx,
		l.executor,
		keys,
		argumentValues...,
	).Result()
	if err != nil {
		return false, lockFailureError(ctx, l.status)
	}

	value, isInteger := reply.(int64)
	if !isInteger {
		return false, lockFailureError(ctx, l.status)
	}

	if value != 0 && value != 1 {
		return false, lockFailureError(ctx, l.status)
	}

	// 无论返回 0 还是 1，都说明 Redis 正常回答了：前者是租约已丢失，不是故障。
	markLockAvailable(l.status)

	return value == 1, nil
}

// generateLockOwner 从随机源读取固定字节并编码为无填充 Base64URL 持有者标识。
//
// 随机源故障既不访问 Redis，也不改变健康状态，因为故障不来自 Redis。
func generateLockOwner(source io.Reader) (string, error) {

	buffer := make([]byte, lockOwnerBytes)

	if _, err := io.ReadFull(source, buffer); err != nil {
		return "", ErrLockUnavailable
	}

	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// markLockAvailable 在健康上报对象存在时标记 Redis 可用。
func markLockAvailable(status RedisStatusReporter) {

	if status != nil {
		status.MarkAvailable()
	}
}

// lockFailureError 把 Redis 命令或协议失败收敛为稳定错误。
//
// 只有调用方上下文在失败之后已完成时才返回原始上下文错误，且不改变健康状态；
// 调用方上下文仍有效时，即使底层错误包装了上下文错误，也按 Redis 故障处理。
// 它刻意不接收底层错误：地址、凭据、锁键、资源名、持有者标识与 Lua 内容都不会向上泄露。
func lockFailureError(ctx context.Context, status RedisStatusReporter) error {

	if err := ctx.Err(); err != nil {
		return err
	}

	if status != nil {
		status.MarkUnavailable()
	}

	return ErrLockUnavailable
}

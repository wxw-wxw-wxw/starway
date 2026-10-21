package ratelimit

import (
	"context" // 传递请求取消与超时给 Redis 命令。
	"errors"  // 定义 Redis 返回协议错误。
	"time"    // 表达恢复周期与等待时间。

	"github.com/redis/go-redis/v9" // 复用项目已有的 Redis 客户端与脚本缓存。
)

// redisTokenBucketScript 是多桶令牌桶的唯一原子脚本。
//
// 一次 Allow 只执行这一个脚本：所有桶的恢复计算、判断和扣减都在脚本内完成，
// 不存在"逐个桶 GET/SET"的窗口。脚本固定分三个阶段：
//
//  1. 只读：取 Redis 时间，读取并解释所有桶状态，在局部变量里算出恢复后的额度；
//  2. 只判断：任一桶不足以支付成本就整体拒绝，此时一个字节都没写；
//  3. 全部满足才扣减并写回全部桶，逐桶刷新 TTL。
//
// 时间只来自 Redis 服务器（TIME），多个 Go 实例因此共享同一限额，不依赖各实例
// 本机时钟是否一致。缺失桶按"满桶、观察时间为当前时间"处理。
//
// 内部单位是毫额度（1 个额度 = 1000 毫额度），与本地回退保持一致；毫额度与毫秒
// 之间的换算全部用商余拆分：Lua 数字是双精度，恢复周期很大时直接算
// elapsedMS * 1000 这类乘积会超过 2^53 而丢精度。Lua 5.1 没有整除运算符，向下
// 取整一律用 math.floor。
//
// 状态是每桶一个 HASH：t 是剩余毫额度，ts 是上次恢复计算的 Redis 时间（毫秒）。
// 状态每次成功写回都刷新 TTL。
//
// 满桶语义：一旦恢复后达到容量上限，额度和基准时刻都按"当前"写（t = capacity，
// ts = now）。桶满期间经过的时间不留痕迹，否则下一次扣减会把这段历史时间立刻
// 兑换成额度，等于抬高容量上限。本地回退的 restoreLocked 采用同一套语义。
//
// 状态校验：t 与 ts 必须都是有限、非负、整数，否则整个判定按状态损坏返回错误，
// 由 Go 侧转成本地回退——绝不静默当成 0 或满桶（那等于放行）。唯一的例外是
// "键不存在"，它按满桶处理。
//
// 需要 Redis 5.0 及以上：脚本按效果复制后，脚本内才允许使用 TIME。
const redisTokenBucketScript = `
local count = #KEYS
if count < 1 or count > 8 then
    return redis.error_reply('ratelimit bucket count out of range')
end

-- ARGV 每桶 4 个：容量(毫额度)、恢复间隔(毫秒)、成本(毫额度)、TTL(毫秒)
local capacity = {}
local refill = {}
local cost = {}
local ttl = {}
for i = 1, count do
    local base = (i - 1) * 4
    capacity[i] = tonumber(ARGV[base + 1])
    refill[i] = tonumber(ARGV[base + 2])
    cost[i] = tonumber(ARGV[base + 3])
    ttl[i] = tonumber(ARGV[base + 4])
    if capacity[i] == nil or refill[i] == nil or cost[i] == nil or ttl[i] == nil
        or capacity[i] <= 0 or refill[i] <= 0 or cost[i] <= 0
        or cost[i] > capacity[i] or ttl[i] <= 0 then
        return redis.error_reply('ratelimit bucket arguments invalid')
    end
end

local seconds = redis.call('TIME')
local nowMS = tonumber(seconds[1]) * 1000 + math.floor(tonumber(seconds[2]) / 1000)

local function gainedMilli(elapsedMS, refillMS)
    local whole = math.floor(elapsedMS / refillMS)
    local rest = elapsedMS - whole * refillMS
    return whole * 1000 + math.floor(rest * 1000 / refillMS)
end

local function spentMS(gainMilli, refillMS)
    local whole = math.floor(gainMilli / 1000)
    local rest = gainMilli - whole * 1000
    return whole * refillMS + math.ceil(rest * refillMS / 1000)
end

-- stateNumber 把状态字段解释成"有限、非负、整数"，任何偏离都返回 nil。
-- inf 与 nan 也在这里被挡住：它们能通过 < 和 > 的比较而不触发任何分支，
-- 一旦进入 tokens 就会让后续判断静默失效。
local function stateNumber(value)
    if value == false then
        return nil
    end
    local number = tonumber(value)
    if number == nil then
        return nil
    end
    if number ~= number or number == math.huge or number == -math.huge then
        return nil
    end
    if number < 0 or math.floor(number) ~= number then
        return nil
    end
    return number
end

-- 阶段一：只读。
local tokens = {}
local stamps = {}
for i = 1, count do
    local state = redis.call('HMGET', KEYS[i], 't', 'ts')
    local stored = stateNumber(state[1])
    local stamp = stateNumber(state[2])

    if stored == nil or stamp == nil then
        if state[1] == false and state[2] == false then
            -- 键不存在：按满桶、基准时间为当前 Redis 时间处理。
            tokens[i] = capacity[i]
            stamps[i] = nowMS
        else
            -- 字段缺失、非数字、负数、小数、inf 或 nan：状态损坏，交给本地回退。
            return redis.error_reply('ratelimit state corrupted')
        end
    else
        -- 容量被调小时，历史状态里的额度可能超过新容量：钳制到新容量。
        -- 这是唯一允许改动的既有状态，且只发生在超出上限时；钳制之后桶即为满桶，
        -- 基准时刻随之取当前时间。
        if stored > capacity[i] then stored = capacity[i] end

        local elapsed = nowMS - stamp
        if elapsed < 0 then elapsed = 0 end

        local gain = gainedMilli(elapsed, refill[i])
        if gain > capacity[i] - stored then gain = capacity[i] - stored end

        if stored + gain >= capacity[i] then
            -- 满桶：额度和基准时刻都按当前写，桶满期间的时间不累积。
            tokens[i] = capacity[i]
            stamps[i] = nowMS
        elseif gain > 0 then
            tokens[i] = stored + gain
            stamps[i] = stamp + spentMS(gain, refill[i])
        else
            tokens[i] = stored
            stamps[i] = stamp
        end
    end
end

-- 阶段二：只判断，不写任何状态。
local allowed = true
local retryMS = 0
for i = 1, count do
    if tokens[i] < cost[i] then
        allowed = false
        local wait = spentMS(cost[i] - tokens[i], refill[i])
        if wait > retryMS then retryMS = wait end
    end
end

if not allowed then
    if retryMS < 1 then
        return redis.error_reply('ratelimit retry interval invalid')
    end
    return {0, retryMS, 0}
end

-- 阶段三：全部满足才扣减写回。
for i = 1, count do
    redis.call(
        'HSET',
        KEYS[i],
        't', string.format('%.0f', tokens[i] - cost[i]),
        'ts', string.format('%.0f', stamps[i])
    )
    redis.call('PEXPIRE', KEYS[i], string.format('%.0f', ttl[i]))
end

return {1, 0, count}
`

// errRedisProtocol 表示 Redis 返回的结果不符合约定协议。
//
// 它按"Redis 判定失败"处理：交给本地收紧额度接管，绝不当作放行。
var errRedisProtocol = errors.New("ratelimit redis reply violates protocol")

// RedisStatusReporter 是限流组件需要的最小健康上报接口。
//
// 它与 internal/cache 的同名接口结构一致，但不修改健康模块或缓存实现：任务 8
// 负责把限流状态接到现有 /health 的 Redis 依赖上。
type RedisStatusReporter interface {
	MarkAvailable()

	MarkUnavailable()
}

// RedisTokenBucket 是基于 Redis 的共享令牌桶。
//
// 它独占以下职责，编排层不再重复实现：执行 Lua、校验 Redis 返回协议、标记 Redis
// 可用性、管理命名空间。
//
// 本类型只按每个桶的 Primary 策略判定；降级策略与模式切换属于 FallbackLimiter。
type RedisTokenBucket struct {
	executor redis.Scripter

	status RedisStatusReporter

	namespace string

	script *redis.Script
}

// NewRedisTokenBucket 创建共享令牌桶判定器。
//
// executor 是 go-redis 的最小脚本执行接口，可以是 *redis.Client 或
// *redis.UniversalClient；客户端本身的创建与生命周期由任务 8 的生产装配负责。
// status 可以为 nil（不上报健康状态）。
//
// 装配错误在这里立即暴露，不构造"看起来可用"的对象：executor 为空或命名空间
// 非法都返回错误。Redis 未配置不是用空执行器表达——那种情况由任务 8 直接向
// NewFallbackLimiter 传 nil，从第一次请求起就走本地收紧额度。
func NewRedisTokenBucket(
	executor redis.Scripter,
	status RedisStatusReporter,
	namespace string,
) (*RedisTokenBucket, error) {
	if executor == nil {
		return nil, errors.New("ratelimit redis executor must not be nil")
	}

	validNamespace, err := ValidateNamespace(namespace)
	if err != nil {
		return nil, err
	}

	return &RedisTokenBucket{
		executor:  executor,
		status:    status,
		namespace: validNamespace,
		script:    redis.NewScript(redisTokenBucketScript),
	}, nil
}

// Evaluate 用一次 Lua 脚本完成多桶原子判定。
//
// 只有脚本成功返回且返回协议合法才算判定完成：连接、超时、脚本错误和非法返回
// 都返回错误，由 FallbackLimiter 转成严格的本地判定，绝不在这里放行。
func (b *RedisTokenBucket) Evaluate(
	ctx context.Context,
	buckets []Bucket,
) (Decision, error) {
	if b == nil {
		// 装配缺陷：构造函数保证不会返回空指针，走到这里说明调用方忽略了构造错误
		// 或手工造了空指针。它是配置错误而不是运行期依赖故障——必须以参数错误
		// 上报，不能被 FallbackLimiter 当成"Redis 故障"降级成本地限流藏起来。
		return Decision{}, invalidBucket("redis token bucket is not constructed")
	}

	if err := validateBuckets(buckets); err != nil {
		return Decision{}, err
	}

	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}

	keys := make([]string, 0, len(buckets))
	arguments := make([]any, 0, len(buckets)*4)

	for _, bucket := range buckets {
		policy := bucket.Primary

		keys = append(keys, b.namespace+":"+bucket.Key)
		arguments = append(
			arguments,
			policy.Capacity*milliTokensPerToken,
			int64(policy.RefillEvery/time.Millisecond),
			policy.Cost*milliTokensPerToken,
			stateTTLMilliseconds(policy),
		)
	}

	raw, err := b.script.Run(ctx, b.executor, keys, arguments...).Result()
	if err != nil {
		// 请求上下文被取消不算依赖故障：这里无法判断 Redis 本身是否健康，不该
		// 因为客户端放弃等待就把 Redis 标成不可用。
		if ctx.Err() == nil {
			b.markUnavailable()
		}

		return Decision{}, err
	}

	decision, err := parseRedisDecision(raw, len(keys))
	if err != nil {
		b.markUnavailable()

		return Decision{}, err
	}

	b.markAvailable()

	return decision, nil
}

// parseRedisDecision 校验脚本返回的 [允许标记, 等待毫秒, 已写桶数]。
//
// 返回值的数量、类型、范围任何一项不符都按判定失败处理：脚本没写状态却说要放行，
// 或者只写了一半的桶，都不能被当成成功。额度不足是正常业务拒绝，不是协议错误。
func parseRedisDecision(raw any, bucketCount int) (Decision, error) {
	values, ok := raw.([]any)
	if !ok || len(values) != 3 {
		return Decision{}, errRedisProtocol
	}

	allowed, allowedOK := values[0].(int64)
	retryMilli, retryOK := values[1].(int64)
	written, writtenOK := values[2].(int64)

	if !allowedOK || !retryOK || !writtenOK {
		return Decision{}, errRedisProtocol
	}

	switch allowed {
	case 1:
		if retryMilli != 0 || written != int64(bucketCount) {
			return Decision{}, errRedisProtocol
		}

		return Decision{Allowed: true}, nil
	case 0:
		if retryMilli < 1 ||
			retryMilli > int64(maxPolicyFullRefill/time.Millisecond) ||
			written != 0 {

			return Decision{}, errRedisProtocol
		}

		return Decision{
			Allowed:    false,
			RetryAfter: time.Duration(retryMilli) * time.Millisecond,
		}, nil
	default:
		return Decision{}, errRedisProtocol
	}
}

// markAvailable 上报 Redis 判定成功。
func (b *RedisTokenBucket) markAvailable() {
	if b.status != nil {
		b.status.MarkAvailable()
	}
}

// markUnavailable 上报 Redis 判定失败。
func (b *RedisTokenBucket) markUnavailable() {
	if b.status != nil {
		b.status.MarkUnavailable()
	}
}

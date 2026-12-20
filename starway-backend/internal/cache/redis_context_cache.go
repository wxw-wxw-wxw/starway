package cache

import (
	"context" // 传递 Redis 缓存操作的取消信号和超时。
	"errors"  // 返回不包含连接凭据的 Redis 配置错误。
	"time"    // 设置缓存 TTL 和信封生成时间。

	"github.com/redis/go-redis/v9" // 读写 G7 上下文组件的 Redis JSON 缓存。
)

const contextCacheInvalidationScanCount = 128

// ErrRedisContextCacheConfiguration 表示 Redis 连接配置无法创建客户端。
var ErrRedisContextCacheConfiguration = errors.New("redis context cache configuration invalid")

// RedisContextCache 使用 Redis 保存带版本和用户作用域的上下文组件。
type RedisContextCache struct {
	client redis.UniversalClient
	status RedisStatusReporter
}

// RedisStatusReporter 接收真实 Redis 请求证明的依赖可用性变化。
type RedisStatusReporter interface {
	MarkAvailable()
	MarkUnavailable()
}

// NewRedisContextCache 创建 Redis 上下文缓存适配器。
func NewRedisContextCache(
	client redis.UniversalClient,
	status ...RedisStatusReporter,
) *RedisContextCache {
	contextCache := &RedisContextCache{client: client}
	if len(status) > 0 {
		contextCache.status = status[0]
	}
	return contextCache
}

// NewRedisClientFromURL 按 URL 与连接、读写超时创建 go-redis 客户端。
//
// 生产装配用它创建唯一一个连接池，再交给上下文缓存、限流令牌桶与健康探测共享。
// 连接池的关闭职责属于持有它的装配层：本包不替调用方关闭，也不各自再建一个。
//
// URL 无法解析时返回 ErrRedisContextCacheConfiguration；错误文本里不出现连接串。
func NewRedisClientFromURL(
	redisURL string,
	dialTimeout time.Duration,
	readTimeout time.Duration,
) (*redis.Client, error) {
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, ErrRedisContextCacheConfiguration
	}
	// 让课程列表切代等带独立时限的操作也能约束 Redis 的网络读写。
	options.ContextTimeoutEnabled = true
	if dialTimeout > 0 {
		options.DialTimeout = dialTimeout
		options.PoolTimeout = dialTimeout
	}
	if readTimeout > 0 {
		options.ReadTimeout = readTimeout
		options.WriteTimeout = readTimeout
	}

	return redis.NewClient(options), nil
}

// NewRedisContextCacheFromURL 创建客户端并设置受控的连接、读写超时。
//
// 保留它是为了不改动历史调用点：客户端的构造规则与共享工厂完全一致。
func NewRedisContextCacheFromURL(
	redisURL string,
	dialTimeout time.Duration,
	readTimeout time.Duration,
	status ...RedisStatusReporter,
) (*RedisContextCache, error) {
	client, err := NewRedisClientFromURL(redisURL, dialTimeout, readTimeout)
	if err != nil {
		return nil, err
	}

	return NewRedisContextCache(client, status...), nil
}

// Close 释放 Redis 客户端连接池。
func (c *RedisContextCache) Close() error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Close()
}

// Get 按作用域和版本读取缓存；缺失、损坏或版本不匹配均视为未命中。
func (c *RedisContextCache) Get(
	ctx context.Context,
	key ContextCacheKey,
	destination any,
) error {
	if c == nil || c.client == nil {
		return ErrContextCacheUnavailable
	}
	redisKey, err := key.RedisKey()
	if err != nil {
		return err
	}
	data, err := c.client.Get(ctx, redisKey).Bytes()
	if err == redis.Nil {
		c.markAvailable()
		return ErrContextCacheMiss
	}
	if err != nil {
		c.markUnavailable()
		return err
	}
	c.markAvailable()
	return DecodeContextCacheEnvelope(key, data, destination)
}

// Set 写入一个带 schema 与 source version 的 JSON 信封，并设置有限 TTL。
func (c *RedisContextCache) Set(
	ctx context.Context,
	key ContextCacheKey,
	value any,
	ttl time.Duration,
) error {
	if c == nil || c.client == nil {
		return ErrContextCacheUnavailable
	}
	if ttl <= 0 {
		return ErrContextCacheKeyInvalid
	}
	redisKey, err := key.RedisKey()
	if err != nil {
		return err
	}
	data, err := EncodeContextCacheEnvelope(key, value, time.Now())
	if err != nil {
		return err
	}
	if err := c.client.Set(ctx, redisKey, data, ttl).Err(); err != nil {
		c.markUnavailable()
		return err
	}
	c.markAvailable()
	return nil
}

// InvalidateScope 使用有界 SCAN 删除指定用户和资源的所有版本与历史边界键。
func (c *RedisContextCache) InvalidateScope(
	ctx context.Context,
	scope ContextCacheScope,
) error {
	if c == nil || c.client == nil {
		return ErrContextCacheUnavailable
	}
	pattern, err := contextCacheScopePattern(scope)
	if err != nil {
		return err
	}
	var cursor uint64
	for {
		keys, nextCursor, err := c.client.Scan(
			ctx,
			cursor,
			pattern,
			contextCacheInvalidationScanCount,
		).Result()
		if err != nil {
			c.markUnavailable()
			return err
		}
		if len(keys) > 0 {
			if err := c.client.Unlink(ctx, keys...).Err(); err != nil {
				c.markUnavailable()
				return err
			}
		}
		cursor = nextCursor
		if cursor == 0 {
			c.markAvailable()
			return nil
		}
	}
}

// Ping 探测 Redis 并同步最近一次可用状态。
func (c *RedisContextCache) Ping(ctx context.Context) error {
	if c == nil || c.client == nil {
		c.markUnavailable()
		return ErrContextCacheUnavailable
	}
	if err := c.client.Ping(ctx).Err(); err != nil {
		c.markUnavailable()
		return err
	}
	c.markAvailable()
	return nil
}

func (c *RedisContextCache) markAvailable() {
	if c != nil && c.status != nil {
		c.status.MarkAvailable()
	}
}

func (c *RedisContextCache) markUnavailable() {
	if c != nil && c.status != nil {
		c.status.MarkUnavailable()
	}
}

package cache

import (
	"context"         // 传递 Redis 命令的取消信号和超时。
	"crypto/rand"     // 生成共享代号的密码安全随机源。
	"encoding/base64" // 用无填充 URL 安全编码生成共享代号。
	"errors"          // 识别 Redis 未命中与上下文取消错误。
	"io"              // 读写随机源并绑定最小随机读取接口。
	mathrand "math/rand/v2"
	"time" // 设置页面缓存生存时间和信封生成时刻。

	"github.com/redis/go-redis/v9" // 读写已发布课程分页列表的 Redis 缓存。
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock"

	"github.com/wxw-wxw-wxw/starway/internal/model" // 缓存公开课程列表的字段载体。
)

// RedisPublishedCourseListCache 使用 Redis 保存已发布课程的分页列表。
//
// 它复用装配层持有的共享客户端：本组件不创建连接池，不解析连接串，也不调用 Close。
type RedisPublishedCourseListCache struct {
	client redis.Cmdable

	namespace string

	status RedisStatusReporter

	// ttl 与 random 由构造函数写入生产默认值，只在对象开始并发使用前可替换，
	// Lookup、Store、Invalidate 执行期间都只读不改。
	ttl time.Duration

	random io.Reader
}

// NewRedisPublishedCourseListCache 创建已发布课程列表缓存适配器。
//
// 命名空间必须显式传入并逐字节校验；生产装配使用
// DefaultPublishedCourseListCacheNamespace，测试使用随机隔离命名空间。
func NewRedisPublishedCourseListCache(
	client redis.Cmdable,
	namespace string,
	status ...RedisStatusReporter,
) (*RedisPublishedCourseListCache, error) {
	if err := validatePublishedCourseListNamespace(namespace); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, ErrPublishedCourseListCacheUnavailable
	}

	publishedCourseListCache := &RedisPublishedCourseListCache{
		client:    client,
		namespace: namespace,
		ttl:       DefaultPublishedCourseListCacheTTL,
		random:    rand.Reader,
	}
	if len(status) > 0 {
		publishedCourseListCache.status = status[0]
	}
	return publishedCourseListCache, nil
}

// Lookup 读取某一代下固定分页的课程列表。
//
// 命中、空页、未命中和 Redis 不可用四种结果由 Hit、Generation 与错误共同表达。
func (c *RedisPublishedCourseListCache) Lookup(
	ctx context.Context,
	page PublishedCourseListPage,
) (PublishedCourseListLookup, error) {
	if c == nil || c.client == nil {
		return PublishedCourseListLookup{}, ErrPublishedCourseListCacheUnavailable
	}
	// 入参校验必须在访问 Redis 之前完成，也不能影响健康状态。
	if err := validatePublishedCourseListPage(page); err != nil {
		return PublishedCourseListLookup{}, err
	}
	if err := publishedCourseListContextError(ctx); err != nil {
		return PublishedCourseListLookup{}, err
	}

	generation, err := c.currentGeneration(ctx)
	if err != nil {
		return PublishedCourseListLookup{}, err
	}

	data, err := c.client.Get(
		ctx,
		publishedCourseListPageKey(c.namespace, generation, page),
	).Bytes()
	switch {
	case errors.Is(err, redis.Nil):
		// 页面键不存在是正常未命中，不是依赖故障。
		c.markAvailable()
		return PublishedCourseListLookup{Generation: generation}, nil
	case err != nil:
		return PublishedCourseListLookup{}, c.failRequest(ctx)
	}

	courses, hit := decodePublishedCourseListEnvelope(generation, page, data)
	// 损坏或元数据不匹配按未命中处理，Redis 本身仍然是健康的。
	c.markAvailable()
	if !hit {
		return PublishedCourseListLookup{Generation: generation}, nil
	}
	return PublishedCourseListLookup{
		Generation: generation,
		Courses:    courses,
		Hit:        true,
	}, nil
}

// Store 把回源结果写入调用方指定的那一代分页键。
//
// Store 只校验代号形式，绝不重新读取当前代号：失效前开始查询的旧快照只能写回旧代键，
// 不会污染切换后新一代缓存。旧代键最多保留页面 TTL，不会被新请求读到。
func (c *RedisPublishedCourseListCache) Store(
	ctx context.Context,
	page PublishedCourseListPage,
	generation string,
	courses []model.Course,
) error {
	return c.store(ctx, page, generation, courses, nil)
}

// StoreWithLease 写入原代号下的分页，并由 Redis 原子校验租约仍然有效。
func (c *RedisPublishedCourseListCache) StoreWithLease(
	ctx context.Context,
	page PublishedCourseListPage,
	generation string,
	courses []model.Course,
	lease *distributedlock.Lease,
) error {
	if lease == nil {
		return distributedlock.ErrInvalidLockConfig
	}
	return c.store(ctx, page, generation, courses, lease)
}

func (c *RedisPublishedCourseListCache) store(
	ctx context.Context,
	page PublishedCourseListPage,
	generation string,
	courses []model.Course,
	lease *distributedlock.Lease,
) error {
	if c == nil || c.client == nil {
		return ErrPublishedCourseListCacheUnavailable
	}
	if err := validatePublishedCourseListPage(page); err != nil {
		return err
	}
	if err := validatePublishedCourseListGeneration(generation); err != nil {
		return err
	}
	if err := publishedCourseListContextError(ctx); err != nil {
		return err
	}

	// 只允许已发布课程进入信封；非已发布课程在这里返回，Redis 零写入。
	data, err := encodePublishedCourseListEnvelope(
		generation,
		page,
		courses,
		time.Now(),
	)
	if err != nil {
		return err
	}

	key := publishedCourseListPageKey(c.namespace, generation, page)
	// 向下错开六分之一的生存时间，默认写入 25 到 30 秒。
	ttl := c.cacheTTL()
	maxJitterMilliseconds := ttl.Milliseconds() / 6
	ttl -= time.Duration(mathrand.Int64N(maxJitterMilliseconds+1)) * time.Millisecond
	if lease != nil {
		_, err := lease.SetWhileOwned(ctx, key, data, ttl)
		return err
	}
	if err := c.client.Set(ctx, key, data, ttl).Err(); err != nil {
		return c.failRequest(ctx)
	}

	c.markAvailable()
	return nil
}

// Invalidate 只切换共享代号，使新请求不再命中旧代页面。
//
// 它不枚举、不删除也不等待旧页回收：旧代键由页面 TTL 自然过期。
func (c *RedisPublishedCourseListCache) Invalidate(ctx context.Context) error {
	if c == nil || c.client == nil {
		return ErrPublishedCourseListCacheUnavailable
	}
	if err := publishedCourseListContextError(ctx); err != nil {
		return err
	}

	generation, err := c.newGeneration()
	if err != nil {
		// 随机源失败不是 Redis 故障：不写空代号，也不把 Redis 标成不可用。
		return ErrPublishedCourseListCacheUnavailable
	}

	if err := c.client.Set(
		ctx,
		publishedCourseListGenerationKey(c.namespace),
		generation,
		0,
	).Err(); err != nil {
		return c.failRequest(ctx)
	}

	c.markAvailable()
	return nil
}

// currentGeneration 读取共享代号，缺失时用 SET NX 在多个实例间选出唯一胜者。
//
// 有界重试：竞争失败就重新读取 Redis 中的胜者，最多三轮，不忙等也不无上限循环。
func (c *RedisPublishedCourseListCache) currentGeneration(
	ctx context.Context,
) (string, error) {
	generationKey := publishedCourseListGenerationKey(c.namespace)

	for round := 0; round < publishedCourseListGenerationRounds; round++ {
		value, err := c.client.Get(ctx, generationKey).Result()
		switch {
		case err == nil:
			if validatePublishedCourseListGeneration(value) != nil {
				// 协调状态不可信：不盲目覆盖，避免踩掉另一实例刚写入的合法代号。
				return "", ErrPublishedCourseListCacheUnavailable
			}
			return value, nil
		case errors.Is(err, redis.Nil):
		default:
			return "", c.failRequest(ctx)
		}

		candidate, err := c.newGeneration()
		if err != nil {
			// 随机源失败不是 Redis 故障：不写空代号，也不改变 Redis 健康状态。
			return "", ErrPublishedCourseListCacheUnavailable
		}

		won, err := c.client.SetNX(ctx, generationKey, candidate, 0).Result()
		if err != nil {
			return "", c.failRequest(ctx)
		}
		if won {
			return candidate, nil
		}
	}

	// 代号在竞争中被反复删除，取不到稳定胜者：交给调用方回源数据库。
	return "", ErrPublishedCourseListCacheUnavailable
}

// newGeneration 生成一个新的共享代号候选值。
func (c *RedisPublishedCourseListCache) newGeneration() (string, error) {
	buffer := make([]byte, publishedCourseListGenerationBytes)
	if _, err := io.ReadFull(c.randomSource(), buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// randomSource 返回随机源，零值对象也能安全退化到密码安全随机源。
func (c *RedisPublishedCourseListCache) randomSource() io.Reader {
	if c == nil || c.random == nil {
		return rand.Reader
	}
	return c.random
}

// cacheTTL 返回页面缓存生存时间上限，零值对象使用默认的 30 秒。
func (c *RedisPublishedCourseListCache) cacheTTL() time.Duration {
	if c == nil || c.ttl <= 0 {
		return DefaultPublishedCourseListCacheTTL
	}
	return c.ttl
}

// failRequest 把 Redis 命令失败折叠成稳定错误，并同步健康状态。
//
// 只有调用方自己的上下文结束才算取消：此时返回原上下文错误，不改变依赖健康状态。
// 调用方上下文仍然有效时，底层错误即使包装了 context.Canceled 或
// context.DeadlineExceeded（Redis 连接超时、命令超时或内部取消）也属于依赖故障：
// 标记不可用并只上报稳定错误。
//
// 这里刻意不接收底层错误：没有错误值可包装，就不存在把连接串或凭据带到上层的路径。
func (c *RedisPublishedCourseListCache) failRequest(ctx context.Context) error {
	if contextErr := publishedCourseListContextError(ctx); contextErr != nil {
		return contextErr
	}

	c.markUnavailable()
	return ErrPublishedCourseListCacheUnavailable
}

func (c *RedisPublishedCourseListCache) markAvailable() {
	if c != nil && c.status != nil {
		c.status.MarkAvailable()
	}
}

func (c *RedisPublishedCourseListCache) markUnavailable() {
	if c != nil && c.status != nil {
		c.status.MarkUnavailable()
	}
}

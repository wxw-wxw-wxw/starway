package service

import (
	"context" // 为上下文缓存失效测试提供操作上下文。
	"time"    // 实现测试缓存接口的生存时间参数。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 记录业务写入触发的缓存失效作用域。
)

type contextCacheSpy struct {
	scopes []cache.ContextCacheScope
	sets   []contextCacheSetCall

	err error
}

type contextCacheSetCall struct {
	key   cache.ContextCacheKey
	value any
	ttl   time.Duration
}

func (*contextCacheSpy) Get(context.Context, cache.ContextCacheKey, any) error {
	return cache.ErrContextCacheMiss
}

func (s *contextCacheSpy) Set(
	_ context.Context,
	key cache.ContextCacheKey,
	value any,
	ttl time.Duration,
) error {
	s.sets = append(s.sets, contextCacheSetCall{key: key, value: value, ttl: ttl})
	return s.err
}

func (s *contextCacheSpy) InvalidateScope(
	_ context.Context,
	scope cache.ContextCacheScope,
) error {
	s.scopes = append(s.scopes, scope)
	return s.err
}

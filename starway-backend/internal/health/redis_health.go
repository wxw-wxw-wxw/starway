package health

import (
	"context"     // 传递 Redis 健康探测的取消信号和超时。
	"errors"      // 定义 Redis 不可用时返回的稳定错误。
	"sync/atomic" // 并发安全地保存最近一次 Redis 健康状态。
)

// ErrRedisUnavailable 表示 Redis 当前不可用于健康探测。
var ErrRedisUnavailable = errors.New("redis unavailable")

// RedisPinger 定义 Redis 健康探测所需的最小能力。
type RedisPinger interface {
	Ping(ctx context.Context) error
}

// RedisHealth 记录可选 Redis 依赖最近一次 Ping 结果。
type RedisHealth struct {
	pinger  RedisPinger
	enabled bool

	available atomic.Bool
}

// NewRedisHealth 创建初始状态为不可用或已禁用的 Redis 健康跟踪器。
func NewRedisHealth(
	pinger RedisPinger,
	enabled bool,
) *RedisHealth {
	return &RedisHealth{
		pinger:  pinger,
		enabled: enabled,
	}
}

// SetPinger 在启动期接入 Redis 客户端的 Ping 能力。
func (r *RedisHealth) SetPinger(pinger RedisPinger) {
	if r != nil {
		r.pinger = pinger
	}
}

// Enabled 返回 Redis 是否已经配置并启用。
func (r *RedisHealth) Enabled() bool {
	return r != nil && r.enabled
}

// Available 返回最近一次成功探测到的 Redis 状态。
func (r *RedisHealth) Available() bool {
	return r != nil && r.enabled && r.available.Load()
}

// Status 返回健康接口使用的 Redis 状态值。
func (r *RedisHealth) Status() string {
	if r == nil || !r.enabled {
		return "disabled"
	}
	if r.Available() {
		return "available"
	}
	return "unavailable"
}

// MarkAvailable 记录任一成功 Redis 操作证明依赖当前可达。
func (r *RedisHealth) MarkAvailable() {
	if r != nil && r.enabled {
		r.available.Store(true)
	}
}

// MarkUnavailable 记录缓存 Redis 操作失败；后续探测或成功操作可以恢复状态。
func (r *RedisHealth) MarkUnavailable() {
	if r != nil && r.enabled {
		r.available.Store(false)
	}
}

// CheckHealth 探测 Redis 并原子更新可用状态；未启用时不执行探测。
func (r *RedisHealth) CheckHealth(ctx context.Context) error {
	if r == nil || !r.enabled {
		return nil
	}
	if ctx == nil || r.pinger == nil {
		r.MarkUnavailable()
		return ErrRedisUnavailable
	}
	if err := r.pinger.Ping(ctx); err != nil {
		r.MarkUnavailable()
		return ErrRedisUnavailable
	}
	r.MarkAvailable()
	return nil
}

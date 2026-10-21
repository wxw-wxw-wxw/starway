package database

import (
	"context"     // 传递数据库健康探测的取消信号和超时。
	"errors"      // 定义数据库不可用的稳定错误。
	"sync/atomic" // 并发安全地保存最近一次数据库健康状态。
)

var ErrDatabaseUnavailable = errors.New("database unavailable")

// DatabasePinger 定义数据库连接池的最小健康探测能力。
type DatabasePinger interface {
	Ping(ctx context.Context) error
}

// HealthTrackedDatabase 记录数据库最近一次 Ping 结果，不拥有连接池关闭权。
type HealthTrackedDatabase struct {
	pinger DatabasePinger

	available atomic.Bool
}

// NewHealthTrackedDatabase 创建初始状态为不可用的数据库健康跟踪器。
func NewHealthTrackedDatabase(
	pinger DatabasePinger,
) *HealthTrackedDatabase {
	return &HealthTrackedDatabase{pinger: pinger}
}

// Available 返回最近一次成功探测到的数据库状态。
func (d *HealthTrackedDatabase) Available() bool {
	return d != nil && d.available.Load()
}

// Status 返回健康接口使用的数据库状态值。
func (d *HealthTrackedDatabase) Status() string {
	if d.Available() {
		return "available"
	}
	return "unavailable"
}

// CheckHealth 探测数据库并原子更新可用状态。
func (d *HealthTrackedDatabase) CheckHealth(ctx context.Context) error {
	if d == nil || d.pinger == nil {
		return ErrDatabaseUnavailable
	}
	if ctx == nil {
		d.available.Store(false)
		return ErrDatabaseUnavailable
	}

	if err := d.pinger.Ping(ctx); err != nil {
		d.available.Store(false)
		return ErrDatabaseUnavailable
	}

	d.available.Store(true)
	return nil
}

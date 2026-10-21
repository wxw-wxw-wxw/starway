package agentruntime

import (
	"context"     // 传递 Runtime 健康探测的截止时间。
	"sync"        // 保护同一代健康探测的快照发布。
	"sync/atomic" // 并发安全地保存 Runtime 最近一次健康状态。
	"time"
)

// DualPathReadiness 是一次原子发布的 Python 双路径健康事实。
type DualPathReadiness struct {
	Status          string
	AssemblyVersion string
	CheckedAt       time.Time
	ObservedAt      time.Time
	Generation      uint64
}

// HealthTrackedClient 在不阻断 Go 启动的情况下跟踪 Python Runtime 状态。
type HealthTrackedClient struct {
	client *Client

	available       atomic.Bool
	probeSequence   atomic.Uint64
	readiness       atomic.Pointer[DualPathReadiness]
	publishMu       sync.Mutex
	latestPublished uint64
}

// NewHealthTrackedClient 创建初始状态为不可用的 Runtime 健康跟踪客户端。
func NewHealthTrackedClient(client *Client) *HealthTrackedClient {
	return &HealthTrackedClient{client: client}
}

// Available 返回最近一次成功健康探测的结果。
func (c *HealthTrackedClient) Available() bool {
	return c != nil && c.available.Load()
}

// Status 返回健康接口使用的 Runtime 状态值。
func (c *HealthTrackedClient) Status() string {
	if c == nil || c.client == nil {
		return "disabled"
	}
	if c.Available() {
		return "available"
	}
	return "unavailable"
}

// CheckHealth 探测 Runtime，并原子更新可用状态。
func (c *HealthTrackedClient) CheckHealth(ctx context.Context) error {
	if c == nil || c.client == nil {
		return ErrRuntimeDisabled
	}

	sequence := c.probeSequence.Add(1)
	readiness, err := c.client.CheckHealthSnapshot(ctx)
	c.publishMu.Lock()
	if sequence >= c.latestPublished {
		c.latestPublished = sequence
		if readiness == nil {
			c.readiness.Store(nil)
		} else {
			copy := *readiness
			copy.Generation = sequence
			// Keep Go's monotonic clock reading for elapsed-time freshness checks.
			// CheckedAt remains the separate serialized wall-clock fact.
			copy.ObservedAt = time.Now()
			c.readiness.Store(&copy)
		}
		c.available.Store(err == nil)
	}
	c.publishMu.Unlock()
	return err
}

// DualPathReadiness 返回同一次探测的就绪、版本和时间快照；过期或非法快照不可用。
func (c *HealthTrackedClient) DualPathReadiness(now time.Time, maxAge time.Duration) (DualPathReadiness, bool) {
	if c == nil || maxAge <= 0 {
		return DualPathReadiness{}, false
	}
	value := c.readiness.Load()
	if value == nil || value.Status != "available" || value.AssemblyVersion == "" || value.CheckedAt.IsZero() {
		return DualPathReadiness{}, false
	}
	age := now.Sub(value.ObservedAt)
	if age < 0 || age > maxAge {
		return DualPathReadiness{}, false
	}
	return *value, true
}

// Stream 将运行请求转发给底层 Runtime 客户端。
func (c *HealthTrackedClient) Stream(
	ctx context.Context,
	request AgentRuntimeRequest,
	onEvent func(AgentRuntimeEvent) error,
) error {
	if c == nil || c.client == nil {
		return ErrRuntimeDisabled
	}
	return c.client.Stream(ctx, request, onEvent)
}

// Close 释放底层 Runtime 客户端的空闲连接。
func (c *HealthTrackedClient) Close() {
	if c == nil || c.client == nil {
		return
	}
	c.client.Close()
}

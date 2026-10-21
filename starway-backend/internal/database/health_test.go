package database

import (
	"context" // 构造数据库健康探测上下文。
	"errors"  // 判断稳定的数据库不可用错误。
	"sync"    // 并发执行健康状态读写测试。
	"testing" // 编写数据库健康跟踪器测试。
)

func TestHealthTrackedDatabase_Transitions(t *testing.T) {
	pinger := &databasePingerFake{err: ErrDatabaseUnavailable}
	tracked := NewHealthTrackedDatabase(pinger)

	if tracked.Available() || tracked.Status() != "unavailable" {
		t.Fatal("首次探测前数据库应为不可用")
	}
	if err := tracked.CheckHealth(context.Background()); !errors.Is(err, ErrDatabaseUnavailable) || tracked.Available() {
		t.Fatal("数据库探测失败后状态不正确")
	}

	pinger.err = nil
	if err := tracked.CheckHealth(context.Background()); err != nil || !tracked.Available() || tracked.Status() != "available" {
		t.Fatal("数据库恢复后状态不正确")
	}
	if pinger.calls != 2 {
		t.Fatalf("数据库 Ping 次数不正确：%d", pinger.calls)
	}
}

func TestHealthTrackedDatabase_InvalidInputs(t *testing.T) {
	tracked := NewHealthTrackedDatabase(nil)
	if !errors.Is(tracked.CheckHealth(context.Background()), ErrDatabaseUnavailable) {
		t.Fatal("缺少数据库探测器时错误不正确")
	}

	pinger := &databasePingerFake{}
	tracked = NewHealthTrackedDatabase(pinger)
	if !errors.Is(tracked.CheckHealth(nil), ErrDatabaseUnavailable) || tracked.Available() {
		t.Fatal("空上下文不应使数据库变为可用")
	}
}

func TestHealthTrackedDatabase_ConcurrentAccess(t *testing.T) {
	pinger := &databasePingerFake{}
	tracked := NewHealthTrackedDatabase(pinger)

	var waitGroup sync.WaitGroup
	for index := 0; index < 32; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			_ = tracked.CheckHealth(context.Background())
			_ = tracked.Available()
			_ = tracked.Status()
		}()
	}
	waitGroup.Wait()

	if !tracked.Available() {
		t.Fatal("并发健康探测成功后应为可用")
	}
}

type databasePingerFake struct {
	mu sync.Mutex

	err   error
	calls int
}

func (f *databasePingerFake) Ping(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.err
}

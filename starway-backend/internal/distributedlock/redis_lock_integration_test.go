package distributedlock

import (
	"context" // 限定每一步 Redis 操作的时长。
	"errors"  // 断言稳定错误。
	"os"      // 读取独立的测试 Redis 连接地址。
	"strconv" // 生成唯一的测试命名空间。
	"strings" // 守卫清理列表不越出测试命名空间。
	"sync"    // 保护共用的健康状态记录器。
	"testing" // 编写可选择运行的真实 Redis 集成测试。
	"time"    // 设置超时、短租期与有界轮询节奏。

	"github.com/redis/go-redis/v9" // 创建两个独立客户端并回收测试键。
)

// integrationLockStatus 是并发安全的健康状态记录器。
//
// 故障与恢复用例必须复用同一个实例：只有同一个记录器先被标成不可用、再被标回可用，
// 才能证明状态翻转确实可以恢复，而不是两个互不相干的对象各自出现了一次。
type integrationLockStatus struct {
	mutex sync.Mutex

	available   int
	unavailable int
}

// MarkAvailable 记录一次可用标记。
func (s *integrationLockStatus) MarkAvailable() {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.available++
}

// MarkUnavailable 记录一次不可用标记。
func (s *integrationLockStatus) MarkUnavailable() {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.unavailable++
}

// snapshot 返回当前的可用与不可用标记次数。
func (s *integrationLockStatus) snapshot() (available int, unavailable int) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.available, s.unavailable
}

// TestRedisLeaseLock_Integration 用两个独立客户端模拟两个 Go 实例。
//
// 只从 TEST_REDIS_URL 读取地址，只使用带唯一后缀的测试命名空间，只删除本测试
// 记录过的精确键，清理前逐键校验前缀；不执行 FLUSHDB、KEYS 或 SCAN，也不触碰
// G7 上下文缓存与 G8 限流、鉴权键。锁值只在长度层面断言，任何错误与输出都不打印它。
func TestRedisLeaseLock_Integration(
	t *testing.T,
) {

	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 集成测试")
	}

	options, err := redis.ParseURL(
		redisURL,
	)
	if err != nil {
		t.Fatal("解析 TEST_REDIS_URL 失败，请检查是否为有效 Redis URL")
	}

	options.DialTimeout = 2 * time.Second
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second

	clientA := redis.NewClient(options)
	clientB := redis.NewClient(options)

	t.Cleanup(func() {
		_ = clientA.Close()
		_ = clientB.Close()
	})

	namespace := "starway:g8:test:locks:v1:" + strconv.FormatInt(time.Now().UnixNano(), 10)

	if namespace == DefaultNamespace {
		t.Fatal("集成测试不得使用生产默认命名空间")
	}

	// 只记录本测试确实创建过的键；清理时先校验前缀再按精确键删除。
	knownKeys := make(map[string]struct{})
	var knownMutex sync.Mutex

	recordKey := func(key string) {

		knownMutex.Lock()
		defer knownMutex.Unlock()

		knownKeys[key] = struct{}{}
	}

	t.Cleanup(func() {

		keys := make([]string, 0, len(knownKeys))

		for key := range knownKeys {

			if !strings.HasPrefix(key, namespace+":") {
				t.Errorf("拒绝删除测试命名空间之外的键：%s", key)

				continue
			}

			keys = append(
				keys,
				key,
			)
		}

		if len(keys) == 0 {
			return
		}

		cleanupContext, cleanupCancel := context.WithTimeout(
			context.Background(),
			3*time.Second,
		)
		defer cleanupCancel()

		if err := clientA.Del(
			cleanupContext,
			keys...,
		).Err(); err != nil {

			t.Errorf("清理测试键失败：%v", err)
		}
	})

	ctx, cancel := context.WithTimeout(
		context.Background(),
		60*time.Second,
	)
	defer cancel()

	for name, client := range map[string]*redis.Client{
		"A": clientA,
		"B": clientB,
	} {

		if err := client.Ping(ctx).Err(); err != nil {
			t.Fatalf("客户端 %s 连接 TEST_REDIS_URL 指向的 Redis 失败：%v", name, err)
		}
	}

	// 两个锁组件共用同一个健康状态记录器：故障、恢复与正常操作都落在它上面。
	status := &integrationLockStatus{}

	lockA, err := NewRedisLeaseLock(clientA, namespace, status)
	if err != nil {
		t.Fatal(err)
	}

	lockB, err := NewRedisLeaseLock(clientB, namespace, status)
	if err != nil {
		t.Fatal(err)
	}

	testRedisLeaseLockSingleHolder(t, ctx, clientA, clientB, namespace, lockA, lockB, recordKey)

	testRedisLeaseLockExpiryTakeover(t, ctx, clientA, clientB, namespace, lockA, lockB, recordKey)

	testRedisLeaseLockIndependentResources(t, ctx, clientB, namespace, lockA, lockB, recordKey)

	testRedisLeaseLockFailureAndRecovery(t, ctx, clientA, clientB, namespace, lockB, status, options, recordKey)
}

// testRedisLeaseLockSingleHolder 覆盖 13.1：同一资源同一时刻只有一个持有者。
func testRedisLeaseLockSingleHolder(
	t *testing.T,
	ctx context.Context,
	clientA *redis.Client,
	clientB *redis.Client,
	namespace string,
	lockA *RedisLeaseLock,
	lockB *RedisLeaseLock,
	recordKey func(string),
) {

	t.Run("单一持有者", func(t *testing.T) {

		resource := "orphan-cleanup:single-holder"
		key := testLockFullKey(namespace, resource)

		recordKey(key)

		resultA, err := lockA.TryAcquire(ctx, resource, 20*time.Second)
		if err != nil {
			t.Fatalf("A 第一次获取失败：%v", err)
		}

		if !resultA.Acquired || resultA.Lease == nil {
			t.Fatalf("A 第一次获取必须成功：%+v", resultA)
		}

		// 锁键有正的剩余生存时间，且 Redis 中的值非空；这里只断言长度，不打印值。
		pttl, err := clientA.PTTL(ctx, key).Result()
		if err != nil {
			t.Fatalf("读取锁键剩余生存时间失败：%v", err)
		}

		if pttl <= 0 {
			t.Fatalf("锁键必须有正的剩余生存时间，实际：%v", pttl)
		}

		stored, err := clientA.Get(ctx, key).Result()
		if err != nil {
			t.Fatalf("读取锁值失败：%v", err)
		}

		if stored == "" {
			t.Fatal("锁值不得为空")
		}

		if len(stored) != testLockOwnerLength {
			t.Fatalf("锁值必须是 %d 字符持有者标识，实际长度 %d", testLockOwnerLength, len(stored))
		}

		// B 同资源获取失败，但不是错误。
		resultB, err := lockB.TryAcquire(ctx, resource, 20*time.Second)
		if err != nil {
			t.Fatalf("B 竞争失败不得返回错误：%v", err)
		}

		if resultB.Acquired || resultB.Lease != nil {
			t.Fatalf("B 竞争失败不得拿到租约：%+v", resultB)
		}

		extended, err := resultA.Lease.Renew(ctx, 20*time.Second)
		if err != nil {
			t.Fatalf("A 续租失败：%v", err)
		}

		if !extended {
			t.Fatal("A 必须仍持有锁并续租成功")
		}

		released, err := resultA.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("A 释放失败：%v", err)
		}

		if !released {
			t.Fatal("A 必须释放成功")
		}

		exists, err := clientB.Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("确认锁键删除失败：%v", err)
		}

		if exists != 0 {
			t.Fatal("A 释放后锁键必须真正从 Redis 删除")
		}

		// B 随后获取成功。
		resultBAgain, err := lockB.TryAcquire(ctx, resource, 20*time.Second)
		if err != nil {
			t.Fatalf("A 释放后 B 获取失败：%v", err)
		}

		if !resultBAgain.Acquired || resultBAgain.Lease == nil {
			t.Fatalf("A 释放后 B 必须获取成功：%+v", resultBAgain)
		}

		releasedAgain, err := resultBAgain.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("B 释放失败：%v", err)
		}

		if !releasedAgain {
			t.Fatal("B 必须释放成功")
		}

		if _, err := clientA.Exists(ctx, key).Result(); err != nil {
			t.Fatalf("确认收尾删除失败：%v", err)
		}
	})
}

// testRedisLeaseLockExpiryTakeover 覆盖 13.2：短租期自然过期后被接管，
// 而旧持有者既不能续租，也不能删除新持有者的锁。
func testRedisLeaseLockExpiryTakeover(
	t *testing.T,
	ctx context.Context,
	clientA *redis.Client,
	clientB *redis.Client,
	namespace string,
	lockA *RedisLeaseLock,
	lockB *RedisLeaseLock,
	recordKey func(string),
) {

	t.Run("过期接管与旧持有者保护", func(t *testing.T) {

		resource := "orphan-cleanup:expiry-takeover"
		key := testLockFullKey(namespace, resource)

		recordKey(key)

		resultA, err := lockA.TryAcquire(ctx, resource, 1500*time.Millisecond)
		if err != nil {
			t.Fatalf("A 用短租期获取失败：%v", err)
		}

		if !resultA.Acquired || resultA.Lease == nil {
			t.Fatalf("A 用短租期必须获取成功：%+v", resultA)
		}

		// 有界等待 Redis 报告键自然过期：只读 PTTL，绝不由测试删除 A 的锁。
		// 轮询只存在于集成测试，生产组件不轮询。
		deadline := time.Now().Add(15 * time.Second)

		for {

			pttl, err := clientA.PTTL(ctx, key).Result()
			if err != nil {
				t.Fatalf("读取锁键剩余生存时间失败：%v", err)
			}

			if pttl == -2 {
				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("等待锁自然过期超时，最后一次剩余生存时间：%v", pttl)
			}

			time.Sleep(50 * time.Millisecond)
		}

		exists, err := clientA.Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("确认锁键过期失败：%v", err)
		}

		if exists != 0 {
			t.Fatal("等待结束后锁键必须已自然过期")
		}

		// B 接管。
		resultB, err := lockB.TryAcquire(ctx, resource, 20*time.Second)
		if err != nil {
			t.Fatalf("B 接管失败：%v", err)
		}

		if !resultB.Acquired || resultB.Lease == nil {
			t.Fatalf("B 必须接管成功：%+v", resultB)
		}

		// A 的旧租约既不能续租，也不能删除 B 的新锁。
		extended, err := resultA.Lease.Renew(ctx, 20*time.Second)
		if err != nil {
			t.Fatalf("旧租约续租不得返回错误：%v", err)
		}

		if extended {
			t.Fatal("过期租约不得续租成功")
		}

		released, err := resultA.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("旧租约释放不得返回错误：%v", err)
		}

		if released {
			t.Fatal("旧租约不得删除新持有者的锁")
		}

		exists, err = clientA.Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("确认新锁仍存在失败：%v", err)
		}

		if exists != 1 {
			t.Fatal("旧持有者操作后新锁必须仍然存在")
		}

		stored, err := clientA.Get(ctx, key).Result()
		if err != nil {
			t.Fatalf("读取新锁值失败：%v", err)
		}

		if len(stored) != testLockOwnerLength {
			t.Fatalf("新锁值必须是 %d 字符持有者标识，实际长度 %d", testLockOwnerLength, len(stored))
		}

		// B 的续租与释放仍然成功。
		extended, err = resultB.Lease.Renew(ctx, 20*time.Second)
		if err != nil {
			t.Fatalf("B 续租失败：%v", err)
		}

		if !extended {
			t.Fatal("新持有者必须仍能续租")
		}

		released, err = resultB.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("B 释放失败：%v", err)
		}

		if !released {
			t.Fatal("新持有者必须仍能释放自己的锁")
		}

		exists, err = clientB.Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("确认收尾删除失败：%v", err)
		}

		if exists != 0 {
			t.Fatal("B 释放后锁键必须真正删除")
		}
	})
}

// testRedisLeaseLockIndependentResources 覆盖 13.3：不同资源互不阻塞。
func testRedisLeaseLockIndependentResources(
	t *testing.T,
	ctx context.Context,
	clientB *redis.Client,
	namespace string,
	lockA *RedisLeaseLock,
	lockB *RedisLeaseLock,
	recordKey func(string),
) {

	t.Run("不同资源互不阻塞", func(t *testing.T) {

		resourceA := "orphan-cleanup:independent-a"
		resourceB := "orphan-cleanup:independent-b"

		keyA := testLockFullKey(namespace, resourceA)
		keyB := testLockFullKey(namespace, resourceB)

		recordKey(keyA)
		recordKey(keyB)

		resultA, err := lockA.TryAcquire(ctx, resourceA, 20*time.Second)
		if err != nil {
			t.Fatalf("A 获取 resource-1 失败：%v", err)
		}

		resultB, err := lockB.TryAcquire(ctx, resourceB, 20*time.Second)
		if err != nil {
			t.Fatalf("B 获取 resource-2 失败：%v", err)
		}

		if !resultA.Acquired || resultA.Lease == nil {
			t.Fatalf("A 必须获取成功：%+v", resultA)
		}

		if !resultB.Acquired || resultB.Lease == nil {
			t.Fatalf("B 必须获取成功：%+v", resultB)
		}

		// 释放任一资源不影响另一资源。
		released, err := resultA.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("A 释放失败：%v", err)
		}

		if !released {
			t.Fatal("A 必须释放成功")
		}

		exists, err := clientB.Exists(ctx, keyA).Result()
		if err != nil {
			t.Fatalf("确认 resource-1 删除失败：%v", err)
		}

		if exists != 0 {
			t.Fatal("resource-1 必须已被释放")
		}

		exists, err = clientB.Exists(ctx, keyB).Result()
		if err != nil {
			t.Fatalf("确认 resource-2 仍存在失败：%v", err)
		}

		if exists != 1 {
			t.Fatal("释放 resource-1 不得影响 resource-2")
		}

		extended, err := resultB.Lease.Renew(ctx, 20*time.Second)
		if err != nil {
			t.Fatalf("B 续租失败：%v", err)
		}

		if !extended {
			t.Fatal("resource-2 的持有者必须仍能续租")
		}

		released, err = resultB.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("B 释放失败：%v", err)
		}

		if !released {
			t.Fatal("B 必须释放成功")
		}
	})
}

// testRedisLeaseLockFailureAndRecovery 覆盖 13.4：Redis 故障时绝不返回租约，
// 且同一个健康状态记录器先变为不可用、再随健康客户端的成功操作恢复为可用。
func testRedisLeaseLockFailureAndRecovery(
	t *testing.T,
	ctx context.Context,
	clientA *redis.Client,
	clientB *redis.Client,
	namespace string,
	lockB *RedisLeaseLock,
	status *integrationLockStatus,
	options *redis.Options,
	recordKey func(string),
) {

	t.Run("故障与恢复", func(t *testing.T) {

		resource := "orphan-cleanup:failure-recovery"
		key := testLockFullKey(namespace, resource)

		recordKey(key)

		// 专门制造一个故障客户端：关闭之后它的所有命令都会失败。
		brokenClient := redis.NewClient(options)
		brokenLock, err := NewRedisLeaseLock(brokenClient, namespace, status)
		if err != nil {
			t.Fatal(err)
		}

		if err := brokenClient.Close(); err != nil {
			t.Fatalf("关闭测试客户端失败：%v", err)
		}

		availableBefore, unavailableBefore := status.snapshot()

		result, err := brokenLock.TryAcquire(ctx, resource, DefaultLeaseTTL)
		if !errors.Is(err, ErrLockUnavailable) {
			t.Fatalf("Redis 故障必须返回稳定错误，实际：%v", err)
		}

		if result.Acquired || result.Lease != nil {
			t.Fatalf("Redis 故障绝不能返回租约：%+v", result)
		}

		availableAfterFailure, unavailableAfterFailure := status.snapshot()

		if unavailableAfterFailure != unavailableBefore+1 {
			t.Fatalf(
				"故障必须由同一个记录器标记一次不可用：before=%d after=%d",
				unavailableBefore,
				unavailableAfterFailure,
			)
		}

		if availableAfterFailure != availableBefore {
			t.Fatalf("故障不得同时标记可用：before=%d after=%d", availableBefore, availableAfterFailure)
		}

		// 故障期间不得创建任何本地替代锁：Redis 中不应存在该键。
		exists, err := clientA.Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("确认故障期间没有创建锁失败：%v", err)
		}

		if exists != 0 {
			t.Fatal("故障期间不得在 Redis 里留下锁")
		}

		// 用仍然健康的独立客户端继续操作：同一个记录器必须翻回可用。
		resultHealthy, err := lockB.TryAcquire(ctx, resource, 20*time.Second)
		if err != nil {
			t.Fatalf("健康客户端必须恢复可用：%v", err)
		}

		if !resultHealthy.Acquired || resultHealthy.Lease == nil {
			t.Fatalf("健康客户端必须获取成功：%+v", resultHealthy)
		}

		availableAfterRecovery, unavailableAfterRecovery := status.snapshot()

		if availableAfterRecovery != availableAfterFailure+1 {
			t.Fatalf(
				"同一个记录器必须恢复一次可用：before=%d after=%d",
				availableAfterFailure,
				availableAfterRecovery,
			)
		}

		if unavailableAfterRecovery != unavailableAfterFailure {
			t.Fatalf("恢复过程不得新增不可用标记：%d", unavailableAfterRecovery)
		}

		// 恢复后的租约是真实存在于 Redis 的锁，而不是本地替代锁。
		pttl, err := clientB.PTTL(ctx, key).Result()
		if err != nil {
			t.Fatalf("读取恢复后锁键剩余生存时间失败：%v", err)
		}

		if pttl <= 0 {
			t.Fatalf("恢复后的锁键必须有正的剩余生存时间，实际：%v", pttl)
		}

		released, err := resultHealthy.Lease.Release(ctx)
		if err != nil {
			t.Fatalf("恢复后释放失败：%v", err)
		}

		if !released {
			t.Fatal("恢复后必须释放成功")
		}
	})
}

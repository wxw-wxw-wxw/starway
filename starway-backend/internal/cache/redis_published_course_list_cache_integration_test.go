package cache

import (
	"context" // 限定集成测试与清理操作的执行时长。
	"errors"  // 断言关闭客户端后的稳定不可用错误。
	"os"      // 读取独立的测试 Redis 连接地址。
	"strconv" // 生成互不冲突的测试命名空间。
	"strings" // 守卫清理列表不越出测试命名空间。
	"sync"    // 并发首次读取需要同时释放两个客户端。
	"testing" // 编写可选择运行的真实 Redis 集成测试。
	"time"    // 设置 Redis 超时并核对分页键 TTL。

	"github.com/redis/go-redis/v9" // 创建真实客户端并读取键的过期时间。
)

// TestRedisPublishedCourseListCache_Integration 在真实 Redis 上验证跨实例语义。
//
// 本用例只使用随机测试命名空间，并只删除自己记录过的精确键：
// 不执行 FLUSHDB、不枚举通配键，也不触碰 G7 上下文缓存与 G8 限流键。
func TestRedisPublishedCourseListCache_Integration(t *testing.T) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 集成测试")
	}

	options, err := redis.ParseURL(redisURL)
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

	// 只记录本测试确实创建过的键；清理时按精确键删除。
	knownKeys := make(map[string]struct{})
	t.Cleanup(func() {
		cleanupContext, cleanupCancel := context.WithTimeout(
			context.Background(),
			3*time.Second,
		)
		defer cleanupCancel()

		keys := make([]string, 0, len(knownKeys))
		for key := range knownKeys {
			keys = append(keys, key)
		}
		if len(keys) == 0 {
			return
		}
		_ = clientA.Del(cleanupContext, keys...).Err()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for name, client := range map[string]*redis.Client{"A": clientA, "B": clientB} {
		if err := client.Ping(ctx).Err(); err != nil {
			t.Fatalf("客户端 %s 连接 TEST_REDIS_URL 指向的 Redis 失败：%v", name, err)
		}
	}

	// 场景 1：两个独立客户端使用同一随机测试命名空间。
	namespace := "starway:g8:test:courses:published:v1:" +
		strconv.FormatInt(time.Now().UnixNano(), 10)
	if namespace == DefaultPublishedCourseListCacheNamespace {
		t.Fatal("集成测试不得使用生产默认命名空间")
	}

	statusA := &publishedCourseListStatusFake{}
	statusB := &publishedCourseListStatusFake{}
	cacheA, err := NewRedisPublishedCourseListCache(clientA, namespace, statusA)
	if err != nil {
		t.Fatalf("构造客户端 A 缓存失败：%v", err)
	}
	cacheB, err := NewRedisPublishedCourseListCache(clientB, namespace, statusB)
	if err != nil {
		t.Fatalf("构造客户端 B 缓存失败：%v", err)
	}

	generationKey := publishedCourseListGenerationKey(namespace)
	knownKeys[generationKey] = struct{}{}

	recordPage := func(generation string, page PublishedCourseListPage) string {
		key := publishedCourseListPageKey(namespace, generation, page)
		knownKeys[key] = struct{}{}
		return key
	}

	page1 := PublishedCourseListPage{Limit: 20, Offset: 0}
	pageEmpty := PublishedCourseListPage{Limit: 20, Offset: 20}
	pageOtherLimit := PublishedCourseListPage{Limit: 50, Offset: 0}
	courses := publishedCourseListTestCourses()

	// 场景 2：并发首次 Lookup 后两个客户端必须看到同一代号。
	type lookupOutcome struct {
		lookup PublishedCourseListLookup

		err error
	}
	outcomes := make([]lookupOutcome, 2)
	start := make(chan struct{})
	var waitGroup sync.WaitGroup
	for index, cache := range []*RedisPublishedCourseListCache{cacheA, cacheB} {
		waitGroup.Add(1)
		go func(index int, cache *RedisPublishedCourseListCache) {
			defer waitGroup.Done()
			<-start
			lookup, lookupErr := cache.Lookup(ctx, page1)
			outcomes[index] = lookupOutcome{lookup: lookup, err: lookupErr}
		}(index, cache)
	}
	close(start)
	waitGroup.Wait()

	for index, outcome := range outcomes {
		if outcome.err != nil {
			t.Fatalf("并发首次读取 %d 失败：%v", index, outcome.err)
		}
		if outcome.lookup.Hit {
			t.Fatalf("并发首次读取 %d 不应命中：%+v", index, outcome.lookup)
		}
	}
	generation := outcomes[0].lookup.Generation
	if validatePublishedCourseListGeneration(generation) != nil {
		t.Fatalf("首次读取应返回合法代号：%q", generation)
	}
	if outcomes[1].lookup.Generation != generation {
		t.Fatalf(
			"两个客户端必须看到同一代号：%q / %q",
			outcomes[1].lookup.Generation,
			generation,
		)
	}
	recordPage(generation, page1)

	// 场景 3：客户端 A 写入，客户端 B 能命中同一页。
	if err := cacheA.Store(ctx, page1, generation, courses); err != nil {
		t.Fatalf("客户端 A 写入失败：%v", err)
	}
	hitB, err := cacheB.Lookup(ctx, page1)
	if err != nil || !hitB.Hit {
		t.Fatalf("客户端 B 应命中客户端 A 写入的页面：hit=%t err=%v", hitB.Hit, err)
	}
	if hitB.Generation != generation {
		t.Fatalf("客户端 B 读到的代号不一致：%q", hitB.Generation)
	}
	requirePublishedCourseListCourses(t, hitB.Courses, courses)

	// 场景 6：分页键的 TTL 必须落在默认 30 秒附近，且不会被写成永久键。
	timeToLive, err := clientA.PTTL(ctx, publishedCourseListPageKey(
		namespace,
		generation,
		page1,
	)).Result()
	if err != nil {
		t.Fatalf("读取分页键 PTTL 失败：%v", err)
	}
	if timeToLive <= 0 || timeToLive > DefaultPublishedCourseListCacheTTL {
		t.Fatalf("分页键 TTL 必须大于 0 且不超过 30 秒：%s", timeToLive)
	}
	if timeToLive <= DefaultPublishedCourseListCacheTTL/2 {
		t.Fatalf("分页键 TTL 明显短于默认值：%s", timeToLive)
	}

	// 场景 7：代号键不过期，避免旧页残留在无人协调的键空间里。
	generationTimeToLive, err := clientA.PTTL(ctx, generationKey).Result()
	if err != nil {
		t.Fatalf("读取代号键 PTTL 失败：%v", err)
	}
	if generationTimeToLive != -1 {
		t.Fatalf("代号键必须永不过期，PTTL 应为 -1：%s", generationTimeToLive)
	}

	// 场景 4：空页同样可命中，且与未命中不同。
	if err := cacheA.Store(ctx, pageEmpty, generation, nil); err != nil {
		t.Fatalf("写入空页失败：%v", err)
	}
	recordPage(generation, pageEmpty)
	emptyLookup, err := cacheB.Lookup(ctx, pageEmpty)
	if err != nil || !emptyLookup.Hit {
		t.Fatalf("空页必须可命中：hit=%t err=%v", emptyLookup.Hit, err)
	}
	if emptyLookup.Courses == nil || len(emptyLookup.Courses) != 0 {
		t.Fatalf("空页应是长度 0 的非 nil 列表：%#v", emptyLookup.Courses)
	}

	// 场景 5：不同 limit/offset 相互隔离。
	isolated, err := cacheB.Lookup(ctx, pageOtherLimit)
	if err != nil || isolated.Hit {
		t.Fatalf("分页 %+v 不应命中已有页面：hit=%t err=%v", pageOtherLimit, isolated.Hit, err)
	}
	stillHit, err := cacheB.Lookup(ctx, page1)
	if err != nil || !stillHit.Hit {
		t.Fatalf("其他分页读取不应影响第一页：hit=%t err=%v", stillHit.Hit, err)
	}

	// 场景 8：B 失效后 A 读到新代号，且旧页不再命中。
	if err := cacheB.Invalidate(ctx); err != nil {
		t.Fatalf("客户端 B 失效失败：%v", err)
	}
	invalidateTimeToLive, err := clientA.PTTL(ctx, generationKey).Result()
	if err != nil {
		t.Fatalf("失效后读取代号键 PTTL 失败：%v", err)
	}
	if invalidateTimeToLive != -1 {
		t.Fatalf("失效写回的代号键仍须永不过期：%s", invalidateTimeToLive)
	}

	afterInvalidate, err := cacheA.Lookup(ctx, page1)
	if err != nil {
		t.Fatalf("失效后读取失败：%v", err)
	}
	if afterInvalidate.Hit {
		t.Fatal("失效后不得命中旧代页面")
	}
	if afterInvalidate.Generation == generation {
		t.Fatalf("失效后代号必须切换：%q", afterInvalidate.Generation)
	}
	newGeneration := afterInvalidate.Generation

	// 场景 9：旧页键仍在 Redis 中，证明失效没有枚举删除。
	oldPageExists, err := clientA.Exists(
		ctx,
		publishedCourseListPageKey(namespace, generation, page1),
	).Result()
	if err != nil {
		t.Fatalf("检查旧页键失败：%v", err)
	}
	if oldPageExists != 1 {
		t.Fatal("失效不得删除旧页键，应等待 TTL 自然回收")
	}

	// 场景 10：旧代晚到的 Store 只能写回旧代键，不能污染新一代。
	staleCourses := courses[:1]
	if err := cacheA.Store(ctx, page1, generation, staleCourses); err != nil {
		t.Fatalf("旧代回填失败：%v", err)
	}
	afterStaleWrite, err := cacheA.Lookup(ctx, page1)
	if err != nil {
		t.Fatalf("旧代回填后读取失败：%v", err)
	}
	if afterStaleWrite.Hit {
		t.Fatal("旧代回填不得让新代号命中旧数据")
	}
	if afterStaleWrite.Generation != newGeneration {
		t.Fatalf("新代号不应被旧代回填改写：%q", afterStaleWrite.Generation)
	}
	newPageExists, err := clientA.Exists(
		ctx,
		publishedCourseListPageKey(namespace, newGeneration, page1),
	).Result()
	if err != nil {
		t.Fatalf("检查新代页面键失败：%v", err)
	}
	if newPageExists != 0 {
		t.Fatal("旧代回填不得在新代号下创建页面键")
	}

	// 场景 11：只删除本用例的代号键后，下次读取必须换用不同代号，
	// 不能误用仍然存在的旧页。
	if err := cacheA.Store(ctx, page1, newGeneration, courses); err != nil {
		t.Fatalf("写入新代页面失败：%v", err)
	}
	recordPage(newGeneration, page1)
	if err := clientA.Del(ctx, generationKey).Err(); err != nil {
		t.Fatalf("删除本次测试的代号键失败：%v", err)
	}
	regenerated, err := cacheA.Lookup(ctx, page1)
	if err != nil {
		t.Fatalf("代号键删除后读取失败：%v", err)
	}
	if regenerated.Generation == newGeneration || regenerated.Generation == generation {
		t.Fatalf("应生成全新的随机代号：%q", regenerated.Generation)
	}
	if regenerated.Hit {
		t.Fatal("新代号不得命中任何残留旧页")
	}

	// 场景 12：客户端关闭后返回稳定不可用，并标记健康不可用。
	clientC := redis.NewClient(options)
	t.Cleanup(func() {
		_ = clientC.Close()
	})
	statusC := &publishedCourseListStatusFake{}
	cacheC, err := NewRedisPublishedCourseListCache(clientC, namespace, statusC)
	if err != nil {
		t.Fatalf("构造客户端 C 缓存失败：%v", err)
	}
	if available, _ := statusC.snapshot(); available != 0 {
		t.Fatal("构造期不应上报健康状态")
	}
	if err := clientC.Close(); err != nil {
		t.Fatalf("关闭客户端 C 失败：%v", err)
	}

	closedLookup, err := cacheC.Lookup(ctx, page1)
	if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
		t.Fatalf("客户端关闭后应返回稳定不可用：%v", err)
	}
	if closedLookup.Generation != "" || closedLookup.Hit || closedLookup.Courses != nil {
		t.Fatalf("不可用时应是零值结果：%+v", closedLookup)
	}
	if _, unavailable := statusC.snapshot(); unavailable == 0 {
		t.Fatal("客户端关闭后应标记健康不可用")
	}

	// 清理安全守卫：清理列表不得混入测试命名空间之外的键。
	for key := range knownKeys {
		if !strings.HasPrefix(key, namespace+":") {
			t.Fatalf("清理列表混入了非本测试命名空间的键：%s", key)
		}
	}
}

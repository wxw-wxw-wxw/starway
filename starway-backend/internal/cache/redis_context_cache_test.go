package cache

import (
	"context" // 限定本地 Redis 集成测试的执行时长。
	"errors"  // 断言过期、版本变化和失效后的缓存未命中。
	"os"      // 读取独立的测试 Redis 连接地址。
	"strconv" // 为集成测试生成互不冲突的作用域标识。
	"testing" // 编写可选择运行的真实 Redis 集成测试。
	"time"    // 设置 Redis 超时和验证缓存 TTL。

	"github.com/redis/go-redis/v9" // 创建并关闭隔离的测试 Redis 客户端。
)

func TestRedisContextCache_Integration(t *testing.T) {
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
	client := redis.NewClient(options)
	t.Cleanup(func() {
		_ = client.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("连接 TEST_REDIS_URL 指向的 Redis 失败：%v", err)
	}

	status := &redisCacheStatusFake{}
	cache := NewRedisContextCache(client, status)
	if err := cache.Ping(ctx); err != nil || !status.available {
		t.Fatalf("真实 Redis 探测应更新健康状态：available=%t err=%v", status.available, err)
	}
	testSuffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	scope := ContextCacheScope{
		Kind:           ContextCacheKindMainRecent,
		UserID:         "test-user-" + testSuffix,
		ConversationID: "test-conversation-" + testSuffix,
	}
	key := ContextCacheKey{
		Scope:       scope,
		DataVersion: 12,
		Boundary:    18,
		Limit:       5,
	}
	t.Cleanup(func() {
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = cache.InvalidateScope(cleanupContext, scope)
	})

	if err := cache.Set(ctx, key, cacheTestValue{Content: "真实 Redis 缓存"}, time.Minute); err != nil {
		t.Fatalf("写入真实 Redis 缓存失败：%v", err)
	}
	var got cacheTestValue
	if err := cache.Get(ctx, key, &got); err != nil || got.Content != "真实 Redis 缓存" {
		t.Fatalf("真实 Redis 应命中匹配版本：value=%+v err=%v", got, err)
	}

	otherUserKey := key
	otherUserKey.Scope.UserID = "other-user-" + testSuffix
	if err := cache.Get(ctx, otherUserKey, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("真实 Redis 缓存不得跨用户命中，实际为：%v", err)
	}
	staleVersionKey := key
	staleVersionKey.DataVersion++
	if err := cache.Get(ctx, staleVersionKey, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("真实 Redis 中的旧数据版本应视为未命中，实际为：%v", err)
	}

	shortTTLKey := key
	shortTTLKey.DataVersion++
	if err := cache.Set(ctx, shortTTLKey, cacheTestValue{Content: "即将过期"}, 50*time.Millisecond); err != nil {
		t.Fatalf("写入短 TTL 缓存失败：%v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := cache.Get(ctx, shortTTLKey, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("TTL 到期后真实 Redis 应返回未命中，实际为：%v", err)
	}

	if err := cache.InvalidateScope(ctx, scope); err != nil {
		t.Fatalf("失效真实 Redis 作用域失败：%v", err)
	}
	if err := cache.Get(ctx, key, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("失效作用域后真实 Redis 应返回未命中，实际为：%v", err)
	}
	pinKeys := make([]ContextCacheKey, 0, 2)
	for _, pinID := range []string{"pin-a-" + testSuffix, "pin-b-" + testSuffix} {
		pinKey := ContextCacheKey{
			Scope: ContextCacheScope{
				Kind:           ContextCacheKindPin,
				UserID:         scope.UserID,
				ConversationID: scope.ConversationID,
				PinID:          pinID,
			},
			DataVersion: 1,
		}
		if err := cache.Set(ctx, pinKey, cacheTestValue{Content: pinID}, time.Minute); err != nil {
			t.Fatalf("写入隔离的 Pin 缓存失败：%v", err)
		}
		pinKeys = append(pinKeys, pinKey)
	}
	if err := cache.InvalidateScope(ctx, ContextCacheScope{
		Kind: ContextCacheKindPin, UserID: scope.UserID, ConversationID: scope.ConversationID,
	}); err != nil {
		t.Fatalf("按会话失效 Pin 缓存失败：%v", err)
	}
	for _, pinKey := range pinKeys {
		if err := cache.Get(ctx, pinKey, &got); !errors.Is(err, ErrContextCacheMiss) {
			t.Fatalf("会话级 Pin 失效应删除该会话全部 Pin 缓存：%+v err=%v", pinKey.Scope, err)
		}
	}

	for _, threadID := range []string{"side-a-" + testSuffix, "side-b-" + testSuffix} {
		sideKey := ContextCacheKey{
			Scope: ContextCacheScope{
				Kind:           ContextCacheKindSideRecent,
				UserID:         scope.UserID,
				ConversationID: scope.ConversationID,
				SideThreadID:   threadID,
			},
			DataVersion: 1,
			Boundary:    1,
			Limit:       3,
		}
		if err := cache.Set(ctx, sideKey, cacheTestValue{Content: threadID}, time.Minute); err != nil {
			t.Fatalf("写入旁路线程缓存失败：%v", err)
		}
	}
	if err := cache.InvalidateScope(ctx, ContextCacheScope{
		Kind:           ContextCacheKindSideRecent,
		UserID:         scope.UserID,
		ConversationID: scope.ConversationID,
	}); err != nil {
		t.Fatalf("会话级失效旁路线程缓存失败：%v", err)
	}
	for _, threadID := range []string{"side-a-" + testSuffix, "side-b-" + testSuffix} {
		sideKey := ContextCacheKey{
			Scope: ContextCacheScope{
				Kind:           ContextCacheKindSideRecent,
				UserID:         scope.UserID,
				ConversationID: scope.ConversationID,
				SideThreadID:   threadID,
			},
			DataVersion: 1,
			Boundary:    1,
			Limit:       3,
		}
		if err := cache.Get(ctx, sideKey, &got); !errors.Is(err, ErrContextCacheMiss) {
			t.Fatalf("会话删除失效后不应保留旁路线程 %s：%v", threadID, err)
		}
	}

	if err := client.Close(); err != nil {
		t.Fatalf("关闭测试 Redis 客户端失败：%v", err)
	}
	if err := cache.Ping(ctx); err == nil || status.available {
		t.Fatal("Redis 客户端断开后健康状态应为 unavailable")
	}
}

type redisCacheStatusFake struct {
	available bool
}

func (f *redisCacheStatusFake) MarkAvailable() {
	f.available = true
}

func (f *redisCacheStatusFake) MarkUnavailable() {
	f.available = false
}

// TestRedisSharedClientLifecycle 确认共享 Redis 客户端的构造与生命周期：缓存、
// 限流与健康探测共用同一个连接池，连接池由生产装配独占持有，而且只能被关闭一次
// ——重复关闭必须报出 redis.ErrClosed，而不是被静默吞掉。
func TestRedisSharedClientLifecycle(t *testing.T) {
	const redisURL = "redis://127.0.0.1:6379/0"

	client, err := NewRedisClientFromURL(redisURL, time.Second, time.Second)
	if err != nil {
		t.Fatalf("合法 Redis URL 应能创建共享客户端：%v", err)
	}
	if client == nil {
		t.Fatal("共享客户端不得为空")
	}
	if !client.Options().ContextTimeoutEnabled {
		t.Fatal("共享客户端的网络读写必须遵守命令上下文的截止时间")
	}

	// 缓存适配器接的是调用方持有的客户端：装配层只有这一个连接池。
	contextCache := NewRedisContextCache(client)
	if contextCache == nil {
		t.Fatal("缓存适配器应接受调用方持有的客户端")
	}

	if err := client.Close(); err != nil {
		t.Fatalf("首次关闭共享客户端应成功：%v", err)
	}
	if err := client.Close(); !errors.Is(err, redis.ErrClosed) {
		t.Fatalf("重复关闭必须报出 %v，实际为：%v", redis.ErrClosed, err)
	}
	if err := contextCache.Ping(context.Background()); err == nil {
		t.Fatal("共享客户端关闭后缓存不得报告可用")
	}

	// 旧构造函数保留并复用同一份构造逻辑：两边的非法 URL 都返回同一个配置错误，
	// 且错误文本里不出现连接串。
	_, err = NewRedisContextCacheFromURL("127.0.0.1:6379", time.Second, time.Second)
	if !errors.Is(err, ErrRedisContextCacheConfiguration) {
		t.Fatalf("旧构造函数的非法 Redis URL 应返回 %v，实际为：%v", ErrRedisContextCacheConfiguration, err)
	}
	_, err = NewRedisClientFromURL("127.0.0.1:6379", time.Second, time.Second)
	if !errors.Is(err, ErrRedisContextCacheConfiguration) {
		t.Fatalf("工厂的非法 Redis URL 应返回 %v，实际为：%v", ErrRedisContextCacheConfiguration, err)
	}

	// 旧构造函数创建的客户端由缓存自己关闭：重复关闭同样必须显式报错。
	ownedCache, err := NewRedisContextCacheFromURL(redisURL, time.Second, time.Second)
	if err != nil {
		t.Fatalf("旧构造函数应能创建缓存：%v", err)
	}
	if err := ownedCache.Close(); err != nil {
		t.Fatalf("缓存关闭自己持有的客户端应成功：%v", err)
	}
	if err := ownedCache.Close(); !errors.Is(err, redis.ErrClosed) {
		t.Fatalf("缓存重复关闭必须报出 %v，实际为：%v", redis.ErrClosed, err)
	}
}

// 任务 13 跨语言握手使用的固定夹具：两侧必须逐字符一致，避免只证明各自内部自洽。
const (
	crossLanguageUserID       = "22222222-2222-4222-8222-222222222222"
	crossLanguageConversation = "33333333-3333-4333-8333-333333333333"
	crossLanguageSideThread   = "77777777-7777-4777-8777-777777777777"

	crossLanguageMainRecentKey = "starway:g7:context:v2:main:recent:" +
		crossLanguageUserID + ":" + crossLanguageConversation +
		":before:20:limit:5:v:18"
	crossLanguageSideRecentKey = "starway:g7:context:v2:side:recent:" +
		crossLanguageUserID + ":" + crossLanguageConversation + ":" +
		crossLanguageSideThread + ":before:5:limit:3:v:4"

	crossLanguageProjection = "视觉状态：sufficient\n题目：求角 A 的度数"
)

// TestRedisContextCache_CrossLanguageHandshake 用真实 Redis 做 Go 与 Python 的
// 双向命中：Go 播种的值必须被 Python 的键与信封规则读到，Python 播种的值也必须
// 被 Go 读到。两个方向都使用冻结的字面键，因此任何一侧偷偷改动命名空间、资源段
// 或版本号都会让握手失败，而不是各自自洽地通过。
//
// 该测试按阶段运行，避免留下无人清理的测试键：
//
//	TEST_REDIS_CROSS_LANGUAGE_PHASE=seed   Go 写入 main:recent（含视觉投影）
//	TEST_REDIS_CROSS_LANGUAGE_PHASE=verify Go 读取 Python 写入的 side:recent 并清理
//
// 目标 Redis 库可能与其它进程共享，因此握手必须串行编排（seed → Python 写入并读回
// → verify），两侧各自遵守同一套归属纪律：seed 前确认两个固定键都不存在，存在即
// 停止、绝不覆盖；verify 结束时只精确 DEL 本轮明确创建的两个字面键，不使用
// InvalidateScope（那是 SCAN+UNLINK 的作用域级清理，会波及同库它方数据）。
func TestRedisContextCache_CrossLanguageHandshake(t *testing.T) {
	phase := os.Getenv("TEST_REDIS_CROSS_LANGUAGE_PHASE")
	if phase != "seed" && phase != "verify" {
		t.Skip("未设置 TEST_REDIS_CROSS_LANGUAGE_PHASE=seed|verify，跳过跨语言握手")
	}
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
	client := redis.NewClient(options)
	t.Cleanup(func() {
		_ = client.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("连接 TEST_REDIS_URL 指向的 Redis 失败：%v", err)
	}
	contextCache := NewRedisContextCache(client)

	mainKey := ContextCacheKey{
		Scope: ContextCacheScope{
			Kind:           ContextCacheKindMainRecent,
			UserID:         crossLanguageUserID,
			ConversationID: crossLanguageConversation,
		},
		DataVersion: 18,
		Boundary:    20,
		Limit:       5,
	}
	sideKey := ContextCacheKey{
		Scope: ContextCacheScope{
			Kind:           ContextCacheKindSideRecent,
			UserID:         crossLanguageUserID,
			ConversationID: crossLanguageConversation,
			SideThreadID:   crossLanguageSideThread,
		},
		DataVersion: 4,
		Boundary:    5,
		Limit:       3,
	}
	for _, expected := range []struct {
		key     ContextCacheKey
		literal string
	}{
		{mainKey, crossLanguageMainRecentKey},
		{sideKey, crossLanguageSideRecentKey},
	} {
		literal, err := expected.key.RedisKey()
		if err != nil {
			t.Fatalf("生成跨语言固定键失败：%v", err)
		}
		if literal != expected.literal {
			t.Fatalf("跨语言固定键不一致：got=%s want=%s", literal, expected.literal)
		}
	}

	switch phase {
	case "seed":
		// 归属守卫：目标库为共享库，播种前必须确认两个固定键都不存在。
		// 任一存在即停止，绝不覆盖他方数据；这也保证 verify 阶段删除的
		// 两个键都是本轮明确创建的。
		for _, literal := range []string{crossLanguageMainRecentKey, crossLanguageSideRecentKey} {
			exists, err := client.Exists(ctx, literal).Result()
			if err != nil {
				t.Fatalf("检查跨语言固定键存在性失败：%v", err)
			}
			if exists != 0 {
				t.Fatalf("跨语言固定键已存在，拒绝覆盖并停止本轮：%s", literal)
			}
		}
		seededAt := time.Date(2026, 9, 10, 4, 0, 0, 0, time.UTC)
		seeded := MainRecentContextCache{
			History: []RuntimeTurnContextCache{
				{
					UserMessage: RuntimeMessageContextCache{
						ID:             "88888888-8888-4888-8888-888888888881",
						SequenceNumber: 9,
						Role:           "user",
						Content:        "Go 播种的历史图片问题",
						Status:         "completed",
						CreatedAt:      seededAt,
					},
					AssistantMessage: RuntimeMessageContextCache{
						ID:             "99999999-9999-4999-8999-999999999991",
						SequenceNumber: 10,
						Role:           "assistant",
						Content:        "Go 播种的历史回答",
						Status:         "completed",
						CreatedAt:      seededAt,
					},
					VisionContext: &RuntimeVisionContextCache{
						Status:            RuntimeVisionStatusSufficient,
						CompactProjection: crossLanguageProjection,
					},
				},
			},
		}
		if err := contextCache.Set(ctx, mainKey, seeded, 5*time.Minute); err != nil {
			t.Fatalf("播种 Go 侧 v2 主线缓存失败：%v", err)
		}
		t.Logf("已按字面键播种：%s", crossLanguageMainRecentKey)
	case "verify":
		var got SideRecentContextCache
		if err := contextCache.Get(ctx, sideKey, &got); err != nil {
			t.Fatalf("Go 未能读取 Python 播种的 v2 旁线键：%v", err)
		}
		if len(got.History) != 1 ||
			got.History[0].TurnNumber != 3 ||
			got.History[0].QuestionContent != "Python 播种的旁线问题" ||
			got.History[0].AnswerContent != "Python 播种的旁线回答" {
			t.Fatalf("Go 解析 Python 播种的旁线值不正确：%+v", got)
		}
		// 只删除本轮明确创建的两个字面键：main 由 seed 阶段写入，side 由
		// Python 本轮写入（上方 Get 已用夹具内容证明归属）。先按内容复验
		// main 仍属于本轮夹具，再精确 DEL；不使用 InvalidateScope，避免
		// SCAN+UNLINK 波及同库它方数据。
		delKeys := []string{crossLanguageSideRecentKey}
		exists, err := client.Exists(ctx, crossLanguageMainRecentKey).Result()
		if err != nil {
			t.Fatalf("检查跨语言主键存在性失败：%v", err)
		}
		if exists != 0 {
			var mainValue MainRecentContextCache
			if err := contextCache.Get(ctx, mainKey, &mainValue); err != nil {
				t.Fatalf("读取本轮播种的主键失败，拒绝删除：%v", err)
			}
			if len(mainValue.History) != 1 || mainValue.History[0].VisionContext == nil ||
				mainValue.History[0].VisionContext.CompactProjection != crossLanguageProjection {
				t.Fatalf("主键内容不属于本轮夹具，拒绝删除：%s", crossLanguageMainRecentKey)
			}
			delKeys = append(delKeys, crossLanguageMainRecentKey)
		} else {
			t.Logf("主键已不存在（可能 TTL 到期），跳过删除：%s", crossLanguageMainRecentKey)
		}
		if err := client.Del(ctx, delKeys...).Err(); err != nil {
			t.Fatalf("精确删除本轮跨语言握手键失败：%v", err)
		}
		remaining, err := client.Exists(ctx, crossLanguageMainRecentKey, crossLanguageSideRecentKey).Result()
		if err != nil {
			t.Fatalf("清理后复验握手键失败：%v", err)
		}
		if remaining != 0 {
			t.Fatalf("握手键清理后仍存在 %d 个：%s | %s", remaining, crossLanguageMainRecentKey, crossLanguageSideRecentKey)
		}
		t.Logf("已精确删除本轮创建的两个握手键：%s | %s", crossLanguageMainRecentKey, crossLanguageSideRecentKey)
	}
}

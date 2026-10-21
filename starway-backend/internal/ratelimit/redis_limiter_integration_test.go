package ratelimit

import (
	"context" // 限定集成测试的执行时长。
	"os"      // 读取独立的测试 Redis 连接地址。
	"strconv" // 生成互不冲突的命名空间并解析状态字段。
	"testing" // 编写可选择运行的真实 Redis 集成测试。
	"time"    // 设置 Redis 超时并验证恢复边界与 TTL。

	"github.com/redis/go-redis/v9" // 创建并关闭隔离的测试 Redis 客户端。
)

// TestRedisTokenBucket_Integration 覆盖真实 Redis 下的共享额度、原子性、恢复边界、
// TTL、故障降级与恢复。
//
// 未设置 TEST_REDIS_URL 时跳过；本机 Redis 已启动时必须显式设置并跑通。全部用例
// 使用随机专属命名空间，结束时只删除本用例建立的已知键，不执行 FLUSHDB、KEYS *
// 或任何影响其他键的命令。
func TestRedisTokenBucket_Integration(t *testing.T) {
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("连接 TEST_REDIS_URL 指向的 Redis 失败：%v", err)
	}

	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	namespace := "starway:ratelimit:test:" + suffix

	var createdKeys []string

	// remember 记录本次建立的桶键，只用于结束时的定向清理。
	remember := func(keys ...string) {
		createdKeys = append(createdKeys, keys...)
	}

	t.Cleanup(func() {
		if len(createdKeys) == 0 {
			return
		}

		cleanupContext, cleanupCancel := context.WithTimeout(
			context.Background(),
			2*time.Second,
		)
		defer cleanupCancel()

		fullKeys := make([]string, 0, len(createdKeys))
		for _, key := range createdKeys {
			fullKeys = append(fullKeys, namespace+":"+key)
		}

		_ = client.Del(cleanupContext, fullKeys...).Err()
	})

	// bucketKey 生成用例专用的桶键：每个子用例带自己的标签，避免共用同一 Redis 状态。
	bucketKey := func(scope string, name string) string {
		return scope + ":" + name + ":" + suffix
	}

	t.Run("两个客户端共享同一命名空间的额度", func(t *testing.T) {
		secondClient := redis.NewClient(options)
		t.Cleanup(func() {
			_ = secondClient.Close()
		})

		firstStatus := &statusFake{}
		secondStatus := &statusFake{}

		first := mustRedisTokenBucket(t, client, firstStatus, namespace)
		second := mustRedisTokenBucket(t, secondClient, secondStatus, namespace)

		key := bucketKey("share", "login:ip")
		remember(key)

		// 容量 3、每 1 小时恢复一枚：用例期间不会自然恢复，判定结果只反映共享状态。
		bucket := testBucket(key, 3, time.Hour, 1)

		for attempt := 1; attempt <= 3; attempt++ {
			limiter := first
			if attempt%2 == 0 {
				limiter = second
			}

			decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
			if err != nil || !decision.Allowed || decision.Degraded {
				t.Fatalf(
					"第 %d 次跨客户端判定应放行：decision=%+v err=%v",
					attempt,
					decision,
					err,
				)
			}
		}

		decision, err := first.Evaluate(ctx, []Bucket{bucket})
		if err != nil {
			t.Fatalf("真实 Redis 判定不应返回错误：%v", err)
		}
		if decision.Allowed || decision.Degraded {
			t.Fatalf("共享额度耗尽后应拒绝且不降级：%+v", decision)
		}
		if decision.RetryAfter < 50*time.Minute || decision.RetryAfter > time.Hour {
			t.Fatalf(
				"等待时间应接近 1 小时，实际为 %s",
				decision.RetryAfter,
			)
		}

		if firstStatus.availableCount() == 0 || secondStatus.availableCount() == 0 {
			t.Fatal("两个客户端的成功判定都应标记 Redis 可用")
		}
		if firstStatus.unavailableCount() != 0 {
			t.Fatal("额度不足不是依赖故障，不应标记 Redis 不可用")
		}
	})

	t.Run("第二桶拒绝时第一桶不被扣减", func(t *testing.T) {
		status := &statusFake{}
		limiter := mustRedisTokenBucket(t, client, status, namespace)

		firstKey := bucketKey("atomic", "login:principal")
		secondKey := bucketKey("atomic", "login:ip")
		remember(firstKey, secondKey)

		first := testBucket(firstKey, 3, time.Hour, 1)
		second := testBucket(secondKey, 1, time.Hour, 1)

		decision, err := limiter.Evaluate(ctx, []Bucket{first, second})
		if err != nil || !decision.Allowed {
			t.Fatalf("两个桶都满足时应放行：decision=%+v err=%v", decision, err)
		}

		decision, err = limiter.Evaluate(ctx, []Bucket{first, second})
		if err != nil {
			t.Fatalf("真实 Redis 判定不应返回错误：%v", err)
		}
		if decision.Allowed {
			t.Fatalf("第二个桶不足时应整体拒绝：%+v", decision)
		}
		if decision.RetryAfter < 50*time.Minute || decision.RetryAfter > time.Hour {
			t.Fatalf("拒绝等待时间应接近 1 小时，实际为 %s", decision.RetryAfter)
		}

		// 关键断言：被拒绝的那次调用没有扣减第一个桶——它还应剩下整整两枚。
		for attempt := 1; attempt <= 2; attempt++ {
			decision, err = limiter.Evaluate(ctx, []Bucket{first})
			if err != nil || !decision.Allowed {
				t.Fatalf(
					"第 %d 次单独判定第一个桶应放行（额度未被拒绝调用扣减）：decision=%+v err=%v",
					attempt,
					decision,
					err,
				)
			}
		}

		decision, err = limiter.Evaluate(ctx, []Bucket{first})
		if err != nil || decision.Allowed {
			t.Fatalf(
				"第一个桶自己的额度用完后应拒绝：decision=%+v err=%v",
				decision,
				err,
			)
		}
	})

	t.Run("恢复边界按 Redis 时间推进", func(t *testing.T) {
		limiter := mustRedisTokenBucket(t, client, &statusFake{}, namespace)

		key := bucketKey("boundary", "ai:user")
		remember(key)

		// 容量 1、每 2 秒恢复一枚：边界窗口足够宽，不依赖一次精确 Sleep。
		bucket := testBucket(key, 1, 2*time.Second, 1)

		if decision, err := limiter.Evaluate(ctx, []Bucket{bucket}); err != nil ||
			!decision.Allowed {

			t.Fatalf("首次判定应放行：decision=%+v err=%v", decision, err)
		}

		decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
		if err != nil || decision.Allowed {
			t.Fatalf("容量耗尽后应拒绝：decision=%+v err=%v", decision, err)
		}
		if decision.RetryAfter < time.Second || decision.RetryAfter > 2*time.Second {
			t.Fatalf(
				"等待时间应在 1..2 秒之间，实际为 %s",
				decision.RetryAfter,
			)
		}

		// 边界之内必须继续拒绝：紧接拒绝之后重试，距恢复还差将近 2 秒。
		decision, err = limiter.Evaluate(ctx, []Bucket{bucket})
		if err != nil || decision.Allowed {
			t.Fatalf("边界之前不得提前恢复：decision=%+v err=%v", decision, err)
		}

		// 边界之后按截止时间轮询：不用一次精确 Sleep，避免偶发失败。
		deadline := time.Now().Add(10 * time.Second)

		for {
			if time.Now().After(deadline) {
				t.Fatal("超过截止时间仍未按恢复速度放行")
			}

			decision, err = limiter.Evaluate(ctx, []Bucket{bucket})
			if err != nil {
				t.Fatalf("真实 Redis 判定不应返回错误：%v", err)
			}
			if decision.Degraded {
				t.Fatal("真实 Redis 判定不应标记降级")
			}
			if decision.Allowed {
				break
			}

			time.Sleep(100 * time.Millisecond)
		}
	})

	t.Run("状态键带 TTL 且扣减刷新 TTL", func(t *testing.T) {
		limiter := mustRedisTokenBucket(t, client, &statusFake{}, namespace)

		key := bucketKey("state", "register:ip")
		remember(key)

		// 容量 30、每 1 分钟恢复一枚：满桶恢复 30 分钟，TTL 再加五分之一余量。
		bucket := testBucket(key, 30, time.Minute, 1)
		fullKey := namespace + ":" + key

		if decision, err := limiter.Evaluate(ctx, []Bucket{bucket}); err != nil ||
			!decision.Allowed {

			t.Fatalf("首次判定应放行：decision=%+v err=%v", decision, err)
		}

		firstTTL := client.PTTL(ctx, fullKey).Val()
		if firstTTL <= 30*time.Minute || firstTTL > 37*time.Minute {
			t.Fatalf(
				"TTL 应覆盖满桶恢复时间（30 分钟）并带五分之一余量，实际为 %s",
				firstTTL,
			)
		}

		remaining, err := strconv.ParseInt(
			client.HGet(ctx, fullKey, "t").Val(),
			10,
			64,
		)
		if err != nil {
			t.Fatalf("状态字段 t 应是毫额度整数：%v", err)
		}
		if remaining != 29*milliTokensPerToken {
			t.Fatalf(
				"扣减一次后应剩下 29 枚额度的毫额度数，实际为 %d",
				remaining,
			)
		}

		stamp, err := strconv.ParseInt(
			client.HGet(ctx, fullKey, "ts").Val(),
			10,
			64,
		)
		if err != nil {
			t.Fatalf("状态字段 ts 应是毫秒级时间戳：%v", err)
		}
		if drift := client.Time(ctx).Val().UnixMilli() - stamp; drift < -5000 ||
			drift > time.Minute.Milliseconds() {
			t.Fatalf(
				"ts 应保存 Redis 服务器时间（毫秒），与 Redis 时间偏差 %d 毫秒",
				drift,
			)
		}

		// 隔开一段时间再判定：只有成功写状态才会把 TTL 重新推满，
		// 不刷新的话这里会看到 TTL 少了这段时间。
		time.Sleep(1200 * time.Millisecond)

		if decision, err := limiter.Evaluate(ctx, []Bucket{bucket}); err != nil ||
			!decision.Allowed {

			t.Fatalf("第二次判定应放行：decision=%+v err=%v", decision, err)
		}

		secondTTL := client.PTTL(ctx, fullKey).Val()
		if secondTTL <= 30*time.Minute || secondTTL > 37*time.Minute {
			t.Fatalf("成功扣减后 TTL 应被重新推满，实际为 %s", secondTTL)
		}
		if secondTTL < firstTTL-500*time.Millisecond {
			t.Fatalf(
				"成功扣减必须刷新 TTL：首次 %s，第二次 %s",
				firstTTL,
				secondTTL,
			)
		}

		// 拒绝不写状态：TTL 只随真实时间递减，状态字段保持原样。
		exhaustedKey := bucketKey("state", "register:ip:exhausted")
		remember(exhaustedKey)

		exhausted := testBucket(exhaustedKey, 1, time.Minute, 1)
		exhaustedFullKey := namespace + ":" + exhaustedKey

		if decision, err := limiter.Evaluate(ctx, []Bucket{exhausted}); err != nil ||
			!decision.Allowed {

			t.Fatalf("容量 1 的桶首次应放行：decision=%+v err=%v", decision, err)
		}

		beforeTTL := client.PTTL(ctx, exhaustedFullKey).Val()
		time.Sleep(1200 * time.Millisecond)

		if decision, err := limiter.Evaluate(ctx, []Bucket{exhausted}); err != nil ||
			decision.Allowed {

			t.Fatalf("容量耗尽后应拒绝：decision=%+v err=%v", decision, err)
		}

		afterTTL := client.PTTL(ctx, exhaustedFullKey).Val()
		if afterTTL <= 0 {
			t.Fatalf("限流键必须始终带正 TTL，实际为 %s", afterTTL)
		}
		if afterTTL > beforeTTL-500*time.Millisecond {
			t.Fatalf(
				"拒绝不得刷新 TTL：拒绝前 %s，拒绝后 %s",
				beforeTTL,
				afterTTL,
			)
		}
		if value := client.HGet(ctx, exhaustedFullKey, "t").Val(); value != "0" {
			t.Fatalf("拒绝不得改写状态字段 t，实际为 %q", value)
		}
	})

	t.Run("空闲再久也不累积满桶时间 DoesNotBankTimeWhileFull", func(t *testing.T) {
		limiter := mustRedisTokenBucket(t, client, &statusFake{}, namespace)

		key := bucketKey("bank", "ai:user")
		remember(key)

		// 容量 2、每 1 秒恢复一枚：满桶恢复时间 2 秒，用例空闲 3 秒确保桶已满。
		bucket := testBucket(key, 2, time.Second, 1)

		for attempt := 1; attempt <= 2; attempt++ {
			decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
			if err != nil || !decision.Allowed {
				t.Fatalf(
					"第 %d 次应放行：decision=%+v err=%v",
					attempt,
					decision,
					err,
				)
			}
		}

		// 空闲远超满桶恢复时间：这段时间里桶一直是满的，不产生任何额度。
		time.Sleep(3 * time.Second)

		for attempt := 1; attempt <= 2; attempt++ {
			decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
			if err != nil || !decision.Allowed {
				t.Fatalf(
					"完全恢复后第 %d 次应放行：decision=%+v err=%v",
					attempt,
					decision,
					err,
				)
			}
		}

		decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
		if err != nil {
			t.Fatalf("真实 Redis 判定不应返回错误：%v", err)
		}
		if decision.Allowed {
			t.Fatal("满桶期间的时间不得兑换成额度，第三次必须拒绝")
		}
		if decision.RetryAfter <= 0 || decision.RetryAfter > time.Second {
			t.Fatalf(
				"重新积攒一枚额度应等待不超过 1 秒，实际为 %s",
				decision.RetryAfter,
			)
		}
	})

	t.Run("状态损坏时进入本地回退而不是放行", func(t *testing.T) {
		status := &statusFake{}

		redisLimiter := mustRedisTokenBucket(t, client, status, namespace)

		redisNow := client.Time(ctx).Val().UnixMilli()

		validStamp := strconv.FormatInt(redisNow, 10)

		cases := []struct {
			name   string
			fields map[string]any
		}{
			{"负数额度", map[string]any{"t": "-1", "ts": validStamp}},
			{"额度不是数字", map[string]any{"t": "abc", "ts": validStamp}},
			{"额度是小数", map[string]any{"t": "1.5", "ts": validStamp}},
			{"额度不是有限数", map[string]any{"t": "nan", "ts": validStamp}},
			{"时间戳是负数", map[string]any{"t": "1000", "ts": "-1"}},
			{"时间戳不是数字", map[string]any{"t": "1000", "ts": "later"}},
			{"只剩一个字段", map[string]any{"t": "1000"}},
		}

		for index, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				key := bucketKey("corrupt"+strconv.Itoa(index), "login:ip")
				remember(key)

				fullKey := namespace + ":" + key

				if err := client.HSet(ctx, fullKey, testCase.fields).Err(); err != nil {
					t.Fatalf("写入损坏状态失败：%v", err)
				}

				bucket := testBucket(key, 2, time.Minute, 1)

				decision, err := redisLimiter.Evaluate(ctx, []Bucket{bucket})
				if err == nil {
					t.Fatalf("损坏状态必须返回错误：decision=%+v", decision)
				}
				if decision.Allowed {
					t.Fatal("损坏状态绝不能放行")
				}

				// 判定失败不改写状态：损坏内容原样留着，供人工排查。
				if value := client.HGet(ctx, fullKey, "t").Val(); value !=
					testCase.fields["t"] {

					t.Fatalf(
						"损坏状态不得被改写：期望 %q，实际 %q",
						testCase.fields["t"],
						value,
					)
				}

				// 编排层把损坏转成本地收紧额度，并按依赖故障标记不可用。
				fallback := NewFallbackLimiter(
					redisLimiter,
					mustLocalLimiter(t, 64, time.Now),
				)

				decision, err = fallback.Allow(ctx, bucket)
				if err != nil {
					t.Fatalf("损坏状态应由本地接管，不应把错误交给调用方：%v", err)
				}
				if !decision.Allowed || !decision.Degraded {
					t.Fatalf("损坏状态应走本地收紧额度：%+v", decision)
				}
			})
		}

		if status.unavailableCount() == 0 {
			t.Fatal("状态损坏应标记 Redis 不可用")
		}
		if status.availableCount() != 0 {
			t.Fatal("状态损坏不得标记 Redis 可用")
		}
	})

	t.Run("容量调小后超限状态被钳制到新容量", func(t *testing.T) {
		limiter := mustRedisTokenBucket(t, client, &statusFake{}, namespace)

		key := bucketKey("shrink", "login:ip")
		remember(key)

		fullKey := namespace + ":" + key

		// 历史状态：5 枚额度（旧容量更大），基准时刻在 10 分钟前。
		oldStamp := client.Time(ctx).Val().UnixMilli() - 10*time.Minute.Milliseconds()

		if err := client.HSet(ctx, fullKey, map[string]any{
			"t":  strconv.FormatInt(5*milliTokensPerToken, 10),
			"ts": strconv.FormatInt(oldStamp, 10),
		}).Err(); err != nil {
			t.Fatalf("写入历史状态失败：%v", err)
		}

		// 新容量是 2：超出的额度被钳制成满桶，并以当前时间重新计时。
		bucket := testBucket(key, 2, time.Minute, 1)

		decision, err := limiter.Evaluate(ctx, []Bucket{bucket})
		if err != nil || !decision.Allowed {
			t.Fatalf("钳制后的满桶应放行：decision=%+v err=%v", decision, err)
		}

		remaining, err := strconv.ParseInt(
			client.HGet(ctx, fullKey, "t").Val(),
			10,
			64,
		)
		if err != nil {
			t.Fatalf("状态字段 t 应是整数：%v", err)
		}
		if remaining != 1*milliTokensPerToken {
			t.Fatalf(
				"钳制到新容量 2 后扣减一次应剩 1 枚额度，实际为 %d 毫额度",
				remaining,
			)
		}

		stamp, err := strconv.ParseInt(
			client.HGet(ctx, fullKey, "ts").Val(),
			10,
			64,
		)
		if err != nil {
			t.Fatalf("状态字段 ts 应是整数：%v", err)
		}
		if drift := client.Time(ctx).Val().UnixMilli() - stamp; drift < -5000 ||
			drift > time.Minute.Milliseconds() {

			t.Fatalf(
				"钳制成满桶后基准时刻应取当前时间，与 Redis 时间偏差 %d 毫秒",
				drift,
			)
		}

		// 第二枚放行后必须重新等待：如果钳制时保留了 10 分钟前的基准时刻，
		// 这段时间会立刻被兑换成额度，第三枚会马上被放行。
		if decision, err := limiter.Evaluate(ctx, []Bucket{bucket}); err != nil ||
			!decision.Allowed {

			t.Fatalf("第二枚额度应放行：decision=%+v err=%v", decision, err)
		}

		decision, err = limiter.Evaluate(ctx, []Bucket{bucket})
		if err != nil || decision.Allowed {
			t.Fatalf(
				"钳制后的桶不得保留历史时间：decision=%+v err=%v",
				decision,
				err,
			)
		}
	})

	t.Run("客户端关闭后严格降级并能恢复", func(t *testing.T) {
		key := bucketKey("degrade", "refresh:session")
		remember(key)

		sharedPolicy := BucketPolicy{
			Capacity:    30,
			RefillEvery: time.Second,
			Cost:        1,
		}
		degradedPolicy := BucketPolicy{
			Capacity:    2,
			RefillEvery: 5 * time.Minute,
			Cost:        1,
		}
		bucket := Bucket{
			Key:      key,
			Primary:  sharedPolicy,
			Degraded: &degradedPolicy,
		}

		brokenClient := redis.NewClient(options)
		brokenStatus := &statusFake{}

		brokenLimiter := NewFallbackLimiter(
			mustRedisTokenBucket(t, brokenClient, brokenStatus, namespace),
			mustLocalLimiter(t, 64, time.Now),
		)

		if err := brokenClient.Close(); err != nil {
			t.Fatalf("关闭测试客户端失败：%v", err)
		}

		for attempt := 1; attempt <= 2; attempt++ {
			decision, err := brokenLimiter.Allow(ctx, bucket)
			if err != nil {
				t.Fatalf(
					"Redis 故障应由本地接管，不应把连接错误交给调用方：%v",
					err,
				)
			}
			if !decision.Allowed || !decision.Degraded {
				t.Fatalf(
					"第 %d 次应按本地收紧额度放行：%+v",
					attempt,
					decision,
				)
			}
		}

		decision, err := brokenLimiter.Allow(ctx, bucket)
		if err != nil || decision.Allowed || !decision.Degraded {
			t.Fatalf(
				"本地收紧额度（2 次）耗尽后应拒绝：decision=%+v err=%v",
				decision,
				err,
			)
		}
		if decision.RetryAfter != 5*time.Minute {
			t.Fatalf("本地收紧额度的等待时间应为 5 分钟，实际为 %s", decision.RetryAfter)
		}
		if brokenStatus.unavailableCount() == 0 {
			t.Fatal("Redis 故障应标记不可用")
		}

		// 恢复：换一个健康客户端。共享额度与本地额度各算各的，不做强一致合并。
		recoveredStatus := &statusFake{}
		recoveredLimiter := NewFallbackLimiter(
			mustRedisTokenBucket(t, client, recoveredStatus, namespace),
			mustLocalLimiter(t, 64, time.Now),
		)

		decision, err = recoveredLimiter.Allow(ctx, bucket)
		if err != nil || !decision.Allowed || decision.Degraded {
			t.Fatalf(
				"Redis 恢复后应重新使用共享额度：decision=%+v err=%v",
				decision,
				err,
			)
		}
		if recoveredStatus.availableCount() == 0 {
			t.Fatal("Redis 恢复后应标记可用")
		}
	})
}

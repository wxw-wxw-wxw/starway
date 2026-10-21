package ratelimit

import (
	"context"       // 构造准入调用并限制集成测试时长。
	"crypto/sha256" // 断言桶键里的摘要形状。
	"encoding/hex"  // 验证摘要确实是十六进制。
	"errors"        // 区分超额、不可用与参数缺陷。
	"fmt"           // 构造被包装的依赖错误。
	"os"            // 读取独立的测试 Redis 连接地址。
	"strconv"       // 生成互不冲突的命名空间。
	"strings"       // 检查桶键是否泄漏主体原文。
	"testing"       // 编写单元与集成测试。
	"time"          // 设置配合 Redis 的策略与超时。

	"github.com/redis/go-redis/v9"                   // 创建并关闭隔离的测试 Redis 客户端。
	"github.com/wxw-wxw-wxw/starway/internal/config" // 取配置层提供的默认与降级策略。
)

// testAdmissionSubjectKey 返回测试用准入密钥：长度超过下限，内容与生产密钥无关。
func testAdmissionSubjectKey() []byte {
	return []byte("starway-ratelimit-test-subject-key-0001")
}

// testAdmissionConfig 返回默认限流配置。
//
// 正常与降级策略的具体数字由配置层提供，测试不重复写死：两处各自写死会让"配置
// 改了但准入没跟上"这类漂移在测试里也看不见。
func testAdmissionConfig(t *testing.T) config.RateLimitConfig {
	t.Helper()

	validated, err := (&config.Config{}).ValidatedRateLimit()
	if err != nil {
		t.Fatalf("默认限流配置应当合法：%v", err)
	}

	return validated
}

// recordingLimiter 记录每次判定的桶，并按预设结果返回。
//
// 准入的正确性有一半在于"判定发生在哪一步、一次判定带了哪些桶"，这些只能从
// 调用记录里看出来。
type recordingLimiter struct {
	calls [][]Bucket

	decision Decision
	err      error
}

func (l *recordingLimiter) Allow(
	ctx context.Context,
	buckets ...Bucket,
) (Decision, error) {

	l.calls = append(l.calls, append([]Bucket(nil), buckets...))

	return l.decision, l.err
}

// newRecordingAdmission 用记录型判定器创建准入组件。
func newRecordingAdmission(
	t *testing.T,
	limiter Limiter,
) *AdmissionService {
	t.Helper()

	service, err := NewAdmissionService(
		testAdmissionConfig(t),
		testAdmissionSubjectKey(),
		limiter,
	)
	if err != nil {
		t.Fatalf("创建准入组件失败：%v", err)
	}

	return service
}

// TestAdmission_SubjectKeyDerivation 确认桶键里的主体摘要满足卡片要求的性质：
// 同密钥跨实例一致、不同作用域不同、不同字段边界不同、不同密钥不同，且桶键里
// 不出现任何主体原文。
func TestAdmission_SubjectKeyDerivation(t *testing.T) {
	allowed := &recordingLimiter{decision: Decision{Allowed: true}}

	first := newRecordingAdmission(t, allowed)
	second := newRecordingAdmission(t, allowed)

	t.Run("同密钥跨实例一致", func(t *testing.T) {
		if first.loginPrincipalBucket("203.0.113.9", "alice").Key !=
			second.loginPrincipalBucket("203.0.113.9", "alice").Key {

			t.Fatal("共享同一密钥的两个实例必须得到相同桶键")
		}
	})

	t.Run("不同作用域不同", func(t *testing.T) {
		loginIP := first.loginIPBucket("203.0.113.9").Key
		registerIP := first.registerIPBucket("203.0.113.9").Key
		refreshIP := first.refreshIPBucket("203.0.113.9").Key

		if loginIP == registerIP || loginIP == refreshIP ||
			registerIP == refreshIP {

			t.Fatal("同一地址在不同作用域必须落到不同桶")
		}
	})

	t.Run("不同字段边界不同", func(t *testing.T) {
		joined := first.subjectDigest("login principal", "ab", "c")
		split := first.subjectDigest("login principal", "a", "bc")

		if joined == split {
			t.Fatal("长度前缀必须让不同字段切分得到不同摘要")
		}

		if first.subjectDigest("register ip", "203.0.113.9") ==
			first.subjectDigest("login ip", "203.0.113.9") {

			t.Fatal("作用域必须参与摘要")
		}
	})

	t.Run("不同密钥不同", func(t *testing.T) {
		other, err := NewAdmissionService(
			testAdmissionConfig(t),
			[]byte("starway-ratelimit-test-subject-key-0002"),
			&recordingLimiter{decision: Decision{Allowed: true}},
		)
		if err != nil {
			t.Fatalf("创建第二个准入组件失败：%v", err)
		}

		if first.loginIPBucket("203.0.113.9").Key ==
			other.loginIPBucket("203.0.113.9").Key {

			t.Fatal("不同密钥必须得到不同桶键")
		}
	})

	t.Run("桶键不含主体原文且摘要形状固定", func(t *testing.T) {
		const (
			address   = "203.0.113.9"
			username  = "alice@example.com"
			sessionID = "0f1c2b3a-4d5e-6f70-8192-a3b4c5d6e7f8"
			userID    = "b7d1c0e2-1111-2222-3333-444455556666"
		)

		keys := []string{
			first.loginPrincipalBucket(address, username).Key,
			first.loginIPBucket(address).Key,
			first.registerIPBucket(address).Key,
			first.refreshSessionBucket(sessionID).Key,
			first.refreshIPBucket(address).Key,
			first.aiUserBucket(userID).Key,
			first.aiGlobalBucket().Key,
		}

		for index, key := range keys {
			if !isSafeBucketKey(key) {
				t.Fatalf("第 %d 个桶键不是安全桶键", index+1)
			}

			for _, subject := range []string{
				address,
				username,
				sessionID,
				userID,
			} {
				if strings.Contains(key, subject) {
					t.Fatalf("第 %d 个桶键包含主体原文", index+1)
				}
			}
		}

		digest := first.loginIPBucket(address).Key[len(bucketKeyLoginIP):]

		raw, err := hex.DecodeString(digest)
		if err != nil {
			t.Fatalf("桶键摘要不是十六进制：%v", err)
		}

		if len(raw) != sha256.Size {
			t.Fatalf("摘要长度 = %d 字节，期望 %d", len(raw), sha256.Size)
		}

		if strings.ToLower(digest) != digest {
			t.Fatal("摘要必须使用小写十六进制")
		}

		if first.aiGlobalBucket().Key != bucketKeyAIGlobal {
			t.Fatal("平台总量桶必须使用固定键名且不含主体")
		}
	})
}

// TestAdmission_BucketPolicies 确认桶策略映射与卡片冻结规则一致：正常策略取对应
// 配置、代价固定为 1、三组跨实例总量作用域在降级时不挂本地策略。
func TestAdmission_BucketPolicies(t *testing.T) {
	cfg := testAdmissionConfig(t)

	service := newRecordingAdmission(
		t,
		&recordingLimiter{decision: Decision{Allowed: true}},
	)

	testCases := []struct {
		name     string
		bucket   Bucket
		primary  config.RateLimitPolicy
		degraded *config.RateLimitPolicy
	}{
		{
			name:     "登录主体",
			bucket:   service.loginPrincipalBucket("203.0.113.9", "alice"),
			primary:  cfg.LoginPrincipal,
			degraded: &cfg.DegradedLoginPrincipal,
		},
		{
			name:    "登录 IP 总量",
			bucket:  service.loginIPBucket("203.0.113.9"),
			primary: cfg.LoginIP,
		},
		{
			name:     "注册 IP",
			bucket:   service.registerIPBucket("203.0.113.9"),
			primary:  cfg.RegisterIP,
			degraded: &cfg.DegradedRegisterIP,
		},
		{
			name:     "刷新会话",
			bucket:   service.refreshSessionBucket("session-1"),
			primary:  cfg.RefreshSession,
			degraded: &cfg.DegradedRefreshSession,
		},
		{
			name:    "刷新 IP 总量",
			bucket:  service.refreshIPBucket("203.0.113.9"),
			primary: cfg.RefreshIP,
		},
		{
			name:     "AI 用户",
			bucket:   service.aiUserBucket("user-1"),
			primary:  cfg.AIUser,
			degraded: &cfg.DegradedAIUser,
		},
		{
			name:    "AI 平台总量",
			bucket:  service.aiGlobalBucket(),
			primary: cfg.AIGlobal,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.bucket.Primary.Capacity != testCase.primary.Capacity ||
				testCase.bucket.Primary.RefillEvery != testCase.primary.RefillEvery {

				t.Fatalf(
					"正常策略与配置不一致：capacity=%d refill=%s",
					testCase.bucket.Primary.Capacity,
					testCase.bucket.Primary.RefillEvery,
				)
			}

			if testCase.bucket.Primary.Cost != 1 {
				t.Fatalf("正常代价必须固定为 1，实际 %d", testCase.bucket.Primary.Cost)
			}

			if testCase.degraded == nil {
				if testCase.bucket.Degraded != nil {
					t.Fatal("跨实例总量作用域在降级时不得挂本地策略")
				}

				return
			}

			if testCase.bucket.Degraded == nil {
				t.Fatal("该作用域在降级时必须挂严格本地策略")
			}

			if testCase.bucket.Degraded.Capacity != testCase.degraded.Capacity ||
				testCase.bucket.Degraded.RefillEvery != testCase.degraded.RefillEvery {

				t.Fatal("降级策略与配置不一致")
			}

			if testCase.bucket.Degraded.Cost != 1 {
				t.Fatalf("降级代价必须固定为 1，实际 %d", testCase.bucket.Degraded.Cost)
			}

			if err := validatePolicy(testCase.bucket.Primary); err != nil {
				t.Fatalf("正常策略未通过本包校验：%v", err)
			}
		})
	}
}

// TestAdmission_RejectsInvalidConfiguration 确认装配缺陷在构造期就暴露：判定器
// 缺失、密钥过短、策略越界都必须失败，且错误文本不含密钥内容。
func TestAdmission_RejectsInvalidConfiguration(t *testing.T) {
	cfg := testAdmissionConfig(t)

	limiter := &recordingLimiter{decision: Decision{Allowed: true}}

	t.Run("缺少判定器", func(t *testing.T) {
		if _, err := NewAdmissionService(
			cfg,
			testAdmissionSubjectKey(),
			nil,
		); err == nil {

			t.Fatal("判定器为 nil 时必须失败")
		}
	})

	t.Run("密钥过短", func(t *testing.T) {
		short := []byte("ratelimit-key-too-short")

		_, err := NewAdmissionService(cfg, short, limiter)
		if err == nil {
			t.Fatal("短于下限的密钥必须失败")
		}

		if strings.Contains(err.Error(), string(short)) {
			t.Fatal("构造错误文本不得包含密钥内容")
		}
	})

	t.Run("密钥恰好达到下限", func(t *testing.T) {
		exact := []byte("01234567890123456789012345678901")

		if _, err := NewAdmissionService(cfg, exact, limiter); err != nil {
			t.Fatalf("恰好达到下限的密钥必须被接受：%v", err)
		}
	})

	t.Run("策略越界", func(t *testing.T) {
		invalid := cfg
		invalid.LoginIP = config.RateLimitPolicy{
			Capacity:    0,
			RefillEvery: time.Minute,
		}

		_, err := NewAdmissionService(invalid, testAdmissionSubjectKey(), limiter)
		if !errors.Is(err, ErrInvalidBucket) {
			t.Fatalf("策略越界必须返回 %v，实际 %v", ErrInvalidBucket, err)
		}
	})

	t.Run("降级策略越界", func(t *testing.T) {
		invalid := cfg
		invalid.DegradedAIUser = config.RateLimitPolicy{
			Capacity:    1,
			RefillEvery: time.Nanosecond,
		}

		_, err := NewAdmissionService(invalid, testAdmissionSubjectKey(), limiter)
		if !errors.Is(err, ErrInvalidBucket) {
			t.Fatalf("降级策略越界必须返回 %v，实际 %v", ErrInvalidBucket, err)
		}
	})
}

// TestAdmission_RateLimitedError 确认超额结果可被 errors.Is 与 errors.As 识别、
// 等待秒数为正整数，且错误文本不含主体原文。
func TestAdmission_RateLimitedError(t *testing.T) {
	t.Run("拒绝携带正整数等待秒数", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{
				decision: Decision{
					Allowed:    false,
					RetryAfter: 90 * time.Second,
				},
			},
		)

		err := service.AllowLogin(
			context.Background(),
			"203.0.113.9",
			"alice@example.com",
		)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("必须返回可识别为超额的错误，实际 %v", err)
		}

		var rateLimited *RateLimitedError
		if !errors.As(err, &rateLimited) {
			t.Fatalf("必须能取出等待秒数，实际 %v", err)
		}

		if rateLimited.RetryAfterSeconds() != 90 {
			t.Fatalf("等待秒数 = %d，期望 90", rateLimited.RetryAfterSeconds())
		}

		if strings.Contains(err.Error(), "alice@example.com") ||
			strings.Contains(err.Error(), "203.0.113.9") {

			t.Fatal("超额错误文本不得包含主体原文")
		}
	})

	t.Run("零等待时间向上取整为一秒", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{decision: Decision{Allowed: false}},
		)

		err := service.AllowRegister(context.Background(), "203.0.113.9")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("必须返回可识别为超额的错误，实际 %v", err)
		}

		var rateLimited *RateLimitedError
		if !errors.As(err, &rateLimited) {
			t.Fatalf("必须能取出等待秒数，实际 %v", err)
		}

		if rateLimited.RetryAfterSeconds() != 1 {
			t.Fatalf("等待秒数 = %d，期望 1", rateLimited.RetryAfterSeconds())
		}
	})

	t.Run("超额与不可用互不包含", func(t *testing.T) {
		if errors.Is(ErrRateLimitUnavailable, ErrRateLimited) ||
			errors.Is(ErrRateLimited, ErrRateLimitUnavailable) {

			t.Fatal("两个哨兵必须可区分")
		}
	})
}

// TestAdmission_PropagatesLimiterFailure 确认判定器错误按原样上抛：依赖不可用与
// 参数缺陷都不能被改写成"放行"或"超额"。
func TestAdmission_PropagatesLimiterFailure(t *testing.T) {
	t.Run("依赖不可用透传", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{
				err: fmt.Errorf("判定失败：%w", ErrRateLimitUnavailable),
			},
		)

		err := service.AllowAI(context.Background(), "user-1")
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("必须保持不可用语义，实际 %v", err)
		}

		if errors.Is(err, ErrRateLimited) {
			t.Fatal("不可用不得被伪装成超额")
		}
	})

	t.Run("参数缺陷透传", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{err: invalidBucket("测试用参数缺陷")},
		)

		err := service.AllowRefreshSession(
			context.Background(),
			"203.0.113.9",
			"session-1",
		)
		if !errors.Is(err, ErrInvalidBucket) {
			t.Fatalf("必须保持参数缺陷语义，实际 %v", err)
		}
	})

	t.Run("空组件不得放行", func(t *testing.T) {
		var service *AdmissionService

		err := service.AllowLogin(context.Background(), "203.0.113.9", "alice")
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("未装配的准入必须返回不可用，实际 %v", err)
		}
	})
}

// TestAdmission_DegradedWithoutLocalPolicyIsUnavailable 固定任务 8 的关键边界：
// 降级判定里没有任何桶真的参与本地计数时，必须返回不可用，绝不默认放行、也不
// 伪造本地总量桶。刷新入口的 IP-only 分支正是这种情况。
func TestAdmission_DegradedWithoutLocalPolicyIsUnavailable(t *testing.T) {
	degradedAllow := func() *recordingLimiter {
		return &recordingLimiter{
			decision: Decision{Allowed: true, Degraded: true},
		}
	}

	t.Run("仅 IP 总量桶不可放行", func(t *testing.T) {
		limiter := degradedAllow()
		service := newRecordingAdmission(t, limiter)

		err := service.AllowRefreshIP(context.Background(), "203.0.113.9")
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("IP-only 降级必须返回不可用，实际 %v", err)
		}

		if errors.Is(err, ErrRateLimited) {
			t.Fatal("不可用不得被伪装成超额")
		}

		if len(limiter.calls) != 1 || len(limiter.calls[0]) != 1 {
			t.Fatal("IP-only 判定必须只带刷新 IP 总量桶")
		}

		if limiter.calls[0][0].Degraded != nil {
			t.Fatal("刷新 IP 总量桶不得挂本地策略")
		}
	})

	t.Run("三组跨实例总量桶都没有本地策略", func(t *testing.T) {
		service := newRecordingAdmission(t, degradedAllow())

		globals := []struct {
			name   string
			bucket Bucket
		}{
			{"登录 IP 总量", service.loginIPBucket("203.0.113.9")},
			{"刷新 IP 总量", service.refreshIPBucket("203.0.113.9")},
			{"AI 平台总量", service.aiGlobalBucket()},
		}

		for _, global := range globals {
			if global.bucket.Degraded != nil {
				t.Fatalf("%s桶不得伪造本地总量", global.name)
			}
		}
	})

	t.Run("有成对严格策略的入口按本地额度放行", func(t *testing.T) {
		testCases := []struct {
			name string
			call func(service *AdmissionService) error
		}{
			{
				name: "登录",
				call: func(service *AdmissionService) error {
					return service.AllowLogin(
						context.Background(),
						"203.0.113.9",
						"alice",
					)
				},
			},
			{
				name: "注册",
				call: func(service *AdmissionService) error {
					return service.AllowRegister(
						context.Background(),
						"203.0.113.9",
					)
				},
			},
			{
				name: "刷新会话",
				call: func(service *AdmissionService) error {
					return service.AllowRefreshSession(
						context.Background(),
						"203.0.113.9",
						"session-1",
					)
				},
			},
			{
				name: "AI 新工作",
				call: func(service *AdmissionService) error {
					return service.AllowAI(context.Background(), "user-1")
				},
			},
		}

		for _, testCase := range testCases {
			t.Run(testCase.name, func(t *testing.T) {
				service := newRecordingAdmission(t, degradedAllow())

				if err := testCase.call(service); err != nil {
					t.Fatalf("降级下应按本地严格额度放行，实际 %v", err)
				}
			})
		}
	})
}

// TestAdmission_SingleAtomicDecisionPerEntry 确认每个入口只做一次判定，且这一次
// 判定同时带上该入口要求的全部桶：拆成两次判定会让额度扣减彼此不原子。
func TestAdmission_SingleAtomicDecisionPerEntry(t *testing.T) {
	const address = "203.0.113.9"

	testCases := []struct {
		name     string
		call     func(service *AdmissionService) error
		wantKeys []string
	}{
		{
			name: "登录同时含主体桶与 IP 总桶",
			call: func(service *AdmissionService) error {
				return service.AllowLogin(context.Background(), address, "alice")
			},
			wantKeys: []string{bucketKeyLoginPrincipal, bucketKeyLoginIP},
		},
		{
			name: "注册只含注册 IP 桶",
			call: func(service *AdmissionService) error {
				return service.AllowRegister(context.Background(), address)
			},
			wantKeys: []string{bucketKeyRegisterIP},
		},
		{
			name: "刷新 IP 只含刷新 IP 总桶",
			call: func(service *AdmissionService) error {
				return service.AllowRefreshIP(context.Background(), address)
			},
			wantKeys: []string{bucketKeyRefreshIP},
		},
		{
			name: "刷新会话同时含会话桶与 IP 总桶",
			call: func(service *AdmissionService) error {
				return service.AllowRefreshSession(
					context.Background(),
					address,
					"session-1",
				)
			},
			wantKeys: []string{bucketKeyRefreshSession, bucketKeyRefreshIP},
		},
		{
			name: "AI 同时含用户桶与平台总桶",
			call: func(service *AdmissionService) error {
				return service.AllowAI(context.Background(), "user-1")
			},
			wantKeys: []string{bucketKeyAIUser, bucketKeyAIGlobal},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			limiter := &recordingLimiter{decision: Decision{Allowed: true}}

			service := newRecordingAdmission(t, limiter)

			if err := testCase.call(service); err != nil {
				t.Fatalf("放行入口必须返回 nil，实际 %v", err)
			}

			if len(limiter.calls) != 1 {
				t.Fatalf("判定次数 = %d，期望 1", len(limiter.calls))
			}

			buckets := limiter.calls[0]
			if len(buckets) != len(testCase.wantKeys) {
				t.Fatalf(
					"桶数量 = %d，期望 %d",
					len(buckets),
					len(testCase.wantKeys),
				)
			}

			seen := make(map[string]struct{}, len(buckets))

			for index, bucket := range buckets {
				if !strings.HasPrefix(bucket.Key, testCase.wantKeys[index]) {
					t.Fatalf("第 %d 个桶的前缀不符合入口语义", index+1)
				}

				if _, duplicated := seen[bucket.Key]; duplicated {
					t.Fatalf("同一次判定里出现重复桶键（第 %d 个）", index+1)
				}

				seen[bucket.Key] = struct{}{}
			}
		})
	}
}

// TestAdmission_LocalFallbackSemantics 用真实的回退编排验证降级语义：Redis 缺席
// 时登录按严格本地额度放行、用尽后超额；IP-only 刷新则直接不可用。
func TestAdmission_LocalFallbackSemantics(t *testing.T) {
	cfg := testAdmissionConfig(t)

	local, err := NewLocalLimiter(cfg.LocalMaxEntries)
	if err != nil {
		t.Fatalf("创建本地限流器失败：%v", err)
	}

	service, err := NewAdmissionService(
		cfg,
		testAdmissionSubjectKey(),
		NewFallbackLimiter(nil, local),
	)
	if err != nil {
		t.Fatalf("创建准入组件失败：%v", err)
	}

	ctx := context.Background()

	const address = "203.0.113.9"

	t.Run("登录按严格本地额度放行直到用尽", func(t *testing.T) {
		capacity := cfg.DegradedLoginPrincipal.Capacity

		if capacity < 1 {
			t.Fatalf("降级容量必须为正，实际 %d", capacity)
		}

		for attempt := int64(1); attempt <= capacity; attempt++ {
			if err := service.AllowLogin(ctx, address, "alice"); err != nil {
				t.Fatalf("第 %d 次登录应按降级额度放行，实际 %v", attempt, err)
			}
		}

		err := service.AllowLogin(ctx, address, "alice")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("本地额度用尽必须超额，实际 %v", err)
		}

		var rateLimited *RateLimitedError
		if !errors.As(err, &rateLimited) {
			t.Fatalf("超额必须携带等待秒数，实际 %v", err)
		}

		if rateLimited.RetryAfterSeconds() < 1 {
			t.Fatalf("等待秒数 = %d，必须为正", rateLimited.RetryAfterSeconds())
		}
	})

	t.Run("注册按严格本地额度放行", func(t *testing.T) {
		if err := service.AllowRegister(ctx, "198.51.100.7"); err != nil {
			t.Fatalf("注册应按降级额度放行，实际 %v", err)
		}
	})

	t.Run("IP-only 刷新在 Redis 不可用时不可放行", func(t *testing.T) {
		err := service.AllowRefreshIP(ctx, address)
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("必须返回 %v，实际 %v", ErrRateLimitUnavailable, err)
		}
	})
}

// TestAdmission_RefreshSessionBucketIgnoresClientAddress 固定刷新会话桶的冻结语义：
// 会话桶的主体只有设备会话编号，换网络或换 IP 不换桶；来源 IP 只由独立的刷新 IP
// 总桶承担。否则同一会话换一次网络就能重新拿到一套会话额度。
func TestAdmission_RefreshSessionBucketIgnoresClientAddress(t *testing.T) {
	const (
		firstAddress  = "203.0.113.9"
		secondAddress = "198.51.100.7"
		sessionID     = "0f1c2b3a-4d5e-6f70-8192-a3b4c5d6e7f8"
		otherSession  = "1a2b3c4d-5e6f-7081-92a3-b4c5d6e7f809"
	)

	ctx := context.Background()

	// recordedBuckets 执行一次判定并返回记录下来的桶。
	recordedBuckets := func(
		t *testing.T,
		limiter *recordingLimiter,
		address string,
		session string,
	) []Bucket {
		t.Helper()

		service := newRecordingAdmission(t, limiter)

		if err := service.AllowRefreshSession(ctx, address, session); err != nil {
			t.Fatalf("放行入口必须返回 nil，实际 %v", err)
		}

		if len(limiter.calls) != 1 {
			t.Fatalf("判定次数 = %d，期望 1", len(limiter.calls))
		}

		return limiter.calls[0]
	}

	t.Run("同一会话换 IP 后仍是同一个会话桶", func(t *testing.T) {
		firstBuckets := recordedBuckets(t, &recordingLimiter{
			decision: Decision{Allowed: true},
		}, firstAddress, sessionID)

		secondBuckets := recordedBuckets(t, &recordingLimiter{
			decision: Decision{Allowed: true},
		}, secondAddress, sessionID)

		if firstBuckets[0].Key != secondBuckets[0].Key {
			t.Fatal("同一会话在不同 IP 上必须落到同一个会话桶")
		}

		if firstBuckets[1].Key == secondBuckets[1].Key {
			t.Fatal("刷新 IP 总桶必须随客户端地址变化")
		}

		if !strings.HasPrefix(firstBuckets[0].Key, bucketKeyRefreshSession) ||
			!strings.HasPrefix(firstBuckets[1].Key, bucketKeyRefreshIP) {
			t.Fatal("判定顺序必须是会话桶在前、IP 总量桶在后")
		}
	})

	t.Run("不同会话的桶键不同", func(t *testing.T) {
		first := recordedBuckets(t, &recordingLimiter{
			decision: Decision{Allowed: true},
		}, firstAddress, sessionID)

		second := recordedBuckets(t, &recordingLimiter{
			decision: Decision{Allowed: true},
		}, firstAddress, otherSession)

		if first[0].Key == second[0].Key {
			t.Fatal("不同设备会话必须落到不同会话桶")
		}

		if first[1].Key != second[1].Key {
			t.Fatal("同一地址的刷新 IP 总桶必须相同")
		}
	})

	t.Run("不同 IP 的刷新 IP 桶键不同", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{decision: Decision{Allowed: true}},
		)

		if service.refreshIPBucket(firstAddress).Key ==
			service.refreshIPBucket(secondAddress).Key {

			t.Fatal("不同地址必须落到不同刷新 IP 总桶")
		}
	})

	t.Run("会话桶键不含会话编号原文且不含地址", func(t *testing.T) {
		service := newRecordingAdmission(
			t,
			&recordingLimiter{decision: Decision{Allowed: true}},
		)

		key := service.refreshSessionBucket(sessionID).Key

		if !isSafeBucketKey(key) {
			t.Fatal("会话桶键不是安全桶键")
		}

		for _, subject := range []string{sessionID, firstAddress, secondAddress} {
			if strings.Contains(key, subject) {
				t.Fatal("会话桶键包含主体原文")
			}
		}
	})
}

// TestAdmission_RefreshSessionKeepsQuotaAcrossAddresses 用真实的回退编排验证：本地
// 降级模式下，同一设备会话的额度不会因为换 IP 被重置。
func TestAdmission_RefreshSessionKeepsQuotaAcrossAddresses(t *testing.T) {
	cfg := testAdmissionConfig(t)

	local, err := NewLocalLimiter(cfg.LocalMaxEntries)
	if err != nil {
		t.Fatalf("创建本地限流器失败：%v", err)
	}

	service, err := NewAdmissionService(
		cfg,
		testAdmissionSubjectKey(),
		NewFallbackLimiter(nil, local),
	)
	if err != nil {
		t.Fatalf("创建准入组件失败：%v", err)
	}

	capacity := cfg.DegradedRefreshSession.Capacity
	if capacity < 1 {
		t.Fatalf("降级会话容量必须为正，实际 %d", capacity)
	}

	const (
		firstAddress  = "203.0.113.9"
		secondAddress = "198.51.100.7"
		sessionID     = "0f1c2b3a-4d5e-6f70-8192-a3b4c5d6e7f8"
	)

	ctx := context.Background()

	for attempt := int64(1); attempt <= capacity; attempt++ {
		if err := service.AllowRefreshSession(ctx, firstAddress, sessionID); err != nil {
			t.Fatalf("第 %d 次刷新应按降级会话额度放行，实际 %v", attempt, err)
		}
	}

	err = service.AllowRefreshSession(ctx, secondAddress, sessionID)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("同一会话换 IP 后必须仍然超额，实际 %v", err)
	}

	var rateLimited *RateLimitedError
	if !errors.As(err, &rateLimited) || rateLimited.RetryAfterSeconds() < 1 {
		t.Fatalf("超额必须携带正整数等待秒数，实际 %v", err)
	}

	// 反证：换一个会话编号在同一地址上仍能按自己的额度放行。说明上面的超额来自
	// 会话桶，而不是"任何请求都被拒绝"。
	if err := service.AllowRefreshSession(
		ctx,
		secondAddress,
		"1a2b3c4d-5e6f-7081-92a3-b4c5d6e7f809",
	); err != nil {

		t.Fatalf("不同会话应当有自己的降级额度，实际 %v", err)
	}
}

// TestAdmission_Integration 用真实 Redis 验证跨实例共享额度：两个各自独立的准入
// 组件在同一个 Redis、命名空间与密钥下共享登录 IP 总量和 AI 用户额度。
func TestAdmission_Integration(t *testing.T) {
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

	cfg := testAdmissionConfig(t)
	cfg.Namespace = "starway:ratelimit:admission:" + suffix

	// 收敛到小容量、长恢复周期：用例期间不会自然恢复，判定结果只反映共享状态。
	cfg.LoginIP = config.RateLimitPolicy{
		Capacity:    2,
		RefillEvery: time.Hour,
	}
	cfg.AIUser = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: time.Hour,
	}
	cfg.RefreshSession = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: time.Hour,
	}

	const (
		address       = "203.0.113.9"
		secondAddress = "198.51.100.7"
		aiUser        = "b7d1c0e2-1111-2222-3333-444455556666"
		sessionID     = "0f1c2b3a-4d5e-6f70-8192-a3b4c5d6e7f8"
	)

	// newService 建立一个独立的"实例"：各自的令牌桶对象、各自的本地回退，
	// 只有 Redis、命名空间与密钥是共享的。
	newService := func(t *testing.T, status *statusFake) *AdmissionService {
		t.Helper()

		bucket, err := NewRedisTokenBucket(client, status, cfg.Namespace)
		if err != nil {
			t.Fatalf("创建 Redis 令牌桶失败：%v", err)
		}

		local, err := NewLocalLimiter(cfg.LocalMaxEntries)
		if err != nil {
			t.Fatalf("创建本地限流器失败：%v", err)
		}

		service, err := NewAdmissionService(
			cfg,
			testAdmissionSubjectKey(),
			NewFallbackLimiter(bucket, local),
		)
		if err != nil {
			t.Fatalf("创建准入组件失败：%v", err)
		}

		return service
	}

	firstStatus := &statusFake{}
	secondStatus := &statusFake{}

	first := newService(t, firstStatus)
	second := newService(t, secondStatus)

	// 只删除本用例建立的已知桶键，不执行 FLUSHDB、KEYS * 或任何影响其他键的命令。
	cleanupContext, cleanupCancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cleanupCancel()

	createdKeys := []string{
		first.loginIPBucket(address).Key,
		first.aiUserBucket(aiUser).Key,
		first.aiGlobalBucket().Key,
		first.refreshSessionBucket(sessionID).Key,
		first.refreshIPBucket(address).Key,
		first.refreshIPBucket(secondAddress).Key,
	}

	for _, username := range []string{"alice", "bob", "carol"} {
		createdKeys = append(
			createdKeys,
			first.loginPrincipalBucket(address, username).Key,
		)
	}

	t.Cleanup(func() {
		fullKeys := make([]string, 0, len(createdKeys))
		for _, key := range createdKeys {
			fullKeys = append(fullKeys, cfg.Namespace+":"+key)
		}

		_ = client.Del(cleanupContext, fullKeys...).Err()
	})

	t.Run("两个实例共享登录 IP 总量", func(t *testing.T) {
		if err := first.AllowLogin(ctx, address, "alice"); err != nil {
			t.Fatalf("第一个实例首次登录应放行，实际 %v", err)
		}

		if err := second.AllowLogin(ctx, address, "bob"); err != nil {
			t.Fatalf("第二个实例首次登录应放行，实际 %v", err)
		}

		err := second.AllowLogin(ctx, address, "carol")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("共享额度用尽必须超额，实际 %v", err)
		}

		var rateLimited *RateLimitedError
		if !errors.As(err, &rateLimited) || rateLimited.RetryAfterSeconds() < 1 {
			t.Fatalf("超额必须携带正整数等待秒数，实际 %v", err)
		}

		if secondStatus.unavailableCount() != 0 {
			t.Fatal("Redis 正常判定时不得标记不可用")
		}
	})

	t.Run("两个实例共享 AI 用户额度", func(t *testing.T) {
		if err := first.AllowAI(ctx, aiUser); err != nil {
			t.Fatalf("第一个实例首次 AI 请求应放行，实际 %v", err)
		}

		err := second.AllowAI(ctx, aiUser)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("共享 AI 用户额度用尽必须超额，实际 %v", err)
		}

		if firstStatus.unavailableCount() != 0 {
			t.Fatal("Redis 正常判定时不得标记不可用")
		}
	})

	t.Run("两个客户端地址共享同一会话桶额度", func(t *testing.T) {
		if err := first.AllowRefreshSession(ctx, address, sessionID); err != nil {
			t.Fatalf("第一个实例首次刷新应放行，实际 %v", err)
		}

		err := second.AllowRefreshSession(ctx, secondAddress, sessionID)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("同一会话换客户端地址后必须共享会话额度，实际 %v", err)
		}

		var rateLimited *RateLimitedError
		if !errors.As(err, &rateLimited) || rateLimited.RetryAfterSeconds() < 1 {
			t.Fatalf("超额必须携带正整数等待秒数，实际 %v", err)
		}

		if secondStatus.unavailableCount() != 0 {
			t.Fatal("Redis 正常判定时不得标记不可用")
		}
	})

	t.Run("Redis 判定失败时 IP-only 刷新不可用", func(t *testing.T) {
		broken, err := redis.ParseURL("redis://127.0.0.1:1")
		if err != nil {
			t.Fatalf("构造失效地址失败：%v", err)
		}

		broken.DialTimeout = 200 * time.Millisecond
		broken.ReadTimeout = 200 * time.Millisecond
		broken.WriteTimeout = 200 * time.Millisecond
		broken.MaxRetries = -1

		brokenClient := redis.NewClient(broken)
		t.Cleanup(func() {
			_ = brokenClient.Close()
		})

		brokenStatus := &statusFake{}

		brokenBucket, err := NewRedisTokenBucket(
			brokenClient,
			brokenStatus,
			cfg.Namespace,
		)
		if err != nil {
			t.Fatalf("创建 Redis 令牌桶失败：%v", err)
		}

		local, err := NewLocalLimiter(cfg.LocalMaxEntries)
		if err != nil {
			t.Fatalf("创建本地限流器失败：%v", err)
		}

		service, err := NewAdmissionService(
			cfg,
			testAdmissionSubjectKey(),
			NewFallbackLimiter(brokenBucket, local),
		)
		if err != nil {
			t.Fatalf("创建准入组件失败：%v", err)
		}

		err = service.AllowRefreshIP(ctx, address)
		if !errors.Is(err, ErrRateLimitUnavailable) {
			t.Fatalf("必须返回 %v，实际 %v", ErrRateLimitUnavailable, err)
		}

		if brokenStatus.unavailableCount() == 0 {
			t.Fatal("Redis 判定失败必须标记不可用")
		}
	})
}

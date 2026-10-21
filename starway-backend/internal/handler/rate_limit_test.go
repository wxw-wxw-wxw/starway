package handler

import (
	"context"           // 调用准入判定、健康探测与测试清理。
	"encoding/json"     // 解析错误响应与健康检查响应。
	"errors"            // 定义模拟 Redis 传输中断的错误。
	"net"               // 包装 Redis 连接以模拟中断与恢复。
	"net/http"          // 构造请求并断言状态码。
	"net/http/httptest" // 记录处理器产生的响应。
	"net/url"           // 组织受限入口的表单请求体。
	"os"                // 读取独立的测试 Redis 连接地址。
	"strconv"           // 生成互不冲突的限流命名空间。
	"strings"           // 构造请求体。
	"sync/atomic"       // 控制传输层开关。
	"testing"           // 编写 HTTP 准入与降级用例。
	"time"              // 设置限流策略与超时。

	"github.com/gin-gonic/gin"     // 组装受限入口的最小路由。
	"github.com/redis/go-redis/v9" // 创建与关闭测试用的 Redis 客户端。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 缓存、限流与健康探测共享同一个客户端。
	"github.com/wxw-wxw-wxw/starway/internal/config"     // 取配置层的默认与降级策略。
	"github.com/wxw-wxw-wxw/starway/internal/health"     // 使用真实的 Redis 健康跟踪器。
	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 按受信代理配置解析客户端地址。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 集中准入、共享令牌桶与本地回退。
)

// TestRateLimitHTTP_WithoutRedis 确认 Redis 未配置时的生产形态：第一次请求就走
// 进程内严格额度，IP 总量入口返回 503 而不是伪造本地总量，/health 如实降级。
func TestRateLimitHTTP_WithoutRedis(t *testing.T) {
	cfg := testRateLimitHTTPConfig(t, testRateLimitHTTPNamespace("none"))

	// primary 为 nil 表示 Redis 未配置：从第一次请求起就是本地收紧额度。
	admission := testRateLimitHTTPAdmission(t, cfg, nil)

	// 生产装配即便没有 REDIS_URL 也把 Redis 当作应就绪依赖：健康状态是
	// unavailable（整体 degraded），而不是 disabled 的完整健康。
	redisHealth := health.NewRedisHealth(nil, true)
	engine := testRateLimitHTTPEngine(t, admission, redisHealth)

	// 第一次请求就由本地降级策略判定：容量 1 放行一次，随后按降级策略的半小时
	// 恢复周期拒绝——等待秒数来自降级策略，而不是任何共享桶。
	requireRateLimitResponse(
		t,
		performRateLimitHTTPRequest(t, engine, "/login", "dave"),
		http.StatusOK,
		"",
		"",
	)
	requireRateLimitResponse(
		t,
		performRateLimitHTTPRequest(t, engine, "/login", "dave"),
		http.StatusTooManyRequests,
		rateLimitedCode,
		"1800",
	)

	// 刷新 IP 总量没有本地策略：既不默认放行，也不伪造一个进程内总量。
	requireRateLimitResponse(
		t,
		performRateLimitHTTPRequest(t, engine, "/refresh", ""),
		http.StatusServiceUnavailable,
		rateLimitUnavailableCode,
		"",
	)

	requireRateLimitHealth(t, engine, "degraded", "unavailable")
}

// TestRateLimitHTTP_Integration 用真实 Redis 覆盖卡片 §11.4 的 HTTP 行为：两个独立
// 实例共享额度、Redis 正常拒绝（429 且健康仍 available）、Redis 中断（当次切严格
// 本地额度、健康 unavailable、整体 degraded）、Redis 恢复（重新使用共享桶）。
func TestRateLimitHTTP_Integration(t *testing.T) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 的 HTTP 准入集成测试")
	}

	namespace := testRateLimitHTTPNamespace("redis")
	cfg := testRateLimitHTTPConfig(t, namespace)

	// 传输层开关模拟 Redis 中断与恢复：同一批客户端、同一个 Redis 实例，既不
	// 重启进程，也不影响共享 Redis 上其他用例的键。
	transport := &switchableRedisTransport{}

	options, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal("解析 TEST_REDIS_URL 失败，请检查是否为有效 Redis URL")
	}
	options.Dialer = transport.dial
	options.DialTimeout = 2 * time.Second
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 每个实例有自己的连接池与本地回退，只有 Redis、命名空间和准入密钥是共享的。
	// 缓存适配器接的就是这个客户端：缓存、限流与健康探测共用一个连接池。
	newInstance := func(t *testing.T) (*gin.Engine, *health.RedisHealth, *redis.Client) {
		t.Helper()

		client := redis.NewClient(options)
		t.Cleanup(func() {
			_ = client.Close()
		})
		if err := client.Ping(ctx).Err(); err != nil {
			t.Fatalf("连接 TEST_REDIS_URL 指向的 Redis 失败：%v", err)
		}

		redisHealth := health.NewRedisHealth(nil, true)
		contextCache := cache.NewRedisContextCache(client, redisHealth)
		redisHealth.SetPinger(contextCache)
		if err := redisHealth.CheckHealth(ctx); err != nil {
			t.Fatalf("真实 Redis 探测应成功：%v", err)
		}

		// 生产装配给令牌桶的状态上报是只记录状态翻转的日志包装器，最终仍然打到
		// 同一个 RedisHealth；这里直接用原始跟踪器，健康语义完全一致。
		bucket, err := ratelimit.NewRedisTokenBucket(client, redisHealth, cfg.Namespace)
		if err != nil {
			t.Fatalf("创建 Redis 令牌桶失败：%v", err)
		}

		return testRateLimitHTTPEngine(
			t,
			testRateLimitHTTPAdmission(t, cfg, bucket),
			redisHealth,
		), redisHealth, client
	}

	firstEngine, firstHealth, firstClient := newInstance(t)
	secondEngine, _, _ := newInstance(t)

	t.Cleanup(func() {
		// 用例在中断期间失败时也保证退出前传输层是通的，清理才能删掉本用例的键。
		transport.setDown(false)

		cleanupContext, cleanupCancel := context.WithTimeout(
			context.Background(),
			10*time.Second,
		)
		defer cleanupCancel()

		cursor := uint64(0)
		for {
			keys, nextCursor, scanErr := firstClient.Scan(
				cleanupContext,
				cursor,
				namespace+":*",
				100,
			).Result()
			if scanErr != nil {
				return
			}
			if len(keys) > 0 {
				_ = firstClient.Unlink(cleanupContext, keys...).Err()
			}
			cursor = nextCursor
			if cursor == 0 {
				return
			}
		}
	})

	t.Run("两个实例共享登录额度且拒绝不改写健康状态", func(t *testing.T) {
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/login", "alice"),
			http.StatusOK,
			"",
			"",
		)

		// 第二次被共享桶拒绝：等待秒数来自正常策略的一小时恢复周期。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/login", "alice"),
			http.StatusTooManyRequests,
			rateLimitedCode,
			"3600",
		)

		// 第二个实例的本地额度是全新的：它同样被拒绝，说明这次拒绝来自共享桶
		// （Degraded=false），而不是某个进程内的降级判定。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, secondEngine, "/login", "alice"),
			http.StatusTooManyRequests,
			rateLimitedCode,
			"3600",
		)

		// 额度耗尽证明 Redis 可用：拒绝不是故障，健康状态保持 available。
		requireRateLimitHealth(t, firstEngine, "ok", "available")
	})

	t.Run("Redis 中断时切严格本地额度并整体降级", func(t *testing.T) {
		transport.setDown(true)

		// 中断必须是真实生效的：否则下面的本地降级断言会变成"看起来通过"的空证明。
		if err := firstClient.Ping(ctx).Err(); err == nil {
			t.Fatal("传输层开关打开后 Redis 命令不应成功")
		}

		// IP 总量没有本地策略：宁可 503，也不伪造进程内总量。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/refresh", ""),
			http.StatusServiceUnavailable,
			rateLimitUnavailableCode,
			"",
		)

		// 登录主体有降级策略：中断期间由进程内严格额度继续判定，等待秒数来自
		// 降级策略的半小时恢复周期，而不是共享桶的一小时。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/login", "bob"),
			http.StatusOK,
			"",
			"",
		)
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/login", "bob"),
			http.StatusTooManyRequests,
			rateLimitedCode,
			"1800",
		)
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/ai", "carol"),
			http.StatusOK,
			"",
			"",
		)
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/ai", "carol"),
			http.StatusTooManyRequests,
			rateLimitedCode,
			"1800",
		)

		if firstHealth.Status() != "unavailable" {
			t.Fatalf("Redis 中断后健康状态应为 unavailable，实际为：%s", firstHealth.Status())
		}
		requireRateLimitHealth(t, firstEngine, "degraded", "unavailable")
	})

	t.Run("Redis 恢复后重新使用共享桶", func(t *testing.T) {
		transport.setDown(false)

		if err := firstClient.Ping(ctx).Err(); err != nil {
			t.Fatalf("恢复后 Redis 命令应重新成功：%v", err)
		}

		// 恢复后的第一次请求走共享桶：成功判定本身就把健康状态拉回 available。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, firstEngine, "/login", "dave"),
			http.StatusOK,
			"",
			"",
		)
		requireRateLimitHealth(t, firstEngine, "ok", "available")

		// 第二个实例的本地额度同样是全新的：它拿到拒绝，说明上一次放行确实消耗
		// 了共享桶，而不是留在第一个实例的进程内额度里。
		requireRateLimitResponse(
			t,
			performRateLimitHTTPRequest(t, secondEngine, "/login", "dave"),
			http.StatusTooManyRequests,
			rateLimitedCode,
			"3600",
		)
	})
}

// testRateLimitHTTPNamespace 生成互不冲突的限流命名空间。
func testRateLimitHTTPNamespace(kind string) string {
	return "starway:ratelimit:http:" + kind + ":" +
		strconv.FormatInt(time.Now().UnixNano(), 10)
}

// testRateLimitHTTPConfig 返回 HTTP 准入用例的限流配置。
//
// 正常额度容量收敛到 1；两套策略的恢复周期刻意不同（正常一小时、降级半小时），
// 被拒绝时返回的等待秒数因此能区分这次判定来自共享桶还是进程内严格额度。
func testRateLimitHTTPConfig(t *testing.T, namespace string) config.RateLimitConfig {
	t.Helper()

	validated, err := (&config.Config{}).ValidatedRateLimit()
	if err != nil {
		t.Fatalf("默认限流配置应当合法：%v", err)
	}

	validated.Namespace = namespace

	validated.LoginPrincipal = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: time.Hour,
	}
	// 登录 IP 总量放宽：用例只验证主体额度，IP 桶不应先耗尽。
	validated.LoginIP = config.RateLimitPolicy{
		Capacity:    50,
		RefillEvery: time.Hour,
	}
	validated.RefreshIP = config.RateLimitPolicy{
		Capacity:    50,
		RefillEvery: time.Hour,
	}
	validated.AIUser = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: time.Hour,
	}
	validated.AIGlobal = config.RateLimitPolicy{
		Capacity:    50,
		RefillEvery: time.Hour,
	}
	validated.DegradedLoginPrincipal = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: 30 * time.Minute,
	}
	validated.DegradedAIUser = config.RateLimitPolicy{
		Capacity:    1,
		RefillEvery: 30 * time.Minute,
	}

	return validated
}

// testRateLimitHTTPAdmission 组装一个独立的准入实例。
func testRateLimitHTTPAdmission(
	t *testing.T,
	cfg config.RateLimitConfig,
	primary ratelimit.PrimaryEvaluator,
) ratelimit.Admission {
	t.Helper()

	localLimiter, err := ratelimit.NewLocalLimiter(cfg.LocalMaxEntries)
	if err != nil {
		t.Fatalf("创建本地限流器失败：%v", err)
	}

	admission, err := ratelimit.NewAdmissionService(
		cfg,
		[]byte("starway-ratelimit-http-test-subject-key-1"),
		ratelimit.NewFallbackLimiter(primary, localLimiter),
	)
	if err != nil {
		t.Fatalf("创建准入组件失败：%v", err)
	}

	return admission
}

// testRateLimitHTTPEngine 组装最小路由：三个受限入口按生产时序先解析可信客户端
// 地址，再调用集中准入，最后是健康检查。
func testRateLimitHTTPEngine(
	t *testing.T,
	admission ratelimit.Admission,
	redisHealth RedisHealthStatus,
) *gin.Engine {
	t.Helper()

	gin.SetMode(gin.TestMode)

	resolver := middleware.NewTrustedProxyResolver(nil)
	healthHandler := NewHealthHandler(
		&healthDatabaseFake{status: "available"},
		&healthAvailabilityFake{available: true},
		&healthStatusFake{status: "available"},
		redisHealth,
	)

	engine := gin.New()
	engine.POST("/login", func(c *gin.Context) {
		address, ok := resolveClientAddress(c, resolver)
		if !ok {
			return
		}

		if !admit(c, func(ctx context.Context) error {
			return admission.AllowLogin(ctx, address, c.PostForm("username"))
		}) {
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	engine.POST("/refresh", func(c *gin.Context) {
		address, ok := resolveClientAddress(c, resolver)
		if !ok {
			return
		}

		if !admit(c, func(ctx context.Context) error {
			return admission.AllowRefreshIP(ctx, address)
		}) {
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	engine.POST("/ai", func(c *gin.Context) {
		if !admit(c, func(ctx context.Context) error {
			return admission.AllowAI(ctx, c.PostForm("user_id"))
		}) {
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	engine.GET("/health", healthHandler.Health)

	return engine
}

// performRateLimitHTTPRequest 发起一次受限入口请求，subject 为空时不带表单字段。
func performRateLimitHTTPRequest(
	t *testing.T,
	engine *gin.Engine,
	path string,
	subject string,
) *httptest.ResponseRecorder {
	t.Helper()

	form := url.Values{}
	switch path {
	case "/login":
		form.Set("username", subject)
	case "/ai":
		form.Set("user_id", subject)
	}

	request := httptest.NewRequest(
		http.MethodPost,
		path,
		strings.NewReader(form.Encode()),
	)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// requireRateLimitResponse 断言一次受限请求的状态码、错误码与 Retry-After；
// expectedCode 为空表示这次请求应当被放行。
func requireRateLimitResponse(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	expectedStatus int,
	expectedCode string,
	expectedRetryAfter string,
) {
	t.Helper()

	if recorder.Code != expectedStatus {
		t.Fatalf(
			"状态码 = %d，期望 %d：%s",
			recorder.Code,
			expectedStatus,
			recorder.Body.String(),
		)
	}
	if recorder.Header().Get("Retry-After") != expectedRetryAfter {
		t.Fatalf(
			"Retry-After = %q，期望 %q",
			recorder.Header().Get("Retry-After"),
			expectedRetryAfter,
		)
	}
	if expectedCode == "" {
		return
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != expectedCode {
		t.Fatalf(
			"错误码 = %q，期望 %q：%s",
			response.Code,
			expectedCode,
			recorder.Body.String(),
		)
	}
}

// requireRateLimitHealth 断言 /health 的整体状态与 Redis 依赖状态。
func requireRateLimitHealth(
	t *testing.T,
	engine *gin.Engine,
	expectedStatus string,
	expectedRedis string,
) {
	t.Helper()

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/health", nil),
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"健康检查状态码 = %d，期望 200：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response healthResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != expectedStatus ||
		response.Dependencies.Redis != expectedRedis {

		t.Fatalf(
			"健康检查 = %+v，期望 status=%q redis=%q",
			response,
			expectedStatus,
			expectedRedis,
		)
	}
}

// errRedisTransportDown 表示用例模拟的 Redis 传输中断。
var errRedisTransportDown = errors.New("test: redis transport is down")

// switchableRedisTransport 让用例在同一个客户端上模拟传输中断与恢复：开关打开
// 后，已建立的连接在读写时立即失败；关闭后新命令重新成功。它不影响共享 Redis
// 上的其他键，也不需要重启任何进程或服务。
type switchableRedisTransport struct {
	down atomic.Bool

	dialer net.Dialer
}

// dial 建立连接并包上可切换的读写失败行为。
func (t *switchableRedisTransport) dial(
	ctx context.Context,
	network string,
	address string,
) (net.Conn, error) {

	conn, err := t.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}

	return &switchableRedisConn{Conn: conn, down: &t.down}, nil
}

// setDown 切换传输层开关。
func (t *switchableRedisTransport) setDown(down bool) {
	t.down.Store(down)
}

// switchableRedisConn 是读写在开关打开时立即失败的连接包装。
type switchableRedisConn struct {
	net.Conn

	down *atomic.Bool
}

// Read 在开关打开时返回传输中断。
func (c *switchableRedisConn) Read(buffer []byte) (int, error) {
	if c.down.Load() {
		return 0, errRedisTransportDown
	}

	return c.Conn.Read(buffer)
}

// Write 在开关打开时返回传输中断。
func (c *switchableRedisConn) Write(buffer []byte) (int, error) {
	if c.down.Load() {
		return 0, errRedisTransportDown
	}

	return c.Conn.Write(buffer)
}

package handler

import (
	"context"           // 触发真实的 Redis 健康探测。
	"encoding/json"     // 解析健康检查的结构化响应。
	"errors"            // 构造探测失败并断言稳定错误。
	"net/http"          // 构造健康检查请求并断言状态码。
	"net/http/httptest" // 记录处理器产生的 HTTP 响应。
	"testing"           // 编写健康检查处理器测试。

	"github.com/gin-gonic/gin" // 创建只包含健康路由的测试引擎。

	"github.com/wxw-wxw-wxw/starway/internal/health" // 使用真实的 Redis 健康跟踪器。
)

func TestHealthHandler_StatusMapping(t *testing.T) {
	tests := []struct {
		name                 string
		databaseStatus       string
		objectStorageEnabled bool
		runtimeStatus        string
		redisStatus          string
		wantStatus           string
		wantCode             int
	}{
		{
			name:                 "全部依赖可用",
			databaseStatus:       "available",
			objectStorageEnabled: true,
			runtimeStatus:        "available",
			redisStatus:          "available",
			wantStatus:           "ok",
			wantCode:             http.StatusOK,
		},
		{
			name:                 "可选依赖不可用时降级",
			databaseStatus:       "available",
			objectStorageEnabled: false,
			runtimeStatus:        "unavailable",
			redisStatus:          "unavailable",
			wantStatus:           "degraded",
			wantCode:             http.StatusOK,
		},
		{
			name:                 "仅 Redis 不可用时降级",
			databaseStatus:       "available",
			objectStorageEnabled: true,
			runtimeStatus:        "available",
			redisStatus:          "unavailable",
			wantStatus:           "degraded",
			wantCode:             http.StatusOK,
		},
		{
			name:                 "Redis 未配置时不降级",
			databaseStatus:       "available",
			objectStorageEnabled: true,
			runtimeStatus:        "available",
			redisStatus:          "disabled",
			wantStatus:           "ok",
			wantCode:             http.StatusOK,
		},
		{
			name:                 "数据库不可用时未就绪",
			databaseStatus:       "unavailable",
			objectStorageEnabled: true,
			runtimeStatus:        "available",
			redisStatus:          "disabled",
			wantStatus:           "unavailable",
			wantCode:             http.StatusServiceUnavailable,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			healthHandler := NewHealthHandler(
				&healthDatabaseFake{status: test.databaseStatus},
				&healthAvailabilityFake{available: test.objectStorageEnabled},
				&healthStatusFake{status: test.runtimeStatus},
				&healthStatusFake{status: test.redisStatus},
			)
			engine := gin.New()
			engine.GET("/health", healthHandler.Health)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/health", nil)
			engine.ServeHTTP(recorder, request)

			if recorder.Code != test.wantCode {
				t.Fatalf("健康检查状态码错误：got %d, want %d", recorder.Code, test.wantCode)
			}
			var response healthResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Status != test.wantStatus ||
				response.Dependencies.Database != test.databaseStatus ||
				response.Dependencies.Redis != test.redisStatus {
				t.Fatalf("健康检查响应错误：%+v", response)
			}
		})
	}
}

func TestHealthHandler_LiveDoesNotRequireDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	healthHandler := NewHealthHandler(nil, nil, nil)
	engine := gin.New()
	engine.GET("/live", healthHandler.Live)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/live", nil)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || recorder.Body.String() != `{"status":"ok"}` {
		t.Fatalf("存活检查不应依赖外部服务：status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

type healthAvailabilityFake struct {
	available bool
}

func (f *healthAvailabilityFake) Available() bool {
	return f.available
}

type healthStatusFake struct {
	status string
}

func (f *healthStatusFake) Status() string {
	return f.status
}

type healthDatabaseFake struct {
	status string
}

func (f *healthDatabaseFake) Status() string {
	return f.status
}

// TestHealthHandlerReportsProductionRedisStates 用真实的 RedisHealth 覆盖 G8 生产
// 装配会出现的三种状态：未配置（没有探测器）、探测成功与探测失败。Redis 未配置时
// 整体必须是 degraded：此时限流已经从第一个请求起退回进程内严格额度，完整的 ok
// 会是假象。
func TestHealthHandlerReportsProductionRedisStates(t *testing.T) {
	testCases := []struct {
		name string

		pinger *handlerRedisPingerFake

		expectedStatus string

		expectedRedis string
	}{
		{
			name: "Redis 未配置时整体降级",

			expectedStatus: "degraded",

			expectedRedis: "unavailable",
		},
		{
			name: "Redis 探测成功时整体健康",

			pinger: &handlerRedisPingerFake{},

			expectedStatus: "ok",

			expectedRedis: "available",
		},
		{
			name: "Redis 探测失败时整体降级",

			pinger: &handlerRedisPingerFake{err: errors.New("connection refused")},

			expectedStatus: "degraded",

			expectedRedis: "unavailable",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var pinger health.RedisPinger
			if testCase.pinger != nil {
				pinger = testCase.pinger
			}

			// G8 生产装配始终按"应就绪"创建跟踪器：未配置时状态是 unavailable，
			// 不是 disabled 的完整健康。
			redisHealth := health.NewRedisHealth(pinger, true)
			if redisHealth.Status() == "disabled" {
				t.Fatal("生产装配不得把 Redis 报告成 disabled")
			}
			if testCase.pinger != nil {
				probeErr := redisHealth.CheckHealth(context.Background())
				if testCase.pinger.err == nil && probeErr != nil {
					t.Fatalf("Redis 探测应当成功：%v", probeErr)
				}
				if testCase.pinger.err != nil &&
					!errors.Is(probeErr, health.ErrRedisUnavailable) {

					t.Fatalf(
						"Redis 探测失败应返回 %v，实际为：%v",
						health.ErrRedisUnavailable,
						probeErr,
					)
				}
			}

			gin.SetMode(gin.TestMode)
			healthHandler := NewHealthHandler(
				&healthDatabaseFake{status: "available"},
				&healthAvailabilityFake{available: true},
				&healthStatusFake{status: "available"},
				redisHealth,
			)
			engine := gin.New()
			engine.GET("/health", healthHandler.Health)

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
			if response.Status != testCase.expectedStatus ||
				response.Dependencies.Redis != testCase.expectedRedis {

				t.Fatalf(
					"健康检查 = %+v，期望 status=%q redis=%q",
					response,
					testCase.expectedStatus,
					testCase.expectedRedis,
				)
			}
		})
	}
}

// handlerRedisPingerFake 是 Redis 健康探测的测试替身。
type handlerRedisPingerFake struct {
	err error
}

// Ping 返回预设的探测结果。
func (f *handlerRedisPingerFake) Ping(ctx context.Context) error {
	return f.err
}

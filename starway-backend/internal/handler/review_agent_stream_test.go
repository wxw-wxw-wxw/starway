package handler

import (
	"context"           // 构造流式服务回调和请求上下文。
	"encoding/json"     // 读取预检错误的 JSON 响应。
	"errors"            // 构造并判断模拟业务错误。
	"net/http"          // 设置测试请求方法和断言响应状态。
	"net/http/httptest" // 创建不依赖真实网络的测试请求。
	"strings"           // 检查 SSE 帧和隐藏字段。
	"testing"           // 提供 Go 测试能力。
	"time"              // 构造下次复习时间。

	"github.com/gin-gonic/gin" // 创建最小化的测试路由。
	"go.uber.org/zap"          // 构造无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用复习运行模式与状态取值。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造复习会话资源错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 构造复习事件和业务错误。
)

const (
	reviewAgentStreamRequestID = "review-stream-request"

	reviewAgentStreamQuestion = "求函数 f(x)=x^2 在区间 [0,2] 上的最小值。"

	reviewAgentStreamHidden = "隐藏标准答案"
)

func TestReviewAgentStreamHandlerStreamsReviewWhitelist(t *testing.T) {
	nextReviewAt := time.Date(2026, 9, 20, 8, 30, 0, 0, time.UTC)
	reviewService := &reviewAgentStreamServiceFake{
		streamFunc: func(
			_ context.Context,
			userID string,
			requestID string,
			emit func(service.ReviewAgentStreamEvent) error,
		) error {
			if userID != "stream-user" ||
				requestID != reviewAgentStreamRequestID {
				t.Fatalf("复习服务收到的上下文不正确：%s %s", userID, requestID)
			}

			for _, event := range []service.ReviewAgentStreamEvent{
				{
					Type:      service.ReviewAgentStreamEventStarted,
					RunID:     "run-review",
					RequestID: requestID,
				},
				{
					Type:      service.ReviewAgentStreamEventProgress,
					RunID:     "run-review",
					RequestID: requestID,
					Stage:     "generating_answer",
				},
				{
					Type:      service.ReviewAgentStreamEventDelta,
					RunID:     "run-review",
					RequestID: requestID,
					Content:   reviewAgentStreamQuestion,
				},
				{
					Type:      service.ReviewAgentStreamEventHeartbeat,
					RunID:     "run-review",
					RequestID: requestID,
				},
				{
					Type:           service.ReviewAgentStreamEventCompleted,
					RunID:          "run-review",
					RequestID:      requestID,
					Content:        reviewAgentStreamQuestion,
					ItemOrdinal:    1,
					ItemDifficulty: model.ReviewItemDifficultyMedium,
					SessionStatus:  model.ReviewSessionStatusCompleted,
					SessionResult:  model.ReviewOutcomePassed,
					NextAction:     service.ReviewNextActionCompleted,
					NextReviewAt:   &nextReviewAt,
				},
			} {
				if err := emit(event); err != nil {
					return err
				}
			}

			return nil
		},
	}
	fallback := &reviewAgentStreamFallbackFake{}

	recorder := performReviewAgentStreamHandlerRequest(
		t,
		&reviewAgentStreamModeReaderFake{
			mode: model.AgentRunModeReviewGenerate,
		},
		fallback,
		reviewService,
		"/api/v1/agent-runs/"+reviewAgentStreamRequestID+"/stream",
		true,
	)

	if fallback.called {
		t.Fatal("复习运行不应交给通用流式处理器")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
	}
	if !strings.HasPrefix(
		recorder.Header().Get("Content-Type"),
		"text/event-stream",
	) {
		t.Fatalf("响应 Content-Type 不正确：%s", recorder.Header().Get("Content-Type"))
	}
	if recorder.Header().Get("Cache-Control") != "no-cache" ||
		recorder.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatal("响应没有设置流式缓存控制头")
	}

	body := recorder.Body.String()
	for _, expected := range []string{
		"event: started\n",
		`data: {"run_id":"run-review","request_id":"review-stream-request"}`,
		"event: progress\n",
		`"stage":"generating_answer"`,
		"event: delta\n",
		`"content":"` + reviewAgentStreamQuestion + `"`,
		": heartbeat\n\n",
		"event: completed\n",
		`"item_ordinal":1`,
		`"item_difficulty":"medium"`,
		`"session_status":"completed"`,
		`"session_result":"passed"`,
		`"next_action":"completed"`,
		`"next_review_at":"2026-09-20T08:30:00Z"`,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("SSE 响应缺少 %q：%s", expected, body)
		}
	}
}

func TestReviewAgentStreamHandlerHidesModelInternals(t *testing.T) {
	reviewService := &reviewAgentStreamServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.ReviewAgentStreamEvent) error,
		) error {
			for _, event := range []service.ReviewAgentStreamEvent{
				{
					Type:      service.ReviewAgentStreamEventStarted,
					RunID:     "run-hidden",
					RequestID: requestID,
				},
				{
					Type:      service.ReviewAgentStreamEventDelta,
					RunID:     "run-hidden",
					RequestID: requestID,
					Content:   reviewAgentStreamQuestion,
				},
				{
					Type:           service.ReviewAgentStreamEventCompleted,
					RunID:          "run-hidden",
					RequestID:      requestID,
					Content:        reviewAgentStreamQuestion,
					ItemOrdinal:    2,
					ItemDifficulty: model.ReviewItemDifficultyAdvanced,
					Result:         model.ReviewOutcomeFailed,
					SessionStatus:  model.ReviewSessionStatusAwaitingSelfAssessment,
					NextAction:     service.ReviewNextActionSelfAssessment,
				},
			} {
				if err := emit(event); err != nil {
					return err
				}
			}

			return nil
		},
	}

	recorder := performReviewAgentStreamHandlerRequest(
		t,
		&reviewAgentStreamModeReaderFake{
			mode: model.AgentRunModeReviewEvaluate,
		},
		&reviewAgentStreamFallbackFake{},
		reviewService,
		"/api/v1/agent-runs/hidden/stream",
		true,
	)

	body := recorder.Body.String()
	for _, hidden := range []string{
		reviewAgentStreamHidden,
		"standard_answer",
		"grading_rules",
		"reason",
		"confidence",
	} {
		if strings.Contains(body, hidden) {
			t.Fatalf("复习载荷泄露了 %q：%s", hidden, body)
		}
	}

	for _, expected := range []string{
		`"item_difficulty":"advanced"`,
		`"result":"failed"`,
		`"session_status":"awaiting_self_assessment"`,
		`"next_action":"self_assessment"`,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("复习载荷缺少 %q：%s", expected, body)
		}
	}
}

func TestReviewAgentStreamHandlerDelegatesOtherModes(t *testing.T) {
	cases := []struct {
		name string

		mode string

		modeErr error
	}{
		{name: "主线运行", mode: model.AgentRunModeMain},
		{name: "旁路运行", mode: model.AgentRunModeSide},
		{name: "模式读取失败", modeErr: errors.New("运行不存在")},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fallback := &reviewAgentStreamFallbackFake{}
			reviewService := &reviewAgentStreamServiceFake{
				streamFunc: func(
					context.Context,
					string,
					string,
					func(service.ReviewAgentStreamEvent) error,
				) error {
					t.Fatal("非复习运行不应进入复习编排")
					return nil
				},
			}

			recorder := performReviewAgentStreamHandlerRequest(
				t,
				&reviewAgentStreamModeReaderFake{
					mode: testCase.mode,
					err:  testCase.modeErr,
				},
				fallback,
				reviewService,
				"/api/v1/agent-runs/other/stream",
				true,
			)

			if !fallback.called {
				t.Fatal("非复习运行应原样交给通用流式处理器")
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("预期通用处理器响应 200，实际为 %d", recorder.Code)
			}
		})
	}
}

func TestReviewAgentStreamHandlerPreflightErrorsAreJSON(t *testing.T) {
	cases := []struct {
		name string

		streamErr error

		status int

		code string
	}{
		{
			name:      "编号非法",
			streamErr: service.ErrInvalidAgentRequestID,
			status:    http.StatusBadRequest,
			code:      "invalid_agent_request_id",
		},
		{
			name:      "运行不可启动",
			streamErr: service.ErrAgentRunNotStreamable,
			status:    http.StatusConflict,
			code:      "agent_run_not_streamable",
		},
		{
			name:      "运行已被领取",
			streamErr: repository.ErrReviewSessionRunConflict,
			status:    http.StatusConflict,
			code:      "agent_run_not_streamable",
		},
		{
			name:      "超过启动有效期",
			streamErr: service.ErrAgentRunExpired,
			status:    http.StatusConflict,
			code:      "agent_run_expired",
		},
		{
			name:      "运行服务不可用",
			streamErr: service.ErrAgentRuntimeUnavailable,
			status:    http.StatusServiceUnavailable,
			code:      "agent_runtime_unavailable",
		},
		{
			name:      "角色不允许",
			streamErr: service.ErrAIConversationForbidden,
			status:    http.StatusForbidden,
			code:      "ai_conversation_forbidden",
		},
		{
			name:      "用户被禁用",
			streamErr: service.ErrUserDisabled,
			status:    http.StatusForbidden,
			code:      "user_disabled",
		},
		{
			name:      "会话不存在",
			streamErr: repository.ErrReviewSessionNotFound,
			status:    http.StatusNotFound,
			code:      "review_session_not_found",
		},
		{
			name:      "上下文不可用",
			streamErr: service.ErrAgentRunRuntimeContextInvalid,
			status:    http.StatusInternalServerError,
			code:      "agent_runtime_context_invalid",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			reviewService := &reviewAgentStreamServiceFake{
				streamFunc: func(
					context.Context,
					string,
					string,
					func(service.ReviewAgentStreamEvent) error,
				) error {
					return testCase.streamErr
				},
			}

			recorder := performReviewAgentStreamHandlerRequest(
				t,
				&reviewAgentStreamModeReaderFake{
					mode: model.AgentRunModeReviewGenerate,
				},
				&reviewAgentStreamFallbackFake{},
				reviewService,
				"/api/v1/agent-runs/preflight/stream",
				true,
			)

			if recorder.Code != testCase.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d",
					testCase.status,
					recorder.Code,
				)
			}
			if strings.HasPrefix(
				recorder.Header().Get("Content-Type"),
				"text/event-stream",
			) {
				t.Fatal("预检错误不应使用 SSE Content-Type")
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != testCase.code {
				t.Fatalf("错误码不正确：%+v", response)
			}
		})
	}
}

func TestReviewAgentStreamHandlerPostStartErrors(t *testing.T) {
	cases := []struct {
		name string

		streamErr error

		expectErrorFrame bool
	}{
		{
			name:             "数据库错误",
			streamErr:        errors.New("数据库错误：标准答案写入失败"),
			expectErrorFrame: true,
		},
		{
			name:      "客户端断开",
			streamErr: context.Canceled,
		},
		{
			name:      "运行超时且连接仍在",
			streamErr: context.DeadlineExceeded,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			reviewService := &reviewAgentStreamServiceFake{
				streamFunc: func(
					_ context.Context,
					_ string,
					requestID string,
					emit func(service.ReviewAgentStreamEvent) error,
				) error {
					if err := emit(service.ReviewAgentStreamEvent{
						Type:      service.ReviewAgentStreamEventStarted,
						RunID:     "run-post-start",
						RequestID: requestID,
					}); err != nil {
						return err
					}

					return testCase.streamErr
				},
			}

			recorder := performReviewAgentStreamHandlerRequest(
				t,
				&reviewAgentStreamModeReaderFake{
					mode: model.AgentRunModeReviewGenerate,
				},
				&reviewAgentStreamFallbackFake{},
				reviewService,
				"/api/v1/agent-runs/post-start/stream",
				true,
			)

			body := recorder.Body.String()
			if recorder.Code != http.StatusOK ||
				!strings.Contains(body, "event: started\n") {
				t.Fatalf("建流之后应保持 200 与 started 帧：%d %s", recorder.Code, body)
			}

			if !testCase.expectErrorFrame {
				if strings.Contains(body, "event: error\n") {
					t.Fatalf("断开或超时不应再补发错误帧：%s", body)
				}

				return
			}

			if !strings.Contains(body, "event: error\n") ||
				!strings.Contains(body, `"code":"internal_error"`) ||
				!strings.Contains(body, `"retryable":true`) {
				t.Fatalf("内部错误帧不正确：%s", body)
			}
			if strings.Contains(body, "标准答案写入失败") {
				t.Fatalf("错误帧泄露了内部细节：%s", body)
			}
		})
	}
}

func TestReviewAgentStreamHandlerUnavailableDependencies(t *testing.T) {
	t.Run("缺少复习依赖", func(t *testing.T) {
		recorder := performReviewAgentStreamHandlerRequest(
			t,
			&reviewAgentStreamModeReaderFake{
				mode: model.AgentRunModeReviewEvaluate,
			},
			&reviewAgentStreamFallbackFake{},
			nil,
			"/api/v1/agent-runs/no-review/stream",
			true,
		)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("预期状态码 503，实际为 %d", recorder.Code)
		}

		var response errorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Code != "agent_runtime_unavailable" {
			t.Fatalf("错误码不正确：%+v", response)
		}
	})

	t.Run("缺少通用处理器", func(t *testing.T) {
		recorder := performReviewAgentStreamHandlerRequest(
			t,
			&reviewAgentStreamModeReaderFake{},
			nil,
			nil,
			"/api/v1/agent-runs/no-fallback/stream",
			true,
		)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("预期状态码 503，实际为 %d", recorder.Code)
		}
	})

	t.Run("未认证", func(t *testing.T) {
		fallback := &reviewAgentStreamFallbackFake{}
		reviewService := &reviewAgentStreamServiceFake{
			streamFunc: func(
				context.Context,
				string,
				string,
				func(service.ReviewAgentStreamEvent) error,
			) error {
				t.Fatal("未认证时不应调用复习编排")
				return nil
			},
		}

		recorder := performReviewAgentStreamHandlerRequest(
			t,
			&reviewAgentStreamModeReaderFake{
				mode: model.AgentRunModeReviewGenerate,
			},
			fallback,
			reviewService,
			"/api/v1/agent-runs/unauthenticated/stream",
			false,
		)

		if !fallback.called {
			t.Fatal("无法识别用户时应交回通用处理器")
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("预期通用处理器响应 200，实际为 %d", recorder.Code)
		}
	})
}

type reviewAgentStreamModeReaderFake struct {
	mode string

	err error
}

func (f *reviewAgentStreamModeReaderFake) GetMode(
	context.Context,
	string,
	string,
) (string, error) {
	return f.mode, f.err
}

type reviewAgentStreamServiceFake struct {
	streamFunc func(
		context.Context,
		string,
		string,
		func(service.ReviewAgentStreamEvent) error,
	) error
}

func (f *reviewAgentStreamServiceFake) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(service.ReviewAgentStreamEvent) error,
) error {
	return f.streamFunc(ctx, userID, requestID, emit)
}

type reviewAgentStreamFallbackFake struct {
	called bool
}

func (f *reviewAgentStreamFallbackFake) Stream(c *gin.Context) {
	f.called = true

	c.JSON(http.StatusOK, gin.H{"delegated": true})
}

func performReviewAgentStreamHandlerRequest(
	t *testing.T,
	modeReader ReviewAgentRunModeReader,
	fallback AgentRunSSEHandler,
	review ReviewAgentStreamService,
	path string,
	withUser bool,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	streamHandler := NewReviewAgentStreamHandler(
		modeReader,
		fallback,
		review,
		zap.NewNop(),
	)

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if withUser {
			c.Set(middleware.ContextUserID, "stream-user")
		}
		c.Next()
	})
	engine.POST(
		"/api/v1/agent-runs/:request_id/stream",
		streamHandler.Stream,
	)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, path, nil)
	engine.ServeHTTP(recorder, request)

	return recorder
}

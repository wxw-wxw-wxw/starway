package handler

import (
	"context"           // 构造流式服务回调和请求上下文。
	"encoding/json"     // 读取预检错误的 JSON 响应。
	"errors"            // 构造并判断模拟业务错误。
	"io"                // 正常消费者读空正文。
	"net/http"          // 设置测试请求方法和断言响应状态。
	"net/http/httptest" // 创建不依赖真实网络的测试请求。
	"os"                // 断言真实写出期限错误。
	"strings"           // 检查 SSE 帧和响应头。
	"testing"           // 提供 Go 测试能力。
	"time"              // 构造可设置写出期限的测试写入器。

	"github.com/gin-gonic/gin" // 创建最小化的测试路由。
	"go.uber.org/zap"          // 构造无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造进度阶段。
	"github.com/wxw-wxw-wxw/starway/internal/middleware"   // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 构造仓储哨兵错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"      // 构造领域事件和业务错误。
)

const agentRunStreamHandlerRequestID = "request-stream-handler"

func TestAgentRunStreamHandler_StreamSuccess(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			userID string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			if userID != "stream-user" ||
				requestID != agentRunStreamHandlerRequestID {
				t.Fatalf("流式服务收到的上下文不正确：%s %s", userID, requestID)
			}

			for _, event := range []service.AgentRunStreamEvent{
				{
					Type:      service.AgentRunStreamEventStarted,
					RunID:     "run-1",
					RequestID: requestID,
				},
				{
					Type:      service.AgentRunStreamEventProgress,
					RunID:     "run-1",
					RequestID: requestID,
					Stage:     "planning",
				},
				{
					Type:          service.AgentRunStreamEventNotice,
					RunID:         "run-1",
					RequestID:     requestID,
					NoticeCode:    "pin_drift",
					NoticeMessage: "当前问题似乎偏离了固定内容主题；如果要切换主题，可以解除当前固定内容。",
				},
				{
					Type:      service.AgentRunStreamEventDelta,
					RunID:     "run-1",
					RequestID: requestID,
					Content:   "答案片段",
				},
				{
					Type:      service.AgentRunStreamEventHeartbeat,
					RunID:     "run-1",
					RequestID: requestID,
				},
				{
					Type:      service.AgentRunStreamEventCompleted,
					RunID:     "run-1",
					RequestID: requestID,
				},
			} {
				if err := emit(event); err != nil {
					return err
				}
			}

			return nil
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		true,
	)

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
		`data: {"run_id":"run-1","request_id":"request-stream-handler"}`,
		"event: progress\n",
		`"stage":"planning"`,
		"event: notice\n",
		`"code":"pin_drift"`,
		`"message":"当前问题似乎偏离了固定内容主题；如果要切换主题，可以解除当前固定内容。"`,
		"event: delta\n",
		`"content":"答案片段"`,
		": heartbeat\n\n",
		"event: completed\n",
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("SSE 响应缺少 %q：%s", expected, body)
		}
	}
}

func TestAgentRunStreamHandler_PreflightErrorIsJSON(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			context.Context,
			string,
			string,
			func(service.AgentRunStreamEvent) error,
		) error {
			return service.ErrAgentRunExpired
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/expired/stream",
		true,
	)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("预期状态码 409，实际为 %d", recorder.Code)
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
	if response.Code != "agent_run_expired" {
		t.Fatalf("错误码不正确：%+v", response)
	}
}

func TestAgentRunStreamHandler_RuntimeErrorFrame(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			if err := emit(service.AgentRunStreamEvent{
				Type:      service.AgentRunStreamEventStarted,
				RunID:     "run-2",
				RequestID: requestID,
			}); err != nil {
				return err
			}

			return emit(service.AgentRunStreamEvent{
				Type:         service.AgentRunStreamEventError,
				RunID:        "run-2",
				RequestID:    requestID,
				ErrorCode:    "runtime_timeout",
				ErrorMessage: "AI 回答超时，请重试",
				Retryable:    false,
			})
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/error/stream",
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "event: error\n") ||
		!strings.Contains(body, `"code":"runtime_timeout"`) ||
		!strings.Contains(body, `"retryable":false`) {
		t.Fatalf("错误 SSE 帧不正确：%s", body)
	}
}

func TestAgentRunStreamHandler_AuthAndPostStartError(t *testing.T) {
	t.Run("missing_authentication", func(t *testing.T) {
		streamService := &agentRunStreamHandlerServiceFake{
			streamFunc: func(
				context.Context,
				string,
				string,
				func(service.AgentRunStreamEvent) error,
			) error {
				t.Fatal("未认证时不应调用流式服务")
				return nil
			},
		}

		recorder := performAgentRunStreamHandlerRequest(
			t,
			streamService,
			http.MethodPost,
			"/api/v1/agent-runs/missing/stream",
			false,
		)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("预期状态码 401，实际为 %d", recorder.Code)
		}
	})

	t.Run("post_start_internal_error", func(t *testing.T) {
		streamService := &agentRunStreamHandlerServiceFake{
			streamFunc: func(
				_ context.Context,
				_ string,
				requestID string,
				emit func(service.AgentRunStreamEvent) error,
			) error {
				if err := emit(service.AgentRunStreamEvent{
					Type:      service.AgentRunStreamEventStarted,
					RunID:     "run-3",
					RequestID: requestID,
				}); err != nil {
					return err
				}
				return errors.New("数据库错误")
			},
		}

		recorder := performAgentRunStreamHandlerRequest(
			t,
			streamService,
			http.MethodPost,
			"/api/v1/agent-runs/internal-error/stream",
			true,
		)
		if recorder.Code != http.StatusOK ||
			!strings.Contains(recorder.Body.String(), "event: error\n") ||
			!strings.Contains(recorder.Body.String(), `"code":"internal_error"`) {
			t.Fatalf("started 后内部错误帧不正确：%d %s", recorder.Code, recorder.Body.String())
		}
	})
}

type agentRunStreamHandlerServiceFake struct {
	streamFunc func(
		context.Context,
		string,
		string,
		func(service.AgentRunStreamEvent) error,
	) error
}

func (f *agentRunStreamHandlerServiceFake) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(service.AgentRunStreamEvent) error,
) error {
	return f.streamFunc(ctx, userID, requestID, emit)
}

func performAgentRunStreamHandlerRequest(
	t *testing.T,
	streamService AgentRunStreamService,
	method string,
	path string,
	withUser bool,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	streamHandler := NewAgentRunStreamHandler(
		streamService,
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

	recorder := newStreamCapableRecorder()
	request := httptest.NewRequest(
		method,
		path,
		nil,
	)
	engine.ServeHTTP(recorder, request)
	return recorder.ResponseRecorder
}

// streamCapableRecorder 是 SSE Handler 用例的响应写入器。
//
// 真实生产的 Gin 包装链会沿 Unwrap 落到最终的 http.ResponseWriter；它必须能
// 报告刷新错误（FlushError）并支持写出期限（SetWriteDeadline），否则 handler
// 会按冻结策略在开始前受控停止。这个测试替身把这两项能力补齐，并允许注入
// 短写、写出错误、刷新错误与"期限不支持"。
type streamCapableRecorder struct {
	*httptest.ResponseRecorder

	writeErr error

	shortWrite bool

	flushErr error

	rejectDeadline bool

	// rejectDeadlineClear 让"清除写出期限"失败。写出成功之后清除失败同样是
	// 受控停止：期限可能已在空闲等待中过期，不能继续无界写出。
	rejectDeadlineClear bool

	// failWriteOnCall / failFlushOnCall 只在**第 N 次**写出或刷新时失败，
	// 用来把故障精确打在终帧阶段，而不是让第一帧就红——第一帧红证明不了
	// "终帧没有交付"。
	failWriteOnCall int

	failFlushOnCall int

	// 实际调用次数：调用/追加次数本身就是要断言的事实，不能只看响应文本。
	writeCalls int

	flushCalls int

	deadlineSetCalls int

	deadlineClearCalls int
}

func newStreamCapableRecorder() *streamCapableRecorder {
	return &streamCapableRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (r *streamCapableRecorder) Write(data []byte) (int, error) {
	r.writeCalls++

	if r.writeErr != nil {
		return 0, r.writeErr
	}
	if r.failWriteOnCall > 0 && r.writeCalls == r.failWriteOnCall {
		return 0, errors.New("terminal frame write failed")
	}
	if r.shortWrite {
		return len(data) - 1, nil
	}
	return r.ResponseRecorder.Write(data)
}

func (r *streamCapableRecorder) FlushError() error {
	r.flushCalls++

	if r.flushErr != nil {
		return r.flushErr
	}
	if r.failFlushOnCall > 0 && r.flushCalls == r.failFlushOnCall {
		return errors.New("terminal frame flush failed")
	}
	return nil
}

func (r *streamCapableRecorder) SetWriteDeadline(deadline time.Time) error {
	if deadline.IsZero() {
		r.deadlineClearCalls++
		if r.rejectDeadlineClear {
			return http.ErrNotSupported
		}
		return nil
	}

	r.deadlineSetCalls++
	if r.rejectDeadline {
		return http.ErrNotSupported
	}
	return nil
}

const (
	handlerVisionClarification = "请补充题目里缺失的角度条件。"

	handlerVisionReupload = "图片模糊，无法辨认题干文字。"

	// handlerVisionClarificationID 是 completed 帧里携带的待处理澄清编号。
	handlerVisionClarificationID = "3d5f7a91-2c4b-4e6d-8a0f-1b2c3d4e5f60"

	// handlerVisionForbidden 是任何情况下都不允许出现在浏览器可见响应里的字段名
	// 与样例取值：来源版本、修复标记、结构化分析、来源指纹、对象键与临时地址。
	// schema_version 同时覆盖持久化模式版本的长写法。
	handlerVisionForbidden = "model_name|prompt_version|schema_version|" +
		"repaired|analysis_json|source_fingerprint|compact_projection|" +
		"combined_problem_text|transcribed_text|observations|cross_image_notes|" +
		"uncertainties|object_key|fetch_url|expires_at|sha256|presign|" +
		"https://|vision/message-image|data:image|base64"
)

func assertNoVisionLeak(t *testing.T, body string) {
	t.Helper()

	for _, forbidden := range strings.Split(handlerVisionForbidden, "|") {
		if strings.Contains(body, forbidden) {
			t.Fatalf("浏览器可见响应泄漏了 %q：%s", forbidden, body)
		}
	}
}

// TestAgentRunStreamHandler_TextOnlyCompletedFrameUnchanged 验证纯文字运行的
// completed 帧没有发生任何多余变化：三个读图字段为空时被省略。
func TestAgentRunStreamHandler_TextOnlyCompletedFrameUnchanged(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			return emit(service.AgentRunStreamEvent{
				Type:      service.AgentRunStreamEventCompleted,
				RunID:     "run-1",
				RequestID: requestID,
			})
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		true,
	)

	body := recorder.Body.String()

	expected := "event: completed\ndata: {\"run_id\":\"run-1\"," +
		"\"request_id\":\"request-stream-handler\"}\n\n"
	if !strings.Contains(body, expected) {
		t.Fatalf("纯文字 completed 帧发生变化：%q", body)
	}

	for _, key := range []string{
		"vision_status",
		"next_action",
		"prompt",
		"clarification_id",
	} {
		if strings.Contains(body, key) {
			t.Fatalf("纯文字响应不得出现 %q：%s", key, body)
		}
	}
}

// TestAgentRunStreamHandler_VisionCompletedFrameIsSafe 验证三种读图结论的
// completed 帧只带四个安全字段，整段响应体扫不到任何禁止字段。
//
// 澄清编号只在 needs_clarification 上出现：另外两种结论与纯文字一样必须
// 完全省略这个键，不能出现空字符串。
func TestAgentRunStreamHandler_VisionCompletedFrameIsSafe(t *testing.T) {
	tests := []struct {
		name            string
		status          string
		nextAction      string
		prompt          string
		clarificationID string
		wantFrame       string
	}{
		{
			name:       "sufficient 只带状态与下一步",
			status:     "sufficient",
			nextAction: "completed",
			wantFrame: "data: {\"run_id\":\"run-vision\"," +
				"\"request_id\":\"request-stream-handler\"," +
				"\"vision_status\":\"sufficient\"," +
				"\"next_action\":\"completed\"}",
		},
		{
			name:            "needs_clarification 带已验证的澄清问题与澄清编号",
			status:          "needs_clarification",
			nextAction:      "answer_image_clarification",
			prompt:          handlerVisionClarification,
			clarificationID: handlerVisionClarificationID,
			wantFrame: "data: {\"run_id\":\"run-vision\"," +
				"\"request_id\":\"request-stream-handler\"," +
				"\"vision_status\":\"needs_clarification\"," +
				"\"next_action\":\"answer_image_clarification\"," +
				"\"prompt\":\"请补充题目里缺失的角度条件。\"," +
				"\"clarification_id\":\"" + handlerVisionClarificationID + "\"}",
		},
		{
			name:       "needs_reupload 带已验证的重传原因",
			status:     "needs_reupload",
			nextAction: "reupload_images",
			prompt:     handlerVisionReupload,
			wantFrame: "data: {\"run_id\":\"run-vision\"," +
				"\"request_id\":\"request-stream-handler\"," +
				"\"vision_status\":\"needs_reupload\"," +
				"\"next_action\":\"reupload_images\"," +
				"\"prompt\":\"图片模糊，无法辨认题干文字。\"}",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			streamService := &agentRunStreamHandlerServiceFake{
				streamFunc: func(
					_ context.Context,
					_ string,
					requestID string,
					emit func(service.AgentRunStreamEvent) error,
				) error {
					for _, event := range []service.AgentRunStreamEvent{
						{
							Type:      service.AgentRunStreamEventStarted,
							RunID:     "run-vision",
							RequestID: requestID,
						},
						{
							Type:      service.AgentRunStreamEventProgress,
							RunID:     "run-vision",
							RequestID: requestID,
							Stage:     "analyzing_images",
						},
						{
							Type:         service.AgentRunStreamEventCompleted,
							RunID:        "run-vision",
							RequestID:    requestID,
							VisionStatus: test.status,
							NextAction:   test.nextAction,
							Prompt:       test.prompt,

							ClarificationID: test.clarificationID,
						},
					} {
						if err := emit(event); err != nil {
							return err
						}
					}

					return nil
				},
			}

			recorder := performAgentRunStreamHandlerRequest(
				t,
				streamService,
				http.MethodPost,
				"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
				true,
			)

			if recorder.Code != http.StatusOK {
				t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
			}

			body := recorder.Body.String()
			if !strings.Contains(body, test.wantFrame) {
				t.Fatalf("completed 帧不正确：\n期望包含 %s\n实际 %s",
					test.wantFrame, body)
			}

			if test.clarificationID == "" &&
				strings.Contains(body, "clarification_id") {
				t.Fatalf("非澄清结论不得出现澄清编号键：%s", body)
			}

			assertNoVisionLeak(t, body)
		})
	}
}

// TestAgentRunStreamHandler_ClarificationIDOmittedWhenEmpty 验证澄清结论缺少
// 编号时省略整个键，而不是发一个空字符串让客户端去调用回答接口。
func TestAgentRunStreamHandler_ClarificationIDOmittedWhenEmpty(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			return emit(service.AgentRunStreamEvent{
				Type:         service.AgentRunStreamEventCompleted,
				RunID:        "run-vision",
				RequestID:    requestID,
				VisionStatus: "needs_clarification",
				NextAction:   "answer_image_clarification",
				Prompt:       handlerVisionClarification,
			})
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		true,
	)

	body := recorder.Body.String()

	expected := "data: {\"run_id\":\"run-vision\"," +
		"\"request_id\":\"request-stream-handler\"," +
		"\"vision_status\":\"needs_clarification\"," +
		"\"next_action\":\"answer_image_clarification\"," +
		"\"prompt\":\"请补充题目里缺失的角度条件。\"}"
	if !strings.Contains(body, expected) {
		t.Fatalf("澄清帧在没有编号时发生变化：%q", body)
	}

	if strings.Contains(body, "clarification_id") {
		t.Fatalf("空编号必须省略整个键：%s", body)
	}
}

// TestAgentRunStreamHandler_ObjectStorageUnavailableIsStable 验证签名失败在建立
// SSE 之前返回固定 503，响应体里没有对象键、临时地址或底层错误文本。
func TestAgentRunStreamHandler_ObjectStorageUnavailableIsStable(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			context.Context,
			string,
			string,
			func(service.AgentRunStreamEvent) error,
		) error {
			return service.ErrAgentRunObjectStorageUnavailable
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		true,
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("预期状态码 503，实际为 %d", recorder.Code)
	}

	if strings.HasPrefix(
		recorder.Header().Get("Content-Type"),
		"text/event-stream",
	) {
		t.Fatal("预检失败不应使用 SSE Content-Type")
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.Code != "object_storage_unavailable" ||
		response.Message == "" {
		t.Fatalf("错误响应不正确：%+v", response)
	}

	assertNoVisionLeak(t, recorder.Body.String())
}

// performAgentRunStreamHandlerRequestWith 用**注入的**响应写入器执行一次请求，
// 供写出边界用例（短写、写出错误、刷新错误、期限不支持、能力缺失）使用。
func performAgentRunStreamHandlerRequestWith(
	t *testing.T,
	streamService AgentRunStreamService,
	recorder http.ResponseWriter,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	streamHandler := NewAgentRunStreamHandler(
		streamService,
		zap.NewNop(),
	)

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserID, "stream-user")
		c.Next()
	})
	engine.POST(
		"/api/v1/agent-runs/:request_id/stream",
		streamHandler.Stream,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		nil,
	)
	engine.ServeHTTP(recorder, request)

	if capable, ok := recorder.(*streamCapableRecorder); ok {
		return capable.ResponseRecorder
	}
	return nil
}

// boundedStreamServiceFake 返回一个只发两帧的服务替身：一帧 progress + 一帧 completed。
func boundedStreamServiceFake(t *testing.T) AgentRunStreamService {
	t.Helper()
	return &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			if err := emit(service.AgentRunStreamEvent{
				Type:      service.AgentRunStreamEventProgress,
				RequestID: requestID,
				Stage:     agentruntime.AgentProgressStagePlanning,
			}); err != nil {
				return err
			}
			return emit(service.AgentRunStreamEvent{
				Type:      service.AgentRunStreamEventCompleted,
				RequestID: requestID,
			})
		},
	}
}

// TestAgentRunStreamHandler_WriteBoundary 覆盖写出边界的全部受控路径。
func TestAgentRunStreamHandler_WriteBoundary(t *testing.T) {
	cases := []struct {
		name string

		mutate func(*streamCapableRecorder)

		expectCompleted bool
	}{
		{
			name:            "成功对照：整帧写出且刷新可观察",
			mutate:          func(*streamCapableRecorder) {},
			expectCompleted: true,
		},
		{
			name:   "短写：连接已坏，停止且不再追加帧",
			mutate: func(r *streamCapableRecorder) { r.shortWrite = true },
		},
		{
			name:   "写出错误：停止且不再追加帧",
			mutate: func(r *streamCapableRecorder) { r.writeErr = errors.New("broken pipe") },
		},
		{
			name:   "刷新错误：可观察，不再追加帧",
			mutate: func(r *streamCapableRecorder) { r.flushErr = errors.New("flush failed") },
		},
		{
			name:   "期限不支持：受控停止，不宣称有界",
			mutate: func(r *streamCapableRecorder) { r.rejectDeadline = true },
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := newStreamCapableRecorder()
			testCase.mutate(recorder)

			body := performAgentRunStreamHandlerRequestWith(
				t,
				boundedStreamServiceFake(t),
				recorder,
			)

			hasCompleted := strings.Contains(body.Body.String(), "event: completed")
			if testCase.expectCompleted && !hasCompleted {
				t.Fatalf("成功对照必须写出 completed：%q", body.Body.String())
			}
			if !testCase.expectCompleted && hasCompleted {
				t.Fatalf("写出失败后不得出现 completed：%q", body.Body.String())
			}
		})
	}
}

// TestAgentRunStreamHandler_MissingFlushCapabilityStopsBeforeStreaming 断言缺少
// 可观察刷新能力时**在开始之前**受控停止（固定 500），而不是无界继续写出。
func TestAgentRunStreamHandler_MissingFlushCapabilityStopsBeforeStreaming(t *testing.T) {
	// 普通 recorder：没有 FlushError，也没有可设置的写出期限。
	plain := httptest.NewRecorder()
	performAgentRunStreamHandlerRequestWith(
		t,
		boundedStreamServiceFake(t),
		plain,
	)

	if plain.Code != http.StatusInternalServerError {
		t.Fatalf("缺少可观察刷新能力必须受控停止（500），实际 %d", plain.Code)
	}
	if strings.Contains(plain.Body.String(), "event: ") {
		t.Fatal("受控停止后不得写出任何 SSE 帧")
	}
	if !strings.Contains(plain.Body.String(), "streaming_unsupported") {
		t.Fatalf("必须给出固定错误码：%q", plain.Body.String())
	}
}

// ---------------------------------------------------------------------------
// 任务 15 补修：终帧阶段的写出边界、预检错误映射与真实期限归因
// ---------------------------------------------------------------------------

// TestAgentRunStreamHandler_TerminalFrameStageFailure 把故障精确打在**终帧
// 阶段**，并断言真实的写出/刷新/期限调用次数。
//
// 这里还有一条不能含糊的纪律：**已经写出的字节不可撤回**。断言只针对"之后
// 有没有再追加帧"和"有没有把终态当成已交付"，绝不假装先前写出的字节没发生。
func TestAgentRunStreamHandler_TerminalFrameStageFailure(t *testing.T) {
	cases := []struct {
		name string

		mutate func(*streamCapableRecorder)

		// 本次运行**实际**发生的写出调用次数。
		wantWriteCalls int

		// 本次运行**实际**发生的刷新调用次数。
		wantFlushCalls int

		// 期望的期限清除调用次数。
		wantDeadlineClearCalls int

		// 首帧（progress）的字节是否已经写出。
		wantProgressBytes bool

		// 终帧（completed）的字节是否已经写出。
		wantCompletedBytes bool
	}{
		{
			name:                   "成功对照：两帧都写出并刷新",
			mutate:                 func(*streamCapableRecorder) {},
			wantWriteCalls:         2,
			wantFlushCalls:         2,
			wantDeadlineClearCalls: 2,
			wantProgressBytes:      true,
			wantCompletedBytes:     true,
		},
		{
			name:                   "终帧写出失败：首帧已写出且不可撤回，终帧不交付",
			mutate:                 func(r *streamCapableRecorder) { r.failWriteOnCall = 2 },
			wantWriteCalls:         2,
			wantFlushCalls:         1,
			wantDeadlineClearCalls: 1,
			wantProgressBytes:      true,
			wantCompletedBytes:     false,
		},
		{
			name:                   "终帧刷新失败：字节已写出但不算已交付",
			mutate:                 func(r *streamCapableRecorder) { r.failFlushOnCall = 2 },
			wantWriteCalls:         2,
			wantFlushCalls:         2,
			wantDeadlineClearCalls: 1,
			wantProgressBytes:      true,
			wantCompletedBytes:     true,
		},
		{
			name:                   "期限清除失败：首帧已写出但按受控停止终止",
			mutate:                 func(r *streamCapableRecorder) { r.rejectDeadlineClear = true },
			wantWriteCalls:         1,
			wantFlushCalls:         1,
			wantDeadlineClearCalls: 1,
			wantProgressBytes:      true,
			wantCompletedBytes:     false,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := newStreamCapableRecorder()
			testCase.mutate(recorder)

			body := performAgentRunStreamHandlerRequestWith(
				t,
				boundedStreamServiceFake(t),
				recorder,
			)
			if body == nil {
				t.Fatal("测试替身必须能拿到响应记录器")
			}

			if recorder.writeCalls != testCase.wantWriteCalls {
				t.Fatalf(
					"写出调用次数不符：期望 %d，实际 %d",
					testCase.wantWriteCalls,
					recorder.writeCalls,
				)
			}
			if recorder.flushCalls != testCase.wantFlushCalls {
				t.Fatalf(
					"刷新调用次数不符：期望 %d，实际 %d",
					testCase.wantFlushCalls,
					recorder.flushCalls,
				)
			}
			if recorder.deadlineClearCalls != testCase.wantDeadlineClearCalls {
				t.Fatalf(
					"期限清除次数不符：期望 %d，实际 %d",
					testCase.wantDeadlineClearCalls,
					recorder.deadlineClearCalls,
				)
			}

			text := body.Body.String()
			if got := strings.Contains(text, "event: progress"); got != testCase.wantProgressBytes {
				t.Fatalf("progress 帧写出情况不符（期望 %v）：%q", testCase.wantProgressBytes, text)
			}
			if got := strings.Contains(text, "event: completed"); got != testCase.wantCompletedBytes {
				t.Fatalf("completed 帧写出情况不符（期望 %v）：%q", testCase.wantCompletedBytes, text)
			}
		})
	}
}

// TestAgentRunStreamHandler_PreflightErrorMapping 断言**建立 SSE 之前**的失败
// 走固定 HTTP 映射：同一批哨兵错误在创建入口与流式入口上呈现同一种含义。
func TestAgentRunStreamHandler_PreflightErrorMapping(t *testing.T) {
	cases := []struct {
		name string

		streamErr error

		wantStatus int

		wantCode string

		wantRetryAfter string
	}{
		{
			name:       "双路径不可用",
			streamErr:  service.ErrDualPathUnavailable,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "dual_path_unavailable",
		},
		{
			name:       "提交结果未知",
			streamErr:  repository.ErrAgentRunCommitOutcomeUnknown,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "run_outcome_unknown",
		},
		{
			name:       "补问来源不可用",
			streamErr:  repository.ErrClarificationSourceInvalid,
			wantStatus: http.StatusNotFound,
			wantCode:   "clarification_source_unavailable",
		},
		{
			name:       "补问链成环",
			streamErr:  repository.ErrClarificationChainCycle,
			wantStatus: http.StatusBadRequest,
			wantCode:   "clarification_chain_cycle",
		},
		{
			name:       "补问链过深",
			streamErr:  repository.ErrClarificationChainTooDeep,
			wantStatus: http.StatusBadRequest,
			wantCode:   "clarification_chain_too_deep",
		},
		{
			name:       "补问链超出上下文",
			streamErr:  repository.ErrClarificationChainOutOfContext,
			wantStatus: http.StatusBadRequest,
			wantCode:   "clarification_chain_out_of_context",
		},
		{
			name:           "创建串行点等待超时",
			streamErr:      repository.ErrAgentRunAdmissionTimeout,
			wantStatus:     http.StatusServiceUnavailable,
			wantCode:       "agent_run_admission_timeout",
			wantRetryAfter: "1",
		},
		{
			name:       "回答模式非法",
			streamErr:  service.ErrInvalidAnswerMode,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_answer_mode",
		},
		{
			name:       "来源运行编号非法",
			streamErr:  service.ErrInvalidSourceRunID,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_source_run_id",
		},
		{
			name:       "未分类错误对照",
			streamErr:  errors.New("unclassified"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			streamService := &agentRunStreamHandlerServiceFake{
				streamFunc: func(
					context.Context,
					string,
					string,
					func(service.AgentRunStreamEvent) error,
				) error {
					return testCase.streamErr
				},
			}

			recorder := performAgentRunStreamHandlerRequest(
				t,
				streamService,
				http.MethodPost,
				"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
				true,
			)

			if recorder.Code != testCase.wantStatus {
				t.Fatalf(
					"状态码不符：期望 %d，实际 %d（%s）",
					testCase.wantStatus,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var payload struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("预检失败必须返回 JSON 错误体：%v", err)
			}
			if payload.Code != testCase.wantCode {
				t.Fatalf("错误码不符：期望 %q，实际 %q", testCase.wantCode, payload.Code)
			}

			if got := recorder.Header().Get("Retry-After"); got != testCase.wantRetryAfter {
				t.Fatalf("Retry-After 不符：期望 %q，实际 %q", testCase.wantRetryAfter, got)
			}
			if strings.Contains(recorder.Body.String(), "event: ") {
				t.Fatal("预检失败不得写出任何 SSE 帧")
			}
		})
	}
}

// TestAgentRunStreamHandler_StartedThenPreflightClassErrorStaysSSE 断言状态一旦
// 进入流式（已写出响应头），同一批哨兵错误**只能**以 SSE 错误帧呈现，HTTP 状态
// 不再改变。
func TestAgentRunStreamHandler_StartedThenPreflightClassErrorStaysSSE(t *testing.T) {
	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			if err := emit(service.AgentRunStreamEvent{
				Type:      service.AgentRunStreamEventStarted,
				RunID:     "run-1",
				RequestID: requestID,
			}); err != nil {
				return err
			}

			return service.ErrDualPathUnavailable
		},
	}

	recorder := performAgentRunStreamHandlerRequest(
		t,
		streamService,
		http.MethodPost,
		"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("已开始流式后状态码不得改变，实际 %d", recorder.Code)
	}

	body := recorder.Body.String()
	if !strings.Contains(body, "event: started") {
		t.Fatalf("必须已经写出 started：%q", body)
	}
	if !strings.Contains(body, "event: error") ||
		!strings.Contains(body, "dual_path_unavailable") {
		t.Fatalf("已开始流式后必须以 SSE 错误帧呈现：%q", body)
	}
	if strings.Contains(body, `"code":"dual_path_unavailable"`) &&
		strings.Contains(body, "Content-Type: application/json") {
		t.Fatal("已开始流式后不得改写为 JSON 错误体")
	}
}

// TestAgentRunStreamHandler_SlowConsumerErrorIsADeadline 用真实 socket 制造背压，
// 并断言拿到的确实是**期限**错误，而不是随便一个非空错误；同时保留正常消费者的
// 对照，证明期限只在背压成立时才触发。
func TestAgentRunStreamHandler_SlowConsumerErrorIsADeadline(t *testing.T) {
	restore := streamWriteDeadline
	streamWriteDeadline = 150 * time.Millisecond
	t.Cleanup(func() { streamWriteDeadline = restore })

	const frameCount = 400

	emitErr := make(chan error, 1)

	streamService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			// 每帧 8 KiB、共 3.2 MB：远超内核发送缓冲，必然形成真实背压。
			payload := strings.Repeat("x", 8*1024)
			for index := 0; index < frameCount; index++ {
				if err := emit(service.AgentRunStreamEvent{
					Type:      service.AgentRunStreamEventProgress,
					RequestID: requestID,
					Stage:     agentruntime.AgentProgressStagePlanning,
					Content:   payload,
				}); err != nil {
					emitErr <- err
					return nil
				}
			}
			return nil
		},
	}

	gin.SetMode(gin.TestMode)
	streamHandler := NewAgentRunStreamHandler(
		streamService,
		zap.NewNop(),
	)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserID, "stream-user")
		c.Next()
	})
	engine.POST(
		"/api/v1/agent-runs/:request_id/stream",
		streamHandler.Stream,
	)

	server := httptest.NewServer(engine)
	defer server.Close()

	// ① 慢消费者：**不读正文**，让内核缓冲填满。
	slowResponse, err := http.Post(
		server.URL+"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatalf("建立慢消费者请求失败：%v", err)
	}
	defer func() {
		_ = slowResponse.Body.Close()
	}()

	select {
	case writeErr := <-emitErr:
		if writeErr == nil {
			t.Fatal("期限到期时写出必须失败")
		}
		if !errors.Is(writeErr, os.ErrDeadlineExceeded) &&
			!isTimeoutError(writeErr) {
			t.Fatalf("慢消费者必须触发**期限**错误，实际 %T: %v", writeErr, writeErr)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("慢消费者必须触发写出期限错误（背压未形成或期限未生效）")
	}

	// ② 正常消费者对照：持续读取正文，不得出现期限错误。
	emitErrControl := make(chan error, 1)
	controlService := &agentRunStreamHandlerServiceFake{
		streamFunc: func(
			_ context.Context,
			_ string,
			requestID string,
			emit func(service.AgentRunStreamEvent) error,
		) error {
			payload := strings.Repeat("x", 8*1024)
			for index := 0; index < frameCount; index++ {
				if err := emit(service.AgentRunStreamEvent{
					Type:      service.AgentRunStreamEventProgress,
					RequestID: requestID,
					Stage:     agentruntime.AgentProgressStagePlanning,
					Content:   payload,
				}); err != nil {
					emitErrControl <- err
					return nil
				}
			}
			emitErrControl <- nil
			return nil
		},
	}

	controlHandler := NewAgentRunStreamHandler(controlService, zap.NewNop())
	controlEngine := gin.New()
	controlEngine.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserID, "stream-user")
		c.Next()
	})
	controlEngine.POST(
		"/api/v1/agent-runs/:request_id/stream",
		controlHandler.Stream,
	)

	controlServer := httptest.NewServer(controlEngine)
	defer controlServer.Close()

	controlResponse, err := http.Post(
		controlServer.URL+"/api/v1/agent-runs/"+agentRunStreamHandlerRequestID+"/stream",
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatalf("建立正常消费者请求失败：%v", err)
	}
	defer func() {
		_ = controlResponse.Body.Close()
	}()

	consumed, err := io.Copy(io.Discard, controlResponse.Body)
	if err != nil {
		t.Fatalf("正常消费者读取正文失败：%v", err)
	}
	if consumed == 0 {
		t.Fatal("正常消费者必须读到正文")
	}

	select {
	case controlErr := <-emitErrControl:
		if controlErr != nil {
			t.Fatalf("正常消费者不得触发写出错误：%v", controlErr)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("正常消费者必须在有界时间内完成")
	}
}

// isTimeoutError 判断错误是否携带"超时"语义。
func isTimeoutError(err error) bool {
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) {
		return timeout.Timeout()
	}
	return false
}

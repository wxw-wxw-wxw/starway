package handler

import (
	"context"           // 为旁路 Handler 测试提供请求上下文。
	"encoding/json"     // 构造并解析旁路 JSON 请求和响应。
	"net/http"          // 断言旁路接口返回的状态码。
	"net/http/httptest" // 在内存中执行 Gin Handler。
	"strings"           // 构造内存 HTTP 请求体。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造旁路线程和运行时间字段。

	"github.com/gin-gonic/gin" // 创建旁路接口测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造旁路线程、轮次和运行模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言准入失败映射。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造旁路仓储返回值和错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现旁路 Handler 所需业务接口。
)

const (
	sideHandlerUserID = "11111111-1111-1111-1111-111111111111"

	sideHandlerConversationID = "22222222-2222-2222-2222-222222222222"

	sideHandlerAnchorID = "33333333-3333-3333-3333-333333333333"

	sideHandlerThreadID = "44444444-4444-4444-4444-444444444444"

	sideHandlerInteractionID = "55555555-5555-5555-5555-555555555555"
)

type sideHandlerFakeService struct {
	thread *model.SideThread

	threadCreated bool

	threadPage *service.SideThreadPage

	created *repository.CreatedSideInteraction

	interaction *repository.SideInteractionRun

	interactionPage *service.SideInteractionPage

	err error

	operation string

	receivedConversationID string

	receivedThreadID string

	receivedInteractionID string

	receivedRequestID string

	receivedMemorySearchMode string

	receivedRetryMemorySearchMode string

	receivedAnchorMessageID string
}

func (f *sideHandlerFakeService) CreateThread(ctx context.Context, userID string, input service.CreateSideThreadInput) (*model.SideThread, bool, error) {
	f.operation = "create_thread"
	f.receivedConversationID = input.ConversationID
	if f.err != nil {
		return nil, false, f.err
	}
	return f.thread, f.threadCreated, nil
}

func (f *sideHandlerFakeService) CreateReviewThread(ctx context.Context, userID string, input service.CreateReviewSideThreadInput) (*model.SideThread, bool, error) {
	f.operation = "create_review_thread"
	f.receivedConversationID = input.SessionID
	f.receivedAnchorMessageID = input.ItemID
	if f.err != nil {
		return nil, false, f.err
	}
	return f.thread, f.threadCreated, nil
}

func (f *sideHandlerFakeService) GetThread(ctx context.Context, userID, threadID string) (*model.SideThread, error) {
	f.operation = "get_thread"
	f.receivedThreadID = threadID
	if f.err != nil {
		return nil, f.err
	}
	return f.thread, nil
}

func (f *sideHandlerFakeService) ListThreads(ctx context.Context, userID, conversationID string, limit, offset int) (*service.SideThreadPage, error) {
	f.operation = "list_threads"
	f.receivedConversationID = conversationID
	if f.err != nil {
		return nil, f.err
	}
	return f.threadPage, nil
}

func (f *sideHandlerFakeService) DeleteThread(ctx context.Context, userID, threadID string, expectedVersion int) (*model.SideThread, error) {
	f.operation = "delete_thread"
	f.receivedThreadID = threadID
	if f.err != nil {
		return nil, f.err
	}
	return f.thread, nil
}

func (f *sideHandlerFakeService) CreateInteraction(ctx context.Context, userID, threadID string, input service.CreateSideInteractionInput) (*repository.CreatedSideInteraction, error) {
	f.operation = "create_interaction"
	f.receivedThreadID = threadID
	f.receivedRequestID = input.RequestID
	f.receivedMemorySearchMode = input.MemorySearchMode
	if f.err != nil {
		return nil, f.err
	}
	return f.created, nil
}

func (f *sideHandlerFakeService) GetInteraction(ctx context.Context, userID, interactionID string) (*repository.SideInteractionRun, error) {
	f.operation = "get_interaction"
	f.receivedInteractionID = interactionID
	if f.err != nil {
		return nil, f.err
	}
	return f.interaction, nil
}

func (f *sideHandlerFakeService) ListInteractions(ctx context.Context, userID, threadID string, limit, offset int) (*service.SideInteractionPage, error) {
	f.operation = "list_interactions"
	f.receivedThreadID = threadID
	if f.err != nil {
		return nil, f.err
	}
	return f.interactionPage, nil
}

func (f *sideHandlerFakeService) RetryInteraction(ctx context.Context, userID, parentRequestID string, input service.RetrySideInteractionInput) (*repository.SideInteractionRun, error) {
	f.operation = "retry_interaction"
	f.receivedRequestID = parentRequestID
	f.receivedRetryMemorySearchMode = input.MemorySearchMode
	if f.err != nil {
		return nil, f.err
	}
	return f.interaction, nil
}

func newSideHandlerFakeService() *sideHandlerFakeService {
	now := time.Date(2026, time.September, 10, 1, 2, 3, 0, time.UTC)
	thread := &model.SideThread{ID: sideHandlerThreadID, ConversationID: sideHandlerConversationID, AnchorMessageID: sideHandlerAnchorID, NextTurnNumber: 2, Version: 1, CreatedAt: now, UpdatedAt: now}
	sideInteractionID := sideHandlerInteractionID
	run := model.AgentRun{ID: "66666666-6666-4666-8666-666666666666", ConversationID: sideHandlerConversationID, Mode: model.AgentRunModeSide, SideInteractionID: &sideInteractionID, RequestID: "side-request", Status: model.AgentRunStatusPending, Version: 1, CreatedAt: now, UpdatedAt: now}
	interaction := model.SideInteraction{ID: sideHandlerInteractionID, SideThreadID: sideHandlerThreadID, TurnNumber: 1, QuestionContent: "解释公式", AnswerContent: "", Version: 1, CreatedAt: now, UpdatedAt: now}
	return &sideHandlerFakeService{
		thread:          thread,
		threadCreated:   true,
		threadPage:      &service.SideThreadPage{Items: []model.SideThread{*thread}, Limit: 20, Offset: 0, Total: 1},
		created:         &repository.CreatedSideInteraction{Thread: *thread, Interaction: interaction, Run: run},
		interaction:     &repository.SideInteractionRun{Interaction: interaction, LatestRun: &run},
		interactionPage: &service.SideInteractionPage{Items: []repository.SideInteractionRun{{Interaction: interaction, LatestRun: &run}}, Limit: 20, Offset: 0, Total: 1},
	}
}

func setupSideHandlerRouter(handler *SideInteractionHandler, operation string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserID, sideHandlerUserID)
		c.Next()
	})
	switch operation {
	case "create_thread":
		engine.POST("/conversations/:conversation_id/side-threads", handler.CreateThread)
	case "create_review_thread":
		engine.POST("/me/review-sessions/:session_id/items/:item_id/side-threads", handler.CreateReviewThread)
	case "list_threads":
		engine.GET("/conversations/:conversation_id/side-threads", handler.ListThreads)
	case "get_thread":
		engine.GET("/side-threads/:side_thread_id", handler.GetThread)
	case "delete_thread":
		engine.DELETE("/side-threads/:side_thread_id", handler.DeleteThread)
	case "create_interaction":
		engine.POST("/side-threads/:side_thread_id/interactions", handler.CreateInteraction)
	case "list_interactions":
		engine.GET("/side-threads/:side_thread_id/interactions", handler.ListInteractions)
	case "get_interaction":
		engine.GET("/side-interactions/:interaction_id", handler.GetInteraction)
	case "retry_interaction":
		engine.POST("/agent-runs/:request_id/side-retries", handler.RetryInteraction)
	}
	return engine
}

func performSideHandlerRequest(t *testing.T, handler *SideInteractionHandler, operation, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	engine := setupSideHandlerRouter(handler, operation)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestSideInteractionHandler_CreateThreadAndIdempotenceStatus(t *testing.T) {
	fake := newSideHandlerFakeService()
	handler := NewSideInteractionHandler(fake, zap.NewNop())
	recorder := performSideHandlerRequest(t, handler, "create_thread", http.MethodPost, "/conversations/"+sideHandlerConversationID+"/side-threads", `{"anchor_message_id":"`+sideHandlerAnchorID+`"}`)
	if recorder.Code != http.StatusCreated || fake.operation != "create_thread" {
		t.Fatalf("首次创建旁路线程响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	fake.threadCreated = false
	recorder = performSideHandlerRequest(t, handler, "create_thread", http.MethodPost, "/conversations/"+sideHandlerConversationID+"/side-threads", `{"anchor_message_id":"`+sideHandlerAnchorID+`"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("幂等取得旁路线程应返回 200，实际为 %d", recorder.Code)
	}
}

func TestSideInteractionHandler_CreateReviewThreadStatusAndParams(t *testing.T) {
	fake := newSideHandlerFakeService()
	handler := NewSideInteractionHandler(fake, zap.NewNop())
	path := "/me/review-sessions/" + sideHandlerConversationID + "/items/" + sideHandlerAnchorID + "/side-threads"
	recorder := performSideHandlerRequest(t, handler, "create_review_thread", http.MethodPost, path, "")
	if recorder.Code != http.StatusCreated ||
		fake.operation != "create_review_thread" ||
		fake.receivedConversationID != sideHandlerConversationID ||
		fake.receivedAnchorMessageID != sideHandlerAnchorID {
		t.Fatalf(
			"受控复习追问入口没有按路径解析会话与题目：%d %s %+v",
			recorder.Code,
			recorder.Body.String(),
			fake,
		)
	}

	// 已有线程时同一个入口必须返回 200，客户端据此区分新建与复用。
	fake.threadCreated = false
	recorder = performSideHandlerRequest(t, handler, "create_review_thread", http.MethodPost, path, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("复用复习追问线程应返回 200，实际为 %d", recorder.Code)
	}
}

func TestSideInteractionHandler_CreateReviewThreadErrorMapping(t *testing.T) {
	path := "/me/review-sessions/" + sideHandlerConversationID + "/items/" + sideHandlerAnchorID + "/side-threads"
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "复习会话编号非法",
			err:        service.ErrInvalidReviewSessionID,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_review_session_id",
		},
		{
			name:       "复习题目编号非法",
			err:        service.ErrInvalidReviewItemID,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_review_item_id",
		},
		{
			name:       "复习未结算",
			err:        repository.ErrSideReviewNotSettled,
			wantStatus: http.StatusConflict,
			wantCode:   "side_review_not_settled",
		},
		{
			name:       "复习或题目不存在",
			err:        repository.ErrConversationNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "side_resource_not_found",
		},
		{
			name:       "反馈还没有写回",
			err:        repository.ErrSideAnchorNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "side_resource_not_found",
		},
		{
			name:       "停用用户",
			err:        service.ErrUserDisabled,
			wantStatus: http.StatusForbidden,
			wantCode:   "user_disabled",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newSideHandlerFakeService()
			fake.err = test.err

			handler := NewSideInteractionHandler(fake, zap.NewNop())
			recorder := performSideHandlerRequest(
				t,
				handler,
				"create_review_thread",
				http.MethodPost,
				path,
				"",
			)
			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != test.wantStatus ||
				response.Code != test.wantCode ||
				fake.operation != "create_review_thread" {
				t.Fatalf(
					"复习追问错误映射不正确：%d %+v",
					recorder.Code,
					response,
				)
			}
		})
	}
}

func TestSideInteractionHandler_Resources(t *testing.T) {
	tests := []struct {
		name       string
		operation  string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{name: "线程列表", operation: "list_threads", method: http.MethodGet, path: "/conversations/" + sideHandlerConversationID + "/side-threads?limit=10&offset=1", wantStatus: http.StatusOK},
		{name: "线程详情", operation: "get_thread", method: http.MethodGet, path: "/side-threads/" + sideHandlerThreadID, wantStatus: http.StatusOK},
		{name: "线程删除", operation: "delete_thread", method: http.MethodDelete, path: "/side-threads/" + sideHandlerThreadID, body: `{"expected_version":1}`, wantStatus: http.StatusOK},
		{name: "创建旁路轮次", operation: "create_interaction", method: http.MethodPost, path: "/side-threads/" + sideHandlerThreadID + "/interactions", body: `{"request_id":"side-request","content":"解释公式","memory_search_mode":"force"}`, wantStatus: http.StatusAccepted},
		{name: "轮次列表", operation: "list_interactions", method: http.MethodGet, path: "/side-threads/" + sideHandlerThreadID + "/interactions", wantStatus: http.StatusOK},
		{name: "轮次详情", operation: "get_interaction", method: http.MethodGet, path: "/side-interactions/" + sideHandlerInteractionID, wantStatus: http.StatusOK},
		{name: "旁路重试", operation: "retry_interaction", method: http.MethodPost, path: "/agent-runs/parent-request/side-retries", body: `{"request_id":"retry-request","memory_search_mode":"off"}`, wantStatus: http.StatusAccepted},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newSideHandlerFakeService()
			handler := NewSideInteractionHandler(fake, zap.NewNop())
			recorder := performSideHandlerRequest(t, handler, test.operation, test.method, test.path, test.body)
			if recorder.Code != test.wantStatus || fake.operation != test.operation {
				t.Fatalf("旁路 %s 响应或调用不正确：%d %s", test.operation, recorder.Code, recorder.Body.String())
			}
			if test.operation == "create_interaction" &&
				fake.receivedMemorySearchMode != "force" {
				t.Fatalf("创建旁路轮次未传递记忆模式：%q", fake.receivedMemorySearchMode)
			}
			if test.operation == "retry_interaction" &&
				fake.receivedRetryMemorySearchMode != "off" {
				t.Fatalf("旁路重试未传递记忆模式：%q", fake.receivedRetryMemorySearchMode)
			}
		})
	}
}

func TestSideInteractionHandler_InvalidRequestAndErrorMapping(t *testing.T) {
	fake := newSideHandlerFakeService()
	handler := NewSideInteractionHandler(fake, zap.NewNop())
	fake.err = service.ErrInvalidSideThreadID
	recorder := performSideHandlerRequest(t, handler, "create_interaction", http.MethodPost, "/side-threads/invalid/interactions", `{}`)
	if recorder.Code != http.StatusBadRequest || fake.operation != "create_interaction" {
		t.Fatal("旁路线程编号错误应映射为 400")
	}
	fake.err = repository.ErrSideThreadActiveRunConflict
	recorder = performSideHandlerRequest(t, handler, "create_interaction", http.MethodPost, "/side-threads/"+sideHandlerThreadID+"/interactions", `{"request_id":"request","content":"问题"}`)
	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusConflict || response.Code != "side_active_run_conflict" {
		t.Fatalf("活跃旁路冲突映射不正确：%d %+v", recorder.Code, response)
	}
	fake.err = service.ErrInvalidSideQuestion
	recorder = performSideHandlerRequest(t, handler, "create_interaction", http.MethodPost, "/side-threads/"+sideHandlerThreadID+"/interactions", `{"request_id":"request","content":"问题"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatal("问题校验错误应返回 400")
	}
	fake.err = service.ErrInvalidMemorySearchMode
	recorder = performSideHandlerRequest(t, handler, "create_interaction", http.MethodPost, "/side-threads/"+sideHandlerThreadID+"/interactions", `{"request_id":"request","content":"问题","memory_search_mode":"invalid"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("记忆检索模式校验错误应返回 400：%d %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "invalid_memory_search_mode" {
		t.Fatalf("记忆检索模式错误码不正确：%+v", response)
	}
}

// TestSideInteractionHandler_RateLimitResponses 确认新旁路提问与旁路主动重试把 AI
// 准入失败映射成 429/503，父资源与业务错误仍按原样映射。
func TestSideInteractionHandler_RateLimitResponses(t *testing.T) {
	testCases := []struct {
		name string

		operation string

		path string

		body string

		err error

		expectedStatus int

		expectedCode string

		expectedRetryAfter string
	}{
		{
			name: "新旁路提问额度耗尽",

			operation: "create_interaction",

			path: "/side-threads/" + sideHandlerThreadID + "/interactions",

			body: `{"request_id":"side-ask-request","content":"请解释准入顺序"}`,

			err: ratelimit.NewRateLimitedError(45),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "45",
		},
		{
			name: "新旁路提问限流不可用",

			operation: "create_interaction",

			path: "/side-threads/" + sideHandlerThreadID + "/interactions",

			body: `{"request_id":"side-ask-request","content":"请解释准入顺序"}`,

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
		{
			name: "旁路主动重试额度耗尽",

			operation: "retry_interaction",

			path: "/agent-runs/parent-request/side-retries",

			body: `{"request_id":"side-retry-request"}`,

			err: ratelimit.NewRateLimitedError(12),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "12",
		},
		{
			name: "旁路主动重试限流不可用",

			operation: "retry_interaction",

			path: "/agent-runs/parent-request/side-retries",

			body: `{"request_id":"side-retry-request"}`,

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
		{
			name: "父运行不可见仍按原样映射",

			operation: "retry_interaction",

			path: "/agent-runs/parent-request/side-retries",

			body: `{"request_id":"side-retry-request"}`,

			err: repository.ErrAgentRunNotFound,

			expectedStatus: http.StatusNotFound,

			expectedCode: "side_resource_not_found",
		},
		{
			name: "旁路重试业务冲突仍按原样映射",

			operation: "retry_interaction",

			path: "/agent-runs/parent-request/side-retries",

			body: `{"request_id":"side-retry-request"}`,

			err: repository.ErrSideRetryNotAllowed,

			expectedStatus: http.StatusConflict,

			expectedCode: "side_retry_not_allowed",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			serviceFake := newSideHandlerFakeService()
			handler := NewSideInteractionHandler(serviceFake, zap.NewNop())
			serviceFake.err = testCase.err

			recorder := performSideHandlerRequest(
				t,
				handler,
				testCase.operation,
				http.MethodPost,
				testCase.path,
				testCase.body,
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d：%s",
					recorder.Code,
					testCase.expectedStatus,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != testCase.expectedCode {
				t.Fatalf("错误码 = %q，期望 %q", response.Code, testCase.expectedCode)
			}
			if recorder.Header().Get("Retry-After") != testCase.expectedRetryAfter {
				t.Fatalf(
					"Retry-After = %q，期望 %q",
					recorder.Header().Get("Retry-After"),
					testCase.expectedRetryAfter,
				)
			}
		})
	}
}

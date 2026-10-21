package handler

import (
	"context"           // 为复习计划 Handler 假服务提供上下文参数。
	"encoding/json"     // 检查列表、计划和自评 DTO。
	"errors"            // 注入服务与仓储错误并检查响应状态。
	"net/http"          // 断言复习计划接口的 HTTP 状态码。
	"net/http/httptest" // 在内存中运行 Gin Handler。
	"strings"           // 构造 JSON 请求体并检查响应字段。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造复习计划的排期时间。

	"github.com/gin-gonic/gin" // 创建复习计划测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 设置认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造复习计划测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储分页结果和错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现 Handler 假业务服务。
)

const (
	reviewPlanHandlerUserID          = "11111111-1111-1111-1111-111111111111"
	reviewPlanHandlerEventID         = "22222222-2222-2222-2222-222222222222"
	reviewPlanHandlerPlanID          = "33333333-3333-3333-3333-333333333333"
	reviewPlanHandlerKnowledgePoint  = "44444444-4444-4444-4444-444444444444"
	reviewPlanHandlerAssessmentEvent = "55555555-5555-5555-5555-555555555555"
)

type reviewPlanHandlerFakeService struct {
	decisionResult *repository.ReviewDecisionResult
	decisionErr    error

	page *repository.ReviewPlanListPage
	err  error

	plan    *model.ReviewPlan
	planErr error

	deleteErr error

	operation string

	receivedUserID  string
	receivedEventID string
	receivedPlanID  string
	receivedVersion int

	receivedDecision service.DecideReviewInput

	receivedListInput service.ListReviewPlansInput

	receivedDueInput service.ListDueReviewPlansInput
}

func (f *reviewPlanHandlerFakeService) DecideReview(
	ctx context.Context,
	userID string,
	eventID string,
	input service.DecideReviewInput,
) (*repository.ReviewDecisionResult, error) {
	f.operation = "decide_review"
	f.receivedUserID = userID
	f.receivedEventID = eventID
	f.receivedDecision = input
	return f.decisionResult, f.decisionErr
}

func (f *reviewPlanHandlerFakeService) ListReviewPlans(
	ctx context.Context,
	userID string,
	input service.ListReviewPlansInput,
) (*repository.ReviewPlanListPage, error) {
	f.operation = "list"
	f.receivedUserID = userID
	f.receivedListInput = input
	return f.page, f.err
}

func (f *reviewPlanHandlerFakeService) ListDueReviewPlans(
	ctx context.Context,
	userID string,
	input service.ListDueReviewPlansInput,
) (*repository.ReviewPlanListPage, error) {
	f.operation = "list_due"
	f.receivedUserID = userID
	f.receivedDueInput = input
	return f.page, f.err
}

func (f *reviewPlanHandlerFakeService) GetReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
) (*model.ReviewPlan, error) {
	f.operation = "get"
	f.receivedUserID = userID
	f.receivedPlanID = planID
	return f.plan, f.planErr
}

func (f *reviewPlanHandlerFakeService) PauseReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	return f.captureLifecycle("pause", userID, planID, expectedVersion)
}

func (f *reviewPlanHandlerFakeService) ResumeReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	return f.captureLifecycle("resume", userID, planID, expectedVersion)
}

func (f *reviewPlanHandlerFakeService) SnoozeReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	return f.captureLifecycle("snooze", userID, planID, expectedVersion)
}

func (f *reviewPlanHandlerFakeService) DeleteReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) error {
	f.operation = "delete"
	f.receivedUserID = userID
	f.receivedPlanID = planID
	f.receivedVersion = expectedVersion
	return f.deleteErr
}

func (f *reviewPlanHandlerFakeService) captureLifecycle(
	operation string,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	f.operation = operation
	f.receivedUserID = userID
	f.receivedPlanID = planID
	f.receivedVersion = expectedVersion
	return f.plan, f.planErr
}

func newReviewPlanHandlerFixture() (
	*ReviewPlanHandler,
	*reviewPlanHandlerFakeService,
) {
	nextReviewAt := time.Date(2026, time.September, 16, 9, 0, 0, 0, time.UTC)
	plan := &model.ReviewPlan{
		ID:                           reviewPlanHandlerPlanID,
		UserID:                       reviewPlanHandlerUserID,
		KnowledgePointID:             reviewPlanHandlerKnowledgePoint,
		Stage:                        model.ReviewPlanStageInitialMastery,
		Status:                       model.ReviewPlanStatusActive,
		NextReviewAt:                 nextReviewAt,
		CreatedFromLearningEventID:   reviewPlanHandlerStringPointer(reviewPlanHandlerEventID),
		LatestTriggerLearningEventID: reviewPlanHandlerStringPointer(reviewPlanHandlerEventID),
		Version:                      2,
		CreatedAt:                    nextReviewAt.Add(-24 * time.Hour),
		UpdatedAt:                    nextReviewAt.Add(-time.Hour),
	}

	serviceFake := &reviewPlanHandlerFakeService{
		plan: plan,
		page: &repository.ReviewPlanListPage{
			Items:   []model.ReviewPlan{*plan},
			Limit:   20,
			Offset:  0,
			Total:   1,
			HasMore: false,
		},
		decisionResult: &repository.ReviewDecisionResult{
			Plan:                   plan,
			AssessmentEvent:        &model.LearningEvent{ID: reviewPlanHandlerAssessmentEvent},
			DecisionRecorded:       true,
			PlanCreated:            true,
			PlanUpdated:            true,
			KnowledgePointResolved: true,
		},
	}
	return NewReviewPlanHandler(serviceFake, zap.NewNop()), serviceFake
}

func reviewPlanHandlerStringPointer(value string) *string {
	return &value
}

func performReviewPlanHandlerRequest(
	t *testing.T,
	handler *ReviewPlanHandler,
	method string,
	path string,
	body string,
	authenticated bool,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if authenticated {
		engine.Use(func(c *gin.Context) {
			c.Set(middleware.ContextUserID, reviewPlanHandlerUserID)
		})
	}
	engine.POST("/me/learning-events/:event_id/review-decision", handler.DecideReview)
	engine.GET("/me/reviews/due", handler.ListDue)
	engine.GET("/me/review-plans", handler.List)
	engine.GET("/me/review-plans/:plan_id", handler.Get)
	engine.POST("/me/review-plans/:plan_id/pause", handler.Pause)
	engine.POST("/me/review-plans/:plan_id/resume", handler.Resume)
	engine.POST("/me/review-plans/:plan_id/snooze", handler.Snooze)
	engine.DELETE("/me/review-plans/:plan_id", handler.Delete)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestReviewPlanHandler_DecideReview_Success(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/learning-events/"+reviewPlanHandlerEventID+"/review-decision",
		`{"decision":"needs_review","event_version":4}`,
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "decide_review" {
		t.Fatalf("自评响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedUserID != reviewPlanHandlerUserID ||
		serviceFake.receivedEventID != reviewPlanHandlerEventID {
		t.Fatal("自评 Handler 未传递认证用户或来源事件")
	}
	if serviceFake.receivedDecision.Decision != model.ReviewDecisionNeedsReview ||
		serviceFake.receivedDecision.EventVersion != 4 {
		t.Fatalf("自评输入不正确：%+v", serviceFake.receivedDecision)
	}

	var response reviewDecisionResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.DecisionRecorded || !response.PlanCreated || !response.PlanUpdated ||
		!response.KnowledgePointResolved {
		t.Fatalf("自评结果标记不正确：%+v", response)
	}
	if response.AssessmentEventID != reviewPlanHandlerAssessmentEvent {
		t.Fatalf("自评事件编号不正确：%s", response.AssessmentEventID)
	}
	if response.Plan == nil || response.Plan.ID != reviewPlanHandlerPlanID ||
		response.Plan.Stage != model.ReviewPlanStageInitialMastery ||
		response.Plan.Version != 2 {
		t.Fatalf("自评返回的计划不正确：%+v", response.Plan)
	}
}

// TestReviewPlanHandler_DecideReview_RejectsMalformedRequest 覆盖非法 JSON 和缺少事件版本。
func TestReviewPlanHandler_DecideReview_RejectsMalformedRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "非 JSON 请求体", body: `{`},
		{name: "缺少事件版本", body: `{"decision":"mastered"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewPlanHandlerFixture()

			recorder := performReviewPlanHandlerRequest(
				t,
				handler,
				http.MethodPost,
				"/me/learning-events/"+reviewPlanHandlerEventID+"/review-decision",
				test.body,
				true,
			)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("预期 400，实际为 %d：%s", recorder.Code, recorder.Body.String())
			}
			if serviceFake.operation != "" {
				t.Fatal("缺少必填字段的请求不得进入业务层")
			}
		})
	}
}

// TestReviewPlanHandler_DecideReview_RejectsEmptyDecision 验证空自评取值交给业务层拒绝。
//
// 取值合法性属于业务规则，Handler 只负责把请求原样交下去，由服务层返回稳定错误。
func TestReviewPlanHandler_DecideReview_RejectsEmptyDecision(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()
	serviceFake.decisionErr = service.ErrInvalidReviewDecision

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/learning-events/"+reviewPlanHandlerEventID+"/review-decision",
		`{"decision":"","event_version":1}`,
		true,
	)
	if recorder.Code != http.StatusBadRequest || serviceFake.operation != "decide_review" {
		t.Fatalf("空自评取值应返回 400：%d %s", recorder.Code, recorder.Body.String())
	}
	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "invalid_review_decision" {
		t.Fatalf("空自评取值的错误码不正确：%s", response.Code)
	}
}

func TestReviewPlanHandler_UnauthenticatedContext(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans",
		"",
		false,
	)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("缺少用户上下文应返回 500，实际为 %d", recorder.Code)
	}
	if serviceFake.operation != "" {
		t.Fatal("缺少用户上下文不得进入业务层")
	}
	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "missing_context" {
		t.Fatalf("缺少用户上下文的错误码不正确：%s", response.Code)
	}
}

// TestReviewPlanHandler_ErrorMapping 验证业务与仓储错误映射到稳定状态码。
func TestReviewPlanHandler_ErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "教师或其他角色越权",
			err:        service.ErrAIConversationForbidden,
			wantStatus: http.StatusForbidden,
			wantCode:   "ai_conversation_forbidden",
		},
		{
			name:       "用户被禁用",
			err:        service.ErrUserDisabled,
			wantStatus: http.StatusForbidden,
			wantCode:   "user_disabled",
		},
		{
			name:       "计划不存在或不属于当前用户",
			err:        repository.ErrReviewPlanNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "review_plan_not_found",
		},
		{
			name:       "来源学习事件不存在",
			err:        repository.ErrLearningEventNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "learning_event_not_found",
		},
		{
			name:       "计划版本冲突",
			err:        repository.ErrReviewPlanVersionConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "review_plan_version_conflict",
		},
		{
			name:       "学习事件版本冲突",
			err:        repository.ErrLearningEventVersionConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "learning_event_version_conflict",
		},
		{
			name:       "来源事件缺少规范知识点",
			err:        repository.ErrReviewDecisionKnowledgePointMissing,
			wantStatus: http.StatusConflict,
			wantCode:   "review_decision_knowledge_point_missing",
		},
		{
			name:       "计划编号格式无效",
			err:        service.ErrInvalidReviewPlanID,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_review_plan_id",
		},
		{
			name:       "计划版本无效",
			err:        service.ErrInvalidReviewPlanVersion,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_review_plan_version",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewPlanHandlerFixture()
			serviceFake.planErr = test.err

			recorder := performReviewPlanHandlerRequest(
				t,
				handler,
				http.MethodGet,
				"/me/review-plans/"+reviewPlanHandlerPlanID,
				"",
				true,
			)
			if recorder.Code != test.wantStatus {
				t.Fatalf("预期状态码 %d，实际为 %d", test.wantStatus, recorder.Code)
			}
			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.wantCode {
				t.Fatalf("预期错误码 %s，实际为 %s", test.wantCode, response.Code)
			}
		})
	}
}

func TestReviewPlanHandler_List_ReturnsPage(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()
	serviceFake.page.Limit = 10
	serviceFake.page.Offset = 2
	serviceFake.page.Total = 3

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans?status=paused&limit=10&offset=2",
		"",
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "list" {
		t.Fatalf("列表响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedUserID != reviewPlanHandlerUserID ||
		serviceFake.receivedListInput.Limit != 10 ||
		serviceFake.receivedListInput.Offset != 2 ||
		serviceFake.receivedListInput.Status == nil ||
		*serviceFake.receivedListInput.Status != model.ReviewPlanStatusPaused {
		t.Fatal("列表 Handler 未传递认证用户或查询条件")
	}

	var response reviewPlanListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 3 || response.Limit != 10 || response.Offset != 2 || response.HasMore ||
		len(response.Items) != 1 || response.Items[0].ID != reviewPlanHandlerPlanID {
		t.Fatalf("分页或计划 DTO 不正确：%+v", response)
	}
}

func TestReviewPlanHandler_List_RejectsInvalidPagination(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans?limit=abc",
		"",
		true,
	)
	if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
		t.Fatalf("非法分页应返回 400，实际为 %d", recorder.Code)
	}
	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "invalid_pagination" {
		t.Fatalf("非法分页错误码不正确：%s", response.Code)
	}
}

func TestReviewPlanHandler_ListDue_ReturnsPollInterval(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/reviews/due?limit=5",
		"",
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "list_due" {
		t.Fatalf("到期列表响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedDueInput.Limit != 5 {
		t.Fatalf("到期列表分页没有透传：%+v", serviceFake.receivedDueInput)
	}

	var response dueReviewPlanListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.PollIntervalSeconds != reviewPlanDuePollIntervalSeconds {
		t.Fatalf("建议轮询间隔不正确：%d", response.PollIntervalSeconds)
	}
	if response.PollIntervalSeconds < 60 || response.PollIntervalSeconds > 600 {
		t.Fatalf("建议轮询间隔必须落在 60～600 秒：%d", response.PollIntervalSeconds)
	}
	if len(response.Items) != 1 || response.Items[0].ID != reviewPlanHandlerPlanID {
		t.Fatalf("到期列表 DTO 不正确：%+v", response)
	}
}

func TestReviewPlanHandler_Lifecycle(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		operation  string
		wantStatus int
	}{
		{
			name:       "计划详情",
			method:     http.MethodGet,
			path:       "/me/review-plans/" + reviewPlanHandlerPlanID,
			operation:  "get",
			wantStatus: http.StatusOK,
		},
		{
			name:       "暂停计划",
			method:     http.MethodPost,
			path:       "/me/review-plans/" + reviewPlanHandlerPlanID + "/pause",
			body:       `{"expected_version":2}`,
			operation:  "pause",
			wantStatus: http.StatusOK,
		},
		{
			name:       "恢复计划",
			method:     http.MethodPost,
			path:       "/me/review-plans/" + reviewPlanHandlerPlanID + "/resume",
			body:       `{"expected_version":2}`,
			operation:  "resume",
			wantStatus: http.StatusOK,
		},
		{
			name:       "延后提醒",
			method:     http.MethodPost,
			path:       "/me/review-plans/" + reviewPlanHandlerPlanID + "/snooze",
			body:       `{"expected_version":2,"until":"2099-01-01T00:00:00Z"}`,
			operation:  "snooze",
			wantStatus: http.StatusOK,
		},
		{
			name:       "软删除计划",
			method:     http.MethodDelete,
			path:       "/me/review-plans/" + reviewPlanHandlerPlanID,
			body:       `{"expected_version":2}`,
			operation:  "delete",
			wantStatus: http.StatusNoContent,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewPlanHandlerFixture()

			recorder := performReviewPlanHandlerRequest(
				t,
				handler,
				test.method,
				test.path,
				test.body,
				true,
			)
			if recorder.Code != test.wantStatus || serviceFake.operation != test.operation {
				t.Fatalf("生命周期接口接线不正确：%d %s", recorder.Code, serviceFake.operation)
			}
			if serviceFake.receivedPlanID != reviewPlanHandlerPlanID ||
				serviceFake.receivedUserID != reviewPlanHandlerUserID {
				t.Fatal("生命周期 Handler 未传递认证用户或计划编号")
			}
			if test.operation != "get" && serviceFake.receivedVersion != 2 {
				t.Fatalf("生命周期 Handler 未传递乐观锁版本：%d", serviceFake.receivedVersion)
			}
		})
	}
}

// TestReviewPlanHandler_LifecycleRejectsMissingVersion 覆盖缺少乐观锁版本的请求。
func TestReviewPlanHandler_LifecycleRejectsMissingVersion(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name:   "暂停缺少版本",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewPlanHandlerPlanID + "/pause",
			body:   `{}`,
		},
		{
			name:   "恢复请求体非法",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewPlanHandlerPlanID + "/resume",
			body:   `{`,
		},
		{
			name:   "延后缺少版本",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewPlanHandlerPlanID + "/snooze",
			body:   `{"until":"2099-01-01T00:00:00Z"}`,
		},
		{
			name:   "删除缺少版本",
			method: http.MethodDelete,
			path:   "/me/review-plans/" + reviewPlanHandlerPlanID,
			body:   `{}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewPlanHandlerFixture()

			recorder := performReviewPlanHandlerRequest(
				t,
				handler,
				test.method,
				test.path,
				test.body,
				true,
			)
			if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
				t.Fatalf("缺少 expected_version 应返回 400，实际为 %d", recorder.Code)
			}
		})
	}
}

// TestReviewPlanHandler_SnoozeIgnoresClientTime 验证客户端时间不能覆盖服务端排期。
func TestReviewPlanHandler_SnoozeIgnoresClientTime(t *testing.T) {
	serverSnoozeUntil := time.Date(2026, time.September, 16, 9, 0, 0, 0, time.UTC)

	handler, serviceFake := newReviewPlanHandlerFixture()
	serviceFake.plan.SnoozedUntil = &serverSnoozeUntil

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-plans/"+reviewPlanHandlerPlanID+"/snooze",
		`{"expected_version":2,"until":"2099-01-01T00:00:00Z"}`,
		true,
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("延后响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedVersion != 2 {
		t.Fatalf("延后只应把版本交给业务层：%d", serviceFake.receivedVersion)
	}

	var response reviewPlanResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.SnoozedUntil == nil || !response.SnoozedUntil.Equal(serverSnoozeUntil) {
		t.Fatalf("延后截止时间必须来自服务端：%+v", response.SnoozedUntil)
	}
	if strings.Contains(recorder.Body.String(), "2099") {
		t.Fatal("客户端提交的延后时间不能出现在响应里")
	}
}

// TestReviewPlanHandler_ResponseHidesInternalFields 验证响应不泄露内部字段。
func TestReviewPlanHandler_ResponseHidesInternalFields(t *testing.T) {
	handler, _ := newReviewPlanHandlerFixture()

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans/"+reviewPlanHandlerPlanID,
		"",
		true,
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("计划详情响应不正确：%d", recorder.Code)
	}

	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"user_id", "deleted_at"} {
		if _, exists := response[forbidden]; exists {
			t.Fatalf("响应不应包含内部字段 %s", forbidden)
		}
	}
	if _, exists := response["knowledge_point_id"]; !exists {
		t.Fatal("计划详情必须包含知识点编号")
	}
}

// TestReviewPlanHandler_RepositoryFailureIsInternalError 验证未分类错误按 500 处理。
func TestReviewPlanHandler_RepositoryFailureIsInternalError(t *testing.T) {
	handler, serviceFake := newReviewPlanHandlerFixture()
	serviceFake.err = errors.New("database internals")

	recorder := performReviewPlanHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans",
		"",
		true,
	)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("未分类错误应返回 500，实际为 %d", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), "database internals") {
		t.Fatal("响应不得泄露数据库错误细节")
	}
}

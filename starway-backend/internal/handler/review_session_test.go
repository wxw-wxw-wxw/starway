package handler

import (
	"context"           // 为复习会话 Handler 假服务提供上下文参数。
	"encoding/json"     // 检查会话、题目和列表 DTO。
	"errors"            // 注入服务与仓储错误并检查响应状态。
	"fmt"               // 按题号拼出稳定的题目与消息编号。
	"net/http"          // 断言复习会话接口的 HTTP 状态码。
	"net/http/httptest" // 在内存中运行 Gin Handler。
	"strings"           // 构造 JSON 请求体并检查响应字段。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造会话与运行的持久化时间。

	"github.com/gin-gonic/gin" // 创建复习会话测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 设置认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造复习会话测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言准入失败映射。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储分页结果和错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现 Handler 假业务服务。
)

const (
	reviewSessionHandlerUserID    = "11111111-1111-1111-1111-111111111111"
	reviewSessionHandlerPlanID    = "22222222-2222-2222-2222-222222222222"
	reviewSessionHandlerSessionID = "33333333-3333-3333-3333-333333333333"
	reviewSessionHandlerRunID     = "44444444-4444-4444-4444-444444444444"

	reviewSessionHandlerGenerateRequestID = "66666666-6666-6666-6666-666666666661"
	reviewSessionHandlerRetryRequestID    = "66666666-6666-6666-6666-666666666662"

	reviewSessionHandlerQuestion = "求函数 f(x)=x^2 在区间 [0,2] 上的最小值。"

	reviewSessionHandlerAnswer = "最小值为 0，在 x=0 处取到。"

	reviewSessionHandlerFeedback = "思路正确，注意说明取等条件。"

	// 下面两个是必须留在服务端的隐藏内容：投影一旦漏字段，测试就会在响应里
	// 找到它们。
	reviewSessionHandlerHiddenAnswer = "隐藏参考答案：f'(x)=2x，最小值 0"

	reviewSessionHandlerHiddenReason = "隐藏内部理由：学生漏掉了取等条件"
)

var (
	reviewSessionHandlerFixedNow = time.Date(
		2026,
		time.September,
		15,
		9,
		30,
		0,
		0,
		time.UTC,
	)

	reviewSessionHandlerGradingRules = json.RawMessage(
		`{"rule":"隐藏评分规则"}`,
	)
)

type reviewSessionHandlerFakeService struct {
	state *repository.ReviewSessionState
	err   error

	page    *repository.ReviewSessionPage
	pageErr error

	operation string

	receivedUserID string

	receivedResourceID string

	receivedStartInput service.StartReviewInput

	receivedAnswerInput service.SubmitReviewAnswerInput

	receivedSelfAssessment string

	receivedRetryRequestID string

	receivedLimit int

	receivedOffset int
}

func (f *reviewSessionHandlerFakeService) StartReviewSession(
	ctx context.Context,
	userID string,
	input service.StartReviewInput,
) (*repository.ReviewSessionState, error) {
	f.operation = "start"
	f.receivedUserID = userID
	f.receivedResourceID = input.PlanID
	f.receivedStartInput = input

	return f.state, f.err
}

func (f *reviewSessionHandlerFakeService) GetReviewSessionDetail(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.ReviewSessionState, error) {
	f.operation = "get"
	f.receivedUserID = userID
	f.receivedResourceID = sessionID

	return f.state, f.err
}

func (f *reviewSessionHandlerFakeService) ListReviewSessions(
	ctx context.Context,
	userID string,
	planID string,
	limit int,
	offset int,
) (*repository.ReviewSessionPage, error) {
	f.operation = "list"
	f.receivedUserID = userID
	f.receivedResourceID = planID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.pageErr != nil {
		return nil, f.pageErr
	}
	if f.err != nil {
		return nil, f.err
	}

	return f.page, nil
}

func (f *reviewSessionHandlerFakeService) SubmitReviewAnswerForItem(
	ctx context.Context,
	userID string,
	itemID string,
	input service.SubmitReviewAnswerInput,
) (*repository.ReviewSessionState, error) {
	f.operation = "answer"
	f.receivedUserID = userID
	f.receivedResourceID = itemID
	f.receivedAnswerInput = input

	return f.state, f.err
}

func (f *reviewSessionHandlerFakeService) SaveReviewSelfAssessment(
	ctx context.Context,
	userID string,
	sessionID string,
	selfAssessment string,
) (*repository.ReviewSessionState, error) {
	f.operation = "self_assessment"
	f.receivedUserID = userID
	f.receivedResourceID = sessionID
	f.receivedSelfAssessment = selfAssessment

	return f.state, f.err
}

func (f *reviewSessionHandlerFakeService) CancelReviewSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.ReviewSessionState, error) {
	f.operation = "cancel"
	f.receivedUserID = userID
	f.receivedResourceID = sessionID

	return f.state, f.err
}

func (f *reviewSessionHandlerFakeService) RetryReviewRunByRequestID(
	ctx context.Context,
	userID string,
	parentRequestID string,
	requestID string,
) (*repository.ReviewSessionState, error) {
	f.operation = "retry"
	f.receivedUserID = userID
	f.receivedResourceID = parentRequestID
	f.receivedRetryRequestID = requestID

	return f.state, f.err
}

// newReviewSessionHandlerFixture 构造复习会话处理器与它的假业务服务。
func newReviewSessionHandlerFixture() (
	*ReviewSessionHandler,
	*reviewSessionHandlerFakeService,
) {
	serviceFake := &reviewSessionHandlerFakeService{
		state: reviewSessionHandlerState(
			model.ReviewSessionStatusAwaitingAnswer,
			1,
			nil,
			reviewSessionHandlerStep{
				ordinal:    1,
				itemStatus: model.ReviewItemStatusAwaitingAnswer,
				question:   reviewSessionHandlerQuestion,
			},
		),
	}

	return NewReviewSessionHandler(serviceFake, zap.NewNop()), serviceFake
}

// reviewSessionHandlerStep 描述一道题在某一步已经产生的公开内容。
type reviewSessionHandlerStep struct {
	ordinal int

	itemStatus string

	question string

	answer string

	feedback string

	result string

	selfAssessment string
}

// reviewSessionHandlerState 把一步复习拼成仓储读出来的形状。
//
// 题目、学生答案和公开反馈放在消息里，题目行只保存指针；隐藏字段（参考答案、
// 评分规则、内部理由、评价置信度）也一并填上，用来验证投影只挑公开字段。
func reviewSessionHandlerState(
	status string,
	itemCount int,
	activeRun *model.AgentRun,
	steps ...reviewSessionHandlerStep,
) *repository.ReviewSessionState {
	messages := make([]model.Message, 0, len(steps)*3)
	items := make([]model.ReviewItem, 0, len(steps))
	sequence := 1

	for _, step := range steps {
		item := model.ReviewItem{
			ID:               reviewSessionHandlerItemID(step.ordinal),
			ReviewSessionID:  reviewSessionHandlerSessionID,
			Ordinal:          step.ordinal,
			Difficulty:       model.ReviewItemDifficultyMedium,
			Status:           step.itemStatus,
			QuestionSnapshot: &step.question,
			StandardAnswer:   reviewSessionHandlerHiddenAnswerPointer(),
			GradingRules:     reviewSessionHandlerGradingRules,
			CreatedAt:        reviewSessionHandlerFixedNow,
			UpdatedAt:        reviewSessionHandlerFixedNow,
		}

		if step.question != "" {
			messageID := reviewSessionHandlerMessageID(step.ordinal, 1)
			item.QuestionMessageID = &messageID
			messages = append(messages, reviewSessionHandlerMessage(
				messageID,
				sequence,
				model.MessageRoleAssistant,
				step.question,
			))
			sequence++
		}

		if step.answer != "" {
			messageID := reviewSessionHandlerMessageID(step.ordinal, 2)
			item.AnswerMessageID = &messageID
			messages = append(messages, reviewSessionHandlerMessage(
				messageID,
				sequence,
				model.MessageRoleUser,
				step.answer,
			))
			sequence++
		}

		if step.feedback != "" {
			messageID := reviewSessionHandlerMessageID(step.ordinal, 3)
			item.FeedbackMessageID = &messageID
			messages = append(messages, reviewSessionHandlerMessage(
				messageID,
				sequence,
				model.MessageRoleAssistant,
				step.feedback,
			))
			sequence++
		}

		if step.result != "" {
			result := step.result
			confidence := 0.9
			reason := reviewSessionHandlerHiddenReason
			item.EvaluationResult = &result
			item.EvaluationConfidence = &confidence
			item.EvaluationReason = &reason
		}

		if step.selfAssessment != "" {
			assessment := step.selfAssessment
			item.SelfAssessment = &assessment
		}

		items = append(items, item)
	}

	state := &repository.ReviewSessionState{
		Session: model.ReviewSession{
			ID:           reviewSessionHandlerSessionID,
			ReviewPlanID: reviewSessionHandlerPlanID,
			Status:       status,
			StartStage:   1,
			ItemCount:    itemCount,
			Version:      2,
			CreatedAt:    reviewSessionHandlerFixedNow,
			UpdatedAt:    reviewSessionHandlerFixedNow,
		},
		Items:     items,
		Messages:  messages,
		ActiveRun: activeRun,
	}

	if len(items) > 0 {
		current := items[len(items)-1]
		state.CurrentItem = &current
	}

	return state
}

// reviewSessionHandlerMessage 构造一条复习消息。
func reviewSessionHandlerMessage(
	id string,
	sequence int,
	role string,
	content string,
) model.Message {
	return model.Message{
		ID:             id,
		ConversationID: reviewSessionHandlerSessionID,
		SequenceNumber: int64(sequence),
		Role:           role,
		Content:        content,
		Status:         model.MessageStatusCompleted,
		CreatedAt:      reviewSessionHandlerFixedNow,
		UpdatedAt:      reviewSessionHandlerFixedNow,
	}
}

// reviewSessionHandlerItemID 与 reviewSessionHandlerMessageID 按题号拼出
// 稳定编号：测试要能一眼看出响应里的编号属于哪一道题。
func reviewSessionHandlerItemID(ordinal int) string {
	return fmt.Sprintf("55555555-5555-5555-5555-%012d", ordinal)
}

func reviewSessionHandlerMessageID(ordinal int, kind int) string {
	return fmt.Sprintf("77777777-7777-7777-7777-%09d%03d", ordinal, kind)
}

func reviewSessionHandlerHiddenAnswerPointer() *string {
	value := reviewSessionHandlerHiddenAnswer

	return &value
}

// reviewSessionHandlerRun 构造一条复习运行。
func reviewSessionHandlerRun(
	requestID string,
	mode string,
	status string,
) *model.AgentRun {
	return &model.AgentRun{
		ID:             reviewSessionHandlerRunID,
		ConversationID: reviewSessionHandlerSessionID,
		Mode:           mode,
		RequestID:      requestID,
		Status:         status,
		CreatedAt:      reviewSessionHandlerFixedNow,
		UpdatedAt:      reviewSessionHandlerFixedNow,
	}
}

func performReviewSessionHandlerRequest(
	t *testing.T,
	handler *ReviewSessionHandler,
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
			c.Set(middleware.ContextUserID, reviewSessionHandlerUserID)
		})
	}

	engine.POST("/me/review-plans/:plan_id/sessions", handler.Start)
	engine.GET("/me/review-plans/:plan_id/sessions", handler.List)
	engine.GET("/me/review-sessions/:session_id", handler.Get)
	engine.POST(
		"/me/review-sessions/:session_id/self-assessment",
		handler.SelfAssess,
	)
	engine.POST("/me/review-sessions/:session_id/cancel", handler.Cancel)
	engine.POST("/me/review-items/:item_id/answer", handler.SubmitAnswer)
	engine.POST("/agent-runs/:request_id/review-retries", handler.Retry)

	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// TestReviewSessionHandlerStartReviewSession 验证启动只创建状态和出题运行。
func TestReviewSessionHandlerStartReviewSession(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusGenerating,
		1,
		reviewSessionHandlerRun(
			reviewSessionHandlerGenerateRequestID,
			model.AgentRunModeReviewGenerate,
			model.AgentRunStatusPending,
		),
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusPendingGeneration,
		},
	)

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-plans/"+reviewSessionHandlerPlanID+"/sessions",
		`{"request_id":"`+reviewSessionHandlerGenerateRequestID+`","allow_early":true}`,
		true,
	)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("启动复习应返回 202，实际为 %d", recorder.Code)
	}
	if serviceFake.operation != "start" {
		t.Fatalf("启动没有进入业务层：%s", serviceFake.operation)
	}
	if serviceFake.receivedStartInput.PlanID != reviewSessionHandlerPlanID ||
		serviceFake.receivedStartInput.RequestID !=
			reviewSessionHandlerGenerateRequestID ||
		!serviceFake.receivedStartInput.AllowEarly {
		t.Fatalf("启动输入不正确：%+v", serviceFake.receivedStartInput)
	}

	response := reviewSessionHandlerDecodeSession(t, recorder)
	if response.Status != model.ReviewSessionStatusGenerating {
		t.Fatalf("会话状态不正确：%s", response.Status)
	}
	if response.ActiveRun == nil ||
		response.ActiveRun.RequestID != reviewSessionHandlerGenerateRequestID ||
		response.ActiveRun.Mode != model.AgentRunModeReviewGenerate {
		t.Fatalf("启动没有返回出题运行：%+v", response.ActiveRun)
	}
	if response.NextAction != reviewSessionActionStream ||
		response.NextRequestID != reviewSessionHandlerGenerateRequestID {
		t.Fatalf(
			"启动的下一步动作不正确：%s %s",
			response.NextAction,
			response.NextRequestID,
		)
	}
	if response.ItemCount != 1 || len(response.Items) != 1 {
		t.Fatalf("启动应创建第一题占位：%+v", response.Items)
	}
	if response.Items[0].Question != "" {
		t.Fatal("题目还没有生成，不应返回题面")
	}
	if response.CurrentItem == nil || response.CurrentItem.Ordinal != 1 {
		t.Fatalf("当前题不正确：%+v", response.CurrentItem)
	}
}

// TestReviewSessionHandlerFullFlow 走完 1～3 题并结算的完整流程。
func TestReviewSessionHandlerFullFlow(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()

	// 第一题出题完成：等待作答。
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusAwaitingAnswer,
		1,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusAwaitingAnswer,
			question:   reviewSessionHandlerQuestion,
		},
	)

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)
	response := reviewSessionHandlerDecodeSession(t, recorder)
	if response.NextAction != service.ReviewNextActionAnswer {
		t.Fatalf("等待作答时应提示作答，实际 %s", response.NextAction)
	}
	if response.Items[0].Question != reviewSessionHandlerQuestion {
		t.Fatalf("详情没有返回题面：%+v", response.Items[0])
	}

	// 第一题作答：评价运行随即创建，下一步是消费评价流。
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusEvaluating,
		1,
		reviewSessionHandlerRun(
			reviewSessionHandlerGenerateRequestID,
			model.AgentRunModeReviewEvaluate,
			model.AgentRunStatusRunning,
		),
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusPendingEvaluation,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
		},
	)

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-items/"+reviewSessionHandlerItemID(1)+"/answer",
		`{"request_id":"`+reviewSessionHandlerGenerateRequestID+`","answer":"`+
			reviewSessionHandlerAnswer+`"}`,
		true,
	)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("提交答案应返回 202，实际为 %d", recorder.Code)
	}
	response = reviewSessionHandlerDecodeSession(t, recorder)
	if serviceFake.receivedResourceID != reviewSessionHandlerItemID(1) {
		t.Fatalf("作答没有按题目编号寻址：%s", serviceFake.receivedResourceID)
	}
	if serviceFake.receivedAnswerInput.Answer != reviewSessionHandlerAnswer {
		t.Fatalf("答案没有透传：%+v", serviceFake.receivedAnswerInput)
	}
	if response.NextAction != reviewSessionActionStream ||
		response.ActiveRun == nil ||
		response.ActiveRun.Mode != model.AgentRunModeReviewEvaluate {
		t.Fatalf("作答后应提示消费评价运行：%+v", response)
	}

	// 评价完成但结论还不确定：进入第二题。
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusAwaitingAnswer,
		2,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusCompleted,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
			feedback:   reviewSessionHandlerFeedback,
			result:     model.ReviewOutcomePartial,
		},
		reviewSessionHandlerStep{
			ordinal:    2,
			itemStatus: model.ReviewItemStatusAwaitingAnswer,
			question:   reviewSessionHandlerQuestion,
		},
	)

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)
	response = reviewSessionHandlerDecodeSession(t, recorder)
	if len(response.Items) != 2 || response.ItemCount != 2 {
		t.Fatalf("第二题没有出现在详情里：%+v", response.Items)
	}
	if response.CurrentItem == nil ||
		response.CurrentItem.Ordinal != 2 ||
		response.NextAction != service.ReviewNextActionAnswer {
		t.Fatalf("当前题不正确：%+v", response.CurrentItem)
	}
	if response.Items[0].Feedback != reviewSessionHandlerFeedback ||
		response.Items[0].Result != model.ReviewOutcomePartial {
		t.Fatalf("第一题的公开反馈不正确：%+v", response.Items[0])
	}

	// 第二题作答，评价后进入第三题。
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusEvaluating,
		2,
		reviewSessionHandlerRun(
			reviewSessionHandlerGenerateRequestID,
			model.AgentRunModeReviewEvaluate,
			model.AgentRunStatusRunning,
		),
		reviewSessionHandlerStep{
			ordinal:    2,
			itemStatus: model.ReviewItemStatusPendingEvaluation,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
		},
	)

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-items/"+reviewSessionHandlerItemID(2)+"/answer",
		`{"request_id":"`+reviewSessionHandlerGenerateRequestID+`","answer":"`+
			reviewSessionHandlerAnswer+`"}`,
		true,
	)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("第二题作答应返回 202，实际为 %d", recorder.Code)
	}

	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusAwaitingAnswer,
		3,
		nil,
		reviewSessionHandlerStep{
			ordinal:    3,
			itemStatus: model.ReviewItemStatusAwaitingAnswer,
			question:   reviewSessionHandlerQuestion,
		},
	)

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)
	response = reviewSessionHandlerDecodeSession(t, recorder)
	if response.CurrentItem == nil || response.CurrentItem.Ordinal != 3 {
		t.Fatalf("第三题应成为当前题：%+v", response.CurrentItem)
	}

	// 第三题作答、评价仍然低置信度：转入学生自评。
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusAwaitingSelfAssessment,
		3,
		nil,
		reviewSessionHandlerStep{
			ordinal:    3,
			itemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
			feedback:   reviewSessionHandlerFeedback,
		},
	)

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)
	response = reviewSessionHandlerDecodeSession(t, recorder)
	if response.NextAction != service.ReviewNextActionSelfAssessment {
		t.Fatalf("等待自评时应提示自评，实际 %s", response.NextAction)
	}

	// 学生自评并结算整场复习。
	completed := reviewSessionHandlerState(
		model.ReviewSessionStatusCompleted,
		3,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusCompleted,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
			feedback:   reviewSessionHandlerFeedback,
			result:     model.ReviewOutcomePartial,
		},
		reviewSessionHandlerStep{
			ordinal:    2,
			itemStatus: model.ReviewItemStatusCompleted,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
			feedback:   reviewSessionHandlerFeedback,
			result:     model.ReviewOutcomePassed,
		},
		reviewSessionHandlerStep{
			ordinal:        3,
			itemStatus:     model.ReviewItemStatusCompleted,
			question:       reviewSessionHandlerQuestion,
			answer:         reviewSessionHandlerAnswer,
			feedback:       reviewSessionHandlerFeedback,
			result:         model.ReviewOutcomeFailed,
			selfAssessment: model.ReviewItemSelfAssessmentMastered,
		},
	)
	result := model.ReviewSessionResultPassed
	source := model.ReviewSessionResultSourceSelfAssessment
	completed.Session.Result = &result
	completed.Session.ResultSource = &source
	finishedAt := reviewSessionHandlerFixedNow
	completed.Session.FinishedAt = &finishedAt
	serviceFake.state = completed

	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-sessions/"+reviewSessionHandlerSessionID+"/self-assessment",
		`{"self_assessment":"`+model.ReviewItemSelfAssessmentMastered+`"}`,
		true,
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("自评应返回 200，实际为 %d", recorder.Code)
	}
	response = reviewSessionHandlerDecodeSession(t, recorder)
	if serviceFake.receivedSelfAssessment != model.ReviewItemSelfAssessmentMastered {
		t.Fatalf("自评取值没有透传：%s", serviceFake.receivedSelfAssessment)
	}
	if response.Result != model.ReviewSessionResultPassed ||
		response.ResultSource != model.ReviewSessionResultSourceSelfAssessment {
		t.Fatalf("整场结论不正确：%+v", response)
	}
	if response.NextAction != service.ReviewNextActionCompleted || response.FinishedAt == nil {
		t.Fatalf("结算后的下一步动作不正确：%+v", response)
	}
	if response.Items[2].SelfAssessment != model.ReviewItemSelfAssessmentMastered {
		t.Fatalf("题目自评没有写入：%+v", response.Items[2])
	}
}

// TestReviewSessionHandlerHidesModelInternals 验证投影只返回公开字段。
func TestReviewSessionHandlerHidesModelInternals(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusAwaitingSelfAssessment,
		1,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
			feedback:   reviewSessionHandlerFeedback,
		},
	)

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)

	body := recorder.Body.String()
	for _, hidden := range []string{
		reviewSessionHandlerHiddenAnswer,
		reviewSessionHandlerHiddenReason,
		"隐藏评分规则",
		"standard_answer",
		"grading_rules",
		"evaluation_reason",
		"evaluation_confidence",
		"question_snapshot",
		"conversation_id",
		"messages",
	} {
		if strings.Contains(body, hidden) {
			t.Fatalf("复习详情泄露了 %q：%s", hidden, body)
		}
	}

	for _, expected := range []string{
		reviewSessionHandlerQuestion,
		reviewSessionHandlerAnswer,
		reviewSessionHandlerFeedback,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("复习详情缺少公开内容 %q：%s", expected, body)
		}
	}
}

// TestReviewSessionHandlerListReviewSessions 验证历史列表的分页元数据。
func TestReviewSessionHandlerListReviewSessions(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	result := model.ReviewSessionResultPassed
	source := model.ReviewSessionResultSourceModel
	serviceFake.page = &repository.ReviewSessionPage{
		Items: []model.ReviewSession{
			{
				ID:           reviewSessionHandlerSessionID,
				ReviewPlanID: reviewSessionHandlerPlanID,
				Status:       model.ReviewSessionStatusCompleted,
				Result:       &result,
				ResultSource: &source,
				ItemCount:    2,
				CreatedAt:    reviewSessionHandlerFixedNow,
				UpdatedAt:    reviewSessionHandlerFixedNow,
			},
		},
		Limit:   5,
		Offset:  10,
		Total:   26,
		HasMore: true,
	}

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans/"+reviewSessionHandlerPlanID+"/sessions?limit=5&offset=10",
		"",
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("历史列表应返回 200，实际为 %d", recorder.Code)
	}
	if serviceFake.receivedLimit != 5 || serviceFake.receivedOffset != 10 {
		t.Fatalf("分页参数没有透传：%d %d", serviceFake.receivedLimit, serviceFake.receivedOffset)
	}

	var response reviewSessionListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 26 || !response.HasMore ||
		response.Limit != 5 || response.Offset != 10 {
		t.Fatalf("分页元数据不正确：%+v", response)
	}
	if len(response.Items) != 1 ||
		response.Items[0].Result != model.ReviewSessionResultPassed {
		t.Fatalf("历史条目不正确：%+v", response.Items)
	}
	if strings.Contains(recorder.Body.String(), reviewSessionHandlerHiddenAnswer) {
		t.Fatalf("历史列表泄露了隐藏内容：%s", recorder.Body.String())
	}
}

// TestReviewSessionHandlerRetryReviewRun 验证重试只补一次运行。
func TestReviewSessionHandlerRetryReviewRun(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusEvaluating,
		1,
		reviewSessionHandlerRun(
			reviewSessionHandlerRetryRequestID,
			model.AgentRunModeReviewEvaluate,
			model.AgentRunStatusPending,
		),
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusPendingEvaluation,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
		},
	)

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/agent-runs/"+reviewSessionHandlerGenerateRequestID+"/review-retries",
		`{"request_id":"`+reviewSessionHandlerRetryRequestID+`"}`,
		true,
	)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("重试应返回 202，实际为 %d", recorder.Code)
	}
	if serviceFake.operation != "retry" {
		t.Fatalf("重试没有进入业务层：%s", serviceFake.operation)
	}
	if serviceFake.receivedResourceID != reviewSessionHandlerGenerateRequestID ||
		serviceFake.receivedRetryRequestID != reviewSessionHandlerRetryRequestID {
		t.Fatalf(
			"重试编号不正确：父 %s 子 %s",
			serviceFake.receivedResourceID,
			serviceFake.receivedRetryRequestID,
		)
	}

	response := reviewSessionHandlerDecodeSession(t, recorder)
	if response.ActiveRun == nil ||
		response.ActiveRun.RequestID != reviewSessionHandlerRetryRequestID {
		t.Fatalf("重试应返回新的活跃运行：%+v", response.ActiveRun)
	}
	if response.Items[0].Answer != reviewSessionHandlerAnswer {
		t.Fatal("重试不应改写学生原答案")
	}
}

// TestReviewSessionHandlerErrorResponses 验证业务与仓储错误映射到稳定响应。
func TestReviewSessionHandlerErrorResponses(t *testing.T) {
	tests := []struct {
		name string

		method string

		path string

		body string

		err error

		status int

		code string
	}{
		{
			name:   "教师或其他角色越权",
			method: http.MethodGet,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID,
			err:    service.ErrAIConversationForbidden,
			status: http.StatusForbidden,
			code:   "ai_conversation_forbidden",
		},
		{
			name:   "用户被禁用",
			method: http.MethodGet,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID,
			err:    service.ErrUserDisabled,
			status: http.StatusForbidden,
			code:   "user_disabled",
		},
		{
			name:   "计划编号非法",
			method: http.MethodGet,
			path:   "/me/review-plans/not-a-uuid/sessions",
			err:    service.ErrInvalidReviewPlanID,
			status: http.StatusBadRequest,
			code:   "invalid_review_plan_id",
		},
		{
			name:   "会话编号非法",
			method: http.MethodGet,
			path:   "/me/review-sessions/not-a-uuid",
			err:    service.ErrInvalidReviewSessionID,
			status: http.StatusBadRequest,
			code:   "invalid_review_session_id",
		},
		{
			name:   "题目编号非法",
			method: http.MethodPost,
			path:   "/me/review-items/not-a-uuid/answer",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `","answer":"作答"}`,
			err:    service.ErrInvalidReviewItemID,
			status: http.StatusBadRequest,
			code:   "invalid_review_item_id",
		},
		{
			name:   "请求编号非法",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   `{"request_id":""}`,
			err:    service.ErrInvalidReviewRequestID,
			status: http.StatusBadRequest,
			code:   "invalid_review_request_id",
		},
		{
			name:   "答案为空",
			method: http.MethodPost,
			path:   "/me/review-items/" + reviewSessionHandlerItemID(1) + "/answer",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `","answer":" "}`,
			err:    service.ErrInvalidReviewAnswer,
			status: http.StatusBadRequest,
			code:   "invalid_review_answer",
		},
		{
			name:   "答案超长",
			method: http.MethodPost,
			path:   "/me/review-items/" + reviewSessionHandlerItemID(1) + "/answer",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `","answer":"作答"}`,
			err:    repository.ErrReviewSessionInvalidContent,
			status: http.StatusBadRequest,
			code:   "review_answer_too_large",
		},
		{
			name:   "自评取值非法",
			method: http.MethodPost,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID + "/self-assessment",
			body:   `{"self_assessment":"maybe"}`,
			err:    service.ErrInvalidReviewSelfAssessment,
			status: http.StatusBadRequest,
			code:   "invalid_review_self_assessment",
		},
		{
			name:   "分页参数超出范围",
			method: http.MethodGet,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions?limit=1000",
			err:    repository.ErrReviewSessionInvalidPagination,
			status: http.StatusBadRequest,
			code:   "invalid_pagination",
		},
		{
			name:   "计划还没有到期",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `"}`,
			err:    repository.ErrReviewSessionPlanNotDue,
			status: http.StatusConflict,
			code:   "review_plan_not_due",
		},
		{
			name:   "计划已暂停",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `"}`,
			err:    repository.ErrReviewSessionPlanNotStartable,
			status: http.StatusConflict,
			code:   "review_plan_not_startable",
		},
		{
			name:   "已经有一场未结束的复习",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `"}`,
			err:    repository.ErrReviewSessionConflict,
			status: http.StatusConflict,
			code:   "review_session_conflict",
		},
		{
			name:   "这道题已经提交过正式答案",
			method: http.MethodPost,
			path:   "/me/review-items/" + reviewSessionHandlerItemID(1) + "/answer",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `","answer":"作答"}`,
			err:    repository.ErrReviewSessionAnswerConflict,
			status: http.StatusConflict,
			code:   "review_answer_conflict",
		},
		{
			name:   "当前状态不允许自评",
			method: http.MethodPost,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID + "/self-assessment",
			body:   `{"self_assessment":"mastered"}`,
			err:    repository.ErrReviewSessionInvalidState,
			status: http.StatusConflict,
			code:   "review_session_invalid_state",
		},
		{
			name:   "运行当前不能重试",
			method: http.MethodPost,
			path:   "/agent-runs/" + reviewSessionHandlerGenerateRequestID + "/review-retries",
			body:   `{"request_id":"` + reviewSessionHandlerRetryRequestID + `"}`,
			err:    repository.ErrReviewSessionRunConflict,
			status: http.StatusConflict,
			code:   "review_run_conflict",
		},
		{
			name:   "计划不存在或不属于当前用户",
			method: http.MethodGet,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			err:    repository.ErrReviewPlanNotFound,
			status: http.StatusNotFound,
			code:   reviewSessionPlanNotFoundCode,
		},
		{
			name:   "会话不存在或不属于当前用户",
			method: http.MethodGet,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID,
			err:    repository.ErrReviewSessionNotFound,
			status: http.StatusNotFound,
			code:   reviewSessionNotFoundCode,
		},
		{
			name:   "题目不存在或不属于当前用户",
			method: http.MethodPost,
			path:   "/me/review-items/" + reviewSessionHandlerItemID(1) + "/answer",
			body:   `{"request_id":"` + reviewSessionHandlerGenerateRequestID + `","answer":"作答"}`,
			err:    repository.ErrReviewSessionNotFound,
			status: http.StatusNotFound,
			code:   reviewSessionItemNotFoundCode,
		},
		{
			name:   "运行不存在或不属于当前用户",
			method: http.MethodPost,
			path:   "/agent-runs/" + reviewSessionHandlerGenerateRequestID + "/review-retries",
			body:   `{"request_id":"` + reviewSessionHandlerRetryRequestID + `"}`,
			err:    repository.ErrReviewSessionNotFound,
			status: http.StatusNotFound,
			code:   reviewSessionRunNotFoundCode,
		},
		{
			name:   "数据库错误",
			method: http.MethodGet,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID,
			err:    errors.New("数据库错误：读取隐藏参考答案失败"),
			status: http.StatusInternalServerError,
			code:   "internal_error",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewSessionHandlerFixture()
			serviceFake.err = test.err

			recorder := performReviewSessionHandlerRequest(
				t,
				handler,
				test.method,
				test.path,
				test.body,
				true,
			)

			if recorder.Code != test.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d：%s",
					test.status,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.code {
				t.Fatalf("错误码不正确：%+v", response)
			}
			if strings.Contains(recorder.Body.String(), "隐藏参考答案") {
				t.Fatalf("错误响应泄露了内部细节：%s", recorder.Body.String())
			}
		})
	}
}

// TestReviewSessionHandlerRejectsInvalidRequestBody 验证请求体校验先于业务层。
//
// 缺少幂等编号不在这一组：空编号会被业务层按 invalid_review_request_id 拒绝，
// 与"请求体根本不是 JSON"不是一类问题，放在错误映射表里更清楚。
func TestReviewSessionHandlerRejectsInvalidRequestBody(t *testing.T) {
	tests := []struct {
		name string

		method string

		path string

		body string
	}{
		{
			name:   "启动请求体不是 JSON",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   "{",
		},
		{
			name:   "启动请求体为空",
			method: http.MethodPost,
			path:   "/me/review-plans/" + reviewSessionHandlerPlanID + "/sessions",
			body:   "",
		},
		{
			name:   "作答请求体不是 JSON",
			method: http.MethodPost,
			path:   "/me/review-items/" + reviewSessionHandlerItemID(1) + "/answer",
			body:   "{",
		},
		{
			name:   "自评请求体不是 JSON",
			method: http.MethodPost,
			path:   "/me/review-sessions/" + reviewSessionHandlerSessionID + "/self-assessment",
			body:   "{",
		},
		{
			name:   "重试请求体不是 JSON",
			method: http.MethodPost,
			path:   "/agent-runs/" + reviewSessionHandlerGenerateRequestID + "/review-retries",
			body:   "{",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newReviewSessionHandlerFixture()

			recorder := performReviewSessionHandlerRequest(
				t,
				handler,
				test.method,
				test.path,
				test.body,
				true,
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("预期状态码 400，实际为 %d", recorder.Code)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != "invalid_request" {
				t.Fatalf("错误码不正确：%+v", response)
			}
			if serviceFake.operation != "" {
				t.Fatalf("请求体不合法时不应进入业务层：%s", serviceFake.operation)
			}
		})
	}
}

// TestReviewSessionHandlerRejectsInvalidPaginationQuery 验证分页参数解析。
func TestReviewSessionHandlerRejectsInvalidPaginationQuery(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-plans/"+reviewSessionHandlerPlanID+"/sessions?limit=abc",
		"",
		true,
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("分页参数不是整数时应返回 400，实际为 %d", recorder.Code)
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "invalid_pagination" {
		t.Fatalf("错误码不正确：%+v", response)
	}
	if serviceFake.operation != "" {
		t.Fatal("分页参数不合法时不应进入业务层")
	}
}

// TestReviewSessionHandlerRequiresUserContext 验证缺少认证上下文时的响应。
func TestReviewSessionHandlerRequiresUserContext(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		false,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("缺少用户上下文应返回 500，实际为 %d", recorder.Code)
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "missing_context" {
		t.Fatalf("错误码不正确：%+v", response)
	}
	if serviceFake.operation != "" {
		t.Fatal("缺少用户上下文时不应进入业务层")
	}
}

// TestReviewSessionHandlerCancelReviewSession 验证取消是同步终态操作。
func TestReviewSessionHandlerCancelReviewSession(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	cancelled := reviewSessionHandlerState(
		model.ReviewSessionStatusCancelled,
		1,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusFailed,
			question:   reviewSessionHandlerQuestion,
		},
	)
	serviceFake.state = cancelled

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-sessions/"+reviewSessionHandlerSessionID+"/cancel",
		"",
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("取消应返回 200，实际为 %d", recorder.Code)
	}
	if serviceFake.operation != "cancel" ||
		serviceFake.receivedResourceID != reviewSessionHandlerSessionID {
		t.Fatalf("取消没有按会话编号寻址：%s", serviceFake.receivedResourceID)
	}

	response := reviewSessionHandlerDecodeSession(t, recorder)
	if response.Status != model.ReviewSessionStatusCancelled ||
		response.NextAction != service.ReviewNextActionCompleted {
		t.Fatalf("取消后的会话状态不正确：%+v", response)
	}
}

// TestReviewSessionHandlerRetryableFailureAsksForRetry 验证可重试失败不新开会话。
func TestReviewSessionHandlerRetryableFailureAsksForRetry(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	serviceFake.state = reviewSessionHandlerState(
		model.ReviewSessionStatusRetryableFailed,
		1,
		nil,
		reviewSessionHandlerStep{
			ordinal:    1,
			itemStatus: model.ReviewItemStatusRetryableFailed,
			question:   reviewSessionHandlerQuestion,
			answer:     reviewSessionHandlerAnswer,
		},
	)

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/review-sessions/"+reviewSessionHandlerSessionID,
		"",
		true,
	)
	response := reviewSessionHandlerDecodeSession(t, recorder)

	if response.Status != model.ReviewSessionStatusRetryableFailed {
		t.Fatalf("会话应停在可重试失败：%s", response.Status)
	}
	if response.NextAction != reviewSessionActionRetry {
		t.Fatalf("可重试失败应提示重试，实际 %s", response.NextAction)
	}

	// 可重试失败仍然占着唯一复习位置：再点启动会被业务层按冲突拒绝。
	serviceFake.err = repository.ErrReviewSessionConflict
	recorder = performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/review-plans/"+reviewSessionHandlerPlanID+"/sessions",
		`{"request_id":"`+reviewSessionHandlerGenerateRequestID+`"}`,
		true,
	)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("可重试失败期间不应另开会话，实际为 %d", recorder.Code)
	}
}

// reviewSessionHandlerDecodeSession 解码并校验会话载荷。
func reviewSessionHandlerDecodeSession(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) reviewSessionResponse {
	t.Helper()

	var response reviewSessionResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ID != reviewSessionHandlerSessionID {
		t.Fatalf("会话编号不正确：%+v", response)
	}

	return response
}

// TestReviewSessionHandlerRateLimitResponses 确认开始复习会话与复习运行主动重试
// 把 AI 准入失败映射成 429/503，业务与仓储错误仍按原样映射。
func TestReviewSessionHandlerRateLimitResponses(t *testing.T) {
	testCases := []struct {
		name string

		entry string

		err error

		expectedStatus int

		expectedCode string

		expectedRetryAfter string
	}{
		{
			name: "开始复习额度耗尽",

			entry: "start",

			err: ratelimit.NewRateLimitedError(20),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "20",
		},
		{
			name: "开始复习限流不可用",

			entry: "start",

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
		{
			name: "复习主动重试额度耗尽",

			entry: "retry",

			err: ratelimit.NewRateLimitedError(5),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "5",
		},
		{
			name: "复习主动重试限流不可用",

			entry: "retry",

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			handler, serviceFake := newReviewSessionHandlerFixture()
			serviceFake.state = nil
			serviceFake.err = testCase.err

			method := http.MethodPost
			path := "/agent-runs/" +
				reviewSessionHandlerGenerateRequestID +
				"/review-retries"
			body := `{"request_id":"` + reviewSessionHandlerRetryRequestID + `"}`
			if testCase.entry == "start" {
				path = "/me/review-plans/" +
					reviewSessionHandlerPlanID +
					"/sessions"
				body = `{"request_id":"` +
					reviewSessionHandlerGenerateRequestID +
					`"}`
			}

			recorder := performReviewSessionHandlerRequest(
				t,
				handler,
				method,
				path,
				body,
				true,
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

// TestReviewSessionHandlerKeepsBusinessErrorMapping 确认预检与父运行校验引入的
// not found 错误仍走原有 404 映射，不会被准入分流改成 503。
func TestReviewSessionHandlerKeepsBusinessErrorMapping(t *testing.T) {
	handler, serviceFake := newReviewSessionHandlerFixture()
	serviceFake.state = nil
	serviceFake.err = repository.ErrReviewSessionNotFound

	recorder := performReviewSessionHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/agent-runs/"+
			reviewSessionHandlerGenerateRequestID+
			"/review-retries",
		`{"request_id":"`+reviewSessionHandlerRetryRequestID+`"}`,
		true,
	)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf(
			"复习运行不存在应返回 404，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code == "" ||
		response.Code == "rate_limited" ||
		response.Code == "rate_limit_unavailable" {
		t.Fatalf("复习运行不存在的错误码不正确：%+v", response)
	}
}

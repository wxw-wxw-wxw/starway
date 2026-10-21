package service

import (
	"context"       // 构造取消、超时和断开的运行时上下文。
	"encoding/json" // 断言对外事件里没有隐藏内容。
	"errors"        // 构造仓储失败并判断稳定错误。
	"strings"       // 检查聚合后的公开文本。
	"testing"       // 执行复习流式编排断言。
	"time"          // 构造稳定的运行时间和截止时间。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造 Runtime 事件并校验复习契约。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 构造复习超时配置。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造复习会话、题目和运行模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 实现复习编排仓储假对象。
)

const (
	reviewAgentUserID       = "11111111-1111-4111-8111-111111111111"
	reviewAgentSessionID    = "22222222-2222-4222-8222-222222222222"
	reviewAgentConversation = "33333333-3333-4333-8333-333333333333"
	reviewAgentItemID       = "44444444-4444-4444-8444-444444444444"
	reviewAgentRunID        = "55555555-5555-4555-8555-555555555555"
	reviewAgentPlanID       = "66666666-6666-4666-8666-666666666666"
	reviewAgentNextRunID    = "77777777-7777-4777-8777-777777777777"

	reviewAgentRequestID    = "review-generate-request"
	reviewAgentEvaluateID   = "review-evaluate-request"
	reviewAgentNextRequest  = "review_generate_next"
	reviewAgentQuestion     = "求函数 f(x)=x^2 在区间 [0,2] 上的最小值。"
	reviewAgentFeedback     = "过程正确，最后一步漏掉了端点的比较。"
	reviewAgentHiddenAnswer = "隐藏标准答案：最小值为 0"
	reviewAgentHiddenReason = "隐藏内部理由：边界条件判断不完整"
)

type reviewAgentSessionFake struct {
	context *repository.ReviewRunContext

	startErr error

	questionErr error

	evaluationErr error

	questionState *repository.ReviewSessionState

	evaluationState *repository.ReviewSessionState

	started int

	failures []repository.FailReviewRunInput

	questions []ReviewQuestionSuggestion

	evaluations []ReviewEvaluationSuggestion
}

func (f *reviewAgentSessionFake) GetReviewRunContext(
	context.Context,
	string,
	string,
) (*repository.ReviewRunContext, error) {
	return f.context, nil
}

func (f *reviewAgentSessionFake) StartReviewRun(
	_ context.Context,
	_ string,
	_ string,
) (*repository.ReviewSessionState, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.started++

	return f.contextState(), nil
}

func (f *reviewAgentSessionFake) SaveReviewQuestion(
	_ context.Context,
	_ string,
	_ string,
	suggestion ReviewQuestionSuggestion,
) (*repository.ReviewSessionState, error) {
	if f.questionErr != nil {
		return nil, f.questionErr
	}
	f.questions = append(f.questions, suggestion)

	return f.questionState, nil
}

func (f *reviewAgentSessionFake) SaveReviewEvaluation(
	_ context.Context,
	_ string,
	_ string,
	suggestion ReviewEvaluationSuggestion,
) (*repository.ReviewSessionState, error) {
	if f.evaluationErr != nil {
		return nil, f.evaluationErr
	}
	f.evaluations = append(f.evaluations, suggestion)

	return f.evaluationState, nil
}

func (f *reviewAgentSessionFake) FailReviewRun(
	_ context.Context,
	_ string,
	_ string,
	errorCode string,
	errorMessage string,
	retryable bool,
) (*repository.ReviewSessionState, error) {
	f.failures = append(f.failures, repository.FailReviewRunInput{
		ErrorCode:    errorCode,
		ErrorMessage: errorMessage,
		Retryable:    retryable,
	})
	state := f.questionState
	if state == nil {
		state = f.evaluationState
	}
	if state == nil {
		return f.contextState(), nil
	}

	copied := *state
	copied.Session.Status = model.ReviewSessionStatusRetryableFailed

	return &copied, nil
}

// contextState 在没有配置结果状态时给出一份最小可用状态。
func (f *reviewAgentSessionFake) contextState() *repository.ReviewSessionState {
	if f.context == nil {
		return nil
	}

	return &repository.ReviewSessionState{
		Session: f.context.Session,
		Items:   []model.ReviewItem{f.context.Item},
	}
}

type reviewAgentPlanFake struct {
	plan *model.ReviewPlan

	err error

	calls int
}

func (f *reviewAgentPlanFake) GetByID(
	context.Context,
	string,
	string,
) (*model.ReviewPlan, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}

	return f.plan, nil
}

func reviewAgentConfig() config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:                 true,
		PendingStartTTL:         time.Minute,
		CleanupTimeout:          time.Second,
		ReviewGenerationTimeout: 2 * time.Minute,
		ReviewEvaluationTimeout: 2 * time.Minute,
	}
}

// reviewAgentRunContext 构造一条待领取的复习运行上下文。
func reviewAgentRunContext(
	mode string,
	itemStatus string,
	now time.Time,
) *repository.ReviewRunContext {
	subject := string(agentruntime.AgentSubjectMath)
	stage := string(agentruntime.AgentEducationStageMiddle)

	return &repository.ReviewRunContext{
		UserID:                     reviewAgentUserID,
		UserRole:                   model.UserRoleStudent,
		UserStatus:                 model.UserStatusActive,
		ConversationSubject:        &subject,
		ConversationEducationStage: &stage,
		KnowledgePointID:           "88888888-8888-4888-8888-888888888888",
		KnowledgePointDisplayName:  "二次函数最值",
		Run: model.AgentRun{
			ID:              reviewAgentRunID,
			ConversationID:  reviewAgentConversation,
			Mode:            mode,
			ReviewSessionID: stringReference(reviewAgentSessionID),
			ReviewItemID:    stringReference(reviewAgentItemID),
			RequestID:       reviewAgentRequestID,
			Status:          model.AgentRunStatusPending,
			Version:         1,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		Session: model.ReviewSession{
			ID:             reviewAgentSessionID,
			UserID:         reviewAgentUserID,
			ReviewPlanID:   reviewAgentPlanID,
			ConversationID: reviewAgentConversation,
			StartStage:     1,
			Status:         model.ReviewSessionStatusGenerating,
			ItemCount:      1,
			Version:        2,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		Item: model.ReviewItem{
			ID:              reviewAgentItemID,
			ReviewSessionID: reviewAgentSessionID,
			Ordinal:         1,
			Difficulty:      model.ReviewItemDifficultyMedium,
			Status:          itemStatus,
			Version:         1,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
	}
}

// reviewAgentAwaitingAnswerState 构造出题成功后的会话状态。
func reviewAgentAwaitingAnswerState(now time.Time) *repository.ReviewSessionState {
	item := model.ReviewItem{
		ID:              reviewAgentItemID,
		ReviewSessionID: reviewAgentSessionID,
		Ordinal:         1,
		Difficulty:      model.ReviewItemDifficultyMedium,
		Status:          model.ReviewItemStatusAwaitingAnswer,
		Version:         2,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	return &repository.ReviewSessionState{
		Session: model.ReviewSession{
			ID:             reviewAgentSessionID,
			ReviewPlanID:   reviewAgentPlanID,
			ConversationID: reviewAgentConversation,
			Status:         model.ReviewSessionStatusAwaitingAnswer,
			ItemCount:      1,
			Version:        3,
		},
		Items:       []model.ReviewItem{item},
		CurrentItem: &item,
	}
}

// reviewAgentNextQuestionState 构造评价成功并追加下一题后的会话状态。
//
// 仓储在同一个事务里写入评价结论并追加下一题：被评价的题目变成已完成且带
// 评价结论，会话回到 generating 并把新运行挂到 ActiveRun 上。
func reviewAgentNextQuestionState(now time.Time) *repository.ReviewSessionState {
	state := reviewAgentAwaitingAnswerState(now)
	result := model.ReviewOutcomePassed
	state.Session.Status = model.ReviewSessionStatusGenerating
	state.Session.ItemCount = 2
	state.Items[0].Status = model.ReviewItemStatusCompleted
	state.Items[0].EvaluationResult = &result
	state.ActiveRun = &model.AgentRun{
		ID:        reviewAgentNextRunID,
		Mode:      model.AgentRunModeReviewGenerate,
		RequestID: reviewAgentNextRequest,
		Status:    model.AgentRunStatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		Version:   1,
		ReviewItemID: stringReference(
			"99999999-9999-4999-8999-999999999999",
		),
	}

	return state
}

// reviewAgentCompletedState 构造整场结算后的会话状态。
func reviewAgentCompletedState(now time.Time) *repository.ReviewSessionState {
	state := reviewAgentAwaitingAnswerState(now)
	result := model.ReviewOutcomePassed
	source := model.ReviewSessionResultSourceModel
	confidence := 0.9
	finishedAt := now
	state.Session.Status = model.ReviewSessionStatusCompleted
	state.Session.Result = &result
	state.Session.ResultSource = &source
	state.Session.Confidence = &confidence
	state.Session.FinishedAt = &finishedAt
	state.Items[0].Status = model.ReviewItemStatusCompleted
	state.Items[0].EvaluationResult = &result

	return state
}

// reviewAgentSelfAssessmentState 构造转入学生自评的会话状态。
func reviewAgentSelfAssessmentState(now time.Time) *repository.ReviewSessionState {
	state := reviewAgentAwaitingAnswerState(now)
	state.Session.Status = model.ReviewSessionStatusAwaitingSelfAssessment
	state.Items[0].Status = model.ReviewItemStatusAwaitingSelfAssessment

	return state
}

func reviewAgentGenerationOutput() agentruntime.AgentRuntimeEventOutput {
	return agentruntime.AgentRuntimeEventOutput{
		Kind: agentruntime.AgentRuntimeEventOutputReviewGeneration,
		Generation: &agentruntime.AgentRuntimeReviewGenerationOutput{
			Question:       reviewAgentQuestion,
			StandardAnswer: reviewAgentHiddenAnswer,
			GradingRules:   json.RawMessage(`{"version":1,"items":[]}`),
			Difficulty:     agentruntime.AgentRuntimeReviewDifficultyMedium,
		},
	}
}

func reviewAgentEvaluationOutput() agentruntime.AgentRuntimeEventOutput {
	return agentruntime.AgentRuntimeEventOutput{
		Kind: agentruntime.AgentRuntimeEventOutputReviewEvaluation,
		Evaluation: &agentruntime.AgentRuntimeReviewEvaluationOutput{
			Result:     agentruntime.AgentRuntimeReviewResultPassed,
			Confidence: 0.82,
			Feedback:   reviewAgentFeedback,
			Reason:     reviewAgentHiddenReason,
		},
	}
}

// reviewAgentRuntime 构造一个把固定事件序列推给编排服务的 Runtime 假对象。
func reviewAgentRuntime(
	t *testing.T,
	events func(
		agentruntime.AgentRuntimeRequest,
	) []agentruntime.AgentRuntimeEvent,
) *agentRunStreamRuntimeFake {
	t.Helper()

	return &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			for _, event := range events(request) {
				if err := onEvent(event); err != nil {
					return err
				}
			}

			return nil
		},
	}
}

// collectReviewEvents 执行一次复习运行并收集对外事件。
func collectReviewEvents(
	t *testing.T,
	streamService *ReviewAgentStreamService,
	requestID string,
	ctx context.Context,
) ([]ReviewAgentStreamEvent, error) {
	t.Helper()

	events := make([]ReviewAgentStreamEvent, 0)

	err := streamService.Stream(
		ctx,
		reviewAgentUserID,
		requestID,
		func(event ReviewAgentStreamEvent) error {
			events = append(events, event)

			return nil
		},
	)

	return events, err
}

func TestReviewAgentStreamServiceGeneratesQuestion(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			reviewAgentAssertRequest(t, request, agentruntime.AgentRunModeReviewGenerate)

			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventProgress,
					RequestID: request.RequestID,
					Stage:     agentruntime.AgentProgressStageGeneratingAnswer,
				},
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentQuestion,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("复习出题执行失败：%v", err)
	}

	if sessions.started != 1 || len(sessions.questions) != 1 {
		t.Fatalf("复习出题应领取一次运行并落库一道题：%+v", sessions)
	}
	if len(events) != 4 ||
		events[0].Type != ReviewAgentStreamEventStarted ||
		events[1].Type != ReviewAgentStreamEventProgress ||
		events[2].Type != ReviewAgentStreamEventDelta ||
		events[3].Type != ReviewAgentStreamEventCompleted {
		t.Fatalf("复习出题事件顺序不正确：%+v", events)
	}
	if events[2].Content != reviewAgentQuestion ||
		events[3].Content != reviewAgentQuestion {
		t.Fatalf("复习出题只应公开题面：%+v", events[2:])
	}
	if events[3].NextAction != ReviewNextActionAnswer ||
		events[3].ItemOrdinal != 1 ||
		events[3].ItemDifficulty != model.ReviewItemDifficultyMedium ||
		events[3].SessionStatus != model.ReviewSessionStatusAwaitingAnswer {
		t.Fatalf("复习出题完成事件缺少题号、难度或下一步动作：%+v", events[3])
	}

	question := sessions.questions[0]
	if question.Question != reviewAgentQuestion ||
		question.StandardAnswer != reviewAgentHiddenAnswer ||
		question.Difficulty != model.ReviewItemDifficultyMedium ||
		len(question.GradingRules) == 0 {
		t.Fatalf("隐藏答案与评分规则应只入库：%+v", question)
	}

	reviewAgentAssertNoHiddenContent(t, events)
}

func TestReviewAgentStreamServiceBuffersDeltasUntilCommit(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "求函数 f(x)=x^2 ",
				},
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "在区间 [0,2] 上的最小值。",
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	persistedBeforeDelta := false
	events := make([]ReviewAgentStreamEvent, 0)
	err := streamService.Stream(
		context.Background(),
		reviewAgentUserID,
		reviewAgentRequestID,
		func(event ReviewAgentStreamEvent) error {
			if event.Type == ReviewAgentStreamEventDelta &&
				len(sessions.questions) == 0 {
				persistedBeforeDelta = true
			}
			events = append(events, event)

			return nil
		},
	)
	if err != nil {
		t.Fatalf("复习出题执行失败：%v", err)
	}
	if persistedBeforeDelta {
		t.Fatal("复习公开文本必须在数据库事务提交之后才发送")
	}
	if len(events) != 4 ||
		events[1].Content != "求函数 f(x)=x^2 " ||
		events[2].Content != "在区间 [0,2] 上的最小值。" ||
		events[3].Content != reviewAgentQuestion {
		t.Fatalf("缓冲的公开文本应按原始分片补发：%+v", events)
	}
}

func TestReviewAgentStreamServiceEvaluatesAnswer(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewEvaluate,
			model.ReviewItemStatusPendingEvaluation,
			now,
		),
		evaluationState: reviewAgentNextQuestionState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			reviewAgentAssertRequest(t, request, agentruntime.AgentRunModeReviewEvaluate)

			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentFeedback,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentEvaluationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("复习评价执行失败：%v", err)
	}

	if len(sessions.evaluations) != 1 {
		t.Fatalf("复习评价应把结论落库一次：%+v", sessions.evaluations)
	}
	suggestion := sessions.evaluations[0]
	if suggestion.Result != model.ReviewOutcomePassed ||
		suggestion.Feedback != reviewAgentFeedback ||
		suggestion.Reason != reviewAgentHiddenReason ||
		suggestion.Confidence != 0.82 {
		t.Fatalf("复习评价建议不正确：%+v", suggestion)
	}

	completed := events[len(events)-1]
	if completed.Type != ReviewAgentStreamEventCompleted ||
		completed.Result != model.ReviewOutcomePassed ||
		completed.NextAction != ReviewNextActionStreamNextQuestion ||
		completed.NextRequestID != reviewAgentNextRequest ||
		completed.SessionStatus != model.ReviewSessionStatusGenerating {
		t.Fatalf("复习评价完成事件应带出下一步动作：%+v", completed)
	}

	reviewAgentAssertNoHiddenContent(t, events)
}

func TestReviewAgentStreamServiceCompletesSession(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewEvaluate,
			model.ReviewItemStatusPendingEvaluation,
			now,
		),
		evaluationState: reviewAgentCompletedState(now),
	}
	nextReviewAt := now.Add(72 * time.Hour)
	plans := &reviewAgentPlanFake{
		plan: &model.ReviewPlan{
			ID:           reviewAgentPlanID,
			UserID:       reviewAgentUserID,
			NextReviewAt: nextReviewAt,
		},
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentFeedback,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentEvaluationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		plans,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("复习评价执行失败：%v", err)
	}

	completed := events[len(events)-1]
	if completed.NextAction != ReviewNextActionCompleted ||
		completed.SessionResult != model.ReviewOutcomePassed ||
		completed.SessionStatus != model.ReviewSessionStatusCompleted {
		t.Fatalf("整场结算应公开结论与完成动作：%+v", completed)
	}
	if completed.NextReviewAt == nil ||
		!completed.NextReviewAt.Equal(nextReviewAt) {
		t.Fatalf("整场结算应公开下次复习时间：%+v", completed.NextReviewAt)
	}
	if plans.calls != 1 {
		t.Fatalf("整场结算只应读一次计划：%d", plans.calls)
	}
}

func TestReviewAgentStreamServiceAwaitsSelfAssessment(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewEvaluate,
			model.ReviewItemStatusPendingEvaluation,
			now,
		),
		evaluationState: reviewAgentSelfAssessmentState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentFeedback,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentEvaluationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("复习评价执行失败：%v", err)
	}

	completed := events[len(events)-1]
	if completed.NextAction != ReviewNextActionSelfAssessment ||
		completed.NextRequestID != "" ||
		completed.NextReviewAt != nil {
		t.Fatalf("低置信度应转入学生自评：%+v", completed)
	}
}

func TestReviewAgentStreamServiceRejectsMismatchedPublicText(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "和结构化输出不一致的题面",
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("协议不一致应按安全错误结算而不是中断：%v", err)
	}

	if len(sessions.questions) != 0 {
		t.Fatal("公开文本不一致时不得落库任何题目")
	}
	for _, event := range events {
		if event.Type == ReviewAgentStreamEventDelta {
			t.Fatalf("公开文本不一致时不得补发缓冲内容：%+v", events)
		}
	}

	failure := events[len(events)-1]
	if failure.Type != ReviewAgentStreamEventError ||
		failure.ErrorCode != "runtime_protocol_error" ||
		!failure.Retryable {
		t.Fatalf("公开文本不一致应映射为协议错误：%+v", failure)
	}
	if len(sessions.failures) != 1 ||
		sessions.failures[0].ErrorCode != "runtime_protocol_error" {
		t.Fatalf("公开文本不一致应把运行标记为失败：%+v", sessions.failures)
	}
}

// TestReviewAgentStreamServiceAbandonsOnMalformedCompletedOutput 覆盖畸形完成事件。
//
// 复习与主线、旁路保持一致：内部协议被破坏时立刻中断本次运行（标记可重试），
// 由处理器在已建流的连接上补一帧不含任何模型内容的安全错误。
func TestReviewAgentStreamServiceAbandonsOnMalformedCompletedOutput(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentQuestion,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if !errors.Is(err, agentruntime.ErrRuntimeInvalidResponse) {
		t.Fatalf("缺少结构化输出应中断本次运行：%v", err)
	}

	if len(events) != 1 || events[0].Type != ReviewAgentStreamEventStarted {
		t.Fatalf("畸形完成事件之后不得再公开内容：%+v", events)
	}
	if len(sessions.questions) != 0 {
		t.Fatal("缺少结构化输出时不得落库题目")
	}
	if len(sessions.failures) != 1 ||
		sessions.failures[0].ErrorCode != "review_interrupted" ||
		!sessions.failures[0].Retryable {
		t.Fatalf("中断的运行应让会话进入可重试状态：%+v", sessions.failures)
	}
}

func TestReviewAgentStreamServiceAbandonsOnPinNotice(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventNotice,
					RequestID: request.RequestID,
					Code:      "pin_drift",
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if !errors.Is(err, agentruntime.ErrRuntimeInvalidResponse) {
		t.Fatalf("复习收到 Pin 提醒应中断本次运行：%v", err)
	}

	if len(events) != 1 || events[0].Type != ReviewAgentStreamEventStarted {
		t.Fatalf("协议不一致之后不得再公开内容：%+v", events)
	}
	if len(sessions.failures) != 1 ||
		sessions.failures[0].ErrorCode != "review_interrupted" ||
		!sessions.failures[0].Retryable {
		t.Fatalf("协议不一致的运行应让会话进入可重试状态：%+v", sessions.failures)
	}
}

func TestReviewAgentStreamServiceMapsRuntimeFailures(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name string

		streamErr error

		events []agentruntime.AgentRuntimeEvent

		code string

		retryable bool
	}{
		{
			name:      "调用超时",
			streamErr: context.DeadlineExceeded,
			code:      "review_timeout",
			retryable: true,
		},
		{
			name:      "无事件超时",
			streamErr: agentruntime.ErrRuntimeNoEventTimeout,
			code:      "review_timeout",
			retryable: true,
		},
		{
			name:      "连接失败",
			streamErr: errors.New("connection refused"),
			code:      "review_model_unavailable",
			retryable: true,
		},
		{
			name:      "协议帧损坏",
			streamErr: agentruntime.ErrRuntimeInvalidResponse,
			code:      "runtime_protocol_error",
			retryable: true,
		},
		{
			name:      "缺少终止事件",
			streamErr: agentruntime.ErrRuntimeMissingTerminal,
			code:      "runtime_protocol_error",
			retryable: true,
		},
		{
			name:      "公开文本超限",
			streamErr: agentruntime.ErrRuntimeAnswerTooLarge,
			code:      "review_output_invalid",
			retryable: true,
		},
		{
			name: "远端安全错误",
			events: []agentruntime.AgentRuntimeEvent{{
				Type:      agentruntime.AgentRuntimeEventError,
				RequestID: reviewAgentRequestID,
				Code:      "review_output_invalid",
				Message:   "复习模型返回的内容不符合要求，请重新发起本次复习",
				Retryable: true,
			}},
			code:      "review_output_invalid",
			retryable: true,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sessions := &reviewAgentSessionFake{
				context: reviewAgentRunContext(
					model.AgentRunModeReviewGenerate,
					model.ReviewItemStatusPendingGeneration,
					now,
				),
				questionState: reviewAgentAwaitingAnswerState(now),
			}
			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					for _, event := range testCase.events {
						event.RequestID = request.RequestID
						if err := onEvent(event); err != nil {
							return err
						}
					}

					return testCase.streamErr
				},
			}
			streamService := NewReviewAgentStreamService(
				sessions,
				runtimeFake,
				reviewAgentConfig(),
				nil,
			)
			streamService.now = func() time.Time { return now.Add(time.Second) }

			events, err := collectReviewEvents(
				t,
				streamService,
				reviewAgentRequestID,
				context.Background(),
			)
			if err != nil {
				t.Fatalf("复习失败应按安全错误结算：%v", err)
			}

			failure := events[len(events)-1]
			if failure.Type != ReviewAgentStreamEventError ||
				failure.ErrorCode != testCase.code ||
				failure.Retryable != testCase.retryable {
				t.Fatalf("复习失败映射不正确：%+v", failure)
			}
			if len(sessions.failures) != 1 ||
				!sessions.failures[0].Retryable {
				t.Fatalf("可重试失败应让会话进入可重试状态：%+v", sessions.failures)
			}
			if len(sessions.questions) != 0 {
				t.Fatal("失败的复习不得落库半道题")
			}
		})
	}
}

func TestReviewAgentStreamServiceDiscardsBufferOnPersistFailure(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
		questionErr:   errors.New("database offline"),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentQuestion,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("持久化失败应按安全错误结算：%v", err)
	}

	for _, event := range events {
		if event.Type == ReviewAgentStreamEventDelta ||
			event.Type == ReviewAgentStreamEventCompleted {
			t.Fatalf("事务失败时不得公开缓冲内容：%+v", events)
		}
	}
	if len(sessions.questions) != 0 {
		t.Fatal("事务回滚后不得留下半道题")
	}

	failure := events[len(events)-1]
	if failure.Type != ReviewAgentStreamEventError ||
		failure.ErrorCode != "review_persistence_failed" ||
		!failure.Retryable {
		t.Fatalf("事务失败应映射为持久化错误：%+v", failure)
	}
	if strings.Contains(failure.ErrorMessage, "database offline") {
		t.Fatalf("安全提示不得包含数据库细节：%q", failure.ErrorMessage)
	}
}

func TestReviewAgentStreamServiceMapsInvalidSuggestion(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
		questionErr:   ErrInvalidReviewSuggestion,
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentQuestion,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("模型结构问题应按安全错误结算：%v", err)
	}

	failure := events[len(events)-1]
	if failure.ErrorCode != "review_output_invalid" || !failure.Retryable {
		t.Fatalf("模型结构问题应允许学生主动重试：%+v", failure)
	}
}

func TestReviewAgentStreamServiceCancelsOnDisconnect(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			streamCtx context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			if err := onEvent(agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventDelta,
				RequestID: request.RequestID,
				Content:   reviewAgentQuestion,
			}); err != nil {
				return err
			}

			cancel()

			return streamCtx.Err()
		},
	}
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		ctx,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("客户端断开应返回取消错误：%v", err)
	}

	if len(events) != 1 || events[0].Type != ReviewAgentStreamEventStarted {
		t.Fatalf("断开后不得再公开任何内容：%+v", events)
	}
	if len(sessions.failures) != 1 ||
		sessions.failures[0].ErrorCode != "review_interrupted" ||
		!sessions.failures[0].Retryable {
		t.Fatalf("断开应把运行标记为可重试失败：%+v", sessions.failures)
	}
	if len(sessions.questions) != 0 {
		t.Fatal("断开不得落库半道题")
	}
}

func TestReviewAgentStreamServiceRejectsNotStreamableRuns(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)

	t.Run("运行已被领取", func(t *testing.T) {
		sessions := &reviewAgentSessionFake{
			context: reviewAgentRunContext(
				model.AgentRunModeReviewGenerate,
				model.ReviewItemStatusPendingGeneration,
				now,
			),
			startErr: repository.ErrReviewSessionRunConflict,
		}
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{},
			reviewAgentConfig(),
			nil,
		)
		streamService.now = func() time.Time { return now.Add(time.Second) }

		events, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRunNotStreamable) {
			t.Fatalf("重复领取应返回不可启动：%v", err)
		}
		if len(events) != 0 {
			t.Fatalf("领取失败不得发出任何事件：%+v", events)
		}
	})

	t.Run("题目状态与模式不符", func(t *testing.T) {
		sessions := &reviewAgentSessionFake{
			context: reviewAgentRunContext(
				model.AgentRunModeReviewEvaluate,
				model.ReviewItemStatusAwaitingAnswer,
				now,
			),
		}
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{},
			reviewAgentConfig(),
			nil,
		)
		streamService.now = func() time.Time { return now.Add(time.Second) }

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRunNotStreamable) {
			t.Fatalf("未作答的题不能直接评价：%v", err)
		}
		if sessions.started != 0 {
			t.Fatal("状态不符时不得领取运行")
		}
	})

	t.Run("教师不能使用复习", func(t *testing.T) {
		runContext := reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		)
		runContext.UserRole = model.UserRoleTeacher
		sessions := &reviewAgentSessionFake{context: runContext}
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{},
			reviewAgentConfig(),
			nil,
		)

		streamService.now = func() time.Time { return now.Add(time.Second) }

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAIConversationForbidden) {
			t.Fatalf("复习只属于学生本人：%v", err)
		}
	})

	t.Run("超过启动有效期", func(t *testing.T) {
		sessions := &reviewAgentSessionFake{
			context: reviewAgentRunContext(
				model.AgentRunModeReviewGenerate,
				model.ReviewItemStatusPendingGeneration,
				now,
			),
		}
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{},
			reviewAgentConfig(),
			nil,
		)
		streamService.now = func() time.Time {
			return now.Add(2 * time.Minute)
		}

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRunExpired) {
			t.Fatalf("过期运行不能启动：%v", err)
		}
	})
}

func TestReviewAgentStreamServiceDegradesWithoutRuntime(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
	}

	t.Run("Runtime 客户端不可用", func(t *testing.T) {
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{available: boolPointer(false)},
			reviewAgentConfig(),
			nil,
		)
		streamService.now = func() time.Time { return now.Add(time.Second) }

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRuntimeUnavailable) {
			t.Fatalf("Runtime 不可用应返回稳定错误：%v", err)
		}
		if sessions.started != 0 {
			t.Fatal("Runtime 不可用时不得领取运行")
		}
	})

	t.Run("复习依赖缺失", func(t *testing.T) {
		streamService := NewReviewAgentStreamService(
			nil,
			&agentRunStreamRuntimeFake{},
			reviewAgentConfig(),
			nil,
		)

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRuntimeUnavailable) {
			t.Fatalf("缺少复习依赖应返回稳定错误：%v", err)
		}
	})

	t.Run("Runtime 未启用", func(t *testing.T) {
		runtimeConfig := reviewAgentConfig()
		runtimeConfig.Enabled = false
		streamService := NewReviewAgentStreamService(
			sessions,
			&agentRunStreamRuntimeFake{},
			runtimeConfig,
			nil,
		)

		_, err := collectReviewEvents(
			t,
			streamService,
			reviewAgentRequestID,
			context.Background(),
		)
		if !errors.Is(err, ErrAgentRuntimeUnavailable) {
			t.Fatalf("Runtime 未启用应返回稳定错误：%v", err)
		}
	})
}

func TestReviewAgentStreamServiceForwardsHeartbeat(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	sessions := &reviewAgentSessionFake{
		context: reviewAgentRunContext(
			model.AgentRunModeReviewGenerate,
			model.ReviewItemStatusPendingGeneration,
			now,
		),
		questionState: reviewAgentAwaitingAnswerState(now),
	}
	runtimeFake := reviewAgentRuntime(
		t,
		func(
			request agentruntime.AgentRuntimeRequest,
		) []agentruntime.AgentRuntimeEvent {
			return []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventHeartbeat,
					RequestID: request.RequestID,
				},
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   reviewAgentQuestion,
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
					Output:    reviewAgentOutputPointer(reviewAgentGenerationOutput()),
				},
			}
		},
	)
	streamService := NewReviewAgentStreamService(
		sessions,
		runtimeFake,
		reviewAgentConfig(),
		nil,
	)
	streamService.now = func() time.Time { return now.Add(time.Second) }

	events, err := collectReviewEvents(
		t,
		streamService,
		reviewAgentRequestID,
		context.Background(),
	)
	if err != nil {
		t.Fatalf("复习出题执行失败：%v", err)
	}

	if len(events) != 4 ||
		events[1].Type != ReviewAgentStreamEventHeartbeat {
		t.Fatalf("心跳应实时转发且不携带内容：%+v", events)
	}
}

// reviewAgentAssertRequest 校验复习请求只携带编号与截止时间。
func reviewAgentAssertRequest(
	t *testing.T,
	request agentruntime.AgentRuntimeRequest,
	mode agentruntime.AgentRunMode,
) {
	t.Helper()

	if err := request.Validate(); err != nil {
		t.Fatalf("编排服务构造了非法复习请求：%v", err)
	}
	if request.Mode != mode ||
		request.RequestID != reviewAgentRequestID ||
		request.RunID != reviewAgentRunID ||
		request.User.ID != reviewAgentUserID ||
		request.User.Role != agentruntime.AgentUserRoleStudent ||
		request.Conversation.ID != reviewAgentConversation ||
		request.Conversation.Subject != agentruntime.AgentSubjectMath ||
		request.Conversation.EducationStage != agentruntime.AgentEducationStageMiddle ||
		request.Locale != agentruntime.AgentLocaleChinese {
		t.Fatalf("复习请求模式或上下文不正确：%+v", request)
	}
	if request.ReviewSessionID == nil ||
		*request.ReviewSessionID != reviewAgentSessionID ||
		request.ReviewItemID == nil ||
		*request.ReviewItemID != reviewAgentItemID {
		t.Fatalf("复习请求必须携带会话与题目编号：%+v", request)
	}
	if request.Message != (agentruntime.AgentRuntimeMessage{}) ||
		request.ContextPolicy != (agentruntime.AgentRuntimeContextPolicy{}) ||
		request.SideThreadID != nil ||
		request.AnchorMessageID != nil {
		t.Fatalf("复习请求不得携带消息、上下文策略或旁路标识：%+v", request)
	}

	expected := reviewAgentConfig().ReviewGenerationTimeout
	if mode == agentruntime.AgentRunModeReviewEvaluate {
		expected = reviewAgentConfig().ReviewEvaluationTimeout
	}
	if request.DeadlineAt.Sub(request.DeadlineAt.Add(-expected)) != expected {
		t.Fatalf("复习截止时间应使用本模式的总超时：%+v", request.DeadlineAt)
	}
}

// reviewAgentAssertNoHiddenContent 断言对外事件里没有隐藏答案与内部理由。
func reviewAgentAssertNoHiddenContent(
	t *testing.T,
	events []ReviewAgentStreamEvent,
) {
	t.Helper()

	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatalf("复习事件无法序列化：%v", err)
	}

	for _, hidden := range []string{
		reviewAgentHiddenAnswer,
		reviewAgentHiddenReason,
		"standard_answer",
		"grading_rules",
	} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("对外事件泄露了隐藏内容 %q：%s", hidden, encoded)
		}
	}
}

func reviewAgentOutputPointer(
	output agentruntime.AgentRuntimeEventOutput,
) *agentruntime.AgentRuntimeEventOutput {
	return &output
}

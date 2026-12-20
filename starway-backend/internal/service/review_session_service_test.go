package service

import (
	"context"       // 为复习生命周期假依赖提供上下文参数。
	"encoding/json" // 构造评分规则与断言隐藏字段。
	"errors"        // 注入并断言稳定错误。
	"reflect"       // 比较调用顺序。
	"strings"       // 构造超长文本并断言拼接出的编号。
	"testing"       // 提供 Go 表驱动测试能力。
	"time"          // 构造可注入时钟和期望时间。
	"unicode/utf8"  // 按字符数构造边界长度。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造复习题目、结论与运行断言。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言 AI 准入与降级错误。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造聚合事务结果。
)

const (
	reviewSessionServiceUserID    = "11111111-1111-1111-1111-111111111111"
	reviewSessionServicePlanID    = "22222222-2222-2222-2222-222222222222"
	reviewSessionServiceID        = "33333333-3333-3333-3333-333333333333"
	reviewSessionServiceRunID     = "44444444-4444-4444-4444-444444444444"
	reviewSessionServiceItemID    = "55555555-5555-5555-5555-555555555555"
	reviewSessionServiceRequestID = "66666666-6666-6666-6666-666666666666"
)

var reviewSessionServiceFixedNow = time.Date(
	2026,
	time.September,
	15,
	9,
	30,
	0,
	0,
	time.UTC,
)

type reviewSessionServiceFakeUserReader struct {
	user *model.User
	err  error
}

func (f *reviewSessionServiceFakeUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.user == nil || f.user.ID != userID {
		return nil, repository.ErrUserNotFound
	}

	return f.user, nil
}

type reviewSessionServiceFakeStore struct {
	state *repository.ReviewSessionState
	err   error

	item    *model.ReviewItem
	itemErr error

	runContext    *repository.ReviewRunContext
	runContextErr error

	// runContextsByRequestID 预置按编号查询运行上下文的结果，未预置时回退
	// 到 runContext，用来区分父运行与本次新编号。
	runContextsByRequestID map[string]reviewRunContextLookup

	// runContextsByRunID 预置按运行编号查询运行上下文的结果，未预置时回退
	// 到 runContext，用来区分父运行与本次新编号。
	runContextsByRunID map[string]reviewRunContextLookup

	// steps 记录调用轨迹，用来断言准入发生在写库之前。
	steps *[]string

	detail    *repository.ReviewSessionState
	detailErr error

	active    *repository.ReviewSessionState
	activeErr error

	page    *repository.ReviewSessionPage
	pageErr error

	startInput          *repository.StartReviewSessionInput
	startRunInput       *repository.StartReviewRunInput
	questionInput       *repository.SaveGeneratedQuestionInput
	answerInput         *repository.SubmitReviewAnswerInput
	evaluationInput     *repository.SaveEvaluationInput
	selfAssessmentInput *repository.SaveSelfAssessmentInput
	cancelInput         *repository.CancelReviewSessionInput
	failInput           *repository.FailReviewRunInput
	retryInput          *repository.RetryReviewRunInput

	listPlanID string
	listLimit  int
	listOffset int
}

// reviewRunContextLookup 表示一次按编号查询运行上下文的预置结果。
type reviewRunContextLookup struct {
	context *repository.ReviewRunContext

	err error
}

// record 追加一次调用轨迹。
func (s *reviewSessionServiceFakeStore) record(step string) {
	if s.steps == nil {
		return
	}

	*s.steps = append(*s.steps, step)
}

func (s *reviewSessionServiceFakeStore) Start(
	ctx context.Context,
	input repository.StartReviewSessionInput,
) (*repository.ReviewSessionState, error) {
	s.record("start")

	s.startInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) GetDetail(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.ReviewSessionState, error) {
	if s.detailErr != nil {
		return nil, s.detailErr
	}

	return s.detail, s.err
}

func (s *reviewSessionServiceFakeStore) GetActive(
	ctx context.Context,
	userID string,
) (*repository.ReviewSessionState, error) {
	if s.activeErr != nil {
		return nil, s.activeErr
	}

	return s.active, s.err
}

func (s *reviewSessionServiceFakeStore) ListByPlan(
	ctx context.Context,
	userID string,
	planID string,
	limit int,
	offset int,
) (*repository.ReviewSessionPage, error) {
	s.listPlanID = planID
	s.listLimit = limit
	s.listOffset = offset

	if s.pageErr != nil {
		return nil, s.pageErr
	}

	return s.page, s.err
}

func (s *reviewSessionServiceFakeStore) GetCurrentItem(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.ReviewItem, error) {
	return s.item, s.itemErr
}

func (s *reviewSessionServiceFakeStore) GetRunContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.ReviewRunContext, error) {
	s.record("run:" + requestID)

	if lookup, ok := s.runContextsByRequestID[requestID]; ok {
		return lookup.context, lookup.err
	}

	return s.runContext, s.runContextErr
}

func (s *reviewSessionServiceFakeStore) GetRunContextByRunID(
	ctx context.Context,
	userID string,
	runID string,
) (*repository.ReviewRunContext, error) {
	s.record("run:" + runID)

	if lookup, ok := s.runContextsByRunID[runID]; ok {
		return lookup.context, lookup.err
	}

	return s.runContext, s.runContextErr
}

func (s *reviewSessionServiceFakeStore) StartRun(
	ctx context.Context,
	input repository.StartReviewRunInput,
) (*repository.ReviewSessionState, error) {
	s.startRunInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) SaveGeneratedQuestion(
	ctx context.Context,
	input repository.SaveGeneratedQuestionInput,
) (*repository.ReviewSessionState, error) {
	s.questionInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) SubmitAnswer(
	ctx context.Context,
	input repository.SubmitReviewAnswerInput,
) (*repository.ReviewSessionState, error) {
	s.answerInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) SaveEvaluation(
	ctx context.Context,
	input repository.SaveEvaluationInput,
) (*repository.ReviewSessionState, error) {
	s.evaluationInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) SaveSelfAssessment(
	ctx context.Context,
	input repository.SaveSelfAssessmentInput,
) (*repository.ReviewSessionState, error) {
	s.selfAssessmentInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) Cancel(
	ctx context.Context,
	input repository.CancelReviewSessionInput,
) (*repository.ReviewSessionState, error) {
	s.cancelInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) FailRun(
	ctx context.Context,
	input repository.FailReviewRunInput,
) (*repository.ReviewSessionState, error) {
	s.failInput = &input

	return s.state, s.err
}

func (s *reviewSessionServiceFakeStore) RetryRun(
	ctx context.Context,
	input repository.RetryReviewRunInput,
) (*repository.ReviewSessionState, error) {
	s.record("retry")

	s.retryInput = &input

	return s.state, s.err
}

// newReviewSessionServiceFixture 构造一个学生身份可用的复习生命周期服务。
func newReviewSessionServiceFixture() (
	*ReviewSessionService,
	*reviewSessionServiceFakeUserReader,
	*reviewSessionServiceFakeStore,
) {
	users := &reviewSessionServiceFakeUserReader{
		user: &model.User{
			ID:     reviewSessionServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	store := &reviewSessionServiceFakeStore{
		state: &repository.ReviewSessionState{
			Session: model.ReviewSession{ID: reviewSessionServiceID},
		},
	}
	reviewService, err := NewReviewSessionService(
		users,
		store,
		&fakeAIServiceAdmission{},
	)
	if err != nil {
		panic("创建测试复习服务失败：" + err.Error())
	}
	reviewService.now = func() time.Time { return reviewSessionServiceFixedNow }

	return reviewService, users, store
}

// reviewSessionServiceEvaluateContext 构造一次评价运行的已授权上下文。
func reviewSessionServiceEvaluateContext(
	itemStatus string,
	difficulty string,
	ordinal int,
) *repository.ReviewRunContext {
	return &repository.ReviewRunContext{
		Run: model.AgentRun{
			ID:   reviewSessionServiceRunID,
			Mode: model.AgentRunModeReviewEvaluate,
		},
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Item: model.ReviewItem{
			ID:              reviewSessionServiceItemID,
			ReviewSessionID: reviewSessionServiceID,
			Ordinal:         ordinal,
			Difficulty:      difficulty,
			Status:          itemStatus,
		},
	}
}

// reviewSessionServiceCompletedItem 构造一道已经完成的历史题目。
func reviewSessionServiceCompletedItem(
	ordinal int,
	result string,
) model.ReviewItem {
	return model.ReviewItem{
		Ordinal:          ordinal,
		Difficulty:       model.ReviewItemDifficultyMedium,
		Status:           model.ReviewItemStatusCompleted,
		EvaluationResult: &result,
	}
}

func TestReviewSessionServiceStartReviewSession(t *testing.T) {
	tests := []struct {
		name     string
		planID   string
		request  string
		early    bool
		user     *model.User
		expected error
	}{
		{
			name:     "计划编号不是 UUID",
			planID:   "not-a-uuid",
			request:  reviewSessionServiceRequestID,
			expected: ErrInvalidReviewPlanID,
		},
		{
			name:     "缺少幂等请求编号",
			planID:   reviewSessionServicePlanID,
			request:  "  ",
			expected: ErrInvalidReviewRequestID,
		},
		{
			name:     "幂等请求编号超长",
			planID:   reviewSessionServicePlanID,
			request:  strings.Repeat("a", MaxAgentRequestIDLength+1),
			expected: ErrInvalidReviewRequestID,
		},
		{
			name:     "不是学生",
			planID:   reviewSessionServicePlanID,
			request:  reviewSessionServiceRequestID,
			user:     &model.User{ID: reviewSessionServiceUserID, Role: model.UserRoleTeacher, Status: model.UserStatusActive},
			expected: ErrAIConversationForbidden,
		},
		{
			name:     "账号不可用",
			planID:   reviewSessionServicePlanID,
			request:  reviewSessionServiceRequestID,
			user:     &model.User{ID: reviewSessionServiceUserID, Role: model.UserRoleStudent, Status: model.UserStatusDisabled},
			expected: ErrUserDisabled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, store := newReviewSessionServiceFixture()
			if test.user != nil {
				users.user = test.user
			}

			state, err := service.StartReviewSession(
				context.Background(),
				reviewSessionServiceUserID,
				StartReviewInput{
					PlanID:     test.planID,
					RequestID:  test.request,
					AllowEarly: test.early,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.startInput != nil {
				t.Fatalf("校验失败时不应调用仓储：%+v", store.startInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceStartReviewSessionUsesServerClock(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	state, err := service.StartReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		StartReviewInput{
			PlanID:     reviewSessionServicePlanID,
			RequestID:  reviewSessionServiceRequestID,
			AllowEarly: true,
		},
	)
	if err != nil {
		t.Fatalf("开始复习不应失败：%v", err)
	}
	if state == nil {
		t.Fatal("开始复习应返回会话状态")
	}
	if store.startInput == nil {
		t.Fatal("开始复习应调用仓储")
	}
	if !store.startInput.Now.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("到期判断应使用服务端时钟，实际 %v", store.startInput.Now)
	}
	if store.startInput.Now.Location() != time.UTC {
		t.Fatalf("时间应统一为 UTC，实际 %v", store.startInput.Now.Location())
	}
	if !store.startInput.AllowEarly {
		t.Fatal("提前复习标记应透传到仓储")
	}
	if store.startInput.RequestID != reviewSessionServiceRequestID {
		t.Fatalf("幂等编号应透传，实际 %q", store.startInput.RequestID)
	}
}

func TestReviewSessionServiceGetCurrentReviewItem(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.item = &model.ReviewItem{
		ID:     reviewSessionServiceItemID,
		Status: model.ReviewItemStatusAwaitingAnswer,
	}

	item, err := service.GetCurrentReviewItem(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	)
	if err != nil {
		t.Fatalf("读取当前题不应失败：%v", err)
	}
	if item == nil || item.ID != reviewSessionServiceItemID {
		t.Fatalf("应返回当前题，实际 %+v", item)
	}

	if _, err := service.GetCurrentReviewItem(
		context.Background(),
		reviewSessionServiceUserID,
		"not-a-uuid",
	); !errors.Is(err, ErrInvalidReviewSessionID) {
		t.Fatalf("非法会话编号应返回 %v，实际 %v", ErrInvalidReviewSessionID, err)
	}
}

func TestReviewSessionServiceSaveReviewQuestion(t *testing.T) {
	validRules := json.RawMessage(`{"steps":["第一步"],"score":5}`)

	tests := []struct {
		name       string
		suggestion ReviewQuestionSuggestion
		item       *model.ReviewItem
		expected   error
	}{
		{
			name: "难度非法",
			suggestion: ReviewQuestionSuggestion{
				Question:       "求导数",
				StandardAnswer: "答案",
				GradingRules:   validRules,
				Difficulty:     "impossible",
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "题目为空",
			suggestion: ReviewQuestionSuggestion{
				Question:       "   ",
				StandardAnswer: "答案",
				GradingRules:   validRules,
				Difficulty:     model.ReviewItemDifficultyMedium,
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "题目超长",
			suggestion: ReviewQuestionSuggestion{
				Question:       strings.Repeat("题", model.ReviewItemMaxQuestionLength+1),
				StandardAnswer: "答案",
				GradingRules:   validRules,
				Difficulty:     model.ReviewItemDifficultyMedium,
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "参考答案超长",
			suggestion: ReviewQuestionSuggestion{
				Question:       "求导数",
				StandardAnswer: strings.Repeat("答", model.ReviewItemMaxStandardAnswerLength+1),
				GradingRules:   validRules,
				Difficulty:     model.ReviewItemDifficultyMedium,
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "评分规则不是 JSON",
			suggestion: ReviewQuestionSuggestion{
				Question:       "求导数",
				StandardAnswer: "答案",
				GradingRules:   json.RawMessage(`{"steps":`),
				Difficulty:     model.ReviewItemDifficultyMedium,
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "评分规则不是对象",
			suggestion: ReviewQuestionSuggestion{
				Question:       "求导数",
				StandardAnswer: "答案",
				GradingRules:   json.RawMessage(`[1,2,3]`),
				Difficulty:     model.ReviewItemDifficultyMedium,
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "模型改动了出题时定好的难度",
			suggestion: ReviewQuestionSuggestion{
				Question:       "求导数",
				StandardAnswer: "答案",
				GradingRules:   validRules,
				Difficulty:     model.ReviewItemDifficultyAdvanced,
			},
			item: &model.ReviewItem{
				ID:         reviewSessionServiceItemID,
				Ordinal:    1,
				Difficulty: model.ReviewItemDifficultyMedium,
				Status:     model.ReviewItemStatusPendingGeneration,
			},
			expected: ErrInvalidReviewSuggestion,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()
			if test.item != nil {
				store.runContext = &repository.ReviewRunContext{
					Run:     model.AgentRun{Mode: model.AgentRunModeReviewGenerate},
					Session: model.ReviewSession{ID: reviewSessionServiceID},
					Item:    *test.item,
				}
			}

			state, err := service.SaveReviewQuestion(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceRunID,
				test.suggestion,
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.questionInput != nil {
				t.Fatalf("校验失败时不应调用仓储：%+v", store.questionInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceSaveReviewQuestionKeepsHiddenFields(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = &repository.ReviewRunContext{
		Run:     model.AgentRun{Mode: model.AgentRunModeReviewGenerate},
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Item: model.ReviewItem{
			ID:         reviewSessionServiceItemID,
			Ordinal:    1,
			Difficulty: model.ReviewItemDifficultyMedium,
			Status:     model.ReviewItemStatusPendingGeneration,
		},
	}

	suggestion := ReviewQuestionSuggestion{
		Question:       "  求下列函数的导数  ",
		StandardAnswer: "使用链式法则：2x",
		GradingRules:   json.RawMessage(`{"score":5}`),
		Difficulty:     model.ReviewItemDifficultyMedium,
	}

	state, err := service.SaveReviewQuestion(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		suggestion,
	)
	if err != nil {
		t.Fatalf("保存题目不应失败：%v", err)
	}
	if state == nil {
		t.Fatal("保存题目应返回会话状态")
	}
	if store.questionInput == nil {
		t.Fatal("保存题目应调用仓储")
	}
	if store.questionInput.StandardAnswer != suggestion.StandardAnswer {
		t.Fatalf("参考答案应入库，实际 %q", store.questionInput.StandardAnswer)
	}
	if string(store.questionInput.GradingRules) != string(suggestion.GradingRules) {
		t.Fatalf("评分规则应入库，实际 %s", store.questionInput.GradingRules)
	}
	if !store.questionInput.CompletedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("完成时间应取自时钟，实际 %v", store.questionInput.CompletedAt)
	}

	if _, err := service.SaveReviewQuestion(
		context.Background(),
		reviewSessionServiceUserID,
		"not-a-uuid",
		suggestion,
	); !errors.Is(err, ErrInvalidReviewRunID) {
		t.Fatalf("非法运行编号应返回 %v，实际 %v", ErrInvalidReviewRunID, err)
	}
}

func TestReviewSessionServiceSubmitReviewAnswer(t *testing.T) {
	tests := []struct {
		name     string
		answer   string
		request  string
		expected error
	}{
		{
			name:     "答案为空",
			answer:   "  \n ",
			request:  reviewSessionServiceRequestID,
			expected: ErrInvalidReviewAnswer,
		},
		{
			name:     "答案超长",
			answer:   strings.Repeat("答", model.ReviewItemMaxAnswerLength+1),
			request:  reviewSessionServiceRequestID,
			expected: repository.ErrReviewSessionInvalidContent,
		},
		{
			name:     "缺少幂等请求编号",
			answer:   "解：x=1",
			request:  "",
			expected: ErrInvalidReviewRequestID,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()

			state, err := service.SubmitReviewAnswer(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceID,
				SubmitReviewAnswerInput{
					Answer:    test.answer,
					RequestID: test.request,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.answerInput != nil {
				t.Fatalf("校验失败时不应调用仓储：%+v", store.answerInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceSubmitReviewAnswerTrimsContent(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	if _, err := service.SubmitReviewAnswer(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
		SubmitReviewAnswerInput{
			Answer:    "\n  解：由题意得 x = 1  \n",
			RequestID: " " + reviewSessionServiceRequestID + " ",
		},
	); err != nil {
		t.Fatalf("提交答案不应失败：%v", err)
	}
	if store.answerInput == nil {
		t.Fatal("提交答案应调用仓储")
	}
	if store.answerInput.Answer != "解：由题意得 x = 1" {
		t.Fatalf("答案应去掉首尾空白，实际 %q", store.answerInput.Answer)
	}
	if store.answerInput.RequestID != reviewSessionServiceRequestID {
		t.Fatalf("幂等编号应去掉首尾空白，实际 %q", store.answerInput.RequestID)
	}
	if !store.answerInput.SubmittedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("提交时间应取自时钟，实际 %v", store.answerInput.SubmittedAt)
	}
}

func TestReviewSessionServiceDecideReviewProgress(t *testing.T) {
	tests := []struct {
		name string

		difficulty string

		priorResults []string

		result     string
		confidence float64

		expectedItemStatus string
		expectedDifficulty string
		expectedCompletion string
	}{
		{
			name:               "首题高置信度通过直接结算",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomePassed,
			confidence:         0.9,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomePassed,
		},
		{
			name:               "首题高置信度失败直接结算",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomeFailed,
			confidence:         1,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomeFailed,
		},
		{
			name:               "首题部分掌握继续同级澄清",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomePartial,
			confidence:         0.95,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyMedium,
		},
		{
			name:               "置信度刚好到门槛也算确定",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomePassed,
			confidence:         ReviewSessionConfidenceThreshold,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomePassed,
		},
		{
			name:               "首题低置信度通过提高难度",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomePassed,
			confidence:         ReviewSessionConfidenceThreshold - 0.01,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyAdvanced,
		},
		{
			name:               "首题低置信度失败降低难度",
			difficulty:         model.ReviewItemDifficultyMedium,
			result:             model.ReviewOutcomeFailed,
			confidence:         0.1,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyBasic,
		},
		{
			name:               "基础题答错仍停在基础难度",
			difficulty:         model.ReviewItemDifficultyBasic,
			result:             model.ReviewOutcomeFailed,
			confidence:         0.2,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyBasic,
		},
		{
			name:               "进阶题答对仍停在进阶难度",
			difficulty:         model.ReviewItemDifficultyAdvanced,
			result:             model.ReviewOutcomePassed,
			confidence:         0.2,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyAdvanced,
		},
		{
			name:               "两题都通过结算为通过",
			difficulty:         model.ReviewItemDifficultyAdvanced,
			priorResults:       []string{model.ReviewOutcomePassed},
			result:             model.ReviewOutcomePassed,
			confidence:         0.8,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomePassed,
		},
		{
			name:               "两题都失败结算为失败",
			difficulty:         model.ReviewItemDifficultyBasic,
			priorResults:       []string{model.ReviewOutcomeFailed},
			result:             model.ReviewOutcomeFailed,
			confidence:         0.8,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomeFailed,
		},
		{
			name:               "两题结论冲突进入第三题",
			difficulty:         model.ReviewItemDifficultyAdvanced,
			priorResults:       []string{model.ReviewOutcomePassed},
			result:             model.ReviewOutcomeFailed,
			confidence:         0.9,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyMedium,
		},
		{
			name:               "两题里出现部分掌握进入第三题",
			difficulty:         model.ReviewItemDifficultyMedium,
			priorResults:       []string{model.ReviewOutcomePassed},
			result:             model.ReviewOutcomePartial,
			confidence:         0.9,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedDifficulty: model.ReviewItemDifficultyMedium,
		},
		{
			name:               "第三题两题通过结算为通过",
			difficulty:         model.ReviewItemDifficultyMedium,
			priorResults:       []string{model.ReviewOutcomePassed, model.ReviewOutcomeFailed},
			result:             model.ReviewOutcomePassed,
			confidence:         0.7,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomePassed,
		},
		{
			name:               "第三题两题失败结算为失败",
			difficulty:         model.ReviewItemDifficultyBasic,
			priorResults:       []string{model.ReviewOutcomeFailed, model.ReviewOutcomePartial},
			result:             model.ReviewOutcomeFailed,
			confidence:         0.7,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomeFailed,
		},
		{
			name:               "第三题没有多数结论结算为部分掌握",
			difficulty:         model.ReviewItemDifficultyMedium,
			priorResults:       []string{model.ReviewOutcomePassed, model.ReviewOutcomePartial},
			result:             model.ReviewOutcomeFailed,
			confidence:         0.7,
			expectedItemStatus: model.ReviewItemStatusCompleted,
			expectedCompletion: model.ReviewOutcomePartial,
		},
		{
			name:               "第三题仍然低置信度转学生自评",
			difficulty:         model.ReviewItemDifficultyMedium,
			priorResults:       []string{model.ReviewOutcomePassed, model.ReviewOutcomePartial},
			result:             model.ReviewOutcomeFailed,
			confidence:         0.2,
			expectedItemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
		},
		{
			name:               "第三题低置信度的部分掌握同样转学生自评",
			difficulty:         model.ReviewItemDifficultyMedium,
			priorResults:       []string{model.ReviewOutcomePassed, model.ReviewOutcomeFailed},
			result:             model.ReviewOutcomePartial,
			confidence:         0.5,
			expectedItemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			decision := decideReviewProgress(
				test.difficulty,
				test.priorResults,
				ReviewEvaluationSuggestion{
					Result:     test.result,
					Confidence: test.confidence,
					Feedback:   "反馈",
				},
			)

			if decision.itemStatus != test.expectedItemStatus {
				t.Fatalf(
					"题目状态应为 %q，实际 %q",
					test.expectedItemStatus,
					decision.itemStatus,
				)
			}
			if decision.nextDifficulty != test.expectedDifficulty {
				t.Fatalf(
					"下一题难度应为 %q，实际 %q",
					test.expectedDifficulty,
					decision.nextDifficulty,
				)
			}
			if decision.completionResult != test.expectedCompletion {
				t.Fatalf(
					"整场结论应为 %q，实际 %q",
					test.expectedCompletion,
					decision.completionResult,
				)
			}

			// 冻结文档第 16 节的三条去向互斥：要么继续出题，要么结算，要么自评。
			nextItem := decision.nextDifficulty != ""
			completion := decision.completionResult != ""
			selfAssessment :=
				decision.itemStatus == model.ReviewItemStatusAwaitingSelfAssessment
			if nextItem && completion {
				t.Fatal("继续出题与结算不能同时发生")
			}
			if selfAssessment && (nextItem || completion) {
				t.Fatal("转入自评时不能再出题或结算")
			}
			if !nextItem && !completion && !selfAssessment {
				t.Fatal("评价之后必须给出唯一下一步")
			}
		})
	}
}

func TestReviewSessionServiceDecideReviewProgressNeverExceedsMaxItems(t *testing.T) {
	// 题数上限是硬约束：历史里已经有三道题时不会再给出第四题，结论只看最后
	// 三道题。历史多出的一条会被截断，留下的三题是"失败、部分掌握、失败"，
	// 两题失败按第 16 节结算为失败，而不是因为结果条数超出规则表就转去自评。
	decision := decideReviewProgress(
		model.ReviewItemDifficultyMedium,
		[]string{
			model.ReviewOutcomePassed,
			model.ReviewOutcomeFailed,
			model.ReviewOutcomePartial,
		},
		ReviewEvaluationSuggestion{
			Result:     model.ReviewOutcomeFailed,
			Confidence: 0.9,
		},
	)
	if decision.nextDifficulty != "" {
		t.Fatalf("达到题数上限时不应再出题，实际 %q", decision.nextDifficulty)
	}
	if decision.completionResult != model.ReviewOutcomeFailed {
		t.Fatalf("三题之后应给出确定结论，实际 %q", decision.completionResult)
	}
	if decision.itemStatus != model.ReviewItemStatusCompleted {
		t.Fatalf("题目应完成，实际 %q", decision.itemStatus)
	}
}

func TestReviewSessionServiceSaveReviewEvaluationValidatesSuggestion(t *testing.T) {
	tests := []struct {
		name       string
		suggestion ReviewEvaluationSuggestion
		context    *repository.ReviewRunContext
		expected   error
	}{
		{
			name: "结论取值非法",
			suggestion: ReviewEvaluationSuggestion{
				Result:     "maybe",
				Confidence: 0.9,
				Feedback:   "反馈",
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "置信度越界",
			suggestion: ReviewEvaluationSuggestion{
				Result:     model.ReviewOutcomePassed,
				Confidence: 1.5,
				Feedback:   "反馈",
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "置信度为负",
			suggestion: ReviewEvaluationSuggestion{
				Result:     model.ReviewOutcomePassed,
				Confidence: -0.1,
				Feedback:   "反馈",
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "反馈为空",
			suggestion: ReviewEvaluationSuggestion{
				Result:     model.ReviewOutcomePassed,
				Confidence: 0.9,
				Feedback:   "   ",
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "反馈超长",
			suggestion: ReviewEvaluationSuggestion{
				Result:     model.ReviewOutcomePassed,
				Confidence: 0.9,
				Feedback:   strings.Repeat("反", model.ReviewItemMaxFeedbackLength+1),
			},
			expected: ErrInvalidReviewSuggestion,
		},
		{
			name: "内部理由超长",
			suggestion: ReviewEvaluationSuggestion{
				Result:     model.ReviewOutcomePassed,
				Confidence: 0.9,
				Feedback:   "反馈",
				Reason:     strings.Repeat("理", model.ReviewItemMaxEvaluationReasonLength+1),
			},
			expected: ErrInvalidReviewSuggestion,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()
			store.runContext = reviewSessionServiceEvaluateContext(
				model.ReviewItemStatusPendingEvaluation,
				model.ReviewItemDifficultyMedium,
				1,
			)

			state, err := service.SaveReviewEvaluation(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceRunID,
				test.suggestion,
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.evaluationInput != nil {
				t.Fatalf("校验失败时不应调用仓储：%+v", store.evaluationInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceSaveReviewEvaluationRejectsWrongRunState(t *testing.T) {
	tests := []struct {
		name      string
		runMode   string
		itemState string
		expected  error
	}{
		{
			name:      "评价运行收到了生成模式的运行",
			runMode:   model.AgentRunModeReviewGenerate,
			itemState: model.ReviewItemStatusPendingEvaluation,
			expected:  repository.ErrReviewSessionRunConflict,
		},
		{
			name:      "题目还没有提交答案就评价",
			runMode:   model.AgentRunModeReviewEvaluate,
			itemState: model.ReviewItemStatusAwaitingAnswer,
			expected:  repository.ErrReviewSessionInvalidState,
		},
		{
			name:      "题目已经评价过",
			runMode:   model.AgentRunModeReviewEvaluate,
			itemState: model.ReviewItemStatusCompleted,
			expected:  repository.ErrReviewSessionInvalidState,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()
			store.runContext = reviewSessionServiceEvaluateContext(
				test.itemState,
				model.ReviewItemDifficultyMedium,
				1,
			)
			store.runContext.Run.Mode = test.runMode

			state, err := service.SaveReviewEvaluation(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceRunID,
				ReviewEvaluationSuggestion{
					Result:     model.ReviewOutcomePassed,
					Confidence: 0.9,
					Feedback:   "反馈",
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.evaluationInput != nil {
				t.Fatalf("状态不符时不应调用仓储：%+v", store.evaluationInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceSaveReviewEvaluationSettlesSession(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = reviewSessionServiceEvaluateContext(
		model.ReviewItemStatusPendingEvaluation,
		model.ReviewItemDifficultyMedium,
		1,
	)
	// 这是一道首题：历史里只有它自己，不能把它自己的旧结论当成前置结论。
	passed := model.ReviewOutcomePassed
	store.detail = &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Items: []model.ReviewItem{
			{
				ID:               reviewSessionServiceItemID,
				Ordinal:          1,
				Difficulty:       model.ReviewItemDifficultyMedium,
				Status:           model.ReviewItemStatusPendingEvaluation,
				EvaluationResult: &passed,
			},
		},
	}

	state, err := service.SaveReviewEvaluation(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		ReviewEvaluationSuggestion{
			Result:     model.ReviewOutcomePassed,
			Confidence: 0.85,
			Feedback:   "  思路正确，注意书写  ",
			Reason:     "步骤完整但符号遗漏",
		},
	)
	if err != nil {
		t.Fatalf("保存评价不应失败：%v", err)
	}
	if state == nil {
		t.Fatal("保存评价应返回会话状态")
	}
	if store.evaluationInput == nil {
		t.Fatal("保存评价应调用仓储")
	}

	evaluation := store.evaluationInput.Evaluation
	if evaluation.ItemStatus != model.ReviewItemStatusCompleted {
		t.Fatalf("题目应完成，实际 %q", evaluation.ItemStatus)
	}
	if evaluation.Result != model.ReviewOutcomePassed {
		t.Fatalf("单题结论应透传，实际 %q", evaluation.Result)
	}
	if evaluation.Confidence == nil || *evaluation.Confidence != 0.85 {
		t.Fatalf("置信度应透传，实际 %v", evaluation.Confidence)
	}
	if evaluation.Reason != "步骤完整但符号遗漏" {
		t.Fatalf("内部理由应原样入库，实际 %q", evaluation.Reason)
	}
	if evaluation.Feedback != "  思路正确，注意书写  " {
		t.Fatalf("公开反馈应原样透传，实际 %q", evaluation.Feedback)
	}
	if !evaluation.CompletedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("完成时间应取自时钟，实际 %v", evaluation.CompletedAt)
	}
	if evaluation.NextItem != nil {
		t.Fatalf("结论确定时不应继续出题：%+v", evaluation.NextItem)
	}
	if evaluation.Completion == nil {
		t.Fatal("结论确定时应收尾整场复习")
	}
	if evaluation.Completion.Result != model.ReviewOutcomePassed {
		t.Fatalf("整场结论应为通过，实际 %q", evaluation.Completion.Result)
	}
	if evaluation.Completion.ResultSource != model.ReviewSessionResultSourceModel {
		t.Fatalf("结论来源应为模型，实际 %q", evaluation.Completion.ResultSource)
	}
	if evaluation.Completion.Confidence == nil ||
		*evaluation.Completion.Confidence != 0.85 {
		t.Fatalf("结算置信度应透传，实际 %v", evaluation.Completion.Confidence)
	}
	if !evaluation.Completion.FinishedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("结算时间应取自时钟，实际 %v", evaluation.Completion.FinishedAt)
	}
}

func TestReviewSessionServiceSaveReviewEvaluationAppendsNextItem(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	// 这是第 2 题：历史里已经有一道完成的题目（都通过），部分掌握之后 Go 决定
	// 同级澄清，补出第 3 题。
	store.runContext = reviewSessionServiceEvaluateContext(
		model.ReviewItemStatusPendingEvaluation,
		model.ReviewItemDifficultyMedium,
		2,
	)
	store.detail = &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Items: []model.ReviewItem{
			reviewSessionServiceCompletedItem(1, model.ReviewOutcomePassed),
			{
				ID:         reviewSessionServiceItemID,
				Ordinal:    2,
				Difficulty: model.ReviewItemDifficultyMedium,
				Status:     model.ReviewItemStatusPendingEvaluation,
			},
		},
	}

	_, err := service.SaveReviewEvaluation(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		ReviewEvaluationSuggestion{
			Result:     model.ReviewOutcomePartial,
			Confidence: 0.4,
			Feedback:   "再想想",
		},
	)
	if err != nil {
		t.Fatalf("保存评价不应失败：%v", err)
	}
	if store.evaluationInput == nil {
		t.Fatal("保存评价应调用仓储")
	}

	evaluation := store.evaluationInput.Evaluation
	if evaluation.Completion != nil {
		t.Fatalf("继续出题时不应结算：%+v", evaluation.Completion)
	}
	if evaluation.NextItem == nil {
		t.Fatal("结论未确定时应追加下一题")
	}
	if evaluation.NextItem.Difficulty != model.ReviewItemDifficultyMedium {
		t.Fatalf(
			"部分掌握应保持同级澄清，实际 %q",
			evaluation.NextItem.Difficulty,
		)
	}

	// 下一题由 Go 决定，客户端没有请求编号：编号必须由会话与题号确定地拼出，
	// 重复评价同一题不会新建出题运行。
	expectedRequestID := reviewSessionNextItemRequestIDPrefix +
		reviewSessionServiceID + "_3"
	if evaluation.NextItem.RequestID != expectedRequestID {
		t.Fatalf(
			"下一题幂等编号应为 %q，实际 %q",
			expectedRequestID,
			evaluation.NextItem.RequestID,
		)
	}
	if utf8.RuneCountInString(evaluation.NextItem.RequestID) >
		MaxAgentRequestIDLength {
		t.Fatalf(
			"拼出的幂等编号超过上限：%d",
			utf8.RuneCountInString(evaluation.NextItem.RequestID),
		)
	}
	if !strings.HasPrefix(
		evaluation.NextItem.RequestID,
		reviewSessionNextItemRequestIDPrefix,
	) {
		t.Fatalf("幂等编号应带出题前缀，实际 %q", evaluation.NextItem.RequestID)
	}
}

func TestReviewSessionServiceNextReviewItemRequestIDIsDeterministic(t *testing.T) {
	first := nextReviewItemRequestID(reviewSessionServiceID, 2)
	second := nextReviewItemRequestID(reviewSessionServiceID, 2)
	if first != second {
		t.Fatalf("同一个会话与题号必须拼出同一个编号：%q / %q", first, second)
	}
	if first == nextReviewItemRequestID(reviewSessionServiceID, 3) {
		t.Fatal("不同题号必须拼出不同编号")
	}
}

func TestReviewSessionServiceSaveReviewEvaluationToSelfAssessment(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = reviewSessionServiceEvaluateContext(
		model.ReviewItemStatusPendingEvaluation,
		model.ReviewItemDifficultyBasic,
		3,
	)
	// 第三题仍然低置信度：按第 16 节转入学生自评，不再追加第四题。
	store.detail = &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Items: []model.ReviewItem{
			reviewSessionServiceCompletedItem(1, model.ReviewOutcomePassed),
			reviewSessionServiceCompletedItem(2, model.ReviewOutcomeFailed),
			{
				ID:         reviewSessionServiceItemID,
				Ordinal:    3,
				Difficulty: model.ReviewItemDifficultyBasic,
				Status:     model.ReviewItemStatusPendingEvaluation,
			},
		},
	}

	_, err := service.SaveReviewEvaluation(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		ReviewEvaluationSuggestion{
			Result:     model.ReviewOutcomePartial,
			Confidence: 0.2,
			Feedback:   "还需要再练",
		},
	)
	if err != nil {
		t.Fatalf("保存评价不应失败：%v", err)
	}

	evaluation := store.evaluationInput.Evaluation
	if evaluation.ItemStatus != model.ReviewItemStatusAwaitingSelfAssessment {
		t.Fatalf("第三题低置信度应转入自评，实际 %q", evaluation.ItemStatus)
	}
	if evaluation.NextItem != nil {
		t.Fatalf("转入自评时不应追加第四题：%+v", evaluation.NextItem)
	}
	if evaluation.Completion != nil {
		t.Fatalf("转入自评时不应结算：%+v", evaluation.Completion)
	}
}

func TestReviewSessionServiceSaveReviewSelfAssessment(t *testing.T) {
	tests := []struct {
		name           string
		selfAssessment string
		expectedResult string
		expectedError  error
	}{
		{
			name:           "自评已经掌握按通过结算",
			selfAssessment: " mastered ",
			expectedResult: model.ReviewSessionResultPassed,
		},
		{
			name:           "自评需要复习按未通过结算",
			selfAssessment: "needs_review",
			expectedResult: model.ReviewSessionResultFailed,
		},
		{
			name:           "自评取值非法",
			selfAssessment: "maybe",
			expectedError:  ErrInvalidReviewSelfAssessment,
		},
		{
			name:           "自评为空",
			selfAssessment: "  ",
			expectedError:  ErrInvalidReviewSelfAssessment,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()

			state, err := service.SaveReviewSelfAssessment(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceID,
				test.selfAssessment,
			)
			if !errors.Is(err, test.expectedError) {
				t.Fatalf("期望错误 %v，实际 %v", test.expectedError, err)
			}
			if test.expectedError != nil {
				if store.selfAssessmentInput != nil {
					t.Fatalf(
						"校验失败时不应调用仓储：%+v",
						store.selfAssessmentInput,
					)
				}
				if state != nil {
					t.Fatalf("失败时不应返回状态：%+v", state)
				}

				return
			}

			if store.selfAssessmentInput == nil {
				t.Fatal("自评应调用仓储")
			}
			input := store.selfAssessmentInput
			if input.SelfAssessment != strings.TrimSpace(test.selfAssessment) {
				t.Fatalf("自评取值应去掉首尾空白，实际 %q", input.SelfAssessment)
			}
			if input.Completion.Result != test.expectedResult {
				t.Fatalf(
					"整场结论应为 %q，实际 %q",
					test.expectedResult,
					input.Completion.Result,
				)
			}
			// 自评没有模型置信度：留空由仓储补默认值，服务层不编造数字。
			if input.Completion.Confidence != nil {
				t.Fatalf(
					"自评不应带置信度，实际 %v",
					*input.Completion.Confidence,
				)
			}
			// 结论来源由仓储按自评路径固定为 self_assessment。
			if input.Completion.ResultSource != "" {
				t.Fatalf(
					"结论来源应留给仓储固定，实际 %q",
					input.Completion.ResultSource,
				)
			}
			if !input.Completion.FinishedAt.Equal(reviewSessionServiceFixedNow) {
				t.Fatalf("结算时间应取自时钟，实际 %v", input.Completion.FinishedAt)
			}
		})
	}
}

func TestReviewSessionServiceCancelReviewSession(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	state, err := service.CancelReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	)
	if err != nil {
		t.Fatalf("取消失败：%v", err)
	}
	if state == nil {
		t.Fatal("取消应返回会话状态")
	}
	if store.cancelInput == nil {
		t.Fatal("取消应调用仓储")
	}
	if !store.cancelInput.CancelledAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("取消时间应取自时钟，实际 %v", store.cancelInput.CancelledAt)
	}

	if _, err := service.CancelReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		"not-a-uuid",
	); !errors.Is(err, ErrInvalidReviewSessionID) {
		t.Fatalf("非法会话编号应返回 %v，实际 %v", ErrInvalidReviewSessionID, err)
	}
}

func TestReviewSessionServiceFailReviewRun(t *testing.T) {
	tests := []struct {
		name      string
		runID     string
		errorCode string
		message   string
		retryable bool
		expected  error
	}{
		{
			name:      "缺少错误码",
			runID:     reviewSessionServiceRunID,
			errorCode: " ",
			message:   "模型超时",
			expected:  ErrInvalidReviewRunFailure,
		},
		{
			name:      "缺少错误提示",
			runID:     reviewSessionServiceRunID,
			errorCode: "review_timeout",
			message:   "",
			expected:  ErrInvalidReviewRunFailure,
		},
		{
			name:      "运行编号非法",
			runID:     "not-a-uuid",
			errorCode: "review_timeout",
			message:   "模型超时",
			expected:  ErrInvalidReviewRunID,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()

			state, err := service.FailReviewRun(
				context.Background(),
				reviewSessionServiceUserID,
				test.runID,
				test.errorCode,
				test.message,
				test.retryable,
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.failInput != nil {
				t.Fatalf("校验失败时不应调用仓储：%+v", store.failInput)
			}
			if err != nil && state != nil {
				t.Fatalf("失败时不应返回状态：%+v", state)
			}
		})
	}
}

func TestReviewSessionServiceFailReviewRunKeepsRetryableFlag(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	_, err := service.FailReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		"review_output_invalid",
		"模型返回的题目结构不合法",
		true,
	)
	if err != nil {
		t.Fatalf("标记失败不应出错：%v", err)
	}
	if store.failInput == nil {
		t.Fatal("标记失败应调用仓储")
	}
	if !store.failInput.Retryable {
		t.Fatal("可重试标记应透传：它决定会话是否停在 retryable_failed")
	}
	if store.failInput.ErrorCode != "review_output_invalid" {
		t.Fatalf("错误码应透传，实际 %q", store.failInput.ErrorCode)
	}
	if !store.failInput.FailedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("失败时间应取自时钟，实际 %v", store.failInput.FailedAt)
	}
}

func TestReviewSessionServiceRetryReviewRun(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	_, err := service.RetryReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		" "+reviewSessionServiceRequestID+" ",
	)
	if err != nil {
		t.Fatalf("重试不应出错：%v", err)
	}
	if store.retryInput == nil {
		t.Fatal("重试应调用仓储")
	}
	if store.retryInput.RequestID != reviewSessionServiceRequestID {
		t.Fatalf("幂等编号应去掉首尾空白，实际 %q", store.retryInput.RequestID)
	}
	if !store.retryInput.RetriedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("重试时间应取自时钟，实际 %v", store.retryInput.RetriedAt)
	}

	if _, err := service.RetryReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		"",
	); !errors.Is(err, ErrInvalidReviewRequestID) {
		t.Fatalf("缺少幂等编号应返回 %v，实际 %v", ErrInvalidReviewRequestID, err)
	}
}

func TestReviewSessionServiceRejectsUnavailableActor(t *testing.T) {
	service, users, store := newReviewSessionServiceFixture()
	users.err = errors.New("数据库不可用")

	if _, err := service.CancelReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	); err == nil {
		t.Fatal("读取用户失败时应返回错误")
	}
	if store.cancelInput != nil {
		t.Fatal("读取用户失败时不应调用仓储")
	}

	service, users, _ = newReviewSessionServiceFixture()
	users.user = nil

	if _, err := service.StartReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		StartReviewInput{
			PlanID:    reviewSessionServicePlanID,
			RequestID: reviewSessionServiceRequestID,
		},
	); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("用户不存在应返回 %v，实际 %v", repository.ErrUserNotFound, err)
	}
}

func TestReviewSessionServiceGetReviewRunContextRequiresRequestID(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = &repository.ReviewRunContext{
		Run: model.AgentRun{ID: reviewSessionServiceRunID},
	}

	if _, err := service.GetReviewRunContext(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRequestID,
	); err != nil {
		t.Fatalf("读取运行上下文不应失败：%v", err)
	}

	if _, err := service.GetReviewRunContext(
		context.Background(),
		reviewSessionServiceUserID,
		"  ",
	); !errors.Is(err, ErrInvalidReviewRequestID) {
		t.Fatalf("缺少请求编号应返回 %v，实际 %v", ErrInvalidReviewRequestID, err)
	}
}

func TestReviewSessionServiceStartReviewRun(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()

	if _, err := service.StartReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
	); err != nil {
		t.Fatalf("领取运行不应失败：%v", err)
	}
	if store.startRunInput == nil {
		t.Fatal("领取运行应调用仓储")
	}
	if !store.startRunInput.StartedAt.Equal(reviewSessionServiceFixedNow) {
		t.Fatalf("开始时间应取自时钟，实际 %v", store.startRunInput.StartedAt)
	}

	if _, err := service.StartReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		"not-a-uuid",
	); !errors.Is(err, ErrInvalidReviewRunID) {
		t.Fatalf("非法运行编号应返回 %v，实际 %v", ErrInvalidReviewRunID, err)
	}
}

func TestReviewSessionServiceGetActiveReviewSession(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.active = &repository.ReviewSessionState{
		Session: model.ReviewSession{
			ID:     reviewSessionServiceID,
			Status: model.ReviewSessionStatusRetryableFailed,
		},
	}

	state, err := service.GetActiveReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
	)
	if err != nil {
		t.Fatalf("读取活动会话不应失败：%v", err)
	}
	if state.Session.Status != model.ReviewSessionStatusRetryableFailed {
		t.Fatalf("活动会话状态不正确：%q", state.Session.Status)
	}

	service, _, store = newReviewSessionServiceFixture()
	store.active = nil

	if _, err := service.GetActiveReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
	); !errors.Is(err, repository.ErrReviewSessionNotFound) {
		t.Fatalf("没有活动会话应返回 %v，实际 %v", repository.ErrReviewSessionNotFound, err)
	}
}

func TestReviewSessionServiceGetReviewSessionDetail(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.detail = &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
	}

	state, err := service.GetReviewSessionDetail(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	)
	if err != nil {
		t.Fatalf("读取会话详情不应失败：%v", err)
	}
	if state.Session.ID != reviewSessionServiceID {
		t.Fatalf("会话详情编号不正确：%q", state.Session.ID)
	}

	if _, err := service.GetReviewSessionDetail(
		context.Background(),
		reviewSessionServiceUserID,
		"not-a-uuid",
	); !errors.Is(err, ErrInvalidReviewSessionID) {
		t.Fatalf("非法会话编号应返回 %v，实际 %v", ErrInvalidReviewSessionID, err)
	}

	// 别人的会话与不存在的会话在业务层是同一个错误，客户端分辨不出来。
	store.detailErr = repository.ErrReviewSessionNotFound
	if _, err := service.GetReviewSessionDetail(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	); !errors.Is(err, repository.ErrReviewSessionNotFound) {
		t.Fatalf("会话不存在应返回 %v，实际 %v", repository.ErrReviewSessionNotFound, err)
	}
}

func TestReviewSessionServiceListReviewSessions(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.page = &repository.ReviewSessionPage{
		Items: []model.ReviewSession{{ID: reviewSessionServiceID}},
		Limit: reviewSessionListDefaultLimit,
		Total: 1,
	}

	page, err := service.ListReviewSessions(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServicePlanID,
		0,
		0,
	)
	if err != nil {
		t.Fatalf("读取历史复习不应失败：%v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("历史复习条数不正确：%d", len(page.Items))
	}
	if store.listLimit != reviewSessionListDefaultLimit {
		t.Fatalf("未指定 limit 时应补默认值，实际 %d", store.listLimit)
	}
	if store.listPlanID != reviewSessionServicePlanID {
		t.Fatalf("计划编号应透传，实际 %q", store.listPlanID)
	}

	service, _, store = newReviewSessionServiceFixture()
	store.page = &repository.ReviewSessionPage{Limit: 5, Offset: 10}

	if _, err := service.ListReviewSessions(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServicePlanID,
		5,
		10,
	); err != nil {
		t.Fatalf("显式分页不应失败：%v", err)
	}
	if store.listLimit != 5 || store.listOffset != 10 {
		t.Fatalf("分页参数应透传，实际 %d %d", store.listLimit, store.listOffset)
	}
}

func TestReviewSessionServiceListReviewSessionsRejectsInvalidPagination(t *testing.T) {
	tests := []struct {
		name     string
		planID   string
		limit    int
		offset   int
		expected error
	}{
		{
			name:     "计划编号非法",
			planID:   "not-a-uuid",
			expected: ErrInvalidReviewPlanID,
		},
		{
			name:     "负数条数",
			planID:   reviewSessionServicePlanID,
			limit:    -1,
			expected: repository.ErrReviewSessionInvalidPagination,
		},
		{
			name:     "负偏移",
			planID:   reviewSessionServicePlanID,
			offset:   -1,
			expected: repository.ErrReviewSessionInvalidPagination,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()

			if _, err := service.ListReviewSessions(
				context.Background(),
				reviewSessionServiceUserID,
				test.planID,
				test.limit,
				test.offset,
			); !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.listLimit != 0 || store.listOffset != 0 {
				t.Fatal("分页非法时不应调用仓储")
			}
		})
	}
}

func TestReviewSessionServiceSubmitReviewAnswerForItem(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.active = &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
		Items: []model.ReviewItem{
			{ID: reviewSessionServiceItemID},
		},
	}

	if _, err := service.SubmitReviewAnswerForItem(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceItemID,
		SubmitReviewAnswerInput{
			Answer:    " 用导数判断单调性 ",
			RequestID: reviewSessionServiceRequestID,
		},
	); err != nil {
		t.Fatalf("按题目作答不应失败：%v", err)
	}
	if store.answerInput == nil {
		t.Fatal("按题目作答应落到会话级作答用例")
	}
	if store.answerInput.SessionID != reviewSessionServiceID {
		t.Fatalf("题目应解析成它所属的会话，实际 %q", store.answerInput.SessionID)
	}
	if store.answerInput.ItemID != reviewSessionServiceItemID {
		t.Fatal("按题目提交必须把路径题目绑定传入事务")
	}
	if store.answerInput.Answer != "用导数判断单调性" {
		t.Fatalf("答案应去掉首尾空白，实际 %q", store.answerInput.Answer)
	}
}

func TestReviewSessionServiceSubmitReviewAnswerForItemReplaysCompletedOwnedRun(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = &repository.ReviewRunContext{
		Run:     model.AgentRun{Mode: model.AgentRunModeReviewEvaluate},
		Session: model.ReviewSession{ID: reviewSessionServiceID, Status: model.ReviewSessionStatusCompleted},
		Item:    model.ReviewItem{ID: reviewSessionServiceItemID},
	}
	if _, err := service.SubmitReviewAnswerForItem(context.Background(), reviewSessionServiceUserID,
		reviewSessionServiceItemID, SubmitReviewAnswerInput{Answer: "原答案", RequestID: reviewSessionServiceRequestID}); err != nil {
		t.Fatal(err)
	}
	if store.answerInput == nil || store.answerInput.SessionID != reviewSessionServiceID || store.answerInput.ItemID != reviewSessionServiceItemID {
		t.Fatal("终态重放必须回到原场次和原题的事务核对，不依赖新活动场次")
	}
}

func TestReviewSessionServiceSubmitReviewAnswerForItemRejectsForeignItem(t *testing.T) {
	tests := []struct {
		name     string
		itemID   string
		active   *repository.ReviewSessionState
		expected error
	}{
		{
			name:     "题目编号非法",
			itemID:   "not-a-uuid",
			expected: ErrInvalidReviewItemID,
		},
		{
			name:   "题目不属于活动会话",
			itemID: reviewSessionServiceItemID,
			active: &repository.ReviewSessionState{
				Session: model.ReviewSession{ID: reviewSessionServiceID},
				Items: []model.ReviewItem{
					{ID: "77777777-7777-7777-7777-777777777777"},
				},
			},
			expected: repository.ErrReviewSessionNotFound,
		},
		{
			name:     "没有活动会话",
			itemID:   reviewSessionServiceItemID,
			expected: repository.ErrReviewSessionNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()
			store.active = test.active

			if _, err := service.SubmitReviewAnswerForItem(
				context.Background(),
				reviewSessionServiceUserID,
				test.itemID,
				SubmitReviewAnswerInput{
					Answer:    "作答",
					RequestID: reviewSessionServiceRequestID,
				},
			); !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.answerInput != nil {
				t.Fatalf("越权或不存在时不应提交答案：%+v", store.answerInput)
			}
		})
	}
}

func TestReviewSessionServiceRetryReviewRunByRequestID(t *testing.T) {
	service, _, store := newReviewSessionServiceFixture()
	store.runContext = &repository.ReviewRunContext{
		Run: model.AgentRun{
			ID:   reviewSessionServiceRunID,
			Mode: model.AgentRunModeReviewEvaluate,
		},
	}

	if _, err := service.RetryReviewRunByRequestID(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRequestID,
		" "+reviewSessionServiceRequestID+" ",
	); err != nil {
		t.Fatalf("按编号重试不应失败：%v", err)
	}
	if store.retryInput == nil {
		t.Fatal("按编号重试应落到运行级重试用例")
	}
	if store.retryInput.RunID != reviewSessionServiceRunID {
		t.Fatalf("重试应挂在父运行上，实际 %q", store.retryInput.RunID)
	}
	if store.retryInput.RequestID != reviewSessionServiceRequestID {
		t.Fatalf("子运行幂等编号应去掉首尾空白，实际 %q", store.retryInput.RequestID)
	}
	// 重试只补一次运行：原答案必须原样保留，不能再走一次作答用例。
	if store.answerInput != nil {
		t.Fatalf("重试不应改写学生答案：%+v", store.answerInput)
	}
}

func TestReviewSessionServiceRetryReviewRunByRequestIDRejectsUnknownParent(t *testing.T) {
	tests := []struct {
		name            string
		parentRequestID string
		requestID       string
		runContextErr   error
		expected        error
	}{
		{
			name:            "缺少父运行编号",
			parentRequestID: " ",
			requestID:       reviewSessionServiceRequestID,
			expected:        ErrInvalidReviewRequestID,
		},
		{
			name:            "父运行不存在或越权",
			parentRequestID: reviewSessionServiceRequestID,
			requestID:       reviewSessionServiceRequestID,
			runContextErr:   repository.ErrReviewSessionNotFound,
			expected:        repository.ErrReviewSessionNotFound,
		},
		{
			name:            "子运行编号非法",
			parentRequestID: reviewSessionServiceRequestID,
			requestID:       "",
			expected:        ErrInvalidReviewRequestID,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewSessionServiceFixture()
			store.runContextErr = test.runContextErr
			store.runContext = &repository.ReviewRunContext{
				Run: model.AgentRun{ID: reviewSessionServiceRunID},
			}

			if _, err := service.RetryReviewRunByRequestID(
				context.Background(),
				reviewSessionServiceUserID,
				test.parentRequestID,
				test.requestID,
			); !errors.Is(err, test.expected) {
				t.Fatalf("期望错误 %v，实际 %v", test.expected, err)
			}
			if store.retryInput != nil {
				t.Fatalf("校验失败时不应创建子运行：%+v", store.retryInput)
			}
		})
	}
}

func TestReviewSessionServiceReadUseCasesRejectUnavailableActor(t *testing.T) {
	tests := []struct {
		name     string
		user     *model.User
		expected error
	}{
		{
			name: "角色不允许",
			user: &model.User{
				ID:     reviewSessionServiceUserID,
				Role:   model.UserRoleTeacher,
				Status: model.UserStatusActive,
			},
			expected: ErrAIConversationForbidden,
		},
		{
			name: "用户被禁用",
			user: &model.User{
				ID:     reviewSessionServiceUserID,
				Role:   model.UserRoleStudent,
				Status: model.UserStatusDisabled,
			},
			expected: ErrUserDisabled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, store := newReviewSessionServiceFixture()
			users.user = test.user
			store.active = &repository.ReviewSessionState{
				Session: model.ReviewSession{ID: reviewSessionServiceID},
			}
			store.page = &repository.ReviewSessionPage{}

			if _, err := service.GetActiveReviewSession(
				context.Background(),
				reviewSessionServiceUserID,
			); !errors.Is(err, test.expected) {
				t.Fatalf("读取活动会话期望错误 %v，实际 %v", test.expected, err)
			}
			if _, err := service.GetReviewSessionDetail(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceID,
			); !errors.Is(err, test.expected) {
				t.Fatalf("读取详情期望错误 %v，实际 %v", test.expected, err)
			}
			if _, err := service.ListReviewSessions(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServicePlanID,
				0,
				0,
			); !errors.Is(err, test.expected) {
				t.Fatalf("读取历史期望错误 %v，实际 %v", test.expected, err)
			}
			if store.listLimit != 0 {
				t.Fatal("角色不允许时不应读取历史复习")
			}
		})
	}
}

// reviewSessionServiceRateLimitRequestID 是复习准入用例的新请求编号。
const reviewSessionServiceRateLimitRequestID = "review-rate-limit-request"

// reviewSessionServiceRateLimitParentRequestID 是复习主动重试用例的父运行编号。
const reviewSessionServiceRateLimitParentRequestID = "review-rate-limit-parent"

// reviewSessionServiceRateLimitStore 构造预置了新编号预检结果的复习假仓储。
func reviewSessionServiceRateLimitStore(
	steps *[]string,
	lookups map[string]reviewRunContextLookup,
	runLookups map[string]reviewRunContextLookup,
) *reviewSessionServiceFakeStore {
	return &reviewSessionServiceFakeStore{
		state: &repository.ReviewSessionState{
			Session: model.ReviewSession{ID: reviewSessionServiceID},
		},

		// 默认表示"当前用户没有这个编号的运行"，受限入口据此进入限流。
		runContextErr: repository.ErrReviewSessionNotFound,

		runContextsByRequestID: lookups,

		runContextsByRunID: runLookups,

		steps: steps,
	}
}

// reviewSessionServiceRateLimitUser 构造可用学生，供复习准入用例使用。
func reviewSessionServiceRateLimitUser() *reviewSessionServiceFakeUserReader {
	return &reviewSessionServiceFakeUserReader{
		user: &model.User{
			ID:     reviewSessionServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
}

// TestReviewSessionService_StartReviewSessionRateLimit 确认开始复习会话的固定顺序：
// 校验参数与业务入口类型 -> 用户作用域幂等预检 -> 必要时一次 AI 准入 -> 原有开始事务。
func TestReviewSessionService_StartReviewSessionRateLimit(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		runContexts map[string]reviewRunContextLookup

		expectedAdmissionCalls int

		expectedStartCalled bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "新编号先准入再开始",

			expectedAdmissionCalls: 1,

			expectedStartCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
				"start",
			},
		},
		{
			name: "额度耗尽不开始",

			admissionErr: ratelimit.NewRateLimitedError(30),

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimited,
		},
		{
			name: "限流不可用不开始",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimitUnavailable,
		},
		{
			name: "同编号重放跳过准入",

			runContexts: map[string]reviewRunContextLookup{
				reviewSessionServiceRateLimitRequestID: {
					context: &repository.ReviewRunContext{},
				},
			},

			expectedStartCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitRequestID,
				"start",
			},
		},
		{
			name: "预检失败不扣额度也不开始",

			runContexts: map[string]reviewRunContextLookup{
				reviewSessionServiceRateLimitRequestID: {err: errAIServicePrecheck},
			},

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitRequestID,
			},

			expectedErr: errAIServicePrecheck,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			store := reviewSessionServiceRateLimitStore(
				&steps,
				testCase.runContexts,
				nil,
			)
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			reviewService, err := NewReviewSessionService(
				reviewSessionServiceRateLimitUser(),
				store,
				admission,
			)
			if err != nil {
				t.Fatal(err)
			}

			state, err := reviewService.StartReviewSession(
				context.Background(),
				reviewSessionServiceUserID,
				StartReviewInput{
					PlanID:    reviewSessionServicePlanID,
					RequestID: reviewSessionServiceRateLimitRequestID,
				},
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if state == nil {
					t.Fatal("准入放行后必须返回复习状态")
				}
			} else if !errors.Is(err, testCase.expectedErr) {
				t.Fatalf("错误 = %v，期望 %v", err, testCase.expectedErr)
			}

			if admission.calls != testCase.expectedAdmissionCalls {
				t.Fatalf(
					"准入调用 = %d 次，期望 %d 次",
					admission.calls,
					testCase.expectedAdmissionCalls,
				)
			}
			if admission.calls > 0 && admission.receivedUserID != reviewSessionServiceUserID {
				t.Fatalf("准入使用的用户 = %q", admission.receivedUserID)
			}
			startCalled := store.startInput != nil
			if startCalled != testCase.expectedStartCalled {
				t.Fatalf(
					"开始复习 = %v，期望 %v",
					startCalled,
					testCase.expectedStartCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestReviewSessionService_RetryReviewRunRateLimit 确认复习运行主动重试先校验父运行
// 归属，再做幂等预检与准入，最后才进入原有重试事务。
func TestReviewSessionService_RetryReviewRunRateLimit(t *testing.T) {
	parentRun := reviewRunContextLookup{
		context: &repository.ReviewRunContext{
			Run: model.AgentRun{ID: reviewSessionServiceRunID},
		},
	}

	testCases := []struct {
		name string

		admissionErr error

		runContexts map[string]reviewRunContextLookup

		runContextsByRunID map[string]reviewRunContextLookup

		expectedAdmissionCalls int

		expectedRetryCalled bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "父运行可见先准入再重试",

			runContextsByRunID: map[string]reviewRunContextLookup{
				reviewSessionServiceRunID: parentRun,
			},

			expectedAdmissionCalls: 1,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
				"retry",
			},
		},
		{
			name: "父运行不可见时不扣额度也不重试",

			expectedSteps: []string{
				"run:" + reviewSessionServiceRunID,
			},

			expectedErr: repository.ErrReviewSessionNotFound,
		},
		{
			name: "额度耗尽不重试",

			admissionErr: ratelimit.NewRateLimitedError(30),

			runContextsByRunID: map[string]reviewRunContextLookup{
				reviewSessionServiceRunID: parentRun,
			},

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimited,
		},
		{
			name: "同编号重放跳过准入",

			runContexts: map[string]reviewRunContextLookup{
				reviewSessionServiceRateLimitRequestID: {
					context: &repository.ReviewRunContext{},
				},
			},

			runContextsByRunID: map[string]reviewRunContextLookup{
				reviewSessionServiceRunID: parentRun,
			},

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
				"retry",
			},
		},
		{
			name: "预检失败不扣额度也不重试",

			runContexts: map[string]reviewRunContextLookup{
				reviewSessionServiceRateLimitRequestID: {err: errAIServicePrecheck},
			},

			runContextsByRunID: map[string]reviewRunContextLookup{
				reviewSessionServiceRunID: parentRun,
			},

			expectedSteps: []string{
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
			},

			expectedErr: errAIServicePrecheck,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			store := reviewSessionServiceRateLimitStore(
				&steps,
				testCase.runContexts,
				testCase.runContextsByRunID,
			)
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			reviewService, err := NewReviewSessionService(
				reviewSessionServiceRateLimitUser(),
				store,
				admission,
			)
			if err != nil {
				t.Fatal(err)
			}

			state, err := reviewService.RetryReviewRun(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceRunID,
				reviewSessionServiceRateLimitRequestID,
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if state == nil {
					t.Fatal("准入放行后必须返回复习状态")
				}
			} else if !errors.Is(err, testCase.expectedErr) {
				t.Fatalf("错误 = %v，期望 %v", err, testCase.expectedErr)
			}

			if admission.calls != testCase.expectedAdmissionCalls {
				t.Fatalf(
					"准入调用 = %d 次，期望 %d 次",
					admission.calls,
					testCase.expectedAdmissionCalls,
				)
			}
			retryCalled := store.retryInput != nil
			if retryCalled != testCase.expectedRetryCalled {
				t.Fatalf(
					"重试运行 = %v，期望 %v",
					retryCalled,
					testCase.expectedRetryCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestReviewSessionService_RetryReviewRunByRequestIDRateLimit 确认挂在父运行编号上的
// 重试入口同样受限：先按父编号读上下文，再走同一个受限重试用例。
func TestReviewSessionService_RetryReviewRunByRequestIDRateLimit(t *testing.T) {
	parentRun := reviewRunContextLookup{
		context: &repository.ReviewRunContext{
			Run: model.AgentRun{ID: reviewSessionServiceRunID},
		},
	}

	testCases := []struct {
		name string

		newRequestExists bool

		expectedAdmissionCalls int

		expectedRetryCalled bool

		expectedSteps []string
	}{
		{
			name: "新编号先准入再重试",

			expectedAdmissionCalls: 1,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitParentRequestID,
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
				"admit",
				"retry",
			},
		},
		{
			name: "同编号重放跳过准入",

			newRequestExists: true,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + reviewSessionServiceRateLimitParentRequestID,
				"run:" + reviewSessionServiceRunID,
				"run:" + reviewSessionServiceRateLimitRequestID,
				"retry",
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			runContexts := map[string]reviewRunContextLookup{
				reviewSessionServiceRateLimitParentRequestID: parentRun,
			}
			if testCase.newRequestExists {
				runContexts[reviewSessionServiceRateLimitRequestID] = parentRun
			}

			store := reviewSessionServiceRateLimitStore(
				&steps,
				runContexts,
				map[string]reviewRunContextLookup{
					reviewSessionServiceRunID: parentRun,
				},
			)
			admission := &fakeAIServiceAdmission{steps: &steps}

			reviewService, err := NewReviewSessionService(
				reviewSessionServiceRateLimitUser(),
				store,
				admission,
			)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := reviewService.RetryReviewRunByRequestID(
				context.Background(),
				reviewSessionServiceUserID,
				reviewSessionServiceRateLimitParentRequestID,
				reviewSessionServiceRateLimitRequestID,
			); err != nil {
				t.Fatal(err)
			}

			if admission.calls != testCase.expectedAdmissionCalls {
				t.Fatalf(
					"准入调用 = %d 次，期望 %d 次",
					admission.calls,
					testCase.expectedAdmissionCalls,
				)
			}
			retryCalled := store.retryInput != nil
			if retryCalled != testCase.expectedRetryCalled {
				t.Fatalf(
					"重试运行 = %v，期望 %v",
					retryCalled,
					testCase.expectedRetryCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestReviewSessionService_RateLimitAdmissionRequired 确认生产构造入口拒绝缺少准入
// 依赖：不允许"没传就静默跳过限流"。
func TestReviewSessionService_RateLimitAdmissionRequired(t *testing.T) {
	reviewService, err := NewReviewSessionService(
		reviewSessionServiceRateLimitUser(),
		reviewSessionServiceRateLimitStore(nil, nil, nil),
		nil,
	)
	if !errors.Is(err, ErrReviewSessionAdmissionRequired) {
		t.Fatalf("错误 = %v，期望 %v", err, ErrReviewSessionAdmissionRequired)
	}
	if reviewService != nil {
		t.Fatal("缺少准入依赖时不得返回服务实例")
	}
}

// TestReviewSessionService_RateLimitNotAppliedToReadEntries 确认不计额度的入口
// （读取复习、领取运行、作答、模型评价与取消复习）不触碰 AI 准入。
func TestReviewSessionService_RateLimitNotAppliedToReadEntries(t *testing.T) {
	steps := make([]string, 0)
	admission := &fakeAIServiceAdmission{steps: &steps}
	state := &repository.ReviewSessionState{
		Session: model.ReviewSession{ID: reviewSessionServiceID},
	}
	store := &reviewSessionServiceFakeStore{
		state: state,

		active: state,

		detail: state,

		item: &model.ReviewItem{ID: reviewSessionServiceItemID},

		runContext: reviewSessionServiceEvaluateContext(
			model.ReviewItemStatusPendingEvaluation,
			model.ReviewItemDifficultyMedium,
			1,
		),

		steps: &steps,
	}

	reviewService, err := NewReviewSessionService(
		reviewSessionServiceRateLimitUser(),
		store,
		admission,
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := reviewService.GetActiveReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.GetReviewSessionDetail(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.GetCurrentReviewItem(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.StartReviewRun(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.SubmitReviewAnswer(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
		SubmitReviewAnswerInput{
			Answer:    "我的答案",
			RequestID: reviewSessionServiceRequestID,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.SaveReviewEvaluation(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceRunID,
		ReviewEvaluationSuggestion{
			Result:     model.ReviewOutcomePassed,
			Confidence: 0.9,
			Feedback:   "回答正确",
			Reason:     "覆盖了要点",
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewService.CancelReviewSession(
		context.Background(),
		reviewSessionServiceUserID,
		reviewSessionServiceID,
	); err != nil {
		t.Fatal(err)
	}

	if admission.calls != 0 {
		t.Fatalf("不计额度的入口调用了准入 %d 次", admission.calls)
	}
	if store.startRunInput == nil {
		t.Fatal("领取运行没有到达仓储：用例没有覆盖到真实路径")
	}
	if store.answerInput == nil {
		t.Fatal("提交答案没有到达仓储：用例没有覆盖到真实路径")
	}
	if store.evaluationInput == nil {
		t.Fatal("模型评价没有到达仓储：用例没有覆盖到真实路径")
	}
	if store.cancelInput == nil {
		t.Fatal("取消复习没有到达仓储：用例没有覆盖到真实路径")
	}
	// 模型评价按既有行为读取自己那条运行的上下文（不是新工作准入），
	// 因此除这次读取之外不允许出现任何新编号预检、准入或写库调用。
	expectedSteps := []string{"run:" + reviewSessionServiceRunID}
	if !reflect.DeepEqual(steps, expectedSteps) {
		t.Fatalf("不计额度的入口产生了额外调用：%v", steps)
	}
}

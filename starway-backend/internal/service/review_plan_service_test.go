package service

import (
	"context" // 为复习自评假依赖提供上下文参数。
	"errors"  // 注入并断言稳定错误。
	"testing" // 提供 Go 表驱动测试能力。
	"time"    // 构造可注入时钟和期望间隔。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户、事件与复习周期断言。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造聚合事务结果。
)

const (
	reviewPlanServiceUserID  = "11111111-1111-1111-1111-111111111111"
	reviewPlanServiceEventID = "22222222-2222-2222-2222-222222222222"
	reviewPlanServicePointID = "33333333-3333-3333-3333-333333333333"
)

type reviewPlanServiceFakeUserReader struct {
	user *model.User
	err  error
}

func (f *reviewPlanServiceFakeUserReader) GetByID(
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

type reviewPlanServiceFakeStore struct {
	decisionResult *repository.ReviewDecisionResult
	decisionErr    error

	tightenPlan *model.ReviewPlan
	tightenHit  bool
	tightenErr  error

	listPage *repository.ReviewPlanListPage
	listErr  error

	duePage *repository.ReviewPlanListPage
	dueErr  error

	plan    *model.ReviewPlan
	planErr error

	deleteErr error

	decisionCalls []repository.ReviewDecisionInput
	tightenCalls  []repository.TightenReviewPlanInput

	listFilter  repository.ReviewPlanListFilter
	dueFilter   repository.ReviewPlanDueFilter
	lifecycle   []string
	snoozeUntil []time.Time
	deleteCalls []string
}

func (s *reviewPlanServiceFakeStore) ApplyReviewDecision(
	ctx context.Context,
	input repository.ReviewDecisionInput,
) (*repository.ReviewDecisionResult, error) {
	s.decisionCalls = append(s.decisionCalls, input)
	return s.decisionResult, s.decisionErr
}

func (s *reviewPlanServiceFakeStore) TightenForNegativeEvent(
	ctx context.Context,
	input repository.TightenReviewPlanInput,
) (*model.ReviewPlan, bool, error) {
	s.tightenCalls = append(s.tightenCalls, input)
	return s.tightenPlan, s.tightenHit, s.tightenErr
}

func (s *reviewPlanServiceFakeStore) ListByUser(
	ctx context.Context,
	userID string,
	filter repository.ReviewPlanListFilter,
) (*repository.ReviewPlanListPage, error) {
	s.listFilter = filter
	return s.listPage, s.listErr
}

func (s *reviewPlanServiceFakeStore) ListDue(
	ctx context.Context,
	userID string,
	filter repository.ReviewPlanDueFilter,
) (*repository.ReviewPlanListPage, error) {
	s.dueFilter = filter
	return s.duePage, s.dueErr
}

func (s *reviewPlanServiceFakeStore) GetByID(
	ctx context.Context,
	userID string,
	planID string,
) (*model.ReviewPlan, error) {
	s.lifecycle = append(s.lifecycle, "get")
	return s.plan, s.planErr
}

func (s *reviewPlanServiceFakeStore) Pause(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	s.lifecycle = append(s.lifecycle, "pause")
	return s.plan, s.planErr
}

func (s *reviewPlanServiceFakeStore) Resume(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	s.lifecycle = append(s.lifecycle, "resume")
	return s.plan, s.planErr
}

func (s *reviewPlanServiceFakeStore) Snooze(
	ctx context.Context,
	userID string,
	planID string,
	until time.Time,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	s.lifecycle = append(s.lifecycle, "snooze")
	s.snoozeUntil = append(s.snoozeUntil, until)
	return s.plan, s.planErr
}

func (s *reviewPlanServiceFakeStore) SoftDelete(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) error {
	s.lifecycle = append(s.lifecycle, "delete")
	s.deleteCalls = append(s.deleteCalls, planID)
	return s.deleteErr
}

func newReviewPlanServiceFixture() (
	*ReviewPlanService,
	*reviewPlanServiceFakeUserReader,
	*reviewPlanServiceFakeStore,
) {
	users := &reviewPlanServiceFakeUserReader{
		user: &model.User{
			ID:     reviewPlanServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	store := &reviewPlanServiceFakeStore{
		decisionResult: &repository.ReviewDecisionResult{
			DecisionRecorded: true,
			PlanUpdated:      true,
		},
	}
	return NewReviewPlanService(users, store), users, store
}

func TestReviewPlanServiceDecideReviewValidatesInput(t *testing.T) {
	tests := []struct {
		name     string
		eventID  string
		decision string
		version  int
		expected error
	}{
		{
			name:     "事件编号不是 UUID",
			eventID:  "not-a-uuid",
			decision: model.ReviewDecisionNeedsReview,
			version:  1,
			expected: ErrInvalidReviewDecisionEventID,
		},
		{
			name:     "缺少事件版本",
			eventID:  reviewPlanServiceEventID,
			decision: model.ReviewDecisionMastered,
			version:  0,
			expected: ErrInvalidReviewDecisionVersion,
		},
		{
			name:     "事件版本越界",
			eventID:  reviewPlanServiceEventID,
			decision: model.ReviewDecisionMastered,
			version:  1 << 31,
			expected: ErrInvalidReviewDecisionVersion,
		},
		{
			name:     "自评取值未知",
			eventID:  reviewPlanServiceEventID,
			decision: "maybe",
			version:  1,
			expected: ErrInvalidReviewDecision,
		},
		{
			name:     "自评取值为空",
			eventID:  reviewPlanServiceEventID,
			decision: "",
			version:  1,
			expected: ErrInvalidReviewDecision,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewPlanServiceFixture()

			_, err := service.DecideReview(
				context.Background(),
				reviewPlanServiceUserID,
				test.eventID,
				DecideReviewInput{
					Decision:     test.decision,
					EventVersion: test.version,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
			if len(store.decisionCalls) != 0 {
				t.Fatal("非法输入必须在调用仓储之前被拒绝")
			}
		})
	}
}

func TestReviewPlanServiceDecideReviewChecksLearner(t *testing.T) {
	tests := []struct {
		name     string
		prepare  func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore)
		expected error
	}{
		{
			name: "用户不存在",
			prepare: func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore) {
				users.user = nil
			},
			expected: repository.ErrUserNotFound,
		},
		{
			name: "用户被禁用",
			prepare: func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore) {
				users.user.Status = model.UserStatusDisabled
			},
			expected: ErrUserDisabled,
		},
		{
			name: "教师不能使用复习计划",
			prepare: func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore) {
				users.user.Role = model.UserRoleTeacher
			},
			expected: ErrAIConversationForbidden,
		},
		{
			name: "管理员不能使用复习计划",
			prepare: func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore) {
				users.user.Role = model.UserRoleAdmin
			},
			expected: ErrAIConversationForbidden,
		},
		{
			name: "仓储故障原样上抛",
			prepare: func(users *reviewPlanServiceFakeUserReader, store *reviewPlanServiceFakeStore) {
				store.decisionErr = errors.New("database internals")
			},
			expected: errors.New("database internals"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, store := newReviewPlanServiceFixture()
			test.prepare(users, store)

			_, err := service.DecideReview(
				context.Background(),
				reviewPlanServiceUserID,
				reviewPlanServiceEventID,
				DecideReviewInput{
					Decision:     model.ReviewDecisionNeedsReview,
					EventVersion: 3,
				},
			)
			if err == nil {
				t.Fatal("预期返回错误")
			}
			if test.expected.Error() != "database internals" &&
				!errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
			if test.expected.Error() == "database internals" &&
				err.Error() != test.expected.Error() {
				t.Fatalf("仓储故障不应改写：%v", err)
			}
		})
	}
}

func TestReviewPlanServiceDecideReviewPassesServerTimeAndDecision(t *testing.T) {
	// 跨时区：时钟在 +08:00 时区读数，写进仓储的必须是同一时刻的 UTC 值，
	// 服务器本地时区不能影响复习排期。
	location := time.FixedZone("UTC+8", 8*60*60)
	readAt := time.Date(2026, time.September, 14, 20, 30, 0, 0, location)

	service, _, store := newReviewPlanServiceFixture()
	service.now = func() time.Time { return readAt }

	result, err := service.DecideReview(
		context.Background(),
		reviewPlanServiceUserID,
		reviewPlanServiceEventID,
		DecideReviewInput{
			Decision:     model.ReviewDecisionMastered,
			EventVersion: 4,
		},
	)
	if err != nil {
		t.Fatalf("自评失败：%v", err)
	}
	if result == nil || !result.PlanUpdated {
		t.Fatalf("自评结果不正确：%+v", result)
	}
	if len(store.decisionCalls) != 1 {
		t.Fatalf("预期调用一次聚合事务，实际 %d 次", len(store.decisionCalls))
	}

	input := store.decisionCalls[0]
	if input.UserID != reviewPlanServiceUserID ||
		input.SourceEventID != reviewPlanServiceEventID ||
		input.Decision != model.ReviewDecisionMastered ||
		input.ExpectedEventVersion != 4 {
		t.Fatalf("自评输入不正确：%+v", input)
	}
	if input.Now.Location() != time.UTC {
		t.Fatalf("仓储时钟必须归一到 UTC：%s", input.Now.Location())
	}
	if !input.Now.Equal(readAt) {
		t.Fatalf("跨时区读数必须落在同一时刻：%s", input.Now)
	}
}

func TestReviewPlanServiceDecideReviewRejectsUnauthenticatedContext(t *testing.T) {
	service, _, store := newReviewPlanServiceFixture()

	_, err := service.DecideReview(
		context.Background(),
		"",
		reviewPlanServiceEventID,
		DecideReviewInput{
			Decision:     model.ReviewDecisionNeedsReview,
			EventVersion: 1,
		},
	)
	if !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("缺少认证用户应视为不存在，实际为 %v", err)
	}
	if len(store.decisionCalls) != 0 {
		t.Fatal("缺少认证用户不得调用仓储")
	}
}

func TestReviewPlanServiceMissingDependenciesAreForbidden(t *testing.T) {
	service := &ReviewPlanService{}

	_, err := service.DecideReview(
		context.Background(),
		reviewPlanServiceUserID,
		reviewPlanServiceEventID,
		DecideReviewInput{
			Decision:     model.ReviewDecisionNeedsReview,
			EventVersion: 1,
		},
	)
	if !errors.Is(err, ErrAIConversationForbidden) {
		t.Fatalf("缺少依赖应拒绝访问，实际为 %v", err)
	}
}

// TestReviewPlanServiceReviewCycleMatrix 逐格验证冻结文档第 11 节的固定周期矩阵。
func TestReviewPlanServiceReviewCycleMatrix(t *testing.T) {
	tests := []struct {
		name         string
		stage        int
		outcome      string
		nextStage    int
		nextInterval time.Duration
	}{
		{name: "S0 通过", stage: 0, outcome: model.ReviewOutcomePassed, nextStage: 1, nextInterval: 7 * 24 * time.Hour},
		{name: "S1 通过", stage: 1, outcome: model.ReviewOutcomePassed, nextStage: 2, nextInterval: 21 * 24 * time.Hour},
		{name: "S2 通过", stage: 2, outcome: model.ReviewOutcomePassed, nextStage: 3, nextInterval: 60 * 24 * time.Hour},
		{name: "S3 通过", stage: 3, outcome: model.ReviewOutcomePassed, nextStage: 4, nextInterval: 120 * 24 * time.Hour},
		{name: "S4 通过", stage: 4, outcome: model.ReviewOutcomePassed, nextStage: 4, nextInterval: 120 * 24 * time.Hour},
		{name: "S0 部分掌握", stage: 0, outcome: model.ReviewOutcomePartial, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S1 部分掌握", stage: 1, outcome: model.ReviewOutcomePartial, nextStage: 1, nextInterval: 3 * 24 * time.Hour},
		{name: "S2 部分掌握", stage: 2, outcome: model.ReviewOutcomePartial, nextStage: 2, nextInterval: 3 * 24 * time.Hour},
		{name: "S3 部分掌握", stage: 3, outcome: model.ReviewOutcomePartial, nextStage: 3, nextInterval: 3 * 24 * time.Hour},
		{name: "S4 部分掌握", stage: 4, outcome: model.ReviewOutcomePartial, nextStage: 4, nextInterval: 3 * 24 * time.Hour},
		{name: "S0 失败", stage: 0, outcome: model.ReviewOutcomeFailed, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S1 失败", stage: 1, outcome: model.ReviewOutcomeFailed, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S2 失败", stage: 2, outcome: model.ReviewOutcomeFailed, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S3 失败", stage: 3, outcome: model.ReviewOutcomeFailed, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S4 失败", stage: 4, outcome: model.ReviewOutcomeFailed, nextStage: 0, nextInterval: 24 * time.Hour},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stage, interval, ok := model.NextReviewSchedule(test.stage, test.outcome)
			if !ok {
				t.Fatal("合法矩阵必须返回可用排期")
			}
			if stage != test.nextStage || interval != test.nextInterval {
				t.Fatalf(
					"预期 S%d +%s，实际 S%d +%s",
					test.nextStage,
					test.nextInterval,
					stage,
					interval,
				)
			}
		})
	}

	t.Run("越界输入被拒绝", func(t *testing.T) {
		for _, test := range []struct {
			stage   int
			outcome string
		}{
			{stage: -1, outcome: model.ReviewOutcomePassed},
			{stage: 5, outcome: model.ReviewOutcomePassed},
			{stage: 0, outcome: "unknown"},
			{stage: 0, outcome: ""},
		} {
			if _, _, ok := model.NextReviewSchedule(test.stage, test.outcome); ok {
				t.Fatalf("非法组合必须被拒绝：stage=%d outcome=%q", test.stage, test.outcome)
			}
		}
	})
}

// TestReviewPlanServiceDecisionMatrix 逐格验证学生自评的阶段与间隔。
func TestReviewPlanServiceDecisionMatrix(t *testing.T) {
	tests := []struct {
		name         string
		stage        int
		decision     string
		nextStage    int
		nextInterval time.Duration
	}{
		{name: "没计划时选择需要复习", stage: 0, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "没计划时选择已经掌握", stage: 0, decision: model.ReviewDecisionMastered, nextStage: 1, nextInterval: 7 * 24 * time.Hour},
		{name: "S0 需要复习", stage: 0, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S1 需要复习", stage: 1, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S2 需要复习", stage: 2, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S3 需要复习", stage: 3, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S4 需要复习", stage: 4, decision: model.ReviewDecisionNeedsReview, nextStage: 0, nextInterval: 24 * time.Hour},
		{name: "S0 已经掌握", stage: 0, decision: model.ReviewDecisionMastered, nextStage: 1, nextInterval: 7 * 24 * time.Hour},
		{name: "S1 已经掌握不提高阶段", stage: 1, decision: model.ReviewDecisionMastered, nextStage: 1, nextInterval: 7 * 24 * time.Hour},
		{name: "S2 已经掌握不提高阶段", stage: 2, decision: model.ReviewDecisionMastered, nextStage: 2, nextInterval: 7 * 24 * time.Hour},
		{name: "S3 已经掌握不提高阶段", stage: 3, decision: model.ReviewDecisionMastered, nextStage: 3, nextInterval: 7 * 24 * time.Hour},
		{name: "S4 已经掌握不提高阶段", stage: 4, decision: model.ReviewDecisionMastered, nextStage: 4, nextInterval: 7 * 24 * time.Hour},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stage, interval, ok := model.NextReviewDecisionSchedule(
				test.stage,
				test.decision,
			)
			if !ok {
				t.Fatal("合法自评必须返回可用排期")
			}
			if stage != test.nextStage || interval != test.nextInterval {
				t.Fatalf(
					"预期 S%d +%s，实际 S%d +%s",
					test.nextStage,
					test.nextInterval,
					stage,
					interval,
				)
			}
		})
	}

	t.Run("越界输入被拒绝", func(t *testing.T) {
		for _, test := range []struct {
			stage    int
			decision string
		}{
			{stage: -1, decision: model.ReviewDecisionMastered},
			{stage: 5, decision: model.ReviewDecisionMastered},
			{stage: 0, decision: "maybe"},
		} {
			if _, _, ok := model.NextReviewDecisionSchedule(test.stage, test.decision); ok {
				t.Fatalf("非法组合必须被拒绝：stage=%d decision=%q", test.stage, test.decision)
			}
		}
	})
}

// TestReviewPlanServiceTightenForNegativeEventPolicy 验证只有可信负向事件才收紧计划。
func TestReviewPlanServiceTightenForNegativeEventPolicy(t *testing.T) {
	pointID := reviewPlanServicePointID

	trusted := model.LearningEvent{
		ID:                reviewPlanServiceEventID,
		UserID:            reviewPlanServiceUserID,
		KnowledgePointID:  &pointID,
		EventType:         "learning_signal",
		EvidenceDirection: model.LearningEventEvidenceDirectionNegative,
		EvidenceStrength:  model.LearningEventEvidenceStrengthHigh,
		Confidence:        0.7,
		SourceType:        model.LearningEventSourceMain,
		Status:            model.LearningEventStatusActive,
	}

	tests := []struct {
		name    string
		prepare func(event *model.LearningEvent)
		trusted bool
	}{
		{
			name:    "主线高分负向事件",
			prepare: func(event *model.LearningEvent) {},
			trusted: true,
		},
		{
			name:    "旁路高分负向事件",
			prepare: func(event *model.LearningEvent) { event.SourceType = model.LearningEventSourceSide },
			trusted: true,
		},
		{
			name: "正向事件",
			prepare: func(event *model.LearningEvent) {
				event.EvidenceDirection = model.LearningEventEvidenceDirectionPositive
			},
			trusted: false,
		},
		{
			name: "中性事件",
			prepare: func(event *model.LearningEvent) {
				event.EvidenceDirection = model.LearningEventEvidenceDirectionNeutral
			},
			trusted: false,
		},
		{
			name:    "强度不够",
			prepare: func(event *model.LearningEvent) { event.EvidenceStrength = model.LearningEventEvidenceStrengthMedium },
			trusted: false,
		},
		{
			name:    "置信度低于阈值",
			prepare: func(event *model.LearningEvent) { event.Confidence = 0.69 },
			trusted: false,
		},
		{
			name:    "复习汇总事件",
			prepare: func(event *model.LearningEvent) { event.SourceType = model.LearningEventSourceReview },
			trusted: false,
		},
		{
			name:    "学生自评事件",
			prepare: func(event *model.LearningEvent) { event.SourceType = model.LearningEventSourceUserAction },
			trusted: false,
		},
		{
			name:    "非 active 事件",
			prepare: func(event *model.LearningEvent) { event.Status = model.LearningEventStatusDisputed },
			trusted: false,
		},
		{
			name:    "缺少规范知识点",
			prepare: func(event *model.LearningEvent) { event.KnowledgePointID = nil },
			trusted: false,
		},
		{
			name:    "规范知识点为空串",
			prepare: func(event *model.LearningEvent) { empty := "  "; event.KnowledgePointID = &empty },
			trusted: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newReviewPlanServiceFixture()
			event := trusted
			test.prepare(&event)

			if err := service.TightenForNegativeEvent(context.Background(), event); err != nil {
				t.Fatalf("收紧处理失败：%v", err)
			}

			if !test.trusted {
				if len(store.tightenCalls) != 0 {
					t.Fatal("不可信事件不得触碰复习计划")
				}
				return
			}
			if len(store.tightenCalls) != 1 {
				t.Fatalf("可信事件必须收紧一次，实际 %d 次", len(store.tightenCalls))
			}
			input := store.tightenCalls[0]
			if input.UserID != reviewPlanServiceUserID ||
				input.KnowledgePointID != reviewPlanServicePointID ||
				input.TriggerEventID != reviewPlanServiceEventID {
				t.Fatalf("收紧输入不正确：%+v", input)
			}
			if input.Now.IsZero() || input.Now.Location() != time.UTC {
				t.Fatalf("收紧必须使用服务端 UTC 时钟：%s", input.Now)
			}
		})
	}
}

func TestReviewPlanServiceTightenForNegativeEventUsesInjectedClock(t *testing.T) {
	readAt := time.Date(2026, time.September, 14, 8, 0, 0, 0,
		time.FixedZone("UTC-5", -5*60*60))
	pointID := reviewPlanServicePointID

	service, _, store := newReviewPlanServiceFixture()
	service.now = func() time.Time { return readAt }

	event := model.LearningEvent{
		ID:                reviewPlanServiceEventID,
		UserID:            reviewPlanServiceUserID,
		KnowledgePointID:  &pointID,
		EvidenceDirection: model.LearningEventEvidenceDirectionNegative,
		EvidenceStrength:  model.LearningEventEvidenceStrengthHigh,
		Confidence:        0.95,
		SourceType:        model.LearningEventSourceSide,
		Status:            model.LearningEventStatusActive,
	}

	if err := service.TightenForNegativeEvent(context.Background(), event); err != nil {
		t.Fatalf("收紧处理失败：%v", err)
	}
	if len(store.tightenCalls) != 1 {
		t.Fatal("预期调用一次收紧")
	}
	if !store.tightenCalls[0].Now.Equal(readAt) {
		t.Fatalf("跨时区读数必须落在同一时刻：%s", store.tightenCalls[0].Now)
	}
}

func TestReviewPlanServiceTightenForNegativeEventPropagatesFailure(t *testing.T) {
	pointID := reviewPlanServicePointID

	service, _, store := newReviewPlanServiceFixture()
	store.tightenErr = errors.New("tighten failed")

	event := model.LearningEvent{
		ID:                reviewPlanServiceEventID,
		UserID:            reviewPlanServiceUserID,
		KnowledgePointID:  &pointID,
		EvidenceDirection: model.LearningEventEvidenceDirectionNegative,
		EvidenceStrength:  model.LearningEventEvidenceStrengthHigh,
		Confidence:        1,
		SourceType:        model.LearningEventSourceMain,
		Status:            model.LearningEventStatusActive,
	}

	if err := service.TightenForNegativeEvent(context.Background(), event); err == nil {
		t.Fatal("收紧失败必须上抛，让后台任务重试")
	}
}

func TestReviewPlanServiceTightenForNegativeEventWithoutStoreIsNoop(t *testing.T) {
	var service *ReviewPlanService

	event := model.LearningEvent{
		ID:                reviewPlanServiceEventID,
		UserID:            reviewPlanServiceUserID,
		EvidenceDirection: model.LearningEventEvidenceDirectionNegative,
		EvidenceStrength:  model.LearningEventEvidenceStrengthHigh,
		Confidence:        1,
		SourceType:        model.LearningEventSourceMain,
		Status:            model.LearningEventStatusActive,
	}

	if err := service.TightenForNegativeEvent(context.Background(), event); err != nil {
		t.Fatalf("缺少依赖时不应报错：%v", err)
	}
}

// TestReviewPlanServiceLifecycleValidatesInput 验证生命周期操作先校验编号与版本。
func TestReviewPlanServiceLifecycleValidatesInput(t *testing.T) {
	const validPlanID = "44444444-4444-4444-4444-444444444444"

	tests := []struct {
		name     string
		planID   string
		version  int
		expected error
	}{
		{
			name:     "计划编号不是 UUID",
			planID:   "not-a-uuid",
			version:  1,
			expected: ErrInvalidReviewPlanID,
		},
		{
			name:     "缺少乐观锁版本",
			planID:   validPlanID,
			version:  0,
			expected: ErrInvalidReviewPlanVersion,
		},
		{
			name:     "乐观锁版本越界",
			planID:   validPlanID,
			version:  1 << 31,
			expected: ErrInvalidReviewPlanVersion,
		},
	}

	operations := map[string]func(
		service *ReviewPlanService,
		ctx context.Context,
		userID string,
		planID string,
		version int,
	) error{
		"暂停": func(service *ReviewPlanService, ctx context.Context, userID string, planID string, version int) error {
			_, err := service.PauseReviewPlan(ctx, userID, planID, version)
			return err
		},
		"恢复": func(service *ReviewPlanService, ctx context.Context, userID string, planID string, version int) error {
			_, err := service.ResumeReviewPlan(ctx, userID, planID, version)
			return err
		},
		"延后": func(service *ReviewPlanService, ctx context.Context, userID string, planID string, version int) error {
			_, err := service.SnoozeReviewPlan(ctx, userID, planID, version)
			return err
		},
		"删除": func(service *ReviewPlanService, ctx context.Context, userID string, planID string, version int) error {
			return service.DeleteReviewPlan(ctx, userID, planID, version)
		},
	}

	for name, operation := range operations {
		for _, test := range tests {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				reviewPlanService, _, store := newReviewPlanServiceFixture()

				err := operation(
					reviewPlanService,
					context.Background(),
					reviewPlanServiceUserID,
					test.planID,
					test.version,
				)
				if !errors.Is(err, test.expected) {
					t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
				}
				if len(store.lifecycle) != 0 {
					t.Fatal("非法输入必须在调用仓储之前被拒绝")
				}
			})
		}
	}
}

// TestReviewPlanServiceReadsRejectNonStudent 验证读取接口同样只对学生开放。
func TestReviewPlanServiceReadsRejectNonStudent(t *testing.T) {
	const planID = "44444444-4444-4444-4444-444444444444"

	tests := []struct {
		name     string
		role     string
		status   string
		expected error
	}{
		{
			name:     "教师不能读取复习计划",
			role:     model.UserRoleTeacher,
			status:   model.UserStatusActive,
			expected: ErrAIConversationForbidden,
		},
		{
			name:     "禁用学生不能读取复习计划",
			role:     model.UserRoleStudent,
			status:   model.UserStatusDisabled,
			expected: ErrUserDisabled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reviewPlanService, users, store := newReviewPlanServiceFixture()
			users.user.Role = test.role
			users.user.Status = test.status

			operations := []func() error{
				func() error {
					_, err := reviewPlanService.GetReviewPlan(context.Background(), reviewPlanServiceUserID, planID)
					return err
				},
				func() error {
					_, err := reviewPlanService.ListReviewPlans(context.Background(), reviewPlanServiceUserID, ListReviewPlansInput{})
					return err
				},
				func() error {
					_, err := reviewPlanService.ListDueReviewPlans(context.Background(), reviewPlanServiceUserID, ListDueReviewPlansInput{})
					return err
				},
			}

			for index, operation := range operations {
				err := operation()
				if !errors.Is(err, test.expected) {
					t.Fatalf("第 %d 个读取操作预期错误 %v，实际为 %v", index, test.expected, err)
				}
			}
			if len(store.lifecycle) != 0 || store.listFilter.Limit != 0 {
				t.Fatal("非学生请求不得触达仓储")
			}
		})
	}
}

// TestReviewPlanServiceListsUseServerClockAndPagination 验证列表只用服务端时钟与合法分页。
func TestReviewPlanServiceListsUseServerClockAndPagination(t *testing.T) {
	location := time.FixedZone("UTC+8", 8*60*60)
	readAt := time.Date(2026, time.September, 15, 9, 0, 0, 0, location)

	reviewPlanService, _, store := newReviewPlanServiceFixture()
	reviewPlanService.now = func() time.Time { return readAt }
	store.duePage = &repository.ReviewPlanListPage{Limit: ReviewPlanPageDefaultLimit}

	status := model.ReviewPlanStatusPaused
	if _, err := reviewPlanService.ListReviewPlans(
		context.Background(),
		reviewPlanServiceUserID,
		ListReviewPlansInput{Status: &status, Limit: 0, Offset: 5},
	); err != nil {
		t.Fatalf("计划列表失败：%v", err)
	}
	if store.listFilter.Status == nil || *store.listFilter.Status != model.ReviewPlanStatusPaused {
		t.Fatalf("状态筛选没有透传：%+v", store.listFilter)
	}
	if store.listFilter.Limit != ReviewPlanPageDefaultLimit || store.listFilter.Offset != 5 {
		t.Fatalf("分页没有补默认值：%+v", store.listFilter)
	}

	if _, err := reviewPlanService.ListDueReviewPlans(
		context.Background(),
		reviewPlanServiceUserID,
		ListDueReviewPlansInput{Limit: 30},
	); err != nil {
		t.Fatalf("到期列表失败：%v", err)
	}
	if store.dueFilter.Now.Location() != time.UTC || !store.dueFilter.Now.Equal(readAt) {
		t.Fatalf("到期判断必须用服务端 UTC 时钟：%s", store.dueFilter.Now)
	}
	if store.dueFilter.Limit != 30 {
		t.Fatalf("到期列表分页不正确：%+v", store.dueFilter)
	}
}

// TestReviewPlanServiceListsRejectInvalidPagination 验证越界分页在业务层被拒绝。
func TestReviewPlanServiceListsRejectInvalidPagination(t *testing.T) {
	tests := []struct {
		name     string
		limit    int
		offset   int
		expected error
	}{
		{name: "每页数量越界", limit: repository.ReviewPlanPageMaxLimit + 1, offset: 0, expected: repository.ErrReviewPlanInvalidPagination},
		{name: "偏移量为负", limit: 10, offset: -1, expected: repository.ErrReviewPlanInvalidPagination},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reviewPlanService, _, store := newReviewPlanServiceFixture()

			_, err := reviewPlanService.ListReviewPlans(
				context.Background(),
				reviewPlanServiceUserID,
				ListReviewPlansInput{Limit: test.limit, Offset: test.offset},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
			if store.listFilter.Limit != 0 {
				t.Fatal("非法分页不得触达仓储")
			}
		})
	}
}

// TestReviewPlanServiceSnoozeUsesFixedServerInterval 验证延后固定为服务端 24 小时。
func TestReviewPlanServiceSnoozeUsesFixedServerInterval(t *testing.T) {
	const planID = "44444444-4444-4444-4444-444444444444"

	readAt := time.Date(2026, time.September, 15, 9, 0, 0, 0, time.UTC)

	reviewPlanService, _, store := newReviewPlanServiceFixture()
	reviewPlanService.now = func() time.Time { return readAt }
	store.plan = &model.ReviewPlan{ID: planID}

	if _, err := reviewPlanService.SnoozeReviewPlan(
		context.Background(),
		reviewPlanServiceUserID,
		planID,
		3,
	); err != nil {
		t.Fatalf("延后失败：%v", err)
	}
	if len(store.snoozeUntil) != 1 {
		t.Fatalf("预期调用一次延后，实际 %d 次", len(store.snoozeUntil))
	}
	if want := readAt.Add(ReviewPlanSnoozeInterval); !store.snoozeUntil[0].Equal(want) {
		t.Fatalf("延后截止时间应为 %s，实际为 %s", want, store.snoozeUntil[0])
	}
}

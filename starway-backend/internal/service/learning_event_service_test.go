package service

import (
	"context" // 为学习事件业务测试提供请求上下文。
	"errors"  // 构造仓储失败并检查稳定错误。
	"strings" // 构造边界长度筛选值。
	"testing" // 提供 Go 测试与子测试能力。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户和学习事件测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 模拟仓储分页、版本和权限行为。
)

const (
	learningEventServiceUserID         = "11111111-1111-1111-1111-111111111111"
	learningEventServiceEventID        = "22222222-2222-2222-2222-222222222222"
	learningEventServiceSelfEventID    = "33333333-3333-3333-3333-333333333333"
	learningEventServiceConversation   = "44444444-4444-4444-4444-444444444444"
	learningEventServiceRunID          = "55555555-5555-5555-5555-555555555555"
	learningEventServiceKnowledgePoint = "77777777-7777-4777-8777-777777777777"
)

type learningEventServiceFakeUserReader struct {
	user *model.User
	err  error
}

func (f *learningEventServiceFakeUserReader) GetByID(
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

type learningEventServiceFakeStore struct {
	events map[string]*model.LearningEvent

	page *repository.LearningEventListPage

	listErr error

	createErr error

	transitionErr error

	transitionThenConflict bool

	deleteErr error

	listCalled bool

	createCalls int

	transitionCalls []repository.TransitionLearningEventStatusInput

	deleteCalls int

	receivedUserID string

	receivedFilter repository.LearningEventListFilter

	createdEvents []model.LearningEvent
}

func (f *learningEventServiceFakeStore) Create(
	ctx context.Context,
	event model.LearningEvent,
) (*model.LearningEvent, bool, error) {
	f.createCalls++
	f.createdEvents = append(f.createdEvents, event)
	if f.createErr != nil {
		return nil, false, f.createErr
	}
	key := event.SourceType + ":" + event.SourceID + ":" + event.EventType + ":" + event.KnowledgePointKey
	for _, existing := range f.events {
		if existing.SourceType+":"+existing.SourceID+":"+existing.EventType+":"+existing.KnowledgePointKey == key {
			return copyLearningEvent(existing), false, nil
		}
	}
	created := copyLearningEvent(&event)
	created.ID = learningEventServiceSelfEventID
	created.Status = model.LearningEventStatusActive
	f.events[created.ID] = created
	return copyLearningEvent(created), true, nil
}

func (f *learningEventServiceFakeStore) GetByID(
	ctx context.Context,
	userID string,
	eventID string,
) (*model.LearningEvent, error) {
	event, exists := f.events[eventID]
	if !exists || event.UserID != userID {
		return nil, repository.ErrLearningEventNotFound
	}
	return copyLearningEvent(event), nil
}

func (f *learningEventServiceFakeStore) ListByUser(
	ctx context.Context,
	userID string,
	filter repository.LearningEventListFilter,
) (*repository.LearningEventListPage, error) {
	f.listCalled = true
	f.receivedUserID = userID
	f.receivedFilter = filter
	return f.page, f.listErr
}

func (f *learningEventServiceFakeStore) TransitionStatus(
	ctx context.Context,
	input repository.TransitionLearningEventStatusInput,
) (*model.LearningEvent, error) {
	f.transitionCalls = append(f.transitionCalls, input)
	event, exists := f.events[input.EventID]
	if !exists || event.UserID != input.UserID {
		return nil, repository.ErrLearningEventNotFound
	}
	if f.transitionThenConflict {
		event.Status = input.Status
		event.Version++
		return nil, repository.ErrLearningEventVersionConflict
	}
	if f.transitionErr != nil {
		return nil, f.transitionErr
	}
	if event.Version != input.ExpectedVersion {
		return nil, repository.ErrLearningEventVersionConflict
	}
	event.Status = input.Status
	event.Version++
	return copyLearningEvent(event), nil
}

func (f *learningEventServiceFakeStore) DeleteAIEvent(
	ctx context.Context,
	userID string,
	eventID string,
) error {
	f.deleteCalls++
	f.receivedUserID = userID
	if f.deleteErr != nil {
		return f.deleteErr
	}
	event, exists := f.events[eventID]
	if !exists || event.UserID != userID {
		return repository.ErrLearningEventNotFound
	}
	if event.SourceType != model.LearningEventSourceMain &&
		event.SourceType != model.LearningEventSourceSide {
		return repository.ErrLearningEventNotDeletable
	}
	delete(f.events, eventID)
	return nil
}

func newLearningEventServiceFixture() (
	*LearningEventService,
	*learningEventServiceFakeUserReader,
	*learningEventServiceFakeStore,
) {
	users := &learningEventServiceFakeUserReader{
		user: &model.User{
			ID:     learningEventServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	conversationID := learningEventServiceConversation
	runID := learningEventServiceRunID
	store := &learningEventServiceFakeStore{
		events: map[string]*model.LearningEvent{
			learningEventServiceEventID: {
				ID:                  learningEventServiceEventID,
				UserID:              learningEventServiceUserID,
				Subject:             stringPointer("物理"),
				EducationStage:      stringPointer("高中"),
				KnowledgePointKey:   "physics.kinematics.acceleration",
				KnowledgePointLabel: "匀加速直线运动",
				KnowledgePointID:    stringPointer(learningEventServiceKnowledgePoint),
				EventType:           "repeated_confusion",
				EvidenceDirection:   model.LearningEventEvidenceDirectionNegative,
				EvidenceStrength:    model.LearningEventEvidenceStrengthMedium,
				Confidence:          0.8,
				Summary:             "混淆速度与加速度",
				SourceType:          model.LearningEventSourceMain,
				SourceID:            "66666666-6666-6666-6666-666666666666",
				ConversationID:      &conversationID,
				SourceAgentRunID:    &runID,
				Status:              model.LearningEventStatusActive,
				Version:             1,
			},
		},
		page: &repository.LearningEventListPage{
			Items:  []model.LearningEvent{},
			Limit:  DefaultLearningEventListLimit,
			Offset: 0,
			Total:  0,
		},
	}
	return NewLearningEventService(users, store), users, store
}

func TestLearningEventService_ListLearningEvents_NormalizesAndDelegates(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	subject := "  物理  "
	key := " physics.kinematics.acceleration "
	status := model.LearningEventStatusActive

	page, err := service.ListLearningEvents(
		context.Background(),
		learningEventServiceUserID,
		ListLearningEventsInput{
			Subject:           &subject,
			KnowledgePointKey: &key,
			Status:            &status,
			Offset:            3,
		},
	)
	if err != nil || page != store.page {
		t.Fatalf("查询学习事件结果不正确：page=%+v, err=%v", page, err)
	}
	if !store.listCalled || store.receivedUserID != learningEventServiceUserID ||
		store.receivedFilter.Limit != DefaultLearningEventListLimit ||
		store.receivedFilter.Offset != 3 || store.receivedFilter.Subject == nil ||
		*store.receivedFilter.Subject != "物理" ||
		store.receivedFilter.KnowledgePointKey == nil ||
		*store.receivedFilter.KnowledgePointKey != "physics.kinematics.acceleration" {
		t.Fatal("列表筛选未按预期规范化或未使用认证用户")
	}
}

func TestLearningEventService_ListLearningEvents_RejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name  string
		input ListLearningEventsInput
		want  error
	}{
		{
			name:  "未知状态",
			input: ListLearningEventsInput{Status: stringPointer("unknown")},
			want:  ErrInvalidLearningEventFilter,
		},
		{
			name: "筛选文本超长",
			input: ListLearningEventsInput{
				KnowledgePointKey: stringPointer(strings.Repeat("a", 201)),
			},
			want: ErrInvalidLearningEventFilter,
		},
		{
			name:  "分页超限",
			input: ListLearningEventsInput{Limit: MaxLearningEventListLimit + 1},
			want:  ErrInvalidLearningEventPagination,
		},
		{
			name:  "负偏移",
			input: ListLearningEventsInput{Offset: -1},
			want:  ErrInvalidLearningEventPagination,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, store := newLearningEventServiceFixture()
			_, err := service.ListLearningEvents(
				context.Background(),
				learningEventServiceUserID,
				test.input,
			)
			if !errors.Is(err, test.want) {
				t.Fatalf("预期错误 %v，实际为 %v", test.want, err)
			}
			if store.listCalled {
				t.Fatal("无效列表参数不应访问仓储")
			}
		})
	}
}

func TestLearningEventService_ResolveLearningEvent_CreatesTraceableAssessment(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	event, err := service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if event.Status != model.LearningEventStatusResolvedByUser || event.Version != 2 {
		t.Fatalf("原事件没有被斩掉：%+v", event)
	}
	if len(store.createdEvents) != 1 {
		t.Fatalf("应恰好新增一条自评事件，实际创建 %d 条", len(store.createdEvents))
	}
	assessment := store.createdEvents[0]
	if assessment.UserID != learningEventServiceUserID ||
		assessment.SourceType != model.LearningEventSourceUserAction ||
		assessment.SourceID != learningEventServiceEventID ||
		assessment.EventType != learningEventSelfAssessmentType ||
		assessment.EvidenceDirection != model.LearningEventEvidenceDirectionPositive ||
		assessment.EvidenceStrength != model.LearningEventEvidenceStrengthHigh ||
		assessment.Confidence != 1 ||
		assessment.KnowledgePointKey != "physics.kinematics.acceleration" ||
		assessment.KnowledgePointLabel != "匀加速直线运动" ||
		// 自评是来源事件同一知识点的补充证据，必须直接沿用来源事件的规范
		// 编号：按文本重新解析时，目录改名或临时知识点合并都可能把它落到
		// 另一个知识点上，把同一知识点的证据拆散。
		assessment.KnowledgePointID == nil ||
		*assessment.KnowledgePointID != learningEventServiceKnowledgePoint ||
		assessment.ConversationID == nil || *assessment.ConversationID != learningEventServiceConversation ||
		assessment.SourceAgentRunID == nil || *assessment.SourceAgentRunID != learningEventServiceRunID {
		t.Fatalf("自评事件缺少明确证据或来源追踪信息：%+v", assessment)
	}
}

func TestLearningEventService_ResolveLearningEvent_RetryRepairsAssessmentIdempotently(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	store.createErr = errors.New("自评写入临时失败")
	_, err := service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if err == nil {
		t.Fatal("自评写入失败时应返回错误，不能伪报完整成功")
	}
	store.createErr = nil
	_, err = service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.transitionCalls) != 1 || store.createCalls != 2 || len(store.events) != 2 {
		t.Fatalf("重试应只转换一次状态并幂等补齐一条自评：transitions=%d creates=%d events=%d", len(store.transitionCalls), store.createCalls, len(store.events))
	}
}

func TestLearningEventService_ResolveLearningEvent_ConcurrentRetryFinishesSelfAssessment(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	store.transitionThenConflict = true
	event, err := service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if event.Status != model.LearningEventStatusResolvedByUser || store.createCalls != 1 {
		t.Fatal("并发请求已斩掉事件时应补齐自评并按幂等成功返回")
	}
}

func TestLearningEventService_ResolveLearningEvent_RejectsWrongStateAndVersion(t *testing.T) {
	t.Run("已经争议", func(t *testing.T) {
		service, _, store := newLearningEventServiceFixture()
		store.events[learningEventServiceEventID].Status = model.LearningEventStatusDisputed
		_, err := service.ResolveLearningEvent(context.Background(), learningEventServiceUserID, learningEventServiceEventID, 1)
		if !errors.Is(err, ErrLearningEventInvalidTransition) || store.createCalls != 0 {
			t.Fatalf("争议事件不应斩掉：err=%v", err)
		}
	})
	t.Run("版本过期", func(t *testing.T) {
		service, _, store := newLearningEventServiceFixture()
		_, err := service.ResolveLearningEvent(context.Background(), learningEventServiceUserID, learningEventServiceEventID, 2)
		if !errors.Is(err, repository.ErrLearningEventVersionConflict) || store.createCalls != 0 {
			t.Fatalf("过期版本应返回冲突：err=%v", err)
		}
	})
}

func TestLearningEventService_ResolveLearningEvent_DoesNotNestSelfAssessments(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	store.events[learningEventServiceEventID].EventType = learningEventSelfAssessmentType
	store.events[learningEventServiceEventID].Status = model.LearningEventStatusResolvedByUser
	_, err := service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if !errors.Is(err, ErrLearningEventInvalidTransition) || store.createCalls != 0 {
		t.Fatalf("自评事件不能嵌套创建新的自评事件：err=%v, create_calls=%d", err, store.createCalls)
	}
}

func TestLearningEventService_RestoreLearningEvent_OnlyRestoresResolvedEvent(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	store.events[learningEventServiceEventID].Status = model.LearningEventStatusResolvedByUser
	store.events[learningEventServiceEventID].Version = 2
	updated, err := service.RestoreLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		2,
	)
	if err != nil || updated.Status != model.LearningEventStatusActive || updated.Version != 3 {
		t.Fatalf("恢复学习事件失败：event=%+v, err=%v", updated, err)
	}
	if store.createCalls != 0 {
		t.Fatal("恢复操作不应凭空增加自评事件")
	}
	_, err = service.RestoreLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		3,
	)
	if !errors.Is(err, ErrLearningEventInvalidTransition) {
		t.Fatalf("重复恢复应拒绝：%v", err)
	}
}

func TestLearningEventService_DisputeLearningEvent_OnlyDisputesActiveAISource(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	updated, err := service.DisputeLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		1,
	)
	if err != nil || updated.Status != model.LearningEventStatusDisputed {
		t.Fatalf("争议 AI 派生事件失败：event=%+v, err=%v", updated, err)
	}
	store.events[learningEventServiceEventID].SourceType = model.LearningEventSourceAssignmentSubmission
	_, err = service.DisputeLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
		2,
	)
	if !errors.Is(err, ErrLearningEventInvalidTransition) {
		t.Fatalf("正式业务来源不应通过 AI 争议接口篡改：%v", err)
	}
}

func TestLearningEventService_DeleteLearningEvent_DelegatesSourcePermission(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	if err := service.DeleteLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
	); err != nil {
		t.Fatal(err)
	}
	if store.deleteCalls != 1 || store.receivedUserID != learningEventServiceUserID {
		t.Fatal("删除必须带认证用户并委托仓储执行来源权限校验")
	}
	store.events[learningEventServiceEventID] = &model.LearningEvent{
		ID:         learningEventServiceEventID,
		UserID:     learningEventServiceUserID,
		SourceType: model.LearningEventSourceUserAction,
	}
	if err := service.DeleteLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		learningEventServiceEventID,
	); !errors.Is(err, repository.ErrLearningEventNotDeletable) {
		t.Fatalf("用户自评事件不能物理删除：%v", err)
	}
}

func TestLearningEventService_HidesForeignEventsAndRejectsInvalidIDs(t *testing.T) {
	service, _, store := newLearningEventServiceFixture()
	_, err := service.ResolveLearningEvent(
		context.Background(),
		learningEventServiceUserID,
		"not-a-uuid",
		1,
	)
	if !errors.Is(err, ErrInvalidLearningEventID) || len(store.transitionCalls) != 0 {
		t.Fatalf("无效事件编号应在访问仓储前拒绝：%v", err)
	}
	_, err = service.ResolveLearningEvent(
		context.Background(),
		"77777777-7777-7777-7777-777777777777",
		learningEventServiceEventID,
		1,
	)
	if !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("其他用户资源应对调用者不可见：%v", err)
	}
}

func TestLearningEventService_RequiresActiveAIUser(t *testing.T) {
	service, users, _ := newLearningEventServiceFixture()
	users.user.Status = model.UserStatusDisabled
	_, err := service.ListLearningEvents(
		context.Background(),
		learningEventServiceUserID,
		ListLearningEventsInput{},
	)
	if !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("禁用用户不应查看学习事件：%v", err)
	}
	users.user.Status = model.UserStatusActive
	users.user.Role = model.UserRoleAdmin
	_, err = service.ListLearningEvents(
		context.Background(),
		learningEventServiceUserID,
		ListLearningEventsInput{},
	)
	if !errors.Is(err, ErrAIConversationForbidden) {
		t.Fatalf("管理员角色不应使用学习个性化接口：%v", err)
	}
}

func copyLearningEvent(event *model.LearningEvent) *model.LearningEvent {
	if event == nil {
		return nil
	}
	copy := *event
	return &copy
}

func stringPointer(value string) *string {
	return &value
}

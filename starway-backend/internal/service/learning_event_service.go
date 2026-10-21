package service

import (
	"context"      // 传递学习事件业务请求的取消信号和超时。
	"errors"       // 定义学习事件输入和状态流转错误。
	"math"         // 限制版本和偏移量在安全整数范围内。
	"strings"      // 清理列表筛选文本。
	"unicode/utf8" // 按 Unicode 字符数校验筛选文本。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户和学习事件模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用学习事件仓储并复用稳定错误。
)

const (
	// DefaultLearningEventListLimit 是学习事件列表默认返回数量。
	DefaultLearningEventListLimit = 20

	// MaxLearningEventListLimit 与仓储单页上限保持一致。
	MaxLearningEventListLimit = repository.LearningEventPageMaxLimit

	learningEventSelfAssessmentType = "user_self_assessment"
)

var (
	// ErrInvalidLearningEventID 表示学习事件编号格式无效。
	ErrInvalidLearningEventID = errors.New("invalid learning event ID")

	// ErrInvalidLearningEventVersion 表示状态修改的预期版本无效。
	ErrInvalidLearningEventVersion = errors.New("invalid learning event version")

	// ErrInvalidLearningEventFilter 表示列表筛选条件无效。
	ErrInvalidLearningEventFilter = errors.New("invalid learning event filter")

	// ErrInvalidLearningEventPagination 表示列表分页参数无效。
	ErrInvalidLearningEventPagination = errors.New("invalid learning event pagination")

	// ErrLearningEventInvalidTransition 表示当前状态不允许执行所请求的操作。
	ErrLearningEventInvalidTransition = errors.New("learning event status transition is invalid")
)

// ListLearningEventsInput 表示用户查看学习事件时提供的筛选和分页条件。
type ListLearningEventsInput struct {
	Subject           *string
	EducationStage    *string
	KnowledgePointKey *string
	Status            *string
	Limit             int
	Offset            int
}

// LearningEventUserReader 定义学习事件业务所需的用户查询能力。
type LearningEventUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// LearningEventStore 定义学习事件业务层需要的数据访问能力。
type LearningEventStore interface {
	Create(
		ctx context.Context,
		event model.LearningEvent,
	) (*model.LearningEvent, bool, error)

	GetByID(
		ctx context.Context,
		userID string,
		eventID string,
	) (*model.LearningEvent, error)

	ListByUser(
		ctx context.Context,
		userID string,
		filter repository.LearningEventListFilter,
	) (*repository.LearningEventListPage, error)

	TransitionStatus(
		ctx context.Context,
		input repository.TransitionLearningEventStatusInput,
	) (*model.LearningEvent, error)

	DeleteAIEvent(
		ctx context.Context,
		userID string,
		eventID string,
	) error
}

// LearningEventService 负责学习事件查询、用户权限和生命周期规则。
type LearningEventService struct {
	userReader LearningEventUserReader

	store LearningEventStore
}

// NewLearningEventService 创建学习事件业务服务。
func NewLearningEventService(
	userReader LearningEventUserReader,
	store LearningEventStore,
) *LearningEventService {
	return &LearningEventService{
		userReader: userReader,
		store:      store,
	}
}

// ListLearningEvents 返回当前用户筛选后的学习事件和分页信息。
func (s *LearningEventService) ListLearningEvents(
	ctx context.Context,
	userID string,
	input ListLearningEventsInput,
) (*repository.LearningEventListPage, error) {
	user, err := s.getActiveLearningEventUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	filter, err := normalizeLearningEventListInput(input)
	if err != nil {
		return nil, err
	}

	return s.store.ListByUser(
		ctx,
		user.ID,
		filter,
	)
}

// ResolveLearningEvent 斩掉一条学习事件，并幂等补齐可追溯的正向自评事件。
func (s *LearningEventService) ResolveLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	if !isValidConversationID(eventID) {
		return nil, ErrInvalidLearningEventID
	}
	if !isValidLearningEventVersion(expectedVersion) {
		return nil, ErrInvalidLearningEventVersion
	}

	user, err := s.getActiveLearningEventUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	event, err := s.store.GetByID(ctx, user.ID, eventID)
	if err != nil {
		return nil, err
	}
	if event.EventType == learningEventSelfAssessmentType {
		return nil, ErrLearningEventInvalidTransition
	}
	if event.Status == model.LearningEventStatusResolvedByUser {
		return event, s.ensureLearningEventSelfAssessment(ctx, event)
	}
	if event.Status != model.LearningEventStatusActive {
		return nil, ErrLearningEventInvalidTransition
	}

	resolved, err := s.store.TransitionStatus(
		ctx,
		repository.TransitionLearningEventStatusInput{
			UserID:          user.ID,
			EventID:         event.ID,
			ExpectedVersion: expectedVersion,
			Status:          model.LearningEventStatusResolvedByUser,
		},
	)
	if errors.Is(err, repository.ErrLearningEventVersionConflict) {
		latest, getErr := s.store.GetByID(ctx, user.ID, event.ID)
		if getErr == nil && latest.Status == model.LearningEventStatusResolvedByUser {
			return latest, s.ensureLearningEventSelfAssessment(ctx, latest)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := s.ensureLearningEventSelfAssessment(ctx, resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

// RestoreLearningEvent 撤销用户斩掉操作并恢复原事件的关注状态。
func (s *LearningEventService) RestoreLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	return s.transitionLearningEvent(
		ctx,
		userID,
		eventID,
		expectedVersion,
		model.LearningEventStatusResolvedByUser,
		model.LearningEventStatusActive,
		false,
	)
}

// DisputeLearningEvent 将用户认为不准确的 AI 派生事件标记为争议状态。
func (s *LearningEventService) DisputeLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	return s.transitionLearningEvent(
		ctx,
		userID,
		eventID,
		expectedVersion,
		model.LearningEventStatusActive,
		model.LearningEventStatusDisputed,
		true,
	)
}

// DeleteLearningEvent 只允许删除纯主线或旁路 AI 派生事件。
func (s *LearningEventService) DeleteLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
) error {
	if !isValidConversationID(eventID) {
		return ErrInvalidLearningEventID
	}
	user, err := s.getActiveLearningEventUser(ctx, userID)
	if err != nil {
		return err
	}
	return s.store.DeleteAIEvent(ctx, user.ID, eventID)
}

func (s *LearningEventService) transitionLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
	fromStatus string,
	toStatus string,
	aiSourceOnly bool,
) (*model.LearningEvent, error) {
	if !isValidConversationID(eventID) {
		return nil, ErrInvalidLearningEventID
	}
	if !isValidLearningEventVersion(expectedVersion) {
		return nil, ErrInvalidLearningEventVersion
	}

	user, err := s.getActiveLearningEventUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	event, err := s.store.GetByID(ctx, user.ID, eventID)
	if err != nil {
		return nil, err
	}
	if event.Status != fromStatus ||
		(aiSourceOnly && !isLearningEventAISource(event.SourceType)) {
		return nil, ErrLearningEventInvalidTransition
	}

	return s.store.TransitionStatus(
		ctx,
		repository.TransitionLearningEventStatusInput{
			UserID:          user.ID,
			EventID:         event.ID,
			ExpectedVersion: expectedVersion,
			Status:          toStatus,
		},
	)
}

func (s *LearningEventService) ensureLearningEventSelfAssessment(
	ctx context.Context,
	event *model.LearningEvent,
) error {
	if event == nil {
		return ErrLearningEventInvalidTransition
	}

	_, _, err := s.store.Create(
		ctx,
		model.LearningEvent{
			UserID:              event.UserID,
			Subject:             event.Subject,
			EducationStage:      event.EducationStage,
			KnowledgePointKey:   event.KnowledgePointKey,
			KnowledgePointLabel: event.KnowledgePointLabel,
			// 自评是同一知识点的补充证据，直接沿用来源事件的规范编号，
			// 不按当时的文本重新解析：目录改名或临时知识点合并后重新解析
			// 可能落到另一个知识点上，把同一知识点的证据拆散。
			KnowledgePointID:  event.KnowledgePointID,
			EventType:         learningEventSelfAssessmentType,
			EvidenceDirection: model.LearningEventEvidenceDirectionPositive,
			EvidenceStrength:  model.LearningEventEvidenceStrengthHigh,
			Confidence:        1,
			Summary:           "用户将该知识点标记为已掌握；关联学习事件：" + event.ID,
			SourceType:        model.LearningEventSourceUserAction,
			SourceID:          event.ID,
			ConversationID:    event.ConversationID,
			SourceAgentRunID:  event.SourceAgentRunID,
			Status:            model.LearningEventStatusActive,
		},
	)
	return err
}

func (s *LearningEventService) getActiveLearningEventUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if s == nil || s.userReader == nil || s.store == nil {
		return nil, ErrAIConversationForbidden
	}
	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent && user.Role != model.UserRoleTeacher {
		return nil, ErrAIConversationForbidden
	}
	return user, nil
}

func normalizeLearningEventListInput(
	input ListLearningEventsInput,
) (repository.LearningEventListFilter, error) {
	limit := input.Limit
	if limit == 0 {
		limit = DefaultLearningEventListLimit
	}
	if limit < 1 || limit > MaxLearningEventListLimit ||
		input.Offset < 0 || input.Offset > math.MaxInt32 {
		return repository.LearningEventListFilter{}, ErrInvalidLearningEventPagination
	}

	subject, err := normalizeLearningEventFilterText(input.Subject, 100)
	if err != nil {
		return repository.LearningEventListFilter{}, ErrInvalidLearningEventFilter
	}
	educationStage, err := normalizeLearningEventFilterText(input.EducationStage, 100)
	if err != nil {
		return repository.LearningEventListFilter{}, ErrInvalidLearningEventFilter
	}
	knowledgePointKey, err := normalizeLearningEventFilterText(input.KnowledgePointKey, 200)
	if err != nil {
		return repository.LearningEventListFilter{}, ErrInvalidLearningEventFilter
	}
	status, err := normalizeLearningEventStatusFilter(input.Status)
	if err != nil {
		return repository.LearningEventListFilter{}, err
	}

	return repository.LearningEventListFilter{
		Subject:           subject,
		EducationStage:    educationStage,
		KnowledgePointKey: knowledgePointKey,
		Status:            status,
		Limit:             limit,
		Offset:            input.Offset,
	}, nil
}

func normalizeLearningEventFilterText(
	value *string,
	maxLength int,
) (*string, error) {
	if value == nil {
		return nil, nil
	}
	if !utf8.ValidString(*value) || strings.IndexByte(*value, 0) >= 0 {
		return nil, ErrInvalidLearningEventFilter
	}
	normalized := strings.TrimSpace(*value)
	if normalized == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(normalized) > maxLength {
		return nil, ErrInvalidLearningEventFilter
	}
	return &normalized, nil
}

func normalizeLearningEventStatusFilter(
	value *string,
) (*string, error) {
	normalized, err := normalizeLearningEventFilterText(value, 50)
	if err != nil || normalized == nil {
		return normalized, err
	}
	switch *normalized {
	case model.LearningEventStatusActive,
		model.LearningEventStatusResolvedByUser,
		model.LearningEventStatusHidden,
		model.LearningEventStatusDisputed,
		model.LearningEventStatusSuperseded:
		return normalized, nil
	default:
		return nil, ErrInvalidLearningEventFilter
	}
}

func isValidLearningEventVersion(version int) bool {
	return version >= 1 && version < math.MaxInt32
}

func isLearningEventAISource(sourceType string) bool {
	return sourceType == model.LearningEventSourceMain ||
		sourceType == model.LearningEventSourceSide
}

package service

import (
	"context"      // 传递旁路流取消信号并创建终态清理上下文。
	"errors"       // 识别 Runtime 错误、状态竞争和客户端取消。
	"fmt"          // 包装旁路清理失败而不泄露第三方正文。
	"strings"      // 聚合旁路回答并拒绝空内容。
	"time"         // 计算旁路运行截止时间和终态时间。
	"unicode/utf8" // 按字符数限制旁路回答总长度。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用并校验 Python Runtime 流。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 旁路回答提交后失效该线程上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 读取旁路超时和清理配置。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 使用旁路运行和用户模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 查询旁路上下文并原子保存终态。
)

const (
	sideRuntimeMainHistoryTurnLimit = 3
	sideRecentContextHistoryLimit   = 5
)

// SideInteractionStreamRepository 定义旁路流式编排所需的最小仓储能力。
type SideInteractionStreamRepository interface {
	GetRuntimeContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.SideInteractionRuntimeContext, error)

	StartSideInteraction(
		ctx context.Context,
		runID string,
		expectedVersion int,
		startedAt time.Time,
	) (*model.AgentRun, error)

	CompleteSideInteraction(
		ctx context.Context,
		input repository.CompleteSideInteractionInput,
	) (*repository.SideInteractionRun, error)

	FailSideInteraction(
		ctx context.Context,
		input repository.FinishSideInteractionInput,
	) (*model.AgentRun, error)

	CancelSideInteraction(
		ctx context.Context,
		input repository.FinishSideInteractionInput,
	) (*model.AgentRun, error)
}

// SideInteractionStreamService 负责旁路运行状态、Runtime 事件和完整回答落库。
type SideInteractionStreamService struct {
	repository SideInteractionStreamRepository

	runtimeClient AgentRunRuntimeClient

	runtimeConfig config.AgentRuntimeConfig

	pinDriftRecorder ConversationPinDriftRecorder

	contextCache cache.ContextCache

	now func() time.Time
}

// NewSideInteractionStreamService 创建旁路流式编排服务。
func NewSideInteractionStreamService(
	repository SideInteractionStreamRepository,
	runtimeClient AgentRunRuntimeClient,
	runtimeConfig config.AgentRuntimeConfig,
	pinDriftRecorder ConversationPinDriftRecorder,
	contextCaches ...cache.ContextCache,
) *SideInteractionStreamService {
	streamService := &SideInteractionStreamService{
		repository:       repository,
		runtimeClient:    runtimeClient,
		runtimeConfig:    runtimeConfig,
		pinDriftRecorder: pinDriftRecorder,
		now:              time.Now,
	}
	if len(contextCaches) > 0 {
		streamService.contextCache = contextCaches[0]
	}
	return streamService
}

// Stream 启动并执行一条当前用户的旁路回答运行。
func (s *SideInteractionStreamService) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(AgentRunStreamEvent) error,
) error {
	if emit == nil {
		return ErrAgentRunStreamEmitterRequired
	}
	if s == nil || s.repository == nil || s.runtimeClient == nil {
		return ErrAgentRuntimeUnavailable
	}
	if !s.runtimeConfig.Enabled {
		return ErrAgentRuntimeUnavailable
	}
	if ctx == nil {
		return ErrAgentRunStreamEmitterRequired
	}

	runtimeContext, err := s.repository.GetRuntimeContext(ctx, userID, requestID)
	if err != nil {
		return err
	}
	if err := validateSideRuntimeContext(runtimeContext, userID, requestID); err != nil {
		return err
	}

	startedAt := s.currentTime()
	if startedAt.Before(runtimeContext.Run.CreatedAt) {
		startedAt = runtimeContext.Run.CreatedAt
	}
	if s.runtimeConfig.PendingStartTTL <= 0 ||
		startedAt.Sub(runtimeContext.Run.CreatedAt) >= s.runtimeConfig.PendingStartTTL {
		return ErrAgentRunExpired
	}

	runtimeRequest, err := buildSideRuntimeRequest(
		runtimeContext,
		&runtimeContext.Run,
		startedAt,
		s.runtimeConfig.SideTotalTimeout,
	)
	if err != nil {
		return err
	}

	if !s.runtimeClient.Available() {
		return ErrAgentRuntimeUnavailable
	}

	started, err := s.repository.StartSideInteraction(
		ctx,
		runtimeContext.Run.ID,
		runtimeContext.Run.Version,
		startedAt,
	)
	if errors.Is(err, repository.ErrAgentRunStateConflict) {
		return ErrAgentRunNotStreamable
	}
	if err != nil {
		return err
	}
	if err := emit(AgentRunStreamEvent{
		Type:      AgentRunStreamEventStarted,
		RunID:     started.ID,
		RequestID: requestID,
	}); err != nil {
		return s.cancelAfterFailure(started, runtimeContext, err)
	}

	totalTimeout := s.runtimeConfig.SideTotalTimeout
	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}
	runtimeCtx, cancelRuntime := context.WithTimeout(ctx, totalTimeout)
	defer cancelRuntime()

	var answer strings.Builder
	var callbackErr error
	var remoteError *agentruntime.RuntimeError

	runtimeErr := s.runtimeClient.Stream(
		runtimeCtx,
		runtimeRequest,
		func(event agentruntime.AgentRuntimeEvent) error {
			switch event.Type {
			case agentruntime.AgentRuntimeEventProgress:
				callbackErr = emit(AgentRunStreamEvent{
					Type: AgentRunStreamEventProgress, RunID: started.ID,
					RequestID: requestID, Stage: event.Stage,
				})
			case agentruntime.AgentRuntimeEventDelta:
				if utf8.RuneCountInString(answer.String())+
					utf8.RuneCountInString(event.Content) > agentruntime.MaxSideAnswerLength {
					callbackErr = agentruntime.ErrRuntimeAnswerTooLarge
				} else {
					answer.WriteString(event.Content)
					callbackErr = emit(AgentRunStreamEvent{
						Type: AgentRunStreamEventDelta, RunID: started.ID,
						RequestID: requestID, Content: event.Content,
					})
				}
			case agentruntime.AgentRuntimeEventNotice:
				callbackErr = recordPinDriftAssessment(
					s.pinDriftRecorder,
					s.runtimeConfig,
					runtimeContext.UserID,
					runtimeContext.Thread.ConversationID,
					requestID,
					event.Code,
					emit,
				)
			case agentruntime.AgentRuntimeEventHeartbeat:
				callbackErr = emit(AgentRunStreamEvent{
					Type: AgentRunStreamEventHeartbeat, RunID: started.ID,
					RequestID: requestID,
				})
			case agentruntime.AgentRuntimeEventError:
				remoteError = &agentruntime.RuntimeError{Code: event.Code, Message: event.Message, Retryable: event.Retryable}
			case agentruntime.AgentRuntimeEventCompleted:
				callbackErr = nil
			default:
				callbackErr = agentruntime.ErrRuntimeInvalidResponse
			}
			if callbackErr != nil {
				return callbackErr
			}
			return nil
		},
	)

	if callbackErr != nil {
		return s.cancelAfterFailure(started, runtimeContext, callbackErr)
	}
	if ctx.Err() != nil {
		return s.cancelAfterFailure(started, runtimeContext, ctx.Err())
	}
	if remoteError != nil {
		return s.failAndEmit(started, runtimeContext, requestID, emit, remoteError)
	}
	if runtimeErr != nil {
		return s.failAndEmit(started, runtimeContext, requestID, emit, runtimeErr)
	}
	if strings.TrimSpace(answer.String()) == "" {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			agentruntime.ErrRuntimeMissingTerminal,
		)
	}

	finishedAt := s.currentTime()
	if finishedAt.Before(startedAt) {
		finishedAt = startedAt
	}
	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()
	if _, err := s.repository.CompleteSideInteraction(
		persistenceCtx,
		repository.CompleteSideInteractionInput{
			RunID: started.ID, ExpectedVersion: started.Version,
			AnswerContent: answer.String(), FinishedAt: finishedAt,
		},
	); err != nil {
		return err
	}
	s.invalidateThreadContext(persistenceCtx, runtimeContext)
	s.cacheNextRecentContext(persistenceCtx, runtimeContext)

	return emit(AgentRunStreamEvent{
		Type:      AgentRunStreamEventCompleted,
		RunID:     started.ID,
		RequestID: requestID,
	})
}

func (s *SideInteractionStreamService) failAndEmit(
	started *model.AgentRun,
	runtimeContext *repository.SideInteractionRuntimeContext,
	requestID string,
	emit func(AgentRunStreamEvent) error,
	runtimeErr error,
) error {
	code, message, retryable := classifyRuntimeError(runtimeErr)
	finishedAt := s.finishTime(started)
	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()
	if _, err := s.repository.FailSideInteraction(
		persistenceCtx,
		repository.FinishSideInteractionInput{
			RunID: started.ID, ExpectedVersion: started.Version,
			FinishedAt: finishedAt, ErrorCode: code, ErrorMessage: message,
		},
	); err != nil {
		return err
	}
	s.invalidateThreadContext(persistenceCtx, runtimeContext)
	return emit(AgentRunStreamEvent{
		Type: AgentRunStreamEventError, RunID: started.ID,
		RequestID: requestID, ErrorCode: code,
		ErrorMessage: message, Retryable: retryable,
	})
}

func (s *SideInteractionStreamService) cancelAfterFailure(
	started *model.AgentRun,
	runtimeContext *repository.SideInteractionRuntimeContext,
	originalErr error,
) error {
	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()
	_, err := s.repository.CancelSideInteraction(
		persistenceCtx,
		repository.FinishSideInteractionInput{
			RunID: started.ID, ExpectedVersion: started.Version,
			FinishedAt: s.finishTime(started),
		},
	)
	if err == nil {
		s.invalidateThreadContext(persistenceCtx, runtimeContext)
	}
	if err != nil && !errors.Is(err, repository.ErrSideInteractionStateConflict) &&
		!errors.Is(err, repository.ErrAgentRunStateConflict) {
		return fmt.Errorf("%w: cancel cleanup failed", originalErr)
	}
	return originalErr
}

func (s *SideInteractionStreamService) invalidateThreadContext(
	ctx context.Context,
	runtimeContext *repository.SideInteractionRuntimeContext,
) {
	if runtimeContext == nil {
		return
	}
	cache.InvalidateSideThreadBestEffort(
		ctx,
		s.contextCache,
		runtimeContext.UserID,
		runtimeContext.Thread.ConversationID,
		runtimeContext.Thread.ID,
	)
}

func (s *SideInteractionStreamService) cacheNextRecentContext(
	ctx context.Context,
	runtimeContext *repository.SideInteractionRuntimeContext,
) {
	if s == nil || s.contextCache == nil || runtimeContext == nil {
		return
	}
	reader, ok := s.repository.(interface {
		GetNextSideRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.SideRecentContextSnapshot, error)
	})
	if !ok {
		return
	}
	snapshot, err := reader.GetNextSideRecentContextSnapshot(
		ctx,
		runtimeContext.UserID,
		runtimeContext.Thread.ID,
		sideRecentContextHistoryLimit,
	)
	if err != nil || snapshot == nil || snapshot.HasActiveRun ||
		snapshot.DataVersion < 1 || snapshot.Boundary < 1 {
		return
	}
	cache.SetBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheKey{
			Scope: cache.ContextCacheScope{
				Kind:           cache.ContextCacheKindSideRecent,
				UserID:         runtimeContext.UserID,
				ConversationID: runtimeContext.Thread.ConversationID,
				SideThreadID:   runtimeContext.Thread.ID,
			},
			DataVersion: snapshot.DataVersion,
			Boundary:    snapshot.Boundary,
			Limit:       sideRecentContextHistoryLimit,
		},
		snapshot.Value,
	)
	if snapshot.MainDataVersion < 1 || snapshot.MainBoundary < 1 {
		return
	}
	cache.SetBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheKey{
			Scope: cache.ContextCacheScope{
				Kind:           cache.ContextCacheKindMainRecent,
				UserID:         runtimeContext.UserID,
				ConversationID: snapshot.ConversationID,
			},
			DataVersion: snapshot.MainDataVersion,
			Boundary:    snapshot.MainBoundary,
			Limit:       sideRuntimeMainHistoryTurnLimit,
		},
		snapshot.MainValue,
	)
}

func (s *SideInteractionStreamService) currentTime() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}
	return s.now()
}

func (s *SideInteractionStreamService) newPersistenceContext() (context.Context, context.CancelFunc) {
	timeout := s.runtimeConfig.CleanupTimeout
	if timeout <= 0 {
		timeout = time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (s *SideInteractionStreamService) finishTime(started *model.AgentRun) time.Time {
	now := s.currentTime()
	if started != nil && started.StartedAt != nil && now.Before(*started.StartedAt) {
		return *started.StartedAt
	}
	if started != nil && now.Before(started.CreatedAt) {
		return started.CreatedAt
	}
	return now
}

func validateSideRuntimeContext(
	runtimeContext *repository.SideInteractionRuntimeContext,
	userID string,
	requestID string,
) error {
	if runtimeContext == nil {
		return ErrAgentRunRuntimeContextInvalid
	}
	run := runtimeContext.Run
	if runtimeContext.UserID != userID ||
		run.RequestID != requestID ||
		run.Mode != model.AgentRunModeSide ||
		run.Status != model.AgentRunStatusPending ||
		run.SideInteractionID == nil || *run.SideInteractionID != runtimeContext.Interaction.ID ||
		runtimeContext.Interaction.SideThreadID != runtimeContext.Thread.ID ||
		runtimeContext.Interaction.AnswerContent != "" ||
		runtimeContext.AnchorMessage.Role != model.MessageRoleAssistant ||
		runtimeContext.AnchorMessage.Status != model.MessageStatusCompleted ||
		runtimeContext.Thread.DeletedAt != nil ||
		runtimeContext.Thread.ClosedAt != nil {
		return ErrAgentRunNotStreamable
	}
	if runtimeContext.UserStatus != model.UserStatusActive {
		return ErrUserDisabled
	}
	if runtimeContext.UserRole != model.UserRoleStudent && runtimeContext.UserRole != model.UserRoleTeacher {
		return ErrAIConversationForbidden
	}
	if runtimeContext.ConversationSubject == nil || runtimeContext.ConversationEducationStage == nil ||
		!isRuntimeSubject(*runtimeContext.ConversationSubject) || !isRuntimeEducationStage(*runtimeContext.ConversationEducationStage) {
		return ErrAgentRunRuntimeContextInvalid
	}
	if strings.TrimSpace(runtimeContext.Interaction.QuestionContent) == "" {
		return ErrAgentRunNotStreamable
	}
	return nil
}

func buildSideRuntimeRequest(
	runtimeContext *repository.SideInteractionRuntimeContext,
	started *model.AgentRun,
	startedAt time.Time,
	totalTimeout time.Duration,
) (agentruntime.AgentRuntimeRequest, error) {
	if runtimeContext == nil || started == nil || runtimeContext.ConversationSubject == nil ||
		runtimeContext.ConversationEducationStage == nil {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}
	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}
	anchorID := runtimeContext.AnchorMessage.ID
	threadID := runtimeContext.Thread.ID
	request := agentruntime.AgentRuntimeRequest{
		ContractVersion: agentruntime.ContractVersion,
		RequestID:       started.RequestID,
		RunID:           started.ID,
		Mode:            agentruntime.AgentRunModeSide,
		MemorySearchMode: agentruntime.AgentMemorySearchMode(
			started.MemorySearchMode,
		),
		User:            agentruntime.AgentRuntimeUser{ID: runtimeContext.UserID, Role: agentruntime.AgentUserRole(runtimeContext.UserRole)},
		Conversation:    agentruntime.AgentRuntimeConversation{ID: started.ConversationID, Subject: agentruntime.AgentSubject(*runtimeContext.ConversationSubject), EducationStage: agentruntime.AgentEducationStage(*runtimeContext.ConversationEducationStage)},
		Message:         agentruntime.AgentRuntimeMessage{ID: runtimeContext.Interaction.ID, SequenceNumber: runtimeContext.Interaction.TurnNumber, Content: runtimeContext.Interaction.QuestionContent},
		ContextPolicy:   agentruntime.AgentRuntimeContextPolicy{BeforeSequence: runtimeContext.AnchorMessage.SequenceNumber, HistoryTurnLimit: sideRuntimeMainHistoryTurnLimit, MemoryEnabled: false},
		AnchorMessageID: &anchorID,
		SideThreadID:    &threadID,
		Locale:          agentruntime.AgentLocaleChinese,
		DeadlineAt:      startedAt.Add(totalTimeout),
	}
	if err := request.Validate(); err != nil {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}
	return request, nil
}

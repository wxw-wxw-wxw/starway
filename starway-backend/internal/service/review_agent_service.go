package service

import (
	"context"      // 传递复习运行取消信号，并为落库创建独立上下文。
	"errors"       // 识别 Runtime 错误、状态竞争和客户端断开。
	"fmt"          // 包装持久化失败而不泄露数据库细节。
	"strings"      // 聚合缓冲的公开文本并拒绝空内容。
	"time"         // 计算复习运行截止时间、过期判断和终态时间。
	"unicode/utf8" // 按字符数校验公开文本和复习结果上限。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用并校验 Python Runtime 流。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 读取复习总超时与清理配置。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 使用复习会话、题目和运行状态。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 读取复习上下文并原子落库结果。
)

// 对外 next_action 取值。
//
// 复习的下一步动作由 Go 决定，客户端只照做：出题完成等待作答、评价完成要么
// 继续下一题、要么整场结束、要么转学生自评。取值与冻结文档第 18 节一致，
// 学生自评是文档给出的两条分支之外唯一可能的去向。
const (
	ReviewNextActionAnswer = "answer"

	ReviewNextActionStreamNextQuestion = "stream_next_question"

	ReviewNextActionSelfAssessment = "self_assessment"

	ReviewNextActionCompleted = "completed"
)

// 复习编排自己的安全错误码与提示。
//
// review_output_invalid 与 review_timeout 沿用冻结文档第 23 节和 Python 侧
// 已有的取值，同一个失败在两侧看到同一个码；其余三个是 Go 这一层独有的：
// 结构合法但内容不一致、持久化失败、运行时不可用。
const (
	reviewAgentErrorUnavailable = "review_model_unavailable"

	reviewAgentErrorTimeout = "review_timeout"

	reviewAgentErrorProtocol = "runtime_protocol_error"

	reviewAgentErrorOutputInvalid = "review_output_invalid"

	reviewAgentErrorPersistence = "review_persistence_failed"

	reviewAgentErrorInterrupted = "review_interrupted"

	reviewAgentMessageUnavailable = "复习模型暂时不可用，请稍后重试"

	reviewAgentMessageTimeout = "复习模型响应超时，可以重新发起本次复习"

	reviewAgentMessageProtocol = "AI 服务返回了无效响应，请重试"

	reviewAgentMessageOutputInvalid = "复习模型返回的内容不符合要求，请重新发起本次复习"

	reviewAgentMessagePersistence = "复习结果保存失败，请重试"

	reviewAgentMessageInterrupted = "复习已中断，可以重新发起本次复习"
)

// errReviewPersistFailed 标记一次复习结果落库失败。
//
// 它只用于分类：真正的数据库错误被一起包装进来，既能按持久化失败给出
// 安全提示，又保留 errors.Is 对业务错误的判断（例如模型结构不合法）。
var errReviewPersistFailed = errors.New("review persist failed")

// ReviewAgentStreamEventType 表示复习流式编排交给上层的领域事件类型。
type ReviewAgentStreamEventType string

const (
	ReviewAgentStreamEventStarted ReviewAgentStreamEventType = "started"

	ReviewAgentStreamEventProgress ReviewAgentStreamEventType = "progress"

	ReviewAgentStreamEventDelta ReviewAgentStreamEventType = "delta"

	ReviewAgentStreamEventCompleted ReviewAgentStreamEventType = "completed"

	ReviewAgentStreamEventError ReviewAgentStreamEventType = "error"

	ReviewAgentStreamEventHeartbeat ReviewAgentStreamEventType = "heartbeat"
)

// ReviewAgentStreamEvent 是一次复习运行对外可见的全部字段。
//
// 它就是复习链路对外白名单：标准答案、评分规则和模型内部理由都不在这个
// 结构里，因此上层无论怎么序列化都不可能把隐藏内容写进 SSE（服务器发送
// 事件）载荷。公开文本只在 delta 与 completed 的 Content 里出现，而且是在
// 数据库事务提交之后才交给上层。
type ReviewAgentStreamEvent struct {
	Type ReviewAgentStreamEventType

	RunID string

	RequestID string

	Stage agentruntime.AgentProgressStage

	// Content 是公开题面或公开反馈，隐藏内容不进入这里。
	Content string

	ErrorCode string

	ErrorMessage string

	Retryable bool

	// ItemOrdinal 与 ItemDifficulty 是本次运行对应的题号和难度。
	ItemOrdinal int

	ItemDifficulty string

	// Result 是这道题的评价结论：passed/partial/failed。
	Result string

	// SessionResult 是整场复习的结论，只有结算时才非空。
	SessionResult string

	// SessionStatus 是结算后复习会话的状态，客户端据此判断能否重试或取消。
	SessionStatus string

	// NextAction 是 Go 决定的下一步动作，NextRequestID 只在需要继续下一题时
	// 非空，NextReviewAt 只在整场结算时非空。
	NextAction string

	NextRequestID string

	NextReviewAt *time.Time
}

// ReviewAgentSessionStore 定义复习编排需要的复习生命周期能力。
//
// 这些方法就是 ReviewSessionService 的公开用例：编排层只负责调用 Runtime、
// 缓冲公开文本和决定对外动作，状态转移与自适应 1～3 题规则仍然只有一份实现，
// 不在这里复制第二套。
type ReviewAgentSessionStore interface {
	GetReviewRunContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.ReviewRunContext, error)

	StartReviewRun(
		ctx context.Context,
		userID string,
		runID string,
	) (*repository.ReviewSessionState, error)

	SaveReviewQuestion(
		ctx context.Context,
		userID string,
		runID string,
		suggestion ReviewQuestionSuggestion,
	) (*repository.ReviewSessionState, error)

	SaveReviewEvaluation(
		ctx context.Context,
		userID string,
		runID string,
		suggestion ReviewEvaluationSuggestion,
	) (*repository.ReviewSessionState, error)

	FailReviewRun(
		ctx context.Context,
		userID string,
		runID string,
		errorCode string,
		errorMessage string,
		retryable bool,
	) (*repository.ReviewSessionState, error)
}

// ReviewPlanScheduleReader 读取复习计划，用于完成事件里的下次复习时间。
//
// 它是可选依赖：计划已经由结算事务推进，读不到时只是少一个展示字段，
// 不改变复习结果，也不把一次成功结算变成失败。
type ReviewPlanScheduleReader interface {
	GetByID(
		ctx context.Context,
		userID string,
		planID string,
	) (*model.ReviewPlan, error)
}

// ReviewAgentStreamService 负责复习运行的状态编排、公开文本缓冲和结果落库。
//
// 复习与主线最大的差别是"先落库、后公开"：模型返回的公开文本先在内存里
// 缓冲，结构化输出经 Go 校验并与缓冲文本比对一致后写入数据库事务，事务
// 成功才把缓冲内容发给浏览器。这样不会出现"学生看到题目但数据库里没有"
// 的半成功状态，也不会把标准答案和评分规则交给通用 SSE 载荷。
type ReviewAgentStreamService struct {
	sessions ReviewAgentSessionStore

	runtimeClient AgentRunRuntimeClient

	runtimeConfig config.AgentRuntimeConfig

	planReader ReviewPlanScheduleReader

	now func() time.Time
}

// NewReviewAgentStreamService 创建复习流式编排服务。
func NewReviewAgentStreamService(
	sessions ReviewAgentSessionStore,
	runtimeClient AgentRunRuntimeClient,
	runtimeConfig config.AgentRuntimeConfig,
	planReader ReviewPlanScheduleReader,
) *ReviewAgentStreamService {
	return &ReviewAgentStreamService{
		sessions:      sessions,
		runtimeClient: runtimeClient,
		runtimeConfig: runtimeConfig,
		planReader:    planReader,
		now:           time.Now,
	}
}

// Stream 领取并执行一条当前用户的复习运行。
func (s *ReviewAgentStreamService) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(ReviewAgentStreamEvent) error,
) error {
	if emit == nil {
		return ErrAgentRunStreamEmitterRequired
	}

	if s == nil || s.sessions == nil || s.runtimeClient == nil {
		return ErrAgentRuntimeUnavailable
	}

	if !s.runtimeConfig.Enabled {
		return ErrAgentRuntimeUnavailable
	}

	if ctx == nil {
		return ErrAgentRunStreamEmitterRequired
	}

	requestID, err := normalizeAgentRequestID(requestID)
	if err != nil {
		return err
	}

	runContext, err := s.sessions.GetReviewRunContext(
		ctx,
		userID,
		requestID,
	)
	if err != nil {
		return err
	}

	if err := validateReviewRuntimeContext(
		runContext,
		userID,
		requestID,
	); err != nil {
		return err
	}

	startedAt := s.currentTime()
	if startedAt.Before(runContext.Run.CreatedAt) {
		startedAt = runContext.Run.CreatedAt
	}

	if s.runtimeConfig.PendingStartTTL <= 0 ||
		startedAt.Sub(runContext.Run.CreatedAt) >=
			s.runtimeConfig.PendingStartTTL {
		return ErrAgentRunExpired
	}

	totalTimeout := s.reviewTotalTimeout(runContext.Run.Mode)
	runtimeRequest, err := buildReviewRuntimeRequest(
		runContext,
		startedAt,
		totalTimeout,
	)
	if err != nil {
		return err
	}

	if !s.runtimeClient.Available() {
		return ErrAgentRuntimeUnavailable
	}

	// 领取运行与首次 emit 都要在写出响应头之前完成，普通 HTTP 错误仍然可返回。
	// 领取返回的状态只是确认领取成功：对外状态一律取落库事务提交后的那一份。
	_, err = s.sessions.StartReviewRun(
		ctx,
		userID,
		runContext.Run.ID,
	)
	if errors.Is(err, repository.ErrReviewSessionRunConflict) ||
		errors.Is(err, repository.ErrReviewSessionInvalidState) {
		return ErrAgentRunNotStreamable
	}
	if err != nil {
		return err
	}

	runID := runContext.Run.ID

	if err := emit(ReviewAgentStreamEvent{
		Type:      ReviewAgentStreamEventStarted,
		RunID:     runID,
		RequestID: requestID,
	}); err != nil {
		return s.abandonReviewRun(runContext, err)
	}

	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}
	runtimeCtx, cancelRuntime := context.WithTimeout(ctx, totalTimeout)
	defer cancelRuntime()

	var (
		publicChunks    []string
		callbackErr     error
		remoteError     *agentruntime.RuntimeError
		completedOutput *agentruntime.AgentRuntimeEventOutput
	)

	runtimeErr := s.runtimeClient.Stream(
		runtimeCtx,
		runtimeRequest,
		func(event agentruntime.AgentRuntimeEvent) error {
			switch event.Type {
			case agentruntime.AgentRuntimeEventProgress:
				callbackErr = emit(ReviewAgentStreamEvent{
					Type:      ReviewAgentStreamEventProgress,
					RunID:     runID,
					RequestID: requestID,
					Stage:     event.Stage,
				})

			case agentruntime.AgentRuntimeEventDelta:
				// 公开文本先缓冲：事务提交前一个字符都不发给客户端。
				publicChunks = append(publicChunks, event.Content)
				callbackErr = nil

			case agentruntime.AgentRuntimeEventNotice:
				// 复习运行不产生 Pin 漂移提醒，收到即视为协议不一致。
				callbackErr = agentruntime.ErrRuntimeInvalidResponse

			case agentruntime.AgentRuntimeEventHeartbeat:
				callbackErr = emit(ReviewAgentStreamEvent{
					Type:      ReviewAgentStreamEventHeartbeat,
					RunID:     runID,
					RequestID: requestID,
				})

			case agentruntime.AgentRuntimeEventCompleted:
				if event.Output == nil {
					callbackErr = agentruntime.ErrRuntimeInvalidResponse
					break
				}
				completedOutput = event.Output
				callbackErr = nil

			case agentruntime.AgentRuntimeEventError:
				remoteError = &agentruntime.RuntimeError{
					Code:      event.Code,
					Message:   event.Message,
					Retryable: event.Retryable,
				}
				callbackErr = nil

			default:
				callbackErr = agentruntime.ErrRuntimeInvalidResponse
			}

			return callbackErr
		},
	)

	if callbackErr != nil {
		return s.abandonReviewRun(runContext, callbackErr)
	}

	if ctx.Err() != nil {
		return s.abandonReviewRun(runContext, ctx.Err())
	}

	if remoteError != nil {
		return s.failReviewRunAndEmit(
			runContext,
			requestID,
			emit,
			remoteError,
		)
	}

	if runtimeErr != nil {
		return s.failReviewRunAndEmit(
			runContext,
			requestID,
			emit,
			runtimeErr,
		)
	}

	if completedOutput == nil {
		return s.failReviewRunAndEmit(
			runContext,
			requestID,
			emit,
			agentruntime.ErrRuntimeMissingTerminal,
		)
	}

	publicText := strings.Join(publicChunks, "")

	if err := validateReviewPublicText(
		runContext.Run.Mode,
		completedOutput,
		publicText,
	); err != nil {
		return s.failReviewRunAndEmit(
			runContext,
			requestID,
			emit,
			err,
		)
	}

	// 落库用独立上下文：客户端断开不应该让一次已经算出的结果丢失，
	// 而事务失败时下面的公开文本一律丢弃。
	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()

	state, err := s.persistReviewResult(
		persistenceCtx,
		runContext,
		completedOutput,
	)
	if err != nil {
		// 事务失败时缓冲的公开文本一律丢弃：学生看不到没有落库的题目。
		return s.failReviewRunAndEmit(
			runContext,
			requestID,
			emit,
			fmt.Errorf("%w: %w", errReviewPersistFailed, err),
		)
	}

	// 事务已经提交，此时才把缓冲的公开文本交给客户端。
	for _, chunk := range publicChunks {
		if err := emit(ReviewAgentStreamEvent{
			Type:      ReviewAgentStreamEventDelta,
			RunID:     runID,
			RequestID: requestID,
			Content:   chunk,
		}); err != nil {
			return err
		}
	}

	return emit(s.reviewCompletedEvent(
		persistenceCtx,
		runContext,
		state,
		requestID,
		publicText,
	))
}

// persistReviewResult 按模式把校验后的结构化输出写进复习事务。
func (s *ReviewAgentStreamService) persistReviewResult(
	ctx context.Context,
	runContext *repository.ReviewRunContext,
	output *agentruntime.AgentRuntimeEventOutput,
) (*repository.ReviewSessionState, error) {
	switch runContext.Run.Mode {
	case model.AgentRunModeReviewGenerate:
		if output.Kind != agentruntime.AgentRuntimeEventOutputReviewGeneration ||
			output.Generation == nil {
			return nil, agentruntime.ErrRuntimeInvalidResponse
		}

		return s.sessions.SaveReviewQuestion(
			ctx,
			runContext.UserID,
			runContext.Run.ID,
			ReviewQuestionSuggestion{
				Question:       output.Generation.Question,
				StandardAnswer: output.Generation.StandardAnswer,
				GradingRules:   output.Generation.GradingRules,
				Difficulty:     string(output.Generation.Difficulty),
			},
		)

	case model.AgentRunModeReviewEvaluate:
		if output.Kind != agentruntime.AgentRuntimeEventOutputReviewEvaluation ||
			output.Evaluation == nil {
			return nil, agentruntime.ErrRuntimeInvalidResponse
		}

		return s.sessions.SaveReviewEvaluation(
			ctx,
			runContext.UserID,
			runContext.Run.ID,
			ReviewEvaluationSuggestion{
				Result:     string(output.Evaluation.Result),
				Confidence: output.Evaluation.Confidence,
				Feedback:   output.Evaluation.Feedback,
				Reason:     output.Evaluation.Reason,
			},
		)
	}

	return nil, ErrAgentRunRuntimeContextInvalid
}

// reviewCompletedEvent 组装复习完成事件的白名单字段。
func (s *ReviewAgentStreamService) reviewCompletedEvent(
	ctx context.Context,
	runContext *repository.ReviewRunContext,
	state *repository.ReviewSessionState,
	requestID string,
	publicText string,
) ReviewAgentStreamEvent {
	event := ReviewAgentStreamEvent{
		Type:        ReviewAgentStreamEventCompleted,
		RunID:       runContext.Run.ID,
		RequestID:   requestID,
		Content:     publicText,
		ItemOrdinal: runContext.Item.Ordinal,
	}
	if state == nil {
		return event
	}

	event.SessionStatus = state.Session.Status
	if state.Session.Result != nil {
		event.SessionResult = *state.Session.Result
	}

	if runContext.Run.Mode == model.AgentRunModeReviewGenerate {
		if item := state.CurrentItem; item != nil {
			event.ItemOrdinal = item.Ordinal
			event.ItemDifficulty = item.Difficulty
		} else {
			event.ItemDifficulty = runContext.Item.Difficulty
		}
		event.NextAction = ReviewNextActionAnswer

		return event
	}

	event.ItemDifficulty = runContext.Item.Difficulty
	if item := reviewItemByID(state.Items, runContext.Item.ID); item != nil &&
		item.EvaluationResult != nil {
		event.Result = *item.EvaluationResult
	}

	switch {
	case event.SessionStatus == model.ReviewSessionStatusCompleted:
		event.NextAction = ReviewNextActionCompleted
		event.NextReviewAt = s.nextReviewAt(
			ctx,
			runContext.UserID,
			runContext.Session.ReviewPlanID,
		)

	case state.ActiveRun != nil:
		event.NextAction = ReviewNextActionStreamNextQuestion
		event.NextRequestID = state.ActiveRun.RequestID

	case event.SessionStatus == model.ReviewSessionStatusAwaitingSelfAssessment:
		event.NextAction = ReviewNextActionSelfAssessment
	}

	return event
}

// nextReviewAt 读取计划推进后的下次复习时间。
//
// 读不到只少一个展示字段：结算事务已经提交，复习结果与阶段推进都不受影响。
func (s *ReviewAgentStreamService) nextReviewAt(
	ctx context.Context,
	userID string,
	planID string,
) *time.Time {
	if s.planReader == nil || strings.TrimSpace(planID) == "" {
		return nil
	}

	plan, err := s.planReader.GetByID(ctx, userID, planID)
	if err != nil || plan == nil {
		return nil
	}

	value := plan.NextReviewAt.UTC()

	return &value
}

// abandonReviewRun 在领取运行之后的中断路径上收尾：标记可重试失败且不再 emit。
//
// 客户端断开、事件回调失败和本地取消都走这里：丢掉的半道题不会被保存，
// 会话进入 retryable_failed，学生可以显式重试或取消。
func (s *ReviewAgentStreamService) abandonReviewRun(
	runContext *repository.ReviewRunContext,
	originalErr error,
) error {
	_, err := s.failReviewRun(
		runContext,
		reviewAgentErrorInterrupted,
		reviewAgentMessageInterrupted,
		true,
	)
	if err != nil &&
		!errors.Is(err, repository.ErrReviewSessionRunConflict) &&
		!errors.Is(err, repository.ErrReviewSessionInvalidState) {
		return fmt.Errorf("%w: review run cleanup failed", originalErr)
	}

	return originalErr
}

// failReviewRunAndEmit 把运行标记为失败并发出安全错误事件。
func (s *ReviewAgentStreamService) failReviewRunAndEmit(
	runContext *repository.ReviewRunContext,
	requestID string,
	emit func(ReviewAgentStreamEvent) error,
	failure error,
) error {
	code, message, retryable := classifyReviewRuntimeError(failure)

	state, err := s.failReviewRun(
		runContext,
		code,
		message,
		retryable,
	)
	if err != nil {
		return err
	}

	event := ReviewAgentStreamEvent{
		Type:         ReviewAgentStreamEventError,
		RunID:        runContext.Run.ID,
		RequestID:    requestID,
		ErrorCode:    code,
		ErrorMessage: message,
		Retryable:    retryable,
	}
	if state != nil {
		event.SessionStatus = state.Session.Status
	}

	return emit(event)
}

// failReviewRun 用独立上下文标记失败，客户端断开也能收尾。
func (s *ReviewAgentStreamService) failReviewRun(
	runContext *repository.ReviewRunContext,
	code string,
	message string,
	retryable bool,
) (*repository.ReviewSessionState, error) {
	if runContext == nil || s == nil || s.sessions == nil {
		return nil, ErrAgentRuntimeUnavailable
	}

	ctx, cancel := s.newPersistenceContext()
	defer cancel()

	return s.sessions.FailReviewRun(
		ctx,
		runContext.UserID,
		runContext.Run.ID,
		code,
		message,
		retryable,
	)
}

// reviewItemByID 在结算结果里找回这道题，用于取出公开的评价结论。
func reviewItemByID(
	items []model.ReviewItem,
	itemID string,
) *model.ReviewItem {
	for index := range items {
		if items[index].ID == itemID {
			return &items[index]
		}
	}

	return nil
}

// validateReviewPublicText 校验结构化输出与缓冲文本一致、公开且不超限。
//
// 三个检查对应三种不同的失败：模式与结构不符是内部协议被破坏；delta 累积
// 出来的公开文本与结构化输出里的公开文本不一致说明两侧理解不同，同样按协议
// 错误处理；公开文本为空或超过冻结文档第 22 节的上限是模型输出问题，按
// review_output_invalid 允许学生主动重试。
func validateReviewPublicText(
	mode string,
	output *agentruntime.AgentRuntimeEventOutput,
	publicText string,
) error {
	if output == nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	expected := ""
	limit := 0

	switch mode {
	case model.AgentRunModeReviewGenerate:
		if output.Kind != agentruntime.AgentRuntimeEventOutputReviewGeneration ||
			output.Generation == nil {
			return agentruntime.ErrRuntimeInvalidResponse
		}
		expected = output.Generation.Question
		limit = model.ReviewItemMaxQuestionLength

	case model.AgentRunModeReviewEvaluate:
		if output.Kind != agentruntime.AgentRuntimeEventOutputReviewEvaluation ||
			output.Evaluation == nil {
			return agentruntime.ErrRuntimeInvalidResponse
		}
		expected = output.Evaluation.Feedback
		limit = model.ReviewItemMaxFeedbackLength

	default:
		return ErrAgentRunRuntimeContextInvalid
	}

	if publicText != expected {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	if !utf8.ValidString(publicText) ||
		strings.TrimSpace(publicText) == "" ||
		utf8.RuneCountInString(publicText) > limit {
		return ErrInvalidReviewSuggestion
	}

	return nil
}

// validateReviewRuntimeContext 校验复习运行可以被当前用户启动。
func validateReviewRuntimeContext(
	runContext *repository.ReviewRunContext,
	userID string,
	requestID string,
) error {
	if runContext == nil {
		return ErrAgentRunRuntimeContextInvalid
	}

	run := runContext.Run
	if runContext.UserID != userID ||
		run.RequestID != requestID ||
		run.Status != model.AgentRunStatusPending ||
		!model.AgentRunModeIsReview(run.Mode) ||
		run.ReviewSessionID == nil ||
		run.ReviewItemID == nil ||
		*run.ReviewSessionID != runContext.Session.ID ||
		*run.ReviewItemID != runContext.Item.ID ||
		run.ConversationID != runContext.Session.ConversationID {
		return ErrAgentRunNotStreamable
	}

	if runContext.UserStatus != model.UserStatusActive {
		return ErrUserDisabled
	}

	// 复习只属于学生本人：教师和其他角色一律按不可见处理。
	if runContext.UserRole != model.UserRoleStudent {
		return ErrAIConversationForbidden
	}

	if runContext.ConversationSubject == nil ||
		runContext.ConversationEducationStage == nil ||
		!isRuntimeSubject(*runContext.ConversationSubject) ||
		!isRuntimeEducationStage(*runContext.ConversationEducationStage) {
		return ErrAgentRunRuntimeContextInvalid
	}

	// 模式与题目状态必须匹配：出题只接受还没出题的题，评价只接受已经正式
	// 作答的题；难度必须已经由 Go 决定，模型只负责回显。
	switch run.Mode {
	case model.AgentRunModeReviewGenerate:
		if runContext.Item.Status !=
			model.ReviewItemStatusPendingGeneration {
			return ErrAgentRunNotStreamable
		}

	case model.AgentRunModeReviewEvaluate:
		if runContext.Item.Status !=
			model.ReviewItemStatusPendingEvaluation {
			return ErrAgentRunNotStreamable
		}
	}

	if !isValidReviewDifficulty(runContext.Item.Difficulty) {
		return ErrAgentRunRuntimeContextInvalid
	}

	return nil
}

// buildReviewRuntimeRequest 构造只带编号的复习运行请求。
//
// 题目正文、学生答案和评分规则都不进入请求：Python 按复习会话和题目编号
// 从只读数据库加载权威内容，Go 这里伪造不出题目。
func buildReviewRuntimeRequest(
	runContext *repository.ReviewRunContext,
	startedAt time.Time,
	totalTimeout time.Duration,
) (agentruntime.AgentRuntimeRequest, error) {
	if runContext == nil ||
		runContext.ConversationSubject == nil ||
		runContext.ConversationEducationStage == nil ||
		runContext.Run.ReviewSessionID == nil ||
		runContext.Run.ReviewItemID == nil {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}

	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}

	sessionID := *runContext.Run.ReviewSessionID
	itemID := *runContext.Run.ReviewItemID

	request := agentruntime.AgentRuntimeRequest{
		ContractVersion: agentruntime.ContractVersion,
		RequestID:       runContext.Run.RequestID,
		RunID:           runContext.Run.ID,
		Mode:            agentruntime.AgentRunMode(runContext.Run.Mode),
		User: agentruntime.AgentRuntimeUser{
			ID:   runContext.UserID,
			Role: agentruntime.AgentUserRole(runContext.UserRole),
		},
		Conversation: agentruntime.AgentRuntimeConversation{
			ID:             runContext.Run.ConversationID,
			Subject:        agentruntime.AgentSubject(*runContext.ConversationSubject),
			EducationStage: agentruntime.AgentEducationStage(*runContext.ConversationEducationStage),
		},
		ReviewSessionID: &sessionID,
		ReviewItemID:    &itemID,
		Locale:          agentruntime.AgentLocaleChinese,
		DeadlineAt:      startedAt.Add(totalTimeout),
	}

	if err := request.Validate(); err != nil {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}

	return request, nil
}

// reviewTotalTimeout 返回这次复习模式的总超时。
func (s *ReviewAgentStreamService) reviewTotalTimeout(
	mode string,
) time.Duration {
	if mode == model.AgentRunModeReviewEvaluate {
		return s.runtimeConfig.ReviewEvaluationTimeout
	}

	return s.runtimeConfig.ReviewGenerationTimeout
}

// classifyReviewRuntimeError 把复习失败映射成安全错误码、提示和可重试标记。
func classifyReviewRuntimeError(
	failure error,
) (string, string, bool) {
	var remoteError *agentruntime.RuntimeError
	if errors.As(failure, &remoteError) {
		return remoteError.Code, remoteError.Message, remoteError.Retryable
	}

	switch {
	case errors.Is(failure, context.DeadlineExceeded),
		errors.Is(failure, agentruntime.ErrRuntimeNoEventTimeout):
		return reviewAgentErrorTimeout,
			reviewAgentMessageTimeout,
			true

	case errors.Is(failure, ErrInvalidReviewSuggestion):
		return reviewAgentErrorOutputInvalid,
			reviewAgentMessageOutputInvalid,
			true

	case errors.Is(failure, agentruntime.ErrRuntimeAnswerTooLarge):
		return reviewAgentErrorOutputInvalid,
			reviewAgentMessageOutputInvalid,
			true

	case errors.Is(failure, agentruntime.ErrRuntimeInvalidResponse),
		errors.Is(failure, agentruntime.ErrRuntimeEventTooLarge),
		errors.Is(failure, agentruntime.ErrRuntimeMissingTerminal),
		errors.Is(failure, agentruntime.ErrRuntimeEventOrder):
		return reviewAgentErrorProtocol,
			reviewAgentMessageProtocol,
			true

	case errors.Is(failure, ErrAgentRunRuntimeContextInvalid):
		return reviewAgentErrorProtocol,
			reviewAgentMessageProtocol,
			true

	case errors.Is(failure, errReviewPersistFailed):
		return reviewAgentErrorPersistence,
			reviewAgentMessagePersistence,
			true

	default:
		// 连接失败和供应商不可用落到这里：都是可重试的安全错误，具体原因
		// 只留在服务端日志里。
		return reviewAgentErrorUnavailable,
			reviewAgentMessageUnavailable,
			true
	}
}

// currentTime 返回可注入时钟读数。
func (s *ReviewAgentStreamService) currentTime() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}

	return s.now()
}

// newPersistenceContext 为落库和失败收尾提供不受客户端断开影响的短上下文。
func (s *ReviewAgentStreamService) newPersistenceContext() (
	context.Context,
	context.CancelFunc,
) {
	timeout := s.runtimeConfig.CleanupTimeout
	if timeout <= 0 {
		timeout = time.Second
	}

	return context.WithTimeout(context.Background(), timeout)
}

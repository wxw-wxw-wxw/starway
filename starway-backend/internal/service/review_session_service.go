package service

import (
	"context"       // 传递复习生命周期操作的取消信号和超时。
	"encoding/json" // 校验模型给出的评分规则是 JSON 对象。
	"errors"        // 定义复习生命周期的输入与建议错误。
	"strconv"       // 拼装下一题出题运行的幂等编号。
	"strings"       // 清理作答文本与判断自评取值。
	"time"          // 用可注入时钟生成服务端时间。
	"unicode/utf8"  // 按字符而不是字节校验冻结文档限定的长度。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用复习题目、结论与周期常量。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 用 AI 用户桶和平台总桶判定新工作准入。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用复习聚合事务仓储并复用稳定错误。
)

const (
	// ReviewSessionConfidenceThreshold 是"模型结论足够确定"的最低置信度。
	//
	// 冻结文档第 16 节要求高置信度的通过或失败才能结束、低置信度继续出题或转入
	// 学生自评，但没有给出数值。第一版取 0.6：与项目已有的检索置信度阈值 0.7
	// 同量级但略宽，因为评价面对的是学生手写的解答过程，模型更容易出现边界判断，
	// 把门槛抬得比检索还高只会让整场复习频繁转成自评。
	ReviewSessionConfidenceThreshold = 0.6

	// reviewSessionNextItemRequestIDPrefix 是下一题出题运行幂等编号的前缀。
	reviewSessionNextItemRequestIDPrefix = "review_generate_"

	// reviewSessionListDefaultLimit 是历史复习列表未指定 limit 时的每页条数。
	//
	// 取 20：一场复习通常 1～3 题、每天最多一场，20 条足够覆盖一个多月的复习
	// 记录，同时不至于让详情页的首屏一次拉回整年的历史。
	reviewSessionListDefaultLimit = 20
)

var (
	// ErrReviewSessionAdmissionRequired 表示创建服务时缺少 AI 准入组件。
	ErrReviewSessionAdmissionRequired = errors.New("review session admission is required")

	// ErrInvalidReviewSessionID 表示复习会话编号格式无效。
	ErrInvalidReviewSessionID = errors.New("invalid review session ID")

	// ErrInvalidReviewRunID 表示复习运行编号格式无效。
	ErrInvalidReviewRunID = errors.New("invalid review run ID")

	// ErrInvalidReviewItemID 表示复习题目编号格式无效。
	ErrInvalidReviewItemID = errors.New("invalid review item ID")

	// ErrInvalidReviewRequestID 表示幂等请求编号为空或超长。
	ErrInvalidReviewRequestID = errors.New("invalid review request ID")

	// ErrInvalidReviewAnswer 表示学生正式答案为空、超长或不是合法文本。
	ErrInvalidReviewAnswer = errors.New("invalid review answer")

	// ErrInvalidReviewSuggestion 表示模型给出的题目或评价建议不满足结构与长度
	// 要求。它是可重试的输出错误：调用方要按冻结文档第 23 节转成
	// review_output_invalid，而不是把模型的原始输出暴露给学生。
	ErrInvalidReviewSuggestion = errors.New("invalid review suggestion")

	// ErrInvalidReviewRunFailure 表示把运行标记为失败时缺少稳定错误码或提示。
	ErrInvalidReviewRunFailure = errors.New("invalid review run failure")

	// ErrInvalidReviewSelfAssessment 表示学生自评取值不是 mastered 或 needs_review。
	ErrInvalidReviewSelfAssessment = errors.New("invalid review self assessment")
)

// ReviewSessionStore 定义复习生命周期业务所需的聚合能力。
//
// 接口只有领域方法：事务由仓储自己持有，业务层看不到 pgx.Tx，也就无法把
// "写评价、推进计划、写汇总事件、入队向量任务"拆成几次非原子调用。
type ReviewSessionStore interface {
	Start(
		ctx context.Context,
		input repository.StartReviewSessionInput,
	) (*repository.ReviewSessionState, error)

	GetDetail(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*repository.ReviewSessionState, error)

	GetActive(
		ctx context.Context,
		userID string,
	) (*repository.ReviewSessionState, error)

	ListByPlan(
		ctx context.Context,
		userID string,
		planID string,
		limit int,
		offset int,
	) (*repository.ReviewSessionPage, error)

	GetCurrentItem(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*model.ReviewItem, error)

	GetRunContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.ReviewRunContext, error)

	GetRunContextByRunID(
		ctx context.Context,
		userID string,
		runID string,
	) (*repository.ReviewRunContext, error)

	StartRun(
		ctx context.Context,
		input repository.StartReviewRunInput,
	) (*repository.ReviewSessionState, error)

	SaveGeneratedQuestion(
		ctx context.Context,
		input repository.SaveGeneratedQuestionInput,
	) (*repository.ReviewSessionState, error)

	SubmitAnswer(
		ctx context.Context,
		input repository.SubmitReviewAnswerInput,
	) (*repository.ReviewSessionState, error)

	SaveEvaluation(
		ctx context.Context,
		input repository.SaveEvaluationInput,
	) (*repository.ReviewSessionState, error)

	SaveSelfAssessment(
		ctx context.Context,
		input repository.SaveSelfAssessmentInput,
	) (*repository.ReviewSessionState, error)

	Cancel(
		ctx context.Context,
		input repository.CancelReviewSessionInput,
	) (*repository.ReviewSessionState, error)

	FailRun(
		ctx context.Context,
		input repository.FailReviewRunInput,
	) (*repository.ReviewSessionState, error)

	RetryRun(
		ctx context.Context,
		input repository.RetryReviewRunInput,
	) (*repository.ReviewSessionState, error)
}

// ReviewSessionService 负责复习会话的生命周期与原子结算业务规则。
//
// 它只做三件事：校验输入与模型建议、按冻结文档决定状态转移、把决定交给仓储在
// 一个事务里落库。模型只提供建议，阶段、周期和状态一律由这里决定。
type ReviewSessionService struct {
	users ReviewPlanUserReader

	sessions ReviewSessionStore

	// admission 是新工作的准入判定：用户桶与平台总桶一次原子判定。
	admission ratelimit.Admission

	now func() time.Time
}

// NewReviewSessionService 创建复习生命周期业务服务。
//
// admission 是必填依赖：开始复习与复习运行主动重试都必须先过用户桶和平台
// 总桶，缺失时直接失败，而不是退化成没有限流的静默放行。
func NewReviewSessionService(
	userReader ReviewPlanUserReader,
	sessions ReviewSessionStore,
	admission ratelimit.Admission,
) (*ReviewSessionService, error) {
	if admission == nil {
		return nil, ErrReviewSessionAdmissionRequired
	}

	return &ReviewSessionService{
		users:     userReader,
		sessions:  sessions,
		admission: admission,
		now:       time.Now,
	}, nil
}

// StartReviewInput 表示开始一场复习的业务输入。
type StartReviewInput struct {
	PlanID string

	// RequestID 是本次出题运行的幂等编号，由调用方生成。
	RequestID string

	// AllowEarly 表示学生主动提前复习：计划未到期也允许开始。
	AllowEarly bool
}

// SubmitReviewAnswerInput 表示提交一道题正式答案的业务输入。
type SubmitReviewAnswerInput struct {
	Answer string

	// ItemID is set by the item-addressed entry point, not by JSON input.
	ItemID string

	// RequestID 是本次评价运行的幂等编号，由调用方生成。
	RequestID string
}

// ReviewQuestionSuggestion 是出题工作流返回、经 Go 结构校验的题目建议。
type ReviewQuestionSuggestion struct {
	Question string

	// StandardAnswer 与 GradingRules 是隐藏内容，只入库，不对外返回。
	StandardAnswer string

	GradingRules json.RawMessage

	// Difficulty 是模型回显的难度，必须与题目行上的难度一致：难度是 Go 在出题
	// 之前定好的，模型不能改。
	Difficulty string
}

// ReviewEvaluationSuggestion 是评价工作流返回、经 Go 结构校验的评价建议。
type ReviewEvaluationSuggestion struct {
	// Result 只允许 passed / partial / failed。
	Result string

	Confidence float64

	// Feedback 是面向学生的公开反馈。
	Feedback string

	// Reason 是模型的内部理由，只入库，不对外返回。
	Reason string
}

// StartReviewSession 开始一场复习：只创建状态和出题运行，不等待模型出题。
//
// 到期判断用服务端时钟；提前复习由调用方显式声明。同一个计划上已经有未结束的
// 复习时返回那一场，另一份计划上的未结束复习按冲突处理，具体约束由仓储保证。
func (s *ReviewSessionService) StartReviewSession(
	ctx context.Context,
	userID string,
	input StartReviewInput,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewPlanID(input.PlanID) {
		return nil, ErrInvalidReviewPlanID
	}
	requestID, err := normalizeAgentRequestID(input.RequestID)
	if err != nil {
		return nil, ErrInvalidReviewRequestID
	}

	// 复习计划的归属、可开始状态与到期判断仍由原有聚合事务作最终判断，
	// 这里只补"当前用户 + 新编号"的预检与一次原子准入。
	if err := s.admitNewReviewRun(
		ctx,
		userID,
		requestID,
	); err != nil {
		return nil, err
	}

	return store.Start(
		ctx,
		repository.StartReviewSessionInput{
			UserID:     userID,
			PlanID:     input.PlanID,
			RequestID:  requestID,
			Now:        s.reviewSessionNow(),
			AllowEarly: input.AllowEarly,
		},
	)
}

// GetActiveReviewSession 返回学生当前未结束的那场复习。
//
// "一个学生同时只有一场未结束的复习"由数据库的部分唯一索引保证，所以活动会话
// 不需要会话编号：没有时返回 not found，客户端据此引导去复习计划。可重试失败
// 仍然占用这个位置，因此它也会被读到——学生必须先重试或取消，而不是另开一场。
func (s *ReviewSessionService) GetActiveReviewSession(
	ctx context.Context,
	userID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}

	state, err := store.GetActive(ctx, userID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, repository.ErrReviewSessionNotFound
	}

	return state, nil
}

// GetReviewSessionDetail 返回一场复习的完整视图。
//
// 越权、不存在和已软删除都返回同一个 not found：复习会话只属于学生本人，客户端
// 不应该从错误上分辨出"别人的会话存在"。返回的聚合里包含隐藏字段（参考答案、
// 评分规则、模型内部理由），投影成公开载荷是 HTTP 层的事。
func (s *ReviewSessionService) GetReviewSessionDetail(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewSessionID(sessionID) {
		return nil, ErrInvalidReviewSessionID
	}

	return store.GetDetail(ctx, userID, sessionID)
}

// ListReviewSessions 按计划分页读取历史复习场次，最新的一场排在最前。
//
// limit 为 0 表示调用方没有指定，按默认条数补齐；负数、非正整数上限或负偏移
// 一律按分页参数非法处理，不静默改写，避免把"第 5 页"悄悄变成"第 1 页"。
func (s *ReviewSessionService) ListReviewSessions(
	ctx context.Context,
	userID string,
	planID string,
	limit int,
	offset int,
) (*repository.ReviewSessionPage, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewPlanID(planID) {
		return nil, ErrInvalidReviewPlanID
	}
	if limit < 0 || offset < 0 {
		return nil, repository.ErrReviewSessionInvalidPagination
	}
	if limit == 0 {
		limit = reviewSessionListDefaultLimit
	}

	return store.ListByPlan(ctx, userID, planID, limit, offset)
}

// GetCurrentReviewItem 返回学生当前要作答的那道题。
func (s *ReviewSessionService) GetCurrentReviewItem(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.ReviewItem, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewSessionID(sessionID) {
		return nil, ErrInvalidReviewSessionID
	}

	return store.GetCurrentItem(ctx, userID, sessionID)
}

// GetReviewRunContext 读取一次复习运行的已授权上下文。
//
// Python 侧只拿得到编号与截止时间，知识点、用户身份和隐藏标准答案由这里读出，
// 越权与不存在返回同一个错误。
func (s *ReviewSessionService) GetReviewRunContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.ReviewRunContext, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(requestID) == "" {
		return nil, ErrInvalidReviewRequestID
	}

	return store.GetRunContext(ctx, userID, requestID)
}

// StartReviewRun 领取一条复习运行，运行进入 running。
func (s *ReviewSessionService) StartReviewRun(
	ctx context.Context,
	userID string,
	runID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewRunID(runID) {
		return nil, ErrInvalidReviewRunID
	}

	return store.StartRun(
		ctx,
		repository.StartReviewRunInput{
			UserID:    userID,
			RunID:     runID,
			StartedAt: s.reviewSessionNow(),
		},
	)
}

// SaveReviewQuestion 落库一道模型生成的题目。
//
// 题目文本进入消息，标准答案与评分规则只写进题目的隐藏字段；难度必须与出题前
// 写入题目行的难度一致，模型不能借出题改阶段难度。这里不做任何状态结算：下一
// 步由评价决定。
func (s *ReviewSessionService) SaveReviewQuestion(
	ctx context.Context,
	userID string,
	runID string,
	suggestion ReviewQuestionSuggestion,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewRunID(runID) {
		return nil, ErrInvalidReviewRunID
	}
	if err := validateReviewQuestionSuggestion(suggestion); err != nil {
		return nil, err
	}

	context, err := store.GetRunContextByRunID(ctx, userID, runID)
	if err != nil {
		return nil, err
	}
	if context.Item.Difficulty != suggestion.Difficulty {
		return nil, ErrInvalidReviewSuggestion
	}

	return store.SaveGeneratedQuestion(
		ctx,
		repository.SaveGeneratedQuestionInput{
			UserID:         userID,
			RunID:          runID,
			Question:       suggestion.Question,
			StandardAnswer: suggestion.StandardAnswer,
			GradingRules:   suggestion.GradingRules,
			Difficulty:     suggestion.Difficulty,
			CompletedAt:    s.reviewSessionNow(),
		},
	)
}

// SubmitReviewAnswer 提交一道题的正式答案并发起评价。
//
// 一道题只有一次正式答案：重复提交、越权或状态不对都由仓储按稳定错误拒绝。
// 答案是学生文本，不是模型输出，超长是内容问题、为空是参数问题，两种错误分开。
func (s *ReviewSessionService) SubmitReviewAnswer(
	ctx context.Context,
	userID string,
	sessionID string,
	input SubmitReviewAnswerInput,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewSessionID(sessionID) {
		return nil, ErrInvalidReviewSessionID
	}
	requestID, err := normalizeAgentRequestID(input.RequestID)
	if err != nil {
		return nil, ErrInvalidReviewRequestID
	}
	answer, err := normalizeReviewAnswer(input.Answer)
	if err != nil {
		return nil, err
	}

	return store.SubmitAnswer(
		ctx,
		repository.SubmitReviewAnswerInput{
			UserID:      userID,
			SessionID:   sessionID,
			ItemID:      input.ItemID,
			Answer:      answer,
			RequestID:   requestID,
			SubmittedAt: s.reviewSessionNow(),
		},
	)
}

// SubmitReviewAnswerForItem 按题目编号提交正式答案。
//
// 冻结文档第 17 节的作答接口按题目编号寻址，但"一道题只有一次正式答案"的约束
// 长在会话聚合上，所以这里先用活动会话把题目编号解析成会话编号，再走与按会话
// 作答完全相同的用例：学生不能借这个入口绕开唯一约束，也不会多出一套状态转移。
// 题目不属于当前活动复习（包括属于历史会话或别人的会话）时按不存在处理。
func (s *ReviewSessionService) SubmitReviewAnswerForItem(
	ctx context.Context,
	userID string,
	itemID string,
	input SubmitReviewAnswerInput,
) (*repository.ReviewSessionState, error) {
	if !isValidReviewItemID(itemID) {
		return nil, ErrInvalidReviewItemID
	}

	active, err := s.GetActiveReviewSession(ctx, userID)
	if err != nil {
		if !errors.Is(err, repository.ErrReviewSessionNotFound) {
			return nil, err
		}
		// An exact answer replay may arrive after the session has completed.
		// Resolve only through an already authorized, owned request context.
		store, storeErr := s.getActiveReviewSessionStore(ctx, userID)
		if storeErr != nil {
			return nil, storeErr
		}
		requestID, requestErr := normalizeAgentRequestID(input.RequestID)
		if requestErr != nil {
			return nil, ErrInvalidReviewRequestID
		}
		existing, lookupErr := store.GetRunContext(ctx, userID, requestID)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if existing == nil || existing.Item.ID != itemID || existing.Run.Mode != model.AgentRunModeReviewEvaluate {
			return nil, repository.ErrReviewSessionNotFound
		}
		input.ItemID = itemID
		return s.SubmitReviewAnswer(ctx, userID, existing.Session.ID, input)
	}
	for index := range active.Items {
		if active.Items[index].ID == itemID {
			input.ItemID = itemID
			return s.SubmitReviewAnswer(
				ctx,
				userID,
				active.Session.ID,
				input,
			)
		}
	}

	return nil, repository.ErrReviewSessionNotFound
}

// SaveReviewEvaluation 处理一次评价结果：校验建议、决定下一步、原子落库。
//
// 冻结文档第 16 节的自适应规则在这里实现：题数不超过 3；结论确定时才结算整场；
// 部分掌握同级澄清、答错降难度、答对提高难度；题数用尽仍然低置信度时转入学生
// 自评。结算事务由仓储持有，阶段与下次复习时间由仓储按第 11 节的矩阵在同一事务
// 里推进。
func (s *ReviewSessionService) SaveReviewEvaluation(
	ctx context.Context,
	userID string,
	runID string,
	suggestion ReviewEvaluationSuggestion,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewRunID(runID) {
		return nil, ErrInvalidReviewRunID
	}
	if err := validateReviewEvaluationSuggestion(suggestion); err != nil {
		return nil, err
	}

	runContext, err := store.GetRunContextByRunID(ctx, userID, runID)
	if err != nil {
		return nil, err
	}
	if runContext.Run.Mode != model.AgentRunModeReviewEvaluate {
		return nil, repository.ErrReviewSessionRunConflict
	}
	if runContext.Item.Status != model.ReviewItemStatusPendingEvaluation {
		return nil, repository.ErrReviewSessionInvalidState
	}

	state, err := store.GetDetail(ctx, userID, runContext.Session.ID)
	if err != nil {
		return nil, err
	}

	decision := decideReviewProgress(
		runContext.Item.Difficulty,
		completedReviewResults(state.Items, runContext.Item.ID),
		suggestion,
	)

	now := s.reviewSessionNow()
	confidence := suggestion.Confidence
	evaluation := repository.ReviewEvaluation{
		ItemStatus:  decision.itemStatus,
		Result:      suggestion.Result,
		Confidence:  &confidence,
		Reason:      suggestion.Reason,
		Feedback:    suggestion.Feedback,
		CompletedAt: now,
	}
	if decision.nextDifficulty != "" {
		evaluation.NextItem = &repository.NextReviewItemInput{
			Difficulty: decision.nextDifficulty,
			RequestID: nextReviewItemRequestID(
				runContext.Session.ID,
				runContext.Item.Ordinal+1,
			),
		}
	}
	if decision.completionResult != "" {
		evaluation.Completion = &repository.ReviewSessionCompletion{
			Result:       decision.completionResult,
			ResultSource: model.ReviewSessionResultSourceModel,
			Confidence:   &confidence,
			FinishedAt:   now,
		}
	}

	return store.SaveEvaluation(
		ctx,
		repository.SaveEvaluationInput{
			UserID:     userID,
			RunID:      runID,
			Evaluation: evaluation,
		},
	)
}

// SaveReviewSelfAssessment 写入学生自评并结算整场复习。
//
// 自评只有"已经掌握"和"需要复习"两种判断：已经掌握按通过结算，其余按未通过
// 结算；计划周期由仓储按第 11 节的自评矩阵推进（只有 S0 能进入 S1，S1～S4 保持
// 原阶段并在 7 天内验证）。自评没有模型置信度，所以不写置信度。
func (s *ReviewSessionService) SaveReviewSelfAssessment(
	ctx context.Context,
	userID string,
	sessionID string,
	selfAssessment string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewSessionID(sessionID) {
		return nil, ErrInvalidReviewSessionID
	}

	trimmed := strings.TrimSpace(selfAssessment)
	if !isValidReviewSelfAssessment(trimmed) {
		return nil, ErrInvalidReviewSelfAssessment
	}

	result := model.ReviewSessionResultFailed
	if trimmed == model.ReviewItemSelfAssessmentMastered {
		result = model.ReviewSessionResultPassed
	}

	return store.SaveSelfAssessment(
		ctx,
		repository.SaveSelfAssessmentInput{
			UserID:         userID,
			SessionID:      sessionID,
			SelfAssessment: trimmed,
			Completion: repository.ReviewSessionCompletion{
				Result:     result,
				FinishedAt: s.reviewSessionNow(),
			},
		},
	)
}

// CancelReviewSession 取消一场复习。
//
// 取消是终态：未完成的题目进入失败、活跃运行进入取消，唯一复习位置随即释放。
// 取消不推进复习计划——没有成功结算就没有新的阶段和下次时间。
func (s *ReviewSessionService) CancelReviewSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewSessionID(sessionID) {
		return nil, ErrInvalidReviewSessionID
	}

	return store.Cancel(
		ctx,
		repository.CancelReviewSessionInput{
			UserID:      userID,
			SessionID:   sessionID,
			CancelledAt: s.reviewSessionNow(),
		},
	)
}

// FailReviewRun 把一条复习运行标记为失败。
//
// retryable 为真时会话进入 retryable_failed：学生必须显式重试或取消，位置不会
// 自动释放；为假时整场复习以失败结束。两种失败都不推进复习计划。
func (s *ReviewSessionService) FailReviewRun(
	ctx context.Context,
	userID string,
	runID string,
	errorCode string,
	errorMessage string,
	retryable bool,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewRunID(runID) {
		return nil, ErrInvalidReviewRunID
	}
	if strings.TrimSpace(errorCode) == "" || strings.TrimSpace(errorMessage) == "" {
		return nil, ErrInvalidReviewRunFailure
	}

	return store.FailRun(
		ctx,
		repository.FailReviewRunInput{
			UserID:       userID,
			RunID:        runID,
			ErrorCode:    errorCode,
			ErrorMessage: errorMessage,
			Retryable:    retryable,
			FailedAt:     s.reviewSessionNow(),
		},
	)
}

// RetryReviewRun 显式重试一条失败的复习运行。
//
// 重试只补一次运行，不要求重新作答：评价失败保留学生答案，生成失败不保存半道
// 题。同一个失败运行重复重试返回同一个子运行，由仓储的幂等索引保证。
func (s *ReviewSessionService) RetryReviewRun(
	ctx context.Context,
	userID string,
	runID string,
	requestID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !isValidReviewRunID(runID) {
		return nil, ErrInvalidReviewRunID
	}
	normalizedRequestID, err := normalizeAgentRequestID(requestID)
	if err != nil {
		return nil, ErrInvalidReviewRequestID
	}

	// 父运行先按当前用户校验归属与业务入口类型：越权、不存在的运行和
	// 非复习模式的运行都不能借重试入口产生新工作，此时不扣额度也不写库。
	if _, err := store.GetRunContextByRunID(
		ctx,
		userID,
		runID,
	); err != nil {
		return nil, err
	}

	if err := s.admitNewReviewRun(
		ctx,
		userID,
		normalizedRequestID,
	); err != nil {
		return nil, err
	}

	return store.RetryRun(
		ctx,
		repository.RetryReviewRunInput{
			UserID:    userID,
			RunID:     runID,
			RequestID: normalizedRequestID,
			RetriedAt: s.reviewSessionNow(),
		},
	)
}

// RetryReviewRunByRequestID 按父运行的幂等编号重试一条失败的复习运行。
//
// 冻结文档第 17 节的重试接口挂在运行的 request_id 上，客户端手里只有它。先按
// 幂等编号读出父运行（越权与不存在返回同一个 not found），再复用按运行编号重试
// 的用例：重试只补一次运行，不重放也不改写学生原答案，同一父运行重复重试返回
// 同一个子运行。
func (s *ReviewSessionService) RetryReviewRunByRequestID(
	ctx context.Context,
	userID string,
	parentRequestID string,
	requestID string,
) (*repository.ReviewSessionState, error) {
	store, err := s.getActiveReviewSessionStore(ctx, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(parentRequestID) == "" {
		return nil, ErrInvalidReviewRequestID
	}

	parent, err := store.GetRunContext(ctx, userID, parentRequestID)
	if err != nil {
		return nil, err
	}

	return s.RetryReviewRun(ctx, userID, parent.Run.ID, requestID)
}

// reviewProgressDecision 是一次评价之后 Go 决定的状态转移。
//
// 三种去向互斥：继续出下一题、结算整场、转入学生自评。
type reviewProgressDecision struct {
	itemStatus string

	// nextDifficulty 非空表示还要再出一道题，取值是下一题的难度。
	nextDifficulty string

	// completionResult 非空表示整场复习已经可以结算，取值是整场结论。
	completionResult string
}

// decideReviewProgress 按冻结文档第 16 节的自适应 1～3 题规则决定下一步。
//
// priorResults 是这道题之前已经完成的题目结论，按题号升序；当前这道题的结论
// 由 current 给出。题数上限是硬约束：无论模型说什么，都不会出现第四题。
func decideReviewProgress(
	currentDifficulty string,
	priorResults []string,
	current ReviewEvaluationSuggestion,
) reviewProgressDecision {
	// 整场结论只看最后的三道题。题号在数据库里已经限制在 1～3，正常路径下
	// priorResults 最多两项；这里再截断一次，是为了让异常数据也得到确定结论，
	// 而不是因为结果条数超出规则表而落进"等待自评"。
	if len(priorResults) > model.ReviewSessionMaxItemCount-1 {
		priorResults = priorResults[len(priorResults)-(model.ReviewSessionMaxItemCount-1):]
	}

	results := make([]string, 0, model.ReviewSessionMaxItemCount)
	results = append(results, priorResults...)
	results = append(results, current.Result)

	if current.Confidence >= ReviewSessionConfidenceThreshold {
		if outcome, ok := reviewSessionOutcome(results); ok {
			return reviewProgressDecision{
				itemStatus:       model.ReviewItemStatusCompleted,
				completionResult: outcome,
			}
		}
	}

	if len(results) < model.ReviewSessionMaxItemCount {
		// 结论还不确定，或者两题结果冲突：再出一道题澄清。难度按这道题的结果
		// 调整，首题固定中等难度由开始复习时写入。
		return reviewProgressDecision{
			itemStatus:     model.ReviewItemStatusCompleted,
			nextDifficulty: nextReviewDifficulty(currentDifficulty, current.Result),
		}
	}

	// 题数用尽，模型对最终判断仍然低置信度：结论交给学生自评，不再追加题目。
	return reviewProgressDecision{
		itemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
	}
}

// reviewSessionOutcome 按冻结文档第 16 节判断整场结论是否已经确定。
//
// 首题：高置信度的通过或失败就可以结束。两题：两题都通过则通过、都失败则失败；
// 结果冲突或包含部分掌握则进入第三题。三题：至少两题通过则通过、至少两题失败则
// 失败，其余为部分掌握。返回 ok 为 false 表示还不能结算。
func reviewSessionOutcome(results []string) (string, bool) {
	switch len(results) {
	case 1:
		if results[0] == model.ReviewOutcomePassed ||
			results[0] == model.ReviewOutcomeFailed {
			return results[0], true
		}

	case 2:
		if results[0] == model.ReviewOutcomePassed &&
			results[1] == model.ReviewOutcomePassed {
			return model.ReviewOutcomePassed, true
		}
		if results[0] == model.ReviewOutcomeFailed &&
			results[1] == model.ReviewOutcomeFailed {
			return model.ReviewOutcomeFailed, true
		}

	case model.ReviewSessionMaxItemCount:
		var passed, failed int
		for _, result := range results {
			switch result {
			case model.ReviewOutcomePassed:
				passed++
			case model.ReviewOutcomeFailed:
				failed++
			}
		}
		switch {
		case passed >= 2:
			return model.ReviewOutcomePassed, true
		case failed >= 2:
			return model.ReviewOutcomeFailed, true
		default:
			return model.ReviewOutcomePartial, true
		}
	}

	return "", false
}

// nextReviewDifficulty 按这道题的结果决定下一题的难度。
//
// 答对提高一档、部分掌握保持同级澄清、答错降低一档；难度只在相邻档之间移动，
// 不会因为一次结果跳到另一头，也不会越过 basic / advanced 的边界。
func nextReviewDifficulty(currentDifficulty string, result string) string {
	switch result {
	case model.ReviewOutcomeFailed:
		return shiftReviewDifficulty(currentDifficulty, -1)
	case model.ReviewOutcomePassed:
		return shiftReviewDifficulty(currentDifficulty, 1)
	default:
		if isValidReviewDifficulty(currentDifficulty) {
			return currentDifficulty
		}

		return model.ReviewItemDifficultyMedium
	}
}

// shiftReviewDifficulty 把难度沿 basic → medium → advanced 移动最多一档。
func shiftReviewDifficulty(currentDifficulty string, offset int) string {
	difficulties := model.ReviewItemDifficulties()
	target := 1

	for index, difficulty := range difficulties {
		if difficulty == currentDifficulty {
			target = index + offset
			break
		}
	}

	if target < 0 {
		target = 0
	}
	if target >= len(difficulties) {
		target = len(difficulties) - 1
	}

	return difficulties[target]
}

// completedReviewResults 取这道题之前已经完成的题目结论，按题号升序。
//
// 仓储返回的题目已经按题号升序排列；当前这道题还没有结论，跳过它和任何没有
// 结论的题目。返回的只是结论枚举，隐藏字段不进入决策。
func completedReviewResults(
	items []model.ReviewItem,
	currentItemID string,
) []string {
	results := make([]string, 0, model.ReviewSessionMaxItemCount)
	for index := range items {
		if items[index].ID == currentItemID ||
			items[index].EvaluationResult == nil {
			continue
		}

		results = append(results, *items[index].EvaluationResult)
	}

	return results
}

// nextReviewItemRequestID 拼出下一题出题运行的幂等编号。
//
// 下一题是 Go 自己决定的，客户端没有对应的请求编号，因此用会话编号与题号拼出
// 确定的编号：同一场复习的同一题号只会对应一个出题运行，重复调用不会新建运行。
func nextReviewItemRequestID(sessionID string, ordinal int) string {
	return reviewSessionNextItemRequestIDPrefix +
		sessionID + "_" + strconv.Itoa(ordinal)
}

// validateReviewQuestionSuggestion 校验模型给出的题目建议。
func validateReviewQuestionSuggestion(
	suggestion ReviewQuestionSuggestion,
) error {
	if !isValidReviewDifficulty(suggestion.Difficulty) {
		return ErrInvalidReviewSuggestion
	}
	if !isValidReviewText(
		suggestion.Question,
		model.ReviewItemMaxQuestionLength,
	) {
		return ErrInvalidReviewSuggestion
	}
	if !isValidReviewText(
		suggestion.StandardAnswer,
		model.ReviewItemMaxStandardAnswerLength,
	) {
		return ErrInvalidReviewSuggestion
	}

	var rules map[string]any
	if err := json.Unmarshal(suggestion.GradingRules, &rules); err != nil {
		return ErrInvalidReviewSuggestion
	}

	return nil
}

// validateReviewEvaluationSuggestion 校验模型给出的评价建议。
func validateReviewEvaluationSuggestion(
	suggestion ReviewEvaluationSuggestion,
) error {
	if !isValidReviewOutcome(suggestion.Result) {
		return ErrInvalidReviewSuggestion
	}
	if suggestion.Confidence < 0 || suggestion.Confidence > 1 {
		return ErrInvalidReviewSuggestion
	}
	if !isValidReviewText(
		suggestion.Feedback,
		model.ReviewItemMaxFeedbackLength,
	) {
		return ErrInvalidReviewSuggestion
	}
	if utf8.RuneCountInString(suggestion.Reason) >
		model.ReviewItemMaxEvaluationReasonLength {
		return ErrInvalidReviewSuggestion
	}

	return nil
}

// normalizeReviewAnswer 清理并校验学生正式答案。
//
// 空答案和超长答案不是同一种错误：空答案是调用方参数问题，超长才是内容问题。
func normalizeReviewAnswer(answer string) (string, error) {
	if !utf8.ValidString(answer) {
		return "", ErrInvalidReviewAnswer
	}

	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return "", ErrInvalidReviewAnswer
	}
	if utf8.RuneCountInString(trimmed) > model.ReviewItemMaxAnswerLength {
		return "", repository.ErrReviewSessionInvalidContent
	}

	return trimmed, nil
}

// isValidReviewText 判断模型文本非空且不超过字符上限。
func isValidReviewText(value string, maxLength int) bool {
	if !utf8.ValidString(value) {
		return false
	}

	trimmed := strings.TrimSpace(value)

	return trimmed != "" &&
		utf8.RuneCountInString(trimmed) <= maxLength
}

// isValidReviewDifficulty 判断难度取值合法。
func isValidReviewDifficulty(difficulty string) bool {
	for _, candidate := range model.ReviewItemDifficulties() {
		if difficulty == candidate {
			return true
		}
	}

	return false
}

// isValidReviewOutcome 判断整场或单题结论取值合法。
func isValidReviewOutcome(result string) bool {
	switch result {
	case model.ReviewOutcomePassed,
		model.ReviewOutcomePartial,
		model.ReviewOutcomeFailed:
		return true
	default:
		return false
	}
}

// isValidReviewSelfAssessment 判断学生自评取值合法。
func isValidReviewSelfAssessment(value string) bool {
	for _, candidate := range model.ReviewItemSelfAssessments() {
		if value == candidate {
			return true
		}
	}

	return false
}

// isValidReviewSessionID、isValidReviewRunID 与 isValidReviewItemID 复用
// UUID 格式校验：复习会话、复习运行和复习题目都是同一种标识形态。
func isValidReviewSessionID(value string) bool {
	return isValidConversationID(value)
}

func isValidReviewRunID(value string) bool {
	return isValidConversationID(value)
}

func isValidReviewItemID(value string) bool {
	return isValidConversationID(value)
}

// admitNewReviewRun 为一次新的复习工作做用户作用域幂等预检与一次原子准入。
//
// 预检复用运行上下文查询回答"当前用户是否已经有这个编号的运行"：命中时限流
// 器零调用，由原有聚合事务决定返回原结果还是原冲突；只有确认是新运行时才扣
// 一次"用户桶 + 平台总桶"的额度。预检读库失败原样返回，既不扣额度也不写库。
func (s *ReviewSessionService) admitNewReviewRun(
	ctx context.Context,
	userID string,
	requestID string,
) error {
	_, err := s.sessions.GetRunContext(
		ctx,
		userID,
		requestID,
	)
	if err == nil {
		return nil
	}
	if !errors.Is(err, repository.ErrReviewSessionNotFound) {
		return err
	}

	return s.admission.AllowAI(ctx, userID)
}

// getActiveReviewSessionStore 校验当前用户是可用状态的学生，并返回复习仓储。
//
// 复习会话只属于学生本人：教师和其他角色一律按不可见处理，返回 404 或 403，
// 不透露别人的复习是否存在。
func (s *ReviewSessionService) getActiveReviewSessionStore(
	ctx context.Context,
	userID string,
) (ReviewSessionStore, error) {
	if s == nil || s.users == nil || s.sessions == nil {
		return nil, ErrAIConversationForbidden
	}
	user, err := s.users.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent {
		return nil, ErrAIConversationForbidden
	}

	return s.sessions, nil
}

// reviewSessionNow 返回 UTC 时钟读数。
//
// 统一转 UTC 只改变显示位置、不改变时刻：复习安排和结算时间只由服务端决定，
// 服务器本地时区不能影响存进数据库的时间点。
func (s *ReviewSessionService) reviewSessionNow() time.Time {
	now := time.Now
	if s.now != nil {
		now = s.now
	}

	return now().UTC()
}

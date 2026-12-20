package repository

import (
	"context"       // 传递复习会话数据库操作的取消信号和超时。
	"encoding/json" // 保存评分规则原文并校验它是对象。
	"errors"        // 定义并识别复习会话仓储错误。
	"fmt"           // 拼装复习汇总学习事件的摘要文本。
	"strings"       // 校验必填标识与文本内容。
	"time"          // 表示到期判断与结算时间。
	"unicode/utf8"  // 按字符而不是字节校验冻结文档限定的长度。

	"github.com/jackc/pgx/v5"         // 执行 PostgreSQL 事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 按约束名映射稳定错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回项目统一的复习会话与题目模型。
)

const (
	// ReviewSessionPageMaxLimit 限制单页复习场次数量，避免仓储读取无界结果。
	ReviewSessionPageMaxLimit = 100

	// reviewSessionOpenIndexName 是"一个学生同时最多一场未结束复习"的索引名，
	// 并发创建冲突时按它识别。
	reviewSessionOpenIndexName = "review_sessions_user_open_key"

	// reviewRunRequestIDIndexName 是 Agent 运行请求编号的唯一索引名。
	reviewRunRequestIDIndexName = "agent_runs_request_id_key"

	// reviewRunRetryParentIndexName 是"同一次失败只能创建一个重试子运行"的
	// 索引名，重试入口靠它保证幂等。
	reviewRunRetryParentIndexName = "idx_agent_runs_retry_parent_unique"

	// reviewItemOrdinalIndexName 是"同一场复习里题号唯一"的索引名。
	reviewItemOrdinalIndexName = "review_items_session_ordinal_key"

	// reviewRunTimeoutErrorCode 是超时回收运行使用的稳定错误码。
	reviewRunTimeoutErrorCode = "review_run_timeout"

	// reviewRunTimeoutMessage 是超时回收运行写入的错误信息。
	reviewRunTimeoutMessage = "review run timed out before finishing"

	// reviewRequestIDMaxLength 是 agent_runs.request_id 的长度上限。
	reviewRequestIDMaxLength = 100

	// reviewRunErrorCodeMaxLength 与 reviewRunErrorMessageMaxLength 是
	// agent_runs.error_code、error_message 的长度上限。
	reviewRunErrorCodeMaxLength = 100

	reviewRunErrorMessageMaxLength = 2000
)

var (
	// ErrReviewSessionNotFound 表示会话、题目或运行不存在、已软删除或不属于
	// 当前用户。越权访问与真的不存在返回同一个错误，避免泄漏他人标识。
	ErrReviewSessionNotFound = errors.New("review session not found")

	// ErrReviewSessionInvalidInput 表示必填标识、时间或分页参数无效。
	ErrReviewSessionInvalidInput = errors.New("review session input is invalid")

	// ErrReviewSessionInvalidPagination 表示分页参数无效。
	ErrReviewSessionInvalidPagination = errors.New("review session pagination is invalid")

	// ErrReviewSessionInvalidContent 表示模型给出的题目、标准答案、评分规则、
	// 反馈或理由不满足长度与形状要求。它是可重试的输出错误，不是调用方参数
	// 错误：服务层要按冻结文档第 23 节把它转成 review_output_invalid。
	ErrReviewSessionInvalidContent = errors.New("review session content is invalid")

	// ErrReviewSessionConflict 表示同一个学生已经有一场未结束的复习，或运行
	// 请求编号已被占用。
	ErrReviewSessionConflict = errors.New("review session conflict")

	// ErrReviewSessionPlanNotStartable 表示计划已经暂停，不能开始复习。
	ErrReviewSessionPlanNotStartable = errors.New("review session plan is not startable")

	// ErrReviewSessionPlanNotDue 表示计划还没有到期，且调用方没有声明提前复习。
	ErrReviewSessionPlanNotDue = errors.New("review session plan is not due")

	// ErrReviewSessionInvalidState 表示会话或题目的当前状态不允许这次写入。
	ErrReviewSessionInvalidState = errors.New("review session state conflict")

	// ErrReviewSessionAnswerConflict 表示这道题已经提交过正式答案：一道题只有
	// 一次正式作答机会。
	ErrReviewSessionAnswerConflict = errors.New("review session answer conflict")

	// ErrReviewSessionRunConflict 表示复习运行不存在、mode 不对或状态不允许。
	ErrReviewSessionRunConflict = errors.New("review session run conflict")
)

// ReviewSessionState 是一场复习的可继续状态。
//
// 它把会话、题目、公开消息和当前活跃运行一次读齐：客户端接下来要订阅的运行
// 编号就在 ActiveRun 里。Items 里的隐藏字段（标准答案、评分规则、内部理由）
// 只给服务端使用，绝不能整块交给学生接口。
type ReviewSessionState struct {
	Session model.ReviewSession

	// Items 按题号升序返回，包含隐藏字段。
	Items []model.ReviewItem

	// Messages 是这场复习会话里的全部消息，按序号升序；未完成的题目和反馈
	// 是空内容的占位消息。
	Messages []model.Message

	// ActiveRun 是当前活跃的出题或评价运行，没有活跃运行时为空。
	ActiveRun *model.AgentRun

	// CurrentItem 是题号最大的那道题，也就是学生看到的"当前题"；一场复习
	// 还没有题目时为空。
	CurrentItem *model.ReviewItem
}

// ReviewSessionPage 表示一页复习场次及完整结果总数。
type ReviewSessionPage struct {
	Items []model.ReviewSession

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ReviewRunContext 是调用 Python 复习工作流所需的已授权上下文。
//
// 知识点与阶段一并读出：复习工作流要按知识点取学习记录，按开始阶段算下一次
// 复习时间，这两项不能只靠会话里的编号二次查询。
type ReviewRunContext struct {
	Run model.AgentRun

	Session model.ReviewSession

	// Item 是这次运行对应的题目，包含隐藏的标准答案与评分规则。
	Item model.ReviewItem

	UserID string

	UserRole string

	UserStatus string

	ConversationSubject *string

	ConversationEducationStage *string

	KnowledgePointID string

	KnowledgePointDisplayName string
}

// StartReviewSessionInput 表示开始一场复习所需的数据。
type StartReviewSessionInput struct {
	UserID string

	PlanID string

	// RequestID 是本次出题运行的幂等编号，由调用方生成。
	RequestID string

	// Now 是服务端参考时间，用于判断计划是否到期。
	Now time.Time

	// AllowEarly 表示学生主动提前复习：计划未到期也允许开始。
	AllowEarly bool
}

// SubmitReviewAnswerInput 表示提交一道题正式答案所需的数据。
type SubmitReviewAnswerInput struct {
	UserID string

	SessionID string

	// ItemID binds the HTTP item route. Empty is reserved for the internal
	// session-level API; nonempty must match the actual current/replayed item.
	ItemID string

	Answer string

	// RequestID 是本次评价运行的幂等编号，由调用方生成。
	RequestID string

	// SubmittedAt 是服务端接收作答的时间。
	SubmittedAt time.Time
}

// SaveGeneratedQuestionInput 表示把模型生成的题目落库所需的数据。
type SaveGeneratedQuestionInput struct {
	UserID string

	// RunID 是这次出题运行，题目、会话和运行在同一个事务里一起推进。
	RunID string

	Question string

	StandardAnswer string

	GradingRules json.RawMessage

	Difficulty string

	// CompletedAt 是服务端确认生成完成的时间。
	CompletedAt time.Time
}

// NextReviewItemInput 表示评价成功后追加下一题所需的数据。
type NextReviewItemInput struct {
	Difficulty string

	// RequestID 是下一题出题运行的幂等编号，由调用方生成。
	RequestID string
}

// ReviewSessionCompletion 表示整场复习的结算结论。
type ReviewSessionCompletion struct {
	Result string

	ResultSource string

	Confidence *float64

	FinishedAt time.Time
}

// ReviewEvaluation 表示一次评价运行要写入的全部内容。
type ReviewEvaluation struct {
	// ItemStatus 是这道题评价后的状态：completed 或 awaiting_self_assessment。
	ItemStatus string

	Result string

	Confidence *float64

	// Reason 是模型的内部理由，不对外公开。
	Reason string

	// Feedback 是写进反馈消息的公开反馈。
	Feedback string

	// NextItem 非空表示评价后继续出题（自适应 1～3 题）。
	NextItem *NextReviewItemInput

	// Completion 非空表示这次评价同时结算整场复习。
	Completion *ReviewSessionCompletion

	// CompletedAt 是服务端确认评价完成的时间。
	CompletedAt time.Time
}

// SaveEvaluationInput 表示把评价结果落库所需的数据。
type SaveEvaluationInput struct {
	UserID string

	RunID string

	Evaluation ReviewEvaluation
}

// SaveSelfAssessmentInput 表示学生自评落库所需的数据。
type SaveSelfAssessmentInput struct {
	UserID string

	SessionID string

	SelfAssessment string

	// Completion 是自评带来的整场结算结论，由服务层按阶段规则给出。
	Completion ReviewSessionCompletion
}

// CancelReviewSessionInput 表示取消一场复习所需的数据。
type CancelReviewSessionInput struct {
	UserID string

	SessionID string

	// CancelledAt 是服务端处理取消的时间。
	CancelledAt time.Time
}

// StartReviewRunInput 表示领取一条复习运行所需的数据。
type StartReviewRunInput struct {
	UserID string

	RunID string

	// StartedAt 是服务端开始执行运行的时间。
	StartedAt time.Time
}

// FailReviewRunInput 表示把一条复习运行标记为失败所需的数据。
type FailReviewRunInput struct {
	UserID string

	RunID string

	ErrorCode string

	ErrorMessage string

	// Retryable 为真时会话与题目进入 retryable_failed，学生可以显式重试；
	// 为假时整场复习以 failed 结束。
	Retryable bool

	FailedAt time.Time
}

// RetryReviewRunInput 表示显式重试一条失败运行所需的数据。
type RetryReviewRunInput struct {
	UserID string

	// RunID 是失败的父运行。
	RunID string

	// RequestID 是新运行的幂等编号，由调用方生成。
	RequestID string

	// RetriedAt 是服务端处理重试的时间。
	RetriedAt time.Time
}

// RecoverStaleReviewRunsInput 表示回收超时复习运行所需的数据。
type RecoverStaleReviewRunsInput struct {
	// Cutoff 是判定超时的截止时间：更新时间早于它的活跃运行会被回收。
	Cutoff time.Time

	// RecoveredAt 是服务端执行回收的时间。
	RecoveredAt time.Time

	// Limit 是单次回收的最大运行数，必须大于 0。
	Limit int
}

// ReviewSessionRepository 负责复习会话、题目与复习运行的数据访问。
//
// 一场复习的会话、题目、公开消息和出题/评价运行必须一起推进：仓储把每一组
// 写入都放在同一个事务里，任何一步失败都整体回滚，不会留下"半个题目"或
// "只有答案没有运行"的中间状态。
type ReviewSessionRepository struct {
	db *pgxpool.Pool
}

// NewReviewSessionRepository 创建一个复习会话仓储。
func NewReviewSessionRepository(pool *pgxpool.Pool) *ReviewSessionRepository {
	return &ReviewSessionRepository{db: pool}
}

const reviewSessionColumns = `
	id::text,
	user_id::text,
	review_plan_id::text,
	conversation_id::text,
	start_stage,
	status,
	result,
	result_source,
	confidence,
	item_count,
	finished_at,
	version,
	created_at,
	updated_at,
	deleted_at
`

const reviewItemColumns = `
	id::text,
	review_session_id::text,
	ordinal,
	difficulty,
	status,
	question_message_id::text,
	answer_message_id::text,
	feedback_message_id::text,
	question_snapshot,
	standard_answer,
	grading_rules,
	evaluation_result,
	evaluation_confidence,
	evaluation_reason,
	self_assessment,
	hint_count,
	version,
	created_at,
	updated_at
`

const reviewMessageColumns = `
	id::text,
	conversation_id::text,
	sequence_number,
	role,
	content,
	status,
	version,
	created_at,
	updated_at
`

// reviewSessionQueryer 抽象连接池与事务的读写能力，让同一段聚合写入既能被
// 公开方法独立执行，也能由任务 12 的结算流程并入自己的事务。
type reviewSessionQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row

	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Start 创建一场复习。
//
// 事务里先锁定复习计划并校验所有权、计划状态与到期条件，再创建独立的复习
// 会话、第一道题的占位、题目消息占位和出题运行。重复调用是稳定的：同一份
// 计划上已经有未结束的复习时直接返回那一场，不重复创建第一题；另一份计划上
// 的未结束复习返回 ErrReviewSessionConflict，保证"一个学生同时只有一场
// 未结束复习"。开始接口只创建状态，不等待模型出完题。
func (r *ReviewSessionRepository) Start(
	ctx context.Context,
	input StartReviewSessionInput,
) (*ReviewSessionState, error) {
	if err := validateStartReviewSessionInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	state, err := startReviewSessionTx(ctx, tx, input)
	if err != nil {
		// 两个不同计划的并发开始都不会看到对方的未结束会话，唯一索引会拒绝
		// 后来的那一场。回滚后重读一次，把结果变成稳定的"返回已有会话"或
		// "已有另一场复习"。
		if isReviewUniqueViolation(err, reviewSessionOpenIndexName) {
			_ = tx.Rollback(ctx)
			return r.resolveOpenSessionConflict(ctx, input)
		}

		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// startReviewSessionTx 在调用方事务里创建一场复习。
func startReviewSessionTx(
	ctx context.Context,
	tx pgx.Tx,
	input StartReviewSessionInput,
) (*ReviewSessionState, error) {
	plan, err := getReviewPlan(
		ctx,
		tx,
		input.UserID,
		input.PlanID,
		true,
	)
	if err != nil {
		return nil, err
	}

	if plan.Status != model.ReviewPlanStatusActive {
		return nil, ErrReviewSessionPlanNotStartable
	}

	if !input.AllowEarly && !reviewPlanIsDue(plan, input.Now) {
		return nil, ErrReviewSessionPlanNotDue
	}

	open, err := getOpenReviewSession(ctx, tx, input.UserID, true)
	if err != nil {
		return nil, err
	}
	if open != nil {
		if open.ReviewPlanID != plan.ID {
			return nil, ErrReviewSessionConflict
		}

		return reviewSessionStateTx(ctx, tx, open)
	}

	point, err := getReviewKnowledgePointTx(
		ctx,
		tx,
		plan.KnowledgePointID,
	)
	if err != nil {
		return nil, err
	}

	conversationID, err := insertReviewConversationTx(
		ctx,
		tx,
		input.UserID,
		point,
	)
	if err != nil {
		return nil, err
	}

	session, err := insertReviewSessionTx(
		ctx,
		tx,
		plan,
		conversationID,
	)
	if err != nil {
		return nil, err
	}

	sequence, err := allocateReviewMessageSequences(
		ctx,
		tx,
		conversationID,
		input.UserID,
		1,
	)
	if err != nil {
		return nil, err
	}

	questionMessage, err := insertReviewMessageTx(
		ctx,
		tx,
		conversationID,
		sequence,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return nil, err
	}

	item, err := insertReviewItemTx(
		ctx,
		tx,
		session.ID,
		1,
		model.ReviewItemDifficultyMedium,
		questionMessage.ID,
	)
	if err != nil {
		return nil, err
	}

	if _, err := insertReviewRunTx(
		ctx,
		tx,
		conversationID,
		input.RequestID,
		model.AgentRunModeReviewGenerate,
		session.ID,
		item.ID,
		nil,
	); err != nil {
		return nil, err
	}

	return reviewSessionStateTx(ctx, tx, session)
}

// resolveOpenSessionConflict 在两个不同计划的并发开始冲突后给出稳定结果。
func (r *ReviewSessionRepository) resolveOpenSessionConflict(
	ctx context.Context,
	input StartReviewSessionInput,
) (*ReviewSessionState, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	open, err := getOpenReviewSession(ctx, tx, input.UserID, true)
	if err != nil {
		return nil, err
	}
	if open == nil {
		// 那场未结束的复习已经在这两次读取之间结束，调用方重试即可。
		return nil, ErrReviewSessionConflict
	}
	if open.ReviewPlanID != input.PlanID {
		return nil, ErrReviewSessionConflict
	}

	state, err := reviewSessionStateTx(ctx, tx, open)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// GetActive 读取当前学生未结束的复习，没有时返回 nil。
func (r *ReviewSessionRepository) GetActive(
	ctx context.Context,
	userID string,
) (*ReviewSessionState, error) {
	if err := requireReviewIdentifiers(userID); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getOpenReviewSession(ctx, tx, userID, false)
	if err != nil {
		return nil, err
	}
	if session == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}

		return nil, nil
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// GetDetail 读取一场复习的完整内部视图。
func (r *ReviewSessionRepository) GetDetail(
	ctx context.Context,
	userID string,
	sessionID string,
) (*ReviewSessionState, error) {
	if err := requireReviewIdentifiers(userID, sessionID); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getReviewSessionTx(ctx, tx, userID, sessionID, false)
	if err != nil {
		return nil, err
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// GetCurrentItem 读取一场复习里题号最大的那道题，也就是当前题。
func (r *ReviewSessionRepository) GetCurrentItem(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.ReviewItem, error) {
	if err := requireReviewIdentifiers(userID, sessionID); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getReviewSessionTx(ctx, tx, userID, sessionID, false)
	if err != nil {
		return nil, err
	}

	items, err := listReviewItemsTx(ctx, tx, session.ID)
	if err != nil {
		return nil, err
	}

	item := currentReviewItem(items)
	if item == nil {
		return nil, ErrReviewSessionInvalidState
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return item, nil
}

// ListByPlan 按计划分页读取历史复习场次，最新的一场排在最前。
func (r *ReviewSessionRepository) ListByPlan(
	ctx context.Context,
	userID string,
	planID string,
	limit int,
	offset int,
) (*ReviewSessionPage, error) {
	if err := requireReviewIdentifiers(userID, planID); err != nil {
		return nil, err
	}
	if limit < 1 || limit > ReviewSessionPageMaxLimit || offset < 0 {
		return nil, ErrReviewSessionInvalidPagination
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	page := &ReviewSessionPage{
		Items:  make([]model.ReviewSession, 0),
		Limit:  limit,
		Offset: offset,
	}

	err = tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM review_sessions
		WHERE user_id = $1::uuid
			AND review_plan_id = $2::uuid
			AND deleted_at IS NULL
		`,
		userID,
		planID,
	).Scan(&page.Total)
	if err != nil {
		return nil, err
	}

	rows, err := tx.Query(
		ctx,
		`
		SELECT `+reviewSessionColumns+`
		FROM review_sessions
		WHERE user_id = $1::uuid
			AND review_plan_id = $2::uuid
			AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC
		LIMIT $3 OFFSET $4
		`,
		userID,
		planID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	sessions, err := scanReviewSessionRows(rows)
	if err != nil {
		return nil, err
	}

	page.Items = sessions
	page.HasMore = int64(offset+len(sessions)) < page.Total

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return page, nil
}

// GetRunContext 读取调用 Python 复习工作流所需的已授权上下文。
//
// 只有属于当前学生的复习运行可以被读取：越权与不存在返回同一个错误。
func (r *ReviewSessionRepository) GetRunContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*ReviewRunContext, error) {
	if err := requireReviewIdentifiers(userID, requestID); err != nil {
		return nil, err
	}

	run, err := getReviewRunByRequestID(ctx, r.db, requestID)
	if err != nil {
		return nil, err
	}

	return r.loadReviewRunContext(ctx, userID, run)
}

// GetRunContextByRunID 按运行编号读取复习运行上下文。
//
// 业务层是在拿到一条已经失败的运行、或完成一次模型调用之后才知道运行编号的，
// 幂等编号并不总是手边；两种入口读出的上下文完全一致，越权仍然表现为不存在。
func (r *ReviewSessionRepository) GetRunContextByRunID(
	ctx context.Context,
	userID string,
	runID string,
) (*ReviewRunContext, error) {
	if err := requireReviewIdentifiers(userID, runID); err != nil {
		return nil, err
	}

	run, err := getReviewRunByRunID(ctx, r.db, userID, runID)
	if err != nil {
		return nil, err
	}

	return r.loadReviewRunContext(ctx, userID, run)
}

// loadReviewRunContext 按已经确认归属的运行读齐调用 Python 所需的上下文。
func (r *ReviewSessionRepository) loadReviewRunContext(
	ctx context.Context,
	userID string,
	run *model.AgentRun,
) (*ReviewRunContext, error) {
	const query = `
		SELECT
			user_account.role,
			user_account.status,
			conversation.subject,
			conversation.education_stage,
			point.id::text,
			point.display_name
		FROM agent_runs AS run
		INNER JOIN review_sessions AS session
			ON session.id = run.review_session_id
		INNER JOIN review_items AS item
			ON item.id = run.review_item_id
		INNER JOIN review_plans AS plan
			ON plan.id = session.review_plan_id
		INNER JOIN knowledge_points AS point
			ON point.id = plan.knowledge_point_id
		INNER JOIN conversations AS conversation
			ON conversation.id = run.conversation_id
		INNER JOIN users AS user_account
			ON user_account.id = session.user_id
		WHERE run.id = $1::uuid
			AND run.mode IN ('review_generate', 'review_evaluate')
			AND session.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
	`

	var result ReviewRunContext

	err := r.db.QueryRow(
		ctx,
		query,
		run.ID,
		userID,
	).Scan(
		&result.UserRole,
		&result.UserStatus,
		&result.ConversationSubject,
		&result.ConversationEducationStage,
		&result.KnowledgePointID,
		&result.KnowledgePointDisplayName,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	sessionID, itemID, err := reviewRunReferences(run)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		r.db,
		userID,
		sessionID,
		false,
	)
	if err != nil {
		return nil, err
	}

	item, err := getReviewItemTx(ctx, r.db, itemID)
	if err != nil {
		return nil, err
	}

	result.Run = *run
	result.Session = *session
	result.Item = *item
	result.UserID = userID

	return &result, nil
}

// StartRun 领取一条复习运行：运行进入 running，复习会话进入对应的进行中状态。
func (r *ReviewSessionRepository) StartRun(
	ctx context.Context,
	input StartReviewRunInput,
) (*ReviewSessionState, error) {
	if err := requireReviewIdentifiers(input.UserID, input.RunID); err != nil {
		return nil, err
	}
	if input.StartedAt.IsZero() {
		return nil, ErrReviewSessionInvalidInput
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	run, err := lockReviewRunTx(ctx, tx, input.UserID, input.RunID)
	if err != nil {
		return nil, err
	}
	if run.Status != model.AgentRunStatusPending {
		return nil, ErrReviewSessionRunConflict
	}

	sessionID, _, err := reviewRunReferences(run)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		sessionID,
		true,
	)
	if err != nil {
		return nil, err
	}
	if isReviewSessionTerminal(session.Status) {
		return nil, ErrReviewSessionInvalidState
	}

	status := runStatusAfterReviewStart(run.Mode)

	run, err = updateReviewRunStateTx(ctx, tx, `
		UPDATE agent_runs
		SET
			status = 'running',
			started_at = $2,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status = 'pending'
		RETURNING `+agentRunColumns, run.ID, input.StartedAt)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, ErrReviewSessionRunConflict
	}

	session, err = updateReviewSessionTx(ctx, tx, `
		UPDATE review_sessions
		SET
			status = $2,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
		RETURNING `+reviewSessionColumns, session.ID, status)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, ErrReviewSessionInvalidState
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// SaveGeneratedQuestion 把模型生成的题目写进复习聚合。
//
// 题目消息、题目行、会话状态和出题运行在同一个事务里推进：任何一步失败都
// 整体回滚，不会留下"有题目没有消息"或"题目已生成但运行还没结束"的中间
// 状态。标准答案和评分规则只写进 review_items 的隐藏字段，不进入消息。
func (r *ReviewSessionRepository) SaveGeneratedQuestion(
	ctx context.Context,
	input SaveGeneratedQuestionInput,
) (*ReviewSessionState, error) {
	if err := validateSaveGeneratedQuestionInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	state, err := saveGeneratedQuestionTx(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// saveGeneratedQuestionTx 在调用方事务里落库一道生成出来的题目。
func saveGeneratedQuestionTx(
	ctx context.Context,
	tx pgx.Tx,
	input SaveGeneratedQuestionInput,
) (*ReviewSessionState, error) {
	run, err := lockReviewRunTx(ctx, tx, input.UserID, input.RunID)
	if err != nil {
		return nil, err
	}
	if run.Mode != model.AgentRunModeReviewGenerate {
		return nil, ErrReviewSessionRunConflict
	}
	if !isReviewRunWritable(run.Status) {
		return nil, ErrReviewSessionRunConflict
	}

	sessionID, itemID, err := reviewRunReferences(run)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		sessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	item, err := lockReviewItemTx(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	if item.Status != model.ReviewItemStatusPendingGeneration {
		return nil, ErrReviewSessionInvalidState
	}
	if item.QuestionMessageID == nil {
		return nil, ErrReviewSessionInvalidState
	}

	if _, err := updateReviewMessageContentTx(
		ctx,
		tx,
		*item.QuestionMessageID,
		input.Question,
	); err != nil {
		return nil, err
	}

	if _, err := updateReviewItemTx(ctx, tx, `
		UPDATE review_items
		SET
			status = $2,
			difficulty = $3,
			question_snapshot = $4,
			standard_answer = $5,
			grading_rules = $6::jsonb,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status = 'pending_generation'
		RETURNING `+reviewItemColumns,
		item.ID,
		model.ReviewItemStatusAwaitingAnswer,
		input.Difficulty,
		input.Question,
		input.StandardAnswer,
		input.GradingRules,
	); err != nil {
		return nil, err
	}

	session, err = updateReviewSessionTx(ctx, tx, `
		UPDATE review_sessions
		SET
			status = $2,
			item_count = GREATEST(item_count, $3),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
		RETURNING `+reviewSessionColumns,
		session.ID,
		model.ReviewSessionStatusAwaitingAnswer,
		item.Ordinal,
	)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, ErrReviewSessionInvalidState
	}

	if err := finishReviewRunTx(
		ctx,
		tx,
		run,
		input.CompletedAt,
	); err != nil {
		return nil, err
	}

	return reviewSessionStateTx(ctx, tx, session)
}

// SubmitAnswer 提交一道题的正式答案，并创建评价运行。
//
// 一道题只有一次正式作答：会话行在事务里加锁，题目行用状态条件更新，重复
// 新编号或不同事实返回 ErrReviewSessionAnswerConflict；同编号同事实只读回。
// 学生消息、反馈占位、题目状态、
// 会话状态和评价运行在同一个事务里写入。
func (r *ReviewSessionRepository) SubmitAnswer(
	ctx context.Context,
	input SubmitReviewAnswerInput,
) (*ReviewSessionState, error) {
	if err := validateSubmitReviewAnswerInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		input.SessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	// Check the immutable request/answer facts before mutable session status.
	// Holding the owned session row serializes first submission and exact replay.
	previous, lookupErr := getReviewRunByRequestID(ctx, tx, input.RequestID)
	if lookupErr != nil && !errors.Is(lookupErr, ErrReviewSessionNotFound) {
		return nil, lookupErr
	}
	if previous != nil {
		if previous.Mode != model.AgentRunModeReviewEvaluate ||
			previous.ReviewSessionID == nil || *previous.ReviewSessionID != session.ID ||
			previous.ReviewItemID == nil || previous.ConversationID != session.ConversationID ||
			(input.ItemID != "" && input.ItemID != *previous.ReviewItemID) {
			return nil, ErrReviewSessionAnswerConflict
		}
		replayedItem, err := getReviewItemTx(ctx, tx, *previous.ReviewItemID)
		if err != nil {
			return nil, err
		}
		if replayedItem.ReviewSessionID != session.ID || replayedItem.AnswerMessageID == nil {
			return nil, ErrReviewSessionAnswerConflict
		}
		state, err := reviewSessionStateTx(ctx, tx, session)
		if err != nil {
			return nil, err
		}
		matches := false
		for _, message := range state.Messages {
			if message.ID == *replayedItem.AnswerMessageID &&
				message.ConversationID == session.ConversationID && message.Role == model.MessageRoleUser &&
				message.Status == model.MessageStatusCompleted && message.Content == input.Answer {
				matches = true
			}
		}
		if !matches {
			if session.Status != model.ReviewSessionStatusAwaitingAnswer &&
				session.Status != model.ReviewSessionStatusEvaluating {
				return nil, ErrReviewSessionInvalidState
			}
			return nil, ErrReviewSessionAnswerConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return state, nil
	}

	switch session.Status {
	case model.ReviewSessionStatusAwaitingAnswer:
	case model.ReviewSessionStatusEvaluating:
		// 第一次提交已经把会话推进到评价中：这就是"已经答过"的稳定信号。
		return nil, ErrReviewSessionAnswerConflict
	default:
		return nil, ErrReviewSessionInvalidState
	}

	item, err := getCurrentReviewItemTx(
		ctx,
		tx,
		session.ID,
		model.ReviewItemStatusAwaitingAnswer,
		true,
	)
	if err != nil {
		return nil, err
	}
	if input.ItemID != "" && input.ItemID != item.ID {
		return nil, ErrReviewSessionAnswerConflict
	}

	firstSequence, err := allocateReviewMessageSequences(
		ctx,
		tx,
		session.ConversationID,
		input.UserID,
		2,
	)
	if err != nil {
		return nil, err
	}

	answerMessage, err := insertReviewMessageTx(
		ctx,
		tx,
		session.ConversationID,
		firstSequence,
		model.MessageRoleUser,
		input.Answer,
		model.MessageStatusCompleted,
	)
	if err != nil {
		return nil, err
	}

	feedbackMessage, err := insertReviewMessageTx(
		ctx,
		tx,
		session.ConversationID,
		firstSequence+1,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return nil, err
	}

	item, err = updateReviewItemTx(ctx, tx, `
		UPDATE review_items
		SET
			status = $3,
			answer_message_id = $2,
			feedback_message_id = $4,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status = 'awaiting_answer'
		RETURNING `+reviewItemColumns,
		item.ID,
		answerMessage.ID,
		model.ReviewItemStatusPendingEvaluation,
		feedbackMessage.ID,
	)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, ErrReviewSessionAnswerConflict
	}

	if _, err := insertReviewRunTx(
		ctx,
		tx,
		session.ConversationID,
		input.RequestID,
		model.AgentRunModeReviewEvaluate,
		session.ID,
		item.ID,
		nil,
	); err != nil {
		return nil, err
	}

	session, err = updateReviewSessionTx(ctx, tx, `
		UPDATE review_sessions
		SET
			status = $2,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
		RETURNING `+reviewSessionColumns,
		session.ID,
		model.ReviewSessionStatusEvaluating,
	)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, ErrReviewSessionInvalidState
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// SaveEvaluation 写入一次评价结果，并可选追加下一题或结算整场复习。
//
// 反馈消息、题目结论、会话状态、可选的新题占位与新的出题运行、以及运行收尾
// 全部在同一个事务里完成：评价成功之后才可能出现下一题，或整场结论。
func (r *ReviewSessionRepository) SaveEvaluation(
	ctx context.Context,
	input SaveEvaluationInput,
) (*ReviewSessionState, error) {
	if err := validateSaveEvaluationInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	run, err := lockReviewRunTx(ctx, tx, input.UserID, input.RunID)
	if err != nil {
		return nil, err
	}
	if run.Mode != model.AgentRunModeReviewEvaluate {
		return nil, ErrReviewSessionRunConflict
	}
	if !isReviewRunWritable(run.Status) {
		return nil, ErrReviewSessionRunConflict
	}

	sessionID, itemID, err := reviewRunReferences(run)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		sessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	item, err := lockReviewItemTx(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	if item.Status != model.ReviewItemStatusPendingEvaluation {
		return nil, ErrReviewSessionInvalidState
	}
	if item.FeedbackMessageID == nil {
		return nil, ErrReviewSessionInvalidState
	}

	evaluation := input.Evaluation

	if _, err := updateReviewMessageContentTx(
		ctx,
		tx,
		*item.FeedbackMessageID,
		evaluation.Feedback,
	); err != nil {
		return nil, err
	}

	if _, err := updateReviewItemTx(ctx, tx, `
		UPDATE review_items
		SET
			status = $2,
			evaluation_result = $3,
			evaluation_confidence = $4,
			evaluation_reason = $5,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status = 'pending_evaluation'
		RETURNING `+reviewItemColumns,
		item.ID,
		evaluation.ItemStatus,
		evaluation.Result,
		evaluation.Confidence,
		nullableReviewText(evaluation.Reason),
	); err != nil {
		return nil, err
	}

	// 评价运行必须先收尾再决定下一步：数据库保证同一场复习最多一条活跃运行
	// （pending/running），下一题的出题运行要在这次评价结束之后才能插入。
	if err := finishReviewRunTx(
		ctx,
		tx,
		run,
		evaluation.CompletedAt,
	); err != nil {
		return nil, err
	}

	sessionStatus := model.ReviewSessionStatusAwaitingSelfAssessment

	if evaluation.ItemStatus == model.ReviewItemStatusCompleted {
		switch {
		case evaluation.NextItem != nil:
			if err := appendNextReviewItemTx(
				ctx,
				tx,
				input.UserID,
				session,
				item,
				*evaluation.NextItem,
			); err != nil {
				return nil, err
			}

			sessionStatus = model.ReviewSessionStatusGenerating
		case evaluation.Completion != nil:
			session, err = completeReviewSessionTx(
				ctx,
				tx,
				session,
				*evaluation.Completion,
			)
			if err != nil {
				return nil, err
			}

			sessionStatus = model.ReviewSessionStatusCompleted
		}
	}

	if sessionStatus != model.ReviewSessionStatusCompleted {
		session, err = updateReviewSessionTx(ctx, tx, `
			UPDATE review_sessions
			SET
				status = $2,
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
			RETURNING `+reviewSessionColumns,
			session.ID,
			sessionStatus,
		)
		if err != nil {
			return nil, err
		}
		if session == nil {
			return nil, ErrReviewSessionInvalidState
		}
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// SaveSelfAssessment 写入学生自评并结算整场复习。
//
// 自评只发生在评价低置信度之后：题目进入 completed，会话按服务层给出的结论
// 结算，result_source 由调用方标记为 self_assessment。
func (r *ReviewSessionRepository) SaveSelfAssessment(
	ctx context.Context,
	input SaveSelfAssessmentInput,
) (*ReviewSessionState, error) {
	if err := validateSaveSelfAssessmentInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		input.SessionID,
		true,
	)
	if err != nil {
		return nil, err
	}
	if session.Status != model.ReviewSessionStatusAwaitingSelfAssessment {
		return nil, ErrReviewSessionInvalidState
	}

	item, err := getCurrentReviewItemTx(
		ctx,
		tx,
		session.ID,
		model.ReviewItemStatusAwaitingSelfAssessment,
		true,
	)
	if err != nil {
		return nil, err
	}

	if _, err := updateReviewItemTx(ctx, tx, `
		UPDATE review_items
		SET
			status = $2,
			self_assessment = $3,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status = 'awaiting_self_assessment'
		RETURNING `+reviewItemColumns,
		item.ID,
		model.ReviewItemStatusCompleted,
		input.SelfAssessment,
	); err != nil {
		return nil, err
	}

	// 自评结算的来源只有一个答案：仓储写死它，调用方不需要（也不允许）把
	// 结论来源写成模型判断。
	completion := input.Completion
	completion.ResultSource = model.ReviewSessionResultSourceSelfAssessment

	if session, err = completeReviewSessionTx(
		ctx,
		tx,
		session,
		completion,
	); err != nil {
		return nil, err
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// Cancel 取消一场复习。
//
// 会话进入终态 cancelled，未完成的题目进入 failed，活跃运行进入 cancelled，
// 数据库的位置随即释放，学生可以马上开始下一场。重复取消返回当前状态，不报错。
func (r *ReviewSessionRepository) Cancel(
	ctx context.Context,
	input CancelReviewSessionInput,
) (*ReviewSessionState, error) {
	if err := requireReviewIdentifiers(input.UserID, input.SessionID); err != nil {
		return nil, err
	}
	if input.CancelledAt.IsZero() {
		return nil, ErrReviewSessionInvalidInput
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		input.SessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	switch session.Status {
	case model.ReviewSessionStatusCancelled:
		state, err := reviewSessionStateTx(ctx, tx, session)
		if err != nil {
			return nil, err
		}

		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}

		return state, nil
	case model.ReviewSessionStatusCompleted, model.ReviewSessionStatusFailed:
		return nil, ErrReviewSessionInvalidState
	}

	if session, err = updateReviewSessionTx(ctx, tx, `
		UPDATE review_sessions
		SET
			status = $2,
			finished_at = GREATEST($3, created_at),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$3,
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status NOT IN ('completed', 'failed', 'cancelled')
		RETURNING `+reviewSessionColumns,
		session.ID,
		model.ReviewSessionStatusCancelled,
		input.CancelledAt,
	); err != nil {
		return nil, err
	}
	if session == nil {
		return nil, ErrReviewSessionInvalidState
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE review_items
		SET
			status = 'failed',
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE review_session_id = $1::uuid
			AND status NOT IN ('completed', 'failed')
		`,
		session.ID,
	); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE agent_runs
		SET
			status = 'cancelled',
			finished_at = GREATEST(
				$2,
				COALESCE(started_at, created_at)
			),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$2,
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE review_session_id = $1::uuid
			AND status IN ('pending', 'running')
		`,
		session.ID,
		input.CancelledAt,
	); err != nil {
		return nil, err
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// FailRun 把一条复习运行标记为失败。
//
// Retryable 为真时会话与题目进入 retryable_failed，学生可以显式重试；为假时
// 整场复习以 failed 结束。失败总是留痕：运行的错误码与错误信息写进运行表，
// 已经提交的答案不会被删除。
func (r *ReviewSessionRepository) FailRun(
	ctx context.Context,
	input FailReviewRunInput,
) (*ReviewSessionState, error) {
	if err := validateFailReviewRunInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	run, err := lockReviewRunTx(ctx, tx, input.UserID, input.RunID)
	if err != nil {
		return nil, err
	}
	if !isReviewRunWritable(run.Status) {
		return nil, ErrReviewSessionRunConflict
	}

	sessionID, itemID, err := reviewRunReferences(run)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		sessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	item, err := lockReviewItemTx(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}

	itemStatus := model.ReviewItemStatusFailed
	sessionStatus := model.ReviewSessionStatusFailed

	if input.Retryable {
		itemStatus = model.ReviewItemStatusRetryableFailed
		sessionStatus = model.ReviewSessionStatusRetryableFailed
	}

	_, err = updateReviewRunStateTx(ctx, tx, `
		UPDATE agent_runs
		SET
			status = 'failed',
			started_at = COALESCE(
				started_at,
				GREATEST($2, created_at)
			),
			finished_at = GREATEST(
				$2,
				COALESCE(started_at, created_at)
			),
			error_code = $3,
			error_message = $4,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$2,
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status IN ('pending', 'running')
		RETURNING `+agentRunColumns,
		run.ID,
		input.FailedAt,
		input.ErrorCode,
		input.ErrorMessage,
	)
	if err != nil {
		return nil, err
	}

	if item.Status != model.ReviewItemStatusCompleted {
		_, err = updateReviewItemTx(ctx, tx, `
			UPDATE review_items
			SET
				status = $2,
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status NOT IN ('completed', 'failed')
			RETURNING `+reviewItemColumns,
			item.ID,
			itemStatus,
		)
		if err != nil {
			return nil, err
		}
	}

	if !isReviewSessionTerminal(session.Status) {
		// 不可重试的失败是整场复习的终态，要留结束时间；可重试的失败不算
		// 结束，finished_at 保持为空。
		var finishedAt any

		if !input.Retryable {
			finishedAt = input.FailedAt
		}

		session, err = updateReviewSessionTx(ctx, tx, `
			UPDATE review_sessions
			SET
				status = $2,
				finished_at = CASE
					WHEN $3::timestamptz IS NULL THEN finished_at
					ELSE GREATEST($3::timestamptz, created_at)
				END,
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					$3::timestamptz,
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status NOT IN ('completed', 'failed', 'cancelled')
			RETURNING `+reviewSessionColumns,
			session.ID,
			sessionStatus,
			finishedAt,
		)
		if err != nil {
			return nil, err
		}
		if session == nil {
			return nil, ErrReviewSessionInvalidState
		}
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// RetryRun 为一条失败运行创建显式重试子运行。
//
// 同一次失败最多有一个子运行：已经存在子运行时直接返回当前状态，不重复创建。
// 重试沿用父运行的 mode、复习会话与题目，并把题目和会话退回可执行的状态。
func (r *ReviewSessionRepository) RetryRun(
	ctx context.Context,
	input RetryReviewRunInput,
) (*ReviewSessionState, error) {
	if err := validateRetryReviewRunInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	parent, err := lockReviewRunTx(ctx, tx, input.UserID, input.RunID)
	if err != nil {
		return nil, err
	}
	// 可重试的死亡有两种：模型跑失败，以及被超时回收时从未开始的取消。学生
	// 主动取消整场复习时运行同样是 cancelled，但那种情况的会话已经是终态，
	// 会被下面的会话状态检查挡住。
	if parent.Status != model.AgentRunStatusFailed &&
		parent.Status != model.AgentRunStatusCancelled {
		return nil, ErrReviewSessionRunConflict
	}

	sessionID, itemID, err := reviewRunReferences(parent)
	if err != nil {
		return nil, err
	}

	session, err := getReviewSessionTx(
		ctx,
		tx,
		input.UserID,
		sessionID,
		true,
	)
	if err != nil {
		return nil, err
	}

	// 同一次失败已经有子运行就直接返回当前状态：重复点击重试不再新建运行，
	// 也不再要求会话停在 retryable_failed。
	child, err := getReviewRetryChildTx(ctx, tx, parent.ID)
	if err != nil {
		return nil, err
	}

	if child == nil {
		if session.Status != model.ReviewSessionStatusRetryableFailed {
			return nil, ErrReviewSessionInvalidState
		}

		child, err = insertReviewRunTx(
			ctx,
			tx,
			parent.ConversationID,
			input.RequestID,
			parent.Mode,
			session.ID,
			itemID,
			&parent.ID,
		)
		if err != nil {
			return nil, err
		}

		item, err := lockReviewItemTx(ctx, tx, itemID)
		if err != nil {
			return nil, err
		}

		itemStatus := model.ReviewItemStatusPendingGeneration
		sessionStatus := model.ReviewSessionStatusPending

		if parent.Mode == model.AgentRunModeReviewEvaluate {
			itemStatus = model.ReviewItemStatusPendingEvaluation
			sessionStatus = model.ReviewSessionStatusEvaluating
		}

		_, err = updateReviewItemTx(ctx, tx, `
			UPDATE review_items
			SET
				status = $2,
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status = 'retryable_failed'
			RETURNING `+reviewItemColumns,
			item.ID,
			itemStatus,
		)
		if err != nil {
			return nil, err
		}

		session, err = updateReviewSessionTx(ctx, tx, `
			UPDATE review_sessions
			SET
				status = $2,
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status = 'retryable_failed'
			RETURNING `+reviewSessionColumns,
			session.ID,
			sessionStatus,
		)
		if err != nil {
			return nil, err
		}
		if session == nil {
			return nil, ErrReviewSessionInvalidState
		}
	}

	state, err := reviewSessionStateTx(ctx, tx, session)
	if err != nil {
		return nil, err
	}

	state.ActiveRun = child

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return state, nil
}

// RecoverStaleRuns 回收卡住的复习运行，返回回收条数。
//
// 清理任务按固定间隔调用：更新时间早于截止时间的活跃运行会被终结，从未开始
// 的运行记为 cancelled，已经开始但没跑完的运行记为 failed。无论哪一种，会话
// 与题目都进入 retryable_failed，学生可以显式重试或取消；重复执行对已经终结
// 的运行不再产生写入，因此是幂等的。
func (r *ReviewSessionRepository) RecoverStaleRuns(
	ctx context.Context,
	input RecoverStaleReviewRunsInput,
) (int64, error) {
	if input.Cutoff.IsZero() || input.RecoveredAt.IsZero() {
		return 0, ErrReviewSessionInvalidInput
	}
	if input.Limit < 1 {
		return 0, ErrReviewSessionInvalidInput
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	rows, err := tx.Query(
		ctx,
		`
		WITH stale AS (
			SELECT
				run.id,
				run.status,
				run.review_session_id,
				run.review_item_id
			FROM agent_runs AS run
			WHERE run.mode IN ('review_generate', 'review_evaluate')
				AND run.status IN ('pending', 'running')
				AND run.updated_at <= $1
			ORDER BY run.updated_at, run.id
			LIMIT $2
			FOR UPDATE OF run SKIP LOCKED
		)
		UPDATE agent_runs AS run
		SET
			status = CASE
				WHEN stale.status = 'running' THEN 'failed'
				ELSE 'cancelled'
			END,
			finished_at = GREATEST(
				$3,
				COALESCE(run.started_at, run.created_at)
			),
			error_code = CASE
				WHEN stale.status = 'running' THEN $4
				ELSE NULL
			END,
			error_message = CASE
				WHEN stale.status = 'running' THEN $5
				ELSE NULL
			END,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$3,
				updated_at + INTERVAL '1 microsecond'
			)
		FROM stale
		WHERE run.id = stale.id
		RETURNING
			run.review_session_id::text,
			run.review_item_id::text
		`,
		input.Cutoff,
		input.Limit,
		input.RecoveredAt,
		reviewRunTimeoutErrorCode,
		reviewRunTimeoutMessage,
	)
	if err != nil {
		return 0, err
	}

	type staleRun struct {
		sessionID string
		itemID    string
	}

	stale := make([]staleRun, 0, input.Limit)

	for rows.Next() {
		var entry staleRun

		if err := rows.Scan(
			&entry.sessionID,
			&entry.itemID,
		); err != nil {
			rows.Close()

			return 0, err
		}

		stale = append(stale, entry)
	}

	if err := rows.Err(); err != nil {
		rows.Close()

		return 0, err
	}

	rows.Close()

	for _, entry := range stale {
		sessionID := entry.sessionID
		itemID := entry.itemID

		if _, err := tx.Exec(
			ctx,
			`
			UPDATE review_items
			SET
				status = 'retryable_failed',
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status NOT IN ('completed', 'failed')
			`,
			itemID,
		); err != nil {
			return 0, err
		}

		if _, err := tx.Exec(
			ctx,
			`
			UPDATE review_sessions
			SET
				status = 'retryable_failed',
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status NOT IN ('completed', 'failed', 'cancelled')
			`,
			sessionID,
		); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}

	return int64(len(stale)), nil
}

// completeReviewSessionTx 在调用方事务里结算整场复习。
//
// 会话结论、复习计划的新阶段与下次时间、一条来源为 review 的汇总学习事件和
// 唯一的待向量化任务必须一起可见：任何一步失败都整体回滚，不会留下"结论写了
// 但计划没推进"或"事件写了但没有向量任务"的半成品。
func completeReviewSessionTx(
	ctx context.Context,
	tx pgx.Tx,
	session *model.ReviewSession,
	completion ReviewSessionCompletion,
) (*model.ReviewSession, error) {
	if err := validateReviewSessionCompletion(session, completion); err != nil {
		return nil, err
	}

	// 冻结文档第 24 节的第 1 步：先锁住复习计划。结算会改写计划的阶段和
	// 下次复习时间，自评、负向事件收紧、暂停或延后不能在这中间插进来改排期。
	plan, err := getReviewPlan(
		ctx,
		tx,
		session.UserID,
		session.ReviewPlanID,
		true,
	)
	if err != nil {
		return nil, err
	}

	nextStage, nextReviewAt, err := reviewSettlementSchedule(session, completion)
	if err != nil {
		return nil, err
	}

	items, err := listReviewItemsTx(ctx, tx, session.ID)
	if err != nil {
		return nil, err
	}

	point, err := getReviewKnowledgePointTx(ctx, tx, plan.KnowledgePointID)
	if err != nil {
		return nil, err
	}

	// 先写汇总事件再写计划：计划要指向这次结算的触发事件，顺序反了就只能在
	// 事件落库后再补一次计划更新。冻结文档第 24 节要求的是同一事务内的原子
	// 顺序，这两步谁先谁后不影响"只写一条汇总事件"。
	//
	// 事件不带向量：Embedding 只由后台任务在事务之外补齐，持有事务期间不调用
	// 外部服务。
	_, event, err := insertLearningEventInTx(
		ctx,
		tx,
		reviewSettlementEvent(session, plan, point, items, completion),
		model.LearningEventStatusActive,
		&point.ID,
		nil,
	)
	if err != nil {
		return nil, err
	}
	if _, err := enqueueLearningEventEmbeddingJobInTx(ctx, tx, event.ID); err != nil {
		return nil, err
	}

	if err := updateReviewPlanScheduleTx(
		ctx,
		tx,
		plan.ID,
		nextStage,
		nextReviewAt,
		completion.FinishedAt,
		event.ID,
	); err != nil {
		return nil, err
	}

	updated, err := updateReviewSessionTx(ctx, tx, `
		UPDATE review_sessions
		SET
			status = $2,
			result = $3,
			result_source = $4,
			confidence = $5,
			finished_at = GREATEST($6, created_at),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$6,
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status NOT IN ('completed', 'failed', 'cancelled')
		RETURNING `+reviewSessionColumns,
		session.ID,
		model.ReviewSessionStatusCompleted,
		completion.Result,
		completion.ResultSource,
		completion.Confidence,
		completion.FinishedAt,
	)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, ErrReviewSessionInvalidState
	}

	return updated, nil
}

// reviewSettlementEventType 是复习汇总学习事件的事件类型。
//
// 一场复习只结算一次，类型里不掺结果、时间或版本：来源幂等键是"用户 + 来源
// 类型 + 来源编号 + 事件类型 + 知识点"，固定类型才让"一场复习最多一条汇总
// 事件"在数据库层成立。整场结论通过证据方向、强度和摘要表达。
const reviewSettlementEventType = "review_summary"

// reviewSettlementSchedule 按冻结文档第 11 节算出结算后的阶段与下次复习时间。
//
// 两种结算走两张矩阵：模型给出的结论按 passed/partial/failed 的整档周期推进，
// 学生自评出的结论按"已掌握/需要复习"的自评周期推进——自评只能把 S0 提到 S1，
// S1～S4 保持原阶段并在 7 天内验证，不能借自评跳档。阶段起点是会话开始时的
// 阶段，间隔从结算时间起算，客户端提供的时间不进入排期。
func reviewSettlementSchedule(
	session *model.ReviewSession,
	completion ReviewSessionCompletion,
) (int, time.Time, error) {
	var (
		stage    int
		interval time.Duration
		ok       bool
	)
	if completion.ResultSource == model.ReviewSessionResultSourceSelfAssessment {
		stage, interval, ok = model.NextReviewDecisionSchedule(
			session.StartStage,
			reviewSelfAssessmentDecision(completion.Result),
		)
	} else {
		stage, interval, ok = model.NextReviewSchedule(
			session.StartStage,
			completion.Result,
		)
	}
	if !ok {
		return 0, time.Time{}, ErrReviewSessionInvalidInput
	}

	return stage, completion.FinishedAt.Add(interval), nil
}

// reviewSelfAssessmentDecision 把整场结论还原成学生自评判断。
//
// 自评只有"已经掌握"和"需要复习"两种判断，会话只存 passed/partial/failed：
// 只有 passed 代表学生判断已经掌握，其余都按需要复习处理，回到 S0 并在 1 天后
// 补测。
func reviewSelfAssessmentDecision(result string) string {
	if result == model.ReviewSessionResultPassed {
		return model.ReviewDecisionMastered
	}

	return model.ReviewDecisionNeedsReview
}

// reviewSettlementEvent 构造一场复习的汇总学习事件。
//
// 事件由 Go 直接构造，不经过 Python，也不交给 G7 主线/旁路的事件提取器：
// 来源类型固定 review、来源编号固定为复习会话编号、知识点取计划的规范知识点
// （规范编号与文本快照一起写入）、事件类型固定，因此重复结算不可能写出第二条
// 汇总事件。题目级证据留在 review_items，不在这里堆砌。
func reviewSettlementEvent(
	session *model.ReviewSession,
	plan *model.ReviewPlan,
	point *model.KnowledgePoint,
	items []model.ReviewItem,
	completion ReviewSessionCompletion,
) model.LearningEvent {
	passed, partial, failed := countReviewItemResults(items)
	direction, strength := reviewSettlementEvidence(completion.Result)

	// 自评结论没有模型置信度：学生自己的判断是确定的，记 1。数据库要求
	// confidence 非空且落在 0～1。
	confidence := 1.0
	if completion.Confidence != nil {
		confidence = *completion.Confidence
	}

	conversationID := session.ConversationID

	return model.LearningEvent{
		UserID:              session.UserID,
		Subject:             &point.Subject,
		EducationStage:      &point.EducationStage,
		KnowledgePointKey:   point.CanonicalKey,
		KnowledgePointLabel: point.DisplayName,
		KnowledgePointID:    &point.ID,
		EventType:           reviewSettlementEventType,
		EvidenceDirection:   direction,
		EvidenceStrength:    strength,
		Confidence:          confidence,
		Summary: reviewSettlementSummary(
			point,
			completion.Result,
			passed,
			partial,
			failed,
		),
		SourceType:     model.LearningEventSourceReview,
		SourceID:       session.ID,
		ConversationID: &conversationID,
		Status:         model.LearningEventStatusActive,
		OccurredAt:     completion.FinishedAt,
	}
}

// reviewSettlementEvidence 把整场结论折算成证据方向与强度。
//
// 结论是负向时强度可以给 high：复习事件不会自动收紧复习计划，收紧只认主线与
// 旁路来源，所以这里不需要为副作用压低强度。
func reviewSettlementEvidence(result string) (string, string) {
	switch result {
	case model.ReviewSessionResultPassed:
		return model.LearningEventEvidenceDirectionPositive,
			model.LearningEventEvidenceStrengthHigh

	case model.ReviewSessionResultPartial:
		return model.LearningEventEvidenceDirectionNeutral,
			model.LearningEventEvidenceStrengthMedium

	default:
		return model.LearningEventEvidenceDirectionNegative,
			model.LearningEventEvidenceStrengthHigh
	}
}

// reviewSettlementSummary 拼出学生可读的复习结论摘要。
func reviewSettlementSummary(
	point *model.KnowledgePoint,
	result string,
	passed int,
	partial int,
	failed int,
) string {
	label := "未通过"
	switch result {
	case model.ReviewSessionResultPassed:
		label = "通过"
	case model.ReviewSessionResultPartial:
		label = "部分掌握"
	}

	return fmt.Sprintf(
		"复习完成：知识点「%s」共 %d 道题，%d 道通过、%d 道部分掌握、%d 道未通过，整场结论为%s。",
		point.DisplayName,
		passed+partial+failed,
		passed,
		partial,
		failed,
		label,
	)
}

// countReviewItemResults 按题号统计已完成题目的三种结论。
func countReviewItemResults(items []model.ReviewItem) (int, int, int) {
	var passed, partial, failed int
	for index := range items {
		if items[index].EvaluationResult == nil {
			continue
		}
		switch *items[index].EvaluationResult {
		case model.ReviewSessionResultPassed:
			passed++
		case model.ReviewSessionResultPartial:
			partial++
		default:
			failed++
		}
	}

	return passed, partial, failed
}

// updateReviewPlanScheduleTx 在结算事务里推进复习计划的阶段与下次复习时间。
//
// 只改排期字段：状态保持原样（暂停的计划不会因为一次复习被自动恢复），软删除
// 时间不动。last_reviewed_at 记录成功结算的服务器时间，触发事件指向这次结算
// 写出的汇总事件，计划为什么变过因此可以回溯。
//
// updated_at 同时取结算时间：数据库要求 last_reviewed_at 落在 created_at 与
// updated_at 之间，服务端时钟与数据库时钟略有偏差时不能只依赖 NOW()。
func updateReviewPlanScheduleTx(
	ctx context.Context,
	tx pgx.Tx,
	planID string,
	stage int,
	nextReviewAt time.Time,
	reviewedAt time.Time,
	eventID string,
) error {
	const query = `
		UPDATE review_plans
		SET
			stage = $2,
			next_review_at = $3,
			last_reviewed_at = $4,
			latest_trigger_learning_event_id = $5::uuid,
			version = version + 1,
			updated_at = GREATEST(NOW(), $4, updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND deleted_at IS NULL
	`

	result, err := tx.Exec(
		ctx,
		query,
		planID,
		stage,
		nextReviewAt,
		reviewedAt,
		eventID,
	)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrReviewPlanNotFound
	}

	return nil
}

// appendNextReviewItemTx 在评价成功的事务里创建下一题占位和它的出题运行。
//
// 只有正式出过的题才计入 item_count：这里只建占位，题数在题目真正生成时由
// SaveGeneratedQuestion 推进，所以整场复习最多三题。
func appendNextReviewItemTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	session *model.ReviewSession,
	previous *model.ReviewItem,
	next NextReviewItemInput,
) error {
	ordinal := previous.Ordinal + 1
	if !model.ReviewItemOrdinalInRange(ordinal) {
		return ErrReviewSessionInvalidState
	}

	sequence, err := allocateReviewMessageSequences(
		ctx,
		tx,
		session.ConversationID,
		userID,
		1,
	)
	if err != nil {
		return err
	}

	questionMessage, err := insertReviewMessageTx(
		ctx,
		tx,
		session.ConversationID,
		sequence,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return err
	}

	item, err := insertReviewItemTx(
		ctx,
		tx,
		session.ID,
		ordinal,
		next.Difficulty,
		questionMessage.ID,
	)
	if err != nil {
		if isReviewUniqueViolation(err, reviewItemOrdinalIndexName) {
			return ErrReviewSessionInvalidState
		}

		return err
	}

	if _, err := insertReviewRunTx(
		ctx,
		tx,
		session.ConversationID,
		next.RequestID,
		model.AgentRunModeReviewGenerate,
		session.ID,
		item.ID,
		nil,
	); err != nil {
		return err
	}

	return nil
}

// reviewRunReferences 返回一条复习运行的会话与题目编号。
//
// 复习模式的 mode 引用约束保证两个引用同时齐全，这里把它们取出来，顺便把
// "引用缺失"这类脏数据收敛成稳定错误。
func reviewRunReferences(run *model.AgentRun) (string, string, error) {
	if run.ReviewSessionID == nil || run.ReviewItemID == nil {
		return "", "", ErrReviewSessionRunConflict
	}

	return *run.ReviewSessionID, *run.ReviewItemID, nil
}

// getReviewSessionTx 读取一场属于当前学生的复习，可选加行锁。
func getReviewSessionTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	userID string,
	sessionID string,
	lock bool,
) (*model.ReviewSession, error) {
	query := `
		SELECT ` + reviewSessionColumns + `
		FROM review_sessions
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND deleted_at IS NULL
	`
	if lock {
		query += " FOR UPDATE"
	}

	session, err := scanReviewSession(
		queryer.QueryRow(
			ctx,
			query,
			sessionID,
			userID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	return session, nil
}

// getOpenReviewSession 读取当前学生未结束的复习，可选加行锁；没有时返回 nil。
func getOpenReviewSession(
	ctx context.Context,
	queryer reviewSessionQueryer,
	userID string,
	lock bool,
) (*model.ReviewSession, error) {
	query := `
		SELECT ` + reviewSessionColumns + `
		FROM review_sessions
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND status NOT IN ('completed', 'failed', 'cancelled')
	`
	if lock {
		query += " FOR UPDATE"
	}

	session, err := scanReviewSession(
		queryer.QueryRow(
			ctx,
			query,
			userID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return session, nil
}

// getReviewItemTx 读取一道题。
func getReviewItemTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	itemID string,
) (*model.ReviewItem, error) {
	item, err := scanReviewItem(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+reviewItemColumns+`
			FROM review_items
			WHERE id = $1::uuid
			`,
			itemID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	return item, nil
}

// lockReviewItemTx 读取并锁定一道题。
func lockReviewItemTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	itemID string,
) (*model.ReviewItem, error) {
	item, err := scanReviewItem(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+reviewItemColumns+`
			FROM review_items
			WHERE id = $1::uuid
			FOR UPDATE
			`,
			itemID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	return item, nil
}

// getCurrentReviewItemTx 读取当前题，可以要求它必须处于某个状态。
func getCurrentReviewItemTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	sessionID string,
	status string,
	lock bool,
) (*model.ReviewItem, error) {
	query := `
		SELECT ` + reviewItemColumns + `
		FROM review_items
		WHERE review_session_id = $1::uuid
			AND status = $2
		ORDER BY ordinal DESC
		LIMIT 1
	`
	if lock {
		query += " FOR UPDATE"
	}

	item, err := scanReviewItem(
		queryer.QueryRow(
			ctx,
			query,
			sessionID,
			status,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionInvalidState
	}
	if err != nil {
		return nil, err
	}

	return item, nil
}

// listReviewItemsTx 按题号升序读出这场复习的全部题目。
func listReviewItemsTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	sessionID string,
) ([]model.ReviewItem, error) {
	rows, err := queryer.Query(
		ctx,
		`
		SELECT `+reviewItemColumns+`
		FROM review_items
		WHERE review_session_id = $1::uuid
		ORDER BY ordinal
		`,
		sessionID,
	)
	if err != nil {
		return nil, err
	}

	return scanReviewItemRows(rows)
}

// listReviewMessagesTx 按序号升序读出这场复习的公开消息。
func listReviewMessagesTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	conversationID string,
) ([]model.Message, error) {
	rows, err := queryer.Query(
		ctx,
		`
		SELECT `+reviewMessageColumns+`
		FROM messages
		WHERE conversation_id = $1::uuid
		ORDER BY sequence_number
		`,
		conversationID,
	)
	if err != nil {
		return nil, err
	}

	return scanMessageRows(rows)
}

// getActiveReviewRunTx 读取这场复习当前活跃的运行，没有时返回 nil。
func getActiveReviewRunTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	sessionID string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+agentRunColumns+`
			FROM agent_runs
			WHERE review_session_id = $1::uuid
				AND status IN ('pending', 'running')
			ORDER BY created_at, id
			LIMIT 1
			`,
			sessionID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// getReviewRunByRequestID 按请求编号读取一条复习运行。
func getReviewRunByRequestID(
	ctx context.Context,
	queryer reviewSessionQueryer,
	requestID string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+agentRunColumns+`
			FROM agent_runs
			WHERE request_id = $1
				AND mode IN ('review_generate', 'review_evaluate')
			`,
			requestID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// getReviewRunByRunID 按运行编号读取一条属于当前学生的复习运行（不加行锁）。
func getReviewRunByRunID(
	ctx context.Context,
	queryer reviewSessionQueryer,
	userID string,
	runID string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+agentRunColumns+`
			FROM agent_runs AS run
			WHERE run.id = $1::uuid
				AND run.mode IN ('review_generate', 'review_evaluate')
				AND EXISTS (
					SELECT 1
					FROM review_sessions AS session
					WHERE session.id = run.review_session_id
						AND session.user_id = $2::uuid
						AND session.deleted_at IS NULL
				)
			`,
			runID,
			userID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionNotFound
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// lockReviewRunTx 读取并锁定一条属于当前学生的复习运行。
func lockReviewRunTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	userID string,
	runID string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+agentRunColumns+`
			FROM agent_runs AS run
			WHERE run.id = $1::uuid
				AND run.mode IN ('review_generate', 'review_evaluate')
				AND EXISTS (
					SELECT 1
					FROM review_sessions AS session
					WHERE session.id = run.review_session_id
						AND session.user_id = $2::uuid
						AND session.deleted_at IS NULL
				)
			FOR UPDATE OF run
			`,
			runID,
			userID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionRunConflict
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// getReviewRetryChildTx 读取某次失败已经创建的重试子运行，没有时返回 nil。
func getReviewRetryChildTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	parentRunID string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		queryer.QueryRow(
			ctx,
			`
			SELECT `+agentRunColumns+`
			FROM agent_runs
			WHERE retry_of_run_id = $1::uuid
			ORDER BY created_at, id
			LIMIT 1
			`,
			parentRunID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// getReviewKnowledgePointTx 读取计划对应的知识点。
//
// 规范编号一并读出：结算要按目录里的规范知识点写汇总学习事件，不能只留文本
// 快照，否则目录改名或临时知识点合并会把同一知识点的复习证据拆散。
func getReviewKnowledgePointTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	knowledgePointID string,
) (*model.KnowledgePoint, error) {
	const query = `
		SELECT
			id::text,
			subject,
			education_stage,
			canonical_key,
			display_name
		FROM knowledge_points
		WHERE id = $1::uuid
	`

	var point model.KnowledgePoint

	err := queryer.QueryRow(
		ctx,
		query,
		knowledgePointID,
	).Scan(
		&point.ID,
		&point.Subject,
		&point.EducationStage,
		&point.CanonicalKey,
		&point.DisplayName,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 计划的知识点由外键保证存在，读不到说明数据被并发改写。
		return nil, ErrReviewSessionInvalidState
	}
	if err != nil {
		return nil, err
	}

	return &point, nil
}

// reviewSessionStateTx 读齐一场复习的当前状态。
func reviewSessionStateTx(
	ctx context.Context,
	queryer reviewSessionQueryer,
	session *model.ReviewSession,
) (*ReviewSessionState, error) {
	items, err := listReviewItemsTx(ctx, queryer, session.ID)
	if err != nil {
		return nil, err
	}

	messages, err := listReviewMessagesTx(
		ctx,
		queryer,
		session.ConversationID,
	)
	if err != nil {
		return nil, err
	}

	run, err := getActiveReviewRunTx(ctx, queryer, session.ID)
	if err != nil {
		return nil, err
	}

	state := &ReviewSessionState{
		Session:     *session,
		Items:       items,
		Messages:    messages,
		ActiveRun:   run,
		CurrentItem: currentReviewItem(items),
	}

	return state, nil
}

// insertReviewConversationTx 为一场复习创建独立会话。
//
// 标题用知识点显示名，学科与学段取自知识点：复习运行要按知识点取学习记录，
// 会话上的这两个字段必须与知识点一致，不能沿用普通会话的写法。
func insertReviewConversationTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	point *model.KnowledgePoint,
) (string, error) {
	var conversationID string

	err := tx.QueryRow(
		ctx,
		`
		INSERT INTO conversations (
			user_id,
			title,
			subject,
			education_stage,
			conversation_type
		)
		VALUES ($1::uuid, $2, $3, $4, 'review')
		RETURNING id::text
		`,
		userID,
		point.DisplayName,
		point.Subject,
		point.EducationStage,
	).Scan(&conversationID)
	if err != nil {
		return "", err
	}

	return conversationID, nil
}

// insertReviewSessionTx 创建一场复习会话，起始阶段取计划的当前阶段。
func insertReviewSessionTx(
	ctx context.Context,
	tx pgx.Tx,
	plan *model.ReviewPlan,
	conversationID string,
) (*model.ReviewSession, error) {
	return scanReviewSession(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO review_sessions (
				user_id,
				review_plan_id,
				conversation_id,
				start_stage,
				status
			)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'pending')
			RETURNING `+reviewSessionColumns,
			plan.UserID,
			plan.ID,
			conversationID,
			plan.Stage,
		),
	)
}

// insertReviewItemTx 创建一道题的占位。
func insertReviewItemTx(
	ctx context.Context,
	tx pgx.Tx,
	sessionID string,
	ordinal int,
	difficulty string,
	questionMessageID string,
) (*model.ReviewItem, error) {
	return scanReviewItem(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO review_items (
				review_session_id,
				ordinal,
				difficulty,
				status,
				question_message_id
			)
			VALUES (
				$1::uuid,
				$2,
				$3,
				'pending_generation',
				$4::uuid
			)
			RETURNING `+reviewItemColumns,
			sessionID,
			ordinal,
			difficulty,
			questionMessageID,
		),
	)
}

// insertReviewRunTx 创建一条出题或评价运行。
//
// 请求编号和"同一次失败只有一个重试子运行"都是唯一约束：撞上任何一个都说明
// 调用方拿到了陈旧的视图，按稳定的运行冲突返回，而不是泄漏数据库错误。
func insertReviewRunTx(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	requestID string,
	mode string,
	sessionID string,
	itemID string,
	retryOfRunID *string,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				mode,
				memory_search_mode,
				review_session_id,
				review_item_id,
				retry_of_run_id
			)
			VALUES (
				$1::uuid,
				$2,
				$3,
				'off',
				$4::uuid,
				$5::uuid,
				$6::uuid
			)
			RETURNING `+agentRunColumns,
			conversationID,
			requestID,
			mode,
			sessionID,
			itemID,
			retryOfRunID,
		),
	)
	if err != nil {
		if isReviewUniqueViolation(err, reviewRunRequestIDIndexName) ||
			isReviewUniqueViolation(err, reviewRunRetryParentIndexName) {
			return nil, ErrReviewSessionConflict
		}

		return nil, err
	}

	return run, nil
}

// insertReviewMessageTx 插入一条复习会话消息并返回完整模型。
func insertReviewMessageTx(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	sequenceNumber int64,
	role string,
	content string,
	status string,
) (*model.Message, error) {
	return scanMessage(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO messages (
				conversation_id,
				sequence_number,
				role,
				content,
				status
			)
			VALUES ($1::uuid, $2, $3, $4, $5)
			RETURNING `+reviewMessageColumns,
			conversationID,
			sequenceNumber,
			role,
			content,
			status,
		),
	)
}

// updateReviewMessageContentTx 写入一条待完成消息的正文并标记完成。
func updateReviewMessageContentTx(
	ctx context.Context,
	tx pgx.Tx,
	messageID string,
	content string,
) (*model.Message, error) {
	message, err := scanMessage(
		tx.QueryRow(
			ctx,
			`
			UPDATE messages
			SET
				content = $2,
				status = 'completed',
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1::uuid
				AND status = 'pending'
			RETURNING `+reviewMessageColumns,
			messageID,
			content,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewSessionInvalidState
	}
	if err != nil {
		return nil, err
	}

	return message, nil
}

// finishReviewRunTx 把一条运行推进到 completed。
//
// 复习运行的收尾不走主线 finishAgentRun：那要求运行必须挂主线助手消息，复习
// 运行没有主线消息，端到端的一致性由复习聚合事务自己保证。
func finishReviewRunTx(
	ctx context.Context,
	tx pgx.Tx,
	run *model.AgentRun,
	finishedAt time.Time,
) error {
	finished, err := updateReviewRunStateTx(ctx, tx, `
		UPDATE agent_runs
		SET
			status = 'completed',
			started_at = COALESCE(
				started_at,
				GREATEST($2, created_at)
			),
			finished_at = GREATEST(
				$2,
				COALESCE(started_at, created_at)
			),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				$2,
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND status IN ('pending', 'running')
		RETURNING `+agentRunColumns,
		run.ID,
		finishedAt,
	)
	if err != nil {
		return err
	}
	if finished == nil {
		return ErrReviewSessionRunConflict
	}

	return nil
}

// updateReviewRunStateTx 执行一次运行写入，没有命中行时返回 nil。
func updateReviewRunStateTx(
	ctx context.Context,
	tx pgx.Tx,
	query string,
	args ...any,
) (*model.AgentRun, error) {
	run, err := scanAgentRun(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// updateReviewItemTx 执行一次题目写入，没有命中行时返回 nil。
func updateReviewItemTx(
	ctx context.Context,
	tx pgx.Tx,
	query string,
	args ...any,
) (*model.ReviewItem, error) {
	item, err := scanReviewItem(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return item, nil
}

// updateReviewSessionTx 执行一次会话写入，没有命中行时返回 nil。
//
// 没有命中说明状态条件已经不成立，调用方要么按稳定冲突处理，要么自己重读
// 一次当前状态，因此这里把两种情况分开返回。
func updateReviewSessionTx(
	ctx context.Context,
	tx pgx.Tx,
	query string,
	args ...any,
) (*model.ReviewSession, error) {
	session, err := scanReviewSession(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return session, nil
}

// allocateReviewMessageSequences 原子预留连续的复习会话消息序号。
//
// 主线预留固定两个序号（用户消息加助手占位），复习会话有时只需要一个（题目
// 占位），因此这里按需要预留的数量推进序号。
func allocateReviewMessageSequences(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	userID string,
	count int,
) (int64, error) {
	if count < 1 {
		return 0, ErrReviewSessionInvalidInput
	}

	var firstSequence int64

	err := tx.QueryRow(
		ctx,
		`
		UPDATE conversations
		SET
			next_message_sequence = next_message_sequence + $3,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND deleted_at IS NULL
		RETURNING next_message_sequence - $3
		`,
		conversationID,
		userID,
		count,
	).Scan(&firstSequence)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrConversationNotFound
	}
	if err != nil {
		return 0, err
	}

	return firstSequence, nil
}

// scanReviewSession 读取一条复习会话。
func scanReviewSession(row pgx.Row) (*model.ReviewSession, error) {
	var session model.ReviewSession

	err := row.Scan(
		&session.ID,
		&session.UserID,
		&session.ReviewPlanID,
		&session.ConversationID,
		&session.StartStage,
		&session.Status,
		&session.Result,
		&session.ResultSource,
		&session.Confidence,
		&session.ItemCount,
		&session.FinishedAt,
		&session.Version,
		&session.CreatedAt,
		&session.UpdatedAt,
		&session.DeletedAt,
	)
	if err != nil {
		return nil, err
	}

	return &session, nil
}

// scanReviewSessionRows 读取一页复习会话。
func scanReviewSessionRows(rows pgx.Rows) ([]model.ReviewSession, error) {
	defer rows.Close()

	sessions := make([]model.ReviewSession, 0)

	for rows.Next() {
		session, err := scanReviewSession(rows)
		if err != nil {
			return nil, err
		}

		sessions = append(sessions, *session)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return sessions, nil
}

// scanReviewItem 读取一道复习题。
func scanReviewItem(row pgx.Row) (*model.ReviewItem, error) {
	var item model.ReviewItem

	err := row.Scan(
		&item.ID,
		&item.ReviewSessionID,
		&item.Ordinal,
		&item.Difficulty,
		&item.Status,
		&item.QuestionMessageID,
		&item.AnswerMessageID,
		&item.FeedbackMessageID,
		&item.QuestionSnapshot,
		&item.StandardAnswer,
		&item.GradingRules,
		&item.EvaluationResult,
		&item.EvaluationConfidence,
		&item.EvaluationReason,
		&item.SelfAssessment,
		&item.HintCount,
		&item.Version,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &item, nil
}

// scanReviewItemRows 读取一场复习的全部题目。
func scanReviewItemRows(rows pgx.Rows) ([]model.ReviewItem, error) {
	defer rows.Close()

	items := make([]model.ReviewItem, 0)

	for rows.Next() {
		item, err := scanReviewItem(rows)
		if err != nil {
			return nil, err
		}

		items = append(items, *item)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return items, nil
}

// scanMessage 读取一条会话消息。
func scanMessage(row pgx.Row) (*model.Message, error) {
	var message model.Message

	err := row.Scan(
		&message.ID,
		&message.ConversationID,
		&message.SequenceNumber,
		&message.Role,
		&message.Content,
		&message.Status,
		&message.Version,
		&message.CreatedAt,
		&message.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &message, nil
}

// currentReviewItem 返回题号最大的那道题，也就是当前题。
func currentReviewItem(items []model.ReviewItem) *model.ReviewItem {
	if len(items) == 0 {
		return nil
	}

	current := items[0]

	for _, item := range items[1:] {
		if item.Ordinal > current.Ordinal {
			current = item
		}
	}

	return &current
}

// runStatusAfterReviewStart 返回领取运行之后会话应处的进行中状态。
func runStatusAfterReviewStart(mode string) string {
	if mode == model.AgentRunModeReviewEvaluate {
		return model.ReviewSessionStatusEvaluating
	}

	return model.ReviewSessionStatusGenerating
}

// isReviewRunWritable 判断运行是否还接受复习聚合的写入。
func isReviewRunWritable(status string) bool {
	return status == model.AgentRunStatusPending ||
		status == model.AgentRunStatusRunning
}

// isReviewSessionTerminal 判断会话是否已经结束。
func isReviewSessionTerminal(status string) bool {
	return status == model.ReviewSessionStatusCompleted ||
		status == model.ReviewSessionStatusFailed ||
		status == model.ReviewSessionStatusCancelled
}

// reviewPlanIsDue 判断计划是否已经到期：到期时间已过，延后提醒也已结束。
func reviewPlanIsDue(plan *model.ReviewPlan, now time.Time) bool {
	if plan.NextReviewAt.After(now) {
		return false
	}
	if plan.SnoozedUntil != nil && plan.SnoozedUntil.After(now) {
		return false
	}

	return true
}

// isReviewUniqueViolation 判断错误是否是某个唯一约束被违反。
func isReviewUniqueViolation(err error, constraintName string) bool {
	var pgError *pgconn.PgError

	if !errors.As(err, &pgError) {
		return false
	}
	if pgError.Code != "23505" {
		return false
	}

	return pgError.ConstraintName == constraintName
}

// requireReviewIdentifiers 校验一组必填标识。
func requireReviewIdentifiers(values ...string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return ErrReviewSessionInvalidInput
		}
	}

	return nil
}

// requireReviewText 校验一段文本的长度，返回去掉首尾空白后的内容。
//
// 数据库只做非空与上限校验，这里额外把内容规则前移：模型给出的题目、标准
// 答案、反馈和理由都必须满足冻结文档第 22 节的字符上限，超限按可重试的输出
// 错误处理，而不是写进库里。
func requireReviewText(value string, maxLength int) (string, error) {
	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)

	if length < 1 || length > maxLength {
		return "", ErrReviewSessionInvalidContent
	}

	return trimmed, nil
}

// requireReviewOptionalText 校验一段可空文本的长度。
func requireReviewOptionalText(
	value string,
	maxLength int,
) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}

	_, err := requireReviewText(value, maxLength)

	return err
}

// requireReviewLabel 校验错误码、错误信息这类必填短文本。
func requireReviewLabel(value string, maxLength int) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ErrReviewSessionInvalidInput
	}
	if utf8.RuneCountInString(trimmed) > maxLength {
		return ErrReviewSessionInvalidInput
	}

	return nil
}

// nullableReviewText 把空文本写成数据库里的 NULL。
//
// 可选文本列允许为空，但不允许是空串：空串既无法区分"没有内容"和"给了一个
// 空内容"，也会撞上非空检查。
func nullableReviewText(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}

	return value
}

// requireReviewConfidence 校验置信度是否落在闭区间 [0, 1]。
func requireReviewConfidence(confidence *float64) error {
	if confidence == nil {
		return nil
	}
	if *confidence < 0 || *confidence > 1 {
		return ErrReviewSessionInvalidInput
	}

	return nil
}

// requireReviewGradingRules 校验评分规则必须是 JSON 对象。
func requireReviewGradingRules(rules json.RawMessage) error {
	trimmed := strings.TrimSpace(string(rules))
	if trimmed == "" {
		return ErrReviewSessionInvalidContent
	}
	if !json.Valid([]byte(trimmed)) {
		return ErrReviewSessionInvalidContent
	}
	if !strings.HasPrefix(trimmed, "{") {
		return ErrReviewSessionInvalidContent
	}

	return nil
}

// requireReviewDifficulty 校验题目难度。
func requireReviewDifficulty(difficulty string) error {
	for _, candidate := range model.ReviewItemDifficulties() {
		if candidate == difficulty {
			return nil
		}
	}

	return ErrReviewSessionInvalidInput
}

// requireReviewResult 校验题目或整场结论。
func requireReviewResult(result string) error {
	switch result {
	case model.ReviewSessionResultPassed,
		model.ReviewSessionResultPartial,
		model.ReviewSessionResultFailed:
		return nil
	}

	return ErrReviewSessionInvalidInput
}

// requireReviewResultSource 校验结论来源。
func requireReviewResultSource(source string) error {
	for _, candidate := range model.ReviewSessionResultSources() {
		if candidate == source {
			return nil
		}
	}

	return ErrReviewSessionInvalidInput
}

// requireReviewSelfAssessment 校验学生自评取值。
func requireReviewSelfAssessment(value string) error {
	for _, candidate := range model.ReviewItemSelfAssessments() {
		if candidate == value {
			return nil
		}
	}

	return ErrReviewSessionInvalidInput
}

// validateStartReviewSessionInput 校验开始复习的输入。
func validateStartReviewSessionInput(input StartReviewSessionInput) error {
	if err := requireReviewIdentifiers(
		input.UserID,
		input.PlanID,
		input.RequestID,
	); err != nil {
		return err
	}
	if input.Now.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if utf8.RuneCountInString(input.RequestID) > reviewRequestIDMaxLength {
		return ErrReviewSessionInvalidInput
	}

	return nil
}

// validateSubmitReviewAnswerInput 校验提交答案的输入。
func validateSubmitReviewAnswerInput(input SubmitReviewAnswerInput) error {
	if err := requireReviewIdentifiers(
		input.UserID,
		input.SessionID,
		input.RequestID,
	); err != nil {
		return err
	}
	if input.SubmittedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if utf8.RuneCountInString(input.RequestID) > reviewRequestIDMaxLength {
		return ErrReviewSessionInvalidInput
	}

	// 学生答案不是模型输出：空答案属于调用方参数错误，只有超长才按内容
	// 上限拒绝。
	answer := strings.TrimSpace(input.Answer)
	if answer == "" {
		return ErrReviewSessionInvalidInput
	}
	if utf8.RuneCountInString(answer) > model.ReviewItemMaxAnswerLength {
		return ErrReviewSessionInvalidContent
	}

	return nil
}

// validateSaveGeneratedQuestionInput 校验题目落库的输入。
func validateSaveGeneratedQuestionInput(input SaveGeneratedQuestionInput) error {
	if err := requireReviewIdentifiers(input.UserID, input.RunID); err != nil {
		return err
	}
	if input.CompletedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if _, err := requireReviewText(
		input.Question,
		model.ReviewItemMaxQuestionLength,
	); err != nil {
		return err
	}
	if _, err := requireReviewText(
		input.StandardAnswer,
		model.ReviewItemMaxStandardAnswerLength,
	); err != nil {
		return err
	}
	if err := requireReviewGradingRules(input.GradingRules); err != nil {
		return err
	}

	return requireReviewDifficulty(input.Difficulty)
}

// validateSaveEvaluationInput 校验评价落库的输入。
func validateSaveEvaluationInput(input SaveEvaluationInput) error {
	if err := requireReviewIdentifiers(input.UserID, input.RunID); err != nil {
		return err
	}

	evaluation := input.Evaluation

	switch evaluation.ItemStatus {
	case model.ReviewItemStatusCompleted,
		model.ReviewItemStatusAwaitingSelfAssessment:
	default:
		return ErrReviewSessionInvalidInput
	}

	if _, err := requireReviewText(
		evaluation.Feedback,
		model.ReviewItemMaxFeedbackLength,
	); err != nil {
		return err
	}
	if err := requireReviewResult(evaluation.Result); err != nil {
		return err
	}
	if err := requireReviewConfidence(evaluation.Confidence); err != nil {
		return err
	}
	if err := requireReviewOptionalText(
		evaluation.Reason,
		model.ReviewItemMaxEvaluationReasonLength,
	); err != nil {
		return err
	}
	if evaluation.CompletedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}

	if evaluation.NextItem != nil {
		if err := requireReviewDifficulty(evaluation.NextItem.Difficulty); err != nil {
			return err
		}
		if err := requireReviewIdentifiers(evaluation.NextItem.RequestID); err != nil {
			return err
		}
		if utf8.RuneCountInString(
			evaluation.NextItem.RequestID,
		) > reviewRequestIDMaxLength {
			return ErrReviewSessionInvalidInput
		}
	}

	if evaluation.Completion != nil {
		if err := validateReviewCompletionInput(*evaluation.Completion); err != nil {
			return err
		}
	}

	// 一道题的评价只有三种合法去向：继续出下一题、结算整场、转入学生自评。
	// 前两种必须给下一步，否则会话会停在"没有活跃运行也没有结论"的空档里；
	// 等待自评时不能同时结算，因为结论要由自评决定。
	switch evaluation.ItemStatus {
	case model.ReviewItemStatusCompleted:
		if (evaluation.NextItem == nil) == (evaluation.Completion == nil) {
			return ErrReviewSessionInvalidInput
		}
	case model.ReviewItemStatusAwaitingSelfAssessment:
		if evaluation.NextItem != nil || evaluation.Completion != nil {
			return ErrReviewSessionInvalidInput
		}
	}

	return nil
}

// validateReviewCompletionInput 校验整场结算的输入。
func validateReviewCompletionInput(completion ReviewSessionCompletion) error {
	if completion.FinishedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if err := requireReviewResult(completion.Result); err != nil {
		return err
	}
	if err := requireReviewResultSource(completion.ResultSource); err != nil {
		return err
	}

	return requireReviewConfidence(completion.Confidence)
}

// validateReviewSessionCompletion 校验会话是否可以按给定结论结算。
func validateReviewSessionCompletion(
	session *model.ReviewSession,
	completion ReviewSessionCompletion,
) error {
	if err := validateReviewCompletionInput(completion); err != nil {
		return err
	}
	if !model.ReviewSessionItemCountInRange(session.ItemCount) {
		return ErrReviewSessionInvalidInput
	}
	if session.ItemCount < model.ReviewSessionMinItemCount {
		// 一道题都没有正式出过就不能结算：结算会改写复习计划的阶段。
		return ErrReviewSessionInvalidState
	}

	return nil
}

// validateSaveSelfAssessmentInput 校验学生自评的输入。
func validateSaveSelfAssessmentInput(input SaveSelfAssessmentInput) error {
	if err := requireReviewIdentifiers(input.UserID, input.SessionID); err != nil {
		return err
	}
	if err := requireReviewSelfAssessment(input.SelfAssessment); err != nil {
		return err
	}

	// 自评带来的结算来源只可能是 self_assessment：允许调用方省略，给别的
	// 取值一律拒绝。
	completion := input.Completion
	if completion.ResultSource != "" &&
		completion.ResultSource != model.ReviewSessionResultSourceSelfAssessment {
		return ErrReviewSessionInvalidInput
	}
	completion.ResultSource = model.ReviewSessionResultSourceSelfAssessment

	return validateReviewCompletionInput(completion)
}

// validateFailReviewRunInput 校验运行失败的输入。
func validateFailReviewRunInput(input FailReviewRunInput) error {
	if err := requireReviewIdentifiers(input.UserID, input.RunID); err != nil {
		return err
	}
	if input.FailedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if err := requireReviewLabel(
		input.ErrorCode,
		reviewRunErrorCodeMaxLength,
	); err != nil {
		return err
	}

	return requireReviewLabel(
		input.ErrorMessage,
		reviewRunErrorMessageMaxLength,
	)
}

// validateRetryReviewRunInput 校验显式重试的输入。
func validateRetryReviewRunInput(input RetryReviewRunInput) error {
	if err := requireReviewIdentifiers(
		input.UserID,
		input.RunID,
		input.RequestID,
	); err != nil {
		return err
	}
	if input.RetriedAt.IsZero() {
		return ErrReviewSessionInvalidInput
	}
	if utf8.RuneCountInString(input.RequestID) > reviewRequestIDMaxLength {
		return ErrReviewSessionInvalidInput
	}

	return nil
}

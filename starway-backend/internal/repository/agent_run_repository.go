package repository

import (
	"context"       // 传递事务、数据库查询的取消信号和超时。
	"encoding/json" // 原样携带已持久化视觉分析，不做二次编码。
	"errors"        // 定义和识别仓储层错误。
	"time"          // 表示 Agent 开始、完成、失败和取消的时间。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务和无记录错误。
	"github.com/jackc/pgx/v5/pgconn"  // 识别 PostgreSQL 外键约束错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 构造下一轮主线近期历史缓存快照。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用消息和 Agent 运行模型。
)

var (
	// ErrAgentRunStateConflict 表示运行状态、版本或时间条件不允许本次更新。
	ErrAgentRunStateConflict = errors.New(
		"agent run state conflict",
	)

	// ErrAgentRunNotFound 表示指定请求对应的运行记录不存在。
	ErrAgentRunNotFound = errors.New(
		"agent run not found",
	)

	// ErrAgentRunRequestConflict 表示 request_id 已被不同请求内容占用。
	ErrAgentRunRequestConflict = errors.New(
		"agent run request conflict",
	)

	// ErrAgentRunActiveConflict 表示同一会话的同一模式已经有活跃运行。
	ErrAgentRunActiveConflict = errors.New(
		"agent run active conflict",
	)

	// ErrAgentRunRetryNotAllowed 表示父运行不是可重试的主线终态。
	ErrAgentRunRetryNotAllowed = errors.New(
		"agent run retry not allowed",
	)

	// ErrAgentRunRetryConflict 表示父运行已经创建过另一个重试子运行。
	ErrAgentRunRetryConflict = errors.New(
		"agent run retry conflict",
	)

	// ErrAgentRunAdmissionTimeout 表示创建事务在等待本请求的串行点
	// （会话行锁 / request_id 唯一预留）时超过了有界等待上限。
	//
	// 它**只**由 PostgreSQL 的锁等待超时（SQLSTATE 55P03）产生；其它数据库
	// 错误原样上抛，不会被映射成这个码。
	ErrAgentRunAdmissionTimeout = errors.New(
		"agent run admission wait timeout",
	)

	// ErrAgentRunDualPathUnavailable 表示父运行是按双路径新能力准入的，而当前
	// 用户的新能力不可用：重试**不得**把新路径父运行偷偷降级成 legacy 重试。
	ErrAgentRunDualPathUnavailable = errors.New(
		"agent run dual path unavailable",
	)

	// ErrAgentRunCommitOutcomeUnknown 表示 COMMIT 的**结果未知**：
	// 事务既没有被确认提交，也没有被确认回滚（例如提交后连接中断）。
	//
	// 与"确定回滚"分开：pgx 明确返回 ROLLBACK 时是 ErrTxCommitRollback（确定回滚），
	// COMMIT 返回明确的完整性约束错误也属于确定失败，不能归入结果未知。
	// 调用方可以走普通失败路径；只有本错误要求保守收口——不重跑模型、不追加
	// Fail/Cancel、不上报成功，交由后续读取呈现权威状态。
	ErrAgentRunCommitOutcomeUnknown = errors.New(
		"agent run commit outcome unknown",
	)
)

// AdmitFunc 是创建事务内的准入回调：**取得 request_id 创建资格之后**才被调用。
//
// nil 表示不扣减（内部调用与测试使用）。它只负责"消耗一次限流额度"，
// 不参与幂等判定，也不在任何重放分支上被调用。
type AdmitFunc func(context.Context) error

// admitRequest 在取得创建资格后调用准入回调；nil 安全。
func admitRequest(ctx context.Context, admit AdmitFunc) error {
	if admit == nil {
		return nil
	}
	return admit(ctx)
}

// classifyCreateWaitError 把"等待串行点超时"从其它数据库错误里**精确**分离出来。
//
// PostgreSQL 在 lock_timeout 到期时返回 SQLSTATE 55P03；只有它被映射成
// ErrAgentRunAdmissionTimeout，其余错误（含唯一冲突、外键冲突）原样返回。
func classifyCreateWaitError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == lockNotAvailableSQLState {
		return ErrAgentRunAdmissionTimeout
	}
	return err
}

// commitAgentRunTx 提交**会写入行**的事务，并区分"确定回滚"与"结果未知"。
//
// 结果未知不是"事务失败"：调用方必须保守收口——不重跑模型、不追加 Fail/Cancel、
// 不上报成功，交由后续读取呈现权威状态。底层原因通过 Unwrap 保留，但 Error()
// 只给固定安全文本，公开输出不回显底层连接错误。
func commitAgentRunTx(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		if errors.Is(err, pgx.ErrTxCommitRollback) {
			// 明确回滚：确定没有成功事实，走普通失败路径。
			return err
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr != nil {
			switch pgErr.Code {
			case "23000", "23001", "23502", "23503", "23505", "23514", "23P01":
				// 服务端在 COMMIT 明确拒绝约束（含延迟约束触发器）：
				// 该事务未提交，允许调用方走失败收口。保留原始错误链。
				// 不把任意 PgError 都视为回滚；40003 等仍是结果未知。
				return err
			}
		}
		return &agentRunCommitUncertainError{cause: err}
	}
	return nil
}

// commitReadOnlyTx 提交**只读**分支（重放判定）的事务。
//
// 这种分支没有写入任何行，因此提交失败只是普通失败，**不得**声称"创建结果未知"。
func commitReadOnlyTx(ctx context.Context, tx pgx.Tx) error {
	return tx.Commit(ctx)
}

// agentRunCommitUncertainError 把"提交结果未知"与底层原因分开表达。
//
//   - errors.Is(err, ErrAgentRunCommitOutcomeUnknown) 为真（固定哨兵可判别）；
//   - errors.Is/As(err, 底层原因) 也成立（内部诊断需要）；
//   - Error() 只返回固定安全文本，不含主机、用户名、口令或 SQL 片段。
type agentRunCommitUncertainError struct {
	cause error
}

func (e *agentRunCommitUncertainError) Error() string {
	return ErrAgentRunCommitOutcomeUnknown.Error()
}

func (e *agentRunCommitUncertainError) Unwrap() error { return e.cause }

func (e *agentRunCommitUncertainError) Is(target error) bool {
	return target == ErrAgentRunCommitOutcomeUnknown
}

// lockNotAvailableSQLState 是 PostgreSQL 锁等待超时的 SQLSTATE。
const lockNotAvailableSQLState = "55P03"

// setAgentRunLockTimeoutStatement 给创建事务设置**有界等待**：固定 5 秒常量，
// 不新增环境配置。超时产生 SQLSTATE 55P03，由 classifyCreateWaitError 精确识别。
const setAgentRunLockTimeoutStatement = "SET LOCAL lock_timeout = '5000ms'"

// getIdempotentTurnWith 在给定 queryer（事务或连接池）上判定"重放还是冲突"。
//
// 事务内版本用于创建流程：判定必须在**当前事务**上完成，不能先回滚再另借连接。
func getIdempotentTurnWith(
	ctx context.Context,
	queryer agentRunQueryer,
	input CreatePendingAgentRunInput,
) (*AgentRunTurn, error) {
	turn, ownerID, err := getByRequestIDWithQueryer(
		ctx,
		queryer,
		input.RequestID,
		"",
	)
	if errors.Is(err, ErrAgentRunNotFound) {
		return nil, ErrAgentRunRequestConflict
	}
	if err != nil {
		return nil, err
	}

	if ownerID != input.UserID ||
		turn.Run.ConversationID != input.ConversationID ||
		turn.UserMessage.ConversationID != input.ConversationID ||
		turn.AssistantMessage.ConversationID != input.ConversationID ||
		turn.UserMessage.Role != model.MessageRoleUser ||
		turn.UserMessage.Status != model.MessageStatusCompleted ||
		turn.UserMessage.Content != input.UserContent ||
		turn.Run.MemorySearchMode != memorySearchModeOrDefault(input.MemorySearchMode) ||
		turn.AssistantMessage.Role != model.MessageRoleAssistant {
		return nil, ErrAgentRunRequestConflict
	}

	if !sameOrderedAIImageIDs(aiImageIDsOf(turn.Images), input.ImageIDs) {
		return nil, ErrAgentRunRequestConflict
	}

	// 身份限制：普通提问只能重放**普通主线提问**的运行。
	//   - 来源非空的运行属于通用补问继续，不能借普通提问入口被误复用；
	//   - 重试运行的正文与图片可能与父运行一致，同样不得被普通 Ask 复用；
	//   - 旁路/复习运行不属于主线提问。
	if turn.Run.Mode != model.AgentRunModeMain ||
		turn.Run.RetryOfRunID != nil ||
		turn.Run.SourceRunID != nil {
		return nil, ErrAgentRunRequestConflict
	}

	// answer_mode 参与指纹：比较的是"请求事实"与"持久化的有效请求事实"。
	if !answerModeMatchesPersisted(turn.Run.AnswerMode, input.AnswerMode) {
		return nil, ErrAgentRunRequestConflict
	}

	return turn, nil
}

// answerModeMatchesPersisted 判定本次请求声明的回答模式是否与持久化事实一致。
//
//   - 省略与显式 auto 是**同一个请求事实**（缺省即 auto），因此声明为 nil 时
//     按 auto 参与比较；
//   - 持久化 NULL 表示"未按新能力准入"（legacy），它对应的请求事实就是
//     omitted/auto 这两种等价写法，因此只有 effective == auto 才算一致；
//   - 持久化非 NULL 时逐值比较，不把不同模式当成同一请求。
func answerModeMatchesPersisted(persisted *string, declared *string) bool {
	effective := model.AnswerModeAuto
	if declared != nil {
		effective = *declared
	}
	if persisted == nil {
		return effective == model.AnswerModeAuto
	}
	return effective == *persisted
}

// agentRunColumns 是 agent_runs 的完整读取列清单。
//
// 主线、旁路和复习四种模式共用同一个扫描器：复习运行只比主线多两个引用列，
// 列清单写在一处，新增列时只需要改这里和 scanAgentRun。
const agentRunColumns = `
		id::text,
		conversation_id::text,
		user_message_id::text,
		assistant_message_id::text,
		mode,
		memory_search_mode,
		side_interaction_id::text,
		retry_of_run_id::text,
		request_id,
		status,
		started_at,
		finished_at,
		error_code,
		error_message,
		version,
		created_at,
		updated_at,
		review_session_id::text,
		review_item_id::text
	`

// CreatePendingAgentRunInput 表示原子创建一次 AI 请求所需的数据。
type CreatePendingAgentRunInput struct {
	ConversationID string

	UserID string

	RequestID string

	UserContent string

	MemorySearchMode string

	// ImageIDs 按语义顺序给出 0～3 个图片编号；nil 与空切片等价，都表示纯文本。
	// 编号在进入事务前被规范化为 UUID 规范文本，并成为引用写入与幂等指纹比较
	// 的唯一口径；仓储不会修改调用方切片。
	ImageIDs []string

	// BoundTTL 是绑定图片的相对延期周期：只有带图片时才生效且必须大于零，
	// 纯文本请求忽略该字段。
	BoundTTL time.Duration

	// AnswerMode 是本次请求的规范化回答模式；nil 表示"未按新能力准入"（legacy）。
	//
	// 它不是 execution_path 的预写：execution_path 表示真实解题路径，只在运行
	// 完成时写入。answer_mode 非空只声明"这条运行是按新能力准入创建的请求事实"。
	AnswerMode *string

	// AdmitRequest 是事务内的准入回调：**取得 request_id 创建资格之后**才调用。
	//
	// 放在这里的理由：最终幂等判定与限流扣减必须在同一个临界区里、且扣减发生在
	// 判定之后，否则两个并发的首次请求都会先查不到记录、各扣一次额度。
	// 重放分支**不会**调用它；nil 表示不扣减。
	AdmitRequest AdmitFunc
}

// AgentRunTurn 表示一次请求对应的用户消息、AI 消息和运行记录。
type AgentRunTurn struct {
	UserMessage model.Message

	AssistantMessage model.Message

	Run model.AgentRun

	// Images 是按 message_images.ordinal 升序排列的用户消息图片快照。
	// 纯文本、旁路与复习运行保持 nil；填充它只读取数据库，不写库也不延期。
	Images []model.AIImage

	// Clarification 是该运行作为来源运行产生的图片澄清快照，没有产生过澄清
	// 时保持 nil。它只带安全字段（编号、问题、状态、版本与时间）：不含来源
	// 指纹、分析 JSON、对象键或任何临时地址。
	Clarification *model.ImageClarification
}

// AgentRunRuntimeContext 表示调用 Python Runtime 所需的已授权上下文。
type AgentRunRuntimeContext struct {
	Turn AgentRunTurn

	UserID string

	UserRole string

	UserStatus string

	ConversationSubject *string

	ConversationEducationStage *string

	// ObservedAt 是读取用户与会话状态时的数据库时间，与上面几个字段来自同一条
	// SQL。图片生命周期判断（是否 ready、对象键是否为空、业务到期时间是否已过）
	// 一律以它为准：多实例部署下各进程本地时钟有偏差，用本机时间会把已经过期的
	// 图片当成可用。
	ObservedAt time.Time

	// Clarification 是澄清继续运行（或它的直接重试）必须携带的强制上下文，
	// 普通运行保持 nil。它与 Turn 一起构成内部运行请求的输入：原问题、原分析
	// 与澄清问答都不写进用户消息正文，只在这里进入请求。
	Clarification *AgentRunClarificationContext
}

// MainRecentContextSnapshot 是提交主回答后预热下一轮的稳定历史快照。
type MainRecentContextSnapshot struct {
	DataVersion int64

	Boundary int64

	HasActiveRun bool

	Value cache.MainRecentContextCache
}

// AgentRunRepository 负责消息和 Agent 运行记录的数据访问。
type AgentRunRepository struct {
	db *pgxpool.Pool
}

// agentRunQueryer 抽象连接池和事务的查询能力。
//
// 多行查询只用于按 ordinal 读取消息图片引用；连接池与事务都已实现这两个方法，
// 这里不把 pgx.Tx 暴露给读取路径。
type agentRunQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row

	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// MessageListPage 表示一页安全历史项及完整结果总数。
type MessageListPage struct {
	Items []MessageHistoryItem

	Total int64
}

// 图片历史可见性快照；不承诺对象存储此刻可达，历史读取也不访问对象存储。
const (
	MessageImageAvailabilityAvailable = "available"
	MessageImageAvailabilityExpired   = "expired"
)

// ErrMessageHistoryAnalysisConflict 表示同一消息意外存在多条不同视觉分析。
//
// 当前产品语义下一条消息只能有一个有效视觉结果；这里返回稳定内部状态冲突，
// 而不是挑“最新一条”掩盖数据异常。
var ErrMessageHistoryAnalysisConflict = errors.New("message history vision analysis conflict")

// MessageHistoryImage 是历史接口可返回的图片基础元数据。
//
// 对象键、摘要、删除原因、租约和内部生命周期状态都不进入该结构。
type MessageHistoryImage struct {
	ID string

	Ordinal int

	OriginalFilename string

	MIMEType string

	SizeBytes int64

	Width int

	Height int

	Availability string
}

// MessageHistoryItem 是历史接口的一条安全消息项。
//
// Images 只在确实绑定图片时非空；VisionAnalysis 保存已持久化的完整分析对象，
// 没有分析时为 nil。
type MessageHistoryItem struct {
	Message model.Message

	Images []MessageHistoryImage

	VisionAnalysis json.RawMessage

	// Run 是该消息所属运行的**已持久化事实投影**；只挂在助手消息上，
	// 避免同一轮的用户/助手消息重复返回同一份。
	//
	// 旧运行（legacy）这些列为 NULL，读到的就是 nil，保持"未知"。
	Run *MessageHistoryRunFacts
}

// MessageHistoryRunFacts 是运行级事实的只读投影。
//
// 它只包含**已持久化**的列：`candidate_generation`、`candidate_id` 与
// `missing_information` 没有持久化列，因此不在这里出现（历史保持未知）。
type MessageHistoryRunFacts struct {
	// RunID 让历史投影能指回具体运行。
	RunID string

	HasRetry bool

	RequestID string

	Status string

	AnswerMode *string

	ExecutionPath *string

	UpgradedFromSimple *bool

	ResultKind *string

	CheckStrength *string

	TerminationReason *string

	SourceRunID *string

	SolverTurnsStarted *int

	ModelRequestsStarted *int

	ToolCallsStarted *int

	VerificationTurnsStarted *int

	RevisionCount *int

	ChargedTokens *int64

	UsageEstimated *bool

	ConfigVersion *string

	PromptVersion *string

	SchemaVersion *string

	ProtocolVersion *string
}

// CompleteAgentRunInput 表示完成一次 Agent 运行所需的数据。
type CompleteAgentRunInput struct {
	RunID string

	ExpectedVersion int

	Content string

	FinishedAt time.Time
}

// FailAgentRunInput 表示结束一次失败运行所需的数据。
type FailAgentRunInput struct {
	RunID string

	ExpectedVersion int

	FinishedAt time.Time

	ErrorCode string

	ErrorMessage string
}

// CancelAgentRunInput 表示取消一次运行所需的数据。
type CancelAgentRunInput struct {
	RunID string

	ExpectedVersion int

	FinishedAt time.Time
}

// RetryMainAgentRunInput 表示创建主线主动重试所需的数据。
type RetryMainAgentRunInput struct {
	UserID string

	ParentRequestID string

	RequestID string

	// BoundTTL 是重试图片的相对延期周期：只有父运行原用户消息带图片时才生效
	// 且必须大于零。重试不接受图片编号，图片只能沿父运行原有引用复制，客户端
	// 无法借重试替换图片。
	BoundTTL time.Duration

	// DualPathEnabled 是本次重试时新能力对当前用户是否可用。
	//
	// 父运行是否是"新路径运行"由仓储在锁内读父运行判定，**不由调用者声明**；
	// 调用方只提供能力开关本身。
	DualPathEnabled bool

	// AdmitRequest 与 CreatePending 同义：取得 request_id 创建资格、且父运行
	// 资格与有效图片组都校验完成之后才调用；重放分支绝不调用。
	AdmitRequest AdmitFunc
}

// CleanupExpiredPendingInput 表示批量清理过期 pending 运行所需的边界。
type CleanupExpiredPendingInput struct {
	CutoffAt time.Time

	FinishedAt time.Time

	Limit int
}

// CleanedPendingRunScope 返回清理后需要失效缓存的用户、会话和旁路线程范围。
type CleanedPendingRunScope struct {
	UserID string

	ConversationID string

	Mode string

	SideThreadID *string
}

type finishAgentRunInput struct {
	runID string

	expectedVersion int

	finishedAt time.Time

	requireRunning bool

	runStatus string

	messageStatus string

	messageContent string

	setStartedWhenMissing bool

	errorCode *string

	errorMessage *string
}

// NewAgentRunRepository 创建 Agent 运行数据访问对象。
func NewAgentRunRepository(
	db *pgxpool.Pool,
) *AgentRunRepository {
	return &AgentRunRepository{
		db: db,
	}
}

// CreatePending 原子创建用户消息、等待中的 AI 消息和运行记录。
//
// 图片在同一个事务里锁定并延期，引用按调用方语义顺序写成 ordinal 1..N；
// 幂等重放只读不写，不续期也不新增引用。
func (r *AgentRunRepository) CreatePending(
	ctx context.Context,
	input CreatePendingAgentRunInput,
) (*AgentRunTurn, error) {
	// 输入边界在事务与任何状态查询之前收口：0 张合法，1～3 张必须是合法且互不
	// 重复的 UUID，带图时 BoundTTL 必须大于 0。这里同时拿到规范 UUID 文本。
	normalizedImageIDs, err := normalizeAIImageBindingInput(
		input.ImageIDs,
		input.BoundTTL,
	)
	if err != nil {
		return nil, err
	}

	// 后续加锁、写引用与指纹比较都只用规范文本；只改本地副本，不碰调用方切片。
	normalizedInput := input
	normalizedInput.ImageIDs = normalizedImageIDs

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// 有界等待：本事务的串行点是会话行锁与 request_id 唯一预留。
	// 固定 5 秒，不新增环境配置；请求取消优先传播（ctx 取消会让等待立即中止）。
	if _, err := tx.Exec(ctx, setAgentRunLockTimeoutStatement); err != nil {
		return nil, classifyCreateWaitError(err)
	}

	// **普通创建**的实际加锁顺序（与重试、通用继续都不同，不宣称一致）：
	//   ① 会话行锁（lockOwnedConversation）
	//   ② request_id 唯一预留（reservePendingAgentRun）
	//   ③ 图片行锁（lockAndExtendAIImagesForBinding）
	//   ④ 准入回调（不是锁：取得资格且图片核验通过之后调用一次）
	// 同会话请求在①上串行；跨会话同编号请求在②上串行。
	if err := lockOwnedConversation(
		ctx,
		tx,
		input.ConversationID,
		input.UserID,
	); err != nil {
		return nil, classifyCreateWaitError(err)
	}

	runID, err := reservePendingAgentRunWithAnswerMode(
		ctx,
		tx,
		input.ConversationID,
		input.RequestID,
		input.MemorySearchMode,
		input.AnswerMode,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 相同 request_id 已存在：重放/冲突判定**使用当前事务**，
		// 不在持锁期间另借连接，也不再"先回滚、再在事务外查询"。
		// 本分支不写任何行，defer 回滚即结束。
		return getIdempotentTurnWith(ctx, tx, normalizedInput)
	}
	if err != nil {
		var pgErr *pgconn.PgError

		if errors.As(err, &pgErr) &&
			pgErr.Code == "23503" &&
			pgErr.ConstraintName == "agent_runs_conversation_id_fkey" {
			return nil, ErrConversationNotFound
		}

		if errors.As(err, &pgErr) &&
			pgErr.Code == "23505" &&
			pgErr.ConstraintName ==
				"idx_agent_runs_conversation_mode_active_unique" {

			return nil, ErrAgentRunActiveConflict
		}

		return nil, classifyCreateWaitError(err)
	}

	// 图片在预留运行之后、分配消息序号之前锁定并延期：任一张不满足条件都会让
	// 整个事务回滚，不会留下部分延期，也不会产生只有一半引用的消息。
	var boundImages []model.AIImage

	if len(normalizedImageIDs) > 0 {
		boundImages, err = lockAndExtendAIImagesForBinding(
			ctx,
			tx,
			input.UserID,
			normalizedImageIDs,
			input.BoundTTL,
		)
		if err != nil {
			return nil, err
		}
	}

	// 取得创建资格**且有效图片组核验通过之后**才扣限流额度：
	//   - 并发同编号首次请求只有一个事务能取得资格，另一个走重放分支（零准入）；
	//   - 图片不可用（过期/已删/清理中/越权）时准入**零调用**，整体回滚。
	if err := admitRequest(ctx, input.AdmitRequest); err != nil {
		return nil, err
	}

	firstSequence, err := allocateConversationMessageSequences(
		ctx,
		tx,
		input.ConversationID,
		input.UserID,
	)
	if err != nil {
		return nil, err
	}

	userMessage, err := insertConversationMessage(
		ctx,
		tx,
		input.ConversationID,
		firstSequence,
		model.MessageRoleUser,
		input.UserContent,
		model.MessageStatusCompleted,
	)
	if err != nil {
		return nil, err
	}

	assistantMessage, err := insertConversationMessage(
		ctx,
		tx,
		input.ConversationID,
		firstSequence+1,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return nil, err
	}

	if len(boundImages) > 0 {
		if err := insertMessageImages(
			ctx,
			tx,
			userMessage.ID,
			boundImages,
		); err != nil {
			return nil, err
		}
	}

	run, err := attachMessagesToAgentRun(
		ctx,
		tx,
		runID,
		userMessage.ID,
		assistantMessage.ID,
	)
	if err != nil {
		return nil, err
	}

	turn := &AgentRunTurn{
		UserMessage:      *userMessage,
		AssistantMessage: *assistantMessage,
		Run:              *run,
	}

	if len(boundImages) > 0 {
		// 读回自己刚写的引用：既作为返回给调用方的有序快照，也顺带核对引用确实
		// 按 ordinal 1..N 全部落库，任何偏差都在提交前让事务回滚。
		images, err := listMessageImages(ctx, tx, userMessage.ID)
		if err != nil {
			return nil, err
		}

		if !sameOrderedAIImageIDs(aiImageIDsOf(images), aiImageIDsOf(boundImages)) {
			return nil, errAIImageMessageReferenceConsistency
		}

		turn.Images = images
	}

	if err := commitAgentRunTx(ctx, tx); err != nil {
		return nil, err
	}

	return turn, nil
}

// GetByRequestID 查询一个请求对应的消息和运行记录。
func (r *AgentRunRepository) GetByRequestID(
	ctx context.Context,
	requestID string,
) (*AgentRunTurn, error) {
	turn, _, err := r.getByRequestID(
		ctx,
		requestID,
	)

	return turn, err
}

// GetRuntimeContext 查询已授权运行及其最小 Runtime 上下文。
func (r *AgentRunRepository) GetRuntimeContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*AgentRunRuntimeContext, error) {
	turn, ownerID, err := r.getByRequestID(
		ctx,
		requestID,
	)
	if err != nil {
		return nil, err
	}

	if ownerID != userID {
		return nil, ErrAgentRunNotFound
	}

	const query = `
		SELECT
			conversation.user_id::text,
			user_account.role,
			user_account.status,
			conversation.subject,
			conversation.education_stage,
			now()
		FROM conversations AS conversation
		INNER JOIN users AS user_account
			ON user_account.id = conversation.user_id
		WHERE conversation.id = $1
			AND conversation.user_id = $2
			AND conversation.deleted_at IS NULL
	`

	var result AgentRunRuntimeContext
	result.Turn = *turn

	err = r.db.QueryRow(
		ctx,
		query,
		turn.Run.ConversationID,
		userID,
	).Scan(
		&result.UserID,
		&result.UserRole,
		&result.UserStatus,
		&result.ConversationSubject,
		&result.ConversationEducationStage,
		&result.ObservedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	// 普通运行在这里拿到 nil，行为与以前完全一致；澄清继续运行（或它的直接
	// 重试）拿到强制上下文。关系断裂时返回稳定状态冲突，不降级成普通问题。
	clarification, err := loadClarificationContextByRun(
		ctx,
		r.db,
		turn.Run.ID,
		userID,
	)
	if err != nil {
		return nil, err
	}

	result.Clarification = clarification

	return &result, nil
}

// GetNextMainRecentContextSnapshot 读取下一轮可复用的已完成主线历史。
func (r *AgentRunRepository) GetNextMainRecentContextSnapshot(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
) (*MainRecentContextSnapshot, error) {
	if limit < 1 {
		return nil, ErrAgentRunStateConflict
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var version int
	snapshot := &MainRecentContextSnapshot{
		Value: cache.MainRecentContextCache{History: make([]cache.RuntimeTurnContextCache, 0)},
	}
	err = tx.QueryRow(ctx, `
		SELECT
			conversation.version,
			conversation.next_message_sequence,
			EXISTS (
				SELECT 1
				FROM agent_runs AS active_run
				WHERE active_run.conversation_id = conversation.id
					AND active_run.mode = 'main'
					AND active_run.status IN ('pending', 'running')
			)
		FROM conversations AS conversation
		WHERE conversation.id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
	`, conversationID, userID).Scan(
		&version,
		&snapshot.Boundary,
		&snapshot.HasActiveRun,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, err
	}
	snapshot.DataVersion = int64(version) + 1
	if snapshot.HasActiveRun {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return snapshot, nil
	}

	rows, err := tx.Query(ctx, `
		WITH recent AS (
			SELECT
				run.id AS run_id,
				user_message.id::text AS user_id,
				user_message.sequence_number AS user_sequence_number,
				user_message.role AS user_role,
				user_message.content AS user_content,
				user_message.status AS user_status,
				user_message.created_at AS user_created_at,
				assistant_message.id::text AS assistant_id,
				assistant_message.sequence_number AS assistant_sequence_number,
				assistant_message.role AS assistant_role,
				assistant_message.content AS assistant_content,
				assistant_message.status AS assistant_status,
				assistant_message.created_at AS assistant_created_at,
				vision_analysis.status AS vision_status,
				vision_analysis.compact_projection AS vision_compact_projection
			FROM agent_runs AS run
			INNER JOIN conversations AS conversation
				ON conversation.id = run.conversation_id
			INNER JOIN messages AS user_message
				ON user_message.id = run.user_message_id
			INNER JOIN messages AS assistant_message
				ON assistant_message.id = run.assistant_message_id
			LEFT JOIN message_vision_analyses AS vision_analysis
				ON vision_analysis.agent_run_id = run.id
				AND vision_analysis.message_id = user_message.id
			WHERE run.conversation_id = $1::uuid
				AND conversation.user_id = $2::uuid
				AND conversation.deleted_at IS NULL
				AND run.mode = 'main'
				AND run.status = 'completed'
				AND user_message.role = 'user'
				AND user_message.status = 'completed'
				AND assistant_message.role = 'assistant'
				AND assistant_message.status = 'completed'
				AND user_message.sequence_number < $3
			ORDER BY user_message.sequence_number DESC, run.id DESC
			LIMIT $4
		)
		SELECT
			user_id, user_sequence_number, user_role, user_content, user_status,
			user_created_at, assistant_id, assistant_sequence_number,
			assistant_role, assistant_content, assistant_status, assistant_created_at,
			vision_status, vision_compact_projection
		FROM recent
		ORDER BY user_sequence_number, run_id
	`, conversationID, userID, snapshot.Boundary, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			turn             cache.RuntimeTurnContextCache
			visionStatus     *string
			visionProjection *string
		)
		if err := rows.Scan(
			&turn.UserMessage.ID,
			&turn.UserMessage.SequenceNumber,
			&turn.UserMessage.Role,
			&turn.UserMessage.Content,
			&turn.UserMessage.Status,
			&turn.UserMessage.CreatedAt,
			&turn.AssistantMessage.ID,
			&turn.AssistantMessage.SequenceNumber,
			&turn.AssistantMessage.Role,
			&turn.AssistantMessage.Content,
			&turn.AssistantMessage.Status,
			&turn.AssistantMessage.CreatedAt,
			&visionStatus,
			&visionProjection,
		); err != nil {
			return nil, err
		}
		turn.VisionContext = buildRuntimeVisionContext(visionStatus, visionProjection)
		snapshot.Value.History = append(snapshot.Value.History, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// buildRuntimeVisionContext 把数据库读到的投影装配成缓存领域值。
//
// 未绑定分析的轮次返回 nil。投影违反 v2 字段规则时同样按“没有视觉上下文”处理，
// 而不是把非法值写进缓存：Go 预热与 Python 只读回退对同一行必须得到相同结果。
func buildRuntimeVisionContext(
	status *string,
	projection *string,
) *cache.RuntimeVisionContextCache {
	if status == nil || projection == nil {
		return nil
	}
	visionContext := &cache.RuntimeVisionContextCache{
		Status:            *status,
		CompactProjection: *projection,
	}
	if err := cache.ValidateRuntimeVisionContext(visionContext); err != nil {
		return nil
	}
	return visionContext
}

// GetMode 查询当前用户可访问运行的模式，用于统一分流主线和旁路 SSE。
func (r *AgentRunRepository) GetMode(
	ctx context.Context,
	userID string,
	requestID string,
) (string, error) {
	var mode string
	err := r.db.QueryRow(ctx, `
		SELECT run.mode
		FROM agent_runs AS run
		INNER JOIN conversations AS conversation
			ON conversation.id = run.conversation_id
		WHERE run.request_id = $1
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
	`, requestID, userID).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrAgentRunNotFound
	}
	return mode, err
}

// RetryMain 在事务中复制失败主问题并创建唯一重试运行。
func (r *AgentRunRepository) RetryMain(
	ctx context.Context,
	input RetryMainAgentRunInput,
) (*AgentRunTurn, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// **重试**的实际加锁顺序（与普通创建不同）：
	//   ① 父运行行锁（FOR UPDATE OF run）
	//   ② request_id 唯一预留
	//   ③ 图片行锁
	//   ④ 准入回调（父运行资格与有效图片组都核验通过之后）
	// 有界等待与普通创建相同。
	if _, err := tx.Exec(ctx, setAgentRunLockTimeoutStatement); err != nil {
		return nil, classifyCreateWaitError(err)
	}

	parent, ownerID, err := getByRequestIDWithQueryer(
		ctx,
		tx,
		input.ParentRequestID,
		// 消息外连接后不能再整行加锁，只锁运行本身：父运行行锁仍然保证同一次
		// 失败不会并发创建两个重试子运行。
		" FOR UPDATE OF run",
	)
	// **先按真实查询错误分类，再判归属。**反过来写会把"查询根本没成功"误判成
	// "不存在"：加锁等待超时（55P03）或请求取消时 ownerID 是零值空串，必然不等于
	// 当前用户，于是有界等待超时、请求取消这类**可重试的瞬态失败**会被谎报成
	// 404 不存在，调用方既拿不到 503 + Retry-After，也拿不到正确的失败分类。
	if err != nil {
		if errors.Is(err, ErrAgentRunNotFound) {
			return nil, ErrAgentRunNotFound
		}
		return nil, classifyCreateWaitError(err)
	}
	if ownerID != input.UserID {
		return nil, ErrAgentRunNotFound
	}

	if parent.Run.Mode != model.AgentRunModeMain ||
		(parent.Run.Status != model.AgentRunStatusFailed &&
			parent.Run.Status != model.AgentRunStatusCancelled) ||
		parent.UserMessage.Role != model.MessageRoleUser ||
		parent.UserMessage.Status != model.MessageStatusCompleted ||
		parent.AssistantMessage.Role != model.MessageRoleAssistant ||
		parent.AssistantMessage.Status != model.MessageStatusFailed {
		return nil, ErrAgentRunRetryNotAllowed
	}

	// 父运行原用户消息的图片快照已由读取路径在同一事务内按 ordinal 读齐。
	// 重试不接受新的图片编号，图片只能来自父运行；父运行带图时必须给出正的
	// 绑定周期，否则输入非法。
	if len(parent.Images) > 0 && input.BoundTTL <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	existing, existingOwnerID, err := getByRequestIDWithQueryer(
		ctx,
		tx,
		input.RequestID,
		// 同上：外连接下只锁运行本身，用于幂等返回已有子运行。
		" FOR UPDATE OF run",
	)
	if err == nil {
		if existingOwnerID != input.UserID ||
			!retryDerivedTurnMatchesParent(existing, parent) {
			return nil, ErrAgentRunRequestConflict
		}

		// 重放分支：零准入、不延期、不新增引用；本分支没有写入任何行，
		// 因此提交失败只是普通失败，**不得**声称"创建结果未知"。
		if err := commitReadOnlyTx(ctx, tx); err != nil {
			return nil, err
		}

		return existing, nil
	}
	if !errors.Is(err, ErrAgentRunNotFound) {
		// 幂等读同样在事务里对子运行行加了锁：等待超时/取消必须走同一套分类，
		// 不能把有界等待失败当成裸错误抛成 500。
		return nil, classifyCreateWaitError(err)
	}

	var hasRetry bool
	err = tx.QueryRow(
		ctx,
		`
		SELECT EXISTS (
			SELECT 1
			FROM agent_runs
			WHERE retry_of_run_id = $1
		)
		`,
		parent.Run.ID,
	).Scan(&hasRetry)
	if err != nil {
		return nil, err
	}
	if hasRetry {
		return nil, ErrAgentRunRetryConflict
	}

	// 重试的运行事实**由锁内父运行继承**，调用者不能覆盖：
	//   - answer_mode 继承父的 NULL / 非 NULL 区别（不从 execution_path 推断，
	//     也不把历史 NULL 偷偷升级）；
	//   - source_run_id 继承父的来源关系（重试不改变来源）。
	retryAnswerMode := parent.Run.AnswerMode
	retrySourceRunID := parent.Run.SourceRunID

	// 新能力不可用时，不得把按新能力准入的父运行降级成 legacy 重试。
	if retryAnswerMode != nil && !input.DualPathEnabled {
		return nil, ErrAgentRunDualPathUnavailable
	}

	runID, err := reserveRetryAgentRun(
		ctx,
		tx,
		parent.Run.ConversationID,
		input.RequestID,
		parent.Run.ID,
		parent.Run.MemorySearchMode,
		retryAnswerMode,
		retrySourceRunID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunRequestConflict
	}
	if err != nil {
		return nil, classifyCreateWaitError(err)
	}

	// 父运行带图时按父顺序重新锁定并延期：任一张已过期或已进入删除流程都返回
	// 任务 3 已有的图片错误，绝不静默退化成纯文本重试或只复制一部分引用。
	var retryImages []model.AIImage

	if len(parent.Images) > 0 {
		retryImages, err = lockAndExtendAIImagesForBinding(
			ctx,
			tx,
			input.UserID,
			aiImageIDsOf(parent.Images),
			input.BoundTTL,
		)
		if err != nil {
			return nil, err
		}
	}

	// 新建分支：**父运行资格与有效图片组校验完成之后**才扣限流额度。
	// 重放分支在上面提前返回，绝不调用准入。
	if err := admitRequest(ctx, input.AdmitRequest); err != nil {
		return nil, err
	}

	firstSequence, err := allocateConversationMessageSequences(
		ctx,
		tx,
		parent.Run.ConversationID,
		input.UserID,
	)
	if err != nil {
		return nil, err
	}

	userMessage, err := insertConversationMessage(
		ctx,
		tx,
		parent.Run.ConversationID,
		firstSequence,
		model.MessageRoleUser,
		parent.UserMessage.Content,
		model.MessageStatusCompleted,
	)
	if err != nil {
		return nil, err
	}

	assistantMessage, err := insertConversationMessage(
		ctx,
		tx,
		parent.Run.ConversationID,
		firstSequence+1,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return nil, err
	}

	if len(retryImages) > 0 {
		if err := insertMessageImages(
			ctx,
			tx,
			userMessage.ID,
			retryImages,
		); err != nil {
			return nil, err
		}
	}

	run, err := attachMessagesToAgentRun(
		ctx,
		tx,
		runID,
		userMessage.ID,
		assistantMessage.ID,
	)
	if err != nil {
		return nil, err
	}

	turn := &AgentRunTurn{
		UserMessage:      *userMessage,
		AssistantMessage: *assistantMessage,
		Run:              *run,
	}

	if len(retryImages) > 0 {
		// 读回新消息的引用，确认复制的是同一组 image_id 与同一套 ordinal 顺序。
		images, err := listMessageImages(ctx, tx, userMessage.ID)
		if err != nil {
			return nil, err
		}

		if !sameOrderedAIImageIDs(aiImageIDsOf(images), aiImageIDsOf(retryImages)) {
			return nil, errAIImageMessageReferenceConsistency
		}

		turn.Images = images
	}

	if err := commitAgentRunTx(ctx, tx); err != nil {
		return nil, err
	}

	return turn, nil
}

// retryDerivedTurnMatchesParent 判断已存在的重试运行是否确实由同一父运行派生。
//
// 命中相同 request_id 时不能只看归属与图片：正文、消息结构或会话归属被改动过
// 都说明这条记录不是本次重试的结果，必须按冲突处理，不能把结构不完整或被异常
// 修改的运行当作成功重放返回。
//
// 图片比较的是读取路径给出的有序编号序列：message_images 的 ordinal 已被读取端
// 强制成 1..N 连续，因此编号序列相同即代表数量、编号与 ordinal 顺序全都一致。
//
// 继承事实也要比：重试运行必须带上与父运行相同的 answer_mode 与 source_run_id
// （重试继承父运行的准入事实与来源关系）。这两个都可能为 NULL，NULL 与空串在
// 语义上不同，所以必须按可空指针比较，不能用字符串零值糊过去。
func retryDerivedTurnMatchesParent(
	existing *AgentRunTurn,
	parent *AgentRunTurn,
) bool {
	return existing.Run.RetryOfRunID != nil &&
		*existing.Run.RetryOfRunID == parent.Run.ID &&
		existing.Run.Mode == model.AgentRunModeMain &&
		existing.Run.ConversationID == parent.Run.ConversationID &&
		existing.Run.MemorySearchMode == parent.Run.MemorySearchMode &&
		sameOptionalString(existing.Run.AnswerMode, parent.Run.AnswerMode) &&
		sameOptionalString(existing.Run.SourceRunID, parent.Run.SourceRunID) &&
		existing.UserMessage.ConversationID == parent.UserMessage.ConversationID &&
		existing.UserMessage.Role == model.MessageRoleUser &&
		existing.UserMessage.Status == model.MessageStatusCompleted &&
		existing.UserMessage.Content == parent.UserMessage.Content &&
		existing.AssistantMessage.ConversationID == parent.UserMessage.ConversationID &&
		existing.AssistantMessage.Role == model.MessageRoleAssistant &&
		sameOrderedAIImageIDs(
			aiImageIDsOf(existing.Images),
			aiImageIDsOf(parent.Images),
		)
}

// CleanupExpiredPending 将超过启动期限的 pending 运行安全地标记为 failed。
// 主线的 pending 助手消息也在同一事务中标记失败；旁路运行没有主消息，不会被写入部分回答。
// 复习运行不在这里处理：它由复习清理任务连同题目和会话一起转成可恢复状态。
func (r *AgentRunRepository) CleanupExpiredPending(
	ctx context.Context,
	input CleanupExpiredPendingInput,
) ([]CleanedPendingRunScope, error) {
	if input.Limit <= 0 {
		return nil, nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	rows, err := tx.Query(
		ctx,
		`
		SELECT
			run.id::text,
			run.assistant_message_id::text,
			conversation.user_id::text,
			run.conversation_id::text,
			run.mode,
			interaction.side_thread_id::text
		FROM agent_runs AS run
		JOIN conversations AS conversation ON conversation.id = run.conversation_id
		LEFT JOIN side_interactions AS interaction ON interaction.id = run.side_interaction_id
		WHERE run.status = 'pending'
			-- 复习运行归复习清理任务管：它会把运行、题目和会话一起转成可恢复
			-- 状态。这里抢先把运行判成启动超时，复习会话会停在 evaluating
			-- 且没有活动运行，学生既不能继续也不能重试。
			AND run.mode NOT IN ($3, $4)
			AND run.created_at <= $1
		ORDER BY run.created_at ASC, run.id ASC
		FOR UPDATE OF run SKIP LOCKED
		LIMIT $2
		`,
		input.CutoffAt,
		input.Limit,
		model.AgentRunModeReviewGenerate,
		model.AgentRunModeReviewEvaluate,
	)
	if err != nil {
		return nil, err
	}

	type expiredRun struct {
		id                 string
		assistantMessageID *string
		cacheScope         CleanedPendingRunScope
	}
	expiredRuns := make([]expiredRun, 0, input.Limit)
	for rows.Next() {
		var item expiredRun
		if err := rows.Scan(
			&item.id,
			&item.assistantMessageID,
			&item.cacheScope.UserID,
			&item.cacheScope.ConversationID,
			&item.cacheScope.Mode,
			&item.cacheScope.SideThreadID,
		); err != nil {
			rows.Close()
			return nil, err
		}
		expiredRuns = append(expiredRuns, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	cleanedRuns := make([]CleanedPendingRunScope, 0, len(expiredRuns))
	for _, item := range expiredRuns {
		var updatedID string
		err := tx.QueryRow(
			ctx,
			`
			UPDATE agent_runs
			SET
				status = 'failed',
				started_at = COALESCE(started_at, $2),
				finished_at = $2,
				error_code = 'agent_start_timeout',
				error_message = 'Agent run did not start before timeout',
				version = version + 1,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1
				AND status = 'pending'
			RETURNING id::text
			`,
			item.id,
			input.FinishedAt,
		).Scan(&updatedID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}

		if item.assistantMessageID != nil {
			if _, err := tx.Exec(
				ctx,
				`
				UPDATE messages
				SET
					status = 'failed',
					version = version + 1,
					updated_at = GREATEST(
						NOW(),
						updated_at + INTERVAL '1 microsecond'
					)
				WHERE id = $1
					AND status = 'pending'
				`,
				*item.assistantMessageID,
			); err != nil {
				return nil, err
			}
		}

		cleanedRuns = append(cleanedRuns, item.cacheScope)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return cleanedRuns, nil
}

// ListMessagesByConversation 查询一个用户可访问会话的消息历史。
// 分页窗口从最新消息向前截取，但每页内部按照时间正序返回。
func (r *AgentRunRepository) ListMessagesByConversation(
	ctx context.Context,
	conversationID string,
	userID string,
	limit int,
	offset int,
) (*MessageListPage, error) {
	tx, err := r.db.BeginTx(
		ctx,
		pgx.TxOptions{
			IsoLevel:   pgx.RepeatableRead,
			AccessMode: pgx.ReadOnly,
		},
	)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const countQuery = `
		SELECT COUNT(message.id)
		FROM conversations AS conversation
		LEFT JOIN messages AS message
			ON message.conversation_id = conversation.id
		WHERE conversation.id = $1
			AND conversation.user_id = $2
			AND conversation.deleted_at IS NULL
		GROUP BY conversation.id
	`

	var total int64

	err = tx.QueryRow(
		ctx,
		countQuery,
		conversationID,
		userID,
	).Scan(&total)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, err
	}

	const listQuery = `
		WITH paged_messages AS (
			SELECT
				id,
				conversation_id,
				sequence_number,
				role,
				content,
				status,
				version,
				created_at,
				updated_at
			FROM messages
			WHERE conversation_id = $1
			ORDER BY
				sequence_number DESC,
				id DESC
			LIMIT $2
			OFFSET $3
		)
		SELECT
			id::text,
			conversation_id::text,
			sequence_number,
			role,
			content,
			status,
			version,
			created_at,
			updated_at
		FROM paged_messages
		ORDER BY
			sequence_number ASC,
			id ASC
	`

	rows, err := tx.Query(
		ctx,
		listQuery,
		conversationID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	messages, err := scanMessageRows(rows)
	if err != nil {
		return nil, err
	}

	items := make(
		[]MessageHistoryItem,
		0,
		len(messages),
	)
	for _, message := range messages {
		items = append(
			items,
			MessageHistoryItem{Message: message},
		)
	}

	// 空页不生成非法的 ANY('{}') 查询，直接返回非 nil 空列表和正确总数。
	if len(items) > 0 {
		indexByMessageID := messageHistoryIndexByID(items)

		if err := attachMessageHistoryImages(
			ctx, tx, conversationID, items, indexByMessageID,
		); err != nil {
			return nil, err
		}

		if err := attachMessageHistoryVisionAnalyses(
			ctx, tx, conversationID, items, indexByMessageID,
		); err != nil {
			return nil, err
		}

		if err := attachMessageHistoryRunFacts(
			ctx, tx, conversationID, items, indexByMessageID,
		); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &MessageListPage{
		Items: items,
		Total: total,
	}, nil
}

// attachMessageHistoryRunFacts 一次查询补齐本页运行事实，只挂助手消息。
//
// 一次查询而不是逐条查询：分页语义不变（先选消息、后关联事实），
// 也不会因为 JOIN 让消息重复或让总数变化。
func attachMessageHistoryRunFacts(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	items []MessageHistoryItem,
	indexByMessageID map[string]int,
) error {
	assistantMessageIDs := make([]string, 0, len(items))
	for index := range items {
		if items[index].Message.Role != model.MessageRoleAssistant {
			continue
		}
		assistantMessageIDs = append(assistantMessageIDs, items[index].Message.ID)
	}
	if len(assistantMessageIDs) == 0 {
		return nil
	}

	rows, err := tx.Query(ctx, `
SELECT
	run.assistant_message_id::text,
	run.id::text,
	run.request_id,
	run.status,
	run.answer_mode,
	run.execution_path,
	run.upgraded_from_simple,
	run.result_kind,
	run.check_strength,
	run.termination_reason,
	run.source_run_id::text,
	run.solver_turns_started,
	run.model_requests_started,
	run.tool_calls_started,
	run.verification_turns_started,
	run.revision_count,
	run.charged_tokens,
	run.usage_estimated,
	run.config_version,
	run.prompt_version,
	run.schema_version,
	run.protocol_version,
	EXISTS (SELECT 1 FROM agent_runs AS child WHERE child.retry_of_run_id = run.id)
FROM agent_runs AS run
WHERE run.conversation_id = $1::uuid
	AND run.assistant_message_id = ANY($2::uuid[])`,
		conversationID, assistantMessageIDs)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var assistantMessageID string
		facts := MessageHistoryRunFacts{}
		if err := rows.Scan(
			&assistantMessageID,
			&facts.RunID,
			&facts.RequestID,
			&facts.Status,
			&facts.AnswerMode,
			&facts.ExecutionPath,
			&facts.UpgradedFromSimple,
			&facts.ResultKind,
			&facts.CheckStrength,
			&facts.TerminationReason,
			&facts.SourceRunID,
			&facts.SolverTurnsStarted,
			&facts.ModelRequestsStarted,
			&facts.ToolCallsStarted,
			&facts.VerificationTurnsStarted,
			&facts.RevisionCount,
			&facts.ChargedTokens,
			&facts.UsageEstimated,
			&facts.ConfigVersion,
			&facts.PromptVersion,
			&facts.SchemaVersion,
			&facts.ProtocolVersion,
			&facts.HasRetry,
		); err != nil {
			return err
		}

		index, ok := indexByMessageID[assistantMessageID]
		if !ok {
			continue
		}
		snapshot := facts
		items[index].Run = &snapshot
	}
	return rows.Err()
}

// messageHistoryIndexByID 建立当前页消息编号到页内下标的索引。
func messageHistoryIndexByID(
	items []MessageHistoryItem,
) map[string]int {
	indexByMessageID := make(
		map[string]int,
		len(items),
	)
	for index := range items {
		indexByMessageID[items[index].Message.ID] = index
	}
	return indexByMessageID
}

// messageHistoryMessageIDs 按页内顺序收集消息编号，供批量读取使用。
func messageHistoryMessageIDs(
	items []MessageHistoryItem,
) []string {
	messageIDs := make(
		[]string,
		0,
		len(items),
	)
	for index := range items {
		messageIDs = append(
			messageIDs,
			items[index].Message.ID,
		)
	}
	return messageIDs
}

// messageHistoryImagesQuery 以当前页消息编号集合批量读取图片基础元数据。
//
// 可用性在同一次只读事务里由数据库时间判定：只有 ready、对象键存在且到期时间
// 严格晚于观察时间才可见；删除排队中、删除中和已删除统一按 expired 暴露。
// 历史读取不访问对象存储，也不延长到期时间或修改任何图片行。
const messageHistoryImagesQuery = `
	SELECT
		ref.message_id::text,
		image.id::text,
		ref.ordinal,
		image.original_filename,
		image.mime_type,
		image.size_bytes,
		image.width,
		image.height,
		(
			image.status = 'ready'
			AND image.object_key IS NOT NULL
			AND image.expires_at > now()
		) AS available
	FROM message_images AS ref
	JOIN messages AS message
		ON message.id = ref.message_id
		AND message.conversation_id = $2::uuid
		AND message.role = 'user'
	JOIN ai_images AS image
		ON image.id = ref.image_id
	WHERE ref.message_id = ANY($1::text[]::uuid[])
	ORDER BY
		ref.message_id,
		ref.ordinal ASC,
		image.id ASC
`

// attachMessageHistoryImages 按 ordinal 升序把图片元数据装配到对应消息项。
func attachMessageHistoryImages(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	items []MessageHistoryItem,
	indexByMessageID map[string]int,
) error {
	rows, err := tx.Query(
		ctx,
		messageHistoryImagesQuery,
		messageHistoryMessageIDs(items),
		conversationID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			messageID string
			image     MessageHistoryImage
			available bool
		)

		err := rows.Scan(
			&messageID,
			&image.ID,
			&image.Ordinal,
			&image.OriginalFilename,
			&image.MIMEType,
			&image.SizeBytes,
			&image.Width,
			&image.Height,
			&available,
		)
		if err != nil {
			return err
		}

		index, ok := indexByMessageID[messageID]
		if !ok {
			continue
		}

		image.Availability = MessageImageAvailabilityExpired
		if available {
			image.Availability = MessageImageAvailabilityAvailable
		}

		items[index].Images = append(
			items[index].Images,
			image,
		)
	}

	return rows.Err()
}

// messageHistoryVisionAnalysesQuery 以当前页消息编号集合批量读取已持久化分析。
//
// 分析只按消息编号读取：澄清回答消息即使没有绑定图片也可以携带分析。产生者
// 运行的配对校验属于下一轮预热缓存路径，这里不重复要求。
const messageHistoryVisionAnalysesQuery = `
	SELECT
		analysis.message_id::text,
		analysis.analysis_json::text
	FROM message_vision_analyses AS analysis
	JOIN messages AS message
		ON message.id = analysis.message_id
		AND message.conversation_id = $2::uuid
		AND message.role = 'user'
	WHERE analysis.message_id = ANY($1::text[]::uuid[])
	ORDER BY
		analysis.message_id,
		analysis.id
`

// attachMessageHistoryVisionAnalyses 把完整分析对象原样装配到对应消息项。
//
// 同一消息读到多条内容不同的分析属于数据异常，返回稳定内部状态冲突；内容完全
// 相同的重复行按同一条处理。
func attachMessageHistoryVisionAnalyses(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	items []MessageHistoryItem,
	indexByMessageID map[string]int,
) error {
	rows, err := tx.Query(
		ctx,
		messageHistoryVisionAnalysesQuery,
		messageHistoryMessageIDs(items),
		conversationID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			messageID string
			analysis  string
		)

		err := rows.Scan(
			&messageID,
			&analysis,
		)
		if err != nil {
			return err
		}

		index, ok := indexByMessageID[messageID]
		if !ok {
			continue
		}

		existing := items[index].VisionAnalysis
		if existing == nil {
			items[index].VisionAnalysis = json.RawMessage(analysis)
			continue
		}
		if string(existing) != analysis {
			return ErrMessageHistoryAnalysisConflict
		}
	}

	return rows.Err()
}

// Start 把等待中的运行原子更新为运行中。
func (r *AgentRunRepository) Start(
	ctx context.Context,
	runID string,
	expectedVersion int,
	startedAt time.Time,
) (*model.AgentRun, error) {
	const query = `
		UPDATE agent_runs
		SET
			status = $4,
			started_at = $3,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
			AND status = $5
			AND $3 >= created_at
		RETURNING` + agentRunColumns

	run, err := scanAgentRun(
		r.db.QueryRow(
			ctx,
			query,
			runID,
			expectedVersion,
			startedAt,
			model.AgentRunStatusRunning,
			model.AgentRunStatusPending,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunStateConflict
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// Complete 完成运行并原子保存完整 AI 回答。
func (r *AgentRunRepository) Complete(
	ctx context.Context,
	input CompleteAgentRunInput,
) (*model.AgentRun, error) {
	return r.finishAgentRun(
		ctx,
		finishAgentRunInput{
			runID:           input.RunID,
			expectedVersion: input.ExpectedVersion,
			finishedAt:      input.FinishedAt,
			requireRunning:  true,
			runStatus:       model.AgentRunStatusCompleted,
			messageStatus:   model.MessageStatusCompleted,
			messageContent:  input.Content,
		},
	)
}

// Fail 把等待中或运行中的任务更新为失败，并保存失败原因。
func (r *AgentRunRepository) Fail(
	ctx context.Context,
	input FailAgentRunInput,
) (*model.AgentRun, error) {
	errorCode := input.ErrorCode
	errorMessage := input.ErrorMessage

	return r.finishAgentRun(
		ctx,
		finishAgentRunInput{
			runID:                 input.RunID,
			expectedVersion:       input.ExpectedVersion,
			finishedAt:            input.FinishedAt,
			requireRunning:        false,
			runStatus:             model.AgentRunStatusFailed,
			messageStatus:         model.MessageStatusFailed,
			messageContent:        "",
			setStartedWhenMissing: true,
			errorCode:             &errorCode,
			errorMessage:          &errorMessage,
		},
	)
}

// Cancel 把等待中或运行中的任务更新为取消。
func (r *AgentRunRepository) Cancel(
	ctx context.Context,
	input CancelAgentRunInput,
) (*model.AgentRun, error) {
	return r.finishAgentRun(
		ctx,
		finishAgentRunInput{
			runID:           input.RunID,
			expectedVersion: input.ExpectedVersion,
			finishedAt:      input.FinishedAt,
			requireRunning:  false,
			runStatus:       model.AgentRunStatusCancelled,
			messageStatus:   model.MessageStatusFailed,
			messageContent:  "",
		},
	)
}

// finishAgentRun 在一个事务中更新 AI 消息和运行终态。
func (r *AgentRunRepository) finishAgentRun(
	ctx context.Context,
	input finishAgentRunInput,
) (*model.AgentRun, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	lockedRun, err := lockAgentRunForFinish(
		ctx,
		tx,
		input.runID,
		input.expectedVersion,
		input.finishedAt,
		input.requireRunning,
	)
	if err != nil {
		return nil, err
	}

	if lockedRun.AssistantMessageID == nil {
		return nil, ErrAgentRunStateConflict
	}

	err = updateAssistantMessageForFinish(
		ctx,
		tx,
		*lockedRun.AssistantMessageID,
		lockedRun.ConversationID,
		input.messageContent,
		input.messageStatus,
	)
	if err != nil {
		return nil, err
	}

	updatedRun, err := updateFinishedAgentRun(
		ctx,
		tx,
		lockedRun,
		input,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return updatedRun, nil
}

// lockAgentRunForFinish 锁定符合版本、状态和时间要求的运行记录。
func lockAgentRunForFinish(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	expectedVersion int,
	finishedAt time.Time,
	requireRunning bool,
) (*model.AgentRun, error) {
	const query = `
		SELECT` + agentRunColumns + `
		FROM agent_runs
		WHERE id = $1
			AND version = $2
			AND (
				($4 AND status = 'running')
				OR
				(
					NOT $4
					AND status IN ('pending', 'running')
				)
			)
			AND $3 >= COALESCE(started_at, created_at)
		FOR UPDATE
	`

	run, err := scanAgentRun(
		tx.QueryRow(
			ctx,
			query,
			runID,
			expectedVersion,
			finishedAt,
			requireRunning,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunStateConflict
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// updateAssistantMessageForFinish 更新运行对应的等待中 AI 消息。
func updateAssistantMessageForFinish(
	ctx context.Context,
	tx pgx.Tx,
	messageID string,
	conversationID string,
	content string,
	status string,
) error {
	const query = `
		UPDATE messages
		SET
			content = $3,
			status = $4,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND conversation_id = $2
			AND role = 'assistant'
			AND status = 'pending'
	`

	commandTag, err := tx.Exec(
		ctx,
		query,
		messageID,
		conversationID,
		content,
		status,
	)
	if err != nil {
		return err
	}

	if commandTag.RowsAffected() != 1 {
		return ErrAgentRunStateConflict
	}

	return nil
}

// updateFinishedAgentRun 写入运行终态。
func updateFinishedAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	lockedRun *model.AgentRun,
	input finishAgentRunInput,
) (*model.AgentRun, error) {
	const query = `
		UPDATE agent_runs
		SET
			status = $3,
			started_at = CASE
				WHEN $4 THEN COALESCE(started_at, $5)
				ELSE started_at
			END,
			finished_at = $5,
			error_code = $6,
			error_message = $7,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
			AND status = $8
		RETURNING` + agentRunColumns

	run, err := scanAgentRun(
		tx.QueryRow(
			ctx,
			query,
			lockedRun.ID,
			input.expectedVersion,
			input.runStatus,
			input.setStartedWhenMissing,
			input.finishedAt,
			input.errorCode,
			input.errorMessage,
			lockedRun.Status,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunStateConflict
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// scanAgentRun 扫描一条 Agent 运行记录。
func scanAgentRun(
	row pgx.Row,
) (*model.AgentRun, error) {
	var run model.AgentRun

	err := row.Scan(
		&run.ID,
		&run.ConversationID,
		&run.UserMessageID,
		&run.AssistantMessageID,
		&run.Mode,
		&run.MemorySearchMode,
		&run.SideInteractionID,
		&run.RetryOfRunID,
		&run.RequestID,
		&run.Status,
		&run.StartedAt,
		&run.FinishedAt,
		&run.ErrorCode,
		&run.ErrorMessage,
		&run.Version,
		&run.CreatedAt,
		&run.UpdatedAt,
		&run.ReviewSessionID,
		&run.ReviewItemID,
	)
	if err != nil {
		return nil, err
	}

	return &run, nil
}

// nullableAgentRunMessage 承载外连接读出的消息列。
//
// 复习运行没有挂主线消息（user_message_id 和 assistant_message_id 为空），
// 用可空字段接住，这样一条复习运行不会被外连接读成"运行不存在"。
type nullableAgentRunMessage struct {
	id *string

	conversationID *string

	sequenceNumber *int64

	role *string

	content *string

	status *string

	version *int

	createdAt *time.Time

	updatedAt *time.Time
}

// scanTargets 返回按列顺序排列的扫描目标。
func (m *nullableAgentRunMessage) scanTargets() []any {
	return []any{
		&m.id,
		&m.conversationID,
		&m.sequenceNumber,
		&m.role,
		&m.content,
		&m.status,
		&m.version,
		&m.createdAt,
		&m.updatedAt,
	}
}

// message 还原消息模型；外连接没有匹配行时返回零值。
//
// 九列来自 messages 的同一行且都是 NOT NULL，编号存在就说明整行都在。
// 调用方必须先看 Run.UserMessageID 或 Run.AssistantMessageID 是否为空，
// 不能把零值消息当成真实内容使用。
func (m *nullableAgentRunMessage) message() model.Message {
	if m.id == nil {
		return model.Message{}
	}

	return model.Message{
		ID:             *m.id,
		ConversationID: *m.conversationID,
		SequenceNumber: *m.sequenceNumber,
		Role:           *m.role,
		Content:        *m.content,
		Status:         *m.status,
		Version:        *m.version,
		CreatedAt:      *m.createdAt,
		UpdatedAt:      *m.updatedAt,
	}
}

// scanMessageRows 扫描消息列表。
func scanMessageRows(
	rows pgx.Rows,
) ([]model.Message, error) {
	defer rows.Close()

	messages := make(
		[]model.Message,
		0,
	)

	for rows.Next() {
		var message model.Message

		err := rows.Scan(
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

		messages = append(
			messages,
			message,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return messages, nil
}

// getIdempotentTurn 验证重复 request_id 是否确实来自同一个请求。
func (r *AgentRunRepository) getIdempotentTurn(
	ctx context.Context,
	input CreatePendingAgentRunInput,
) (*AgentRunTurn, error) {
	// 图片指纹：数量与顺序都参与比较。turn.Images 由读取路径按 ordinal 升序
	// 填充，input.ImageIDs 已规范化为 UUID 规范文本，因此同一 UUID 的不同文本
	// 形式不会被误判成冲突，而少一张、多一张、换一张、顺序变化都会冲突。
	return getIdempotentTurnWith(ctx, r.db, input)
}

// getByRequestID 同时查询运行记录、两条消息和会话所属用户。
//
// 复习运行没有主线消息，返回的两条消息是零值，运行本身照常返回。
func (r *AgentRunRepository) getByRequestID(
	ctx context.Context,
	requestID string,
) (*AgentRunTurn, string, error) {
	return getByRequestIDWithQueryer(ctx, r.db, requestID, "")
}

func getByRequestIDWithQueryer(
	ctx context.Context,
	queryer agentRunQueryer,
	requestID string,
	suffix string,
) (*AgentRunTurn, string, error) {
	query := `
		SELECT
			conversation.user_id::text,

			user_message.id::text,
			user_message.conversation_id::text,
			user_message.sequence_number,
			user_message.role,
			user_message.content,
			user_message.status,
			user_message.version,
			user_message.created_at,
			user_message.updated_at,

			assistant_message.id::text,
			assistant_message.conversation_id::text,
			assistant_message.sequence_number,
			assistant_message.role,
			assistant_message.content,
			assistant_message.status,
			assistant_message.version,
			assistant_message.created_at,
			assistant_message.updated_at,

			run.id::text,
			run.conversation_id::text,
			run.user_message_id::text,
			run.assistant_message_id::text,
			run.mode,
			run.memory_search_mode,
			run.side_interaction_id::text,
			run.retry_of_run_id::text,
			run.request_id,
			run.status,
			run.started_at,
			run.finished_at,
			run.error_code,
			run.error_message,
			run.version,
			run.created_at,
			run.updated_at,
			run.review_session_id::text,
			run.review_item_id::text,

			run.answer_mode,
			run.execution_path,
			run.upgraded_from_simple,
			run.result_kind,
			run.check_strength,
			run.termination_reason,
			run.authoritative_message_id::text,
			run.source_run_id::text,
			run.solver_turns_started,
			run.model_requests_started,
			run.tool_calls_started,
			run.verification_turns_started,
			run.revision_count,
			run.charged_tokens,
			run.usage_estimated,
			run.config_version,
			run.prompt_version,
			run.schema_version,
			run.protocol_version,
			EXISTS (SELECT 1 FROM agent_runs AS child WHERE child.retry_of_run_id = run.id)
		FROM agent_runs AS run
		INNER JOIN conversations AS conversation
			ON conversation.id = run.conversation_id
		LEFT JOIN messages AS user_message
			ON user_message.id = run.user_message_id
		LEFT JOIN messages AS assistant_message
			ON assistant_message.id = run.assistant_message_id
		WHERE run.request_id = $1
	` + suffix

	var ownerID string
	var result AgentRunTurn

	var userMessage nullableAgentRunMessage
	var assistantMessage nullableAgentRunMessage

	targets := []any{&ownerID}
	targets = append(targets, userMessage.scanTargets()...)
	targets = append(targets, assistantMessage.scanTargets()...)
	targets = append(
		targets,
		&result.Run.ID,
		&result.Run.ConversationID,
		&result.Run.UserMessageID,
		&result.Run.AssistantMessageID,
		&result.Run.Mode,
		&result.Run.MemorySearchMode,
		&result.Run.SideInteractionID,
		&result.Run.RetryOfRunID,
		&result.Run.RequestID,
		&result.Run.Status,
		&result.Run.StartedAt,
		&result.Run.FinishedAt,
		&result.Run.ErrorCode,
		&result.Run.ErrorMessage,
		&result.Run.Version,
		&result.Run.CreatedAt,
		&result.Run.UpdatedAt,
		&result.Run.ReviewSessionID,
		&result.Run.ReviewItemID,
		&result.Run.AnswerMode,
		&result.Run.ExecutionPath,
		&result.Run.UpgradedFromSimple,
		&result.Run.ResultKind,
		&result.Run.CheckStrength,
		&result.Run.TerminationReason,
		&result.Run.AuthoritativeMessageID,
		&result.Run.SourceRunID,
		&result.Run.SolverTurnsStarted,
		&result.Run.ModelRequestsStarted,
		&result.Run.ToolCallsStarted,
		&result.Run.VerificationTurnsStarted,
		&result.Run.RevisionCount,
		&result.Run.ChargedTokens,
		&result.Run.UsageEstimated,
		&result.Run.ConfigVersion,
		&result.Run.PromptVersion,
		&result.Run.SchemaVersion,
		&result.Run.ProtocolVersion,
		&result.Run.HasRetry,
	)

	err := queryer.QueryRow(
		ctx,
		query,
		requestID,
	).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrAgentRunNotFound
	}
	if err != nil {
		return nil, "", err
	}

	// 复习运行没有主线消息，两条消息保持零值；调用方以
	// Run.UserMessageID、Run.AssistantMessageID 是否为空为准。
	result.UserMessage = userMessage.message()
	result.AssistantMessage = assistantMessage.message()

	// 双路径事实与运行/消息**在同一条查询**里读出：无锁普通读取下两条查询
	// 会各自拿到一个 READ COMMITTED 快照，可能拼出"旧运行状态 + 新结果事实"。
	// 旧运行这些列为 NULL，读到的就是 nil，保持"未知"语义。
	// 只有确实存在主线用户消息时才读图片引用：旁路与复习运行没有主线消息，
	// 拿空编号去查 $1::uuid 会直接触发 UUID 解析错误，破坏它们现有的读取行为。
	// 零引用保持 nil，与纯文本运行和既有断言口径一致。
	if result.Run.UserMessageID != nil && result.UserMessage.ID != "" {
		images, err := listMessageImages(
			ctx,
			queryer,
			result.UserMessage.ID,
		)
		if err != nil {
			return nil, "", err
		}

		if len(images) > 0 {
			result.Images = images
		}

		// 澄清快照按原消息读取：澄清的来源消息就是产生它的运行的用户消息，
		// source_message_id 上有唯一索引，一次命中。没有澄清时保持 nil。
		clarification, err := loadImageClarificationBySourceMessage(
			ctx,
			queryer,
			result.UserMessage.ID,
		)
		if err != nil {
			return nil, "", err
		}

		result.Clarification = clarification
	}

	return &result, ownerID, nil
}

// lockOwnedConversation 在预留运行前锁定当前用户拥有的有效会话。
func lockOwnedConversation(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	userID string,
) error {
	const query = `
		SELECT id
		FROM conversations
		WHERE id = $1
			AND user_id = $2
			AND deleted_at IS NULL
		FOR UPDATE
	`

	var lockedID string

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
		userID,
	).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConversationNotFound
	}
	if err != nil {
		return err
	}

	return nil
}

// reservePendingAgentRun 预留 request_id，保证并发重试只有一个事务继续创建消息。
// reservePendingAgentRun 预留 request_id（不写 answer_mode）。
//
// 图片专用澄清仍走这条路径：它不是双路径运行，answer_mode 保持 NULL。
func reservePendingAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	requestID string,
	memorySearchMode string,
) (string, error) {
	return reservePendingAgentRunWithAnswerMode(
		ctx, tx, conversationID, requestID, memorySearchMode, nil,
	)
}

// reservePendingAgentRunWithAnswerMode 在预留时一并写 answer_mode。
//
// answer_mode 非空表示"本次运行已按新能力准入"（含 auto）——这是**请求事实**，
// 与 execution_path（真实解题路径，只在完成时写入）是两个维度。
func reservePendingAgentRunWithAnswerMode(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	requestID string,
	memorySearchMode string,
	answerMode *string,
) (string, error) {
	const query = `
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			memory_search_mode,
			answer_mode
		)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (request_id)
			DO NOTHING
		RETURNING id::text
	`

	var runID string

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
		requestID,
		memorySearchModeOrDefault(memorySearchMode),
		answerMode,
	).Scan(&runID)
	if err != nil {
		return "", err
	}

	return runID, nil
}

// reserveRetryAgentRun 预留一个指向旧终态运行的主线重试记录。
func reserveRetryAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	requestID string,
	parentRunID string,
	memorySearchMode string,
	answerMode *string,
	sourceRunID *string,
) (string, error) {
	const query = `
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			mode,
			memory_search_mode,
			retry_of_run_id,
			answer_mode,
			source_run_id
		)
		VALUES ($1, $2, 'main', $3, $4, $5, $6)
		ON CONFLICT (request_id)
			DO NOTHING
		RETURNING id::text
	`

	var runID string

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
		requestID,
		memorySearchModeOrDefault(memorySearchMode),
		parentRunID,
		answerMode,
		sourceRunID,
	).Scan(&runID)
	if err != nil {
		return "", err
	}

	return runID, nil
}

func memorySearchModeOrDefault(memorySearchMode string) string {
	if memorySearchMode == "" {
		return model.AgentRunMemorySearchModeOff
	}
	return memorySearchMode
}

// allocateConversationMessageSequences 原子预留两个连续消息序号。
func allocateConversationMessageSequences(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	userID string,
) (int64, error) {
	const query = `
		UPDATE conversations
		SET
			next_message_sequence = next_message_sequence + 2,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND user_id = $2
			AND deleted_at IS NULL
		RETURNING next_message_sequence - 2
	`

	var firstSequence int64

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
		userID,
	).Scan(&firstSequence)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrConversationNotFound
	}
	if err != nil {
		return 0, err
	}

	return firstSequence, nil
}

// insertConversationMessage 插入一条会话消息。
func insertConversationMessage(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	sequenceNumber int64,
	role string,
	content string,
	status string,
) (*model.Message, error) {
	const query = `
		INSERT INTO messages (
			conversation_id,
			sequence_number,
			role,
			content,
			status
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING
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

	var message model.Message

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
		sequenceNumber,
		role,
		content,
		status,
	).Scan(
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

// attachMessagesToAgentRun 把两条消息关联到已经预留的运行记录。
func attachMessagesToAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	userMessageID string,
	assistantMessageID string,
) (*model.AgentRun, error) {
	const query = `
		UPDATE agent_runs
		SET
			user_message_id = $2,
			assistant_message_id = $3,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
		RETURNING
			id::text,
			conversation_id::text,
			user_message_id::text,
			assistant_message_id::text,
			mode,
			memory_search_mode,
			side_interaction_id::text,
			retry_of_run_id::text,
			request_id,
			status,
			started_at,
			finished_at,
			error_code,
			error_message,
			version,
			created_at,
			updated_at,

			answer_mode,
			execution_path,
			upgraded_from_simple,
			result_kind,
			check_strength,
			termination_reason,
			authoritative_message_id::text,
			source_run_id::text,
			solver_turns_started,
			model_requests_started,
			tool_calls_started,
			verification_turns_started,
			revision_count,
			charged_tokens,
			usage_estimated,
			config_version,
			prompt_version,
			schema_version,
			protocol_version
	`

	var run model.AgentRun

	err := tx.QueryRow(
		ctx,
		query,
		runID,
		userMessageID,
		assistantMessageID,
	).Scan(
		&run.ID,
		&run.ConversationID,
		&run.UserMessageID,
		&run.AssistantMessageID,
		&run.Mode,
		&run.MemorySearchMode,
		&run.SideInteractionID,
		&run.RetryOfRunID,
		&run.RequestID,
		&run.Status,
		&run.StartedAt,
		&run.FinishedAt,
		&run.ErrorCode,
		&run.ErrorMessage,
		&run.Version,
		&run.CreatedAt,
		&run.UpdatedAt,

		// 双路径事实必须在**同一条 UPDATE ... RETURNING**里读回：
		// 既不用请求参数伪造响应事实，也不在 COMMIT 之后另开一次读回
		// 制造新的不确定窗口。旧运行这些列为 NULL，读到的就是 nil。
		&run.AnswerMode,
		&run.ExecutionPath,
		&run.UpgradedFromSimple,
		&run.ResultKind,
		&run.CheckStrength,
		&run.TerminationReason,
		&run.AuthoritativeMessageID,
		&run.SourceRunID,
		&run.SolverTurnsStarted,
		&run.ModelRequestsStarted,
		&run.ToolCallsStarted,
		&run.VerificationTurnsStarted,
		&run.RevisionCount,
		&run.ChargedTokens,
		&run.UsageEstimated,
		&run.ConfigVersion,
		&run.PromptVersion,
		&run.SchemaVersion,
		&run.ProtocolVersion,
	)
	if err != nil {
		return nil, err
	}

	return &run, nil
}

package repository

import (
	"context" // 传递事务与查询的取消信号。
	"errors"  // 定义与识别仓储固定错误。
	"strings" // 判空受控文本。
	"time"    // 承载完成时间与图片使用期限。

	"github.com/jackc/pgx/v5"        // 使用事务、无记录错误与行扫描。
	"github.com/jackc/pgx/v5/pgconn" // 识别约束冲突并翻译成固定错误。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用受控常量与运行模型。
)

var (
	// ErrAgentRunFinalizeInvalid 表示完成事实的元数据组合不自洽（未写库）。
	ErrAgentRunFinalizeInvalid = errors.New(
		"agent run finalize metadata invalid",
	)

	// ErrClarificationSourceInvalid 表示通用补问来源不是"当前用户、当前可访问
	// 会话、真实已完成且结果类别为通用补问"的运行。
	//
	// 与"来源不存在""属于其他用户"统一成同一个固定错误：不回显记录归属，
	// 也不泄露跨用户记录是否存在。
	ErrClarificationSourceInvalid = errors.New(
		"clarification source run invalid",
	)

	// ErrAgentRunNotMainRun 表示该完成原语只服务主线运行。
	ErrAgentRunNotMainRun = errors.New(
		"agent run is not a main run",
	)

	// ErrAgentRunSourceMismatch 表示调用方给的来源运行与仓储已保存的来源不一致。
	//
	// 来源关系在创建时就已确定：完成阶段只能核对，不能改写，nil 也不代表"清空"。
	ErrAgentRunSourceMismatch = errors.New(
		"agent run source mismatch",
	)

	// ErrClarificationAnswerModeInvalid 表示通用补问继续缺少合法回答模式。
	ErrClarificationAnswerModeInvalid = errors.New(
		"clarification continuation answer mode invalid",
	)
)

// dualPathAgentRunColumns 是 agent_runs 的完整读取列清单（含本批新增列）。
//
// 共享的 agentRunColumns 保持旧口径不变（旁路、复习与图片澄清的读取面按它扫描）：
// 本批新增列的读取只走这一份专用清单与专用扫描器，避免无关调用点被连带改动。
const dualPathAgentRunColumns = agentRunColumns + `,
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

// scanDualPathAgentRun 按完整列清单扫描一次运行（含双路径元数据）。
//
// pgx.Row 只能扫描一次，因此这里按列序一次性写入全部目标（先旧列、后新列）。
func scanDualPathAgentRun(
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

// FinalizeMainRunInput 是一次主线运行的真实完成事实。
//
// 结果事实（结果类别、强度、终止原因、权威消息）与计量、版本元数据在同一条
// UPDATE 里收敛；未知/未适用一律用 nil，绝不用零值冒充已知。
type FinalizeMainRunInput struct {
	RunID string

	ExpectedVersion int

	FinishedAt time.Time

	// Content 是权威消息（正式答案或通用补问正文）的最终内容。
	Content string

	AnswerMode string

	ExecutionPath string

	UpgradedFromSimple *bool

	ResultKind string

	// CheckStrength 只描述正式答案的放行事实：通用补问必须为 nil。
	CheckStrength *string

	TerminationReason string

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

// CreateClarificationContinuationInput 是一次"通用补问继续"的创建输入。
type CreateClarificationContinuationInput struct {
	// SourceRunID 是权威来源运行（必须已完成且结果类别为通用补问）。
	SourceRunID string

	// ConversationID 是**URL 聊天会话**编号（不是登录设备会话）。
	//
	// 来源运行必须挂在这个会话上：仓储在事务内先锁 URL 会话，再要求来源会话与它
	// 相同，跨会话继续在这里被拦下。留空表示调用方未提供（内部调用/测试）。
	ConversationID string

	UserID string

	RequestID string

	UserContent string

	MemorySearchMode string

	// AnswerMode 是本次继续采用的回答模式（auto／concise／deep）。
	//
	// 它与运行 mode（main 等）和 MemorySearchMode 是三个互不顶替的维度：
	// 创建时保存、重放时逐字比较。
	AnswerMode string

	// ImageIDs 为空表示继承来源运行的完整有序图组；显式给出则替换整组。
	ImageIDs []string

	BoundTTL time.Duration

	// AdmitRequest 与普通创建同义：取得 request_id 创建资格、且来源资格与有效
	// 图组都校验完成之后才调用；重放分支绝不调用。nil 表示不扣减。
	AdmitRequest AdmitFunc
}

// DualPathRunMetadata 是一次运行的双路径元数据只读视图。
//
// 旧运行与旁路/复习运行在这些字段上为 nil：读取方不得把 nil 当成零值或
// "未核查"以外的任何含义。
type DualPathRunMetadata struct {
	RunID string

	Status string

	AnswerMode *string

	ExecutionPath *string

	UpgradedFromSimple *bool

	ResultKind *string

	CheckStrength *string

	TerminationReason *string

	AuthoritativeMessageID *string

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

// FinalizeMainRun 在一次事务里原子收敛权威消息、核心元数据与运行终态。
//
// 语义（卡片任务 13 §7.1.2）：
//   - 只有 pending/running 且版本相符的运行才能完成：取消、失败或已完成的运行
//     固定返回 ErrAgentRunStateConflict——迟到的核查结果永远不能覆盖取消/失败。
//   - 权威消息内容、结果事实、计量与版本元数据在同一事务内写入；任何一步失败
//     整体回滚，不会留下"消息已改、运行未完成"的半成品。
//   - 轻量步骤不在本事务内：轨迹失败与核心失败分开（卡片 §7.3.2）。
func (r *AgentRunRepository) FinalizeMainRun(
	ctx context.Context,
	input FinalizeMainRunInput,
) (*model.AgentRun, error) {

	if err := validateFinalizeMainRunInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	lockedRun, err := lockAgentRunForDualPathFinish(
		ctx,
		tx,
		input.RunID,
		input.ExpectedVersion,
	)
	if err != nil {
		return nil, err
	}

	// 该原语只服务主线运行：旁路与复习运行有自己的完成路径与权威关联。
	if lockedRun.Mode != model.AgentRunModeMain {
		return nil, ErrAgentRunNotMainRun
	}

	// 来源关系的权威在仓储已保存的值：输入的 SourceRunID 只作一致性核验，
	// nil 不代表清空，也不允许改写成另一个来源。
	if input.SourceRunID != nil {
		if lockedRun.SourceRunID == nil ||
			*lockedRun.SourceRunID != *input.SourceRunID {
			return nil, ErrAgentRunSourceMismatch
		}
	}

	if lockedRun.AssistantMessageID == nil {
		return nil, ErrAgentRunStateConflict
	}

	if err := updateAssistantMessageForFinish(
		ctx,
		tx,
		*lockedRun.AssistantMessageID,
		lockedRun.ConversationID,
		input.Content,
		model.MessageStatusCompleted,
	); err != nil {
		return nil, err
	}

	updatedRun, err := updateDualPathFinalRun(ctx, tx, lockedRun, input)
	if err != nil {
		return nil, err
	}

	// COMMIT 错误区分"确定回滚"（pgx 明确报 ROLLBACK，可走普通失败路径）与
	// **结果未知**（ErrAgentRunCommitOutcomeUnknown，必须保守收口）。
	if err := commitAgentRunTx(ctx, tx); err != nil {
		return nil, err
	}

	return updatedRun, nil
}

// GetDualPathRunMetadata 读取一次运行的双路径元数据（只读、不含正文）。
func (r *AgentRunRepository) GetDualPathRunMetadata(
	ctx context.Context,
	runID string,
) (*DualPathRunMetadata, error) {
	return getDualPathRunMetadataWith(ctx, r.db, runID)
}

// getDualPathRunMetadataWith 在给定 queryer（事务或连接池）上读取双路径元数据。
//
// 事务内版本服务于创建/重试的**权威读取**：重试继承与幂等指纹都必须读同一个
// 快照，不能另借连接。
func getDualPathRunMetadataWith(
	ctx context.Context,
	queryer agentRunQueryer,
	runID string,
) (*DualPathRunMetadata, error) {

	const query = `
		SELECT
			id::text,
			status,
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
		FROM agent_runs
		WHERE id = $1
	`

	var metadata DualPathRunMetadata
	err := queryer.QueryRow(ctx, query, runID).Scan(
		&metadata.RunID,
		&metadata.Status,
		&metadata.AnswerMode,
		&metadata.ExecutionPath,
		&metadata.UpgradedFromSimple,
		&metadata.ResultKind,
		&metadata.CheckStrength,
		&metadata.TerminationReason,
		&metadata.AuthoritativeMessageID,
		&metadata.SourceRunID,
		&metadata.SolverTurnsStarted,
		&metadata.ModelRequestsStarted,
		&metadata.ToolCallsStarted,
		&metadata.VerificationTurnsStarted,
		&metadata.RevisionCount,
		&metadata.ChargedTokens,
		&metadata.UsageEstimated,
		&metadata.ConfigVersion,
		&metadata.PromptVersion,
		&metadata.SchemaVersion,
		&metadata.ProtocolVersion,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	return &metadata, nil
}

// CreateClarificationContinuation 原子创建"通用补问继续"的一次新运行。
//
// 语义（卡片任务 13 §7.1.3、§7.1.4、§7.2.1）：
//   - 来源必须是当前用户、当前可访问会话、真实已完成且结果类别为通用补问的
//     运行：来源运行在同事务内加锁核验，不能只证明两行各自存在。
//   - 通用补问继续是新运行与新预算，不是断点恢复，也不是图片澄清的一次性
//     pending→resolved；原来源运行不可改写。
//   - 新补充不带新图时继承来源的完整有序图组；显式新图替换整组。继承与替换
//     都走同一条严格绑定（用户、状态、到期时间、ordinal、实际引用关系）。
//   - 同 request_id 同内容重放返回既有结果且不重复延期；异内容固定冲突。
func (r *AgentRunRepository) CreateClarificationContinuation(
	ctx context.Context,
	input CreateClarificationContinuationInput,
) (*AgentRunTurn, error) {

	normalizedImageIDs, err := normalizeAIImageBindingInput(
		input.ImageIDs,
		input.BoundTTL,
	)
	if err != nil {
		return nil, err
	}
	if !model.IsAnswerMode(input.AnswerMode) {
		return nil, ErrClarificationAnswerModeInvalid
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// **通用继续**的实际加锁顺序（与普通创建、重试都不同）：
	//   ① 来源运行只读读出会话编号（不加锁）
	//   ② URL 会话行锁（lockOwnedConversation）
	//   ③ 来源运行行锁（lockClarificationSourceRun）
	//   ④ request_id 唯一预留
	//   ⑤ 图片行锁
	//   ⑥ 准入回调（来源资格与有效图组都核验通过之后）
	// 有界等待固定 5 秒常量；请求取消优先传播（ctx 取消立即中止等待）。
	if _, err := tx.Exec(ctx, setAgentRunLockTimeoutStatement); err != nil {
		return nil, classifyCreateWaitError(err)
	}

	// ① 只读读出来源会话编号：加锁顺序与既有创建路径一致（会话 → 运行 → 图片）。
	var sourceConversationID string
	err = tx.QueryRow(
		ctx,
		`SELECT conversation_id::text FROM agent_runs WHERE id = $1`,
		input.SourceRunID,
	).Scan(&sourceConversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrClarificationSourceInvalid
	}
	if err != nil {
		return nil, err
	}

	// ② 锁会话：归属与"未软删除"在这里核验。
	//
	// 会话不可访问（不存在、属于其他用户、已软删除）与"来源不是可用的通用补问
	// 运行"统一为同一个固定错误：调用方无法据此区分"记录不存在"与"存在但无权
	// 访问"，也不泄露来源属于何种结果类别。
	// ②-0 URL 会话与来源会话必须在**一致性边界内**核对：先锁 URL 会话（归属 +
	// 未软删除），再要求来源运行确实挂在这个会话上。跨会话继续在这里被拦下，
	// 与"来源不可用"统一为同一个固定错误，不泄露来源存在性。
	urlConversationID := input.ConversationID
	if urlConversationID == "" {
		urlConversationID = sourceConversationID
	}
	if urlConversationID != sourceConversationID {
		return nil, ErrClarificationSourceInvalid
	}

	if err := lockOwnedConversation(
		ctx,
		tx,
		urlConversationID,
		input.UserID,
	); err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return nil, ErrClarificationSourceInvalid
		}
		return nil, classifyCreateWaitError(err)
	}

	// ③ 锁来源运行并核验：完成状态、通用补问类别、与来源会话的真实消息关联。
	if err := lockClarificationSourceRun(
		ctx,
		tx,
		input.SourceRunID,
		sourceConversationID,
	); err != nil {
		return nil, err
	}

	// ④ 有效图组：显式新图替换整组；空则继承来源运行的完整有序图组。
	bindingImageIDs := normalizedImageIDs
	if len(bindingImageIDs) == 0 {
		inherited, err := inheritedImageIDsFromSourceRun(
			ctx,
			tx,
			input.SourceRunID,
		)
		if err != nil {
			return nil, err
		}
		bindingImageIDs = inherited
	}

	runID, err := reservePendingAgentRun(
		ctx,
		tx,
		sourceConversationID,
		input.RequestID,
		input.MemorySearchMode,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 重放比较的是**有效图组**（继承或替换后的实际业务事实），不是原始输入。
		// 判定在**当前事务**上完成；本分支零准入、不延期、不新增引用。
		return r.getClarificationReplayWith(
			ctx,
			tx,
			input,
			bindingImageIDs,
			sourceConversationID,
		)
	}
	if err != nil {
		return nil, classifyAgentRunInsertError(err)
	}

	if err := attachClarificationSource(
		ctx,
		tx,
		runID,
		input.SourceRunID,
		input.AnswerMode,
	); err != nil {
		return nil, err
	}

	// 图片在预留运行之后、分配消息序号之前锁定并延期：任一张不满足条件都会让
	// 整个事务回滚，不会留下部分延期，也不会产生只有一半引用的消息。
	var boundImages []model.AIImage

	if len(bindingImageIDs) > 0 {
		boundImages, err = lockAndExtendAIImagesForBinding(
			ctx,
			tx,
			input.UserID,
			bindingImageIDs,
			input.BoundTTL,
		)
		if err != nil {
			return nil, err
		}
	}

	// 新建分支：**来源资格与有效图组校验完成之后**才扣限流额度。
	// 重放分支在上面提前返回，绝不调用准入。
	if err := admitRequest(ctx, input.AdmitRequest); err != nil {
		return nil, err
	}

	firstSequence, err := allocateConversationMessageSequences(
		ctx,
		tx,
		sourceConversationID,
		input.UserID,
	)
	if err != nil {
		return nil, err
	}

	userMessage, err := insertConversationMessage(
		ctx,
		tx,
		sourceConversationID,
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
		sourceConversationID,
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

	// 既有 attach 路径的 RETURNING 列清单不含本批新增列：在同一事务内按完整列清单
	// 重新读回本次运行，返回给调用方的事实（含来源运行关联）才是完整的。
	run, err = readAgentRunInTx(ctx, tx, run.ID)
	if err != nil {
		return nil, err
	}

	turn := &AgentRunTurn{
		UserMessage:      *userMessage,
		AssistantMessage: *assistantMessage,
		Run:              *run,
	}

	if len(boundImages) > 0 {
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

// lockAgentRunForDualPathFinish 锁定符合"版本相符且仍在进行中"的运行。
//
// 终态（completed/failed/cancelled）与版本不符统一返回 ErrAgentRunStateConflict：
// 取消/失败赢得竞争之后，迟到的完成事实不能再改写终态。
func lockAgentRunForDualPathFinish(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	expectedVersion int,
) (*model.AgentRun, error) {

	const query = `
		SELECT` + dualPathAgentRunColumns + `
		FROM agent_runs
		WHERE id = $1
			AND version = $2
			AND status IN ('pending', 'running')
		FOR UPDATE
	`

	run, err := scanDualPathAgentRun(tx.QueryRow(ctx, query, runID, expectedVersion))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunStateConflict
	}
	if err != nil {
		return nil, err
	}
	return run, nil
}

// updateDualPathFinalRun 写入完成终态与全部双路径元数据（同事务、CAS）。
func updateDualPathFinalRun(
	ctx context.Context,
	tx pgx.Tx,
	lockedRun *model.AgentRun,
	input FinalizeMainRunInput,
) (*model.AgentRun, error) {

	const query = `
		UPDATE agent_runs
		SET
			status = 'completed',
			started_at = COALESCE(started_at, $3),
			finished_at = $3,
			answer_mode = $4,
			execution_path = $5,
			upgraded_from_simple = $6,
			result_kind = $7,
			check_strength = $8,
			termination_reason = $9,
			authoritative_message_id = $10::uuid,
			solver_turns_started = $11,
			model_requests_started = $12,
			tool_calls_started = $13,
			verification_turns_started = $14,
			revision_count = $15,
			charged_tokens = $16,
			usage_estimated = $17,
			config_version = $18,
			prompt_version = $19,
			schema_version = $20,
			protocol_version = $21,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
			AND status IN ('pending', 'running')
		RETURNING` + dualPathAgentRunColumns

	run, err := scanDualPathAgentRun(tx.QueryRow(
		ctx,
		query,
		lockedRun.ID,
		lockedRun.Version,
		input.FinishedAt,
		input.AnswerMode,
		input.ExecutionPath,
		input.UpgradedFromSimple,
		input.ResultKind,
		input.CheckStrength,
		input.TerminationReason,
		*lockedRun.AssistantMessageID,
		input.SolverTurnsStarted,
		input.ModelRequestsStarted,
		input.ToolCallsStarted,
		input.VerificationTurnsStarted,
		input.RevisionCount,
		input.ChargedTokens,
		input.UsageEstimated,
		input.ConfigVersion,
		input.PromptVersion,
		input.SchemaVersion,
		input.ProtocolVersion,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunStateConflict
	}
	if err != nil {
		return nil, err
	}
	return run, nil
}

// readAgentRunInTx 在既有事务内按完整列清单读回一次运行。
func readAgentRunInTx(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
) (*model.AgentRun, error) {

	const query = `
		SELECT` + dualPathAgentRunColumns + `
		FROM agent_runs
		WHERE id = $1
	`

	run, err := scanDualPathAgentRun(tx.QueryRow(ctx, query, runID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}
	return run, nil
}

// lockClarificationSourceRun 锁定并核验通用补问来源运行。
//
// 核验口径：状态必须已完成、结果类别必须是通用补问，且权威原题与权威结果两条
// 消息必须真的挂在来源会话上（"两行各自存在"不足以构成权威来源）。
func lockClarificationSourceRun(
	ctx context.Context,
	tx pgx.Tx,
	sourceRunID string,
	expectedConversationID string,
) error {

	const query = `
		SELECT conversation_id::text, status, result_kind,
		       user_message_id::text, authoritative_message_id::text
		FROM agent_runs
		WHERE id = $1
		FOR UPDATE
	`

	var conversationID string
	var status string
	var resultKind, userMessageID, authoritativeMessageID *string

	err := tx.QueryRow(ctx, query, sourceRunID).Scan(
		&conversationID,
		&status,
		&resultKind,
		&userMessageID,
		&authoritativeMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrClarificationSourceInvalid
	}
	if err != nil {
		return err
	}

	if conversationID != expectedConversationID {
		return ErrClarificationSourceInvalid
	}
	if status != model.AgentRunStatusCompleted {
		return ErrClarificationSourceInvalid
	}
	if resultKind == nil || *resultKind != model.AgentRunResultKindClarification {
		return ErrClarificationSourceInvalid
	}
	if userMessageID == nil || authoritativeMessageID == nil {
		return ErrClarificationSourceInvalid
	}

	// 真实消息关联：两条消息必须同属来源会话。
	var linkedMessages int
	if err := tx.QueryRow(
		ctx,
		`SELECT COUNT(*)
		 FROM messages
		 WHERE id IN ($1::uuid, $2::uuid)
		   AND conversation_id = $3::uuid`,
		*userMessageID,
		*authoritativeMessageID,
		conversationID,
	).Scan(&linkedMessages); err != nil {
		return err
	}
	if linkedMessages != 2 {
		return ErrClarificationSourceInvalid
	}
	return nil
}

// inheritedImageIDsFromSourceRun 读回来源运行的完整有序图组。
//
// 来源运行的权威原题消息是继承来源：按 ordinal 升序读取，顺序即语义顺序。
func inheritedImageIDsFromSourceRun(
	ctx context.Context,
	tx pgx.Tx,
	sourceRunID string,
) ([]string, error) {

	const query = `
		SELECT user_message_id::text
		FROM agent_runs
		WHERE id = $1
	`

	var userMessageID *string
	if err := tx.QueryRow(ctx, query, sourceRunID).Scan(&userMessageID); err != nil {
		return nil, err
	}
	if userMessageID == nil {
		return nil, nil
	}

	images, err := listMessageImages(ctx, tx, *userMessageID)
	if err != nil {
		return nil, err
	}
	return aiImageIDsOf(images), nil
}

// attachClarificationSource 写入来源关系与本次回答模式（创建时保存）。
func attachClarificationSource(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	sourceRunID string,
	answerMode string,
) error {

	const query = `
		UPDATE agent_runs
		SET
			source_run_id = $2::uuid,
			answer_mode = $3,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
	`

	tag, err := tx.Exec(ctx, query, runID, sourceRunID, answerMode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrAgentRunStateConflict
	}
	return nil
}

// classifyAgentRunInsertError 把预留运行时的约束冲突翻译成固定错误。
func classifyAgentRunInsertError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code == "23503" && pgErr.ConstraintName == "agent_runs_conversation_id_fkey" {
			return ErrConversationNotFound
		}
		if pgErr.Code == "23505" &&
			pgErr.ConstraintName == "idx_agent_runs_conversation_mode_active_unique" {
			return ErrAgentRunActiveConflict
		}
		// 锁等待超时只由 SQLSTATE 55P03 产生；其它数据库错误一律原样上抛，
		// 不会被误映射成"准入等待超时"。
		if pgErr.Code == lockNotAvailableSQLState {
			return ErrAgentRunAdmissionTimeout
		}
	}
	return err
}

// getClarificationReplay 处理"同 request_id 已存在"的通用补问重放。
//
// 同号同内容（来源运行、补充文本与规范化图组全部一致）返回既有结果，且**不重复
// 延期图片、不新增版本**；同号异内容固定冲突。判定只读取既有事实，不写任何行。
func (r *AgentRunRepository) getClarificationReplay(
	ctx context.Context,
	input CreateClarificationContinuationInput,
	normalizedImageIDs []string,
	sourceConversationID string,
) (*AgentRunTurn, error) {
	return r.getClarificationReplayWith(
		ctx, r.db, input, normalizedImageIDs, sourceConversationID,
	)
}

// getClarificationReplayWith 在给定 queryer（事务或连接池）上判定"重放还是冲突"。
//
// 事务内版本服务于创建流程：判定必须在**当前事务**上完成——
// 不在持锁期间另借连接，也不再"先回滚、再在事务外查询"。
func (r *AgentRunRepository) getClarificationReplayWith(
	ctx context.Context,
	queryer agentRunQueryer,
	input CreateClarificationContinuationInput,
	normalizedImageIDs []string,
	sourceConversationID string,
) (*AgentRunTurn, error) {

	const runQuery = `
		SELECT
			id::text,
			conversation_id::text,
			source_run_id::text,
			answer_mode,
			user_message_id::text,
			assistant_message_id::text
		FROM agent_runs
		WHERE request_id = $1
	`

	var runID, conversationID string
	var sourceRunID, answerMode *string
	var userMessageID, assistantMessageID *string

	err := queryer.QueryRow(ctx, runQuery, input.RequestID).Scan(
		&runID,
		&conversationID,
		&sourceRunID,
		&answerMode,
		&userMessageID,
		&assistantMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunRequestConflict
	}
	if err != nil {
		return nil, err
	}

	if conversationID != sourceConversationID ||
		sourceRunID == nil || *sourceRunID != input.SourceRunID ||
		answerMode == nil || *answerMode != input.AnswerMode ||
		userMessageID == nil || assistantMessageID == nil {
		return nil, ErrAgentRunRequestConflict
	}

	var userContent string
	if err := queryer.QueryRow(
		ctx,
		`SELECT content FROM messages WHERE id = $1::uuid`,
		*userMessageID,
	).Scan(&userContent); err != nil {
		return nil, err
	}
	if userContent != input.UserContent {
		return nil, ErrAgentRunRequestConflict
	}

	images, err := listMessageImages(ctx, queryer, *userMessageID)
	if err != nil {
		return nil, err
	}
	if !sameOrderedAIImageIDs(aiImageIDsOf(images), normalizedImageIDs) {
		return nil, ErrAgentRunRequestConflict
	}

	turn, err := r.getTurnByRequestIDWith(ctx, queryer, input.RequestID)
	if err != nil {
		return nil, err
	}
	if len(images) > 0 {
		turn.Images = images
	}
	return turn, nil
}

// getTurnByRequestID 读回一次运行的完整对话轮次。
func (r *AgentRunRepository) getTurnByRequestID(
	ctx context.Context,
	requestID string,
) (*AgentRunTurn, error) {
	return r.getTurnByRequestIDWith(ctx, r.db, requestID)
}

// getTurnByRequestIDWith 在给定 queryer（事务或连接池）上读回完整轮次。
func (r *AgentRunRepository) getTurnByRequestIDWith(
	ctx context.Context,
	queryer agentRunQueryer,
	requestID string,
) (*AgentRunTurn, error) {

	const runQuery = `
		SELECT` + dualPathAgentRunColumns + `
		FROM agent_runs
		WHERE request_id = $1
	`

	run, err := scanDualPathAgentRun(queryer.QueryRow(ctx, runQuery, requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	turn := &AgentRunTurn{Run: *run}

	if run.UserMessageID != nil {
		message, err := r.getMessageByIDWith(ctx, queryer, *run.UserMessageID)
		if err != nil {
			return nil, err
		}
		turn.UserMessage = *message
	}
	if run.AssistantMessageID != nil {
		message, err := r.getMessageByIDWith(ctx, queryer, *run.AssistantMessageID)
		if err != nil {
			return nil, err
		}
		turn.AssistantMessage = *message
	}
	return turn, nil
}

// getMessageByIDWith 在给定 queryer（事务或连接池）上按编号读取一条消息。
func (r *AgentRunRepository) getMessageByIDWith(
	ctx context.Context,
	queryer agentRunQueryer,
	messageID string,
) (*model.Message, error) {

	const query = `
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
		FROM messages
		WHERE id = $1::uuid
	`

	var message model.Message
	err := queryer.QueryRow(ctx, query, messageID).Scan(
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
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}
	return &message, nil
}

// getMessageByID 按编号读取一条消息（连接池版本）。
func (r *AgentRunRepository) getMessageByID(
	ctx context.Context,
	messageID string,
) (*model.Message, error) {
	return r.getMessageByIDWith(ctx, r.db, messageID)
}

// validateFinalizeMainRunInput 在写库之前核对完成事实的组合自洽性。
//
// 数据库 CHECK 仍是最后一道防线；这里提前给出固定错误，避免把组合错误伪装成
// 约束错误，也让调用方在事务之前就失败。
func validateFinalizeMainRunInput(input FinalizeMainRunInput) error {
	if strings.TrimSpace(input.RunID) == "" {
		return ErrAgentRunFinalizeInvalid
	}
	if input.ExpectedVersion < 1 {
		return ErrAgentRunFinalizeInvalid
	}
	if input.FinishedAt.IsZero() {
		return ErrAgentRunFinalizeInvalid
	}
	if strings.TrimSpace(input.Content) == "" {
		return ErrAgentRunFinalizeInvalid
	}
	if !model.IsAnswerMode(input.AnswerMode) {
		return ErrAgentRunFinalizeInvalid
	}
	if !model.IsExecutionPath(input.ExecutionPath) {
		return ErrAgentRunFinalizeInvalid
	}
	if !model.IsAgentRunResultKind(input.ResultKind) {
		return ErrAgentRunFinalizeInvalid
	}
	if !model.IsTerminationReason(input.TerminationReason) {
		return ErrAgentRunFinalizeInvalid
	}
	if input.UpgradedFromSimple != nil {
		if *input.UpgradedFromSimple && input.ExecutionPath != model.ExecutionPathAgent {
			return ErrAgentRunFinalizeInvalid
		}
	}
	if input.SourceRunID != nil && strings.TrimSpace(*input.SourceRunID) == "" {
		return ErrAgentRunFinalizeInvalid
	}
	if input.ResultKind == model.AgentRunResultKindClarification {
		if input.CheckStrength != nil {
			return ErrAgentRunFinalizeInvalid
		}
		if input.TerminationReason != model.TerminationReasonClarificationReleased {
			return ErrAgentRunFinalizeInvalid
		}
		return nil
	}
	// 正式答案：强度必须有值且与路径自洽。
	if input.TerminationReason != model.TerminationReasonAnswerReleased {
		return ErrAgentRunFinalizeInvalid
	}
	if input.CheckStrength == nil || !model.IsCheckStrength(*input.CheckStrength) {
		return ErrAgentRunFinalizeInvalid
	}
	if *input.CheckStrength == model.CheckStrengthSemantic &&
		input.ExecutionPath != model.ExecutionPathAgent {
		return ErrAgentRunFinalizeInvalid
	}
	return nil
}

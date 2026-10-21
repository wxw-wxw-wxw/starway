package repository

import (
	"context" // 传递事务、数据库查询的取消信号和超时。
	"encoding/json"
	"errors" // 定义和识别仓储层错误。
	"strings"
	"time"         // 表示运行完成时间与图片延期周期。
	"unicode/utf8" // 按字符计数，与迁移里的 char_length 口径一致。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务和无记录错误。
	"github.com/jackc/pgx/v5/pgconn"  // 识别 PostgreSQL 唯一索引与外键约束错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用澄清、运行与图片模型。
)

var (
	// ErrImageClarificationNotFound 表示澄清不存在或不属于当前用户。
	//
	// 两种情况共用同一个错误：调用方无法据此判断某条澄清是否真实存在，
	// 跨用户读取不会变成一次存在性探测。
	ErrImageClarificationNotFound = errors.New(
		"image clarification not found",
	)

	// ErrImageClarificationConflict 表示澄清已解决或已废弃，且本次请求与既有
	// 结果不一致；也可能是请求编号被别的记录占用。属于稳定冲突，重试不会成功。
	ErrImageClarificationConflict = errors.New(
		"image clarification conflict",
	)

	// ErrImageClarificationAnswerInvalid 表示回答文本不合法：空、超长、
	// 非法 UTF-8 或未规范化。
	ErrImageClarificationAnswerInvalid = errors.New(
		"image clarification answer invalid",
	)

	// ErrImageClarificationStateConflict 表示澄清、来源运行、消息或分析之间的
	// 结构关系不成立，无法在不产生半状态的前提下继续。
	ErrImageClarificationStateConflict = errors.New(
		"image clarification state conflict",
	)

	// ErrImageClarificationUnavailable 表示数据库依赖失败，无法安全确认澄清
	// 状态。出现它时调用方不得假设"没有发生写入"。
	ErrImageClarificationUnavailable = errors.New(
		"image clarification unavailable",
	)
)

// imageClarificationQuestionMaxLength 是澄清问题的字符上限。
//
// 与内部协议里 clarification_question 的上限一致；数据库列是 VARCHAR(2000)，
// 比协议宽，所以这里必须自己收口，不能指望列长度兜底。
const imageClarificationQuestionMaxLength = 1000

// imageClarifications 表的唯一索引与外键约束名。
//
// 它们只用于把数据库约束映射成稳定业务错误，绝不进入对外错误文本。
const (
	imageClarificationSourceMessageUnique         = "image_clarifications_source_message_id_key"
	imageClarificationPendingConversationUnique   = "idx_image_clarifications_pending_conversation"
	imageClarificationAnswerRequestIDUnique       = "idx_image_clarifications_answer_request_id_unique"
	imageClarificationContinuationRequestIDUnique = "idx_image_clarifications_continuation_request_id_unique"
	imageClarificationConversationIDForeignKey    = "image_clarifications_conversation_id_fkey"
	imageClarificationSourceMessageIDForeignKey   = "image_clarifications_source_message_id_fkey"
	imageClarificationSourceRunIDForeignKey       = "image_clarifications_source_run_id_fkey"
	agentRunActiveMainUnique                      = "idx_agent_runs_conversation_mode_active_unique"
)

// imageClarificationColumnExpressions 是澄清表全部 13 列的读取表达式。
//
// 不带表别名，供 INSERT/UPDATE 的 RETURNING 使用；带连接的查询改用
// imageClarificationColumns 生成带别名的列表。
var imageClarificationColumnExpressions = []string{
	"id::text",
	"conversation_id::text",
	"source_message_id::text",
	"source_run_id::text",
	"question_content",
	"answer_content",
	"status",
	"answer_request_id",
	"continuation_request_id",
	"resolved_at",
	"created_at",
	"updated_at",
	"version",
}

// imageClarificationColumnList 是不带表别名的读取列表。
var imageClarificationColumnList = imageClarificationColumns("")

// imageClarificationColumns 生成澄清表的读取列表。
func imageClarificationColumns(
	alias string,
) string {
	columns := make([]string, 0, len(imageClarificationColumnExpressions))

	for _, expression := range imageClarificationColumnExpressions {
		if alias == "" {
			columns = append(columns, expression)

			continue
		}

		columns = append(columns, alias+"."+expression)
	}

	return "\n\t\t" + strings.Join(columns, ",\n\t\t") + "\n"
}

// CompleteAgentRunWithImageClarificationInput 是原子完成原运行并创建待处理澄清的全部输入。
//
// 不含清晰问题以外的分析内容：澄清问题必须与分析行里已有的问题完全一致，
// 服务层不能借这个接口伪造或改写问题。也不含用户编号：调用方在进入本方法前
// 已经通过运行时上下文完成授权，方法内部只认运行编号与版本。
type CompleteAgentRunWithImageClarificationInput struct {
	RunID string

	ExpectedVersion int

	FinishedAt time.Time

	ClarificationQuestion string
}

// CompleteAgentRunWithImageClarificationResult 是提交后返回的最终事实。
//
// 两个字段都来自同一次提交的 RETURNING 结果：调用方必须使用它们，而不是
// 提交前的快照，否则写进 SSE 的澄清编号可能与已提交的行不一致。
type CompleteAgentRunWithImageClarificationResult struct {
	Run model.AgentRun

	Clarification model.ImageClarification
}

// ResolveImageClarificationInput 是回答澄清并继续主线运行的全部输入。
type ResolveImageClarificationInput struct {
	UserID string

	ClarificationID string

	RequestID string

	// AnswerContent 必须是已经规范化的回答：首尾无空白、1～2000 字符。
	AnswerContent string

	// BoundTTL 是复制过来的原图相对延期周期，必须大于零。
	BoundTTL time.Duration
}

// ResolveImageClarificationResult 是回答澄清的结果。
//
// Replayed 为真表示这次调用没有写入任何数据，返回的是此前已经解决的同一组
// 运行与消息。
type ResolveImageClarificationResult struct {
	Clarification model.ImageClarification

	Turn AgentRunTurn

	Replayed bool
}

// AgentRunClarificationContext 是澄清继续运行必须携带的强制上下文。
//
// 三个字段共同构成 Python 侧的澄清提示：原问题、产生澄清的完整视觉分析、
// 以及澄清行本身（含问题与回答）。它只在运行确实由澄清继续派生时返回。
type AgentRunClarificationContext struct {
	Clarification model.ImageClarification

	SourceQuestion string

	SourceAnalysis model.MessageVisionAnalysis
}

// ImageClarificationRepository 提供澄清问答的读取与回答能力。
type ImageClarificationRepository struct {
	db *pgxpool.Pool
}

// NewImageClarificationRepository 创建澄清数据访问对象。
func NewImageClarificationRepository(
	db *pgxpool.Pool,
) *ImageClarificationRepository {
	return &ImageClarificationRepository{
		db: db,
	}
}

// imageClarificationScanTargets 返回澄清表 13 列的扫描目标。
//
// 扫描目标按列清单顺序生成，供需要在同一行里多取一列的查询复用：
// 列顺序只在这一处定义，读列表与扫描目标不会各自漂移。
func imageClarificationScanTargets(
	clarification *model.ImageClarification,
) []any {
	return []any{
		&clarification.ID,
		&clarification.ConversationID,
		&clarification.SourceMessageID,
		&clarification.SourceRunID,
		&clarification.QuestionContent,
		&clarification.AnswerContent,
		&clarification.Status,
		&clarification.AnswerRequestID,
		&clarification.ContinuationRequestID,
		&clarification.ResolvedAt,
		&clarification.CreatedAt,
		&clarification.UpdatedAt,
		&clarification.Version,
	}
}

// scanImageClarification 扫描 image_clarifications 的全部 13 个字段。
func scanImageClarification(
	row pgx.Row,
) (*model.ImageClarification, error) {
	var clarification model.ImageClarification

	if err := row.Scan(
		imageClarificationScanTargets(&clarification)...,
	); err != nil {
		return nil, err
	}

	return &clarification, nil
}

// CompleteWithImageClarification 原子完成原运行、完成助手消息并创建待处理澄清。
//
// 事务内的锁顺序与回答路径一致，只是缺少"继续运行"这一段：
// conversations → image_clarifications → 源 agent_runs → 源 messages →
// message_vision_analyses。锁顺序固定是为了让"完成"与"回答"两条路径并发
// 时按同一方向排队，不会互相持有对方需要的锁。
//
// 运行编号先做非锁预读拿到会话编号，再用会话行锁把这段判断固定下来：预读之后、
// 加锁之前会话或运行可能被改写，因此拿到会话锁后必须重新按版本与状态校验运行，
// 不能把预读结果当成已授权事实。
func (r *AgentRunRepository) CompleteWithImageClarification(
	ctx context.Context,
	input CompleteAgentRunWithImageClarificationInput,
) (*CompleteAgentRunWithImageClarificationResult, error) {
	runID, err := requireAIImageUUID(input.RunID)
	if err != nil {
		return nil, ErrInvalidVisionAnalysisInput
	}

	question, err := requireImageClarificationQuestion(
		input.ClarificationQuestion,
	)
	if err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// 非锁预读：只取会话编号与两条消息编号，任何授权判断都不依赖它。
	preRead, err := readImageClarificationRunPreRead(ctx, tx, runID)
	if err != nil {
		return nil, err
	}

	if err := lockConversationForClarification(
		ctx,
		tx,
		preRead.ConversationID,
	); err != nil {
		return nil, err
	}

	// 拿到会话锁后重新校验运行：版本、状态、模式与会话归属都在这一步复核。
	lockedRun, err := lockRunningMainAgentRunForClarification(
		ctx,
		tx,
		runID,
		preRead.ConversationID,
		input.ExpectedVersion,
	)
	if err != nil {
		return nil, err
	}

	if lockedRun.UserMessageID == nil ||
		lockedRun.AssistantMessageID == nil ||
		*lockedRun.UserMessageID != preRead.UserMessageID ||
		*lockedRun.AssistantMessageID != preRead.AssistantMessageID {
		return nil, ErrImageClarificationStateConflict
	}

	if err := requireClarificationRunMessages(
		ctx,
		tx,
		preRead.ConversationID,
		preRead.UserMessageID,
		preRead.AssistantMessageID,
	); err != nil {
		return nil, err
	}

	analysisStatus, analysisQuestion, err := lockImageClarificationAnalysis(
		ctx,
		tx,
		runID,
		preRead.UserMessageID,
	)
	if err != nil {
		return nil, err
	}

	// 只认 needs_clarification 的分析：普通 sufficient 结果走原来的完成路径，
	// 这里放行会让"没有疑点也建一条待处理澄清"成为可能。
	if analysisStatus != model.VisionAnalysisStatusNeedsClarification {
		return nil, ErrImageClarificationStateConflict
	}

	// 问题必须与分析里的完全一致：服务层可以决定什么时候完成，但不能改写
	// 学生看到的问题，否则数据库里的分析与会话历史会对不上。
	if analysisQuestion != question {
		return nil, ErrImageClarificationStateConflict
	}

	// 同会话旧 pending 先废弃再插入：同会话最多一条待处理是部分唯一索引强制的，
	// 顺序反了会撞索引，顺序对了则不会出现两条待处理。
	if err := abandonPendingImageClarifications(
		ctx,
		tx,
		preRead.ConversationID,
	); err != nil {
		return nil, err
	}

	if err := updateAssistantMessageForFinish(
		ctx,
		tx,
		preRead.AssistantMessageID,
		preRead.ConversationID,
		question,
		model.MessageStatusCompleted,
	); err != nil {
		return nil, err
	}

	updatedRun, err := updateFinishedAgentRun(
		ctx,
		tx,
		lockedRun,
		finishAgentRunInput{
			expectedVersion: input.ExpectedVersion,
			finishedAt:      input.FinishedAt,
			runStatus:       model.AgentRunStatusCompleted,
		},
	)
	if err != nil {
		return nil, err
	}

	clarification, err := insertPendingImageClarification(
		ctx,
		tx,
		preRead.ConversationID,
		preRead.UserMessageID,
		runID,
		question,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		// 提交返回错误时这一组写入可能已经生效：只报告无法安全确认状态，
		// 既不报告成功，也不谎称已经回滚。
		return nil, ErrImageClarificationUnavailable
	}

	return &CompleteAgentRunWithImageClarificationResult{
		Run:           *updatedRun,
		Clarification: *clarification,
	}, nil
}

// imageClarificationRunPreRead 是完成路径的非锁预读结果。
type imageClarificationRunPreRead struct {
	ConversationID string

	UserMessageID string

	AssistantMessageID string
}

// readImageClarificationRunPreRead 非锁读取运行所属会话与两条消息编号。
func readImageClarificationRunPreRead(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
) (imageClarificationRunPreRead, error) {
	const query = `
		SELECT
			conversation_id::text,
			user_message_id::text,
			assistant_message_id::text
		FROM agent_runs
		WHERE id = $1::uuid
			AND mode = 'main'
	`

	var result imageClarificationRunPreRead

	err := tx.QueryRow(ctx, query, runID).Scan(
		&result.ConversationID,
		&result.UserMessageID,
		&result.AssistantMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrAgentRunNotFound
	}
	if err != nil {
		return result, err
	}

	return result, nil
}

// lockConversationForClarification 在澄清事务里锁住会话行。
//
// 完成路径没有用户编号可用（调用方已经完成授权），因此这里只锁行、不判归属；
// 回答路径用的是带归属校验的 lockOwnedConversation。
func lockConversationForClarification(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
) error {
	const query = `
		SELECT id
		FROM conversations
		WHERE id = $1::uuid
			AND deleted_at IS NULL
		FOR UPDATE
	`

	var lockedID string

	err := tx.QueryRow(ctx, query, conversationID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrImageClarificationStateConflict
	}
	if err != nil {
		return err
	}

	return nil
}

// lockRunningMainAgentRunForClarification 锁定符合版本与状态的运行。
func lockRunningMainAgentRunForClarification(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	conversationID string,
	expectedVersion int,
) (*model.AgentRun, error) {
	const query = `
		SELECT` + agentRunColumns + `
		FROM agent_runs
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
			AND version = $3
			AND status = 'running'
			AND mode = 'main'
		FOR UPDATE
	`

	run, err := scanAgentRun(
		tx.QueryRow(
			ctx,
			query,
			runID,
			conversationID,
			expectedVersion,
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

// requireClarificationRunMessages 锁定并校验运行的两条主线消息。
func requireClarificationRunMessages(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	userMessageID string,
	assistantMessageID string,
) error {
	const query = `
		SELECT
			message.id::text,
			message.role,
			message.status,
			message.conversation_id::text
		FROM messages AS message
		WHERE message.id IN ($1::uuid, $2::uuid)
		FOR UPDATE
	`

	rows, err := tx.Query(
		ctx,
		query,
		userMessageID,
		assistantMessageID,
	)
	if err != nil {
		return err
	}

	defer rows.Close()

	expected := map[string]struct {
		role   string
		status string
	}{
		userMessageID: {
			role:   model.MessageRoleUser,
			status: model.MessageStatusCompleted,
		},
		assistantMessageID: {
			role:   model.MessageRoleAssistant,
			status: model.MessageStatusPending,
		},
	}

	seen := make(map[string]bool, len(expected))

	for rows.Next() {
		var messageID string
		var role string
		var status string
		var messageConversationID string

		if err := rows.Scan(
			&messageID,
			&role,
			&status,
			&messageConversationID,
		); err != nil {
			return err
		}

		want, exists := expected[messageID]
		if !exists ||
			messageConversationID != conversationID ||
			role != want.role ||
			status != want.status {
			return ErrImageClarificationStateConflict
		}

		seen[messageID] = true
	}

	if err := rows.Err(); err != nil {
		return err
	}

	// 两条消息必须都存在：缺一条就不是结构完整的待完成运行。
	if len(seen) != len(expected) {
		return ErrImageClarificationStateConflict
	}

	return nil
}

// lockImageClarificationAnalysis 锁定运行产生的分析行并取回状态与澄清问题。
func lockImageClarificationAnalysis(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	userMessageID string,
) (string, string, error) {
	const query = `
		SELECT
			analysis.status,
			analysis.analysis_json::text
		FROM message_vision_analyses AS analysis
		WHERE analysis.agent_run_id = $1::uuid
			AND analysis.message_id = $2::uuid
		FOR UPDATE
	`

	var status string
	var rawAnalysis string

	err := tx.QueryRow(
		ctx,
		query,
		runID,
		userMessageID,
	).Scan(&status, &rawAnalysis)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrImageClarificationStateConflict
	}
	if err != nil {
		return "", "", err
	}

	question, err := clarificationQuestionFromAnalysis(rawAnalysis)
	if err != nil {
		return "", "", err
	}

	return status, question, nil
}

// clarificationQuestionFromAnalysis 从分析 JSON 里取出澄清问题。
//
// 只读取 clarification_question 一个字段，不复制整份分析；缺失、类型不对或
// 为空都按结构冲突处理，绝不用空问题顶替。
func clarificationQuestionFromAnalysis(
	rawAnalysis string,
) (string, error) {
	var decoded struct {
		ClarificationQuestion *string `json:"clarification_question"`
	}

	if err := json.Unmarshal([]byte(rawAnalysis), &decoded); err != nil {
		return "", ErrImageClarificationStateConflict
	}

	if decoded.ClarificationQuestion == nil {
		return "", ErrImageClarificationStateConflict
	}

	question, err := requireImageClarificationQuestion(
		*decoded.ClarificationQuestion,
	)
	if err != nil {
		return "", ErrImageClarificationStateConflict
	}

	return question, nil
}

// abandonPendingImageClarifications 把同会话的待处理澄清转为已废弃。
//
// 只改状态、终止时间与版本：pending 行的回答与两个请求编号本来就是空的，
// abandoned 的组合检查要求的正是"有终止时间、没有继续运行编号"。
func abandonPendingImageClarifications(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
) error {
	const query = `
		UPDATE image_clarifications
		SET
			status = 'abandoned',
			resolved_at = GREATEST(NOW(), created_at),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE conversation_id = $1::uuid
			AND status = 'pending'
	`

	if _, err := tx.Exec(ctx, query, conversationID); err != nil {
		if mapped := mapImageClarificationWriteError(err); mapped != nil {
			return mapped
		}

		return err
	}

	return nil
}

// insertPendingImageClarification 插入一条待处理澄清。
//
// 源运行与两条消息都在同一事务里刚刚校验过，因此插入不重复校验关系；
// 唯一索引冲突（同来源消息已有澄清、或并发插入第二条待处理）由约束映射
// 成稳定冲突，不泄漏约束名。
func insertPendingImageClarification(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	sourceMessageID string,
	sourceRunID string,
	question string,
) (*model.ImageClarification, error) {
	query := `
		INSERT INTO image_clarifications (
			conversation_id,
			source_message_id,
			source_run_id,
			question_content
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4)
		RETURNING ` + imageClarificationColumnList

	clarification, err := scanImageClarification(
		tx.QueryRow(
			ctx,
			query,
			conversationID,
			sourceMessageID,
			sourceRunID,
			question,
		),
	)
	if err != nil {
		if mapped := mapImageClarificationWriteError(err); mapped != nil {
			return nil, mapped
		}

		return nil, err
	}

	return clarification, nil
}

// clarificationQuestionMatching 从分析 JSON 取出澄清问题并与期望值比较。
//
// 两个调用点（完成路径与回答路径）都用它：一份分析里的问题只从一个地方读，
// 不会出现一处按结构体、一处按 JSON 的两种口径。
func clarificationQuestionMatching(
	rawAnalysis json.RawMessage,
	expected string,
) (string, error) {
	question, err := clarificationQuestionFromAnalysis(string(rawAnalysis))
	if err != nil {
		return "", err
	}

	if question != expected {
		return "", ErrImageClarificationStateConflict
	}

	return question, nil
}

// loadImageClarificationBySourceMessage 读取某条原消息对应的澄清快照。
//
// 走 source_message_id 的唯一索引一次命中：一条原消息最多一条澄清。查不到返回
// nil，不区分"这个运行没产生过澄清"与"澄清已随会话删除"，两者对运行详情
// 都是"没有可恢复的澄清"。
func loadImageClarificationBySourceMessage(
	ctx context.Context,
	queryer agentRunQueryer,
	sourceMessageID string,
) (*model.ImageClarification, error) {
	query := `
		SELECT ` + imageClarificationColumnList + `
		FROM image_clarifications
		WHERE source_message_id = $1::uuid
	`

	clarification, err := scanImageClarification(
		queryer.QueryRow(ctx, query, sourceMessageID),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return clarification, nil
}

// requireImageClarificationQuestion 校验澄清问题：1～1000 字符且首尾无空白。
func requireImageClarificationQuestion(
	value string,
) (string, error) {
	length := utf8.RuneCountInString(value)

	if length < 1 ||
		length > imageClarificationQuestionMaxLength ||
		!utf8.ValidString(value) ||
		value != strings.TrimSpace(value) {
		return "", ErrInvalidVisionAnalysisInput
	}

	return value, nil
}

// GetByIDForUser 按澄清编号和用户读取一条澄清。
//
// 不存在、不属于该用户或会话已软删除都返回同一个 NotFound：调用方无法据此
// 判断某个澄清编号是否真实存在。这条查询不加锁，只用于进入写事务之前的
// 授权预读；真正的状态判断在 Resolve 的会话锁之内重新做一遍。
func (r *ImageClarificationRepository) GetByIDForUser(
	ctx context.Context,
	clarificationID string,
	userID string,
) (*model.ImageClarification, error) {
	normalizedID, err := requireAIImageUUID(clarificationID)
	if err != nil {
		return nil, ErrImageClarificationNotFound
	}

	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, ErrImageClarificationNotFound
	}

	// 这条查询带 JOIN：会话表也有 id、status、version、created_at 与 updated_at，
	// 列清单必须全部加表别名，否则会在解析阶段就被判为列引用有歧义。
	var query = `
		SELECT ` + imageClarificationColumns("clarification") + `
		FROM image_clarifications AS clarification
		INNER JOIN conversations AS conversation
			ON conversation.id = clarification.conversation_id
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
		WHERE clarification.id = $1::uuid
	`

	clarification, err := scanImageClarification(
		r.db.QueryRow(ctx, query, normalizedID, normalizedUserID),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationNotFound
	}
	if err != nil {
		return nil, err
	}

	return clarification, nil
}

// LoadContextByRun 读取一次运行必须携带的澄清上下文。
//
// 命中条件有两条，都要求当前运行属于给定用户且是主线运行：当前运行本身就是
// 澄清继续运行，或者当前运行是澄清继续运行的直接重试。只认直接父运行，
// 不沿重试链递归：间接重试不携带澄清上下文，避免把一段早已结束的问答
// 强行嫁接到后来的对话上。
//
// 没有命中返回 (nil, nil)：普通运行没有澄清上下文是正常情况，不是错误。
// 命中但来源消息或分析缺失属于结构不完整，返回稳定状态冲突，绝不返回
// 半份上下文让上层按残缺信息继续。
func (r *ImageClarificationRepository) LoadContextByRun(
	ctx context.Context,
	runID string,
	userID string,
) (*AgentRunClarificationContext, error) {
	return loadClarificationContextByRun(ctx, r.db, runID, userID)
}

// loadClarificationContextByRun 是 LoadContextByRun 的实现。
//
// 抽成包级函数是为了让 AgentRunRepository.GetRuntimeContext 也能调用同一份
// 逻辑：运行时上下文的澄清字段与仓储读取必须出自同一个实现，否则两处对
// "什么算有效的澄清上下文"迟早会有两种判断。
func loadClarificationContextByRun(
	ctx context.Context,
	db *pgxpool.Pool,
	runID string,
	userID string,
) (*AgentRunClarificationContext, error) {
	normalizedRunID, err := requireAIImageUUID(runID)
	if err != nil {
		return nil, ErrAgentRunNotFound
	}

	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, ErrAgentRunNotFound
	}

	var query = `
		SELECT ` + imageClarificationColumns("clarification") + `,
			current_run.user_message_id::text
		FROM image_clarifications AS clarification
		INNER JOIN agent_runs AS current_run
			ON current_run.id = $1::uuid
			AND current_run.mode = 'main'
			AND current_run.conversation_id = clarification.conversation_id
		INNER JOIN conversations AS conversation
			ON conversation.id = current_run.conversation_id
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
		INNER JOIN agent_runs AS continuation
			ON continuation.id = COALESCE(
				current_run.retry_of_run_id,
				current_run.id
			)
			AND continuation.conversation_id = current_run.conversation_id
			AND continuation.request_id = clarification.continuation_request_id
		WHERE clarification.status = 'resolved'
	`

	var clarification model.ImageClarification
	var currentUserMessageID *string

	targets := append(
		imageClarificationScanTargets(&clarification),
		&currentUserMessageID,
	)

	err = db.QueryRow(
		ctx,
		query,
		normalizedRunID,
		normalizedUserID,
	).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if currentUserMessageID == nil {
		// 继续运行或它的直接重试没有用户消息：结构不完整，不能给出上下文。
		return nil, ErrImageClarificationStateConflict
	}

	sourceQuestion, err := loadClarificationSourceQuestion(
		ctx,
		db,
		&clarification,
	)
	if err != nil {
		return nil, err
	}

	sourceAnalysis, err := loadClarificationSourceAnalysis(
		ctx,
		db,
		&clarification,
	)
	if err != nil {
		return nil, err
	}

	// 返回前再校验当前运行的有序图片与来源分析里的图片描述符一致：分析是在
	// 那批图片上做出的结论，图片被换过或顺序变了，这份分析就不再适用于
	// 当前运行，宁可判定上下文无效也不降级成普通问题。
	currentImages, err := listMessageImages(
		ctx,
		db,
		*currentUserMessageID,
	)
	if err != nil {
		return nil, err
	}

	if err := requireClarificationImagesMatchAnalysis(
		sourceAnalysis.AnalysisJSON,
		currentImages,
	); err != nil {
		return nil, err
	}

	return &AgentRunClarificationContext{
		Clarification:  clarification,
		SourceQuestion: sourceQuestion,
		SourceAnalysis: *sourceAnalysis,
	}, nil
}

// requireClarificationImagesMatchAnalysis 比较当前有序图片与来源分析里的图片描述符。
//
// 只比较图片编号与 ordinal：这两项是"同一批图片、同一顺序"的最小充分事实；
// 分析 JSON 里没有摘要字段，这里也不为了比较再回表读一遍图片行。
func requireClarificationImagesMatchAnalysis(
	rawAnalysis json.RawMessage,
	currentImages []model.AIImage,
) error {
	if len(currentImages) < aiImageBindingMinCount ||
		len(currentImages) > aiImageBindingMaxCount {
		return ErrImageClarificationStateConflict
	}

	var decoded struct {
		Images []struct {
			ID      string `json:"id"`
			Ordinal int    `json:"ordinal"`
		} `json:"images"`
	}

	if err := json.Unmarshal(rawAnalysis, &decoded); err != nil {
		return ErrImageClarificationStateConflict
	}

	if len(decoded.Images) != len(currentImages) {
		return ErrImageClarificationStateConflict
	}

	for index, image := range currentImages {
		if decoded.Images[index].ID != image.ID ||
			decoded.Images[index].Ordinal != index+1 {
			return ErrImageClarificationStateConflict
		}
	}

	return nil
}

// loadClarificationSourceQuestion 读取产生澄清的原用户消息正文。
func loadClarificationSourceQuestion(
	ctx context.Context,
	db *pgxpool.Pool,
	clarification *model.ImageClarification,
) (string, error) {
	const query = `
		SELECT message.content
		FROM messages AS message
		WHERE message.id = $1::uuid
			AND message.conversation_id = $2::uuid
			AND message.role = 'user'
	`

	var content string

	err := db.QueryRow(
		ctx,
		query,
		clarification.SourceMessageID,
		clarification.ConversationID,
	).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrImageClarificationStateConflict
	}
	if err != nil {
		return "", err
	}

	return content, nil
}

// loadClarificationSourceAnalysis 读取产生澄清的那份完整视觉分析。
//
// 分析必须挂在原用户消息上、由来源运行产生且状态为 needs_clarification：
// 三者缺一都无法证明这就是学生看到的疑点，宁可失败也不给 Python 一份
// 来源不明的分析。
func loadClarificationSourceAnalysis(
	ctx context.Context,
	db *pgxpool.Pool,
	clarification *model.ImageClarification,
) (*model.MessageVisionAnalysis, error) {
	if clarification.SourceRunID == nil {
		return nil, ErrImageClarificationStateConflict
	}

	var query = `
		SELECT ` + visionAnalysisColumnList + `
		FROM message_vision_analyses AS analysis
		WHERE analysis.message_id = $1::uuid
			AND analysis.agent_run_id = $2::uuid
			AND analysis.status = 'needs_clarification'
	`

	analysis, err := scanMessageVisionAnalysis(
		db.QueryRow(
			ctx,
			query,
			clarification.SourceMessageID,
			*clarification.SourceRunID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationStateConflict
	}
	if err != nil {
		return nil, err
	}

	// 分析里的问题必须与澄清行的问题一致：不一致说明这行澄清不是由这份分析
	// 产生的，把两者拼在一起会让学生看到的问题与模型实际疑点对不上。
	// 问题只从分析 JSON 里读，模型结构本身不额外保存一份副本。
	if _, err := clarificationQuestionMatching(
		analysis.AnalysisJSON,
		clarification.QuestionContent,
	); err != nil {
		return nil, err
	}

	return analysis, nil
}

// Resolve 原子回答澄清并创建继续运行。
//
// 锁顺序（两条新事务统一，完成路径省掉最后两段）：
//
//	conversations
//	→ image_clarifications
//	→ 源 agent_runs / messages / message_vision_analyses
//	→ ai_images（按 UUID 规范文本排序加锁并延期）
//	→ 预留 continuation agent_run
//	→ 分配两个消息序号并写入与结束
//
// 进入事务前先做一次非锁预读（GetByIDForUser 口径）拿到会话编号，拿到会话锁
// 之后再按澄清编号重新校验一次状态与关系，预读与加锁之间的任何改写都不会
// 被当成已确认事实。
func (r *ImageClarificationRepository) Resolve(
	ctx context.Context,
	input ResolveImageClarificationInput,
) (*ResolveImageClarificationResult, error) {
	// 全部输入边界在事务与任何状态查询之前收口。
	clarificationID, err := requireAIImageUUID(input.ClarificationID)
	if err != nil {
		return nil, ErrImageClarificationNotFound
	}

	userID, err := requireAIImageUUID(input.UserID)
	if err != nil {
		return nil, ErrImageClarificationNotFound
	}

	requestID, err := requireImageClarificationRequestID(input.RequestID)
	if err != nil {
		return nil, err
	}

	answer, err := requireClarificationAnswer(input.AnswerContent)
	if err != nil {
		return nil, ErrImageClarificationAnswerInvalid
	}

	if input.BoundTTL <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	// 非锁预读：拿到会话编号，同时把"不存在"与"不属于当前用户"合并成同一个
	// NotFound。真正的状态判断在会话锁之内重做。
	preRead, err := r.GetByIDForUser(ctx, clarificationID, userID)
	if err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := lockOwnedConversation(
		ctx,
		tx,
		preRead.ConversationID,
		userID,
	); err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return nil, ErrImageClarificationNotFound
		}

		return nil, err
	}

	// 持有会话锁后重新读取并锁定澄清行：状态、回答与两个请求编号都以这一次
	// 读取为准，预读结果只用来定位会话。
	clarification, err := lockImageClarification(
		ctx,
		tx,
		clarificationID,
		preRead.ConversationID,
	)
	if err != nil {
		return nil, err
	}

	switch clarification.Status {
	case model.ImageClarificationStatusPending:
		// 继续走下面的首次处理路径。

	case model.ImageClarificationStatusResolved:
		return r.replayImageClarificationResolution(
			ctx,
			tx,
			clarification,
			userID,
			requestID,
			answer,
		)

	default:
		// abandoned 是终态：用户已经转向新的需求，不恢复、不合并。
		return nil, ErrImageClarificationConflict
	}

	if clarification.SourceRunID == nil {
		return nil, ErrImageClarificationStateConflict
	}

	sourceRun, err := lockCompletedSourceAgentRun(
		ctx,
		tx,
		*clarification.SourceRunID,
		clarification.ConversationID,
	)
	if err != nil {
		return nil, err
	}

	if err := requireClarificationSourceMessage(
		ctx,
		tx,
		clarification,
	); err != nil {
		return nil, err
	}

	sourceAnalysis, err := lockClarificationSourceAnalysis(
		ctx,
		tx,
		clarification,
	)
	if err != nil {
		return nil, err
	}

	if sourceAnalysis.Status != model.VisionAnalysisStatusNeedsClarification {
		return nil, ErrImageClarificationStateConflict
	}

	sourceImages, err := listMessageImages(
		ctx,
		tx,
		clarification.SourceMessageID,
	)
	if err != nil {
		return nil, err
	}

	// 原消息必须带图：没有图片的澄清没有可继续的视觉上下文，继续运行会退化成
	// 一次普通的纯文字追问，那不是这条流程的语义。
	if len(sourceImages) < aiImageBindingMinCount ||
		len(sourceImages) > aiImageBindingMaxCount {
		return nil, ErrImageClarificationStateConflict
	}

	// 引用必须仍然指向本人的图片：指向他人图片时，这份分析描述的根本不是
	// 可以用于继续运行的图片。这里先按"找不到该图片"失败关闭，与后面延期
	// 步骤的判定保持同一个哨兵——检查提前了，客户端该做的事没有变。
	for _, image := range sourceImages {
		if image.UserID != userID {
			return nil, ErrAIImageNotFound
		}
	}

	// 来源分析与刚读出的原图必须在事务里先对一次：分析是在那批图片上做出的
	// 结论，图片被换过、顺序变了或数量对不上，这份分析就不再适用于继续运行。
	// 运行时上下文的加载路径也会比一次，但那已经晚于本事务提交——回答接口
	// 必须在延期图片、创建运行之前就失败关闭。
	if err := requireClarificationImagesMatchAnalysis(
		sourceAnalysis.AnalysisJSON,
		sourceImages,
	); err != nil {
		return nil, err
	}

	// 按原 ordinal 顺序重新锁定并延期原图：任一张不属于用户、状态不可绑定、
	// 对象键缺失或已过期都会让整个事务回滚，绝不静默少复制一张。
	boundImages, err := lockAndExtendAIImagesForBinding(
		ctx,
		tx,
		userID,
		aiImageIDsOf(sourceImages),
		input.BoundTTL,
	)
	if err != nil {
		return nil, err
	}

	// 对象键缺失说明对象已经进入删除流程：延期成功也没有可读的原图，
	// 继续运行会拿着一组读不到字节的引用去下载。
	for index := range boundImages {
		if boundImages[index].ObjectKey == nil ||
			*boundImages[index].ObjectKey == "" {
			return nil, ErrAIImageNotBindable
		}
	}

	// 同一会话的活跃主线运行由部分唯一索引在插入时原子拦截，这里不做
	// "先查再插"的检查：查询与插入之间的空档会让第二个运行挤进来。
	runID, err := reservePendingAgentRun(
		ctx,
		tx,
		clarification.ConversationID,
		requestID,
		sourceRun.MemorySearchMode,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 请求编号已经存在：澄清仍是 pending，那条运行不可能是本次继续运行，
		// 因此这不是幂等重放，而是稳定冲突。
		return nil, ErrImageClarificationConflict
	}
	if err != nil {
		if mapped := mapImageClarificationRunWriteError(err); mapped != nil {
			return nil, mapped
		}

		return nil, err
	}

	firstSequence, err := allocateConversationMessageSequences(
		ctx,
		tx,
		clarification.ConversationID,
		userID,
	)
	if err != nil {
		return nil, err
	}

	userMessage, err := insertConversationMessage(
		ctx,
		tx,
		clarification.ConversationID,
		firstSequence,
		model.MessageRoleUser,
		answer,
		model.MessageStatusCompleted,
	)
	if err != nil {
		return nil, err
	}

	assistantMessage, err := insertConversationMessage(
		ctx,
		tx,
		clarification.ConversationID,
		firstSequence+1,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	if err != nil {
		return nil, err
	}

	if err := insertMessageImages(
		ctx,
		tx,
		userMessage.ID,
		boundImages,
	); err != nil {
		return nil, err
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

	turn := AgentRunTurn{
		UserMessage:      *userMessage,
		AssistantMessage: *assistantMessage,
		Run:              *run,
	}

	// 读回自己刚写的引用：既作为返回给调用方的有序快照，也顺带核对 ordinal
	// 1..N 全部落库且顺序与原消息一致，任何偏差都在提交前让事务回滚。
	writtenImages, err := listMessageImages(ctx, tx, userMessage.ID)
	if err != nil {
		return nil, err
	}

	if !sameOrderedAIImageIDs(
		aiImageIDsOf(writtenImages),
		aiImageIDsOf(boundImages),
	) {
		return nil, errAIImageMessageReferenceConsistency
	}

	turn.Images = writtenImages

	resolved, err := resolveImageClarification(
		ctx,
		tx,
		clarification.ID,
		clarification.ConversationID,
		answer,
		requestID,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		// 提交结果不确定：回答、消息、运行与图片延期可能已经一起生效，
		// 也可能一起回滚，调用方不能假设任何一种。
		return nil, ErrImageClarificationUnavailable
	}

	return &ResolveImageClarificationResult{
		Clarification: *resolved,
		Turn:          turn,
		Replayed:      false,
	}, nil
}

// lockImageClarification 在事务内锁定并读取一条澄清。
func lockImageClarification(
	ctx context.Context,
	tx pgx.Tx,
	clarificationID string,
	conversationID string,
) (*model.ImageClarification, error) {
	query := `
		SELECT ` + imageClarificationColumnList + `
		FROM image_clarifications
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
		FOR UPDATE
	`

	clarification, err := scanImageClarification(
		tx.QueryRow(ctx, query, clarificationID, conversationID),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationNotFound
	}
	if err != nil {
		return nil, err
	}

	return clarification, nil
}

// lockCompletedSourceAgentRun 锁定并校验产生澄清的来源运行。
func lockCompletedSourceAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	conversationID string,
) (*model.AgentRun, error) {
	const query = `
		SELECT` + agentRunColumns + `
		FROM agent_runs
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
			AND mode = 'main'
			AND status = 'completed'
		FOR UPDATE
	`

	run, err := scanAgentRun(
		tx.QueryRow(ctx, query, runID, conversationID),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationStateConflict
	}
	if err != nil {
		return nil, err
	}

	return run, nil
}

// requireClarificationSourceMessage 锁定并校验产生澄清的原用户消息。
func requireClarificationSourceMessage(
	ctx context.Context,
	tx pgx.Tx,
	clarification *model.ImageClarification,
) error {
	const query = `
		SELECT
			message.role,
			message.status,
			message.conversation_id::text
		FROM messages AS message
		WHERE message.id = $1::uuid
		FOR UPDATE
	`

	var role string
	var status string
	var conversationID string

	err := tx.QueryRow(
		ctx,
		query,
		clarification.SourceMessageID,
	).Scan(&role, &status, &conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrImageClarificationStateConflict
	}
	if err != nil {
		return err
	}

	if role != model.MessageRoleUser ||
		status != model.MessageStatusCompleted ||
		conversationID != clarification.ConversationID {
		return ErrImageClarificationStateConflict
	}

	return nil
}

// lockClarificationSourceAnalysis 锁定来源消息上由来源运行产生的分析行。
func lockClarificationSourceAnalysis(
	ctx context.Context,
	tx pgx.Tx,
	clarification *model.ImageClarification,
) (*model.MessageVisionAnalysis, error) {
	query := `
		SELECT ` + visionAnalysisColumnList + `
		FROM message_vision_analyses AS analysis
		WHERE analysis.message_id = $1::uuid
			AND analysis.agent_run_id = $2::uuid
		FOR UPDATE
	`

	analysis, err := scanMessageVisionAnalysis(
		tx.QueryRow(
			ctx,
			query,
			clarification.SourceMessageID,
			*clarification.SourceRunID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationStateConflict
	}
	if err != nil {
		return nil, err
	}

	// 澄清行的问题就是学生看到的问题，分析里的疑点必须与它一字不差。
	if _, err := clarificationQuestionMatching(
		analysis.AnalysisJSON,
		clarification.QuestionContent,
	); err != nil {
		return nil, err
	}

	return analysis, nil
}

// resolveImageClarification 把待处理澄清写成已解决。
//
// 只接受 pending 行：并发回答的落败方在行锁上等待后，会看到状态已经变成
// resolved，这里的条件不再成立，从而稳定返回状态冲突。
func resolveImageClarification(
	ctx context.Context,
	tx pgx.Tx,
	clarificationID string,
	conversationID string,
	answer string,
	requestID string,
) (*model.ImageClarification, error) {
	query := `
		UPDATE image_clarifications
		SET
			status = 'resolved',
			answer_content = $3,
			answer_request_id = $4,
			continuation_request_id = $4,
			resolved_at = GREATEST(NOW(), created_at),
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
			AND status = 'pending'
		RETURNING ` + imageClarificationColumnList

	clarification, err := scanImageClarification(
		tx.QueryRow(
			ctx,
			query,
			clarificationID,
			conversationID,
			answer,
			requestID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrImageClarificationStateConflict
	}
	if err != nil {
		if mapped := mapImageClarificationWriteError(err); mapped != nil {
			return nil, mapped
		}

		return nil, err
	}

	return clarification, nil
}

// replayImageClarificationResolution 判定一次已解决澄清的重复回答。
//
// 只有三个编号与文本完全对齐才返回原结果：澄清保持 resolved、两个请求编号
// 都等于本次请求编号、规范化回答相同，并且已经创建的运行与两条消息结构完整、
// 图片顺序与原消息一致。任何一项不符都返回稳定冲突，不创建第二个运行。
//
// 重放路径不写库：不延长图片、不改会话或消息版本，也不产生新的澄清版本。
func (r *ImageClarificationRepository) replayImageClarificationResolution(
	ctx context.Context,
	tx pgx.Tx,
	clarification *model.ImageClarification,
	userID string,
	requestID string,
	answer string,
) (*ResolveImageClarificationResult, error) {
	if clarification.AnswerRequestID == nil ||
		clarification.ContinuationRequestID == nil ||
		clarification.AnswerContent == nil ||
		*clarification.AnswerRequestID != requestID ||
		*clarification.ContinuationRequestID != requestID ||
		*clarification.AnswerContent != answer {
		return nil, ErrImageClarificationConflict
	}

	existing, ownerID, err := getByRequestIDWithQueryer(
		ctx,
		tx,
		requestID,
		"",
	)
	if errors.Is(err, ErrAgentRunNotFound) {
		// 已解决的澄清却没有对应的继续运行：这行数据不完整，不能当作
		// 幂等成功返回。
		return nil, ErrImageClarificationStateConflict
	}
	if err != nil {
		return nil, err
	}

	// 继续运行必须属于同一个用户，并且落在澄清行自己的会话里：请求编号
	// 相同但归属或会话对不上，说明这条运行不是本次澄清产生的。
	if ownerID != userID ||
		existing.Run.ConversationID != clarification.ConversationID {
		return nil, ErrImageClarificationStateConflict
	}

	sourceImages, err := listMessageImages(
		ctx,
		tx,
		clarification.SourceMessageID,
	)
	if err != nil {
		return nil, err
	}

	if !clarificationReplayMatches(
		existing,
		clarification,
		answer,
		aiImageIDsOf(sourceImages),
	) {
		return nil, ErrImageClarificationStateConflict
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, ErrImageClarificationUnavailable
	}

	return &ResolveImageClarificationResult{
		Clarification: *clarification,
		Turn:          *existing,
		Replayed:      true,
	}, nil
}

// clarificationReplayMatches 比较既有继续运行与本次请求的结构。
//
// 只比较结构与内容，不比较时间戳：重放返回的是已经发生的事实，不因为它
// 发生得早或晚而改变判定。图片比较的是有序编号序列，ordinal 已被读取端
// 强制成 1..N 连续，因此序列相同即数量、编号与顺序全部一致。
func clarificationReplayMatches(
	existing *AgentRunTurn,
	clarification *model.ImageClarification,
	answer string,
	sourceImageIDs []string,
) bool {
	return existing.Run.Mode == model.AgentRunModeMain &&
		existing.Run.ConversationID == clarification.ConversationID &&
		existing.Run.RetryOfRunID == nil &&
		existing.UserMessage.Role == model.MessageRoleUser &&
		existing.UserMessage.Status == model.MessageStatusCompleted &&
		existing.UserMessage.Content == answer &&
		existing.UserMessage.ConversationID == clarification.ConversationID &&
		existing.AssistantMessage.Role == model.MessageRoleAssistant &&
		existing.AssistantMessage.ConversationID == clarification.ConversationID &&
		sameOrderedAIImageIDs(
			aiImageIDsOf(existing.Images),
			sourceImageIDs,
		)
}

// mapImageClarificationWriteError 把可预期的澄清写入冲突映射成稳定业务错误。
//
// 只映射澄清表自己的唯一索引与外键，以及继续运行的活跃主线唯一索引：其余错误
// 原样返回，不把数据库故障伪装成业务冲突。约束名、SQL 与原始错误文本一律
// 不进入对外错误。
func mapImageClarificationWriteError(
	err error,
) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return nil
	}

	switch {
	case postgresError.Code == "23505" &&
		(postgresError.ConstraintName == imageClarificationSourceMessageUnique ||
			postgresError.ConstraintName == imageClarificationPendingConversationUnique ||
			postgresError.ConstraintName == imageClarificationAnswerRequestIDUnique ||
			postgresError.ConstraintName == imageClarificationContinuationRequestIDUnique):
		return ErrImageClarificationConflict

	case postgresError.Code == "23503" &&
		(postgresError.ConstraintName == imageClarificationConversationIDForeignKey ||
			postgresError.ConstraintName == imageClarificationSourceMessageIDForeignKey ||
			postgresError.ConstraintName == imageClarificationSourceRunIDForeignKey):
		return ErrImageClarificationStateConflict

	case isImageClarificationUnavailable(postgresError):
		return ErrImageClarificationUnavailable
	}

	return nil
}

// mapImageClarificationRunWriteError 把继续运行的预留错误映射成稳定业务错误。
func mapImageClarificationRunWriteError(
	err error,
) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return nil
	}

	switch {
	case postgresError.Code == "23505" &&
		postgresError.ConstraintName == agentRunActiveMainUnique:
		// 同一会话已有其他活跃主线运行：语义上就是既有的活跃冲突。
		return ErrAgentRunActiveConflict

	case postgresError.Code == "23503" &&
		postgresError.ConstraintName == "agent_runs_conversation_id_fkey":
		return ErrImageClarificationNotFound

	case isImageClarificationUnavailable(postgresError):
		return ErrImageClarificationUnavailable
	}

	return nil
}

// isImageClarificationUnavailable 判定数据库故障是否属于"无法安全确认状态"。
//
// 死锁、序列化失败与锁不可得都表示本次事务没有拿到一致视图；调用方可以据此
// 返回可重试的依赖不可用，而不是把它当成业务冲突。
func isImageClarificationUnavailable(
	postgresError *pgconn.PgError,
) bool {
	switch postgresError.Code {
	case "40001", "40P01", "55P03":
		return true
	}

	return false
}

// requireImageClarificationRequestID 校验幂等请求编号。
//
// 与现有 normalizeAgentRequestID 同一口径：Trim 后 1～100 字符、UTF-8 有效；
// 数据库列是 VARCHAR(100)，比较与写入都用规范文本。
func requireImageClarificationRequestID(
	value string,
) (string, error) {
	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)

	if length < 1 || length > 100 || !utf8.ValidString(value) {
		return "", ErrInvalidVisionAnalysisInput
	}

	return trimmed, nil
}

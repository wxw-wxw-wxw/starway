package repository

import (
	"context" // 传递旁路线程和轮次数据库操作的取消信号。
	"errors"  // 判断 PostgreSQL 无记录和状态冲突。
	"time"    // 保存旁路线程和运行终态时间。

	"github.com/jackc/pgx/v5"         // 执行旁路事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 读取活跃运行和请求编号约束错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 构造下一轮旁路近期历史缓存快照。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回旁路线程、轮次和运行模型。
)

const sideAnchorMainHistoryLimit = 3

var (
	// ErrSideThreadNotFound 表示旁路线程不存在、已删除或无权访问。
	ErrSideThreadNotFound = errors.New("side thread not found")

	// ErrSideAnchorNotFound 表示锚点不是当前会话的已完成助手消息。
	ErrSideAnchorNotFound = errors.New("side anchor message not found")

	// ErrSideReviewNotSettled 表示复习还没结束，或这道题还没有完成评价、
	// 反馈还没有写回，因此不开放追问入口。
	ErrSideReviewNotSettled = errors.New("side review not settled")

	// ErrSideThreadClosed 表示旁路线程已经关闭，不能再创建新轮次。
	ErrSideThreadClosed = errors.New("side thread closed")

	// ErrSideThreadConflict 表示旁路线程版本已变化。
	ErrSideThreadConflict = errors.New("side thread update conflict")

	// ErrSideThreadActiveRunConflict 表示线程仍有活跃旁路运行。
	ErrSideThreadActiveRunConflict = errors.New("side thread has active run")

	// ErrSideInteractionNotFound 表示旁路轮次不存在或无权访问。
	ErrSideInteractionNotFound = errors.New("side interaction not found")

	// ErrSideInteractionStateConflict 表示旁路运行或回答状态已被其他请求改变。
	ErrSideInteractionStateConflict = errors.New("side interaction state conflict")

	// ErrSideRetryNotAllowed 表示旁路父运行不是可重试终态。
	ErrSideRetryNotAllowed = errors.New("side retry not allowed")

	// ErrSideRetryConflict 表示同一旁路运行已经创建过重试子运行。
	ErrSideRetryConflict = errors.New("side retry conflict")
)

// SideThreadListPage 表示旁路线程分页结果。
type SideThreadListPage struct {
	Items []model.SideThread

	Total int64
}

// SideInteractionRun 表示旁路轮次及其最新运行记录。
type SideInteractionRun struct {
	Interaction model.SideInteraction

	LatestRun *model.AgentRun
}

// SideInteractionRuntimeContext 是 side Runtime（旁路运行时）执行前的完整授权上下文。
type SideInteractionRuntimeContext struct {
	UserID string

	UserRole string

	UserStatus string

	ConversationSubject *string

	ConversationEducationStage *string

	Thread model.SideThread

	Interaction model.SideInteraction

	AnchorMessage model.Message

	Run model.AgentRun
}

// SideRecentContextSnapshot 是完成回答后供下一旁路轮次复用的历史快照。
type SideRecentContextSnapshot struct {
	ConversationID string

	DataVersion int64

	Boundary int64

	HasActiveRun bool

	Value cache.SideRecentContextCache

	MainDataVersion int64

	MainBoundary int64

	MainValue cache.MainRecentContextCache
}

// SideInteractionListPage 表示旁路轮次分页结果。
type SideInteractionListPage struct {
	Items []SideInteractionRun

	Total int64
}

// CreateSideInteractionInput 表示原子创建旁路轮次和 pending 运行的数据。
type CreateSideInteractionInput struct {
	UserID string

	SideThreadID string

	RequestID string

	QuestionContent string

	MemorySearchMode string
}

// CreatedSideInteraction 表示旁路线程、轮次和运行的联合创建结果。
type CreatedSideInteraction struct {
	Thread model.SideThread

	Interaction model.SideInteraction

	Run model.AgentRun
}

// CompleteSideInteractionInput 表示原子保存旁路完整回答的数据。
type CompleteSideInteractionInput struct {
	RunID string

	ExpectedVersion int

	AnswerContent string

	FinishedAt time.Time
}

// FinishSideInteractionInput 表示旁路失败或取消的数据。
type FinishSideInteractionInput struct {
	RunID string

	ExpectedVersion int

	FinishedAt time.Time

	ErrorCode string

	ErrorMessage string
}

// RetrySideInteractionInput 表示复用原旁路轮次创建重试运行的数据。
type RetrySideInteractionInput struct {
	UserID string

	ParentRequestID string

	RequestID string

	MemorySearchMode string
}

// SideInteractionRepository 负责旁路线程、轮次和 side AgentRun 的数据访问。
type SideInteractionRepository struct {
	db *pgxpool.Pool
}

// NewSideInteractionRepository 创建旁路数据访问对象。
func NewSideInteractionRepository(
	db *pgxpool.Pool,
) *SideInteractionRepository {
	return &SideInteractionRepository{db: db}
}

// CreateOrGetThread 创建锚点对应的未删除旁路线程，重复请求返回已有线程。
func (r *SideInteractionRepository) CreateOrGetThread(
	ctx context.Context,
	userID string,
	conversationID string,
	anchorMessageID string,
) (*model.SideThread, bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockSideConversation(ctx, tx, conversationID, userID); err != nil {
		return nil, false, err
	}
	if err := validateSideAnchor(ctx, tx, conversationID, anchorMessageID); err != nil {
		return nil, false, err
	}

	thread, err := insertSideThread(ctx, tx, conversationID, anchorMessageID)
	created := true
	if errors.Is(err, pgx.ErrNoRows) {
		created = false
		thread, err = getSideThreadByAnchor(ctx, tx, userID, conversationID, anchorMessageID)
	}
	if err != nil {
		return nil, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return thread, created, nil
}

// CreateOrGetReviewThread 创建锚定复习公开反馈的旁路线程。
//
// 复习旁路必须走这个受控入口：普通入口只认 main 会话，不能靠放宽普通入口的
// 类型过滤把复习会话放进来。
//
// 锚点不取客户端传来的消息编号，而是由服务端按题目解析出的公开反馈消息——学生
// 能追问的只有已经交给他的内容。可锚定的前提同时在一条联表里校验：复习会话
// 属于当前用户、会话类型确实是复习、题目属于这场复习、复习已经结束并且这道题
// 已经完成评价并写回了反馈。运行中或失败未结算的题目在数据层就不匹配。
func (r *SideInteractionRepository) CreateOrGetReviewThread(
	ctx context.Context,
	userID string,
	sessionID string,
	itemID string,
) (*model.SideThread, bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	conversationID, anchorMessageID, err := lockReviewSideAnchor(
		ctx,
		tx,
		userID,
		sessionID,
		itemID,
	)
	if err != nil {
		return nil, false, err
	}

	// 题目状态已经保证反馈写过一次，这里再确认它确实是一条已完成的主回答：
	// 锚点消息的公开可见性由消息本身决定，不能只靠题目的状态推断。
	if err := validateSideAnchor(ctx, tx, conversationID, anchorMessageID); err != nil {
		return nil, false, err
	}

	thread, err := insertSideThread(ctx, tx, conversationID, anchorMessageID)
	created := true
	if errors.Is(err, pgx.ErrNoRows) {
		created = false
		thread, err = getSideThreadByAnchor(ctx, tx, userID, conversationID, anchorMessageID)
	}
	if err != nil {
		return nil, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return thread, created, nil
}

// GetThread 查询当前用户可访问的旁路线程。
func (r *SideInteractionRepository) GetThread(
	ctx context.Context,
	userID string,
	threadID string,
) (*model.SideThread, error) {
	thread, err := getSideThreadWithQueryer(ctx, r.db, userID, "", threadID, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSideThreadNotFound
	}
	return thread, err
}

// ListThreads 分页查询当前用户某个会话的旁路线程。
func (r *SideInteractionRepository) ListThreads(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
	offset int,
) (*SideThreadListPage, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM side_threads AS thread
		INNER JOIN conversations AS conversation
			ON conversation.id = thread.conversation_id
		WHERE thread.conversation_id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
			AND thread.deleted_at IS NULL
	`, conversationID, userID).Scan(&total); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSideThreadNotFound
		}
		return nil, err
	}

	rows, err := tx.Query(ctx, `
		SELECT
			thread.id::text,
			thread.conversation_id::text,
			thread.anchor_message_id::text,
			thread.next_turn_number,
			thread.summary_content,
			thread.summary_through_turn_number,
			thread.version,
			thread.created_at,
			thread.updated_at,
			thread.closed_at,
			thread.deleted_at
		FROM side_threads AS thread
		INNER JOIN conversations AS conversation
			ON conversation.id = thread.conversation_id
		WHERE thread.conversation_id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
			AND thread.deleted_at IS NULL
		ORDER BY thread.updated_at DESC, thread.id DESC
		LIMIT $3 OFFSET $4
	`, conversationID, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	items, err := scanSideThreadRows(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &SideThreadListPage{Items: items, Total: total}, nil
}

// SoftDeleteThread 按版本号软删除旁路线程，并拒绝删除仍有活跃运行的线程。
func (r *SideInteractionRepository) SoftDeleteThread(
	ctx context.Context,
	userID string,
	threadID string,
	expectedVersion int,
) (*model.SideThread, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	thread, err := getSideThreadWithQueryer(ctx, tx, userID, "", threadID, true)
	if err != nil {
		return nil, err
	}
	if thread.Version != expectedVersion {
		return nil, ErrSideThreadConflict
	}

	var active bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM agent_runs AS run
			INNER JOIN side_interactions AS interaction
				ON interaction.id = run.side_interaction_id
			WHERE interaction.side_thread_id = $1::uuid
				AND run.status IN ('pending', 'running')
		)
	`, threadID).Scan(&active); err != nil {
		return nil, err
	}
	if active {
		return nil, ErrSideThreadActiveRunConflict
	}

	deleted, err := scanSideThread(tx.QueryRow(ctx, `
		UPDATE side_threads
		SET
			deleted_at = GREATEST(NOW(), created_at),
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND deleted_at IS NULL
			AND version = $2
		RETURNING
			id::text,
			conversation_id::text,
			anchor_message_id::text,
			next_turn_number,
			summary_content,
			summary_through_turn_number,
			version,
			created_at,
			updated_at,
			closed_at,
			deleted_at
	`, threadID, expectedVersion))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSideThreadConflict
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return deleted, nil
}

// CreateInteraction 原子分配轮次并创建旁路轮次及 pending side AgentRun。
func (r *SideInteractionRepository) CreateInteraction(
	ctx context.Context,
	input CreateSideInteractionInput,
) (*CreatedSideInteraction, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 幂等请求检查不加锁，避免与完成事务的“运行记录→线程”锁序相反。
	// 如果没有命中，拿到线程锁后还会再检查一次，以覆盖并发创建同一请求号。
	if existing, ownerID, existingThreadID, err := getSideInteractionRunByRequestID(ctx, tx, input.RequestID, false); err == nil {
		if ownerID != input.UserID || existingThreadID != input.SideThreadID ||
			existing.LatestRun == nil ||
			existing.LatestRun.MemorySearchMode != memorySearchModeOrDefault(input.MemorySearchMode) {
			return nil, ErrAgentRunRequestConflict
		}
		thread, err := getSideThreadWithQueryer(ctx, tx, input.UserID, "", input.SideThreadID, false)
		if err != nil {
			return nil, err
		}
		if thread.ClosedAt != nil {
			return nil, ErrSideThreadClosed
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &CreatedSideInteraction{
			Thread:      *thread,
			Interaction: existing.Interaction,
			Run:         *existing.LatestRun,
		}, nil
	} else if !errors.Is(err, ErrAgentRunNotFound) {
		return nil, err
	}

	thread, err := getSideThreadWithQueryer(ctx, tx, input.UserID, "", input.SideThreadID, true)
	if err != nil {
		return nil, err
	}
	if thread.ClosedAt != nil {
		return nil, ErrSideThreadClosed
	}

	// 先检查请求编号，避免无意义地推进轮次；并发冲突仍由全局唯一索引兜底。
	if existing, ownerID, existingThreadID, err := getSideInteractionRunByRequestID(ctx, tx, input.RequestID, false); err == nil {
		if ownerID != input.UserID || existingThreadID != input.SideThreadID ||
			existing.LatestRun == nil ||
			existing.LatestRun.MemorySearchMode != memorySearchModeOrDefault(input.MemorySearchMode) {
			return nil, ErrAgentRunRequestConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &CreatedSideInteraction{
			Thread:      *thread,
			Interaction: existing.Interaction,
			Run:         *existing.LatestRun,
		}, nil
	} else if !errors.Is(err, ErrAgentRunNotFound) {
		return nil, err
	}
	var hasActiveRun bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM agent_runs AS run
			WHERE run.conversation_id = $1::uuid
				AND run.mode = 'side'
				AND run.status IN ('pending', 'running')
		)
	`, thread.ConversationID).Scan(&hasActiveRun); err != nil {
		return nil, err
	}
	if hasActiveRun {
		return nil, ErrAgentRunActiveConflict
	}

	turnNumber, err := allocateSideTurnNumber(ctx, tx, input.SideThreadID)
	if err != nil {
		return nil, err
	}

	interaction, err := insertSideInteraction(ctx, tx, input.SideThreadID, turnNumber, input.QuestionContent)
	if err != nil {
		return nil, err
	}

	run, err := insertSidePendingRun(
		ctx,
		tx,
		thread.ConversationID,
		input.RequestID,
		interaction.ID,
		memorySearchModeOrDefault(input.MemorySearchMode),
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			_ = tx.Rollback(ctx)
			if existing, ownerID, existingThreadID, lookupErr := getSideInteractionRunByRequestID(ctx, r.db, input.RequestID, false); lookupErr == nil {
				if ownerID != input.UserID || existingThreadID != input.SideThreadID ||
					existing.LatestRun == nil ||
					existing.LatestRun.MemorySearchMode != memorySearchModeOrDefault(input.MemorySearchMode) {
					return nil, ErrAgentRunRequestConflict
				}
				return &CreatedSideInteraction{
					Thread:      *thread,
					Interaction: existing.Interaction,
					Run:         *existing.LatestRun,
				}, nil
			}
			if pgErr.ConstraintName == "idx_agent_runs_conversation_mode_active_unique" {
				return nil, ErrAgentRunActiveConflict
			}
			return nil, ErrAgentRunRequestConflict
		}
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	refreshedThread, err := getSideThreadWithQueryer(ctx, r.db, input.UserID, "", input.SideThreadID, false)
	if err != nil {
		return nil, err
	}
	return &CreatedSideInteraction{Thread: *refreshedThread, Interaction: *interaction, Run: *run}, nil
}

// GetInteraction 查询当前用户可访问的旁路轮次及最新运行。
func (r *SideInteractionRepository) GetInteraction(
	ctx context.Context,
	userID string,
	interactionID string,
) (*SideInteractionRun, error) {
	result, ownerID, _, err := getSideInteractionRunByInteractionID(ctx, r.db, userID, interactionID, false)
	if errors.Is(err, ErrAgentRunNotFound) {
		return nil, ErrSideInteractionNotFound
	}
	if err != nil {
		return nil, err
	}
	if ownerID != userID {
		return nil, ErrSideInteractionNotFound
	}
	return result, nil
}

// GetRuntimeContext 查询已授权的 side 运行及其锚点上下文。
func (r *SideInteractionRepository) GetRuntimeContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*SideInteractionRuntimeContext, error) {
	result, ownerID, threadID, err := getSideInteractionRunByRequestID(
		ctx,
		r.db,
		requestID,
		false,
	)
	if errors.Is(err, ErrAgentRunNotFound) || ownerID != userID {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}
	thread, err := getSideThreadWithQueryer(
		ctx,
		r.db,
		userID,
		"",
		threadID,
		false,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	var anchor model.Message
	err = r.db.QueryRow(ctx, `
		SELECT id::text, conversation_id::text, sequence_number, role,
			content, status, version, created_at, updated_at
		FROM messages
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
			AND role = 'assistant'
			AND status = 'completed'
	`, thread.AnchorMessageID, thread.ConversationID).Scan(
		&anchor.ID,
		&anchor.ConversationID,
		&anchor.SequenceNumber,
		&anchor.Role,
		&anchor.Content,
		&anchor.Status,
		&anchor.Version,
		&anchor.CreatedAt,
		&anchor.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	var userRole, userStatus string
	var subject, educationStage *string
	err = r.db.QueryRow(ctx, `
		SELECT user_account.role, user_account.status,
			conversation.subject, conversation.education_stage
		FROM conversations AS conversation
		INNER JOIN users AS user_account
			ON user_account.id = conversation.user_id
		WHERE conversation.id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
	`, thread.ConversationID, userID).Scan(
		&userRole,
		&userStatus,
		&subject,
		&educationStage,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	return &SideInteractionRuntimeContext{
		UserID:                     ownerID,
		UserRole:                   userRole,
		UserStatus:                 userStatus,
		ConversationSubject:        subject,
		ConversationEducationStage: educationStage,
		Thread:                     *thread,
		Interaction:                result.Interaction,
		AnchorMessage:              anchor,
		Run:                        *result.LatestRun,
	}, nil
}

// GetNextSideRecentContextSnapshot 读取下一旁路轮次可复用的成功问答。
func (r *SideInteractionRepository) GetNextSideRecentContextSnapshot(
	ctx context.Context,
	userID string,
	sideThreadID string,
	limit int,
) (*SideRecentContextSnapshot, error) {
	if limit < 1 {
		return nil, ErrSideInteractionStateConflict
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
	var mainVersion int
	var anchorSequence int64
	snapshot := &SideRecentContextSnapshot{
		Value: cache.SideRecentContextCache{History: make([]cache.SideTurnContextCache, 0)},
		MainValue: cache.MainRecentContextCache{
			History: make([]cache.RuntimeTurnContextCache, 0),
		},
	}
	err = tx.QueryRow(ctx, `
		SELECT
			conversation.id::text,
			thread.version,
			thread.next_turn_number,
			conversation.version,
			anchor.sequence_number,
			EXISTS (
				SELECT 1
				FROM side_interactions AS active_interaction
				INNER JOIN agent_runs AS active_run
					ON active_run.side_interaction_id = active_interaction.id
				WHERE active_interaction.side_thread_id = thread.id
					AND active_run.mode = 'side'
					AND active_run.status IN ('pending', 'running')
			)
		FROM side_threads AS thread
		INNER JOIN conversations AS conversation
			ON conversation.id = thread.conversation_id
		INNER JOIN messages AS anchor
			ON anchor.id = thread.anchor_message_id
		WHERE thread.id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
			AND thread.deleted_at IS NULL
	`, sideThreadID, userID).Scan(
		&snapshot.ConversationID,
		&version,
		&snapshot.Boundary,
		&mainVersion,
		&anchorSequence,
		&snapshot.HasActiveRun,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSideThreadNotFound
	}
	if err != nil {
		return nil, err
	}
	snapshot.DataVersion = int64(version) + 1
	snapshot.MainDataVersion = int64(mainVersion)
	snapshot.MainBoundary = anchorSequence + 1
	if snapshot.HasActiveRun {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return snapshot, nil
	}

	rows, err := tx.Query(ctx, `
		SELECT
			interaction.turn_number,
			interaction.question_content,
			interaction.answer_content
		FROM side_interactions AS interaction
		INNER JOIN side_threads AS thread
			ON thread.id = interaction.side_thread_id
		INNER JOIN conversations AS conversation
			ON conversation.id = thread.conversation_id
		WHERE interaction.side_thread_id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL
			AND thread.deleted_at IS NULL
			AND interaction.turn_number < $3
			AND interaction.answer_content <> ''
		ORDER BY interaction.turn_number DESC
		LIMIT $4
	`, sideThreadID, userID, snapshot.Boundary, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var turn cache.SideTurnContextCache
		if err := rows.Scan(
			&turn.TurnNumber,
			&turn.QuestionContent,
			&turn.AnswerContent,
		); err != nil {
			return nil, err
		}
		snapshot.Value.History = append(snapshot.Value.History, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(snapshot.Value.History)-1; left < right; left, right = left+1, right-1 {
		snapshot.Value.History[left], snapshot.Value.History[right] =
			snapshot.Value.History[right], snapshot.Value.History[left]
	}
	mainRows, err := tx.Query(ctx, `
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
			INNER JOIN messages AS user_message
				ON user_message.id = run.user_message_id
			INNER JOIN messages AS assistant_message
				ON assistant_message.id = run.assistant_message_id
			LEFT JOIN message_vision_analyses AS vision_analysis
				ON vision_analysis.agent_run_id = run.id
				AND vision_analysis.message_id = user_message.id
			WHERE run.conversation_id = $1::uuid
				AND run.mode = 'main'
				AND run.status = 'completed'
				AND user_message.role = 'user'
				AND user_message.status = 'completed'
				AND assistant_message.role = 'assistant'
				AND assistant_message.status = 'completed'
				AND assistant_message.sequence_number <= $2
			ORDER BY user_message.sequence_number DESC, run.id DESC
			LIMIT $3
		)
		SELECT
			user_id, user_sequence_number, user_role, user_content, user_status,
			user_created_at, assistant_id, assistant_sequence_number,
			assistant_role, assistant_content, assistant_status, assistant_created_at,
			vision_status, vision_compact_projection
		FROM recent
		ORDER BY user_sequence_number, run_id
	`, snapshot.ConversationID, anchorSequence, sideAnchorMainHistoryLimit)
	if err != nil {
		return nil, err
	}
	defer mainRows.Close()
	for mainRows.Next() {
		var (
			turn             cache.RuntimeTurnContextCache
			visionStatus     *string
			visionProjection *string
		)
		if err := mainRows.Scan(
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
		// 与主线预热共用同一个装配与校验入口：非法投影按“没有视觉上下文”处理，
		// 绝不把非法值写进缓存；纯文字轮次两个字段为 NULL，同样保持 nil。
		turn.VisionContext = buildRuntimeVisionContext(visionStatus, visionProjection)
		snapshot.MainValue.History = append(snapshot.MainValue.History, turn)
	}
	if err := mainRows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// StartSideInteraction 原子地把旁路 pending 运行推进为 running。
func (r *SideInteractionRepository) StartSideInteraction(
	ctx context.Context,
	runID string,
	expectedVersion int,
	startedAt time.Time,
) (*model.AgentRun, error) {
	return scanAgentRun(r.db.QueryRow(ctx, `
		UPDATE agent_runs
		SET status = 'running',
			started_at = $3,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND mode = 'side'
			AND status = 'pending'
			AND version = $2
		RETURNING id::text, conversation_id::text, user_message_id::text,
				assistant_message_id::text, mode, memory_search_mode,
				side_interaction_id::text,
				retry_of_run_id::text, request_id, status, started_at,
				finished_at, error_code, error_message, version, created_at, updated_at,
				review_session_id::text, review_item_id::text
	`, runID, expectedVersion, startedAt))
}

// ListInteractions 分页查询线程中的旁路轮次，页内始终按轮次正序返回。
func (r *SideInteractionRepository) ListInteractions(
	ctx context.Context,
	userID string,
	threadID string,
	limit int,
	offset int,
) (*SideInteractionListPage, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM side_interactions AS interaction
		INNER JOIN side_threads AS thread ON thread.id = interaction.side_thread_id
		INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
		WHERE thread.id = $1::uuid
			AND conversation.user_id = $2
			AND conversation.deleted_at IS NULL
			AND thread.deleted_at IS NULL
	`, threadID, userID).Scan(&total); err != nil {
		return nil, err
	}

	rows, err := tx.Query(ctx, `
		WITH paged_interactions AS (
			SELECT interaction.id
			FROM side_interactions AS interaction
			INNER JOIN side_threads AS thread ON thread.id = interaction.side_thread_id
			INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
			WHERE thread.id = $1::uuid
				AND conversation.user_id = $2
				AND conversation.deleted_at IS NULL
				AND thread.deleted_at IS NULL
			ORDER BY interaction.turn_number DESC, interaction.id DESC
			LIMIT $3 OFFSET $4
		)
		SELECT
			interaction.id::text,
			interaction.side_thread_id::text,
			interaction.turn_number,
			interaction.question_content,
			interaction.answer_content,
			interaction.version,
			interaction.created_at,
			interaction.updated_at,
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
			run.updated_at
		FROM paged_interactions AS page
		INNER JOIN side_interactions AS interaction ON interaction.id = page.id
		LEFT JOIN LATERAL (
			SELECT *
			FROM agent_runs
			WHERE side_interaction_id = interaction.id
			ORDER BY created_at DESC, id DESC
			LIMIT 1
		) AS run ON TRUE
		ORDER BY interaction.turn_number ASC, interaction.id ASC
	`, threadID, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	items, err := scanSideInteractionRunRows(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &SideInteractionListPage{Items: items, Total: total}, nil
}

// CompleteSideInteraction 在一个事务中保存完整旁路回答并完成 side AgentRun。
func (r *SideInteractionRepository) CompleteSideInteraction(
	ctx context.Context,
	input CompleteSideInteractionInput,
) (*SideInteractionRun, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	locked, err := lockSideInteractionRun(ctx, tx, input.RunID)
	if err != nil {
		return nil, err
	}
	if locked.LatestRun == nil || locked.LatestRun.Status != model.AgentRunStatusRunning || locked.LatestRun.Version != input.ExpectedVersion {
		return nil, ErrSideInteractionStateConflict
	}

	interactionTag, err := tx.Exec(ctx, `
		UPDATE side_interactions
		SET
			answer_content = $2,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND answer_content = ''
	`, locked.Interaction.ID, input.AnswerContent)
	if err != nil {
		return nil, err
	}
	if interactionTag.RowsAffected() != 1 {
		return nil, ErrSideInteractionStateConflict
	}
	commandTag, err := tx.Exec(ctx, `
		UPDATE side_threads
		SET
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND deleted_at IS NULL
	`, locked.Interaction.SideThreadID)
	if err != nil {
		return nil, err
	}
	if commandTag.RowsAffected() != 1 {
		return nil, ErrSideThreadNotFound
	}

	run, err := updateSideRunTerminal(ctx, tx, locked.LatestRun, model.AgentRunStatusCompleted, input.FinishedAt, "", "")
	if err != nil {
		return nil, err
	}
	updated, err := getSideInteractionRunByID(ctx, tx, locked.Interaction.ID)
	if err != nil {
		return nil, err
	}
	updated.LatestRun = run
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return updated, nil
}

// FailSideInteraction 将旁路运行标记为失败，并保留空回答。
func (r *SideInteractionRepository) FailSideInteraction(
	ctx context.Context,
	input FinishSideInteractionInput,
) (*model.AgentRun, error) {
	return r.finishSideRun(ctx, input, model.AgentRunStatusFailed)
}

// CancelSideInteraction 将旁路运行标记为取消，并保留空回答。
func (r *SideInteractionRepository) CancelSideInteraction(
	ctx context.Context,
	input FinishSideInteractionInput,
) (*model.AgentRun, error) {
	return r.finishSideRun(ctx, input, model.AgentRunStatusCancelled)
}

func (r *SideInteractionRepository) finishSideRun(
	ctx context.Context,
	input FinishSideInteractionInput,
	status string,
) (*model.AgentRun, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	locked, err := lockSideInteractionRun(ctx, tx, input.RunID)
	if err != nil {
		return nil, err
	}
	if locked.LatestRun == nil || locked.LatestRun.Version != input.ExpectedVersion ||
		(locked.LatestRun.Status != model.AgentRunStatusPending && locked.LatestRun.Status != model.AgentRunStatusRunning) {
		return nil, ErrSideInteractionStateConflict
	}
	run, err := updateSideRunTerminal(ctx, tx, locked.LatestRun, status, input.FinishedAt, input.ErrorCode, input.ErrorMessage)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return run, nil
}

// RetrySideInteraction 创建复用同一 side interaction 的唯一重试运行。
func (r *SideInteractionRepository) RetrySideInteraction(
	ctx context.Context,
	input RetrySideInteractionInput,
) (*SideInteractionRun, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	parent, ownerID, threadID, err := getSideInteractionRunByRequestID(ctx, tx, input.ParentRequestID, true)
	if errors.Is(err, ErrAgentRunNotFound) || ownerID != input.UserID {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}
	if parent.LatestRun == nil || parent.LatestRun.Mode != model.AgentRunModeSide ||
		(parent.LatestRun.Status != model.AgentRunStatusFailed && parent.LatestRun.Status != model.AgentRunStatusCancelled) ||
		parent.Interaction.AnswerContent != "" {
		return nil, ErrSideRetryNotAllowed
	}
	memorySearchMode := parent.LatestRun.MemorySearchMode
	if input.MemorySearchMode != "" {
		memorySearchMode = input.MemorySearchMode
	}
	if _, err := getSideThreadWithQueryer(ctx, tx, input.UserID, "", threadID, true); err != nil {
		return nil, err
	}

	if existing, existingOwnerID, existingThreadID, err := getSideInteractionRunByRequestID(ctx, tx, input.RequestID, true); err == nil {
		if existingOwnerID != input.UserID || existingThreadID != threadID || existing.LatestRun == nil || existing.LatestRun.RetryOfRunID == nil || *existing.LatestRun.RetryOfRunID != parent.LatestRun.ID || existing.LatestRun.MemorySearchMode != memorySearchMode {
			return nil, ErrAgentRunRequestConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return existing, nil
	} else if !errors.Is(err, ErrAgentRunNotFound) {
		return nil, err
	}

	var hasRetry bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE retry_of_run_id = $1)`, parent.LatestRun.ID).Scan(&hasRetry); err != nil {
		return nil, err
	}
	if hasRetry {
		return nil, ErrSideRetryConflict
	}

	run, err := insertSideRetryRun(
		ctx,
		tx,
		parent.LatestRun.ConversationID,
		input.RequestID,
		parent.Interaction.ID,
		parent.LatestRun.ID,
		memorySearchMode,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if pgErr.ConstraintName == "idx_agent_runs_conversation_mode_active_unique" {
				return nil, ErrAgentRunActiveConflict
			}
			return nil, ErrAgentRunRequestConflict
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &SideInteractionRun{Interaction: parent.Interaction, LatestRun: run}, nil
}

// lockSideConversation 锁定当前用户拥有的普通会话。
//
// 普通旁路入口只服务 main 会话：复习会话的旁路追问必须等复习结束并完成
// 评价后走受控入口，不能靠普通旁路创建接口绕开门禁。
func lockSideConversation(ctx context.Context, tx pgx.Tx, conversationID, userID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM conversations WHERE id = $1::uuid AND user_id = $2::uuid AND conversation_type = 'main' AND deleted_at IS NULL FOR UPDATE`, conversationID, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConversationNotFound
	}
	return err
}

// lockReviewSideAnchor 在复习聚合里解析可锚定的公开反馈并锁住复习会话。
//
// 返回复习会话与公开反馈消息的编号。任何一项不成立都返回稳定错误：不属于当前
// 用户的复习与不存在的复习返回同一个"资源不存在"，复习还没结束或题目还没结算
// 返回"尚不可追问"。查询不带状态过滤而是把状态读回来判断，正是为了让这两种
// 拒绝能被区分开，同时又不需要分两次读同一行。
func lockReviewSideAnchor(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	sessionID string,
	itemID string,
) (string, string, error) {
	var conversationID, sessionStatus, itemStatus string

	var feedbackMessageID *string

	err := tx.QueryRow(ctx, `
		SELECT
			session.conversation_id::text,
			session.status,
			item.status,
			item.feedback_message_id::text
		FROM review_items AS item
		INNER JOIN review_sessions AS session
			ON session.id = item.review_session_id
		INNER JOIN conversations AS conversation
			ON conversation.id = session.conversation_id
		WHERE session.id = $1::uuid
			AND item.id = $2::uuid
			AND session.user_id = $3::uuid
			AND conversation.user_id = $3::uuid
			AND conversation.conversation_type = 'review'
			AND conversation.deleted_at IS NULL
		FOR UPDATE OF conversation
	`, sessionID, itemID, userID).Scan(
		&conversationID,
		&sessionStatus,
		&itemStatus,
		&feedbackMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrConversationNotFound
	}
	if err != nil {
		return "", "", err
	}

	if !isTerminalReviewSessionStatus(sessionStatus) {
		return "", "", ErrSideReviewNotSettled
	}
	if itemStatus != model.ReviewItemStatusCompleted || feedbackMessageID == nil {
		return "", "", ErrSideReviewNotSettled
	}

	return conversationID, *feedbackMessageID, nil
}

// isTerminalReviewSessionStatus 判断复习是否已经不再推进。
//
// 失败的复习同样算结束：学生已经拿到的反馈不会因为整场结论失败而消失，这类
// 题目的追问入口不能因为会话状态就关掉。
func isTerminalReviewSessionStatus(status string) bool {
	for _, terminal := range model.ReviewSessionTerminalStatuses() {
		if status == terminal {
			return true
		}
	}

	return false
}

func validateSideAnchor(ctx context.Context, tx pgx.Tx, conversationID, anchorMessageID string) error {
	var id string
	err := tx.QueryRow(ctx, `
		SELECT id::text
		FROM messages
		WHERE id = $1::uuid AND conversation_id = $2::uuid
			AND role = 'assistant' AND status = 'completed'
	`, anchorMessageID, conversationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSideAnchorNotFound
	}
	return err
}

func insertSideThread(ctx context.Context, tx pgx.Tx, conversationID, anchorMessageID string) (*model.SideThread, error) {
	return scanSideThread(tx.QueryRow(ctx, `
		INSERT INTO side_threads (conversation_id, anchor_message_id)
		VALUES ($1::uuid, $2::uuid)
		ON CONFLICT (conversation_id, anchor_message_id) WHERE deleted_at IS NULL DO NOTHING
		RETURNING
			id::text, conversation_id::text, anchor_message_id::text,
			next_turn_number, summary_content, summary_through_turn_number,
			version, created_at, updated_at, closed_at, deleted_at
	`, conversationID, anchorMessageID))
}

func allocateSideTurnNumber(ctx context.Context, tx pgx.Tx, threadID string) (int64, error) {
	var turn int64
	err := tx.QueryRow(ctx, `
		UPDATE side_threads
		SET
			next_turn_number = next_turn_number + 1,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid AND deleted_at IS NULL AND closed_at IS NULL
		RETURNING next_turn_number - 1
	`, threadID).Scan(&turn)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrSideThreadNotFound
	}
	return turn, err
}

func insertSideInteraction(ctx context.Context, tx pgx.Tx, threadID string, turnNumber int64, question string) (*model.SideInteraction, error) {
	return scanSideInteraction(tx.QueryRow(ctx, `
		INSERT INTO side_interactions (side_thread_id, turn_number, question_content)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text, side_thread_id::text, turn_number, question_content, answer_content, version, created_at, updated_at
	`, threadID, turnNumber, question))
}

func insertSidePendingRun(ctx context.Context, tx pgx.Tx, conversationID, requestID, interactionID, memorySearchMode string) (*model.AgentRun, error) {
	return scanAgentRun(tx.QueryRow(ctx, `
		INSERT INTO agent_runs (
			conversation_id, request_id, mode, memory_search_mode,
			side_interaction_id
		)
		VALUES ($1, $2, 'side', $3, $4)
		RETURNING
			id::text, conversation_id::text, user_message_id::text, assistant_message_id::text,
			mode, memory_search_mode, side_interaction_id::text,
			retry_of_run_id::text, request_id, status,
			started_at, finished_at, error_code, error_message, version, created_at, updated_at,
			review_session_id::text, review_item_id::text
	`, conversationID, requestID, memorySearchModeOrDefault(memorySearchMode), interactionID))
}

func insertSideRetryRun(ctx context.Context, tx pgx.Tx, conversationID, requestID, interactionID, parentRunID, memorySearchMode string) (*model.AgentRun, error) {
	return scanAgentRun(tx.QueryRow(ctx, `
		INSERT INTO agent_runs (
			conversation_id, request_id, mode, memory_search_mode,
			side_interaction_id, retry_of_run_id
		)
		VALUES ($1, $2, 'side', $3, $4, $5)
		RETURNING
			id::text, conversation_id::text, user_message_id::text, assistant_message_id::text,
			mode, memory_search_mode, side_interaction_id::text,
			retry_of_run_id::text, request_id, status,
			started_at, finished_at, error_code, error_message, version, created_at, updated_at,
			review_session_id::text, review_item_id::text
	`, conversationID, requestID, memorySearchMode, interactionID, parentRunID))
}

func getSideThreadWithQueryer(ctx context.Context, queryer agentRunQueryer, userID, conversationID, threadID string, lock bool) (*model.SideThread, error) {
	query := `
		SELECT
			thread.id::text, thread.conversation_id::text, thread.anchor_message_id::text,
			thread.next_turn_number, thread.summary_content, thread.summary_through_turn_number,
			thread.version, thread.created_at, thread.updated_at, thread.closed_at, thread.deleted_at
		FROM side_threads AS thread
		INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
		WHERE thread.deleted_at IS NULL AND conversation.deleted_at IS NULL
	`
	args := make([]any, 0, 3)
	if threadID != "" {
		query += " AND thread.id = $1::uuid AND conversation.user_id = $2::uuid"
		args = append(args, threadID, userID)
	} else {
		query += " AND thread.conversation_id = $1::uuid AND thread.anchor_message_id = $2::uuid AND conversation.user_id = $3::uuid"
		args = append(args, conversationID, threadID, userID)
	}
	if lock {
		query += " FOR UPDATE"
	}
	return scanSideThread(queryer.QueryRow(ctx, query, args...))
}

func getSideThreadByAnchor(ctx context.Context, queryer agentRunQueryer, userID, conversationID, anchorMessageID string) (*model.SideThread, error) {
	return scanSideThread(queryer.QueryRow(ctx, `
		SELECT
			thread.id::text, thread.conversation_id::text, thread.anchor_message_id::text,
			thread.next_turn_number, thread.summary_content, thread.summary_through_turn_number,
			thread.version, thread.created_at, thread.updated_at, thread.closed_at, thread.deleted_at
		FROM side_threads AS thread
		INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
		WHERE thread.conversation_id = $1::uuid
			AND thread.anchor_message_id = $2::uuid
			AND conversation.user_id = $3::uuid
			AND thread.deleted_at IS NULL
			AND conversation.deleted_at IS NULL
	`, conversationID, anchorMessageID, userID))
}

func getSideInteractionRunByRequestID(ctx context.Context, queryer agentRunQueryer, requestID string, lock bool) (*SideInteractionRun, string, string, error) {
	query := `
		SELECT
			conversation.user_id::text,
			thread.id::text,
			interaction.id::text, interaction.side_thread_id::text, interaction.turn_number,
			interaction.question_content, interaction.answer_content, interaction.version,
			interaction.created_at, interaction.updated_at,
			run.id::text, run.conversation_id::text, run.user_message_id::text,
			run.assistant_message_id::text, run.mode, run.memory_search_mode,
			run.side_interaction_id::text,
			run.retry_of_run_id::text, run.request_id, run.status, run.started_at,
			run.finished_at, run.error_code, run.error_message, run.version,
			run.created_at, run.updated_at
		FROM agent_runs AS run
		INNER JOIN side_interactions AS interaction ON interaction.id = run.side_interaction_id
		INNER JOIN side_threads AS thread ON thread.id = interaction.side_thread_id
		INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
		WHERE run.request_id = $1
			AND thread.deleted_at IS NULL AND conversation.deleted_at IS NULL
	`
	if lock {
		query += " FOR UPDATE"
	}
	var ownerID, threadID string
	var result SideInteractionRun
	var run model.AgentRun
	err := queryer.QueryRow(ctx, query, requestID).Scan(
		&ownerID, &threadID,
		&result.Interaction.ID, &result.Interaction.SideThreadID, &result.Interaction.TurnNumber,
		&result.Interaction.QuestionContent, &result.Interaction.AnswerContent, &result.Interaction.Version,
		&result.Interaction.CreatedAt, &result.Interaction.UpdatedAt,
		&run.ID, &run.ConversationID, &run.UserMessageID, &run.AssistantMessageID,
		&run.Mode, &run.MemorySearchMode, &run.SideInteractionID,
		&run.RetryOfRunID, &run.RequestID, &run.Status,
		&run.StartedAt, &run.FinishedAt, &run.ErrorCode, &run.ErrorMessage, &run.Version,
		&run.CreatedAt, &run.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", "", ErrAgentRunNotFound
	}
	if err != nil {
		return nil, "", "", err
	}
	result.LatestRun = &run
	return &result, ownerID, threadID, nil
}

func getSideInteractionRunByInteractionID(ctx context.Context, queryer agentRunQueryer, userID, interactionID string, lock bool) (*SideInteractionRun, string, string, error) {
	query := `
		SELECT run.request_id
		FROM agent_runs AS run
		INNER JOIN side_interactions AS interaction ON interaction.id = run.side_interaction_id
		INNER JOIN side_threads AS thread ON thread.id = interaction.side_thread_id
		INNER JOIN conversations AS conversation ON conversation.id = thread.conversation_id
		WHERE interaction.id = $1::uuid AND ($2 = '' OR conversation.user_id = $2::uuid)
		ORDER BY run.created_at DESC, run.id DESC LIMIT 1
	`
	var requestID string
	if err := queryer.QueryRow(ctx, query, interactionID, userID).Scan(&requestID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", "", ErrAgentRunNotFound
		}
		return nil, "", "", err
	}
	return getSideInteractionRunByRequestID(ctx, queryer, requestID, lock)
}

func getSideInteractionRunByID(ctx context.Context, queryer agentRunQueryer, interactionID string) (*SideInteractionRun, error) {
	result, _, _, err := getSideInteractionRunByInteractionID(ctx, queryer, "", interactionID, false)
	return result, err
}

func lockSideInteractionRun(ctx context.Context, tx pgx.Tx, runID string) (*SideInteractionRun, error) {
	var requestID string
	if err := tx.QueryRow(ctx, `SELECT request_id FROM agent_runs WHERE id = $1::uuid AND mode = 'side' FOR UPDATE`, runID).Scan(&requestID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSideInteractionNotFound
		}
		return nil, err
	}
	result, _, _, err := getSideInteractionRunByRequestID(ctx, tx, requestID, false)
	if errors.Is(err, ErrAgentRunNotFound) {
		return nil, ErrSideInteractionNotFound
	}
	return result, err
}

func updateSideRunTerminal(ctx context.Context, tx pgx.Tx, locked *model.AgentRun, status string, finishedAt time.Time, errorCode, errorMessage string) (*model.AgentRun, error) {
	var code any
	var message any
	if status == model.AgentRunStatusFailed {
		code = errorCode
		message = errorMessage
	}
	return scanAgentRun(tx.QueryRow(ctx, `
		UPDATE agent_runs
		SET
			status = $3,
			started_at = CASE WHEN $4 THEN COALESCE(started_at, $5) ELSE started_at END,
			finished_at = $5,
			error_code = $6,
			error_message = $7,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid AND version = $2 AND status IN ('pending', 'running')
		RETURNING
			id::text, conversation_id::text, user_message_id::text, assistant_message_id::text,
			mode, memory_search_mode, side_interaction_id::text,
			retry_of_run_id::text, request_id, status,
			started_at, finished_at, error_code, error_message, version, created_at, updated_at,
			review_session_id::text, review_item_id::text
	`, locked.ID, locked.Version, status, status == model.AgentRunStatusFailed, finishedAt, code, message))
}

func scanSideThread(row pgx.Row) (*model.SideThread, error) {
	var result model.SideThread
	err := row.Scan(
		&result.ID, &result.ConversationID, &result.AnchorMessageID,
		&result.NextTurnNumber, &result.SummaryContent, &result.SummaryThroughTurnNumber,
		&result.Version, &result.CreatedAt, &result.UpdatedAt, &result.ClosedAt, &result.DeletedAt,
	)
	return &result, err
}

func scanSideThreadRows(rows pgx.Rows) ([]model.SideThread, error) {
	defer rows.Close()
	items := make([]model.SideThread, 0)
	for rows.Next() {
		var result model.SideThread
		if err := rows.Scan(
			&result.ID, &result.ConversationID, &result.AnchorMessageID,
			&result.NextTurnNumber, &result.SummaryContent, &result.SummaryThroughTurnNumber,
			&result.Version, &result.CreatedAt, &result.UpdatedAt, &result.ClosedAt, &result.DeletedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, result)
	}
	return items, rows.Err()
}

func scanSideInteraction(row pgx.Row) (*model.SideInteraction, error) {
	var result model.SideInteraction
	err := row.Scan(
		&result.ID, &result.SideThreadID, &result.TurnNumber, &result.QuestionContent,
		&result.AnswerContent, &result.Version, &result.CreatedAt, &result.UpdatedAt,
	)
	return &result, err
}

func scanSideInteractionRunRows(rows pgx.Rows) ([]SideInteractionRun, error) {
	defer rows.Close()
	items := make([]SideInteractionRun, 0)
	for rows.Next() {
		var item SideInteractionRun
		var runID *string
		var run model.AgentRun
		if err := rows.Scan(
			&item.Interaction.ID, &item.Interaction.SideThreadID, &item.Interaction.TurnNumber,
			&item.Interaction.QuestionContent, &item.Interaction.AnswerContent,
			&item.Interaction.Version, &item.Interaction.CreatedAt, &item.Interaction.UpdatedAt,
			&runID, &run.ConversationID, &run.UserMessageID, &run.AssistantMessageID,
			&run.Mode, &run.MemorySearchMode, &run.SideInteractionID,
			&run.RetryOfRunID, &run.RequestID, &run.Status,
			&run.StartedAt, &run.FinishedAt, &run.ErrorCode, &run.ErrorMessage,
			&run.Version, &run.CreatedAt, &run.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if runID != nil {
			run.ID = *runID
			item.LatestRun = &run
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

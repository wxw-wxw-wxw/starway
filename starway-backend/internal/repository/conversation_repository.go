package repository

import (
	"context" // 传递数据库操作的取消信号和超时。
	"errors"  // 定义并识别仓储层错误。

	"github.com/jackc/pgx/v5"         // 处理 PostgreSQL 查询、事务和无记录错误。
	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 约束错误信息。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回项目统一的会话模型。
)

var (
	// ErrConversationNotFound 表示有效会话不存在。
	ErrConversationNotFound = errors.New(
		"conversation not found",
	)

	// ErrConversationUpdateConflict 表示会话不存在、已删除、
	// 不属于目标用户或版本已经变化。
	ErrConversationUpdateConflict = errors.New(
		"conversation update conflict",
	)

	// ErrConversationActiveRunConflict 表示会话仍有未结束的 AI 运行。
	ErrConversationActiveRunConflict = errors.New(
		"conversation has active agent run",
	)
)

// ConversationListPage 表示一页会话及完整结果总数。
type ConversationListPage struct {
	Items []model.Conversation

	Total int64
}

// conversationColumns 是 conversations 表对外读取的列清单。
//
// 所有查询共用同一份清单，扫描顺序与 scanConversation、scanConversationRows
// 严格一致：新增列（例如 conversation_type）只需要改这一处。
const conversationColumns = `
		id::text,
		user_id::text,
		title,
		subject,
		education_stage,
		conversation_type,
		next_message_sequence,
		version,
		created_at,
		updated_at,
		deleted_at
	`

// ConversationRepository 负责 conversations 表的数据访问。
type ConversationRepository struct {
	db *pgxpool.Pool
}

// NewConversationRepository 创建会话数据访问对象。
func NewConversationRepository(
	db *pgxpool.Pool,
) *ConversationRepository {
	return &ConversationRepository{
		db: db,
	}
}

// Create 创建一条新的普通学习会话。
//
// 普通创建路径固定写入 main：复习会话只能由复习聚合事务创建，调用方没有
// 传入会话类型的机会。
func (r *ConversationRepository) Create(
	ctx context.Context,
	userID string,
	title *string,
	subject *string,
	educationStage *string,
) (*model.Conversation, error) {
	const query = `
		INSERT INTO conversations (
			user_id,
			title,
			subject,
			education_stage,
			conversation_type
		)
		VALUES ($1, $2, $3, $4, 'main')
		RETURNING` + conversationColumns

	conversation, err := scanConversation(
		r.db.QueryRow(
			ctx,
			query,
			userID,
			title,
			subject,
			educationStage,
		),
	)
	if err != nil {
		var pgErr *pgconn.PgError

		if errors.As(err, &pgErr) &&
			pgErr.Code == "23503" &&
			pgErr.ConstraintName == "conversations_user_id_fkey" {
			return nil, ErrUserNotFound
		}

		return nil, err
	}

	return conversation, nil
}

// GetByID 查询一条尚未软删除的会话。
//
// 这里不过滤会话类型：复习聚合事务和普通接口都要按编号取会话，是否允许
// 访问由各自的业务层按 conversation_type 判断。
func (r *ConversationRepository) GetByID(
	ctx context.Context,
	conversationID string,
) (*model.Conversation, error) {
	const query = `
		SELECT` + conversationColumns + `
		FROM conversations
		WHERE id = $1
			AND deleted_at IS NULL
	`

	conversation, err := scanConversation(
		r.db.QueryRow(
			ctx,
			query,
			conversationID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, err
	}

	return conversation, nil
}

// ListByUser 分页查询一个用户尚未删除的普通会话。
//
// 复习会话有独立的入口，列表和总数都只统计 main：否则学生会在普通会话
// 列表里看到复习会话，分页总数也会把两类会话混在一起。
func (r *ConversationRepository) ListByUser(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) (*ConversationListPage, error) {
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
		SELECT COUNT(*)
		FROM conversations
		WHERE user_id = $1
			AND conversation_type = 'main'
			AND deleted_at IS NULL
	`

	var total int64

	err = tx.QueryRow(
		ctx,
		countQuery,
		userID,
	).Scan(&total)
	if err != nil {
		return nil, err
	}

	const listQuery = `
		SELECT` + conversationColumns + `
		FROM conversations
		WHERE user_id = $1
			AND conversation_type = 'main'
			AND deleted_at IS NULL
		ORDER BY
			updated_at DESC,
			id DESC
		LIMIT $2
		OFFSET $3
	`

	rows, err := tx.Query(
		ctx,
		listQuery,
		userID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	items, err := scanConversationRows(rows)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &ConversationListPage{
		Items: items,
		Total: total,
	}, nil
}

// Rename 原子核对归属、普通会话类型与版本；消息和运行事实均不修改。
func (r *ConversationRepository) Rename(ctx context.Context, conversationID, userID, title string, expectedVersion int) (*model.Conversation, error) {
	const query = `UPDATE conversations
		SET title = $4, version = version + 1,
		    updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1 AND user_id = $2 AND version = $3
		  AND conversation_type = 'main' AND deleted_at IS NULL
		RETURNING` + conversationColumns
	updated, err := scanConversation(r.db.QueryRow(ctx, query, conversationID, userID, expectedVersion, title))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationUpdateConflict
	}
	return updated, err
}

// SoftDelete 在用户和版本均符合预期时软删除普通会话。
//
// 这里同样要求 conversation_type = 'main'：普通删除接口不能销毁复习会话，
// 复习会话的取消与保留由复习聚合事务负责。
func (r *ConversationRepository) SoftDelete(
	ctx context.Context,
	conversationID string,
	userID string,
	expectedVersion int,
) (*model.Conversation, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	conversation, err := lockConversationForDelete(
		ctx,
		tx,
		conversationID,
		userID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationUpdateConflict
	}
	if err != nil {
		return nil, err
	}

	if conversation.Version != expectedVersion {
		return nil, ErrConversationUpdateConflict
	}

	active, err := conversationHasActiveAgentRun(
		ctx,
		tx,
		conversationID,
	)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, ErrConversationActiveRunConflict
	}

	const query = `
		UPDATE conversations
		SET
			deleted_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			),
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			),
			version = version + 1
		WHERE id = $1
			AND user_id = $2
			AND version = $3
			AND conversation_type = 'main'
			AND deleted_at IS NULL
		RETURNING` + conversationColumns

	deleted, err := scanConversation(
		tx.QueryRow(
			ctx,
			query,
			conversationID,
			userID,
			expectedVersion,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationUpdateConflict
	}
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return deleted, nil
}

// lockConversationForDelete 锁定当前用户拥有且尚未删除的普通会话。
func lockConversationForDelete(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	userID string,
) (*model.Conversation, error) {
	const query = `
		SELECT` + conversationColumns + `
		FROM conversations
		WHERE id = $1
			AND user_id = $2
			AND conversation_type = 'main'
			AND deleted_at IS NULL
		FOR UPDATE
	`

	return scanConversation(
		tx.QueryRow(
			ctx,
			query,
			conversationID,
			userID,
		),
	)
}

// conversationHasActiveAgentRun 检查会话是否仍有 pending 或 running 运行。
func conversationHasActiveAgentRun(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
) (bool, error) {
	const query = `
		SELECT EXISTS (
			SELECT 1
			FROM agent_runs
			WHERE conversation_id = $1
				AND status IN ('pending', 'running')
		)
	`

	var active bool

	err := tx.QueryRow(
		ctx,
		query,
		conversationID,
	).Scan(&active)
	if err != nil {
		return false, err
	}

	return active, nil
}

// scanConversation 扫描一条会话记录。
func scanConversation(
	row pgx.Row,
) (*model.Conversation, error) {
	var conversation model.Conversation

	err := row.Scan(
		&conversation.ID,
		&conversation.UserID,
		&conversation.Title,
		&conversation.Subject,
		&conversation.EducationStage,
		&conversation.ConversationType,
		&conversation.NextMessageSequence,
		&conversation.Version,
		&conversation.CreatedAt,
		&conversation.UpdatedAt,
		&conversation.DeletedAt,
	)
	if err != nil {
		return nil, err
	}

	return &conversation, nil
}

// scanConversationRows 扫描会话列表。
func scanConversationRows(
	rows pgx.Rows,
) ([]model.Conversation, error) {
	defer rows.Close()

	conversations := make(
		[]model.Conversation,
		0,
	)

	for rows.Next() {
		var conversation model.Conversation

		err := rows.Scan(
			&conversation.ID,
			&conversation.UserID,
			&conversation.Title,
			&conversation.Subject,
			&conversation.EducationStage,
			&conversation.ConversationType,
			&conversation.NextMessageSequence,
			&conversation.Version,
			&conversation.CreatedAt,
			&conversation.UpdatedAt,
			&conversation.DeletedAt,
		)
		if err != nil {
			return nil, err
		}

		conversations = append(
			conversations,
			conversation,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return conversations, nil
}

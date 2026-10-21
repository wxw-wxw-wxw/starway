package repository

import (
	"context" // 传递 Pin 数据库操作的取消信号和超时。
	"errors"  // 定义并识别 Pin 仓储错误。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务和无记录错误。
	"github.com/jackc/pgx/v5/pgconn"  // 按 SQLSTATE 和约束名识别并发冲突。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 构造供 Runtime 使用的 Pin 缓存数据。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回会话 Pin 数据模型。
)

var (
	// ErrConversationPinNotFound 表示会话当前没有固定内容。
	ErrConversationPinNotFound = errors.New(
		"conversation pin not found",
	)

	// ErrConversationPinVersionConflict 表示 Pin 版本已经变化。
	ErrConversationPinVersionConflict = errors.New(
		"conversation pin version conflict",
	)

	// ErrConversationPinMessageInvalid 表示消息不属于会话或不是匹配版本的已完成 AI 消息。
	ErrConversationPinMessageInvalid = errors.New(
		"conversation pin message invalid",
	)
)

// SetConversationPinInput 表示创建或原子替换 Pin 所需的数据。
type SetConversationPinInput struct {
	UserID string

	ConversationID string

	MessageID string

	MessageVersion int

	ExpectedVersion int
}

// ConversationPinRepository 负责 conversation_pins 表的数据访问。
type ConversationPinRepository struct {
	db *pgxpool.Pool
}

// NewConversationPinRepository 创建会话 Pin 数据访问对象。
func NewConversationPinRepository(
	db *pgxpool.Pool,
) *ConversationPinRepository {
	return &ConversationPinRepository{
		db: db,
	}
}

// GetByConversation 查询当前用户普通会话的 Pin；无 Pin 和无权限会话使用
// 不同错误。复习会话没有 Pin，对它一律按会话不存在处理。
func (r *ConversationPinRepository) GetByConversation(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.ConversationPin, error) {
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

	var ownedConversationID string
	err = tx.QueryRow(
		ctx,
		`
		SELECT id::text
		FROM conversations
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND conversation_type = 'main'
			AND deleted_at IS NULL
		`,
		conversationID,
		userID,
	).Scan(&ownedConversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, err
	}

	pin, err := getConversationPin(
		ctx,
		tx,
		conversationID,
		false,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return pin, nil
}

// GetContextCacheValue 查询 Pin 元数据及对应版本的完整助手回答。
func (r *ConversationPinRepository) GetContextCacheValue(
	ctx context.Context,
	userID string,
	conversationID string,
	pinID string,
) (*cache.PinnedMessageContextCache, error) {
	var result cache.PinnedMessageContextCache
	err := r.db.QueryRow(ctx, `
		SELECT
			pin.id::text,
			pin.conversation_id::text,
			pin.message_id::text,
			pin.message_version,
			message.content,
			pin.version
		FROM conversation_pins AS pin
		INNER JOIN conversations AS conversation
			ON conversation.id = pin.conversation_id
		INNER JOIN messages AS message
			ON message.id = pin.message_id
			AND message.conversation_id = pin.conversation_id
			AND message.version = pin.message_version
			AND message.role = 'assistant'
			AND message.status = 'completed'
		WHERE pin.id = $1::uuid
			AND pin.conversation_id = $2::uuid
			AND conversation.user_id = $3::uuid
			AND conversation.conversation_type = 'main'
			AND conversation.deleted_at IS NULL
	`, pinID, conversationID, userID).Scan(
		&result.ID,
		&result.ConversationID,
		&result.MessageID,
		&result.MessageVersion,
		&result.MessageContent,
		&result.Version,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationPinNotFound
	}
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// Set 创建 Pin 或按预期版本原子替换当前 Pin。
func (r *ConversationPinRepository) Set(
	ctx context.Context,
	input SetConversationPinInput,
) (*model.ConversationPin, error) {
	if input.ExpectedVersion < 0 || input.MessageVersion < 1 {
		if input.MessageVersion < 1 {
			return nil, ErrConversationPinMessageInvalid
		}
		return nil, ErrConversationPinVersionConflict
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := lockConversationForPin(
		ctx,
		tx,
		input.UserID,
		input.ConversationID,
	); err != nil {
		return nil, err
	}

	if err := validateConversationPinMessage(
		ctx,
		tx,
		input.ConversationID,
		input.MessageID,
		input.MessageVersion,
	); err != nil {
		return nil, err
	}

	current, err := getConversationPin(
		ctx,
		tx,
		input.ConversationID,
		true,
	)
	if errors.Is(err, ErrConversationPinNotFound) {
		if input.ExpectedVersion != 0 {
			return nil, ErrConversationPinVersionConflict
		}

		created, err := createConversationPin(
			ctx,
			tx,
			input,
		)
		if err != nil {
			return nil, mapConversationPinWriteError(err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return created, nil
	}
	if err != nil {
		return nil, err
	}

	if current.Version != input.ExpectedVersion || input.ExpectedVersion == 0 {
		return nil, ErrConversationPinVersionConflict
	}

	updated, err := updateConversationPin(
		ctx,
		tx,
		input,
	)
	if err != nil {
		return nil, mapConversationPinWriteError(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return updated, nil
}

// Remove 按预期版本解除当前会话 Pin。
func (r *ConversationPinRepository) Remove(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) error {
	if expectedVersion < 1 {
		return ErrConversationPinVersionConflict
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := lockConversationForPin(
		ctx,
		tx,
		userID,
		conversationID,
	); err != nil {
		return err
	}

	current, err := getConversationPin(
		ctx,
		tx,
		conversationID,
		true,
	)
	if err != nil {
		return err
	}
	if current.Version != expectedVersion {
		return ErrConversationPinVersionConflict
	}

	commandTag, err := tx.Exec(
		ctx,
		`
		DELETE FROM conversation_pins
		WHERE conversation_id = $1::uuid
			AND version = $2
		`,
		conversationID,
		expectedVersion,
	)
	if err != nil {
		return err
	}
	if commandTag.RowsAffected() != 1 {
		return ErrConversationPinVersionConflict
	}

	return tx.Commit(ctx)
}

// RecordDriftAssessment 累计连续偏离；第二次才提醒，回归相关主题后清零。
func (r *ConversationPinRepository) RecordDriftAssessment(
	ctx context.Context,
	userID string,
	conversationID string,
	drift bool,
) (bool, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var pinID string
	var driftCount int
	var hasNotice bool
	err = tx.QueryRow(
		ctx,
		`
		SELECT
			pin.id::text,
			pin.drift_count,
			pin.last_drift_notice_at IS NOT NULL
		FROM conversation_pins AS pin
		INNER JOIN conversations AS conversation
			ON conversation.id = pin.conversation_id
		WHERE pin.conversation_id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.conversation_type = 'main'
			AND conversation.deleted_at IS NULL
		FOR UPDATE OF pin
		`,
		conversationID,
		userID,
	).Scan(&pinID, &driftCount, &hasNotice)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if !drift {
		if driftCount == 0 && !hasNotice {
			return false, tx.Commit(ctx)
		}
		if err := updateConversationPinDriftState(
			ctx,
			tx,
			pinID,
			0,
			false,
		); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}

	if hasNotice || driftCount >= 2 {
		return false, tx.Commit(ctx)
	}

	if driftCount == 0 {
		if err := updateConversationPinDriftState(
			ctx,
			tx,
			pinID,
			1,
			false,
		); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}

	if err := updateConversationPinDriftState(
		ctx,
		tx,
		pinID,
		2,
		true,
	); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func updateConversationPinDriftState(
	ctx context.Context,
	tx pgx.Tx,
	pinID string,
	driftCount int,
	setNoticeAt bool,
) error {
	_, err := tx.Exec(
		ctx,
		`
		UPDATE conversation_pins
		SET
			drift_count = $2,
			last_drift_notice_at = CASE
				WHEN $3 THEN GREATEST(NOW(), created_at)
				ELSE NULL
			END,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1::uuid
		`,
		pinID,
		driftCount,
		setNoticeAt,
	)
	return err
}

// lockConversationForPin 锁定当前用户拥有的普通会话。
//
// 普通 Pin 入口不服务复习会话：复习会话的固定内容由复习接口自己的状态机
// 决定，不允许通过 Pin 接口注入。
func lockConversationForPin(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	conversationID string,
) error {
	var ownedConversationID string
	err := tx.QueryRow(
		ctx,
		`
		SELECT id::text
		FROM conversations
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND conversation_type = 'main'
			AND deleted_at IS NULL
		FOR UPDATE
		`,
		conversationID,
		userID,
	).Scan(&ownedConversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConversationNotFound
	}
	return err
}

func validateConversationPinMessage(
	ctx context.Context,
	tx pgx.Tx,
	conversationID string,
	messageID string,
	messageVersion int,
) error {
	var validMessageID string
	err := tx.QueryRow(
		ctx,
		`
		SELECT id::text
		FROM messages
		WHERE id = $1::uuid
			AND conversation_id = $2::uuid
			AND role = 'assistant'
			AND status = 'completed'
			AND version = $3
		FOR SHARE
		`,
		messageID,
		conversationID,
		messageVersion,
	).Scan(&validMessageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConversationPinMessageInvalid
	}
	return err
}

func getConversationPin(
	ctx context.Context,
	queryer conversationPinQueryer,
	conversationID string,
	lock bool,
) (*model.ConversationPin, error) {
	query := `
		SELECT
			id::text,
			conversation_id::text,
			message_id::text,
			message_version,
			version,
			drift_count,
			last_drift_notice_at,
			created_at,
			updated_at
		FROM conversation_pins
		WHERE conversation_id = $1::uuid
	`
	if lock {
		query += " FOR UPDATE"
	}

	return scanConversationPin(
		queryer.QueryRow(
			ctx,
			query,
			conversationID,
		),
	)
}

func createConversationPin(
	ctx context.Context,
	tx pgx.Tx,
	input SetConversationPinInput,
) (*model.ConversationPin, error) {
	return scanConversationPin(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO conversation_pins (
				conversation_id,
				message_id,
				message_version
			)
			VALUES ($1::uuid, $2::uuid, $3)
			RETURNING
				id::text,
				conversation_id::text,
				message_id::text,
				message_version,
				version,
				drift_count,
				last_drift_notice_at,
				created_at,
				updated_at
			`,
			input.ConversationID,
			input.MessageID,
			input.MessageVersion,
		),
	)
}

func updateConversationPin(
	ctx context.Context,
	tx pgx.Tx,
	input SetConversationPinInput,
) (*model.ConversationPin, error) {
	return scanConversationPin(
		tx.QueryRow(
			ctx,
			`
			UPDATE conversation_pins
			SET
				message_id = $3::uuid,
				message_version = $4,
				version = version + 1,
				drift_count = 0,
				last_drift_notice_at = NULL,
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE conversation_id = $1::uuid
				AND version = $2
			RETURNING
				id::text,
				conversation_id::text,
				message_id::text,
				message_version,
				version,
				drift_count,
				last_drift_notice_at,
				created_at,
				updated_at
			`,
			input.ConversationID,
			input.ExpectedVersion,
			input.MessageID,
			input.MessageVersion,
		),
	)
}

func mapConversationPinWriteError(
	err error,
) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) &&
		pgErr.Code == "23505" &&
		pgErr.ConstraintName == "conversation_pins_conversation_id_key" {
		return ErrConversationPinVersionConflict
	}
	return err
}

type conversationPinQueryer interface {
	QueryRow(
		ctx context.Context,
		sql string,
		args ...any,
	) pgx.Row
}

func scanConversationPin(
	row pgx.Row,
) (*model.ConversationPin, error) {
	var pin model.ConversationPin
	err := row.Scan(
		&pin.ID,
		&pin.ConversationID,
		&pin.MessageID,
		&pin.MessageVersion,
		&pin.Version,
		&pin.DriftCount,
		&pin.LastDriftNoticeAt,
		&pin.CreatedAt,
		&pin.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationPinNotFound
	}
	if err != nil {
		return nil, err
	}
	return &pin, nil
}

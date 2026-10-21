package repository

import (
	"context" // 传递学习事件数据库操作的取消信号和超时。
	"errors"  // 定义并识别学习事件仓储错误。
	"math"    // 拒绝不能安全持久化的非有限向量值。
	"strings" // 校验可选筛选字段和向量元数据。

	"github.com/jackc/pgx/v5"         // 执行 PostgreSQL 事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 按 SQLSTATE 和约束名映射稳定错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。
	"github.com/pgvector/pgvector-go" // 序列化和解析 PostgreSQL pgvector 向量。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回项目统一的学习事件模型。
)

const (
	// LearningEventPageMaxLimit 限制单页学习事件数量，避免仓储读取无界结果。
	LearningEventPageMaxLimit = 100

	learningEventVectorDimensions = 1024
)

var (
	// ErrLearningEventNotFound 表示事件不存在或不属于当前用户。
	ErrLearningEventNotFound = errors.New("learning event not found")

	// ErrLearningEventVersionConflict 表示事件版本已经变化。
	ErrLearningEventVersionConflict = errors.New("learning event version conflict")

	// ErrLearningEventInvalidStatus 表示学习事件状态值无效。
	ErrLearningEventInvalidStatus = errors.New("learning event status is invalid")

	// ErrLearningEventInvalidPagination 表示分页参数无效。
	ErrLearningEventInvalidPagination = errors.New("learning event pagination is invalid")

	// ErrLearningEventInvalidFilter 表示学习事件筛选值无效。
	ErrLearningEventInvalidFilter = errors.New("learning event filter is invalid")

	// ErrLearningEventInvalidEmbedding 表示向量或对应模型版本元数据无效。
	ErrLearningEventInvalidEmbedding = errors.New("learning event embedding is invalid")

	// ErrLearningEventNotDeletable 表示事件来源不是允许用户删除的 AI 派生来源。
	ErrLearningEventNotDeletable = errors.New("learning event is not deletable")

	// ErrLearningEventInvalidSource 表示事件引用了不匹配或无效的来源运行。
	ErrLearningEventInvalidSource = errors.New("learning event source is invalid")
)

// LearningEventListFilter 表示当前用户的学习事件列表筛选和分页条件。
type LearningEventListFilter struct {
	Subject           *string
	EducationStage    *string
	KnowledgePointKey *string
	Status            *string
	Limit             int
	Offset            int
}

// LearningEventListPage 表示学习事件列表、总数和是否仍有下一页。
type LearningEventListPage struct {
	Items   []model.LearningEvent
	Limit   int
	Offset  int
	Total   int64
	HasMore bool
}

// TransitionLearningEventStatusInput 表示按预期版本修改事件状态的数据。
type TransitionLearningEventStatusInput struct {
	UserID          string
	EventID         string
	ExpectedVersion int
	Status          string
}

// LearningEventRepository 负责 learning_events 表的数据访问。
type LearningEventRepository struct {
	db *pgxpool.Pool
}

// NewLearningEventRepository 创建学习事件数据访问对象。
func NewLearningEventRepository(
	db *pgxpool.Pool,
) *LearningEventRepository {
	return &LearningEventRepository{
		db: db,
	}
}

// Create 幂等创建学习事件；相同来源键已存在时返回原记录而不覆盖内容。
func (r *LearningEventRepository) Create(
	ctx context.Context,
	event model.LearningEvent,
) (*model.LearningEvent, bool, error) {
	embedding, err := learningEventEmbeddingValue(
		event.Embedding,
		event.EmbeddingModel,
		event.EmbeddingVersion,
	)
	if err != nil {
		return nil, false, err
	}

	if event.SourceAgentRunID != nil && strings.TrimSpace(*event.SourceAgentRunID) == "" {
		return nil, false, ErrLearningEventInvalidSource
	}
	status := event.Status
	if status == "" {
		status = model.LearningEventStatusActive
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := validateLearningEventOwnership(
		ctx,
		tx,
		event,
	); err != nil {
		return nil, false, err
	}

	// 知识点解析复用事件写入的同一个事务：解析出的规范编号与事件同时提交，
	// 任何一步失败都一起回滚，不会留下没有事件引用的临时知识点，也不会
	// 出现"事件已写入但没有规范编号"的半成品。
	knowledgePointID, err := learningEventKnowledgePointID(
		ctx,
		tx,
		event,
	)
	if err != nil {
		return nil, false, err
	}

	created, stored, err := insertLearningEventInTx(
		ctx,
		tx,
		event,
		status,
		knowledgePointID,
		embedding,
	)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}

	return stored, created, nil
}

// insertLearningEventInTx 在调用方的事务里幂等写入一条学习事件。
//
// 返回的 created 为 false 表示来源键已经存在，此时返回的是原记录，调用方
// 不得据此重复推进任何派生状态。自评这类派生事件与来源事件必须落在同一个
// 事务里，所以写入能力从这里抽出来给调用方复用，而不是让调用方依次调用
// 两个仓储再声称原子。
//
// embedding 由调用方用 learningEventEmbeddingValue 预先算好：校验必须发生在
// 开启事务之前，而写入又必须在调用方的事务里，所以值从调用方传入。
func insertLearningEventInTx(
	ctx context.Context,
	tx pgx.Tx,
	event model.LearningEvent,
	status string,
	knowledgePointID *string,
	embedding any,
) (bool, *model.LearningEvent, error) {
	const insertQuery = `
		INSERT INTO learning_events (
			user_id,
			subject,
			education_stage,
			knowledge_point_key,
			knowledge_point_label,
			knowledge_point_id,
			event_type,
			evidence_direction,
			evidence_strength,
			confidence,
			summary,
			source_type,
			source_id,
			conversation_id,
			source_agent_run_id,
			status,
			occurred_at,
			resolved_at,
			embedding,
			embedding_model,
			embedding_version
		)
		VALUES (
			$1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8, $9, $10,
			$11, $12, $13::uuid, $14::uuid, $15::uuid, $16,
			COALESCE($17::timestamptz, NOW()), $18::timestamptz,
			$19::text::vector, $20, $21
		)
		ON CONFLICT ON CONSTRAINT learning_events_source_idempotency_key
		DO NOTHING
		RETURNING ` + learningEventColumns

	var occurredAt any
	if !event.OccurredAt.IsZero() {
		occurredAt = event.OccurredAt
	}

	created, err := scanLearningEvent(
		tx.QueryRow(
			ctx,
			insertQuery,
			event.UserID,
			event.Subject,
			event.EducationStage,
			event.KnowledgePointKey,
			event.KnowledgePointLabel,
			knowledgePointID,
			event.EventType,
			event.EvidenceDirection,
			event.EvidenceStrength,
			event.Confidence,
			event.Summary,
			event.SourceType,
			event.SourceID,
			event.ConversationID,
			event.SourceAgentRunID,
			status,
			occurredAt,
			event.ResolvedAt,
			embedding,
			emptyStringPointer(event.EmbeddingModel),
			emptyStringPointer(event.EmbeddingVersion),
		),
	)
	if err == nil {
		return true, created, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, nil, mapLearningEventWriteError(err)
	}

	existing, err := getLearningEventByIdempotencyKey(
		ctx,
		tx,
		event,
	)
	if err != nil {
		return false, nil, err
	}
	return false, existing, nil
}

// GetByID 查询当前用户的学习事件；其他用户的事件也表现为不存在。
func (r *LearningEventRepository) GetByID(
	ctx context.Context,
	userID string,
	eventID string,
) (*model.LearningEvent, error) {
	return getLearningEvent(
		ctx,
		r.db,
		userID,
		eventID,
	)
}

// ListByUser 按用户和筛选条件稳定分页，并在同一只读快照中计算总量。
func (r *LearningEventRepository) ListByUser(
	ctx context.Context,
	userID string,
	filter LearningEventListFilter,
) (*LearningEventListPage, error) {
	if filter.Limit < 1 ||
		filter.Limit > LearningEventPageMaxLimit ||
		filter.Offset < 0 {
		return nil, ErrLearningEventInvalidPagination
	}
	if filter.Status != nil && !isValidLearningEventStatus(*filter.Status) {
		return nil, ErrLearningEventInvalidFilter
	}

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
		FROM learning_events
		WHERE user_id = $1::uuid
			AND ($2::varchar IS NULL OR subject = $2::varchar)
			AND ($3::varchar IS NULL OR education_stage = $3::varchar)
			AND ($4::varchar IS NULL OR knowledge_point_key = $4::varchar)
			AND ($5::text IS NULL OR status = $5::text)
	`

	var total int64
	if err := tx.QueryRow(
		ctx,
		countQuery,
		userID,
		filter.Subject,
		filter.EducationStage,
		filter.KnowledgePointKey,
		filter.Status,
	).Scan(&total); err != nil {
		return nil, err
	}

	const listQuery = `
		SELECT ` + learningEventColumns + `
		FROM learning_events
		WHERE user_id = $1::uuid
			AND ($2::varchar IS NULL OR subject = $2::varchar)
			AND ($3::varchar IS NULL OR education_stage = $3::varchar)
			AND ($4::varchar IS NULL OR knowledge_point_key = $4::varchar)
			AND ($5::text IS NULL OR status = $5::text)
		ORDER BY occurred_at DESC, id DESC
		LIMIT $6 OFFSET $7
	`

	rows, err := tx.Query(
		ctx,
		listQuery,
		userID,
		filter.Subject,
		filter.EducationStage,
		filter.KnowledgePointKey,
		filter.Status,
		filter.Limit,
		filter.Offset,
	)
	if err != nil {
		return nil, err
	}
	items, err := scanLearningEventRows(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &LearningEventListPage{
		Items:   items,
		Limit:   filter.Limit,
		Offset:  filter.Offset,
		Total:   total,
		HasMore: int64(filter.Offset) < total-int64(len(items)),
	}, nil
}

// UpdateEmbedding 保存当前用户事件的 1024 维向量及对应模型版本。
func (r *LearningEventRepository) UpdateEmbedding(
	ctx context.Context,
	userID string,
	eventID string,
	embeddingValues []float32,
	embeddingModel string,
	embeddingVersion string,
) (*model.LearningEvent, error) {
	embedding, err := learningEventEmbeddingValue(
		embeddingValues,
		&embeddingModel,
		&embeddingVersion,
	)
	if err != nil {
		return nil, err
	}

	const query = `
		UPDATE learning_events
		SET
			embedding = $3::text::vector,
			embedding_model = $4,
			embedding_version = $5,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE user_id = $1::uuid
			AND id = $2::uuid
		RETURNING ` + learningEventColumns

	event, err := scanLearningEvent(
		r.db.QueryRow(
			ctx,
			query,
			userID,
			eventID,
			embedding,
			strings.TrimSpace(embeddingModel),
			strings.TrimSpace(embeddingVersion),
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningEventNotFound
	}
	if err != nil {
		return nil, mapLearningEventWriteError(err)
	}
	return event, nil
}

// TransitionStatus 按期望版本原子转换状态，向其他用户隐藏资源是否存在。
func (r *LearningEventRepository) TransitionStatus(
	ctx context.Context,
	input TransitionLearningEventStatusInput,
) (*model.LearningEvent, error) {
	if input.ExpectedVersion < 1 {
		return nil, ErrLearningEventVersionConflict
	}
	if !isValidLearningEventStatus(input.Status) {
		return nil, ErrLearningEventInvalidStatus
	}

	const query = `
		UPDATE learning_events
		SET
			status = $4,
			resolved_at = CASE
				WHEN $4 = 'resolved_by_user' THEN COALESCE(resolved_at, NOW())
				ELSE NULL
			END,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND version = $3
		RETURNING ` + learningEventColumns

	event, err := scanLearningEvent(
		r.db.QueryRow(
			ctx,
			query,
			input.EventID,
			input.UserID,
			input.ExpectedVersion,
			input.Status,
		),
	)
	if err == nil {
		return event, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapLearningEventWriteError(err)
	}

	var exists bool
	if err := r.db.QueryRow(
		ctx,
		`SELECT EXISTS (
			SELECT 1 FROM learning_events
			WHERE id = $1::uuid AND user_id = $2::uuid
		)`,
		input.EventID,
		input.UserID,
	).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrLearningEventNotFound
	}
	return nil, ErrLearningEventVersionConflict
}

// DeleteAIEvent 仅删除当前用户的主线或旁路 AI 派生事件。
func (r *LearningEventRepository) DeleteAIEvent(
	ctx context.Context,
	userID string,
	eventID string,
) error {
	var deletedID string
	err := r.db.QueryRow(
		ctx,
		`DELETE FROM learning_events
		 WHERE id = $1::uuid AND user_id = $2::uuid
		   AND source_type IN ($3, $4)
		 RETURNING id::text`,
		eventID,
		userID,
		model.LearningEventSourceMain,
		model.LearningEventSourceSide,
	).Scan(&deletedID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	var owned bool
	if err := r.db.QueryRow(
		ctx,
		`SELECT EXISTS (
			SELECT 1 FROM learning_events
			WHERE id = $1::uuid AND user_id = $2::uuid
		)`,
		eventID,
		userID,
	).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return ErrLearningEventNotFound
	}
	return ErrLearningEventNotDeletable
}

const learningEventColumns = `
	id::text,
	user_id::text,
	subject,
	education_stage,
	knowledge_point_key,
	knowledge_point_label,
	knowledge_point_id::text,
	event_type,
	evidence_direction,
	evidence_strength,
	confidence,
	summary,
	source_type,
	source_id::text,
	conversation_id::text,
	source_agent_run_id::text,
	status,
	occurred_at,
	resolved_at,
	version,
	embedding::text,
	embedding_model,
	embedding_version,
	created_at,
	updated_at
`

type learningEventQueryer interface {
	QueryRow(
		context.Context,
		string,
		...any,
	) pgx.Row
}

func getLearningEvent(
	ctx context.Context,
	queryer learningEventQueryer,
	userID string,
	eventID string,
) (*model.LearningEvent, error) {
	const query = `
		SELECT ` + learningEventColumns + `
		FROM learning_events
		WHERE user_id = $1::uuid AND id = $2::uuid
	`
	event, err := scanLearningEvent(
		queryer.QueryRow(
			ctx,
			query,
			userID,
			eventID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningEventNotFound
	}
	return event, err
}

func getLearningEventByIdempotencyKey(
	ctx context.Context,
	queryer learningEventQueryer,
	event model.LearningEvent,
) (*model.LearningEvent, error) {
	const query = `
		SELECT ` + learningEventColumns + `
		FROM learning_events
		WHERE user_id = $1::uuid
			AND source_type = $2
			AND source_id = $3::uuid
			AND event_type = $4
			AND knowledge_point_key = $5
	`
	stored, err := scanLearningEvent(
		queryer.QueryRow(
			ctx,
			query,
			event.UserID,
			event.SourceType,
			event.SourceID,
			event.EventType,
			event.KnowledgePointKey,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return stored, err
}

// learningEventKnowledgePointID 解析事件应当关联的规范知识点编号。
//
// 调用方显式给出的编号优先：用户自评这类派生事件必须与来源事件指向同一个
// 知识点，不能按当时的文本重新解析，否则目录改名或临时知识点合并会把同一
// 知识点的证据链拆成两段。
//
// 学科、学段或名称不足以归一化时返回 nil，事件照常写入：冻结文档第 9 节
// 要求的是"可以归一化时必须写入"，而不是让非规范的历史学科取值反过来阻断
// 事件写入。因此非法作用域、归一化后为空的名称和并发解析的回读失败都只
// 保留文本快照。其他错误（数据库故障、写入约束冲突）必须向上返回，让整个
// 事务回滚。
func learningEventKnowledgePointID(
	ctx context.Context,
	querier knowledgePointQuerier,
	event model.LearningEvent,
) (*string, error) {
	if event.KnowledgePointID != nil {
		explicit := strings.TrimSpace(*event.KnowledgePointID)
		if explicit != "" {
			return &explicit, nil
		}
	}

	if event.Subject == nil || event.EducationStage == nil {
		return nil, nil
	}

	point, err := resolveKnowledgePointInScope(
		ctx,
		querier,
		*event.Subject,
		*event.EducationStage,
		event.KnowledgePointLabel,
	)
	switch {
	case err == nil:
		pointID := point.ID
		return &pointID, nil

	case errors.Is(err, ErrKnowledgePointScopeInvalid),
		errors.Is(err, ErrKnowledgePointNameInvalid),
		errors.Is(err, ErrKnowledgePointNotFound):
		return nil, nil

	default:
		return nil, err
	}
}

func validateLearningEventOwnership(
	ctx context.Context,
	queryer learningEventQueryer,
	event model.LearningEvent,
) error {
	if (event.SourceType == model.LearningEventSourceMain ||
		event.SourceType == model.LearningEventSourceSide) &&
		(event.ConversationID == nil || event.SourceAgentRunID == nil) {
		return ErrLearningEventInvalidSource
	}

	if event.ConversationID != nil {
		var ownsConversation bool
		err := queryer.QueryRow(
			ctx,
			`SELECT EXISTS (
				SELECT 1 FROM conversations
				WHERE id = $1::uuid
					AND user_id = $2::uuid
					AND deleted_at IS NULL
			)`,
			*event.ConversationID,
			event.UserID,
		).Scan(&ownsConversation)
		if err != nil {
			return err
		}
		if !ownsConversation {
			return ErrConversationNotFound
		}
	}

	if event.SourceAgentRunID != nil {
		var sourceRun struct {
			conversationID     string
			mode               string
			userMessageID      *string
			assistantMessageID *string
			sideInteractionID  *string
			status             string
		}
		err := queryer.QueryRow(
			ctx,
			`SELECT
				run.conversation_id::text,
				run.mode,
				run.user_message_id::text,
				run.assistant_message_id::text,
				run.side_interaction_id::text,
				run.status
			 FROM agent_runs AS run
		 INNER JOIN conversations AS conversation
			 ON conversation.id = run.conversation_id
		 WHERE run.id = $1::uuid
			AND conversation.user_id = $2::uuid
			AND conversation.deleted_at IS NULL`,
			*event.SourceAgentRunID,
			event.UserID,
		).Scan(
			&sourceRun.conversationID,
			&sourceRun.mode,
			&sourceRun.userMessageID,
			&sourceRun.assistantMessageID,
			&sourceRun.sideInteractionID,
			&sourceRun.status,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAgentRunNotFound
		}
		if err != nil {
			return err
		}
		if event.ConversationID != nil && sourceRun.conversationID != *event.ConversationID {
			return ErrAgentRunNotFound
		}
		if event.SourceType == model.LearningEventSourceMain {
			if sourceRun.mode != model.AgentRunModeMain ||
				sourceRun.status != model.AgentRunStatusCompleted ||
				!learningEventMainSourceMatchesRun(
					event.SourceID,
					sourceRun.userMessageID,
					sourceRun.assistantMessageID,
				) {
				return ErrLearningEventInvalidSource
			}
		}
		if event.SourceType == model.LearningEventSourceSide {
			if sourceRun.mode != model.AgentRunModeSide ||
				sourceRun.status != model.AgentRunStatusCompleted ||
				sourceRun.sideInteractionID == nil ||
				*sourceRun.sideInteractionID != event.SourceID {
				return ErrLearningEventInvalidSource
			}
		}
	}

	return nil
}

func learningEventMainSourceMatchesRun(
	sourceID string,
	userMessageID *string,
	assistantMessageID *string,
) bool {
	// 两条消息都属于同一主线运行；冻结契约尚未限定必须引用其中哪一条。
	return (userMessageID != nil && *userMessageID == sourceID) ||
		(assistantMessageID != nil && *assistantMessageID == sourceID)
}

func learningEventEmbeddingValue(
	values []float32,
	modelName *string,
	version *string,
) (any, error) {
	if values == nil {
		if modelName != nil || version != nil {
			return nil, ErrLearningEventInvalidEmbedding
		}
		return nil, nil
	}
	if len(values) != learningEventVectorDimensions ||
		modelName == nil || version == nil {
		return nil, ErrLearningEventInvalidEmbedding
	}
	if strings.TrimSpace(*modelName) == "" ||
		len(strings.TrimSpace(*modelName)) > 100 ||
		strings.TrimSpace(*version) == "" ||
		len(strings.TrimSpace(*version)) > 100 {
		return nil, ErrLearningEventInvalidEmbedding
	}
	for _, value := range values {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return nil, ErrLearningEventInvalidEmbedding
		}
	}
	return pgvector.NewVector(values).String(), nil
}

func emptyStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	return &trimmed
}

func isValidLearningEventStatus(status string) bool {
	switch status {
	case model.LearningEventStatusActive,
		model.LearningEventStatusResolvedByUser,
		model.LearningEventStatusHidden,
		model.LearningEventStatusDisputed,
		model.LearningEventStatusSuperseded:
		return true
	default:
		return false
	}
}

func mapLearningEventWriteError(err error) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return err
	}
	switch postgresError.ConstraintName {
	case "learning_events_user_id_fkey":
		return ErrUserNotFound
	case "learning_events_conversation_id_fkey":
		return ErrConversationNotFound
	case "learning_events_source_agent_run_id_fkey":
		return ErrAgentRunNotFound
	case "learning_events_knowledge_point_id_fkey":
		// 知识点编号只由内部解析或与来源事件一致的历史值提供，出现引用
		// 失败说明调用方传入了不存在的编号，按"知识点不存在"上报。
		return ErrKnowledgePointNotFound
	default:
		return err
	}
}

func scanLearningEvent(row pgx.Row) (*model.LearningEvent, error) {
	var event model.LearningEvent
	var embeddingText *string
	err := row.Scan(
		&event.ID,
		&event.UserID,
		&event.Subject,
		&event.EducationStage,
		&event.KnowledgePointKey,
		&event.KnowledgePointLabel,
		&event.KnowledgePointID,
		&event.EventType,
		&event.EvidenceDirection,
		&event.EvidenceStrength,
		&event.Confidence,
		&event.Summary,
		&event.SourceType,
		&event.SourceID,
		&event.ConversationID,
		&event.SourceAgentRunID,
		&event.Status,
		&event.OccurredAt,
		&event.ResolvedAt,
		&event.Version,
		&embeddingText,
		&event.EmbeddingModel,
		&event.EmbeddingVersion,
		&event.CreatedAt,
		&event.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if embeddingText != nil {
		var embedding pgvector.Vector
		if err := embedding.Parse(*embeddingText); err != nil {
			return nil, err
		}
		event.Embedding = embedding.Slice()
	}
	return &event, nil
}

func scanLearningEventRows(rows pgx.Rows) ([]model.LearningEvent, error) {
	defer rows.Close()
	items := make([]model.LearningEvent, 0)
	for rows.Next() {
		event, err := scanLearningEvent(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

package repository

import (
	"context"      // 传递向量化任务数据库操作的取消信号和超时。
	"encoding/hex" // 校验学习事件编号的 UUID 文本格式。
	"errors"       // 定义租约、来源和输入错误。
	"strings"      // 校验任务扫描上限和安全错误码。
	"time"         // 表示任务租约与重试退避。

	"github.com/jackc/pgx/v5"         // 执行调用方事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回统一的向量化任务模型。
)

const (
	learningEventEmbeddingMaxLease     = time.Hour
	learningEventEmbeddingMaxRetryWait = 24 * time.Hour
	learningEventEmbeddingErrorCodeMax = 100
)

var (
	// ErrLearningEventEmbeddingJobLeaseLost 表示任务租约已过期或已被其他工作进程接管。
	ErrLearningEventEmbeddingJobLeaseLost = errors.New("learning event embedding job lease lost")

	// ErrLearningEventEmbeddingSourceNotFound 表示任务对应的学习事件已经不存在。
	ErrLearningEventEmbeddingSourceNotFound = errors.New("learning event embedding source not found")

	// ErrLearningEventEmbeddingInvalidInput 表示任务仓储输入超出安全边界。
	ErrLearningEventEmbeddingInvalidInput = errors.New("learning event embedding input is invalid")
)

// LearningEventEmbeddingSource 是向量化任务要嵌入的学习事件内容。
//
// 只选取标题级别的字段：学科、学段、知识点、证据方向和摘要。学生原始答案、
// 对话正文和隐藏评价理由都不进入向量化输入。
type LearningEventEmbeddingSource struct {
	EventID string

	UserID string

	Subject *string

	EducationStage *string

	KnowledgePointKey string

	KnowledgePointLabel string

	EvidenceDirection string

	Summary string
}

// LearningEventEmbeddingRepository 管理待向量化任务的入队、租约和可恢复状态。
//
// 入队发生在结算事务内部（见 enqueueLearningEventEmbeddingJobInTx），其余方法
// 供后台处理器在事务之外调用：领取任务、读取事件内容、标记完成或安排重试。
type LearningEventEmbeddingRepository struct {
	db *pgxpool.Pool
}

// NewLearningEventEmbeddingRepository 创建学习事件向量化任务仓储。
func NewLearningEventEmbeddingRepository(
	db *pgxpool.Pool,
) *LearningEventEmbeddingRepository {
	return &LearningEventEmbeddingRepository{db: db}
}

// enqueueLearningEventEmbeddingJobInTx 在调用方事务里为一条学习事件入队唯一任务。
//
// 复习结算要求"汇总学习事件与待向量化任务同时可见"：调用方在同一个事务里先写
// 事件再调用这里，任何一步失败都一起回滚，不会留下"事件已提交但没有任务"的
// 空洞。重复入队返回 created 为 false，不报错也不产生第二条任务。
//
// 向量化本身不在这里发生：持有事务期间调用外部 Embedding 服务会把数据库连接
// 和行锁一起拖住，因此入队只写一行，真正的调用留给后台处理器。
func enqueueLearningEventEmbeddingJobInTx(
	ctx context.Context,
	tx pgx.Tx,
	learningEventID string,
) (bool, error) {
	if !isLearningEventEmbeddingUUID(learningEventID) {
		return false, ErrLearningEventEmbeddingInvalidInput
	}

	const query = `
		INSERT INTO learning_event_embedding_jobs (learning_event_id)
		VALUES ($1::uuid)
		ON CONFLICT ON CONSTRAINT learning_event_embedding_jobs_learning_event_id_key
		DO NOTHING
		RETURNING id::text
	`

	var jobID string
	err := tx.QueryRow(ctx, query, learningEventID).Scan(&jobID)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}

	return false, nil
}

// ClaimNext 原子领取一个到期任务；过期租约可由其他实例安全接管。
//
// 领取失败不区分"没有任务"和"都被别的进程占着"：两种情况都返回空，调用方
// 稍后重试即可。
func (r *LearningEventEmbeddingRepository) ClaimNext(
	ctx context.Context,
	leaseDuration time.Duration,
) (*model.LearningEventEmbeddingJob, error) {
	if leaseDuration <= 0 || leaseDuration > learningEventEmbeddingMaxLease {
		return nil, ErrLearningEventEmbeddingInvalidInput
	}
	leaseSeconds := int64(leaseDuration / time.Second)
	if leaseSeconds < 1 {
		return nil, ErrLearningEventEmbeddingInvalidInput
	}

	const query = `
		WITH available_job AS (
			SELECT id
			FROM learning_event_embedding_jobs
			WHERE (status = 'pending' AND available_at <= NOW())
				OR (status = 'processing' AND lease_expires_at <= NOW())
			ORDER BY available_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE learning_event_embedding_jobs AS job
		SET
			status = 'processing',
			attempt_count = job.attempt_count + 1,
			lease_token = gen_random_uuid(),
			lease_expires_at = NOW() + ($1 * INTERVAL '1 second'),
			last_error_code = CASE
				WHEN job.status = 'processing' THEN 'lease_expired'
				ELSE job.last_error_code
			END,
			updated_at = GREATEST(NOW(), job.updated_at + INTERVAL '1 microsecond')
		FROM available_job
		WHERE job.id = available_job.id
		RETURNING ` + learningEventEmbeddingJobColumns
	var job model.LearningEventEmbeddingJob
	err := r.db.QueryRow(ctx, query, leaseSeconds).Scan(
		&job.ID,
		&job.LearningEventID,
		&job.Status,
		&job.AttemptCount,
		&job.AvailableAt,
		&job.LeaseToken,
		&job.LeaseExpiresAt,
		&job.LastErrorCode,
		&job.FinishedAt,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return &job, nil
}

// GetSource 读取任务要向量化的学习事件内容；事件已删除时返回稳定错误。
func (r *LearningEventEmbeddingRepository) GetSource(
	ctx context.Context,
	learningEventID string,
) (*LearningEventEmbeddingSource, error) {
	if !isLearningEventEmbeddingUUID(learningEventID) {
		return nil, ErrLearningEventEmbeddingInvalidInput
	}

	const query = `
		SELECT
			event.id::text,
			event.user_id::text,
			event.subject,
			event.education_stage,
			event.knowledge_point_key,
			event.knowledge_point_label,
			event.evidence_direction,
			event.summary
		FROM learning_events AS event
		WHERE event.id = $1::uuid
	`

	var source LearningEventEmbeddingSource
	err := r.db.QueryRow(ctx, query, learningEventID).Scan(
		&source.EventID,
		&source.UserID,
		&source.Subject,
		&source.EducationStage,
		&source.KnowledgePointKey,
		&source.KnowledgePointLabel,
		&source.EvidenceDirection,
		&source.Summary,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningEventEmbeddingSourceNotFound
	}
	if err != nil {
		return nil, err
	}

	return &source, nil
}

// CompleteWithEmbedding 在一个事务里写回向量并把任务标记完成。
//
// 租约核对、向量写入与任务收尾必须在同一个事务里、并对同一条任务行加锁：否则
// "核对租约通过"与"写入生效"之间会留出接管窗口——租约过期的旧持有者可以在新
// 持有者写完之后用旧结果覆盖它，而它随后失败的 Finish 撤不回已经发生的写入。
//
// 锁定条件是"当前令牌所有权"，不额外要求 lease_expires_at > NOW()：租约到期只
// 表示别的实例可以接管，不表示当前持有者已经出局。谁先完成合法状态转换谁获胜；
// 一旦接管换发了令牌，旧持有者既写不进事件也完不成任务。
//
// 行锁只覆盖最终的数据库写入与收尾：外部向量调用留在事务之外，避免长时间占用
// 连接与行锁。
//
// 缺少令牌与令牌格式非法都按租约丢失返回：它们同样不构成"当前持有者"，而且是
// 调用方可以直接判定的稳定结果。
func (r *LearningEventEmbeddingRepository) CompleteWithEmbedding(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	embeddingValues []float32,
	embeddingModel string,
	embeddingVersion string,
) error {
	embedding, err := learningEventEmbeddingValue(
		embeddingValues,
		&embeddingModel,
		&embeddingVersion,
	)
	if err != nil {
		return err
	}
	if !isLearningEventEmbeddingUUID(job.ID) {
		return ErrLearningEventEmbeddingInvalidInput
	}
	leaseToken := job.LeaseToken
	if leaseToken == nil || strings.TrimSpace(*leaseToken) == "" {
		return ErrLearningEventEmbeddingJobLeaseLost
	}
	// 格式非法的令牌不可能匹配任何持有者。提前按租约丢失处理，避免把它交给
	// PostgreSQL 的 ::uuid，让 22P02 泄漏成调用方无法判定的错误。
	if !isLearningEventEmbeddingUUID(*leaseToken) {
		return ErrLearningEventEmbeddingJobLeaseLost
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const lockJob = `
		SELECT learning_event_id::text
		FROM learning_event_embedding_jobs
		WHERE id = $1::uuid
			AND status = 'processing'
			AND lease_token = $2::uuid
		FOR UPDATE
	`
	var learningEventID string
	err = tx.QueryRow(ctx, lockJob, job.ID, *leaseToken).Scan(&learningEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLearningEventEmbeddingJobLeaseLost
	}
	if err != nil {
		return err
	}

	// 写哪个事件以锁定到的任务行为准：调用方快照只用来核对，对不上说明它描述的
	// 不是这一行，不能拿它去写。
	if !strings.EqualFold(learningEventID, job.LearningEventID) {
		return ErrLearningEventEmbeddingJobLeaseLost
	}

	const updateEmbedding = `
		UPDATE learning_events
		SET
			embedding = $2::text::vector,
			embedding_model = $3,
			embedding_version = $4,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
	`
	result, err := tx.Exec(
		ctx,
		updateEmbedding,
		learningEventID,
		embedding,
		strings.TrimSpace(embeddingModel),
		strings.TrimSpace(embeddingVersion),
	)
	if err != nil {
		return mapLearningEventWriteError(err)
	}
	if result.RowsAffected() != 1 {
		// 事件已经不存在：任务绝不能标成完成，否则会留下"任务已完成但事件没有向量"
		// 的永久空洞。整个事务回滚，任务回到可重试状态。
		return ErrLearningEventNotFound
	}

	const finishJob = `
		UPDATE learning_event_embedding_jobs
		SET
			status = 'completed',
			lease_token = NULL,
			lease_expires_at = NULL,
			finished_at = NOW(),
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND lease_token = $2::uuid
			AND status = 'processing'
	`
	result, err = tx.Exec(ctx, finishJob, job.ID, *leaseToken)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLearningEventEmbeddingJobLeaseLost
	}

	return tx.Commit(ctx)
}

// Finish 标记任务已经完成；skipped 表示这条事件不需要向量，同样是终态。
//
// 它只适用于没有向量副作用的收尾（跳过、重试）。带向量的完成必须走
// CompleteWithEmbedding：先写事件再单独 Finish 会留下可被接管者覆盖的窗口。
func (r *LearningEventEmbeddingRepository) Finish(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	skipped bool,
) error {
	status := model.LearningEventEmbeddingJobStatusCompleted
	if skipped {
		status = model.LearningEventEmbeddingJobStatusSkipped
	}
	const query = `
		UPDATE learning_event_embedding_jobs
		SET
			status = $3,
			lease_token = NULL,
			lease_expires_at = NULL,
			finished_at = NOW(),
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND lease_token = $2::uuid
			AND status = 'processing'
	`
	return r.finishWithLease(ctx, query, job, status)
}

// Retry 释放任务租约并安排有界延迟重试，不持久化任意错误文本。
func (r *LearningEventEmbeddingRepository) Retry(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	errorCode string,
	delay time.Duration,
) error {
	trimmedErrorCode := strings.TrimSpace(errorCode)
	if trimmedErrorCode == "" || len(trimmedErrorCode) > learningEventEmbeddingErrorCodeMax ||
		delay < 0 || delay > learningEventEmbeddingMaxRetryWait {
		return ErrLearningEventEmbeddingInvalidInput
	}
	const query = `
		UPDATE learning_event_embedding_jobs
		SET
			status = 'pending',
			available_at = NOW() + ($4 * INTERVAL '1 second'),
			lease_token = NULL,
			lease_expires_at = NULL,
			last_error_code = $3,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND lease_token = $2::uuid
			AND status = 'processing'
	`
	return r.finishWithLease(ctx, query, job, trimmedErrorCode, int64(delay/time.Second))
}

func (r *LearningEventEmbeddingRepository) finishWithLease(
	ctx context.Context,
	query string,
	job model.LearningEventEmbeddingJob,
	arguments ...any,
) error {
	leaseToken := job.LeaseToken
	if leaseToken == nil || strings.TrimSpace(*leaseToken) == "" {
		return ErrLearningEventEmbeddingJobLeaseLost
	}

	result, err := r.db.Exec(
		ctx,
		query,
		append([]any{job.ID, *leaseToken}, arguments...)...,
	)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLearningEventEmbeddingJobLeaseLost
	}

	return nil
}

// isLearningEventEmbeddingUUID 判断学习事件编号是否是规范 UUID 文本。
//
// 输入在绑定参数时才由 PostgreSQL 校验，非法文本会以 22P02 的形式回传；仓储
// 先自己校验一遍，才能把"调用方参数写错"和"数据库出错"分开成稳定错误。
func isLearningEventEmbeddingUUID(value string) bool {
	if len(value) != 36 {
		return false
	}

	for _, position := range []int{
		8,
		13,
		18,
		23,
	} {
		if value[position] != '-' {
			return false
		}
	}

	_, err := hex.DecodeString(
		value[:8] +
			value[9:13] +
			value[14:18] +
			value[19:23] +
			value[24:],
	)

	return err == nil
}

// learningEventEmbeddingJobColumns 是任务表的完整列清单。
//
// 列名带 job. 前缀：领取语句用 UPDATE ... FROM 同时出现任务表和候选行，限定
// 前缀才能让 id 这样的列名不产生歧义。任何查任务行的地方都要把表别名取成 job。
const learningEventEmbeddingJobColumns = `
	job.id::text,
	job.learning_event_id::text,
	job.status,
	job.attempt_count,
	job.available_at,
	job.lease_token::text,
	job.lease_expires_at,
	job.last_error_code,
	job.finished_at,
	job.created_at,
	job.updated_at
`

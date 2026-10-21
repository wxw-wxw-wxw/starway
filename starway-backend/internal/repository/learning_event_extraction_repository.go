package repository

import (
	"context" // 传递提取任务数据库操作的取消信号和超时。
	"errors"  // 定义提取来源和租约状态冲突错误。
	"strings" // 校验任务扫描上限和安全错误码。
	"time"    // 表示任务租约、重试等待和来源完成时间。

	"github.com/jackc/pgx/v5"         // 识别 PostgreSQL 无记录结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目 PostgreSQL 连接池。
)

const (
	learningEventExtractionScanMaxLimit = 500
	learningEventExtractionMaxLease     = time.Hour
	learningEventExtractionMaxRetryWait = 24 * time.Hour
)

var (
	// ErrLearningEventExtractionJobLeaseLost 表示任务租约已过期或已被其他工作进程接管。
	ErrLearningEventExtractionJobLeaseLost = errors.New("learning event extraction job lease lost")

	// ErrLearningEventExtractionSourceNotFound 表示运行来源已删除或不再满足提取条件。
	ErrLearningEventExtractionSourceNotFound = errors.New("learning event extraction source not found")

	// ErrLearningEventExtractionInvalidInput 表示任务仓储输入超出安全边界。
	ErrLearningEventExtractionInvalidInput = errors.New("learning event extraction input is invalid")
)

// LearningEventExtractionJob 表示由一个成功 AgentRun 唯一产生的持久任务。
type LearningEventExtractionJob struct {
	ID           string
	AgentRunID   string
	LeaseToken   string
	AttemptCount int
}

// LearningEventExtractionSource 是经数据库确认归属的单次主线或旁路问答。
type LearningEventExtractionSource struct {
	UserID         string
	ConversationID string
	AgentRunID     string
	SourceType     string
	SourceID       string
	Subject        *string
	EducationStage *string
	Question       string
	Answer         string
	AnchorQuestion *string
	AnchorAnswer   *string
	OccurredAt     time.Time
}

// LearningEventExtractionRepository 管理待提取来源、任务租约和可恢复状态。
type LearningEventExtractionRepository struct {
	db *pgxpool.Pool
}

// NewLearningEventExtractionRepository 创建学习事件提取任务仓储。
func NewLearningEventExtractionRepository(
	db *pgxpool.Pool,
) *LearningEventExtractionRepository {
	return &LearningEventExtractionRepository{db: db}
}

// learningEligibilityPredicate 是"这次运行是否有资格做**成功学习提取**"的**唯一**判据。
//
// EnqueueCompletedRuns 与 GetSource 必须逐字使用同一段 SQL：只改扫描层挡不住已经
// 排队的旧记录，只改读取层挡不住新入队。
//
// 别名契约：run / user_message / assistant_message / side_interaction / side_thread。
//
// 判定要点：
//   - 新旧主线判定都嵌在 mode='main' 分支内；旁路保持既有 side_thread/side_interaction
//     资格逻辑，不被"legacy 必须有主线用户/助手消息"误伤。
//   - 真正旧 legacy（answer_mode IS NULL）：沿用既有规则，历史未知继续未知，
//     不因新规则被批量排除，也不被补成"已核查"。
//   - **已按新能力准入**（answer_mode 非空）但没有合法答案事实的运行**不**吃 legacy
//     豁免：必须有 answer 类别、与路径匹配的合法强度、answer_released 终止原因，
//     且权威助手消息就是本次运行的助手消息。
//   - 视觉条件：本次用户消息**无图片**时不要求视觉分析；**有图片**时必须存在与
//     本次 run.id + user_message_id 同时匹配的 sufficient 分析——不能从"没有非充分
//     分析"推断带图结果已经充分。
const learningEligibilityPredicate = `
		(
			(
				run.mode = 'main'
				AND user_message.id IS NOT NULL
				AND assistant_message.id IS NOT NULL
				AND user_message.status = 'completed'
				AND assistant_message.status = 'completed'
				AND char_length(btrim(assistant_message.content)) > 0
				AND (
					(
						run.answer_mode IS NOT NULL
						AND run.result_kind = 'answer'
						AND run.check_strength IS NOT NULL
						AND run.termination_reason = 'answer_released'
						AND run.authoritative_message_id IS NOT NULL
						AND run.authoritative_message_id = run.assistant_message_id
						AND (
							(
								run.execution_path = 'simple_workflow'
								AND run.check_strength IN ('structure', 'deterministic')
							)
							OR (
								run.execution_path = 'agent'
								AND run.check_strength = 'semantic'
							)
						)
						AND (
							NOT EXISTS (
								SELECT 1
								FROM message_images AS eligible_image
								WHERE eligible_image.message_id = run.user_message_id
							)
							OR EXISTS (
								SELECT 1
								FROM message_vision_analyses AS eligible_vision
								WHERE eligible_vision.agent_run_id = run.id
									AND eligible_vision.message_id = run.user_message_id
									AND eligible_vision.status = 'sufficient'
							)
						)
					)
					OR
					(
						run.answer_mode IS NULL
						AND NOT EXISTS (
							SELECT 1
							FROM message_vision_analyses AS legacy_known_vision
							WHERE legacy_known_vision.agent_run_id = run.id
								AND legacy_known_vision.status <> 'sufficient'
						)
					)
				)
			)
			OR
			(
				run.mode = 'side'
				AND side_thread.id IS NOT NULL
				AND side_thread.deleted_at IS NULL
				AND char_length(btrim(side_interaction.answer_content)) > 0
			)
		)
`

// EnqueueCompletedRuns 为部署后完成的主线和旁路运行创建幂等提取任务。
func (r *LearningEventExtractionRepository) EnqueueCompletedRuns(
	ctx context.Context,
	limit int,
) (int64, error) {
	if limit < 1 || limit > learningEventExtractionScanMaxLimit {
		return 0, ErrLearningEventExtractionInvalidInput
	}

	const query = `
		INSERT INTO learning_event_extraction_jobs (agent_run_id)
		SELECT eligible.id
		FROM (
			SELECT run.id, run.finished_at
			FROM agent_runs AS run
			INNER JOIN conversations AS conversation
				ON conversation.id = run.conversation_id
				AND conversation.deleted_at IS NULL
			LEFT JOIN messages AS user_message
				ON user_message.id = run.user_message_id
			LEFT JOIN messages AS assistant_message
				ON assistant_message.id = run.assistant_message_id
			LEFT JOIN side_interactions AS side_interaction
				ON side_interaction.id = run.side_interaction_id
			LEFT JOIN side_threads AS side_thread
				ON side_thread.id = side_interaction.side_thread_id
			CROSS JOIN learning_event_extraction_state AS extraction_state
			WHERE run.status = 'completed'
				AND run.finished_at >= extraction_state.scan_after
				AND ` + learningEligibilityPredicate + `
				AND NOT EXISTS (
					SELECT 1
					FROM learning_event_extraction_jobs AS existing
					WHERE existing.agent_run_id = run.id
				)
			ORDER BY run.finished_at, run.id
			LIMIT $1
		) AS eligible
		ON CONFLICT (agent_run_id) DO NOTHING
	`
	result, err := r.db.Exec(ctx, query, limit)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected(), nil
}

// ClaimNext 原子领取一个到期任务；过期租约可由其他实例安全接管。
func (r *LearningEventExtractionRepository) ClaimNext(
	ctx context.Context,
	leaseDuration time.Duration,
) (*LearningEventExtractionJob, error) {
	if leaseDuration <= 0 || leaseDuration > learningEventExtractionMaxLease {
		return nil, ErrLearningEventExtractionInvalidInput
	}
	leaseSeconds := int64(leaseDuration / time.Second)
	if leaseSeconds < 1 {
		return nil, ErrLearningEventExtractionInvalidInput
	}

	const query = `
		WITH available_job AS (
			SELECT id
			FROM learning_event_extraction_jobs
			WHERE (status = 'pending' AND available_at <= NOW())
				OR (status = 'processing' AND lease_expires_at <= NOW())
			ORDER BY available_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE learning_event_extraction_jobs AS job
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
		RETURNING job.id::text, job.agent_run_id::text, job.lease_token::text, job.attempt_count
	`
	var job LearningEventExtractionJob
	err := r.db.QueryRow(ctx, query, leaseSeconds).Scan(
		&job.ID,
		&job.AgentRunID,
		&job.LeaseToken,
		&job.AttemptCount,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// GetSource 读取提取任务的精确问答来源；来源已删除时返回稳定错误。
func (r *LearningEventExtractionRepository) GetSource(
	ctx context.Context,
	runID string,
) (*LearningEventExtractionSource, error) {
	const query = `
		SELECT
			conversation.user_id::text,
			conversation.id::text,
			run.id::text,
		run.mode,
			CASE WHEN run.mode = 'main' THEN assistant_message.id::text
				ELSE side_interaction.id::text END,
			conversation.subject,
			conversation.education_stage,
			CASE WHEN run.mode = 'main' THEN user_message.content
				ELSE side_interaction.question_content END,
			CASE WHEN run.mode = 'main' THEN assistant_message.content
				ELSE side_interaction.answer_content END,
			CASE WHEN run.mode = 'side' THEN anchor_user_message.content
				ELSE NULL END,
			CASE WHEN run.mode = 'side' THEN anchor_message.content
				ELSE NULL END,
			COALESCE(run.finished_at, run.updated_at)
		FROM agent_runs AS run
		INNER JOIN conversations AS conversation
			ON conversation.id = run.conversation_id
			AND conversation.deleted_at IS NULL
		LEFT JOIN messages AS user_message
			ON user_message.id = run.user_message_id
			AND user_message.status = 'completed'
		LEFT JOIN messages AS assistant_message
			ON assistant_message.id = run.assistant_message_id
			AND assistant_message.status = 'completed'
		LEFT JOIN side_interactions AS side_interaction
			ON side_interaction.id = run.side_interaction_id
		LEFT JOIN side_threads AS side_thread
			ON side_thread.id = side_interaction.side_thread_id
			AND side_thread.deleted_at IS NULL
		LEFT JOIN messages AS anchor_message
			ON anchor_message.id = side_thread.anchor_message_id
			AND anchor_message.status = 'completed'
		LEFT JOIN LATERAL (
			SELECT message.content
			FROM messages AS message
			WHERE message.conversation_id = conversation.id
				AND message.role = 'user'
				AND message.status = 'completed'
				AND message.sequence_number < anchor_message.sequence_number
			ORDER BY message.sequence_number DESC, message.id DESC
			LIMIT 1
		) AS anchor_user_message ON TRUE
		WHERE run.id = $1::uuid
			AND run.status = 'completed'
			AND ` + learningEligibilityPredicate + `
	`
	var source LearningEventExtractionSource
	err := r.db.QueryRow(ctx, query, runID).Scan(
		&source.UserID,
		&source.ConversationID,
		&source.AgentRunID,
		&source.SourceType,
		&source.SourceID,
		&source.Subject,
		&source.EducationStage,
		&source.Question,
		&source.Answer,
		&source.AnchorQuestion,
		&source.AnchorAnswer,
		&source.OccurredAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningEventExtractionSourceNotFound
	}
	if err != nil {
		return nil, err
	}
	if source.SourceType != "main" && source.SourceType != "side" {
		return nil, ErrLearningEventExtractionSourceNotFound
	}
	return &source, nil
}

// Finish 标记来源已完成处理，即使提取器没有返回任何候选也会留下持久标记。
func (r *LearningEventExtractionRepository) Finish(
	ctx context.Context,
	job LearningEventExtractionJob,
	skipped bool,
) error {
	status := "completed"
	if skipped {
		status = "skipped"
	}
	const query = `
		UPDATE learning_event_extraction_jobs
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

// Retry 释放任务租约并安排有界延迟重试，不持久化对话正文或任意错误文本。
func (r *LearningEventExtractionRepository) Retry(
	ctx context.Context,
	job LearningEventExtractionJob,
	errorCode string,
	delay time.Duration,
) error {
	trimmedErrorCode := strings.TrimSpace(errorCode)
	if trimmedErrorCode == "" || len(trimmedErrorCode) > 100 ||
		delay < 0 || delay > learningEventExtractionMaxRetryWait {
		return ErrLearningEventExtractionInvalidInput
	}
	const query = `
		UPDATE learning_event_extraction_jobs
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

func (r *LearningEventExtractionRepository) finishWithLease(
	ctx context.Context,
	query string,
	job LearningEventExtractionJob,
	arguments ...any,
) error {
	result, err := r.db.Exec(
		ctx,
		query,
		append([]any{job.ID, job.LeaseToken}, arguments...)...,
	)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLearningEventExtractionJobLeaseLost
	}
	return nil
}

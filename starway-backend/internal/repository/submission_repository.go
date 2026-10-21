package repository

import (
	"bytes"   // 精确比较请求指纹的 32 字节内容。
	"context" // 传递数据库请求的取消信号和超时。
	"errors"  // 定义并识别可由上层判断的仓储错误。
	"sort"    // 让幂等入口的附件顺序与读取路径一致。
	"strings" // 判断请求编号是否为空白字符串。
	"time"    // 表示本次提交时间，并与作业截止时间比较。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务、行锁和无记录错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回提交、提交次数和附件模型。
)

var (
	// ErrAssignmentNotOpenForSubmission 表示作业当前不是已发布状态。
	ErrAssignmentNotOpenForSubmission = errors.New(
		"assignment not open for submission",
	)

	// ErrArchivedCourseSubmission 表示归档课程不再接受提交。
	ErrArchivedCourseSubmission = errors.New(
		"archived course cannot accept submissions",
	)

	// ErrSubmissionDeadlinePassed 表示服务器确认作业截止时间已经经过。
	ErrSubmissionDeadlinePassed = errors.New(
		"submission deadline passed",
	)

	// ErrActiveEnrollmentRequired 表示学生没有该课程的有效选课关系。
	ErrActiveEnrollmentRequired = errors.New(
		"active enrollment required",
	)

	// ErrSubmissionVersionConflict 表示逻辑提交不存在或版本已经发生变化。
	ErrSubmissionVersionConflict = errors.New(
		"submission version conflict",
	)

	// ErrSubmissionNotFound 表示指定学生还没有该作业的逻辑提交。
	ErrSubmissionNotFound = errors.New(
		"submission not found",
	)

	// ErrSubmissionAttemptNotFound 表示指定提交次数不存在。
	ErrSubmissionAttemptNotFound = errors.New(
		"submission attempt not found",
	)

	// ErrSubmissionGradeConflict 表示评分条件或提交次数版本已经变化。
	ErrSubmissionGradeConflict = errors.New(
		"submission grade conflict",
	)

	// ErrGradePublicationConflict 表示发布期间作业或课程状态已经变化。
	ErrGradePublicationConflict = errors.New(
		"grade publication conflict",
	)

	// ErrSubmissionRequestNotFound 表示当前学生和作业下没有该请求编号的记录。
	ErrSubmissionRequestNotFound = errors.New(
		"submission request not found",
	)

	// ErrSubmissionRequestConflict 表示请求编号已被占用且内容指纹不一致，
	// 或该编号属于其他学生或作业。
	ErrSubmissionRequestConflict = errors.New(
		"submission request conflict",
	)

	// ErrInvalidSubmissionRequest 表示请求编号或指纹不满足仓储前置条件。
	ErrInvalidSubmissionRequest = errors.New(
		"invalid submission request",
	)

	// ErrSubmissionCommitUncertain 表示事务已经进入提交，但提交返回错误且回查
	// 既确认不了原结果、也确认不了冲突。调用方不能把它当成“确定没有提交”，
	// 因此不允许在收到这个错误时立即删除已经上传的对象。
	ErrSubmissionCommitUncertain = errors.New(
		"submission commit uncertain",
	)
)

// NewSubmissionAttachment 表示创建提交次数时一并写入的附件元数据。
// 文件本身应在调用仓储前完成上传。
type NewSubmissionAttachment struct {
	OriginalFilename string

	ObjectKey string

	ContentType string

	SizeBytes int64

	SHA256 string
}

// CreateSubmissionAttemptInput 表示原子创建一次提交所需的最终数据。
type CreateSubmissionAttemptInput struct {
	AssignmentID string

	StudentID string

	ExpectedSubmissionVersion int

	Content *string

	SubmittedAt time.Time

	Attachments []NewSubmissionAttachment
}

// CreatedSubmissionAttempt 汇总一次成功提交产生的数据。
type CreatedSubmissionAttempt struct {
	Submission model.AssignmentSubmission

	Attempt model.AssignmentSubmissionAttempt

	Attachments []model.SubmissionAttachment
}

// submissionRequestFingerprintLength 是请求指纹的固定长度，与 SHA-256 输出一致。
const submissionRequestFingerprintLength = 32

// CreateIdempotentSubmissionAttemptInput 表示一次带请求编号的幂等提交。
// 除请求编号和指纹外的字段与普通创建入口完全一致。
type CreateIdempotentSubmissionAttemptInput struct {
	CreateSubmissionAttemptInput

	RequestID string

	RequestFingerprint []byte
}

// SubmissionRequestResult 汇总一个请求编号对应的提交结果。
type SubmissionRequestResult struct {
	Request model.AssignmentSubmissionRequest

	Submission model.AssignmentSubmission

	Attempt model.AssignmentSubmissionAttempt

	Attachments []model.SubmissionAttachment

	// Replayed 为真表示命中已有请求记录，本次没有创建新的提交尝试。
	// 查询入口 GetRequestResult 成功返回时一律为真，只有创建路径才返回假。
	Replayed bool
}

// SubmissionAttemptHistory 表示一次提交及其附件元数据。
type SubmissionAttemptHistory struct {
	Attempt model.AssignmentSubmissionAttempt

	Attachments []model.SubmissionAttachment
}

// StudentSubmissionHistory 表示一个学生对一份作业的逻辑提交历史。
type StudentSubmissionHistory struct {
	Submission model.AssignmentSubmission

	Attempts []SubmissionAttemptHistory

	Total int64
}

// ManagedSubmissionAccess 保存教师或管理员进行只读授权需要的关联信息。
type ManagedSubmissionAccess struct {
	Submission model.AssignmentSubmission

	CourseID string

	CourseTeacherID string

	CourseStatus string

	AssignmentStatus string

	AssignmentMaxScore *string
}

// ManagedSubmissionHistory 表示管理端可见的完整提交历史和授权上下文。
type ManagedSubmissionHistory struct {
	Access ManagedSubmissionAccess

	Attempts []SubmissionAttemptHistory

	Total int64
}

// ManagedSubmissionAttemptDetail 表示管理端可见的一次完整提交及附件。
type ManagedSubmissionAttemptDetail struct {
	Access ManagedSubmissionAccess

	Attempt model.AssignmentSubmissionAttempt

	Attachments []model.SubmissionAttachment
}

// AssignmentSubmissionListItem 表示作业提交列表中的一条最新提交摘要。
type AssignmentSubmissionListItem struct {
	SubmissionID string

	StudentID string

	StudentUsername string

	SubmissionVersion int

	LatestAttemptNumber int

	LatestAttemptID string

	LatestSubmittedAt time.Time

	LatestAttemptStatus string

	Score *string

	GradePublished bool

	AttachmentCount int
}

// AssignmentSubmissionListPage 表示一页作业提交摘要及完整结果总数。
type AssignmentSubmissionListPage struct {
	Items []AssignmentSubmissionListItem

	Total int64
}

// GradeSubmissionAttemptInput 表示原子评分更新使用的最终字段。
type GradeSubmissionAttemptInput struct {
	AttemptID string

	ExpectedVersion int

	Score *string

	Feedback *string

	GradedBy string

	GradedAt time.Time
}

// SubmissionRepository 负责逻辑提交和提交次数的数据访问。
type SubmissionRepository struct {
	db *pgxpool.Pool
}

// NewSubmissionRepository 创建提交数据访问对象。
func NewSubmissionRepository(
	db *pgxpool.Pool,
) *SubmissionRepository {
	return &SubmissionRepository{
		db: db,
	}
}

// CreateAttempt 原子创建首次提交或重新提交。
// expected version 为 0 时只允许创建首次提交；大于 0 时必须匹配现有版本。
func (r *SubmissionRepository) CreateAttempt(
	ctx context.Context,
	input CreateSubmissionAttemptInput,
) (*CreatedSubmissionAttempt, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	created, err := r.createAttemptTx(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return created, nil
}

// createAttemptTx 在一笔已开启的事务里创建提交尝试及其附件。
// 只写不提交：调用方决定这笔事务单独提交，还是与幂等请求记录一起提交。
func (r *SubmissionRepository) createAttemptTx(
	ctx context.Context,
	tx pgx.Tx,
	input CreateSubmissionAttemptInput,
) (*CreatedSubmissionAttempt, error) {
	if err := lockSubmissionWindow(
		ctx,
		tx,
		input.AssignmentID,
		input.StudentID,
		input.SubmittedAt,
	); err != nil {
		return nil, err
	}

	submission, err := prepareSubmissionParent(
		ctx,
		tx,
		input.AssignmentID,
		input.StudentID,
		input.ExpectedSubmissionVersion,
	)
	if err != nil {
		return nil, err
	}

	attempt, err := insertSubmissionAttempt(
		ctx,
		tx,
		submission.ID,
		submission.LatestAttemptNumber,
		input.Content,
		input.SubmittedAt,
	)
	if err != nil {
		return nil, err
	}

	attachments := make(
		[]model.SubmissionAttachment,
		0,
		len(input.Attachments),
	)

	for _, attachmentInput := range input.Attachments {
		attachment, err := insertSubmissionAttachment(
			ctx,
			tx,
			attempt.ID,
			attachmentInput,
		)
		if err != nil {
			return nil, err
		}

		attachments = append(
			attachments,
			*attachment,
		)
	}

	return &CreatedSubmissionAttempt{
		Submission:  *submission,
		Attempt:     *attempt,
		Attachments: attachments,
	}, nil
}

// GetRequestResult 查询当前学生与当前作业下某个请求编号的提交结果。
//
// 请求编号、作业和学生在同一条 SQL 里一起限定：不先按全局请求编号读取完整结果，
// 再在 Go 里判断归属，避免其他学生或作业的记录被读出进程。
//
// 这个入口只读取已经存在的请求记录，成功返回必然是一次重放，因此统一把
// Replayed 置为 true；创建路径的标记由 CreateAttemptIdempotent 自己设置。
func (r *SubmissionRepository) GetRequestResult(
	ctx context.Context,
	assignmentID string,
	studentID string,
	requestID string,
) (*SubmissionRequestResult, error) {
	const query = `
		SELECT
			request.request_id::text,
			request.request_fingerprint,
			request.attempt_id::text,
			request.created_at,
			submission.id::text,
			submission.assignment_id::text,
			submission.student_id::text,
			submission.latest_attempt_number,
			submission.version,
			submission.created_at,
			submission.updated_at,
			attempt.id::text,
			attempt.submission_id::text,
			attempt.attempt_number,
			attempt.content,
			attempt.status,
			attempt.submitted_at,
			attempt.score::text,
			attempt.feedback,
			attempt.graded_by::text,
			attempt.graded_at,
			attempt.grade_published_at,
			attempt.version,
			attempt.created_at,
			attempt.updated_at,
			attachment.id::text,
			attachment.attempt_id::text,
			attachment.original_filename,
			attachment.object_key,
			attachment.content_type,
			attachment.size_bytes,
			attachment.sha256,
			attachment.created_at
		FROM assignment_submission_requests AS request
		INNER JOIN assignment_submission_attempts AS attempt
			ON attempt.id = request.attempt_id
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		LEFT JOIN submission_attachments AS attachment
			ON attachment.attempt_id = attempt.id
		WHERE request.request_id = $1
			AND submission.assignment_id = $2
			AND submission.student_id = $3
		ORDER BY
			attachment.created_at ASC,
			attachment.id ASC
	`

	rows, err := r.db.Query(
		ctx,
		query,
		requestID,
		assignmentID,
		studentID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result, err := scanSubmissionRequestResult(rows)
	if err != nil {
		return nil, err
	}

	result.Replayed = true

	return result, nil
}

// CreateAttemptIdempotent 按请求编号幂等创建提交尝试。
//
// 已有同编号同指纹记录时在截止、作业状态和版本检查之前短路返回原结果：首次提交
// 成功后作业即使截止或关闭，同一请求的网络重放仍然拿到原结果，不会被当成新的迟交。
func (r *SubmissionRepository) CreateAttemptIdempotent(
	ctx context.Context,
	input CreateIdempotentSubmissionAttemptInput,
) (*SubmissionRequestResult, error) {
	if err := validateIdempotentSubmissionInput(input); err != nil {
		return nil, err
	}

	existing, err := r.GetRequestResult(
		ctx,
		input.AssignmentID,
		input.StudentID,
		input.RequestID,
	)
	if err != nil && !errors.Is(err, ErrSubmissionRequestNotFound) {
		return nil, err
	}
	if existing != nil {
		if !bytes.Equal(
			existing.Request.RequestFingerprint,
			input.RequestFingerprint,
		) {
			return nil, ErrSubmissionRequestConflict
		}

		return existing, nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	created, err := r.createAttemptTx(
		ctx,
		tx,
		input.CreateSubmissionAttemptInput,
	)
	if err != nil {
		_ = tx.Rollback(ctx)

		return r.resolveRequestAfterFailure(ctx, input, err, false)
	}

	request, err := insertSubmissionRequest(
		ctx,
		tx,
		input.RequestID,
		input.RequestFingerprint,
		created.Attempt.ID,
	)
	if err != nil {
		_ = tx.Rollback(ctx)

		return r.resolveRequestAfterFailure(ctx, input, err, false)
	}

	// 提交错误不等于“没有提交”：连接可能在数据库已提交后断开，交给回查判定。
	// 这个分支是提交结果可能不确定的唯一来源，因此标记提交已经进入 Commit。
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(ctx)

		return r.resolveRequestAfterFailure(ctx, input, err, true)
	}

	// 重放走读取路径，首次响应走创建路径，两者必须给出同样的附件顺序。
	sortSubmissionAttachments(created.Attachments)

	return &SubmissionRequestResult{
		Request:     *request,
		Submission:  created.Submission,
		Attempt:     created.Attempt,
		Attachments: created.Attachments,
		Replayed:    false,
	}, nil
}

// sortSubmissionAttachments 把附件排成读取路径使用的顺序。
//
// 所有读取路径都按 created_at ASC、id ASC 返回附件，而创建路径按插入顺序返回。
// 幂等入口必须让首次响应与重放响应完全一致，所以这里改成与读取一致的顺序。
// 一次事务里写入的附件共享同一个 created_at，实际由主键决定先后；附件主键是
// UUID，其文本顺序与数据库比较时的字节顺序一致。
func sortSubmissionAttachments(
	attachments []model.SubmissionAttachment,
) {
	sort.Slice(
		attachments,
		func(first int, second int) bool {
			if !attachments[first].CreatedAt.Equal(
				attachments[second].CreatedAt,
			) {
				return attachments[first].CreatedAt.Before(
					attachments[second].CreatedAt,
				)
			}

			return attachments[first].ID < attachments[second].ID
		},
	)
}

// resolveRequestAfterFailure 在事务失败后按请求编号回查最终状态。
//
// 并发落败的那一次不一定先看到请求编号冲突，也可能先看到版本冲突、提交次数冲突
// 或父记录竞争，因此失败后不能直接下结论：要以请求编号为准重新判断赢家是否落库。
//
// commitReached 为真表示事务已经进入 Commit 且 Commit 返回了错误。只有这种回查
// 仍然确认不了最终状态的情况才标记为提交结果不确定：进入 Commit 之前的确定性失败
// 没有提交成功的可能，回查不到就说明这次确实没有落库，不需要额外的标记。
func (r *SubmissionRepository) resolveRequestAfterFailure(
	ctx context.Context,
	input CreateIdempotentSubmissionAttemptInput,
	cause error,
	commitReached bool,
) (*SubmissionRequestResult, error) {
	existing, err := r.GetRequestResult(
		ctx,
		input.AssignmentID,
		input.StudentID,
		input.RequestID,
	)
	switch {
	case err == nil:
		if !bytes.Equal(
			existing.Request.RequestFingerprint,
			input.RequestFingerprint,
		) {
			return nil, ErrSubmissionRequestConflict
		}

		return existing, nil

	case !errors.Is(err, ErrSubmissionRequestNotFound):
		// 回查本身失败：不确定就上报原始错误，不谎报重放，也不吞掉故障。
		return nil, submissionRequestUnconfirmed(cause, commitReached)
	}

	// 当前学生与作业下没有记录：请求编号可能已被其他学生或作业占用。
	occupied, err := r.requestIDOccupied(ctx, input.RequestID)
	if err != nil {
		return nil, submissionRequestUnconfirmed(cause, commitReached)
	}
	if occupied {
		return nil, ErrSubmissionRequestConflict
	}

	return nil, submissionRequestUnconfirmed(cause, commitReached)
}

// submissionRequestUnconfirmed 在回查无法确认最终状态时保留原始失败错误。
// 事务已经进入 Commit 的分支额外标记提交结果不确定，让调用方不敢立即删除对象；
// 提交之前的确定性失败原样返回，不会被误标成不确定。
func submissionRequestUnconfirmed(
	cause error,
	commitReached bool,
) error {
	if !commitReached {
		return cause
	}

	return wrapSubmissionCommitUncertain(cause)
}

// submissionCommitUncertainError 表示提交结果不确定，并隐藏底层提交错误文本。
//
// Error 只返回稳定文本：底层驱动错误可能带数据库连接串、对象键或请求指纹，
// 不能进入对外错误文本。原始错误仍然保留在错误链里，errors.Is 可以同时识别
// 不确定标记和原始提交错误，因此隐藏文本不会丢失错误链。
type submissionCommitUncertainError struct {
	commitError error
}

func (e *submissionCommitUncertainError) Error() string {
	return ErrSubmissionCommitUncertain.Error()
}

func (e *submissionCommitUncertainError) Unwrap() []error {
	return []error{ErrSubmissionCommitUncertain, e.commitError}
}

// wrapSubmissionCommitUncertain 把 Commit 错误包装成可识别的提交结果不确定。
func wrapSubmissionCommitUncertain(commitError error) error {
	if commitError == nil {
		return ErrSubmissionCommitUncertain
	}

	return &submissionCommitUncertainError{commitError: commitError}
}

// requestIDOccupied 判断请求编号是否已被任何学生或作业占用。
// 只返回是否存在，不读取也不返回占用方的任何字段。
func (r *SubmissionRepository) requestIDOccupied(
	ctx context.Context,
	requestID string,
) (bool, error) {
	const query = `
		SELECT EXISTS (
			SELECT 1
			FROM assignment_submission_requests
			WHERE request_id = $1
		)
	`

	var occupied bool
	err := r.db.QueryRow(ctx, query, requestID).Scan(&occupied)
	if err != nil {
		return false, err
	}

	return occupied, nil
}

// GetStudentHistory 查询指定学生的一份作业提交，并按提交编号倒序分页返回提交次数。
func (r *SubmissionRepository) GetStudentHistory(
	ctx context.Context,
	assignmentID string,
	studentID string,
	limit int,
	offset int,
) (*StudentSubmissionHistory, error) {
	const submissionQuery = `
		SELECT
			id::text,
			assignment_id::text,
			student_id::text,
			latest_attempt_number,
			version,
			created_at,
			updated_at
		FROM assignment_submissions
		WHERE assignment_id = $1
			AND student_id = $2
	`

	submission, err := scanAssignmentSubmission(
		r.db.QueryRow(
			ctx,
			submissionQuery,
			assignmentID,
			studentID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionNotFound
	}
	if err != nil {
		return nil, err
	}

	const attemptsQuery = `
		WITH paged_attempts AS (
			SELECT
				id,
				submission_id,
				attempt_number,
				content,
				status,
				submitted_at,
				score,
				feedback,
				graded_by,
				graded_at,
				grade_published_at,
				version,
				created_at,
				updated_at
			FROM assignment_submission_attempts
			WHERE submission_id = $1
			ORDER BY attempt_number DESC, id ASC
			LIMIT $2 OFFSET $3
		)
		SELECT
			attempt.id::text,
			attempt.submission_id::text,
			attempt.attempt_number,
			attempt.content,
			attempt.status,
			attempt.submitted_at,
			attempt.score::text,
			attempt.feedback,
			attempt.graded_by::text,
			attempt.graded_at,
			attempt.grade_published_at,
			attempt.version,
			attempt.created_at,
			attempt.updated_at,
			attachment.id::text,
			attachment.attempt_id::text,
			attachment.original_filename,
			attachment.object_key,
			attachment.content_type,
			attachment.size_bytes,
			attachment.sha256,
			attachment.created_at
		FROM paged_attempts AS attempt
		LEFT JOIN submission_attachments AS attachment
			ON attachment.attempt_id = attempt.id
		ORDER BY
			attempt.attempt_number DESC,
			attempt.id ASC,
			attachment.created_at ASC,
			attachment.id ASC
	`

	rows, err := r.db.Query(
		ctx,
		attemptsQuery,
		submission.ID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	attempts := make([]SubmissionAttemptHistory, 0, limit)
	attemptIndexes := make(map[string]int, limit)

	for rows.Next() {
		var attempt model.AssignmentSubmissionAttempt
		var attachmentID *string
		var attachmentAttemptID *string
		var attachmentFilename *string
		var attachmentObjectKey *string
		var attachmentContentType *string
		var attachmentSizeBytes *int64
		var attachmentSHA256 *string
		var attachmentCreatedAt *time.Time

		if err := rows.Scan(
			&attempt.ID,
			&attempt.SubmissionID,
			&attempt.AttemptNumber,
			&attempt.Content,
			&attempt.Status,
			&attempt.SubmittedAt,
			&attempt.Score,
			&attempt.Feedback,
			&attempt.GradedBy,
			&attempt.GradedAt,
			&attempt.GradePublishedAt,
			&attempt.Version,
			&attempt.CreatedAt,
			&attempt.UpdatedAt,
			&attachmentID,
			&attachmentAttemptID,
			&attachmentFilename,
			&attachmentObjectKey,
			&attachmentContentType,
			&attachmentSizeBytes,
			&attachmentSHA256,
			&attachmentCreatedAt,
		); err != nil {
			return nil, err
		}

		attemptIndex, exists := attemptIndexes[attempt.ID]
		if !exists {
			attemptIndex = len(attempts)
			attemptIndexes[attempt.ID] = attemptIndex
			attempts = append(
				attempts,
				SubmissionAttemptHistory{
					Attempt:     attempt,
					Attachments: make([]model.SubmissionAttachment, 0),
				},
			)
		}

		if attachmentID != nil {
			attempts[attemptIndex].Attachments = append(
				attempts[attemptIndex].Attachments,
				model.SubmissionAttachment{
					ID:               *attachmentID,
					AttemptID:        *attachmentAttemptID,
					OriginalFilename: *attachmentFilename,
					ObjectKey:        *attachmentObjectKey,
					ContentType:      *attachmentContentType,
					SizeBytes:        *attachmentSizeBytes,
					SHA256:           *attachmentSHA256,
					CreatedAt:        *attachmentCreatedAt,
				},
			)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &StudentSubmissionHistory{
		Submission: *submission,
		Attempts:   attempts,
		Total:      int64(submission.LatestAttemptNumber),
	}, nil
}

// ListByAssignment 一次联表查询返回每个逻辑提交的最新提交摘要。
func (r *SubmissionRepository) ListByAssignment(
	ctx context.Context,
	assignmentID string,
	limit int,
	offset int,
) (*AssignmentSubmissionListPage, error) {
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
		FROM assignment_submissions
		WHERE assignment_id = $1
	`

	var total int64
	if err := tx.QueryRow(ctx, countQuery, assignmentID).Scan(&total); err != nil {
		return nil, err
	}

	const query = `
		SELECT
			submission.id::text,
			submission.student_id::text,
			student.username,
			submission.version,
			submission.latest_attempt_number,
			attempt.id::text,
			attempt.submitted_at,
			attempt.status,
			attempt.score::text,
			(attempt.grade_published_at IS NOT NULL),
			COUNT(attachment.id)::int
		FROM assignment_submissions AS submission
		INNER JOIN users AS student
			ON student.id = submission.student_id
		INNER JOIN assignment_submission_attempts AS attempt
			ON attempt.submission_id = submission.id
			AND attempt.attempt_number = submission.latest_attempt_number
		LEFT JOIN submission_attachments AS attachment
			ON attachment.attempt_id = attempt.id
		WHERE submission.assignment_id = $1
		GROUP BY
			submission.id,
			student.username,
			attempt.id
		ORDER BY attempt.submitted_at DESC, submission.id ASC
		LIMIT $2 OFFSET $3
	`

	rows, err := tx.Query(ctx, query, assignmentID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]AssignmentSubmissionListItem, 0, limit)
	for rows.Next() {
		var item AssignmentSubmissionListItem
		if err := rows.Scan(
			&item.SubmissionID,
			&item.StudentID,
			&item.StudentUsername,
			&item.SubmissionVersion,
			&item.LatestAttemptNumber,
			&item.LatestAttemptID,
			&item.LatestSubmittedAt,
			&item.LatestAttemptStatus,
			&item.Score,
			&item.GradePublished,
			&item.AttachmentCount,
		); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &AssignmentSubmissionListPage{
		Items: items,
		Total: total,
	}, nil
}

// GetManagedHistory 返回管理端授权上下文和分页提交历史。
func (r *SubmissionRepository) GetManagedHistory(
	ctx context.Context,
	submissionID string,
	limit int,
	offset int,
) (*ManagedSubmissionHistory, error) {
	access, err := r.getManagedSubmissionAccess(ctx, submissionID)
	if err != nil {
		return nil, err
	}

	history, err := r.GetStudentHistory(
		ctx,
		access.Submission.AssignmentID,
		access.Submission.StudentID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	return &ManagedSubmissionHistory{
		Access:   *access,
		Attempts: history.Attempts,
		Total:    history.Total,
	}, nil
}

// GetManagedAttemptDetail 返回单次提交详情及其管理授权上下文。
func (r *SubmissionRepository) GetManagedAttemptDetail(
	ctx context.Context,
	attemptID string,
) (*ManagedSubmissionAttemptDetail, error) {
	const query = `
		SELECT
			submission.id::text,
			submission.assignment_id::text,
			submission.student_id::text,
			submission.latest_attempt_number,
			submission.version,
			submission.created_at,
			submission.updated_at,
			assignment.course_id::text,
			course.teacher_id::text,
			course.status,
			assignment.status,
			assignment.max_score::text,
			attempt.id::text,
			attempt.submission_id::text,
			attempt.attempt_number,
			attempt.content,
			attempt.status,
			attempt.submitted_at,
			attempt.score::text,
			attempt.feedback,
			attempt.graded_by::text,
			attempt.graded_at,
			attempt.grade_published_at,
			attempt.version,
			attempt.created_at,
			attempt.updated_at
		FROM assignment_submission_attempts AS attempt
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		INNER JOIN assignments AS assignment
			ON assignment.id = submission.assignment_id
		INNER JOIN courses AS course
			ON course.id = assignment.course_id
		WHERE attempt.id = $1
	`

	var result ManagedSubmissionAttemptDetail
	err := r.db.QueryRow(ctx, query, attemptID).Scan(
		&result.Access.Submission.ID,
		&result.Access.Submission.AssignmentID,
		&result.Access.Submission.StudentID,
		&result.Access.Submission.LatestAttemptNumber,
		&result.Access.Submission.Version,
		&result.Access.Submission.CreatedAt,
		&result.Access.Submission.UpdatedAt,
		&result.Access.CourseID,
		&result.Access.CourseTeacherID,
		&result.Access.CourseStatus,
		&result.Access.AssignmentStatus,
		&result.Access.AssignmentMaxScore,
		&result.Attempt.ID,
		&result.Attempt.SubmissionID,
		&result.Attempt.AttemptNumber,
		&result.Attempt.Content,
		&result.Attempt.Status,
		&result.Attempt.SubmittedAt,
		&result.Attempt.Score,
		&result.Attempt.Feedback,
		&result.Attempt.GradedBy,
		&result.Attempt.GradedAt,
		&result.Attempt.GradePublishedAt,
		&result.Attempt.Version,
		&result.Attempt.CreatedAt,
		&result.Attempt.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionAttemptNotFound
	}
	if err != nil {
		return nil, err
	}

	const attachmentsQuery = `
		SELECT
			id::text,
			attempt_id::text,
			original_filename,
			object_key,
			content_type,
			size_bytes,
			sha256,
			created_at
		FROM submission_attachments
		WHERE attempt_id = $1
		ORDER BY created_at ASC, id ASC
	`

	rows, err := r.db.Query(ctx, attachmentsQuery, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result.Attachments = make([]model.SubmissionAttachment, 0)
	for rows.Next() {
		var attachment model.SubmissionAttachment
		if err := rows.Scan(
			&attachment.ID,
			&attachment.AttemptID,
			&attachment.OriginalFilename,
			&attachment.ObjectKey,
			&attachment.ContentType,
			&attachment.SizeBytes,
			&attachment.SHA256,
			&attachment.CreatedAt,
		); err != nil {
			return nil, err
		}
		result.Attachments = append(result.Attachments, attachment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &result, nil
}

// GradeAttempt 原子确认最新提交、状态和版本后写入或覆盖评分。
func (r *SubmissionRepository) GradeAttempt(
	ctx context.Context,
	input GradeSubmissionAttemptInput,
) (*model.AssignmentSubmissionAttempt, error) {
	const query = `
		UPDATE assignment_submission_attempts AS attempt
		SET
			status = 'graded',
			score = $3,
			feedback = $4,
			graded_by = $5,
			graded_at = $6,
			grade_published_at = NULL,
			version = attempt.version + 1,
			updated_at = GREATEST(
				NOW(),
				attempt.updated_at + INTERVAL '1 microsecond'
			)
		FROM
			assignment_submissions AS submission,
			assignments AS assignment,
			courses AS course
		WHERE attempt.id = $1
			AND attempt.version = $2
			AND submission.id = attempt.submission_id
			AND submission.latest_attempt_number = attempt.attempt_number
			AND assignment.id = submission.assignment_id
			AND assignment.status IN ('published', 'closed')
			AND course.id = assignment.course_id
			AND course.status <> 'archived'
		RETURNING
			attempt.id::text,
			attempt.submission_id::text,
			attempt.attempt_number,
			attempt.content,
			attempt.status,
			attempt.submitted_at,
			attempt.score::text,
			attempt.feedback,
			attempt.graded_by::text,
			attempt.graded_at,
			attempt.grade_published_at,
			attempt.version,
			attempt.created_at,
			attempt.updated_at
	`

	attempt, err := scanSubmissionAttempt(
		r.db.QueryRow(
			ctx,
			query,
			input.AttemptID,
			input.ExpectedVersion,
			input.Score,
			input.Feedback,
			input.GradedBy,
			input.GradedAt,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionGradeConflict
	}
	if err != nil {
		return nil, err
	}

	return attempt, nil
}

// PublishGrades 在短事务中发布一份作业当前最新且已评分的提交次数。
func (r *SubmissionRepository) PublishGrades(
	ctx context.Context,
	assignmentID string,
	publishedAt time.Time,
) (int64, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const stateQuery = `
		SELECT assignment.status, course.status
		FROM assignments AS assignment
		INNER JOIN courses AS course
			ON course.id = assignment.course_id
		WHERE assignment.id = $1
		FOR SHARE OF assignment, course
	`
	var assignmentStatus string
	var courseStatus string
	err = tx.QueryRow(ctx, stateQuery, assignmentID).Scan(
		&assignmentStatus,
		&courseStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrAssignmentNotFound
	}
	if err != nil {
		return 0, err
	}
	if courseStatus == model.CourseStatusArchived ||
		(assignmentStatus != model.AssignmentStatusPublished &&
			assignmentStatus != model.AssignmentStatusClosed) {
		return 0, ErrGradePublicationConflict
	}

	const updateQuery = `
		UPDATE assignment_submission_attempts AS attempt
		SET
			grade_published_at = $2,
			version = attempt.version + 1,
			updated_at = GREATEST(
				NOW(),
				attempt.updated_at + INTERVAL '1 microsecond'
			)
		FROM assignment_submissions AS submission
		WHERE submission.assignment_id = $1
			AND attempt.submission_id = submission.id
			AND attempt.attempt_number = submission.latest_attempt_number
			AND attempt.status = 'graded'
			AND attempt.grade_published_at IS NULL
	`

	commandTag, err := tx.Exec(ctx, updateQuery, assignmentID, publishedAt)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}

	return commandTag.RowsAffected(), nil
}

func (r *SubmissionRepository) getManagedSubmissionAccess(
	ctx context.Context,
	submissionID string,
) (*ManagedSubmissionAccess, error) {
	const query = `
		SELECT
			submission.id::text,
			submission.assignment_id::text,
			submission.student_id::text,
			submission.latest_attempt_number,
			submission.version,
			submission.created_at,
			submission.updated_at,
			assignment.course_id::text,
			course.teacher_id::text,
			course.status,
			assignment.status,
			assignment.max_score::text
		FROM assignment_submissions AS submission
		INNER JOIN assignments AS assignment
			ON assignment.id = submission.assignment_id
		INNER JOIN courses AS course
			ON course.id = assignment.course_id
		WHERE submission.id = $1
	`

	var result ManagedSubmissionAccess
	err := r.db.QueryRow(ctx, query, submissionID).Scan(
		&result.Submission.ID,
		&result.Submission.AssignmentID,
		&result.Submission.StudentID,
		&result.Submission.LatestAttemptNumber,
		&result.Submission.Version,
		&result.Submission.CreatedAt,
		&result.Submission.UpdatedAt,
		&result.CourseID,
		&result.CourseTeacherID,
		&result.CourseStatus,
		&result.AssignmentStatus,
		&result.AssignmentMaxScore,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionNotFound
	}
	if err != nil {
		return nil, err
	}

	return &result, nil
}

// validateIdempotentSubmissionInput 在访问数据库前检查幂等提交的前置条件。
// 请求编号和指纹都是客户端直接给出的字段，必须先挡住明显非法的输入，
// 避免用长度错误的字节去写约束、或者用空编号去查一遍数据库。
func validateIdempotentSubmissionInput(
	input CreateIdempotentSubmissionAttemptInput,
) error {
	if strings.TrimSpace(input.RequestID) == "" {
		return ErrInvalidSubmissionRequest
	}

	if len(input.RequestFingerprint) != submissionRequestFingerprintLength {
		return ErrInvalidSubmissionRequest
	}

	return nil
}

// insertSubmissionRequest 在同一事务里写入请求编号到提交尝试的幂等映射。
func insertSubmissionRequest(
	ctx context.Context,
	tx pgx.Tx,
	requestID string,
	requestFingerprint []byte,
	attemptID string,
) (*model.AssignmentSubmissionRequest, error) {
	const query = `
		INSERT INTO assignment_submission_requests (
			request_id,
			request_fingerprint,
			attempt_id
		)
		VALUES ($1, $2, $3)
		RETURNING
			request_id::text,
			request_fingerprint,
			attempt_id::text,
			created_at
	`

	var request model.AssignmentSubmissionRequest

	err := tx.QueryRow(
		ctx,
		query,
		requestID,
		requestFingerprint,
		attemptID,
	).Scan(
		&request.RequestID,
		&request.RequestFingerprint,
		&request.AttemptID,
		&request.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &request, nil
}

// lockSubmissionWindow 锁定并再次检查所有可能在上传期间变化的提交条件。
func lockSubmissionWindow(
	ctx context.Context,
	tx pgx.Tx,
	assignmentID string,
	studentID string,
	submittedAt time.Time,
) error {
	const assignmentQuery = `
		SELECT
			a.status,
			a.due_at,
			c.status
		FROM assignments AS a
		INNER JOIN courses AS c
			ON c.id = a.course_id
		WHERE a.id = $1
		FOR SHARE OF a, c
	`

	var assignmentStatus string
	var dueAt *time.Time
	var courseStatus string

	err := tx.QueryRow(
		ctx,
		assignmentQuery,
		assignmentID,
	).Scan(
		&assignmentStatus,
		&dueAt,
		&courseStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAssignmentNotFound
	}
	if err != nil {
		return err
	}

	if assignmentStatus != model.AssignmentStatusPublished {
		return ErrAssignmentNotOpenForSubmission
	}

	if courseStatus == model.CourseStatusArchived {
		return ErrArchivedCourseSubmission
	}

	if dueAt != nil && submittedAt.After(*dueAt) {
		return ErrSubmissionDeadlinePassed
	}

	const enrollmentQuery = `
		SELECT status
		FROM course_enrollments
		WHERE course_id = (
			SELECT course_id
			FROM assignments
			WHERE id = $1
		)
			AND student_id = $2
		FOR SHARE
	`

	var enrollmentStatus string

	err = tx.QueryRow(
		ctx,
		enrollmentQuery,
		assignmentID,
		studentID,
	).Scan(
		&enrollmentStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrActiveEnrollmentRequired
	}
	if err != nil {
		return err
	}

	if enrollmentStatus != model.EnrollmentStatusActive {
		return ErrActiveEnrollmentRequired
	}

	return nil
}

// prepareSubmissionParent 创建父记录，或锁定并推进现有父记录的版本。
func prepareSubmissionParent(
	ctx context.Context,
	tx pgx.Tx,
	assignmentID string,
	studentID string,
	expectedVersion int,
) (*model.AssignmentSubmission, error) {
	if expectedVersion == 0 {
		const insertQuery = `
			INSERT INTO assignment_submissions (
				assignment_id,
				student_id
			)
			VALUES ($1, $2)
			ON CONFLICT (assignment_id, student_id)
				DO NOTHING
			RETURNING
				id::text,
				assignment_id::text,
				student_id::text,
				latest_attempt_number,
				version,
				created_at,
				updated_at
		`

		submission, err := scanAssignmentSubmission(
			tx.QueryRow(
				ctx,
				insertQuery,
				assignmentID,
				studentID,
			),
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSubmissionVersionConflict
		}
		if err != nil {
			return nil, err
		}

		return submission, nil
	}

	if expectedVersion < 0 {
		return nil, ErrSubmissionVersionConflict
	}

	const lockQuery = `
		SELECT
			id::text,
			assignment_id::text,
			student_id::text,
			latest_attempt_number,
			version,
			created_at,
			updated_at
		FROM assignment_submissions
		WHERE assignment_id = $1
			AND student_id = $2
		FOR UPDATE
	`

	submission, err := scanAssignmentSubmission(
		tx.QueryRow(
			ctx,
			lockQuery,
			assignmentID,
			studentID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionVersionConflict
	}
	if err != nil {
		return nil, err
	}

	if submission.Version != expectedVersion {
		return nil, ErrSubmissionVersionConflict
	}

	const updateQuery = `
		UPDATE assignment_submissions
		SET
			latest_attempt_number = latest_attempt_number + 1,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
		RETURNING
			id::text,
			assignment_id::text,
			student_id::text,
			latest_attempt_number,
			version,
			created_at,
			updated_at
	`

	updatedSubmission, err := scanAssignmentSubmission(
		tx.QueryRow(
			ctx,
			updateQuery,
			submission.ID,
			expectedVersion,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionVersionConflict
	}
	if err != nil {
		return nil, err
	}

	return updatedSubmission, nil
}

// insertSubmissionAttempt 写入一条不可变的提交内容记录。
func insertSubmissionAttempt(
	ctx context.Context,
	tx pgx.Tx,
	submissionID string,
	attemptNumber int,
	content *string,
	submittedAt time.Time,
) (*model.AssignmentSubmissionAttempt, error) {
	const query = `
		INSERT INTO assignment_submission_attempts (
			submission_id,
			attempt_number,
			content,
			submitted_at
		)
		VALUES ($1, $2, $3, $4)
		RETURNING
			id::text,
			submission_id::text,
			attempt_number,
			content,
			status,
			submitted_at,
			score::text,
			feedback,
			graded_by::text,
			graded_at,
			grade_published_at,
			version,
			created_at,
			updated_at
	`

	return scanSubmissionAttempt(
		tx.QueryRow(
			ctx,
			query,
			submissionID,
			attemptNumber,
			content,
			submittedAt,
		),
	)
}

// insertSubmissionAttachment 在同一事务中写入一条附件元数据。
func insertSubmissionAttachment(
	ctx context.Context,
	tx pgx.Tx,
	attemptID string,
	input NewSubmissionAttachment,
) (*model.SubmissionAttachment, error) {
	const query = `
		INSERT INTO submission_attachments (
			attempt_id,
			original_filename,
			object_key,
			content_type,
			size_bytes,
			sha256
		)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING
			id::text,
			attempt_id::text,
			original_filename,
			object_key,
			content_type,
			size_bytes,
			sha256,
			created_at
	`

	var attachment model.SubmissionAttachment

	err := tx.QueryRow(
		ctx,
		query,
		attemptID,
		input.OriginalFilename,
		input.ObjectKey,
		input.ContentType,
		input.SizeBytes,
		input.SHA256,
	).Scan(
		&attachment.ID,
		&attachment.AttemptID,
		&attachment.OriginalFilename,
		&attachment.ObjectKey,
		&attachment.ContentType,
		&attachment.SizeBytes,
		&attachment.SHA256,
		&attachment.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &attachment, nil
}

// scanAssignmentSubmission 扫描一条逻辑提交记录。
func scanAssignmentSubmission(
	row pgx.Row,
) (*model.AssignmentSubmission, error) {
	var submission model.AssignmentSubmission

	err := row.Scan(
		&submission.ID,
		&submission.AssignmentID,
		&submission.StudentID,
		&submission.LatestAttemptNumber,
		&submission.Version,
		&submission.CreatedAt,
		&submission.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &submission, nil
}

// scanSubmissionAttempt 扫描一条提交次数记录。
func scanSubmissionAttempt(
	row pgx.Row,
) (*model.AssignmentSubmissionAttempt, error) {
	var attempt model.AssignmentSubmissionAttempt

	err := row.Scan(
		&attempt.ID,
		&attempt.SubmissionID,
		&attempt.AttemptNumber,
		&attempt.Content,
		&attempt.Status,
		&attempt.SubmittedAt,
		&attempt.Score,
		&attempt.Feedback,
		&attempt.GradedBy,
		&attempt.GradedAt,
		&attempt.GradePublishedAt,
		&attempt.Version,
		&attempt.CreatedAt,
		&attempt.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &attempt, nil
}

// scanSubmissionRequestResult 扫描请求记录及其提交结果。
// 结果集按附件左连接展开，附件为空的组合说明该次提交没有附件。
func scanSubmissionRequestResult(
	rows pgx.Rows,
) (*SubmissionRequestResult, error) {
	var result *SubmissionRequestResult

	for rows.Next() {
		var (
			attachmentID           *string
			attachmentAttemptID    *string
			attachmentOriginalName *string
			attachmentObjectKey    *string
			attachmentContentType  *string
			attachmentSizeBytes    *int64
			attachmentSHA256       *string
			attachmentCreatedAt    *time.Time
		)

		if result == nil {
			result = &SubmissionRequestResult{
				Attachments: make([]model.SubmissionAttachment, 0),
			}
		}

		err := rows.Scan(
			&result.Request.RequestID,
			&result.Request.RequestFingerprint,
			&result.Request.AttemptID,
			&result.Request.CreatedAt,
			&result.Submission.ID,
			&result.Submission.AssignmentID,
			&result.Submission.StudentID,
			&result.Submission.LatestAttemptNumber,
			&result.Submission.Version,
			&result.Submission.CreatedAt,
			&result.Submission.UpdatedAt,
			&result.Attempt.ID,
			&result.Attempt.SubmissionID,
			&result.Attempt.AttemptNumber,
			&result.Attempt.Content,
			&result.Attempt.Status,
			&result.Attempt.SubmittedAt,
			&result.Attempt.Score,
			&result.Attempt.Feedback,
			&result.Attempt.GradedBy,
			&result.Attempt.GradedAt,
			&result.Attempt.GradePublishedAt,
			&result.Attempt.Version,
			&result.Attempt.CreatedAt,
			&result.Attempt.UpdatedAt,
			&attachmentID,
			&attachmentAttemptID,
			&attachmentOriginalName,
			&attachmentObjectKey,
			&attachmentContentType,
			&attachmentSizeBytes,
			&attachmentSHA256,
			&attachmentCreatedAt,
		)
		if err != nil {
			return nil, err
		}

		if attachmentID == nil {
			continue
		}

		result.Attachments = append(
			result.Attachments,
			model.SubmissionAttachment{
				ID:               *attachmentID,
				AttemptID:        *attachmentAttemptID,
				OriginalFilename: *attachmentOriginalName,
				ObjectKey:        *attachmentObjectKey,
				ContentType:      *attachmentContentType,
				SizeBytes:        *attachmentSizeBytes,
				SHA256:           *attachmentSHA256,
				CreatedAt:        *attachmentCreatedAt,
			},
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	if result == nil {
		return nil, ErrSubmissionRequestNotFound
	}

	return result, nil
}

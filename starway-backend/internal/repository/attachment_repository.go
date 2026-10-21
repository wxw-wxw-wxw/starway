package repository

import (
	"context" // 传递附件查询的取消信号和超时。
	"errors"  // 识别 PostgreSQL 无记录错误。

	"github.com/jackc/pgx/v5"         // 使用通用查询行和无记录错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回附件元数据模型。
)

// ErrSubmissionAttachmentNotFound 表示指定附件元数据不存在。
var ErrSubmissionAttachmentNotFound = errors.New(
	"submission attachment not found",
)

// SubmissionAttachmentAccess 保存附件下载授权需要的完整数据库关系。
type SubmissionAttachmentAccess struct {
	Attachment model.SubmissionAttachment

	StudentID string

	CourseTeacherID string

	CourseStatus string
}

// AttachmentRepository 负责 submission_attachments 表的查询。
type AttachmentRepository struct {
	db *pgxpool.Pool
}

// NewAttachmentRepository 创建附件元数据访问对象。
func NewAttachmentRepository(
	db *pgxpool.Pool,
) *AttachmentRepository {
	return &AttachmentRepository{
		db: db,
	}
}

// GetByID 根据附件 ID 查询完整内部元数据。
func (r *AttachmentRepository) GetByID(
	ctx context.Context,
	attachmentID string,
) (*model.SubmissionAttachment, error) {
	const query = `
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
		WHERE id = $1
	`

	attachment, err := scanSubmissionAttachment(
		r.db.QueryRow(
			ctx,
			query,
			attachmentID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionAttachmentNotFound
	}
	if err != nil {
		return nil, err
	}

	return attachment, nil
}

// GetWithAccessByID 沿附件、提交次数、逻辑提交、作业和课程查询下载授权上下文。
func (r *AttachmentRepository) GetWithAccessByID(
	ctx context.Context,
	attachmentID string,
) (*SubmissionAttachmentAccess, error) {
	const query = `
		SELECT
			attachment.id::text,
			attachment.attempt_id::text,
			attachment.original_filename,
			attachment.object_key,
			attachment.content_type,
			attachment.size_bytes,
			attachment.sha256,
			attachment.created_at,
			submission.student_id::text,
			course.teacher_id::text,
			course.status
		FROM submission_attachments AS attachment
		INNER JOIN assignment_submission_attempts AS attempt
			ON attempt.id = attachment.attempt_id
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		INNER JOIN assignments AS assignment
			ON assignment.id = submission.assignment_id
		INNER JOIN courses AS course
			ON course.id = assignment.course_id
		WHERE attachment.id = $1
	`

	var result SubmissionAttachmentAccess
	err := r.db.QueryRow(ctx, query, attachmentID).Scan(
		&result.Attachment.ID,
		&result.Attachment.AttemptID,
		&result.Attachment.OriginalFilename,
		&result.Attachment.ObjectKey,
		&result.Attachment.ContentType,
		&result.Attachment.SizeBytes,
		&result.Attachment.SHA256,
		&result.Attachment.CreatedAt,
		&result.StudentID,
		&result.CourseTeacherID,
		&result.CourseStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSubmissionAttachmentNotFound
	}
	if err != nil {
		return nil, err
	}

	return &result, nil
}

// ExistsByObjectKey 判断对象键是否仍被附件元数据引用。
func (r *AttachmentRepository) ExistsByObjectKey(
	ctx context.Context,
	objectKey string,
) (bool, error) {
	const query = `
		SELECT EXISTS (
			SELECT 1
			FROM submission_attachments
			WHERE object_key = $1
		)
	`

	var exists bool
	if err := r.db.QueryRow(ctx, query, objectKey).Scan(&exists); err != nil {
		return false, err
	}

	return exists, nil
}

// ListByAttemptID 按创建时间和 ID 稳定查询一次提交的全部附件。
func (r *AttachmentRepository) ListByAttemptID(
	ctx context.Context,
	attemptID string,
) ([]model.SubmissionAttachment, error) {
	const query = `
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
		ORDER BY
			created_at,
			id
	`

	rows, err := r.db.Query(
		ctx,
		query,
		attemptID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	attachments := make(
		[]model.SubmissionAttachment,
		0,
	)

	for rows.Next() {
		attachment, err := scanSubmissionAttachment(rows)
		if err != nil {
			return nil, err
		}

		attachments = append(
			attachments,
			*attachment,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return attachments, nil
}

// scanSubmissionAttachment 扫描一条附件元数据记录。
func scanSubmissionAttachment(
	row pgx.Row,
) (*model.SubmissionAttachment, error) {
	var attachment model.SubmissionAttachment

	err := row.Scan(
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

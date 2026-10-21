package repository

import (
	"context" // 创建附件仓储测试的数据库请求上下文。
	"errors"  // 判断附件不存在错误。
	"strings" // 生成固定长度的 SHA-256 测试值。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 构造不同时间，验证附件稳定排序。

	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 修改选课和课程状态以验证只读授权关系。
)

func TestAttachmentRepository_GetByID(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_get")
	created := createAttachmentRepositoryAttempt(t, pool, fixture)
	repository := NewAttachmentRepository(pool)

	attachment, err := repository.GetByID(
		context.Background(),
		created.Attachments[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	want := created.Attachments[0]
	if attachment.ID != want.ID ||
		attachment.AttemptID != created.Attempt.ID ||
		attachment.OriginalFilename != want.OriginalFilename ||
		attachment.ObjectKey != want.ObjectKey ||
		attachment.ContentType != want.ContentType ||
		attachment.SizeBytes != want.SizeBytes ||
		attachment.SHA256 != want.SHA256 ||
		attachment.CreatedAt.IsZero() {
		t.Fatalf("附件查询结果不正确：%+v", attachment)
	}
}

func TestAttachmentRepository_GetByID_NotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)

	attachment, err := NewAttachmentRepository(pool).GetByID(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
	)
	if !errors.Is(err, ErrSubmissionAttachmentNotFound) {
		t.Fatalf("预期 ErrSubmissionAttachmentNotFound，实际为 %v", err)
	}
	if attachment != nil {
		t.Fatal("附件不存在时不应返回模型")
	}
}

func TestAttachmentRepository_GetWithAccessByID(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_access")
	created := createAttachmentRepositoryAttempt(t, pool, fixture)

	_, err := pool.Exec(
		context.Background(),
		"UPDATE course_enrollments SET status = $3 WHERE course_id = $1 AND student_id = $2",
		fixture.courseID,
		fixture.studentID,
		model.EnrollmentStatusWithdrawn,
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(
		context.Background(),
		"UPDATE courses SET status = $2 WHERE id = $1",
		fixture.courseID,
		model.CourseStatusArchived,
	)
	if err != nil {
		t.Fatal(err)
	}

	access, err := NewAttachmentRepository(pool).GetWithAccessByID(
		context.Background(),
		created.Attachments[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if access.Attachment.ObjectKey != created.Attachments[0].ObjectKey ||
		access.StudentID != fixture.studentID ||
		access.CourseTeacherID != fixture.teacherID ||
		access.CourseStatus != model.CourseStatusArchived {
		t.Fatal("附件授权关系查询结果不正确")
	}
}

func TestAttachmentRepository_GetWithAccessByID_NotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	access, err := NewAttachmentRepository(pool).GetWithAccessByID(
		context.Background(),
		"00000000-0000-4000-8000-000000000000",
	)
	if !errors.Is(err, ErrSubmissionAttachmentNotFound) || access != nil {
		t.Fatalf("附件授权元数据不存在错误不正确：%v", err)
	}
}

func TestAttachmentRepository_ExistsByObjectKey(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_exists")
	created := createAttachmentRepositoryAttempt(t, pool, fixture)
	repository := NewAttachmentRepository(pool)

	exists, err := repository.ExistsByObjectKey(
		context.Background(),
		created.Attachments[0].ObjectKey,
	)
	if err != nil || !exists {
		t.Fatalf("已记录的附件对象键应存在：exists=%v err=%v", exists, err)
	}

	exists, err = repository.ExistsByObjectKey(
		context.Background(),
		"submissions/missing/object",
	)
	if err != nil || exists {
		t.Fatalf("未记录的对象键不应存在：exists=%v err=%v", exists, err)
	}
}

func TestAttachmentRepository_ListByAttemptID(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_list")
	created := createAttachmentRepositoryAttempt(t, pool, fixture)
	repository := NewAttachmentRepository(pool)

	firstCreatedAt := time.Date(
		2026,
		time.September,
		5,
		12,
		0,
		0,
		0,
		time.UTC,
	)
	secondCreatedAt := firstCreatedAt.Add(time.Second)

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE submission_attachments
		SET created_at = CASE
			WHEN id = $1::uuid THEN $3::timestamptz
			WHEN id = $2::uuid THEN $4::timestamptz
			ELSE created_at
		END
		WHERE id IN ($1::uuid, $2::uuid)
		`,
		created.Attachments[0].ID,
		created.Attachments[1].ID,
		secondCreatedAt,
		firstCreatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	attachments, err := repository.ListByAttemptID(
		context.Background(),
		created.Attempt.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if attachments == nil || len(attachments) != 2 {
		t.Fatalf("预期 2 个附件，实际为 %d", len(attachments))
	}
	if attachments[0].ID != created.Attachments[1].ID ||
		attachments[1].ID != created.Attachments[0].ID {
		t.Fatal("附件没有按 created_at、id 稳定排序")
	}
}

func TestAttachmentRepository_ListByAttemptID_Empty(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_empty")
	content := "没有附件的提交"

	created, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	attachments, err := NewAttachmentRepository(pool).ListByAttemptID(
		context.Background(),
		created.Attempt.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if attachments == nil {
		t.Fatal("无附件时应返回非 nil 空切片")
	}
	if len(attachments) != 0 {
		t.Fatalf("预期空附件列表，实际为 %d", len(attachments))
	}
}

func TestAttachmentRepository_DatabaseConstraints(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "att_checks")
	created := createAttachmentRepositoryAttempt(t, pool, fixture)

	tests := []struct {
		name string

		attemptID string

		filename string

		objectKey string

		contentType string

		sizeBytes int64

		sha256 string

		code string

		constraint string
	}{
		{
			name:        "blank_filename",
			attemptID:   created.Attempt.ID,
			filename:    "   ",
			objectKey:   "submissions/check/blank-filename",
			contentType: "application/pdf",
			sizeBytes:   1,
			sha256:      strings.Repeat("a", 64),
			code:        "23514",
			constraint:  "submission_attachments_original_filename_check",
		},
		{
			name:        "blank_object_key",
			attemptID:   created.Attempt.ID,
			filename:    "answer.pdf",
			objectKey:   "   ",
			contentType: "application/pdf",
			sizeBytes:   1,
			sha256:      strings.Repeat("a", 64),
			code:        "23514",
			constraint:  "submission_attachments_object_key_check",
		},
		{
			name:        "blank_content_type",
			attemptID:   created.Attempt.ID,
			filename:    "answer.pdf",
			objectKey:   "submissions/check/blank-type",
			contentType: "   ",
			sizeBytes:   1,
			sha256:      strings.Repeat("a", 64),
			code:        "23514",
			constraint:  "submission_attachments_content_type_check",
		},
		{
			name:        "zero_size",
			attemptID:   created.Attempt.ID,
			filename:    "answer.pdf",
			objectKey:   "submissions/check/zero-size",
			contentType: "application/pdf",
			sizeBytes:   0,
			sha256:      strings.Repeat("a", 64),
			code:        "23514",
			constraint:  "submission_attachments_size_bytes_check",
		},
		{
			name:        "too_large",
			attemptID:   created.Attempt.ID,
			filename:    "answer.pdf",
			objectKey:   "submissions/check/too-large",
			contentType: "application/pdf",
			sizeBytes:   20971521,
			sha256:      strings.Repeat("a", 64),
			code:        "23514",
			constraint:  "submission_attachments_size_bytes_check",
		},
		{
			name:        "invalid_sha256",
			attemptID:   created.Attempt.ID,
			filename:    "answer.pdf",
			objectKey:   "submissions/check/bad-sha",
			contentType: "application/pdf",
			sizeBytes:   1,
			sha256:      strings.Repeat("A", 64),
			code:        "23514",
			constraint:  "submission_attachments_sha256_check",
		},
		{
			name:        "missing_attempt",
			attemptID:   "00000000-0000-0000-0000-000000000000",
			filename:    "answer.pdf",
			objectKey:   "submissions/check/missing-attempt",
			contentType: "application/pdf",
			sizeBytes:   1,
			sha256:      strings.Repeat("a", 64),
			code:        "23503",
			constraint:  "submission_attachments_attempt_id_fkey",
		},
		{
			name:        "duplicate_object_key",
			attemptID:   created.Attempt.ID,
			filename:    "duplicate.pdf",
			objectKey:   created.Attachments[0].ObjectKey,
			contentType: "application/pdf",
			sizeBytes:   1,
			sha256:      strings.Repeat("a", 64),
			code:        "23505",
			constraint:  "submission_attachments_object_key_key",
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			_, err := pool.Exec(
				context.Background(),
				`
				INSERT INTO submission_attachments (
					attempt_id,
					original_filename,
					object_key,
					content_type,
					size_bytes,
					sha256
				)
				VALUES ($1, $2, $3, $4, $5, $6)
				`,
				test.attemptID,
				test.filename,
				test.objectKey,
				test.contentType,
				test.sizeBytes,
				test.sha256,
			)

			requireAssignmentDBError(
				t,
				err,
				test.code,
				test.constraint,
			)
		})
	}
}

func createAttachmentRepositoryAttempt(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture submissionRepositoryFixture,
) *CreatedSubmissionAttempt {
	t.Helper()

	content := "包含两个附件的答案"
	created, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "说明.pdf",
					ObjectKey:        "submissions/attachment/one/" + fixture.assignmentID,
					ContentType:      "application/pdf",
					SizeBytes:        1024,
					SHA256:           strings.Repeat("a", 64),
				},
				{
					OriginalFilename: "代码.zip",
					ObjectKey:        "submissions/attachment/two/" + fixture.assignmentID,
					ContentType:      "application/zip",
					SizeBytes:        2048,
					SHA256:           strings.Repeat("b", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	return created
}

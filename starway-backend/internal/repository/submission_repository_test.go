package repository

import (
	"bytes"        // 构造并比较请求指纹字节。
	"context"      // 创建测试数据库请求上下文。
	"encoding/hex" // 校验错误文本没有带出指纹内容。
	"errors"       // 判断仓储返回的可识别错误。
	"fmt"          // 组装带敏感内容的提交错误原因。
	"strings"      // 生成符合约束的 SHA-256 测试字符串。
	"testing"      // 编写和运行 Go 自动化测试。
	"time"         // 构造固定提交时间和截止时间。

	"github.com/jackc/pgx/v5"         // 在阻塞事务里查询锁等待状态。
	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用课程、作业和选课状态常量。
)

func TestSubmissionRepository_CreateAttempt_First(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(
		t,
		pool,
		"sub_first",
	)
	repository := NewSubmissionRepository(pool)

	content := "第一次作业答案"
	result, err := repository.CreateAttempt(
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

	if result.Submission.ID == "" || result.Attempt.ID == "" {
		t.Fatal("预期数据库生成提交和提交次数编号")
	}
	if result.Submission.AssignmentID != fixture.assignmentID ||
		result.Submission.StudentID != fixture.studentID {
		t.Fatal("逻辑提交关联信息不正确")
	}
	if result.Submission.LatestAttemptNumber != 1 ||
		result.Submission.Version != 1 {
		t.Fatalf(
			"预期首次提交编号和版本均为 1，实际为 %d 和 %d",
			result.Submission.LatestAttemptNumber,
			result.Submission.Version,
		)
	}
	if result.Attempt.SubmissionID != result.Submission.ID ||
		result.Attempt.AttemptNumber != 1 {
		t.Fatal("首次提交次数关联信息不正确")
	}
	if result.Attempt.Content == nil ||
		*result.Attempt.Content != content {
		t.Fatal("首次提交正文不正确")
	}
	if result.Attempt.Status != model.SubmissionAttemptStatusSubmitted ||
		result.Attempt.Version != 1 {
		t.Fatal("首次提交次数状态或版本不正确")
	}
	if !result.Attempt.SubmittedAt.Equal(fixture.submittedAt) {
		t.Fatal("提交时间不正确")
	}
	if result.Attempt.Score != nil ||
		result.Attempt.Feedback != nil ||
		result.Attempt.GradedBy != nil ||
		result.Attempt.GradedAt != nil ||
		result.Attempt.GradePublishedAt != nil {
		t.Fatal("新提交不应带有评分字段")
	}
	if result.Attachments == nil || len(result.Attachments) != 0 {
		t.Fatal("无附件提交应返回非 nil 空切片")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
}

func TestSubmissionRepository_CreateAttempt_ResubmitPreservesHistory(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_retry")
	repository := NewSubmissionRepository(pool)

	firstContent := "第一次答案"
	first, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &firstContent,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	secondContent := "第二次答案"
	second, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: first.Submission.Version,
			Content:                   &secondContent,
			SubmittedAt:               fixture.submittedAt.Add(time.Minute),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if second.Submission.ID != first.Submission.ID {
		t.Fatal("重新提交必须沿用同一个逻辑提交")
	}
	if second.Submission.LatestAttemptNumber != 2 ||
		second.Submission.Version != 2 ||
		second.Attempt.AttemptNumber != 2 {
		t.Fatal("重新提交没有正确推进提交编号和版本")
	}

	var storedFirstContent string
	err = pool.QueryRow(
		context.Background(),
		`
		SELECT content
		FROM assignment_submission_attempts
		WHERE submission_id = $1
			AND attempt_number = 1
		`,
		first.Submission.ID,
	).Scan(&storedFirstContent)
	if err != nil {
		t.Fatal(err)
	}
	if storedFirstContent != firstContent {
		t.Fatalf("旧提交正文被覆盖：%s", storedFirstContent)
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 2, 0)
}

func TestSubmissionRepository_CreateAttempt_WithAttachments(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_files")
	repository := NewSubmissionRepository(pool)

	result, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			SubmittedAt:               fixture.submittedAt,
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "答案.pdf",
					ObjectKey:        "submissions/test/answer-one",
					ContentType:      "application/pdf",
					SizeBytes:        1024,
					SHA256:           strings.Repeat("a", 64),
				},
				{
					OriginalFilename: "代码.zip",
					ObjectKey:        "submissions/test/answer-two",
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

	if result.Attempt.Content != nil {
		t.Fatal("纯附件提交的正文应为空")
	}
	if len(result.Attachments) != 2 {
		t.Fatalf("预期 2 个附件，实际为 %d", len(result.Attachments))
	}
	for i := range result.Attachments {
		if result.Attachments[i].ID == "" ||
			result.Attachments[i].AttemptID != result.Attempt.ID {
			t.Fatal("附件没有正确关联本次提交")
		}
	}
	if result.Attachments[0].OriginalFilename != "答案.pdf" ||
		result.Attachments[1].ObjectKey != "submissions/test/answer-two" {
		t.Fatal("附件元数据不正确")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 2)
}

func TestSubmissionRepository_CreateAttempt_AssignmentNotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	repository := NewSubmissionRepository(pool)

	result, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              "00000000-0000-0000-0000-000000000000",
			StudentID:                 "00000000-0000-0000-0000-000000000000",
			ExpectedSubmissionVersion: 0,
			SubmittedAt:               time.Now().UTC(),
		},
	)
	if !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("预期 ErrAssignmentNotFound，实际为 %v", err)
	}
	if result != nil {
		t.Fatal("作业不存在时不应返回结果")
	}
}

func TestSubmissionRepository_CreateAttempt_AssignmentNotPublished(
	t *testing.T,
) {
	statuses := []string{
		model.AssignmentStatusDraft,
		model.AssignmentStatusClosed,
	}

	for _, status := range statuses {
		status := status
		t.Run(status, func(t *testing.T) {
			pool := setupTestDB(t)
			fixture := setupSubmissionRepositoryFixture(
				t,
				pool,
				"sub_status_"+status,
			)
			setSubmissionAssignmentStatus(
				t,
				pool,
				fixture.assignmentID,
				status,
			)

			result, err := NewSubmissionRepository(pool).CreateAttempt(
				context.Background(),
				CreateSubmissionAttemptInput{
					AssignmentID:              fixture.assignmentID,
					StudentID:                 fixture.studentID,
					ExpectedSubmissionVersion: 0,
					SubmittedAt:               fixture.submittedAt,
				},
			)
			if !errors.Is(err, ErrAssignmentNotOpenForSubmission) {
				t.Fatalf(
					"预期 ErrAssignmentNotOpenForSubmission，实际为 %v",
					err,
				)
			}
			if result != nil {
				t.Fatal("作业未发布时不应返回结果")
			}
			requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
		})
	}
}

func TestSubmissionRepository_CreateAttempt_ArchivedCourse(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_archived")
	setTestCourseStatus(
		t,
		pool,
		fixture.courseID,
		model.CourseStatusArchived,
	)

	result, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if !errors.Is(err, ErrArchivedCourseSubmission) {
		t.Fatalf("预期 ErrArchivedCourseSubmission，实际为 %v", err)
	}
	if result != nil {
		t.Fatal("课程归档时不应返回结果")
	}
	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
}

func TestSubmissionRepository_CreateAttempt_DeadlinePassed(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_deadline")

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET due_at = $2
		WHERE id = $1
		`,
		fixture.assignmentID,
		fixture.submittedAt.Add(-time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if !errors.Is(err, ErrSubmissionDeadlinePassed) {
		t.Fatalf("预期 ErrSubmissionDeadlinePassed，实际为 %v", err)
	}
	if result != nil {
		t.Fatal("超过截止时间时不应返回结果")
	}
	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
}

func TestSubmissionRepository_CreateAttempt_ActiveEnrollmentRequired(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_enrollment")

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE course_enrollments
		SET status = $3
		WHERE course_id = $1
			AND student_id = $2
		`,
		fixture.courseID,
		fixture.studentID,
		model.EnrollmentStatusWithdrawn,
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if !errors.Is(err, ErrActiveEnrollmentRequired) {
		t.Fatalf("预期 ErrActiveEnrollmentRequired，实际为 %v", err)
	}
	if result != nil {
		t.Fatal("没有有效选课关系时不应返回结果")
	}
	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
}

func TestSubmissionRepository_CreateAttempt_VersionConflict(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_version")
	repository := NewSubmissionRepository(pool)

	result, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 1,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if !errors.Is(err, ErrSubmissionVersionConflict) || result != nil {
		t.Fatalf("不存在父记录时应返回版本冲突，实际为 %v", err)
	}

	content := "有效首次提交"
	first, err := repository.CreateAttempt(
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

	result, err = repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt.Add(time.Minute),
		},
	)
	if !errors.Is(err, ErrSubmissionVersionConflict) || result != nil {
		t.Fatalf("重复首次提交应返回版本冲突，实际为 %v", err)
	}

	result, err = repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: first.Submission.Version + 1,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt.Add(2 * time.Minute),
		},
	)
	if !errors.Is(err, ErrSubmissionVersionConflict) || result != nil {
		t.Fatalf("错误版本重新提交应返回冲突，实际为 %v", err)
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
}

func TestSubmissionRepository_CreateAttempt_RollsBackOnAttachmentError(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_rollback")
	content := "事务应整体回滚"

	result, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "无效.pdf",
					ObjectKey:        "submissions/test/invalid-size",
					ContentType:      "application/pdf",
					SizeBytes:        0,
					SHA256:           strings.Repeat("c", 64),
				},
			},
		},
	)
	if err == nil {
		t.Fatal("预期附件约束错误")
	}
	if result != nil {
		t.Fatal("事务失败时不应返回结果")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
}

func TestSubmissionRepository_GetStudentHistory(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_history")
	repository := NewSubmissionRepository(pool)

	firstContent := "第一次答案"
	first, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &firstContent,
			SubmittedAt:               fixture.submittedAt,
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "第一次.pdf",
					ObjectKey:        "submissions/history/first",
					ContentType:      "application/pdf",
					SizeBytes:        10,
					SHA256:           strings.Repeat("d", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	secondContent := "第二次答案"
	second, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: first.Submission.Version,
			Content:                   &secondContent,
			SubmittedAt:               fixture.submittedAt.Add(time.Minute),
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "第二次.pdf",
					ObjectKey:        "submissions/history/second-a",
					ContentType:      "application/pdf",
					SizeBytes:        20,
					SHA256:           strings.Repeat("e", 64),
				},
				{
					OriginalFilename: "代码.zip",
					ObjectKey:        "submissions/history/second-b",
					ContentType:      "application/zip",
					SizeBytes:        30,
					SHA256:           strings.Repeat("f", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	history, err := repository.GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		20,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if history.Submission.ID != first.Submission.ID ||
		history.Submission.Version != 2 ||
		history.Submission.LatestAttemptNumber != 2 ||
		history.Total != 2 {
		t.Fatal("逻辑提交历史信息不正确")
	}
	if len(history.Attempts) != 2 ||
		history.Attempts[0].Attempt.ID != second.Attempt.ID ||
		history.Attempts[1].Attempt.ID != first.Attempt.ID {
		t.Fatal("提交次数没有按编号倒序返回")
	}
	secondAttachmentKeys := make(map[string]bool)
	for _, attachment := range history.Attempts[0].Attachments {
		secondAttachmentKeys[attachment.ObjectKey] = true
	}
	if len(history.Attempts[0].Attachments) != 2 ||
		len(history.Attempts[1].Attachments) != 1 ||
		!secondAttachmentKeys["submissions/history/second-a"] ||
		!secondAttachmentKeys["submissions/history/second-b"] {
		t.Fatal("提交次数附件没有正确聚合")
	}

	page, err := repository.GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		1,
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Attempts) != 1 ||
		page.Attempts[0].Attempt.ID != first.Attempt.ID {
		t.Fatal("提交历史分页结果不正确")
	}

	beyond, err := repository.GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		1,
		10,
	)
	if err != nil || beyond.Total != 2 || len(beyond.Attempts) != 0 {
		t.Fatalf("超出总数的提交历史分页结果不正确：%v", err)
	}
}

func TestSubmissionRepository_GetStudentHistory_ReadsAfterWithdrawalAndArchive(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_history_read")
	repository := NewSubmissionRepository(pool)
	content := "归档前答案"

	_, err := repository.CreateAttempt(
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

	_, err = pool.Exec(
		context.Background(),
		`UPDATE course_enrollments SET status = $3 WHERE course_id = $1 AND student_id = $2`,
		fixture.courseID,
		fixture.studentID,
		model.EnrollmentStatusWithdrawn,
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(
		context.Background(),
		`UPDATE courses SET status = $2 WHERE id = $1`,
		fixture.courseID,
		model.CourseStatusArchived,
	)
	if err != nil {
		t.Fatal(err)
	}

	history, err := repository.GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		20,
		0,
	)
	if err != nil || len(history.Attempts) != 1 {
		t.Fatalf("退课和归档后仍应读取已有历史：%v", err)
	}
}

func TestSubmissionRepository_GetStudentHistory_NotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_history_missing")

	history, err := NewSubmissionRepository(pool).GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		20,
		0,
	)
	if !errors.Is(err, ErrSubmissionNotFound) || history != nil {
		t.Fatalf("无提交记录应返回 ErrSubmissionNotFound，实际为 %v", err)
	}
}

func TestSubmissionRepository_ListByAssignment(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_manage_list")
	repository := NewSubmissionRepository(pool)
	secondStudentID := addSubmissionRepositoryStudent(
		t,
		pool,
		fixture,
		"sub_manage_list_second",
	)

	firstContent := "第一位学生答案"
	first, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &firstContent,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	secondContent := "第二位学生答案"
	_, err = repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 secondStudentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &secondContent,
			SubmittedAt:               fixture.submittedAt.Add(time.Minute),
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "答案.pdf",
					ObjectKey:        "submissions/manage/list-second",
					ContentType:      "application/pdf",
					SizeBytes:        10,
					SHA256:           strings.Repeat("1", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	retryContent := "第一位学生的新答案"
	latest, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: first.Submission.Version,
			Content:                   &retryContent,
			SubmittedAt:               fixture.submittedAt.Add(2 * time.Minute),
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "新答案.pdf",
					ObjectKey:        "submissions/manage/list-first-new-a",
					ContentType:      "application/pdf",
					SizeBytes:        20,
					SHA256:           strings.Repeat("2", 64),
				},
				{
					OriginalFilename: "源码.zip",
					ObjectKey:        "submissions/manage/list-first-new-b",
					ContentType:      "application/zip",
					SizeBytes:        30,
					SHA256:           strings.Repeat("3", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	listPage, err := repository.ListByAssignment(
		context.Background(),
		fixture.assignmentID,
		20,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if listPage.Total != 2 || len(listPage.Items) != 2 ||
		listPage.Items[0].SubmissionID != latest.Submission.ID ||
		listPage.Items[0].LatestAttemptNumber != 2 ||
		listPage.Items[0].AttachmentCount != 2 ||
		listPage.Items[1].StudentID != secondStudentID ||
		listPage.Items[1].AttachmentCount != 1 {
		t.Fatalf("最新提交摘要、排序、总数或附件聚合不正确：%+v", listPage)
	}
	if listPage.Items[0].StudentUsername != "sub_manage_list_student" ||
		listPage.Items[1].StudentUsername != "sub_manage_list_second" {
		t.Fatal("提交列表没有联表返回学生用户名")
	}

	page, err := repository.ListByAssignment(
		context.Background(),
		fixture.assignmentID,
		1,
		1,
	)
	if err != nil || page.Total != 2 || len(page.Items) != 1 ||
		page.Items[0].StudentID != secondStudentID {
		t.Fatalf("提交列表分页结果不正确：%v", err)
	}

	beyond, err := repository.ListByAssignment(
		context.Background(),
		fixture.assignmentID,
		1,
		10,
	)
	if err != nil || beyond.Total != 2 || len(beyond.Items) != 0 {
		t.Fatalf("超出总数的提交列表分页结果不正确：%v", err)
	}
}

func TestSubmissionRepository_ListByAssignment_Empty(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_manage_empty")

	page, err := NewSubmissionRepository(pool).ListByAssignment(
		context.Background(),
		fixture.assignmentID,
		20,
		0,
	)
	if err != nil || page == nil || page.Items == nil ||
		len(page.Items) != 0 || page.Total != 0 {
		t.Fatalf("空提交列表应返回非 nil 空切片：%v", err)
	}
}

func TestSubmissionRepository_GetManagedHistoryAndAttemptDetail(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_manage_detail")
	repository := NewSubmissionRepository(pool)
	content := "需要评分的答案"

	created, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
			Attachments: []NewSubmissionAttachment{
				{
					OriginalFilename: "完整答案.pdf",
					ObjectKey:        "submissions/manage/detail",
					ContentType:      "application/pdf",
					SizeBytes:        100,
					SHA256:           strings.Repeat("4", 64),
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	gradedAt := fixture.submittedAt.Add(time.Minute)
	publishedAt := gradedAt.Add(time.Minute)
	_, err = pool.Exec(
		context.Background(),
		`
		UPDATE assignment_submission_attempts
		SET
			status = $2,
			score = 91.50,
			feedback = '完整评语',
			graded_by = $3,
			graded_at = $4,
			grade_published_at = $5,
			version = 2
		WHERE id = $1
		`,
		created.Attempt.ID,
		model.SubmissionAttemptStatusGraded,
		fixture.teacherID,
		gradedAt,
		publishedAt,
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

	history, err := repository.GetManagedHistory(
		context.Background(),
		created.Submission.ID,
		20,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if history.Access.CourseTeacherID != fixture.teacherID ||
		history.Access.CourseStatus != model.CourseStatusArchived ||
		len(history.Attempts) != 1 ||
		history.Attempts[0].Attempt.Score == nil ||
		*history.Attempts[0].Attempt.Score != "91.50" {
		t.Fatal("管理端历史没有返回完整授权上下文或评分字段")
	}

	detail, err := repository.GetManagedAttemptDetail(
		context.Background(),
		created.Attempt.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Attempt.Content == nil || *detail.Attempt.Content != content ||
		detail.Attempt.Feedback == nil || *detail.Attempt.Feedback != "完整评语" ||
		len(detail.Attachments) != 1 ||
		detail.Attachments[0].ObjectKey != "submissions/manage/detail" {
		t.Fatal("单次提交详情不完整")
	}
}

func TestSubmissionRepository_GetManagedQueries_NotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	repository := NewSubmissionRepository(pool)
	missingID := "00000000-0000-4000-8000-000000000000"

	history, err := repository.GetManagedHistory(
		context.Background(),
		missingID,
		20,
		0,
	)
	if !errors.Is(err, ErrSubmissionNotFound) || history != nil {
		t.Fatalf("逻辑提交不存在错误不正确：%v", err)
	}

	detail, err := repository.GetManagedAttemptDetail(
		context.Background(),
		missingID,
	)
	if !errors.Is(err, ErrSubmissionAttemptNotFound) || detail != nil {
		t.Fatalf("提交次数不存在错误不正确：%v", err)
	}
}

func TestSubmissionRepository_GradeAttempt_AndRegrade(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_grade")
	repository := NewSubmissionRepository(pool)
	content := "待评分答案"
	created, err := repository.CreateAttempt(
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

	zeroScore := "0"
	feedback := "第一次评分"
	gradedAt := fixture.submittedAt.Add(time.Minute)
	graded, err := repository.GradeAttempt(
		context.Background(),
		GradeSubmissionAttemptInput{
			AttemptID:       created.Attempt.ID,
			ExpectedVersion: 1,
			Score:           &zeroScore,
			Feedback:        &feedback,
			GradedBy:        fixture.teacherID,
			GradedAt:        gradedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if graded.Status != model.SubmissionAttemptStatusGraded ||
		graded.Score == nil || *graded.Score != "0.00" ||
		graded.Feedback == nil || *graded.Feedback != feedback ||
		graded.GradedBy == nil || *graded.GradedBy != fixture.teacherID ||
		graded.Version != 2 || graded.GradePublishedAt != nil {
		t.Fatal("首次评分字段不正确")
	}

	publishedAt := gradedAt.Add(time.Minute)
	_, err = pool.Exec(
		context.Background(),
		"UPDATE assignment_submission_attempts SET grade_published_at = $2 WHERE id = $1",
		created.Attempt.ID,
		publishedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	newScore := "88.5"
	newFeedback := "重新评分"
	regraded, err := repository.GradeAttempt(
		context.Background(),
		GradeSubmissionAttemptInput{
			AttemptID:       created.Attempt.ID,
			ExpectedVersion: 2,
			Score:           &newScore,
			Feedback:        &newFeedback,
			GradedBy:        fixture.teacherID,
			GradedAt:        gradedAt.Add(2 * time.Minute),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if regraded.Score == nil || *regraded.Score != "88.50" ||
		regraded.Version != 3 || regraded.GradePublishedAt != nil {
		t.Fatal("重新评分没有增加版本或撤销成绩发布")
	}
}

func TestSubmissionRepository_GradeAttempt_RejectsChangedConditions(
	t *testing.T,
) {
	t.Run("版本冲突", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(t, pool, "sub_grade_version")
		repository := NewSubmissionRepository(pool)
		content := "答案"
		created, err := repository.CreateAttempt(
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

		score := "80"
		graded, err := repository.GradeAttempt(
			context.Background(),
			GradeSubmissionAttemptInput{
				AttemptID:       created.Attempt.ID,
				ExpectedVersion: 2,
				Score:           &score,
				GradedBy:        fixture.teacherID,
				GradedAt:        fixture.submittedAt.Add(time.Minute),
			},
		)
		if !errors.Is(err, ErrSubmissionGradeConflict) || graded != nil {
			t.Fatalf("评分版本冲突结果不正确：%v", err)
		}
	})

	t.Run("旧提交次数", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(t, pool, "sub_grade_old")
		repository := NewSubmissionRepository(pool)
		firstContent := "旧答案"
		first, err := repository.CreateAttempt(
			context.Background(),
			CreateSubmissionAttemptInput{
				AssignmentID:              fixture.assignmentID,
				StudentID:                 fixture.studentID,
				ExpectedSubmissionVersion: 0,
				Content:                   &firstContent,
				SubmittedAt:               fixture.submittedAt,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		secondContent := "新答案"
		_, err = repository.CreateAttempt(
			context.Background(),
			CreateSubmissionAttemptInput{
				AssignmentID:              fixture.assignmentID,
				StudentID:                 fixture.studentID,
				ExpectedSubmissionVersion: 1,
				Content:                   &secondContent,
				SubmittedAt:               fixture.submittedAt.Add(time.Minute),
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		score := "80"
		graded, err := repository.GradeAttempt(
			context.Background(),
			GradeSubmissionAttemptInput{
				AttemptID:       first.Attempt.ID,
				ExpectedVersion: 1,
				Score:           &score,
				GradedBy:        fixture.teacherID,
				GradedAt:        fixture.submittedAt.Add(2 * time.Minute),
			},
		)
		if !errors.Is(err, ErrSubmissionGradeConflict) || graded != nil {
			t.Fatalf("旧提交次数不应被评分：%v", err)
		}
	})

	for _, status := range []string{
		model.AssignmentStatusDraft,
		model.CourseStatusArchived,
	} {
		status := status
		t.Run(status, func(t *testing.T) {
			pool := setupTestDB(t)
			fixture := setupSubmissionRepositoryFixture(t, pool, "sub_grade_state_"+status)
			repository := NewSubmissionRepository(pool)
			content := "答案"
			created, err := repository.CreateAttempt(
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

			if status == model.CourseStatusArchived {
				_, err = pool.Exec(
					context.Background(),
					"UPDATE courses SET status = $2 WHERE id = $1",
					fixture.courseID,
					status,
				)
			} else {
				_, err = pool.Exec(
					context.Background(),
					"UPDATE assignments SET status = $2 WHERE id = $1",
					fixture.assignmentID,
					status,
				)
			}
			if err != nil {
				t.Fatal(err)
			}

			score := "80"
			graded, err := repository.GradeAttempt(
				context.Background(),
				GradeSubmissionAttemptInput{
					AttemptID:       created.Attempt.ID,
					ExpectedVersion: 1,
					Score:           &score,
					GradedBy:        fixture.teacherID,
					GradedAt:        fixture.submittedAt.Add(time.Minute),
				},
			)
			if !errors.Is(err, ErrSubmissionGradeConflict) || graded != nil {
				t.Fatalf("状态变化后评分应冲突：%v", err)
			}
		})
	}
}

func TestSubmissionRepository_GradeAttempt_Concurrent(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_grade_concurrent")
	repository := NewSubmissionRepository(pool)
	content := "并发评分答案"
	created, err := repository.CreateAttempt(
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

	start := make(chan struct{})
	results := make(chan error, 2)
	for index := 0; index < 2; index++ {
		index := index
		go func() {
			<-start
			score := "80"
			if index == 1 {
				score = "90"
			}
			_, err := repository.GradeAttempt(
				context.Background(),
				GradeSubmissionAttemptInput{
					AttemptID:       created.Attempt.ID,
					ExpectedVersion: 1,
					Score:           &score,
					GradedBy:        fixture.teacherID,
					GradedAt:        fixture.submittedAt.Add(time.Minute),
				},
			)
			results <- err
		}()
	}
	close(start)

	successes := 0
	conflicts := 0
	for index := 0; index < 2; index++ {
		err := <-results
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrSubmissionGradeConflict):
			conflicts++
		default:
			t.Fatalf("并发评分出现意外错误：%v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("预期一次成功一次冲突，实际为 %d 和 %d", successes, conflicts)
	}

	var version int
	err = pool.QueryRow(
		context.Background(),
		"SELECT version FROM assignment_submission_attempts WHERE id = $1",
		created.Attempt.ID,
	).Scan(&version)
	if err != nil || version != 2 {
		t.Fatalf("并发评分后版本应为 2：%v", err)
	}
}

func TestSubmissionRepository_PublishGrades(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_publish")
	repository := NewSubmissionRepository(pool)
	secondStudentID := addSubmissionRepositoryStudent(t, pool, fixture, "sub_publish_second")
	thirdStudentID := addSubmissionRepositoryStudent(t, pool, fixture, "sub_publish_third")

	createAndGrade := func(studentID string, key string) *CreatedSubmissionAttempt {
		content := "答案 " + key
		created, err := repository.CreateAttempt(
			context.Background(),
			CreateSubmissionAttemptInput{
				AssignmentID:              fixture.assignmentID,
				StudentID:                 studentID,
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				SubmittedAt:               fixture.submittedAt,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		feedback := "已评分"
		_, err = repository.GradeAttempt(
			context.Background(),
			GradeSubmissionAttemptInput{
				AttemptID:       created.Attempt.ID,
				ExpectedVersion: 1,
				Feedback:        &feedback,
				GradedBy:        fixture.teacherID,
				GradedAt:        fixture.submittedAt.Add(time.Minute),
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}

	first := createAndGrade(fixture.studentID, "first")
	second := createAndGrade(secondStudentID, "second")
	third := createAndGrade(thirdStudentID, "third")

	alreadyPublishedAt := fixture.submittedAt.Add(2 * time.Minute)
	_, err := pool.Exec(
		context.Background(),
		"UPDATE assignment_submission_attempts SET grade_published_at = $2 WHERE id = $1",
		third.Attempt.ID,
		alreadyPublishedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	newContent := "第一位学生重新提交"
	_, err = repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 1,
			Content:                   &newContent,
			SubmittedAt:               fixture.submittedAt.Add(3 * time.Minute),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	publishedAt := fixture.submittedAt.Add(4 * time.Minute)
	count, err := repository.PublishGrades(
		context.Background(),
		fixture.assignmentID,
		publishedAt,
	)
	if err != nil || count != 1 {
		t.Fatalf("预期只发布第二位学生的当前成绩，实际数量 %d：%v", count, err)
	}

	count, err = repository.PublishGrades(
		context.Background(),
		fixture.assignmentID,
		publishedAt.Add(time.Minute),
	)
	if err != nil || count != 0 {
		t.Fatalf("重复发布应幂等返回 0，实际数量 %d：%v", count, err)
	}

	var secondPublishedAt *time.Time
	var secondVersion int
	err = pool.QueryRow(
		context.Background(),
		"SELECT grade_published_at, version FROM assignment_submission_attempts WHERE id = $1",
		second.Attempt.ID,
	).Scan(&secondPublishedAt, &secondVersion)
	if err != nil || secondPublishedAt == nil ||
		!secondPublishedAt.Equal(publishedAt) || secondVersion != 3 {
		t.Fatalf("符合条件的当前成绩没有正确发布：%v", err)
	}

	var oldFirstPublishedAt *time.Time
	err = pool.QueryRow(
		context.Background(),
		"SELECT grade_published_at FROM assignment_submission_attempts WHERE id = $1",
		first.Attempt.ID,
	).Scan(&oldFirstPublishedAt)
	if err != nil || oldFirstPublishedAt != nil {
		t.Fatal("学生重新提交后，旧评分不能作为当前成绩发布")
	}

	history, err := repository.GetStudentHistory(
		context.Background(),
		fixture.assignmentID,
		secondStudentID,
		20,
		0,
	)
	if err != nil || history.Attempts[0].Attempt.GradePublishedAt == nil {
		t.Fatalf("发布后学生历史数据应包含发布时间：%v", err)
	}
}

func TestSubmissionRepository_PublishGrades_Concurrent(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_publish_concurrent")
	repository := NewSubmissionRepository(pool)
	content := "并发发布答案"
	created, err := repository.CreateAttempt(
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
	feedback := "已评分"
	_, err = repository.GradeAttempt(
		context.Background(),
		GradeSubmissionAttemptInput{
			AttemptID:       created.Attempt.ID,
			ExpectedVersion: 1,
			Feedback:        &feedback,
			GradedBy:        fixture.teacherID,
			GradedAt:        fixture.submittedAt.Add(time.Minute),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	counts := make(chan int64, 2)
	errorsChannel := make(chan error, 2)
	for index := 0; index < 2; index++ {
		go func() {
			<-start
			count, err := repository.PublishGrades(
				context.Background(),
				fixture.assignmentID,
				fixture.submittedAt.Add(2*time.Minute),
			)
			counts <- count
			errorsChannel <- err
		}()
	}
	close(start)

	total := int64(0)
	for index := 0; index < 2; index++ {
		if err := <-errorsChannel; err != nil {
			t.Fatal(err)
		}
		total += <-counts
	}
	if total != 1 {
		t.Fatalf("并发发布总计数应为 1，实际为 %d", total)
	}

	var version int
	err = pool.QueryRow(
		context.Background(),
		"SELECT version FROM assignment_submission_attempts WHERE id = $1",
		created.Attempt.ID,
	).Scan(&version)
	if err != nil || version != 3 {
		t.Fatalf("并发发布不应重复增加版本：%v", err)
	}
}

func TestSubmissionRepository_PublishGrades_StateConflict(
	t *testing.T,
) {
	for _, status := range []string{
		model.AssignmentStatusDraft,
		model.CourseStatusArchived,
	} {
		status := status
		t.Run(status, func(t *testing.T) {
			pool := setupTestDB(t)
			fixtureName := "sp_state_draft"
			if status == model.CourseStatusArchived {
				fixtureName = "sp_state_arch"
			}
			fixture := setupSubmissionRepositoryFixture(t, pool, fixtureName)
			var err error
			if status == model.CourseStatusArchived {
				_, err = pool.Exec(context.Background(), "UPDATE courses SET status = $2 WHERE id = $1", fixture.courseID, status)
			} else {
				_, err = pool.Exec(context.Background(), "UPDATE assignments SET status = $2 WHERE id = $1", fixture.assignmentID, status)
			}
			if err != nil {
				t.Fatal(err)
			}

			count, err := NewSubmissionRepository(pool).PublishGrades(
				context.Background(),
				fixture.assignmentID,
				time.Now().UTC(),
			)
			if !errors.Is(err, ErrGradePublicationConflict) || count != 0 {
				t.Fatalf("状态不允许时应返回发布冲突：%v", err)
			}
		})
	}
}

func addSubmissionRepositoryStudent(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture submissionRepositoryFixture,
	username string,
) string {
	t.Helper()

	var studentID string
	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		username,
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&studentID)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pool.Exec(
		context.Background(),
		`
		INSERT INTO course_enrollments (course_id, student_id)
		VALUES ($1, $2)
		`,
		fixture.courseID,
		studentID,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(
			ctx,
			`
			DELETE FROM submission_attachments
			WHERE attempt_id IN (
				SELECT attempt.id
				FROM assignment_submission_attempts AS attempt
				INNER JOIN assignment_submissions AS submission
					ON submission.id = attempt.submission_id
				WHERE submission.assignment_id = $1
					AND submission.student_id = $2
			)
			`,
			fixture.assignmentID,
			studentID,
		)
		_, _ = pool.Exec(
			ctx,
			`
			DELETE FROM assignment_submission_requests
			WHERE attempt_id IN (
				SELECT attempt.id
				FROM assignment_submission_attempts AS attempt
				INNER JOIN assignment_submissions AS submission
					ON submission.id = attempt.submission_id
				WHERE submission.assignment_id = $1
					AND submission.student_id = $2
			)
			`,
			fixture.assignmentID,
			studentID,
		)
		_, _ = pool.Exec(
			ctx,
			`
			DELETE FROM assignment_submission_attempts
			WHERE submission_id IN (
				SELECT id FROM assignment_submissions
				WHERE assignment_id = $1 AND student_id = $2
			)
			`,
			fixture.assignmentID,
			studentID,
		)
		_, _ = pool.Exec(
			ctx,
			"DELETE FROM assignment_submissions WHERE assignment_id = $1 AND student_id = $2",
			fixture.assignmentID,
			studentID,
		)
		_, _ = pool.Exec(
			ctx,
			"DELETE FROM course_enrollments WHERE course_id = $1 AND student_id = $2",
			fixture.courseID,
			studentID,
		)
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", studentID)
	})

	return studentID
}

type submissionRepositoryFixture struct {
	teacherID string

	studentID string

	courseID string

	assignmentID string

	submittedAt time.Time
}

func setupSubmissionRepositoryFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
) submissionRepositoryFixture {
	t.Helper()

	ctx := context.Background()
	var fixture submissionRepositoryFixture

	err := pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		name+"_teacher",
		"fake_hash",
		model.UserRoleTeacher,
	).Scan(&fixture.teacherID)
	if err != nil {
		t.Fatal(err)
	}

	err = pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		name+"_student",
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&fixture.studentID)
	if err != nil {
		cleanupSubmissionRepositoryFixture(t, pool, fixture)
		t.Fatal(err)
	}

	err = pool.QueryRow(
		ctx,
		`
		INSERT INTO courses (teacher_id, title, status)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		fixture.teacherID,
		"提交仓储测试课程",
		model.CourseStatusPublished,
	).Scan(&fixture.courseID)
	if err != nil {
		cleanupSubmissionRepositoryFixture(t, pool, fixture)
		t.Fatal(err)
	}

	fixture.submittedAt = time.Now().
		UTC().
		Truncate(time.Microsecond)
	dueAt := fixture.submittedAt.Add(2 * time.Hour)

	err = pool.QueryRow(
		ctx,
		`
		INSERT INTO assignments (
			course_id,
			creator_id,
			title,
			status,
			due_at
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text
		`,
		fixture.courseID,
		fixture.teacherID,
		"提交仓储测试作业",
		model.AssignmentStatusPublished,
		dueAt,
	).Scan(&fixture.assignmentID)
	if err != nil {
		cleanupSubmissionRepositoryFixture(t, pool, fixture)
		t.Fatal(err)
	}

	_, err = pool.Exec(
		ctx,
		`
		INSERT INTO course_enrollments (
			course_id,
			student_id
		)
		VALUES ($1, $2)
		`,
		fixture.courseID,
		fixture.studentID,
	)
	if err != nil {
		cleanupSubmissionRepositoryFixture(t, pool, fixture)
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupSubmissionRepositoryFixture(t, pool, fixture)
	})

	return fixture
}

func cleanupSubmissionRepositoryFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture submissionRepositoryFixture,
) {
	t.Helper()

	queries := []struct {
		query string
		args  []any
	}{
		{
			query: `
				DELETE FROM submission_attachments
				WHERE attempt_id IN (
					SELECT attempt.id
					FROM assignment_submission_attempts AS attempt
					INNER JOIN assignment_submissions AS submission
						ON submission.id = attempt.submission_id
					WHERE submission.assignment_id = $1
				)
			`,
			args: []any{fixture.assignmentID},
		},
		{
			query: `
				DELETE FROM assignment_submission_requests
				WHERE attempt_id IN (
					SELECT attempt.id
					FROM assignment_submission_attempts AS attempt
					INNER JOIN assignment_submissions AS submission
						ON submission.id = attempt.submission_id
					WHERE submission.assignment_id = $1
				)
			`,
			args: []any{fixture.assignmentID},
		},
		{
			query: `
				DELETE FROM assignment_submission_attempts
				WHERE submission_id IN (
					SELECT id
					FROM assignment_submissions
					WHERE assignment_id = $1
				)
			`,
			args: []any{fixture.assignmentID},
		},
		{
			query: "DELETE FROM assignment_submissions WHERE assignment_id = $1",
			args:  []any{fixture.assignmentID},
		},
		{
			query: "DELETE FROM assignments WHERE id = $1",
			args:  []any{fixture.assignmentID},
		},
		{
			query: "DELETE FROM course_enrollments WHERE course_id = $1",
			args:  []any{fixture.courseID},
		},
		{
			query: "DELETE FROM courses WHERE id = $1",
			args:  []any{fixture.courseID},
		},
		{
			query: "DELETE FROM users WHERE id = $1",
			args:  []any{fixture.studentID},
		},
		{
			query: "DELETE FROM users WHERE id = $1",
			args:  []any{fixture.teacherID},
		},
	}

	for _, item := range queries {
		if len(item.args) == 0 || item.args[0] == "" {
			continue
		}

		_, err := pool.Exec(
			context.Background(),
			item.query,
			item.args...,
		)
		if err != nil {
			t.Errorf("清理提交仓储测试数据失败：%v", err)
		}
	}
}

func setSubmissionAssignmentStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	status string,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		"UPDATE assignments SET status = $2 WHERE id = $1",
		assignmentID,
		status,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func requireSubmissionCounts(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	wantSubmissions int,
	wantAttempts int,
	wantAttachments int,
) {
	t.Helper()

	ctx := context.Background()
	var submissions int
	var attempts int
	var attachments int

	err := pool.QueryRow(
		ctx,
		"SELECT COUNT(*) FROM assignment_submissions WHERE assignment_id = $1",
		assignmentID,
	).Scan(&submissions)
	if err != nil {
		t.Fatal(err)
	}

	err = pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM assignment_submission_attempts AS attempt
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		WHERE submission.assignment_id = $1
		`,
		assignmentID,
	).Scan(&attempts)
	if err != nil {
		t.Fatal(err)
	}

	err = pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM submission_attachments AS attachment
		INNER JOIN assignment_submission_attempts AS attempt
			ON attempt.id = attachment.attempt_id
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		WHERE submission.assignment_id = $1
		`,
		assignmentID,
	).Scan(&attachments)
	if err != nil {
		t.Fatal(err)
	}

	if submissions != wantSubmissions ||
		attempts != wantAttempts ||
		attachments != wantAttachments {
		t.Fatalf(
			"记录数量不正确：submission=%d attempt=%d attachment=%d",
			submissions,
			attempts,
			attachments,
		)
	}
}

func TestSubmissionRepository_CreateAttempt_ConcurrentFirstSubmission(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(
		t,
		pool,
		"sub_con_first",
	)
	repository := NewSubmissionRepository(pool)

	type concurrentResult struct {
		created *CreatedSubmissionAttempt

		err error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, 2)
	contents := []string{
		"设备一的首次答案",
		"设备二的首次答案",
	}

	for i := range contents {
		content := contents[i]

		go func() {
			<-start

			created, err := repository.CreateAttempt(
				context.Background(),
				CreateSubmissionAttemptInput{
					AssignmentID:              fixture.assignmentID,
					StudentID:                 fixture.studentID,
					ExpectedSubmissionVersion: 0,
					Content:                   &content,
					SubmittedAt:               fixture.submittedAt,
				},
			)

			results <- concurrentResult{
				created: created,
				err:     err,
			}
		}()
	}

	close(start)

	successCount := 0
	conflictCount := 0

	for range 2 {
		result := <-results

		switch {
		case result.err == nil:
			successCount++
			if result.created == nil {
				t.Fatal("并发首次提交成功时结果不能为空")
			}
			if result.created.Submission.Version != 1 ||
				result.created.Submission.LatestAttemptNumber != 1 ||
				result.created.Attempt.AttemptNumber != 1 {
				t.Fatal("并发首次提交成功结果的版本或编号不正确")
			}

		case errors.Is(result.err, ErrSubmissionVersionConflict):
			conflictCount++
			if result.created != nil {
				t.Fatal("版本冲突不应返回创建结果")
			}

		default:
			t.Fatalf("并发首次提交返回意外错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一次成功和一次冲突，实际成功 %d 次、冲突 %d 次",
			successCount,
			conflictCount,
		)
	}

	requireSubmissionParentState(
		t,
		pool,
		fixture.assignmentID,
		1,
		1,
	)
	requireSubmissionAttemptRange(
		t,
		pool,
		fixture.assignmentID,
		1,
		1,
		1,
	)
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
}

func TestSubmissionRepository_CreateAttempt_ConcurrentResubmission(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(
		t,
		pool,
		"sub_con_retry",
	)
	repository := NewSubmissionRepository(pool)
	firstContent := "首次提交"

	first, err := repository.CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: 0,
			Content:                   &firstContent,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	type concurrentResult struct {
		created *CreatedSubmissionAttempt

		err error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, 2)
	contents := []string{
		"设备一的重新提交",
		"设备二的重新提交",
	}

	for i := range contents {
		content := contents[i]

		go func() {
			<-start

			created, err := repository.CreateAttempt(
				context.Background(),
				CreateSubmissionAttemptInput{
					AssignmentID:              fixture.assignmentID,
					StudentID:                 fixture.studentID,
					ExpectedSubmissionVersion: first.Submission.Version,
					Content:                   &content,
					SubmittedAt:               fixture.submittedAt.Add(time.Minute),
				},
			)

			results <- concurrentResult{
				created: created,
				err:     err,
			}
		}()
	}

	close(start)

	successCount := 0
	conflictCount := 0

	for range 2 {
		result := <-results

		switch {
		case result.err == nil:
			successCount++
			if result.created == nil {
				t.Fatal("并发重新提交成功时结果不能为空")
			}
			if result.created.Submission.Version != 2 ||
				result.created.Submission.LatestAttemptNumber != 2 ||
				result.created.Attempt.AttemptNumber != 2 {
				t.Fatal("并发重新提交成功结果的版本或编号不正确")
			}

		case errors.Is(result.err, ErrSubmissionVersionConflict):
			conflictCount++
			if result.created != nil {
				t.Fatal("版本冲突不应返回创建结果")
			}

		default:
			t.Fatalf("并发重新提交返回意外错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一次成功和一次冲突，实际成功 %d 次、冲突 %d 次",
			successCount,
			conflictCount,
		)
	}

	requireSubmissionParentState(
		t,
		pool,
		fixture.assignmentID,
		2,
		2,
	)
	requireSubmissionAttemptRange(
		t,
		pool,
		fixture.assignmentID,
		2,
		1,
		2,
	)
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 2, 0)
}

func requireSubmissionParentState(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	wantLatestAttemptNumber int,
	wantVersion int,
) {
	t.Helper()

	var latestAttemptNumber int
	var version int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT latest_attempt_number, version
		FROM assignment_submissions
		WHERE assignment_id = $1
		`,
		assignmentID,
	).Scan(
		&latestAttemptNumber,
		&version,
	)
	if err != nil {
		t.Fatal(err)
	}

	if latestAttemptNumber != wantLatestAttemptNumber ||
		version != wantVersion {
		t.Fatalf(
			"逻辑提交最终状态不正确：latest_attempt_number=%d version=%d",
			latestAttemptNumber,
			version,
		)
	}
}

func requireSubmissionAttemptRange(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	wantCount int,
	wantMin int,
	wantMax int,
) {
	t.Helper()

	var count int
	var minAttemptNumber int
	var maxAttemptNumber int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			COUNT(*),
			MIN(attempt.attempt_number),
			MAX(attempt.attempt_number)
		FROM assignment_submission_attempts AS attempt
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		WHERE submission.assignment_id = $1
		`,
		assignmentID,
	).Scan(
		&count,
		&minAttemptNumber,
		&maxAttemptNumber,
	)
	if err != nil {
		t.Fatal(err)
	}

	if count != wantCount ||
		minAttemptNumber != wantMin ||
		maxAttemptNumber != wantMax {
		t.Fatalf(
			"提交次数集合不正确：count=%d min=%d max=%d",
			count,
			minAttemptNumber,
			maxAttemptNumber,
		)
	}
}

// submissionIdempotencyInput 组装一次幂等提交输入。
// 除请求编号和指纹外的字段与普通创建入口一致，方便用例只关心幂等语义。
func submissionIdempotencyInput(
	fixture submissionRepositoryFixture,
	requestID string,
	fingerprint []byte,
	expectedVersion int,
	content string,
	attachments []NewSubmissionAttachment,
) CreateIdempotentSubmissionAttemptInput {
	return CreateIdempotentSubmissionAttemptInput{
		CreateSubmissionAttemptInput: CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: expectedVersion,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
			Attachments:               attachments,
		},
		RequestID:          requestID,
		RequestFingerprint: fingerprint,
	}
}

// requireSubmissionRequestCount 校验指定作业下的幂等记录总数。
func requireSubmissionRequestCount(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	want int,
) {
	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM assignment_submission_requests AS request
		INNER JOIN assignment_submission_attempts AS attempt
			ON attempt.id = request.attempt_id
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		WHERE submission.assignment_id = $1
		`,
		assignmentID,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if count != want {
		t.Fatalf("幂等记录数量不正确：预期 %d，实际 %d", want, count)
	}
}

// requireSubmissionRequestRow 校验幂等记录保存的指纹和提交尝试关联。
func requireSubmissionRequestRow(
	t *testing.T,
	pool *pgxpool.Pool,
	requestID string,
	wantFingerprint []byte,
	wantAttemptID string,
) {
	t.Helper()

	var fingerprint []byte
	var attemptID string

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT request_fingerprint, attempt_id::text
		FROM assignment_submission_requests
		WHERE request_id = $1
		`,
		requestID,
	).Scan(
		&fingerprint,
		&attemptID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(fingerprint, wantFingerprint) {
		t.Fatal("幂等记录保存的请求指纹与预期不一致")
	}
	if attemptID != wantAttemptID {
		t.Fatal("幂等记录关联的提交尝试不正确")
	}
}

// requireStudentSubmissionCounts 校验指定学生在指定作业下的提交与提交次数数量。
func requireStudentSubmissionCounts(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	studentID string,
	wantSubmissions int,
	wantAttempts int,
) {
	t.Helper()

	ctx := context.Background()
	var submissions int
	var attempts int

	err := pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM assignment_submissions
		WHERE assignment_id = $1 AND student_id = $2
		`,
		assignmentID,
		studentID,
	).Scan(&submissions)
	if err != nil {
		t.Fatal(err)
	}

	err = pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM assignment_submission_attempts AS attempt
		INNER JOIN assignment_submissions AS submission
			ON submission.id = attempt.submission_id
		WHERE submission.assignment_id = $1
			AND submission.student_id = $2
		`,
		assignmentID,
		studentID,
	).Scan(&attempts)
	if err != nil {
		t.Fatal(err)
	}

	if submissions != wantSubmissions || attempts != wantAttempts {
		t.Fatalf(
			"学生提交数量不正确：submission=%d attempt=%d",
			submissions,
			attempts,
		)
	}
}

// requireErrorHasNoIdentifiers 校验错误文本没有带出任何标识符。
// 只报告第几个标识符命中，不回显标识符本身。
func requireErrorHasNoIdentifiers(
	t *testing.T,
	err error,
	identifiers ...string,
) {
	t.Helper()

	if err == nil {
		t.Fatal("预期错误，实际调用成功")
	}

	message := err.Error()

	for index, identifier := range identifiers {
		if identifier == "" {
			continue
		}

		if strings.Contains(message, identifier) {
			t.Fatalf(
				"错误文本带出了第 %d 个标识符：%s",
				index+1,
				message,
			)
		}
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_First(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_first")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x11)

	result, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"幂等首次提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if result.Replayed {
		t.Fatal("首次提交不应标记为重放")
	}
	if result.Request.RequestID != submissionIdempotencyRequestA {
		t.Fatal("返回的请求编号不正确")
	}
	if !bytes.Equal(result.Request.RequestFingerprint, fingerprint) {
		t.Fatal("返回的请求指纹不正确")
	}
	if result.Request.AttemptID != result.Attempt.ID {
		t.Fatal("幂等记录没有指向本次提交尝试")
	}
	if result.Request.CreatedAt.IsZero() {
		t.Fatal("幂等记录缺少创建时间")
	}
	if result.Submission.Version != 1 ||
		result.Submission.LatestAttemptNumber != 1 {
		t.Fatal("首次幂等提交的父记录状态不正确")
	}
	if result.Attempt.AttemptNumber != 1 {
		t.Fatal("首次幂等提交的次数编号不正确")
	}

	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestA,
		fingerprint,
		result.Attempt.ID,
	)
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
}

func TestSubmissionRepository_CreateAttemptIdempotent_PersistsRows(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_persist")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x12)

	result, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"幂等落库校验",
			[]NewSubmissionAttachment{
				{
					OriginalFilename: "答案.pdf",
					ObjectKey:        "submissions/test/idempotent-persist",
					ContentType:      "application/pdf",
					SizeBytes:        2048,
					SHA256:           strings.Repeat("a", 64),
				},
			},
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	requireStudentSubmissionCounts(
		t,
		pool,
		fixture.assignmentID,
		fixture.studentID,
		1,
		1,
	)
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestA,
		fingerprint,
		result.Attempt.ID,
	)
	if len(result.Attachments) != 1 {
		t.Fatalf("预期返回 1 个附件，实际 %d 个", len(result.Attachments))
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_ReplayReturnsOriginal(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_replay")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x13)
	input := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"重放前的提交",
		nil,
	)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed {
		t.Fatal("第一次调用不应是重放")
	}

	replayed, err := repository.CreateAttemptIdempotent(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !replayed.Replayed {
		t.Fatal("同编号同指纹再次调用必须标记为重放")
	}
	if replayed.Attempt.ID != first.Attempt.ID {
		t.Fatal("重放必须返回原来的提交尝试")
	}
	if replayed.Attempt.AttemptNumber != first.Attempt.AttemptNumber {
		t.Fatal("重放返回的次数编号发生变化")
	}
	if replayed.Submission.Version != first.Submission.Version ||
		replayed.Submission.LatestAttemptNumber !=
			first.Submission.LatestAttemptNumber {
		t.Fatal("重放返回的父记录状态发生变化")
	}
	if replayed.Request.AttemptID != first.Attempt.ID {
		t.Fatal("重放返回的幂等记录关联不正确")
	}
	if replayed.Request.RequestID != submissionIdempotencyRequestA {
		t.Fatal("重放返回的请求编号不正确")
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_ReplayAddsNothing(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_replay_rows")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x14)
	input := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"重放不新增行",
		nil,
	)

	if _, err := repository.CreateAttemptIdempotent(
		context.Background(),
		input,
	); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := repository.CreateAttemptIdempotent(
			context.Background(),
			input,
		); err != nil {
			t.Fatal(err)
		}
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 1, 1, 1)
}

func TestSubmissionRepository_CreateAttemptIdempotent_DifferentFingerprintConflicts(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_fp_conflict")
	repository := NewSubmissionRepository(pool)

	if _, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x15),
			0,
			"指纹一",
			nil,
		),
	); err != nil {
		t.Fatal(err)
	}

	conflict, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x16),
			0,
			"指纹二",
			nil,
		),
	)
	if !errors.Is(err, ErrSubmissionRequestConflict) {
		t.Fatalf("同编号不同指纹必须冲突，实际为：%v", err)
	}
	if conflict != nil {
		t.Fatal("冲突时不应返回结果")
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_ConflictAddsNothing(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_conflict_rows")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x17)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"冲突前提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestA,
				submissionIdempotencyFingerprint(0x18),
				1,
				"冲突提交",
				nil,
			),
		)
		if !errors.Is(err, ErrSubmissionRequestConflict) {
			t.Fatalf("预期请求编号冲突，实际为：%v", err)
		}
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestA,
		fingerprint,
		first.Attempt.ID,
	)
}

func TestSubmissionRepository_CreateAttemptIdempotent_NewRequestIDAllowed(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_new_request")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x19)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"第一次提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestB,
			fingerprint,
			first.Submission.Version,
			"相同内容再次提交",
			nil,
		),
	)
	if err != nil {
		t.Fatalf("相同指纹配新请求编号必须允许：%v", err)
	}

	if second.Replayed {
		t.Fatal("新请求编号不应是重放")
	}
	if second.Attempt.ID == first.Attempt.ID {
		t.Fatal("新请求编号必须创建新的提交尝试")
	}
	if second.Submission.Version != 2 ||
		second.Submission.LatestAttemptNumber != 2 ||
		second.Attempt.AttemptNumber != 2 {
		t.Fatal("第二次提交的父记录状态或次数编号不正确")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 2, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 2)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestB,
		fingerprint,
		second.Attempt.ID,
	)
}

func TestSubmissionRepository_CreateAttemptIdempotent_PostDeadlineReplay(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_deadline")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x1b)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"截止前提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pool.Exec(
		context.Background(),
		"UPDATE assignments SET due_at = $2 WHERE id = $1",
		fixture.assignmentID,
		fixture.submittedAt.Add(-time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}

	replayInput := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		first.Submission.Version,
		"截止后重放",
		nil,
	)
	replayInput.SubmittedAt = fixture.submittedAt.Add(2 * time.Hour)

	replayed, err := repository.CreateAttemptIdempotent(
		context.Background(),
		replayInput,
	)
	if err != nil {
		t.Fatalf("截止后重放必须命中原结果：%v", err)
	}
	if !replayed.Replayed {
		t.Fatal("截止后重放必须标记为重放")
	}
	if replayed.Attempt.ID != first.Attempt.ID {
		t.Fatal("截止后重放必须返回原来的提交尝试")
	}

	newInput := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestB,
		fingerprint,
		first.Submission.Version,
		"截止后新请求",
		nil,
	)
	newInput.SubmittedAt = fixture.submittedAt.Add(2 * time.Hour)

	created, err := repository.CreateAttemptIdempotent(
		context.Background(),
		newInput,
	)
	if !errors.Is(err, ErrSubmissionDeadlinePassed) {
		t.Fatalf("截止后新请求编号必须被拒绝，实际为：%v", err)
	}
	if created != nil {
		t.Fatal("截止后新请求编号不应返回结果")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
}

func TestSubmissionRepository_CreateAttemptIdempotent_AttachmentOrderStable(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_attach_order")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x1c)
	input := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"附件顺序校验",
		[]NewSubmissionAttachment{
			{
				OriginalFilename: "甲.pdf",
				ObjectKey:        "submissions/test/idempotent-order-a",
				ContentType:      "application/pdf",
				SizeBytes:        1024,
				SHA256:           strings.Repeat("a", 64),
			},
			{
				OriginalFilename: "乙.pdf",
				ObjectKey:        "submissions/test/idempotent-order-b",
				ContentType:      "application/pdf",
				SizeBytes:        2048,
				SHA256:           strings.Repeat("b", 64),
			},
		},
	)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	replayed, err := repository.CreateAttemptIdempotent(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(first.Attachments) != 2 || len(replayed.Attachments) != 2 {
		t.Fatalf(
			"预期两次都返回 2 个附件，实际 %d 个和 %d 个",
			len(first.Attachments),
			len(replayed.Attachments),
		)
	}

	// 附件的 created_at 使用事务时间戳，同一次提交内两个附件时间相同，
	// 顺序由提交尝试内的编号决定。这里固定的是顺序稳定，而不是插入顺序。
	for index := range first.Attachments {
		if replayed.Attachments[index].ID != first.Attachments[index].ID {
			t.Fatal("重放返回的附件顺序与首次不一致")
		}

		if replayed.Attachments[index].OriginalFilename !=
			first.Attachments[index].OriginalFilename {
			t.Fatal("重放返回的附件内容与首次不一致")
		}
	}

	names := make(map[string]bool)
	for _, attachment := range first.Attachments {
		names[attachment.OriginalFilename] = true
	}
	if len(names) != 2 || !names["甲.pdf"] || !names["乙.pdf"] {
		t.Fatal("返回的附件集合不正确")
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_RejectsInvalidInput(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_invalid")
	repository := NewSubmissionRepository(pool)

	cases := []struct {
		name        string
		requestID   string
		fingerprint []byte
	}{
		{
			name:        "请求编号为空",
			requestID:   "",
			fingerprint: submissionIdempotencyFingerprint(0x1d),
		},
		{
			name:        "请求编号为空白",
			requestID:   "   ",
			fingerprint: submissionIdempotencyFingerprint(0x1d),
		},
		{
			name:        "指纹为空",
			requestID:   submissionIdempotencyRequestA,
			fingerprint: nil,
		},
		{
			name:        "指纹只有 31 字节",
			requestID:   submissionIdempotencyRequestA,
			fingerprint: bytes.Repeat([]byte{0x01}, 31),
		},
		{
			name:        "指纹长达 33 字节",
			requestID:   submissionIdempotencyRequestA,
			fingerprint: bytes.Repeat([]byte{0x01}, 33),
		},
	}

	for _, item := range cases {
		result, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				item.requestID,
				item.fingerprint,
				0,
				"非法输入",
				nil,
			),
		)
		if !errors.Is(err, ErrInvalidSubmissionRequest) {
			t.Fatalf("%s 必须被拒绝，实际为：%v", item.name, err)
		}
		if result != nil {
			t.Fatalf("%s 不应返回结果", item.name)
		}
	}

	// 非法输入在访问数据库前就被挡住，因此不应留下任何记录。
	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 0)
}

func TestSubmissionRepository_CreateAttemptIdempotent_RollsBackOnAttachmentError(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_db_failure")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x1e)

	failed, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"附件约束失败",
			[]NewSubmissionAttachment{
				{
					OriginalFilename: "无效.pdf",
					ObjectKey:        "submissions/test/idempotent-invalid-size",
					ContentType:      "application/pdf",
					SizeBytes:        0,
					SHA256:           strings.Repeat("c", 64),
				},
			},
		),
	)
	if err == nil {
		t.Fatal("预期附件约束错误")
	}
	if failed != nil {
		t.Fatal("事务失败时不应返回结果")
	}
	if errors.Is(err, ErrSubmissionRequestNotFound) ||
		errors.Is(err, ErrSubmissionRequestConflict) ||
		errors.Is(err, ErrInvalidSubmissionRequest) {
		t.Fatalf("数据库写入失败不能被当成幂等结论：%v", err)
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 0)

	// 失败事务不能留下占位记录：同一请求编号仍可用正确数据重新提交。
	retry, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"失败后重试",
			[]NewSubmissionAttachment{
				{
					OriginalFilename: "有效.pdf",
					ObjectKey:        "submissions/test/idempotent-valid-size",
					ContentType:      "application/pdf",
					SizeBytes:        1024,
					SHA256:           strings.Repeat("d", 64),
				},
			},
		),
	)
	if err != nil {
		t.Fatalf("失败事务后的重试必须成功：%v", err)
	}
	if retry.Replayed {
		t.Fatal("失败事务不应留下可重放的幂等记录")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
}

// TestSubmissionRepository_GetRequestResult_SuccessMarksReplayed 验证查询入口
// 成功返回已有请求时统一标记为重放，并且不写库、不推进版本。
func TestSubmissionRepository_GetRequestResult_SuccessMarksReplayed(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_get_replay")
	repository := NewSubmissionRepository(pool)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x2a),
			0,
			"直接查询重放标记",
			[]NewSubmissionAttachment{
				{
					OriginalFilename: "甲.pdf",
					ObjectKey:        "submissions/test/get-request-a",
					ContentType:      "application/pdf",
					SizeBytes:        1024,
					SHA256:           strings.Repeat("e", 64),
				},
				{
					OriginalFilename: "乙.pdf",
					ObjectKey:        "submissions/test/get-request-b",
					ContentType:      "application/pdf",
					SizeBytes:        2048,
					SHA256:           strings.Repeat("f", 64),
				},
			},
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	// 首次创建是新建，不是重放。
	if first.Replayed {
		t.Fatal("首次创建不能标记为重放")
	}

	queried, err := repository.GetRequestResult(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		submissionIdempotencyRequestA,
	)
	if err != nil {
		t.Fatal(err)
	}

	// 这个入口只可能读到已经存在的请求记录，成功返回必然是重放。
	if !queried.Replayed {
		t.Fatal("直接查询已有请求必须标记为重放")
	}

	if queried.Request.RequestID != first.Request.RequestID {
		t.Fatal("查询返回的请求编号与首次创建不一致")
	}
	if queried.Request.AttemptID != first.Request.AttemptID {
		t.Fatal("查询返回的请求记录指向的提交尝试与首次创建不一致")
	}
	if !bytes.Equal(
		queried.Request.RequestFingerprint,
		first.Request.RequestFingerprint,
	) {
		t.Fatal("查询返回的请求指纹与首次创建不一致")
	}
	if queried.Attempt.ID != first.Attempt.ID {
		t.Fatal("查询返回的提交尝试编号与首次创建不一致")
	}
	if queried.Attempt.AttemptNumber != first.Attempt.AttemptNumber {
		t.Fatal("查询返回的提交次数与首次创建不一致")
	}
	if queried.Submission.ID != first.Submission.ID {
		t.Fatal("查询返回的逻辑提交编号与首次创建不一致")
	}
	if queried.Submission.Version != first.Submission.Version {
		t.Fatal("查询返回的逻辑提交版本与首次创建不一致")
	}

	if len(queried.Attachments) != len(first.Attachments) {
		t.Fatalf(
			"查询返回 %d 个附件，首次创建返回 %d 个",
			len(queried.Attachments),
			len(first.Attachments),
		)
	}

	for index := range first.Attachments {
		if queried.Attachments[index].ID != first.Attachments[index].ID {
			t.Fatal("查询返回的附件顺序与首次创建不一致")
		}
		if queried.Attachments[index].OriginalFilename !=
			first.Attachments[index].OriginalFilename {
			t.Fatal("查询返回的附件文件名与首次创建不一致")
		}
		if queried.Attachments[index].ObjectKey !=
			first.Attachments[index].ObjectKey {
			t.Fatal("查询返回的附件对象键与首次创建不一致")
		}
		if queried.Attachments[index].SizeBytes !=
			first.Attachments[index].SizeBytes {
			t.Fatal("查询返回的附件大小与首次创建不一致")
		}
	}

	// 查询不写库：提交尝试、附件和请求记录都只有一份，版本不推进。
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 2)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
}

func TestSubmissionRepository_GetRequestResult_CrossStudentNotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_cross_student")
	otherStudentID := addSubmissionRepositoryStudent(
		t,
		pool,
		fixture,
		"sub_idem_cross_student_other",
	)
	repository := NewSubmissionRepository(pool)

	if _, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x21),
			0,
			"学生一提交",
			nil,
		),
	); err != nil {
		t.Fatal(err)
	}

	found, err := repository.GetRequestResult(
		context.Background(),
		fixture.assignmentID,
		otherStudentID,
		submissionIdempotencyRequestA,
	)
	if !errors.Is(err, ErrSubmissionRequestNotFound) {
		t.Fatalf("其他学生必须查不到该请求编号，实际为：%v", err)
	}
	if found != nil {
		t.Fatal("查不到时不应返回结果")
	}
}

func TestSubmissionRepository_GetRequestResult_CrossAssignmentNotFound(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_cross_assign")
	otherAssignment := setupSubmissionRepositoryFixture(
		t,
		pool,
		"sub_idem_other_assign",
	)
	repository := NewSubmissionRepository(pool)

	if _, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x22),
			0,
			"作业一提交",
			nil,
		),
	); err != nil {
		t.Fatal(err)
	}

	found, err := repository.GetRequestResult(
		context.Background(),
		otherAssignment.assignmentID,
		fixture.studentID,
		submissionIdempotencyRequestA,
	)
	if !errors.Is(err, ErrSubmissionRequestNotFound) {
		t.Fatalf("其他作业必须查不到该请求编号，实际为：%v", err)
	}
	if found != nil {
		t.Fatal("查不到时不应返回结果")
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_RejectsOtherStudentRequest(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_occupied")
	otherStudentID := addSubmissionRepositoryStudent(
		t,
		pool,
		fixture,
		"sub_idem_occupied_other",
	)
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x23)

	if _, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"学生一提交",
			nil,
		),
	); err != nil {
		t.Fatal(err)
	}

	occupied := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"学生二复用编号",
		nil,
	)
	occupied.StudentID = otherStudentID

	result, err := repository.CreateAttemptIdempotent(
		context.Background(),
		occupied,
	)
	if !errors.Is(err, ErrSubmissionRequestConflict) {
		t.Fatalf("其他学生复用已占用编号必须冲突，实际为：%v", err)
	}
	if result != nil {
		t.Fatal("冲突时不应返回占用方的结果")
	}

	requireStudentSubmissionCounts(
		t,
		pool,
		fixture.assignmentID,
		otherStudentID,
		0,
		0,
	)
	requireStudentSubmissionCounts(
		t,
		pool,
		fixture.assignmentID,
		fixture.studentID,
		1,
		1,
	)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
}

func TestSubmissionRepository_GetRequestResult_ErrorTextHasNoIdentifiers(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_no_leak")
	otherStudentID := addSubmissionRepositoryStudent(
		t,
		pool,
		fixture,
		"sub_idem_no_leak_other",
	)
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x24)

	created, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"学生一带附件的提交",
			[]NewSubmissionAttachment{
				{
					OriginalFilename: "私有.pdf",
					ObjectKey:        "submissions/test/idempotent-leak",
					ContentType:      "application/pdf",
					SizeBytes:        2048,
					SHA256:           strings.Repeat("e", 64),
				},
			},
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	identifiers := []string{
		fixture.studentID,
		created.Attempt.ID,
		"submissions/test/idempotent-leak",
		hex.EncodeToString(fingerprint),
	}

	_, err = repository.GetRequestResult(
		context.Background(),
		fixture.assignmentID,
		otherStudentID,
		submissionIdempotencyRequestA,
	)
	requireErrorHasNoIdentifiers(t, err, identifiers...)

	occupied := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"学生二复用编号",
		nil,
	)
	occupied.StudentID = otherStudentID

	_, err = repository.CreateAttemptIdempotent(
		context.Background(),
		occupied,
	)
	requireErrorHasNoIdentifiers(t, err, identifiers...)
}

func TestSubmissionRepository_CreateAttemptIdempotent_ConcurrentSameRequest(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_con_first")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x31)
	input := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestA,
		fingerprint,
		0,
		"并发同编号同指纹",
		nil,
	)

	type concurrentResult struct {
		result *SubmissionRequestResult

		err error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, 2)

	for range 2 {
		go func() {
			<-start

			result, err := repository.CreateAttemptIdempotent(
				context.Background(),
				input,
			)

			results <- concurrentResult{
				result: result,
				err:    err,
			}
		}()
	}

	close(start)

	var created *SubmissionRequestResult
	var replayed *SubmissionRequestResult

	for range 2 {
		item := <-results

		if item.err != nil {
			t.Fatalf("同编号同指纹并发不应返回错误：%v", item.err)
		}
		if item.result == nil {
			t.Fatal("同编号同指纹并发必须返回结果")
		}

		if item.result.Replayed {
			replayed = item.result

			continue
		}

		created = item.result
	}

	if created == nil || replayed == nil {
		t.Fatal("预期一次真实创建和一次重放")
	}
	if created.Attempt.ID != replayed.Attempt.ID {
		t.Fatal("重放必须返回同一个提交尝试")
	}
	if replayed.Request.AttemptID != created.Attempt.ID {
		t.Fatal("重放返回的幂等记录关联不正确")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestA,
		fingerprint,
		created.Attempt.ID,
	)
}

func TestSubmissionRepository_CreateAttemptIdempotent_ConcurrentResubmit(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_con_retry")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x32)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"并发重提前的提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	input := submissionIdempotencyInput(
		fixture,
		submissionIdempotencyRequestB,
		fingerprint,
		first.Submission.Version,
		"并发重新提交",
		nil,
	)

	type concurrentResult struct {
		result *SubmissionRequestResult

		err error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, 2)

	for range 2 {
		go func() {
			<-start

			result, err := repository.CreateAttemptIdempotent(
				context.Background(),
				input,
			)

			results <- concurrentResult{
				result: result,
				err:    err,
			}
		}()
	}

	close(start)

	var created *SubmissionRequestResult
	var replayed *SubmissionRequestResult

	for range 2 {
		item := <-results

		if item.err != nil {
			t.Fatalf("同编号同指纹并发重新提交不应返回错误：%v", item.err)
		}
		if item.result == nil {
			t.Fatal("同编号同指纹并发重新提交必须返回结果")
		}

		if item.result.Replayed {
			replayed = item.result

			continue
		}

		created = item.result
	}

	if created == nil || replayed == nil {
		t.Fatal("预期一次真实创建和一次重放")
	}
	if created.Attempt.ID != replayed.Attempt.ID {
		t.Fatal("重放必须返回同一个提交尝试")
	}
	if created.Attempt.AttemptNumber != 2 {
		t.Fatalf(
			"并发重新提交必须生成第二次提交，实际为第 %d 次",
			created.Attempt.AttemptNumber,
		)
	}
	if created.Submission.Version != 2 ||
		created.Submission.LatestAttemptNumber != 2 {
		t.Fatal("并发重新提交的父记录状态不正确")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 2, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 2)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 2, 2)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 2, 1, 2)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestB,
		fingerprint,
		created.Attempt.ID,
	)
}

func TestSubmissionRepository_CreateAttemptIdempotent_ConcurrentDifferentRequests(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_diffreq")
	repository := NewSubmissionRepository(pool)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x71),
			0,
			"并发前的首次提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	candidates := []struct {
		requestID   string
		fingerprint []byte
		content     string
	}{
		{
			requestID:   submissionIdempotencyRequestB,
			fingerprint: submissionIdempotencyFingerprint(0x72),
			content:     "设备一的重新提交",
		},
		{
			requestID:   submissionIdempotencyRequestC,
			fingerprint: submissionIdempotencyFingerprint(0x73),
			content:     "设备二的重新提交",
		},
	}

	type concurrentResult struct {
		requestID   string
		fingerprint []byte
		result      *SubmissionRequestResult
		err         error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, len(candidates))

	for _, candidate := range candidates {
		go func() {
			<-start

			result, err := repository.CreateAttemptIdempotent(
				context.Background(),
				submissionIdempotencyInput(
					fixture,
					candidate.requestID,
					candidate.fingerprint,
					first.Submission.Version,
					candidate.content,
					nil,
				),
			)

			results <- concurrentResult{
				requestID:   candidate.requestID,
				fingerprint: candidate.fingerprint,
				result:      result,
				err:         err,
			}
		}()
	}

	close(start)

	var winner *concurrentResult
	var loser *concurrentResult

	for range candidates {
		item := <-results

		switch {
		case item.err == nil:
			if item.result == nil || item.result.Replayed {
				t.Fatal("成功的请求必须创建新的提交次数，不能是重放")
			}
			winner = &item

		case errors.Is(item.err, ErrSubmissionVersionConflict):
			if item.result != nil {
				t.Fatal("版本冲突时不应返回提交结果")
			}
			loser = &item

		default:
			t.Fatalf("并发重新提交返回意外错误：%v", item.err)
		}
	}

	if winner == nil || loser == nil {
		t.Fatal("预期一个请求成功、另一个请求发生版本冲突")
	}
	if winner.result.Attempt.AttemptNumber != 2 ||
		winner.result.Submission.Version != 2 {
		t.Fatal("成功请求的提交次数或版本不正确")
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 2, 0)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 2, 2)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 2, 1, 2)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 2)
	requireSubmissionRequestRow(
		t,
		pool,
		winner.requestID,
		winner.fingerprint,
		winner.result.Attempt.ID,
	)

	_, err = repository.GetRequestResult(
		context.Background(),
		fixture.assignmentID,
		fixture.studentID,
		loser.requestID,
	)
	if !errors.Is(err, ErrSubmissionRequestNotFound) {
		t.Fatalf("失败请求不应留下幂等记录，实际错误：%v", err)
	}
}

func TestSubmissionRepository_CreateAttemptIdempotent_ConcurrentDifferentFingerprint(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_con_diff_fp")
	repository := NewSubmissionRepository(pool)
	fingerprints := [][]byte{
		submissionIdempotencyFingerprint(0x41),
		submissionIdempotencyFingerprint(0x42),
	}

	type concurrentResult struct {
		fingerprint []byte

		result *SubmissionRequestResult

		err error
	}

	start := make(chan struct{})
	results := make(chan concurrentResult, 2)

	for index := range fingerprints {
		go func() {
			<-start

			result, err := repository.CreateAttemptIdempotent(
				context.Background(),
				submissionIdempotencyInput(
					fixture,
					submissionIdempotencyRequestA,
					fingerprints[index],
					0,
					"并发不同指纹",
					nil,
				),
			)

			results <- concurrentResult{
				fingerprint: fingerprints[index],
				result:      result,
				err:         err,
			}
		}()
	}

	close(start)

	var winner *concurrentResult
	conflictCount := 0

	for range 2 {
		item := <-results

		switch {
		case item.err == nil:
			if item.result == nil {
				t.Fatal("并发不同指纹成功时结果不能为空")
			}
			if item.result.Replayed {
				t.Fatal("并发不同指纹只能有一次真实创建")
			}

			winner = &item

		case errors.Is(item.err, ErrSubmissionRequestConflict):
			conflictCount++

			if item.result != nil {
				t.Fatal("冲突时不应返回结果")
			}

		default:
			t.Fatalf("并发不同指纹返回意外错误：%v", item.err)
		}
	}

	if winner == nil || conflictCount != 1 {
		t.Fatalf(
			"预期一次成功和一次冲突，实际成功 %d 次、冲突 %d 次",
			2-conflictCount,
			conflictCount,
		)
	}

	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
	requireSubmissionAttemptRange(t, pool, fixture.assignmentID, 1, 1, 1)
	requireSubmissionRequestRow(
		t,
		pool,
		submissionIdempotencyRequestA,
		winner.fingerprint,
		winner.result.Attempt.ID,
	)
}

func TestSubmissionRepository_CreateAttemptIdempotent_ReplayWithoutRowLock(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := setupSubmissionRepositoryFixture(t, pool, "sub_idem_replay_lock")
	repository := NewSubmissionRepository(pool)
	fingerprint := submissionIdempotencyFingerprint(0x33)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"带锁重放前的提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	// 另一个连接持有父记录的行锁，模拟一次仍在进行中的提交。
	blocker, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Release()

	blockerTx, err := blocker.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = blockerTx.Rollback(context.Background())
	}()

	var lockedSubmissionID string
	err = blockerTx.QueryRow(
		context.Background(),
		`
		SELECT id::text
		FROM assignment_submissions
		WHERE assignment_id = $1 AND student_id = $2
		FOR UPDATE
		`,
		fixture.assignmentID,
		fixture.studentID,
	).Scan(&lockedSubmissionID)
	if err != nil {
		t.Fatal(err)
	}
	if lockedSubmissionID == "" {
		t.Fatal("未取到父记录行锁")
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)
	defer cancel()

	// 命中已有请求编号必须在锁定窗口之前短路，因此不会被上面的事务挡住。
	replayed, err := repository.CreateAttemptIdempotent(
		ctx,
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			first.Submission.Version,
			"带锁重放",
			nil,
		),
	)
	if err != nil {
		t.Fatalf("重放不应等待父记录行锁：%v", err)
	}
	if !replayed.Replayed {
		t.Fatal("带锁重放必须标记为重放")
	}
	if replayed.Attempt.ID != first.Attempt.ID {
		t.Fatal("带锁重放必须返回原来的提交尝试")
	}

	// 重放不写库，父记录状态保持不变。
	requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
	requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	requireSubmissionParentState(t, pool, fixture.assignmentID, 1, 1)
}

// requireWaitingRowLock 确认确实有后端在等待提交父记录的行锁。
//
// 每次判断都是一次数据库查询，循环次数有上限，不使用 Sleep 做同步。
// 查询在观察连接已有的事务里执行，不额外占用连接池。
func requireWaitingRowLock(
	t *testing.T,
	tx pgx.Tx,
) {
	t.Helper()

	const attempts = 4000

	for range attempts {
		var waiting int

		err := tx.QueryRow(
			context.Background(),
			`
			SELECT COUNT(*)
			FROM pg_locks AS lock
			INNER JOIN pg_stat_activity AS activity
				ON activity.pid = lock.pid
			WHERE NOT lock.granted
				AND activity.datname = current_database()
				AND activity.query LIKE '%assignment_submissions%'
			`,
		).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}

		if waiting >= 1 {
			return
		}
	}

	t.Fatal("未观察到等待父记录行锁的提交")
}

// submissionIdempotentLoser 描述一次“落败方必须走失败回查”的并发场景。
type submissionIdempotentLoser struct {
	fixture submissionRepositoryFixture

	winnerAttemptID string

	results chan error
}

// setupSubmissionIdempotentLoser 构造一个必然落入失败回查的并发场景。
//
// 阻塞事务先锁住父记录，落败方通过请求编号预检后被行锁挡住；在它等待期间，
// 阻塞事务写下一个已完成事务应该留下的状态，再提交放行。
// winnerFingerprint 是赢家请求记录的指纹，loserFingerprint 是落败方提交的指纹。
func setupSubmissionIdempotentLoser(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
	loserFingerprint []byte,
	winnerFingerprint []byte,
) submissionIdempotentLoser {
	t.Helper()

	fixture := setupSubmissionRepositoryFixture(t, pool, name)
	repository := NewSubmissionRepository(pool)

	first, err := repository.CreateAttemptIdempotent(
		context.Background(),
		submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			loserFingerprint,
			0,
			"并发前的提交",
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	blocker, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(blocker.Release)

	blockerTx, err := blocker.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = blockerTx.Rollback(context.Background())
	})

	var submissionID string
	err = blockerTx.QueryRow(
		context.Background(),
		`
		SELECT id::text
		FROM assignment_submissions
		WHERE assignment_id = $1 AND student_id = $2
		FOR UPDATE
		`,
		fixture.assignmentID,
		fixture.studentID,
	).Scan(&submissionID)
	if err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 1)

	go func() {
		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestB,
				loserFingerprint,
				first.Submission.Version,
				"并发落败方的提交",
				nil,
			),
		)

		results <- err
	}()

	// 确认落败方已经通过预检并被父记录行锁挡住。
	requireWaitingRowLock(t, blockerTx)

	var winnerAttemptID string
	err = blockerTx.QueryRow(
		context.Background(),
		`
		INSERT INTO assignment_submission_attempts (
			submission_id,
			attempt_number,
			content,
			submitted_at
		)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text
		`,
		submissionID,
		2,
		"并发赢家的提交",
		fixture.submittedAt,
	).Scan(&winnerAttemptID)
	if err != nil {
		t.Fatal(err)
	}

	_, err = blockerTx.Exec(
		context.Background(),
		`
		UPDATE assignment_submissions
		SET
			latest_attempt_number = 2,
			version = 2
		WHERE id = $1
		`,
		submissionID,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = blockerTx.Exec(
		context.Background(),
		`
		INSERT INTO assignment_submission_requests (
			request_id,
			request_fingerprint,
			attempt_id
		)
		VALUES ($1, $2, $3)
		`,
		submissionIdempotencyRequestB,
		winnerFingerprint,
		winnerAttemptID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := blockerTx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}

	return submissionIdempotentLoser{
		fixture:         fixture,
		winnerAttemptID: winnerAttemptID,
		results:         results,
	}
}

// TestSubmissionRepository_CreateAttemptIdempotent_ResolvesAfterFailure 验证
// 并发落败方在事务失败后按请求编号回查，返回赢家结果并标记为重放。
//
// 并发用例无法稳定地在回查分支相遇：落败方通常在请求编号预检处就被拦下并直接重放。
// 这里用父记录行锁构造确定性的交错，让落败方走到“事务失败后回查”这条路径。
func TestSubmissionRepository_CreateAttemptIdempotent_ResolvesAfterFailure(
	t *testing.T,
) {
	pool := setupTestDB(t)

	loser := setupSubmissionIdempotentLoser(
		t,
		pool,
		"sub_idem_resolve",
		submissionIdempotencyFingerprint(0x51),
		submissionIdempotencyFingerprint(0x51),
	)

	var failure error

	select {
	case failure = <-loser.results:
	case <-time.After(30 * time.Second):
		t.Fatal("落败方在阻塞事务提交后仍未返回")
	}

	if failure != nil {
		t.Fatalf("落败方必须按请求编号回查到赢家结果：%v", failure)
	}
	requireSubmissionNotCommitUncertain(t, failure)

	// 落败方没有新增任何提交尝试，父记录只被赢家推进过一次。
	requireSubmissionCounts(t, pool, loser.fixture.assignmentID, 1, 2, 0)
	requireSubmissionRequestCount(t, pool, loser.fixture.assignmentID, 2)
	requireSubmissionParentState(t, pool, loser.fixture.assignmentID, 2, 2)

	existing, err := NewSubmissionRepository(pool).GetRequestResult(
		context.Background(),
		loser.fixture.assignmentID,
		loser.fixture.studentID,
		submissionIdempotencyRequestB,
	)
	if err != nil {
		t.Fatal(err)
	}
	if existing.Attempt.ID != loser.winnerAttemptID {
		t.Fatal("请求编号必须仍然指向赢家的提交尝试")
	}
	if existing.Attempt.AttemptNumber != 2 {
		t.Fatal("赢家提交尝试的序号不正确")
	}
}

// TestSubmissionRepository_CreateAttemptIdempotent_ResolveDetectsConflict 验证
// 并发落败方回查到同编号但指纹不同的记录时，稳定返回冲突且不返回对方结果。
func TestSubmissionRepository_CreateAttemptIdempotent_ResolveDetectsConflict(
	t *testing.T,
) {
	pool := setupTestDB(t)

	loser := setupSubmissionIdempotentLoser(
		t,
		pool,
		"sub_idem_res_conflict",
		submissionIdempotencyFingerprint(0x52),
		submissionIdempotencyFingerprint(0x51),
	)

	var failure error

	select {
	case failure = <-loser.results:
	case <-time.After(30 * time.Second):
		t.Fatal("落败方在阻塞事务提交后仍未返回")
	}

	if !errors.Is(failure, ErrSubmissionRequestConflict) {
		t.Fatalf("同编号不同指纹必须返回冲突，实际为 %v", failure)
	}
	requireSubmissionNotCommitUncertain(t, failure)

	// 冲突不写入任何提交尝试，父记录只保留赢家的一次推进。
	requireSubmissionCounts(t, pool, loser.fixture.assignmentID, 1, 2, 0)
	requireSubmissionRequestCount(t, pool, loser.fixture.assignmentID, 2)
	requireSubmissionParentState(t, pool, loser.fixture.assignmentID, 2, 2)

	requireErrorHasNoIdentifiers(
		t,
		failure,
		loser.fixture.studentID,
		loser.fixture.assignmentID,
		submissionIdempotencyRequestB,
		loser.winnerAttemptID,
	)
}

// requireSubmissionNotCommitUncertain 校验错误没有被误标为提交结果不确定。
func requireSubmissionNotCommitUncertain(t *testing.T, err error) {
	t.Helper()

	if errors.Is(err, ErrSubmissionCommitUncertain) {
		t.Fatalf("确定性失败被误标为提交结果不确定：%v", err)
	}
}

// TestSubmissionRepository_CreateAttemptIdempotent_CommitUncertainBoundary 验证
// 提交结果不确定标记的唯一来源：只有事务已经进入 Commit、Commit 返回错误、回查
// 仍然确认不了最终状态时才带上它。
//
// 这里不访问数据库：本机没有确定性办法让真实 Commit 返回错误，为注入提交错误去
// 增加数据库抽象层或修改业务表都不在本任务范围内，真实的 Commit 网络故障注入
// 留到任务 16。单元层面锁定的是判定函数与包装语义。
func TestSubmissionRepository_CreateAttemptIdempotent_CommitUncertainBoundary(
	t *testing.T,
) {
	t.Run("进入提交之前的失败原样返回", func(t *testing.T) {
		cause := errors.New("附件元数据写入失败")

		err := submissionRequestUnconfirmed(cause, false)
		if err != cause {
			t.Fatal("提交之前的失败必须原样返回同一个错误")
		}
		if errors.Is(err, ErrSubmissionCommitUncertain) {
			t.Fatal("提交之前的失败不得标记为提交结果不确定")
		}
	})

	t.Run("回查确认不了最终状态时标记不确定", func(t *testing.T) {
		cause := errors.New("commit 返回错误")

		err := submissionRequestUnconfirmed(cause, true)
		if !errors.Is(err, ErrSubmissionCommitUncertain) {
			t.Fatalf("进入提交后的回查失败必须标记不确定：%v", err)
		}
		if !errors.Is(err, cause) {
			t.Fatal("原始提交错误必须保留")
		}
	})

	t.Run("包装同时保留标记与原始错误但不泄露文本", func(t *testing.T) {
		// 底层提交错误故意带上连接串、对象键和请求指纹：这些内容绝不能进对外文本，
		// 但错误链必须完整保留，否则上层既识别不了不确定，也拿不到原始原因。
		cause := fmt.Errorf(
			"commit 连接中断 postgres://user:password@localhost/database " +
				"submissions/private-object-key request-fingerprint-secret",
		)

		err := wrapSubmissionCommitUncertain(cause)
		if !errors.Is(err, ErrSubmissionCommitUncertain) {
			t.Fatalf("包装必须保留不确定标记：%v", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("包装必须保留原始提交错误链：%v", err)
		}

		message := err.Error()
		if message != ErrSubmissionCommitUncertain.Error() {
			t.Fatalf("对外文本只能是稳定错误文本：%s", message)
		}
		for _, sensitive := range []string{
			"postgres://user:password@localhost/database",
			"submissions/private-object-key",
			"request-fingerprint-secret",
			cause.Error(),
		} {
			if strings.Contains(message, sensitive) {
				t.Fatalf("对外文本泄露底层内容 %q：%s", sensitive, message)
			}
		}
	})

	t.Run("空提交错误只返回标记", func(t *testing.T) {
		err := wrapSubmissionCommitUncertain(nil)
		if !errors.Is(err, ErrSubmissionCommitUncertain) {
			t.Fatal("空提交错误也要能识别为不确定")
		}
		if err.Error() != ErrSubmissionCommitUncertain.Error() {
			t.Fatalf("空提交错误不得拼接其它文本：%s", err.Error())
		}
	})
}

// TestSubmissionRepository_CreateAttemptIdempotent_CommitDeterministicFailures
// 验证进入提交之前的确定性失败以及正常成功、重放都不会被标记为提交结果不确定。
func TestSubmissionRepository_CreateAttemptIdempotent_CommitDeterministicFailures(
	t *testing.T,
) {
	t.Run("参数校验失败", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			pool,
			"sub_idem_commit_invalid",
		)
		repository := NewSubmissionRepository(pool)

		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				"   ",
				submissionIdempotencyFingerprint(0x61),
				0,
				"非法请求编号",
				nil,
			),
		)
		if !errors.Is(err, ErrInvalidSubmissionRequest) {
			t.Fatalf("非法输入必须被拒绝：%v", err)
		}

		requireSubmissionNotCommitUncertain(t, err)
		requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
	})

	t.Run("业务规则版本冲突", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			pool,
			"sub_idem_commit_version",
		)
		repository := NewSubmissionRepository(pool)
		fingerprint := submissionIdempotencyFingerprint(0x62)

		if _, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestA,
				fingerprint,
				0,
				"第一次提交",
				nil,
			),
		); err != nil {
			t.Fatal(err)
		}

		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestB,
				fingerprint,
				0,
				"过期版本提交",
				nil,
			),
		)
		if !errors.Is(err, ErrSubmissionVersionConflict) {
			t.Fatalf("过期版本必须冲突：%v", err)
		}

		requireSubmissionNotCommitUncertain(t, err)
		requireSubmissionCounts(t, pool, fixture.assignmentID, 1, 1, 0)
		requireSubmissionRequestCount(t, pool, fixture.assignmentID, 1)
	})

	t.Run("附件元数据写入失败", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			pool,
			"sub_idem_commit_attach",
		)
		repository := NewSubmissionRepository(pool)

		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestA,
				submissionIdempotencyFingerprint(0x63),
				0,
				"附件约束失败",
				[]NewSubmissionAttachment{
					{
						OriginalFilename: "无效.pdf",
						ObjectKey:        "submissions/test/commit-uncertain-invalid",
						ContentType:      "application/pdf",
						SizeBytes:        0,
						SHA256:           strings.Repeat("e", 64),
					},
				},
			),
		)
		if err == nil {
			t.Fatal("预期附件元数据写入失败")
		}

		requireSubmissionNotCommitUncertain(t, err)
		requireSubmissionCounts(t, pool, fixture.assignmentID, 0, 0, 0)
		requireSubmissionRequestCount(t, pool, fixture.assignmentID, 0)
	})

	t.Run("幂等记录写入失败", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			pool,
			"sub_idem_commit_request",
		)
		otherStudentID := addSubmissionRepositoryStudent(
			t,
			pool,
			fixture,
			"sub_idem_commit_request_other",
		)
		repository := NewSubmissionRepository(pool)
		fingerprint := submissionIdempotencyFingerprint(0x64)

		if _, err := repository.CreateAttemptIdempotent(
			context.Background(),
			submissionIdempotencyInput(
				fixture,
				submissionIdempotencyRequestA,
				fingerprint,
				0,
				"学生一提交",
				nil,
			),
		); err != nil {
			t.Fatal(err)
		}

		occupied := submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			fingerprint,
			0,
			"学生二复用编号",
			nil,
		)
		occupied.StudentID = otherStudentID

		_, err := repository.CreateAttemptIdempotent(
			context.Background(),
			occupied,
		)
		if !errors.Is(err, ErrSubmissionRequestConflict) {
			t.Fatalf("编号被其他学生占用必须冲突：%v", err)
		}

		requireSubmissionNotCommitUncertain(t, err)
	})

	t.Run("成功与重放", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			pool,
			"sub_idem_commit_success",
		)
		repository := NewSubmissionRepository(pool)
		input := submissionIdempotencyInput(
			fixture,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x65),
			0,
			"正常提交",
			nil,
		)

		first, err := repository.CreateAttemptIdempotent(
			context.Background(),
			input,
		)
		if err != nil {
			t.Fatal(err)
		}
		if first.Replayed {
			t.Fatal("首次提交不应标记为重放")
		}
		requireSubmissionNotCommitUncertain(t, err)

		second, err := repository.CreateAttemptIdempotent(
			context.Background(),
			input,
		)
		if err != nil {
			t.Fatal(err)
		}
		if !second.Replayed || second.Attempt.ID != first.Attempt.ID {
			t.Fatal("同编号同指纹必须重放原结果")
		}
		requireSubmissionNotCommitUncertain(t, err)
	})
}

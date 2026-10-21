package service

import (
	"bytes"           // 提供可重复的随机数据和附件内容。
	"context"         // 创建业务服务测试请求上下文。
	"crypto/sha256"   // 计算预期附件摘要。
	"encoding/binary" // 按固定宽度大端字节序重建预期指纹布局。
	"encoding/hex"    // 将预期摘要转换为十六进制字符串。
	"errors"          // 注入并识别业务、仓储和存储错误。
	"fmt"             // 组装带原因的错误链。
	"io"              // 创建测试文件读取器。
	"strings"         // 构造文本、超长内容和多个测试文件。
	"sync"            // 为并发用例提供带互斥锁的测试依赖。
	"testing"         // 编写和运行 Go 自动化测试。
	"time"            // 固定业务时钟和作业截止时间。

	"github.com/wxw-wxw-wxw/starway/internal/model"               // 构造用户、课程、作业和提交模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"          // 使用提交仓储输入、结果和冲突错误。
	"github.com/wxw-wxw-wxw/starway/internal/storage"             // 注入统一对象存储错误。
	"github.com/wxw-wxw-wxw/starway/internal/storage/storagetest" // 使用无网络对象存储模拟实现。
)

const (
	submissionTestUserID = "11111111-1111-4111-8111-111111111111"

	submissionTestCourseID = "22222222-2222-4222-8222-222222222222"

	submissionTestAssignmentID = "33333333-3333-4333-8333-333333333333"
)

func TestSubmissionService_SubmitAssignment(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	content := "  完整的文本答案  "
	fileData := []byte("%PDF-1.7\nstarway answer")

	created, err := service.SubmitAssignment(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		SubmitAssignmentInput{
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			Files: []SubmissionFileInput{
				newSubmissionTestFile(
					"答案.pdf",
					"application/pdf",
					fileData,
				),
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if created == nil || dependencies.writer.calls != 1 {
		t.Fatal("提交成功时应调用一次仓储并返回结果")
	}

	written := dependencies.writer.lastInput
	if written.Content == nil || *written.Content != "完整的文本答案" {
		t.Fatal("提交正文没有完成规范化")
	}
	if written.AssignmentID != submissionTestAssignmentID ||
		written.StudentID != submissionTestUserID ||
		written.ExpectedSubmissionVersion != 0 ||
		!written.SubmittedAt.Equal(dependencies.now) {
		t.Fatalf("仓储提交参数不正确：%+v", written)
	}
	if len(written.Attachments) != 1 {
		t.Fatalf("预期一个附件元数据，实际为 %d", len(written.Attachments))
	}

	attachment := written.Attachments[0]
	sum := sha256.Sum256(fileData)
	if attachment.OriginalFilename != "答案.pdf" ||
		attachment.ContentType != "application/pdf" ||
		attachment.SizeBytes != int64(len(fileData)) ||
		attachment.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("附件元数据不正确：%+v", attachment)
	}
	wantPrefix := "submissions/" + submissionTestAssignmentID + "/" +
		submissionTestUserID + "/"
	if !strings.HasPrefix(attachment.ObjectKey, wantPrefix) ||
		strings.Contains(attachment.ObjectKey, "答案.pdf") {
		t.Fatalf("对象键不安全：%s", attachment.ObjectKey)
	}

	storedData, exists := dependencies.store.Object(attachment.ObjectKey)
	if !exists || !bytes.Equal(storedData, fileData) {
		t.Fatal("附件没有完整上传到对象存储")
	}
}

func TestSubmissionService_SubmitAssignment_TextOnlyWhenStorageUnavailable(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	dependencies.store.FailPutAt(1, storage.ErrStorageUnavailable)
	content := "只包含文本的答案"

	created, err := service.SubmitAssignment(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		SubmitAssignmentInput{
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
		},
	)
	if err != nil || created == nil {
		t.Fatalf("对象存储不可用时纯文本提交仍应成功：%v", err)
	}
	if len(dependencies.store.PutCalls()) != 0 || dependencies.writer.calls != 1 {
		t.Fatal("纯文本提交不应访问对象存储，并且应正常写入数据库")
	}
}

func TestSubmissionService_SubmitAssignment_BusinessGuards(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*submissionServiceTestDependencies, *SubmitAssignmentInput)

		userID string

		assignmentID string

		wantError error
	}{
		{
			name:         "invalid_assignment_id",
			assignmentID: "invalid",
			wantError:    ErrInvalidAssignmentID,
		},
		{
			name: "invalid_version",
			change: func(_ *submissionServiceTestDependencies, input *SubmitAssignmentInput) {
				input.ExpectedSubmissionVersion = -1
			},
			wantError: ErrInvalidSubmissionVersion,
		},
		{
			name: "disabled_user",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				dependencies.userReader.user.Status = model.UserStatusDisabled
			},
			wantError: ErrUserDisabled,
		},
		{
			name: "teacher_cannot_submit",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
			},
			wantError: ErrSubmissionForbidden,
		},
		{
			name: "assignment_not_published",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				dependencies.assignmentReader.assignment.Status = model.AssignmentStatusDraft
			},
			wantError: repository.ErrAssignmentNotOpenForSubmission,
		},
		{
			name: "archived_course",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				dependencies.courseReader.course.Status = model.CourseStatusArchived
			},
			wantError: repository.ErrArchivedCourseSubmission,
		},
		{
			name: "no_active_enrollment",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				dependencies.enrollmentChecker.exists = false
			},
			wantError: repository.ErrActiveEnrollmentRequired,
		},
		{
			name: "deadline_passed",
			change: func(dependencies *submissionServiceTestDependencies, _ *SubmitAssignmentInput) {
				deadline := dependencies.now.Add(-time.Second)
				dependencies.assignmentReader.assignment.DueAt = &deadline
			},
			wantError: repository.ErrSubmissionDeadlinePassed,
		},
		{
			name: "empty_submission",
			change: func(_ *submissionServiceTestDependencies, input *SubmitAssignmentInput) {
				empty := "   "
				input.Content = &empty
			},
			wantError: ErrEmptySubmission,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			content := "有效答案"
			input := SubmitAssignmentInput{
				Content: &content,
			}
			if test.change != nil {
				test.change(dependencies, &input)
			}

			userID := test.userID
			if userID == "" {
				userID = submissionTestUserID
			}
			assignmentID := test.assignmentID
			if assignmentID == "" {
				assignmentID = submissionTestAssignmentID
			}

			created, err := service.SubmitAssignment(
				context.Background(),
				userID,
				assignmentID,
				input,
			)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if created != nil {
				t.Fatal("业务校验失败时不应返回提交结果")
			}
			if len(dependencies.store.PutCalls()) != 0 || dependencies.writer.calls != 0 {
				t.Fatal("业务校验失败时不应上传对象或写数据库")
			}
		})
	}
}

func TestSubmissionService_SubmitAssignment_FileValidation(
	t *testing.T,
) {
	validPDF := []byte("%PDF-1.7\nanswer")
	tests := []struct {
		name string

		files []SubmissionFileInput

		content *string

		wantError error
	}{
		{
			name:      "content_too_long",
			content:   submissionStringPointer(strings.Repeat("答", MaxSubmissionContentLength+1)),
			wantError: ErrInvalidSubmissionContent,
		},
		{
			name: "too_many_files",
			files: []SubmissionFileInput{
				newSubmissionTestFile("1.pdf", "application/pdf", validPDF),
				newSubmissionTestFile("2.pdf", "application/pdf", validPDF),
				newSubmissionTestFile("3.pdf", "application/pdf", validPDF),
				newSubmissionTestFile("4.pdf", "application/pdf", validPDF),
				newSubmissionTestFile("5.pdf", "application/pdf", validPDF),
				newSubmissionTestFile("6.pdf", "application/pdf", validPDF),
			},
			wantError: ErrTooManySubmissionFiles,
		},
		{
			name: "zero_size",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "empty.txt",
					DeclaredContentType: "text/plain",
					Open: func() (io.ReadCloser, error) {
						return io.NopCloser(strings.NewReader("")), nil
					},
				},
			},
			wantError: ErrSubmissionFileTooLarge,
		},
		{
			name: "file_too_large",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "large.pdf",
					DeclaredContentType: "application/pdf",
					SizeBytes:           MaxSubmissionFileSize + 1,
					Open: func() (io.ReadCloser, error) {
						return io.NopCloser(strings.NewReader("x")), nil
					},
				},
			},
			wantError: ErrSubmissionFileTooLarge,
		},
		{
			name: "path_in_filename",
			files: []SubmissionFileInput{
				newSubmissionTestFile("../answer.pdf", "application/pdf", validPDF),
			},
			wantError: ErrInvalidSubmissionFilename,
		},
		{
			name: "executable_extension",
			files: []SubmissionFileInput{
				newSubmissionTestFile("answer.exe", "application/octet-stream", []byte("MZbinary")),
			},
			wantError: ErrUnsupportedSubmissionFileType,
		},
		{
			name: "mismatched_content",
			files: []SubmissionFileInput{
				newSubmissionTestFile("answer.pdf", "application/pdf", []byte("plain text")),
			},
			wantError: ErrUnsupportedSubmissionFileType,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			created, err := service.SubmitAssignment(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				SubmitAssignmentInput{
					Content: test.content,
					Files:   test.files,
				},
			)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if created != nil || dependencies.writer.calls != 0 {
				t.Fatal("文件校验失败时不应写数据库")
			}
		})
	}
}

func TestSubmissionService_GetMySubmissionHistory_HidesUnpublishedGrade(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	gradedAt := dependencies.now.Add(-time.Minute)
	publishedAt := dependencies.now
	unpublishedScore := "70.00"
	unpublishedFeedback := "内部评语"
	publishedScore := "88.50"
	publishedFeedback := "公开评语"
	graderID := "44444444-4444-4444-8444-444444444444"
	dependencies.writer.history = &repository.StudentSubmissionHistory{
		Submission: model.AssignmentSubmission{
			ID:                  "submission-id",
			AssignmentID:        submissionTestAssignmentID,
			StudentID:           submissionTestUserID,
			LatestAttemptNumber: 2,
			Version:             2,
		},
		Attempts: []repository.SubmissionAttemptHistory{
			{
				Attempt: model.AssignmentSubmissionAttempt{
					ID:            "attempt-2",
					SubmissionID:  "submission-id",
					AttemptNumber: 2,
					Status:        model.SubmissionAttemptStatusGraded,
					Score:         &unpublishedScore,
					Feedback:      &unpublishedFeedback,
					GradedBy:      &graderID,
					GradedAt:      &gradedAt,
					Version:       2,
				},
				Attachments: []model.SubmissionAttachment{
					{
						ID:               "attachment-id",
						AttemptID:        "attempt-2",
						OriginalFilename: "答案.pdf",
						ObjectKey:        "private/object/key",
						ContentType:      "application/pdf",
						SizeBytes:        20,
						SHA256:           strings.Repeat("a", 64),
					},
				},
			},
			{
				Attempt: model.AssignmentSubmissionAttempt{
					ID:               "attempt-1",
					SubmissionID:     "submission-id",
					AttemptNumber:    1,
					Status:           model.SubmissionAttemptStatusGraded,
					Score:            &publishedScore,
					Feedback:         &publishedFeedback,
					GradedBy:         &graderID,
					GradedAt:         &gradedAt,
					GradePublishedAt: &publishedAt,
					Version:          3,
				},
			},
		},
		Total: 2,
	}

	history, err := service.GetMySubmissionHistory(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		0,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if dependencies.writer.historyCalls != 1 ||
		dependencies.writer.historyLimit != DefaultAssignmentListLimit ||
		dependencies.writer.historyOffset != 0 {
		t.Fatal("学生历史查询没有使用规范化分页参数")
	}
	if dependencies.enrollmentChecker.calls != 0 {
		t.Fatal("查看已有历史不应要求当前有效选课关系")
	}
	if len(history.Attempts) != 2 {
		t.Fatalf("预期两个提交次数，实际为 %d", len(history.Attempts))
	}
	if history.Limit != DefaultAssignmentListLimit || history.Offset != 0 ||
		history.Total != 2 || history.HasMore {
		t.Fatal("学生历史分页元数据不正确")
	}

	unpublished := history.Attempts[0]
	if unpublished.Status != model.SubmissionAttemptStatusSubmitted ||
		unpublished.Score != nil ||
		unpublished.Feedback != nil ||
		unpublished.GradedAt != nil ||
		unpublished.GradePublishedAt != nil {
		t.Fatal("未发布成绩在业务层没有完成脱敏")
	}
	if len(unpublished.Attachments) != 1 ||
		unpublished.Attachments[0].OriginalFilename != "答案.pdf" {
		t.Fatal("附件安全元数据不正确")
	}

	published := history.Attempts[1]
	if published.Status != model.SubmissionAttemptStatusGraded ||
		published.Score == nil || *published.Score != publishedScore ||
		published.Feedback == nil || *published.Feedback != publishedFeedback ||
		published.GradedAt == nil || published.GradePublishedAt == nil {
		t.Fatal("已发布成绩没有向学生返回")
	}
}

func TestSubmissionService_GetMySubmissionHistory_Guards(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*submissionServiceTestDependencies)

		assignmentID string

		limit int

		offset int

		wantError error
	}{
		{name: "作业编号无效", assignmentID: "invalid", wantError: ErrInvalidAssignmentID},
		{name: "分页数量过大", limit: 101, wantError: ErrInvalidAssignmentPagination},
		{name: "分页偏移为负", offset: -1, wantError: ErrInvalidAssignmentPagination},
		{
			name: "用户已禁用",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Status = model.UserStatusDisabled
			},
			wantError: ErrUserDisabled,
		},
		{
			name: "教师不能使用学生历史接口",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
			},
			wantError: ErrSubmissionForbidden,
		},
		{
			name: "没有提交记录",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.historyErr = repository.ErrSubmissionNotFound
			},
			wantError: repository.ErrSubmissionNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			dependencies.writer.history = &repository.StudentSubmissionHistory{
				Attempts: make([]repository.SubmissionAttemptHistory, 0),
			}
			if test.change != nil {
				test.change(dependencies)
			}
			assignmentID := test.assignmentID
			if assignmentID == "" {
				assignmentID = submissionTestAssignmentID
			}

			history, err := service.GetMySubmissionHistory(
				context.Background(),
				submissionTestUserID,
				assignmentID,
				test.limit,
				test.offset,
			)
			if !errors.Is(err, test.wantError) || history != nil {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
		})
	}
}

func TestSubmissionService_ListAssignmentSubmissions(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	dependencies.userReader.user.Role = model.UserRoleTeacher
	dependencies.courseReader.course.TeacherID = submissionTestUserID
	dependencies.courseReader.course.Status = model.CourseStatusArchived
	score := "95.00"
	dependencies.writer.listResult = &repository.AssignmentSubmissionListPage{
		Items: []repository.AssignmentSubmissionListItem{
			{
				SubmissionID:        "submission-id",
				StudentID:           "student-id",
				StudentUsername:     "student_name",
				SubmissionVersion:   2,
				LatestAttemptNumber: 2,
				LatestAttemptID:     "attempt-id",
				LatestSubmittedAt:   dependencies.now,
				LatestAttemptStatus: model.SubmissionAttemptStatusGraded,
				Score:               &score,
				GradePublished:      false,
				AttachmentCount:     2,
			},
		},
		Total: 2,
	}

	page, err := service.ListAssignmentSubmissions(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		0,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if dependencies.writer.listCalls != 1 || len(page.Items) != 1 ||
		page.Items[0].StudentUsername != "student_name" ||
		page.Items[0].AttachmentCount != 2 ||
		page.Items[0].Score == nil || *page.Items[0].Score != score ||
		page.Limit != DefaultAssignmentListLimit || page.Offset != 0 ||
		page.Total != 2 || !page.HasMore {
		t.Fatal("教师提交列表结果不正确")
	}
}

func TestSubmissionService_ListAssignmentSubmissions_Permissions(
	t *testing.T,
) {
	tests := []struct {
		name string

		role string

		status string

		courseTeacherID string

		wantError error

		wantRepositoryCall bool
	}{
		{
			name:               "课程教师",
			role:               model.UserRoleTeacher,
			status:             model.UserStatusActive,
			courseTeacherID:    submissionTestUserID,
			wantRepositoryCall: true,
		},
		{
			name:               "管理员",
			role:               model.UserRoleAdmin,
			status:             model.UserStatusActive,
			courseTeacherID:    "other-teacher",
			wantRepositoryCall: true,
		},
		{
			name:            "其他教师",
			role:            model.UserRoleTeacher,
			status:          model.UserStatusActive,
			courseTeacherID: "other-teacher",
			wantError:       ErrSubmissionManagementForbidden,
		},
		{
			name:            "学生",
			role:            model.UserRoleStudent,
			status:          model.UserStatusActive,
			courseTeacherID: submissionTestUserID,
			wantError:       ErrSubmissionManagementForbidden,
		},
		{
			name:            "禁用教师",
			role:            model.UserRoleTeacher,
			status:          model.UserStatusDisabled,
			courseTeacherID: submissionTestUserID,
			wantError:       ErrUserDisabled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			dependencies.userReader.user.Role = test.role
			dependencies.userReader.user.Status = test.status
			dependencies.courseReader.course.TeacherID = test.courseTeacherID
			dependencies.writer.listResult = &repository.AssignmentSubmissionListPage{
				Items: make([]repository.AssignmentSubmissionListItem, 0),
			}

			page, err := service.ListAssignmentSubmissions(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				20,
				0,
			)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if test.wantError != nil && page != nil {
				t.Fatal("权限失败时不应返回提交列表")
			}
			if (dependencies.writer.listCalls == 1) != test.wantRepositoryCall {
				t.Fatal("提交列表仓储调用状态不正确")
			}
		})
	}
}

func TestSubmissionService_GetSubmissionAttemptsAndDetail(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	dependencies.userReader.user.Role = model.UserRoleTeacher
	score := "90.00"
	feedback := "教师完整评语"
	graderID := submissionTestUserID
	gradedAt := dependencies.now
	access := repository.ManagedSubmissionAccess{
		Submission: model.AssignmentSubmission{
			ID:                  "44444444-4444-4444-8444-444444444444",
			AssignmentID:        submissionTestAssignmentID,
			StudentID:           "55555555-5555-4555-8555-555555555555",
			LatestAttemptNumber: 1,
			Version:             1,
		},
		CourseID:         submissionTestCourseID,
		CourseTeacherID:  submissionTestUserID,
		CourseStatus:     model.CourseStatusArchived,
		AssignmentStatus: model.AssignmentStatusPublished,
	}
	attempt := model.AssignmentSubmissionAttempt{
		ID:            "66666666-6666-4666-8666-666666666666",
		SubmissionID:  access.Submission.ID,
		AttemptNumber: 1,
		Status:        model.SubmissionAttemptStatusGraded,
		SubmittedAt:   dependencies.now.Add(-time.Hour),
		Score:         &score,
		Feedback:      &feedback,
		GradedBy:      &graderID,
		GradedAt:      &gradedAt,
		Version:       2,
	}
	attachment := model.SubmissionAttachment{
		ID:               "77777777-7777-4777-8777-777777777777",
		AttemptID:        attempt.ID,
		OriginalFilename: "答案.pdf",
		ObjectKey:        "private/object/key",
		ContentType:      "application/pdf",
		SizeBytes:        12,
		SHA256:           strings.Repeat("c", 64),
	}
	dependencies.writer.managedHistory = &repository.ManagedSubmissionHistory{
		Access: access,
		Attempts: []repository.SubmissionAttemptHistory{
			{Attempt: attempt, Attachments: []model.SubmissionAttachment{attachment}},
		},
		Total: 1,
	}
	dependencies.writer.managedDetail = &repository.ManagedSubmissionAttemptDetail{
		Access:      access,
		Attempt:     attempt,
		Attachments: []model.SubmissionAttachment{attachment},
	}

	history, err := service.GetSubmissionAttempts(
		context.Background(),
		submissionTestUserID,
		access.Submission.ID,
		20,
		0,
	)
	if err != nil || len(history.Attempts) != 1 ||
		history.Attempts[0].GradedBy == nil ||
		len(history.Attempts[0].Attachments) != 1 ||
		history.Limit != 20 || history.Offset != 0 ||
		history.Total != 1 || history.HasMore {
		t.Fatalf("归档课程的管理端提交历史结果不正确：%v", err)
	}

	detail, err := service.GetSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attempt.ID,
	)
	if err != nil || detail.Attempt.Feedback == nil ||
		*detail.Attempt.Feedback != feedback ||
		len(detail.Attempt.Attachments) != 1 {
		t.Fatalf("管理端单次提交详情结果不正确：%v", err)
	}
}

func TestSubmissionService_GetManagedSubmissionQueries_Permissions(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	submissionID := "44444444-4444-4444-8444-444444444444"
	attemptID := "66666666-6666-4666-8666-666666666666"
	access := repository.ManagedSubmissionAccess{
		Submission:      model.AssignmentSubmission{ID: submissionID},
		CourseTeacherID: "other-teacher",
	}
	dependencies.writer.managedHistory = &repository.ManagedSubmissionHistory{
		Access:   access,
		Attempts: make([]repository.SubmissionAttemptHistory, 0),
	}
	dependencies.writer.managedDetail = &repository.ManagedSubmissionAttemptDetail{
		Access:      access,
		Attempt:     model.AssignmentSubmissionAttempt{ID: attemptID},
		Attachments: make([]model.SubmissionAttachment, 0),
	}

	dependencies.userReader.user.Role = model.UserRoleTeacher
	history, err := service.GetSubmissionAttempts(
		context.Background(),
		submissionTestUserID,
		submissionID,
		20,
		0,
	)
	if !errors.Is(err, ErrSubmissionManagementForbidden) || history != nil {
		t.Fatalf("其他教师不应读取提交历史：%v", err)
	}

	detail, err := service.GetSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attemptID,
	)
	if !errors.Is(err, ErrSubmissionManagementForbidden) || detail != nil {
		t.Fatalf("其他教师不应读取提交详情：%v", err)
	}

	dependencies.userReader.user.Role = model.UserRoleAdmin
	history, err = service.GetSubmissionAttempts(
		context.Background(),
		submissionTestUserID,
		submissionID,
		20,
		0,
	)
	if err != nil || history == nil {
		t.Fatalf("管理员应能读取任意课程提交历史：%v", err)
	}
}

func TestSubmissionService_GradeSubmissionAttempt(
	t *testing.T,
) {
	service, dependencies, attemptID := newSubmissionGradingServiceTestFixture()
	score := " 085.50 "
	feedback := "  完成得不错  "

	detail, err := service.GradeSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attemptID,
		GradeSubmissionAttemptInput{
			ExpectedVersion:  1,
			ScoreProvided:    true,
			Score:            &score,
			FeedbackProvided: true,
			Feedback:         &feedback,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if dependencies.writer.gradeCalls != 1 ||
		dependencies.writer.gradeInput.Score == nil ||
		*dependencies.writer.gradeInput.Score != "85.5" ||
		dependencies.writer.gradeInput.Feedback == nil ||
		*dependencies.writer.gradeInput.Feedback != "完成得不错" ||
		dependencies.writer.gradeInput.GradedBy != submissionTestUserID ||
		!dependencies.writer.gradeInput.GradedAt.Equal(dependencies.now) {
		t.Fatal("评分字段没有正确规范化或写入")
	}
	if detail == nil || detail.Attempt.Version != 2 {
		t.Fatal("评分成功没有返回更新后的提交详情")
	}
}

func TestSubmissionService_GradeSubmissionAttempt_PartialRegrade(
	t *testing.T,
) {
	service, dependencies, attemptID := newSubmissionGradingServiceTestFixture()
	oldScore := "75.00"
	publishedAt := dependencies.now.Add(-time.Minute)
	dependencies.writer.managedDetail.Attempt.Status = model.SubmissionAttemptStatusGraded
	dependencies.writer.managedDetail.Attempt.Score = &oldScore
	dependencies.writer.managedDetail.Attempt.Version = 2
	dependencies.writer.managedDetail.Attempt.GradePublishedAt = &publishedAt
	newFeedback := "  更新后的评语  "
	dependencies.writer.gradeResult.Version = 3
	dependencies.writer.gradeResult.Score = &oldScore
	dependencies.writer.gradeResult.Feedback = submissionStringPointer("更新后的评语")
	dependencies.writer.gradeResult.GradePublishedAt = nil

	_, err := service.GradeSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attemptID,
		GradeSubmissionAttemptInput{
			ExpectedVersion:  2,
			FeedbackProvided: true,
			Feedback:         &newFeedback,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if dependencies.writer.gradeInput.Score == nil ||
		*dependencies.writer.gradeInput.Score != oldScore ||
		dependencies.writer.gradeInput.Feedback == nil ||
		*dependencies.writer.gradeInput.Feedback != "更新后的评语" {
		t.Fatal("重新评分时未提供字段应保留，提供字段应覆盖")
	}
}

func TestSubmissionService_GradeSubmissionAttempt_NoMaximumFeedbackOnly(
	t *testing.T,
) {
	service, dependencies, attemptID := newSubmissionGradingServiceTestFixture()
	dependencies.writer.managedDetail.Access.AssignmentMaxScore = nil
	dependencies.writer.gradeResult.Score = nil
	feedback := "仅文字反馈"

	_, err := service.GradeSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attemptID,
		GradeSubmissionAttemptInput{
			ExpectedVersion:  1,
			FeedbackProvided: true,
			Feedback:         &feedback,
		},
	)
	if err != nil || dependencies.writer.gradeCalls != 1 {
		t.Fatalf("无满分作业应允许只填写文字反馈：%v", err)
	}
}

func TestSubmissionService_GradeSubmissionAttempt_AdminClosedAssignmentZeroScore(
	t *testing.T,
) {
	service, dependencies, attemptID := newSubmissionGradingServiceTestFixture()
	dependencies.userReader.user.Role = model.UserRoleAdmin
	dependencies.writer.managedDetail.Access.CourseTeacherID = "other-teacher"
	dependencies.writer.managedDetail.Access.AssignmentStatus = model.AssignmentStatusClosed
	zero := "0"
	dependencies.writer.gradeResult.Score = &zero

	_, err := service.GradeSubmissionAttempt(
		context.Background(),
		submissionTestUserID,
		attemptID,
		validSubmissionGradeInput(zero),
	)
	if err != nil || dependencies.writer.gradeCalls != 1 ||
		dependencies.writer.gradeInput.Score == nil ||
		*dependencies.writer.gradeInput.Score != "0" {
		t.Fatalf("管理员应能为已关闭作业评 0 分：%v", err)
	}
}

func TestSubmissionService_GradeSubmissionAttempt_Guards(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*submissionServiceTestDependencies)

		input GradeSubmissionAttemptInput

		wantError error
	}{
		{
			name:      "版本无效",
			input:     GradeSubmissionAttemptInput{ExpectedVersion: 0},
			wantError: ErrInvalidGradeVersion,
		},
		{
			name: "学生无权评分",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleStudent
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrSubmissionManagementForbidden,
		},
		{
			name: "其他教师",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.managedDetail.Access.CourseTeacherID = "other-teacher"
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrSubmissionManagementForbidden,
		},
		{
			name: "课程归档",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.managedDetail.Access.CourseStatus = model.CourseStatusArchived
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrArchivedCourseGrading,
		},
		{
			name: "作业为草稿",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.managedDetail.Access.AssignmentStatus = model.AssignmentStatusDraft
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrAssignmentNotGradable,
		},
		{
			name: "不是最新提交次数",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.managedDetail.Access.Submission.LatestAttemptNumber = 2
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrSubmissionAttemptNotLatest,
		},
		{
			name:      "版本冲突",
			input:     validSubmissionGradeInputWithVersion("80", 2),
			wantError: repository.ErrSubmissionGradeConflict,
		},
		{
			name:      "分数超过满分",
			input:     validSubmissionGradeInput("100.01"),
			wantError: ErrSubmissionScoreExceedsMax,
		},
		{
			name:      "小数位超过两位",
			input:     validSubmissionGradeInput("80.001"),
			wantError: ErrInvalidSubmissionScore,
		},
		{
			name: "有满分但分数为空",
			input: GradeSubmissionAttemptInput{
				ExpectedVersion: 1,
				ScoreProvided:   true,
			},
			wantError: ErrSubmissionScoreRequired,
		},
		{
			name: "无满分却提供分数",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.writer.managedDetail.Access.AssignmentMaxScore = nil
			},
			input:     validSubmissionGradeInput("80"),
			wantError: ErrSubmissionScoreNotAllowed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies, attemptID := newSubmissionGradingServiceTestFixture()
			if test.change != nil {
				test.change(dependencies)
			}

			detail, err := service.GradeSubmissionAttempt(
				context.Background(),
				submissionTestUserID,
				attemptID,
				test.input,
			)
			if !errors.Is(err, test.wantError) || detail != nil {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if dependencies.writer.gradeCalls != 0 {
				t.Fatal("评分校验失败时不应写数据库")
			}
		})
	}
}

func TestSubmissionService_PublishAssignmentGrades(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	dependencies.userReader.user.Role = model.UserRoleTeacher
	dependencies.courseReader.course.TeacherID = submissionTestUserID
	dependencies.writer.publishCount = 3

	count, err := service.PublishAssignmentGrades(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
	)
	if err != nil || count != 3 || dependencies.writer.publishCalls != 1 ||
		dependencies.writer.publishAssignmentID != submissionTestAssignmentID ||
		!dependencies.writer.publishedAt.Equal(dependencies.now) {
		t.Fatalf("批量发布参数或返回数量不正确：%d %v", count, err)
	}

	dependencies.userReader.user.Role = model.UserRoleAdmin
	dependencies.courseReader.course.TeacherID = "other-teacher"
	dependencies.assignmentReader.assignment.Status = model.AssignmentStatusClosed
	dependencies.writer.publishCount = 0
	count, err = service.PublishAssignmentGrades(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
	)
	if err != nil || count != 0 || dependencies.writer.publishCalls != 2 {
		t.Fatalf("管理员应能幂等发布已关闭作业成绩：%d %v", count, err)
	}
}

func TestSubmissionService_PublishAssignmentGrades_Guards(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*submissionServiceTestDependencies)

		wantError error

		wantRepositoryCall bool
	}{
		{
			name: "学生无权限",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleStudent
			},
			wantError: ErrSubmissionManagementForbidden,
		},
		{
			name: "其他教师",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
				dependencies.courseReader.course.TeacherID = "other-teacher"
			},
			wantError: ErrSubmissionManagementForbidden,
		},
		{
			name: "课程归档",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
				dependencies.courseReader.course.TeacherID = submissionTestUserID
				dependencies.courseReader.course.Status = model.CourseStatusArchived
			},
			wantError: ErrArchivedCourseGrading,
		},
		{
			name: "作业草稿",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
				dependencies.courseReader.course.TeacherID = submissionTestUserID
				dependencies.assignmentReader.assignment.Status = model.AssignmentStatusDraft
			},
			wantError: ErrAssignmentNotGradable,
		},
		{
			name: "事务期间状态变化",
			change: func(dependencies *submissionServiceTestDependencies) {
				dependencies.userReader.user.Role = model.UserRoleTeacher
				dependencies.courseReader.course.TeacherID = submissionTestUserID
				dependencies.writer.publishErr = repository.ErrGradePublicationConflict
			},
			wantError:          repository.ErrGradePublicationConflict,
			wantRepositoryCall: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			test.change(dependencies)
			count, err := service.PublishAssignmentGrades(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
			)
			if !errors.Is(err, test.wantError) || count != 0 {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if (dependencies.writer.publishCalls == 1) != test.wantRepositoryCall {
				t.Fatal("批量发布仓储调用状态不正确")
			}
		})
	}
}

func TestSubmissionService_AuthorizeAttachmentDownload(
	t *testing.T,
) {
	tests := []struct {
		name string

		role string

		userID string

		studentID string

		teacherID string
	}{
		{
			name:      "学生本人退课后仍可下载",
			role:      model.UserRoleStudent,
			userID:    submissionTestUserID,
			studentID: submissionTestUserID,
			teacherID: "teacher-id",
		},
		{
			name:      "归档课程教师仍可下载",
			role:      model.UserRoleTeacher,
			userID:    submissionTestUserID,
			studentID: "student-id",
			teacherID: submissionTestUserID,
		},
		{
			name:      "管理员下载",
			role:      model.UserRoleAdmin,
			userID:    submissionTestUserID,
			studentID: "student-id",
			teacherID: "teacher-id",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			attachmentID := "88888888-8888-4888-8888-888888888888"
			objectKey := "submissions/download/object"
			dependencies.userReader.user.ID = test.userID
			dependencies.userReader.user.Role = test.role
			accessReader := &submissionAttachmentAccessReaderFake{
				access: &repository.SubmissionAttachmentAccess{
					Attachment: model.SubmissionAttachment{
						ID:               attachmentID,
						OriginalFilename: "中文\"答案\r\n../.pdf",
						ObjectKey:        objectKey,
					},
					StudentID:       test.studentID,
					CourseTeacherID: test.teacherID,
					CourseStatus:    model.CourseStatusArchived,
				},
			}
			service.attachmentReader = accessReader
			service.downloadTTL = 5 * time.Minute
			dependencies.store.SeedObject(objectKey, []byte("file"), "application/pdf")

			download, err := service.AuthorizeAttachmentDownload(
				context.Background(),
				test.userID,
				attachmentID,
			)
			if err != nil || download == nil ||
				!strings.HasPrefix(download.URL, "https://storage.test/") {
				t.Fatalf("授权下载失败：%v", err)
			}
			calls := dependencies.store.PresignCalls()
			if len(calls) != 1 || calls[0].Expires != 5*time.Minute ||
				strings.ContainsAny(calls[0].DownloadFilename, "\r\n/\\\"") ||
				!strings.Contains(calls[0].DownloadFilename, "中文") {
				t.Fatalf("下载名清理或签名有效期不正确：%+v", calls)
			}
		})
	}
}

func TestSubmissionService_AuthorizeAttachmentDownload_Forbidden(
	t *testing.T,
) {
	tests := []struct {
		name string

		role string

		studentID string

		teacherID string
	}{
		{name: "其他学生", role: model.UserRoleStudent, studentID: "other-student", teacherID: "teacher"},
		{name: "其他教师", role: model.UserRoleTeacher, studentID: "student", teacherID: "other-teacher"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			dependencies.userReader.user.Role = test.role
			service.downloadTTL = 5 * time.Minute
			service.attachmentReader = &submissionAttachmentAccessReaderFake{
				access: &repository.SubmissionAttachmentAccess{
					Attachment: model.SubmissionAttachment{
						ID:        "88888888-8888-4888-8888-888888888888",
						ObjectKey: "private/key",
					},
					StudentID:       test.studentID,
					CourseTeacherID: test.teacherID,
				},
			}

			download, err := service.AuthorizeAttachmentDownload(
				context.Background(),
				submissionTestUserID,
				"88888888-8888-4888-8888-888888888888",
			)
			if !errors.Is(err, ErrSubmissionAttachmentDownloadForbidden) ||
				download != nil || len(dependencies.store.StatCalls()) != 0 {
				t.Fatalf("无权限用户不应接触对象存储：%v", err)
			}
		})
	}
}

func TestSubmissionService_AuthorizeAttachmentDownload_StorageErrors(
	t *testing.T,
) {
	tests := []struct {
		name string

		statError error

		presignError error

		seedObject bool

		wantError error
	}{
		{name: "对象不存在", wantError: ErrSubmissionAttachmentObjectMissing},
		{name: "对象存储不可用", statError: storage.ErrStorageUnavailable, wantError: ErrSubmissionStorageUnavailable},
		{name: "对象存储超时", statError: context.DeadlineExceeded, wantError: ErrSubmissionStorageUnavailable},
		{name: "签名服务不可用", seedObject: true, presignError: storage.ErrStorageUnavailable, wantError: ErrSubmissionStorageUnavailable},
		{name: "签名服务超时", seedObject: true, presignError: context.DeadlineExceeded, wantError: ErrSubmissionStorageUnavailable},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, dependencies := newSubmissionServiceTestFixture()
			attachmentID := "88888888-8888-4888-8888-888888888888"
			objectKey := "private/key"
			service.downloadTTL = 5 * time.Minute
			service.attachmentReader = &submissionAttachmentAccessReaderFake{
				access: &repository.SubmissionAttachmentAccess{
					Attachment: model.SubmissionAttachment{
						ID:               attachmentID,
						OriginalFilename: "answer.pdf",
						ObjectKey:        objectKey,
					},
					StudentID: submissionTestUserID,
				},
			}
			if test.seedObject {
				dependencies.store.SeedObject(objectKey, []byte("file"), "application/pdf")
			}
			if test.statError != nil {
				dependencies.store.SetStatFailure(test.statError)
			}
			if test.presignError != nil {
				dependencies.store.SetPresignFailure(test.presignError)
			}

			download, err := service.AuthorizeAttachmentDownload(
				context.Background(),
				submissionTestUserID,
				attachmentID,
			)
			if !errors.Is(err, test.wantError) || download != nil {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
		})
	}
}

func TestSubmissionService_AuthorizeAttachmentDownload_UserAndMetadataErrors(
	t *testing.T,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	attachmentID := "88888888-8888-4888-8888-888888888888"
	accessReader := &submissionAttachmentAccessReaderFake{
		err: repository.ErrSubmissionAttachmentNotFound,
	}
	service.attachmentReader = accessReader
	service.downloadTTL = 5 * time.Minute

	download, err := service.AuthorizeAttachmentDownload(
		context.Background(),
		submissionTestUserID,
		attachmentID,
	)
	if !errors.Is(err, repository.ErrSubmissionAttachmentNotFound) ||
		download != nil || accessReader.calls != 1 {
		t.Fatalf("附件元数据不存在错误不正确：%v", err)
	}

	dependencies.userReader.user.Status = model.UserStatusDisabled
	accessReader.calls = 0
	download, err = service.AuthorizeAttachmentDownload(
		context.Background(),
		submissionTestUserID,
		attachmentID,
	)
	if !errors.Is(err, ErrUserDisabled) || download != nil ||
		accessReader.calls != 0 {
		t.Fatalf("禁用用户不应查询附件授权关系：%v", err)
	}
}

func TestSubmissionPageHasMore(
	t *testing.T,
) {
	tests := []struct {
		name string

		offset int

		pageSize int

		total int64

		want bool
	}{
		{name: "第一页后还有数据", offset: 0, pageSize: 2, total: 3, want: true},
		{name: "刚好最后一页", offset: 1, pageSize: 2, total: 3},
		{name: "偏移超过总数", offset: 10, pageSize: 0, total: 3},
		{name: "空结果", offset: 0, pageSize: 0, total: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := submissionPageHasMore(
				test.offset,
				test.pageSize,
				test.total,
			); got != test.want {
				t.Fatalf("预期 has_more=%t，实际为 %t", test.want, got)
			}
		})
	}
}

func newSubmissionGradingServiceTestFixture() (
	*SubmissionService,
	*submissionServiceTestDependencies,
	string,
) {
	service, dependencies := newSubmissionServiceTestFixture()
	attemptID := "66666666-6666-4666-8666-666666666666"
	submissionID := "44444444-4444-4444-8444-444444444444"
	maxScore := "100.00"
	dependencies.userReader.user.Role = model.UserRoleTeacher
	dependencies.writer.managedDetail = &repository.ManagedSubmissionAttemptDetail{
		Access: repository.ManagedSubmissionAccess{
			Submission: model.AssignmentSubmission{
				ID:                  submissionID,
				AssignmentID:        submissionTestAssignmentID,
				StudentID:           "55555555-5555-4555-8555-555555555555",
				LatestAttemptNumber: 1,
				Version:             1,
			},
			CourseID:           submissionTestCourseID,
			CourseTeacherID:    submissionTestUserID,
			CourseStatus:       model.CourseStatusPublished,
			AssignmentStatus:   model.AssignmentStatusPublished,
			AssignmentMaxScore: &maxScore,
		},
		Attempt: model.AssignmentSubmissionAttempt{
			ID:            attemptID,
			SubmissionID:  submissionID,
			AttemptNumber: 1,
			Status:        model.SubmissionAttemptStatusSubmitted,
			SubmittedAt:   dependencies.now.Add(-time.Hour),
			Version:       1,
		},
		Attachments: make([]model.SubmissionAttachment, 0),
	}
	dependencies.writer.gradeResult = &model.AssignmentSubmissionAttempt{
		ID:            attemptID,
		SubmissionID:  submissionID,
		AttemptNumber: 1,
		Status:        model.SubmissionAttemptStatusGraded,
		SubmittedAt:   dependencies.now.Add(-time.Hour),
		Score:         submissionStringPointer("85.50"),
		Feedback:      submissionStringPointer("完成得不错"),
		GradedBy:      submissionStringPointer(submissionTestUserID),
		GradedAt:      &dependencies.now,
		Version:       2,
	}

	return service, dependencies, attemptID
}

func validSubmissionGradeInput(score string) GradeSubmissionAttemptInput {
	return validSubmissionGradeInputWithVersion(score, 1)
}

func validSubmissionGradeInputWithVersion(
	score string,
	version int,
) GradeSubmissionAttemptInput {
	return GradeSubmissionAttemptInput{
		ExpectedVersion: version,
		ScoreProvided:   true,
		Score:           &score,
	}
}

func TestSubmissionService_SubmitAssignment_UploadAndCleanupFailures(
	t *testing.T,
) {
	fileOne := newSubmissionTestFile(
		"one.pdf",
		"application/pdf",
		[]byte("%PDF-1.7\none"),
	)
	fileTwo := newSubmissionTestFile(
		"two.pdf",
		"application/pdf",
		[]byte("%PDF-1.7\ntwo"),
	)

	t.Run("first_upload_failure", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		dependencies.store.FailPutAt(1, storage.ErrStorageUnavailable)

		created, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{Files: []SubmissionFileInput{fileOne}},
		)
		if !errors.Is(err, ErrSubmissionStorageUnavailable) || created != nil {
			t.Fatalf("首次上传失败结果不正确：%v", err)
		}
		if len(dependencies.store.DeleteCalls()) != 1 || dependencies.writer.calls != 0 {
			t.Fatal("首次上传状态不确定时应补偿删除预定对象键")
		}
	})

	t.Run("upload_timeout", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		dependencies.store.FailPutAt(1, context.DeadlineExceeded)

		created, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{Files: []SubmissionFileInput{fileOne}},
		)
		if !errors.Is(err, ErrSubmissionStorageUnavailable) || created != nil {
			t.Fatalf("对象存储超时应转换为暂时不可用：%v", err)
		}
	})

	t.Run("second_upload_failure", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		dependencies.store.FailPutAt(2, storage.ErrStorageUnavailable)

		_, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{Files: []SubmissionFileInput{fileOne, fileTwo}},
		)
		if !errors.Is(err, ErrSubmissionStorageUnavailable) {
			t.Fatalf("第二个附件上传失败结果不正确：%v", err)
		}
		if len(dependencies.store.DeleteCalls()) != 2 || dependencies.writer.calls != 0 {
			t.Fatal("中途上传失败时应删除成功对象和状态不确定对象")
		}
	})

	t.Run("repository_conflict", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		dependencies.writer.err = repository.ErrSubmissionVersionConflict

		_, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{Files: []SubmissionFileInput{fileOne, fileTwo}},
		)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatalf("数据库冲突错误没有保留：%v", err)
		}
		if len(dependencies.store.DeleteCalls()) != 2 {
			t.Fatal("数据库失败时应删除全部已上传对象")
		}
	})

	t.Run("cleanup_failure", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		dependencies.writer.err = repository.ErrSubmissionVersionConflict
		dependencies.store.SetDeleteFailure(storage.ErrStorageUnavailable)

		_, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{Files: []SubmissionFileInput{fileOne}},
		)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) ||
			!errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatalf("补偿失败应同时保留主错误和清理错误：%v", err)
		}
	})
}

func TestSubmissionService_SubmitAssignment_FileOpenAndSizeErrors(
	t *testing.T,
) {
	t.Run("open_failure", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		openFailure := errors.New("open failed")

		_, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{
				Files: []SubmissionFileInput{
					{
						OriginalFilename:    "answer.pdf",
						DeclaredContentType: "application/pdf",
						SizeBytes:           10,
						Open: func() (io.ReadCloser, error) {
							return nil, openFailure
						},
					},
				},
			},
		)
		if !errors.Is(err, ErrSubmissionFileOpen) || dependencies.writer.calls != 0 {
			t.Fatalf("文件打开失败结果不正确：%v", err)
		}
	})

	t.Run("declared_size_larger_than_stream", func(t *testing.T) {
		service, dependencies := newSubmissionServiceTestFixture()
		data := []byte("%PDF")

		_, err := service.SubmitAssignment(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentInput{
				Files: []SubmissionFileInput{
					{
						OriginalFilename:    "answer.pdf",
						DeclaredContentType: "application/pdf",
						SizeBytes:           int64(len(data) + 1),
						Open: func() (io.ReadCloser, error) {
							return io.NopCloser(bytes.NewReader(data)), nil
						},
					},
				},
			},
		)
		if !errors.Is(err, ErrSubmissionFileSizeMismatch) || dependencies.writer.calls != 0 {
			t.Fatalf("文件大小不匹配结果不正确：%v", err)
		}
	})
}

type submissionServiceTestDependencies struct {
	now time.Time

	userReader *submissionUserReaderFake

	assignmentReader *submissionAssignmentReaderFake

	courseReader *submissionCourseReaderFake

	enrollmentChecker *submissionEnrollmentCheckerFake

	writer *submissionAttemptWriterFake

	store *storagetest.FakeObjectStorage
}

func newSubmissionServiceTestFixture() (
	*SubmissionService,
	*submissionServiceTestDependencies,
) {
	now := time.Date(2026, time.September, 5, 12, 0, 0, 0, time.UTC)
	dueAt := now.Add(time.Hour)
	dependencies := &submissionServiceTestDependencies{
		now: now,
		userReader: &submissionUserReaderFake{
			user: &model.User{
				ID:     submissionTestUserID,
				Role:   model.UserRoleStudent,
				Status: model.UserStatusActive,
			},
		},
		assignmentReader: &submissionAssignmentReaderFake{
			assignment: &model.Assignment{
				ID:       submissionTestAssignmentID,
				CourseID: submissionTestCourseID,
				Status:   model.AssignmentStatusPublished,
				DueAt:    &dueAt,
			},
		},
		courseReader: &submissionCourseReaderFake{
			course: &model.Course{
				ID:     submissionTestCourseID,
				Status: model.CourseStatusPublished,
			},
		},
		enrollmentChecker: &submissionEnrollmentCheckerFake{exists: true},
		writer:            &submissionAttemptWriterFake{},
		store:             storagetest.NewFakeObjectStorage(),
	}

	service := NewSubmissionService(
		dependencies.userReader,
		dependencies.assignmentReader,
		dependencies.courseReader,
		dependencies.enrollmentChecker,
		dependencies.writer,
		dependencies.store,
	)
	service.now = func() time.Time { return now }
	randomData := make([]byte, 256)
	for i := range randomData {
		randomData[i] = byte(i)
	}
	service.randomReader = bytes.NewReader(randomData)

	return service, dependencies
}

type submissionUserReaderFake struct {
	user *model.User

	err error
}

func (f *submissionUserReaderFake) GetByID(
	_ context.Context,
	_ string,
) (*model.User, error) {
	return f.user, f.err
}

type submissionAssignmentReaderFake struct {
	assignment *model.Assignment

	err error
}

func (f *submissionAssignmentReaderFake) GetByID(
	_ context.Context,
	_ string,
) (*model.Assignment, error) {
	return f.assignment, f.err
}

type submissionCourseReaderFake struct {
	course *model.Course

	err error
}

func (f *submissionCourseReaderFake) GetByID(
	_ context.Context,
	_ string,
) (*model.Course, error) {
	return f.course, f.err
}

type submissionEnrollmentCheckerFake struct {
	exists bool

	err error

	calls int
}

type submissionAttachmentAccessReaderFake struct {
	access *repository.SubmissionAttachmentAccess

	err error

	calls int
}

func (f *submissionAttachmentAccessReaderFake) GetWithAccessByID(
	_ context.Context,
	_ string,
) (*repository.SubmissionAttachmentAccess, error) {
	f.calls++
	return f.access, f.err
}

func (f *submissionEnrollmentCheckerFake) HasActiveEnrollment(
	_ context.Context,
	_ string,
	_ string,
) (bool, error) {
	f.calls++
	return f.exists, f.err
}

type submissionAttemptWriterFake struct {
	lastInput repository.CreateSubmissionAttemptInput

	calls int

	err error

	history *repository.StudentSubmissionHistory

	historyErr error

	historyCalls int

	historyLimit int

	historyOffset int

	listResult *repository.AssignmentSubmissionListPage

	listErr error

	listCalls int

	managedHistory *repository.ManagedSubmissionHistory

	managedHistoryErr error

	managedHistoryCalls int

	managedDetail *repository.ManagedSubmissionAttemptDetail

	managedDetailErr error

	managedDetailCalls int

	gradeResult *model.AssignmentSubmissionAttempt

	gradeErr error

	gradeCalls int

	gradeInput repository.GradeSubmissionAttemptInput

	publishCount int64

	publishErr error

	publishCalls int

	publishAssignmentID string

	publishedAt time.Time

	// idempotent 模拟幂等仓储的请求编号表：按请求编号保存指纹与提交结果，
	// 让重放、冲突和并发落败三条路径都能用确定性数据复现。
	idempotent submissionIdempotentStoreFake
}

func (f *submissionAttemptWriterFake) CreateAttempt(
	_ context.Context,
	input repository.CreateSubmissionAttemptInput,
) (*repository.CreatedSubmissionAttempt, error) {
	f.calls++
	f.lastInput = input
	if f.err != nil {
		return nil, f.err
	}

	attachments := make([]model.SubmissionAttachment, 0, len(input.Attachments))
	for index, attachmentInput := range input.Attachments {
		attachments = append(
			attachments,
			model.SubmissionAttachment{
				ID:               string(rune('1' + index)),
				AttemptID:        "attempt-id",
				OriginalFilename: attachmentInput.OriginalFilename,
				ObjectKey:        attachmentInput.ObjectKey,
				ContentType:      attachmentInput.ContentType,
				SizeBytes:        attachmentInput.SizeBytes,
				SHA256:           attachmentInput.SHA256,
			},
		)
	}

	return &repository.CreatedSubmissionAttempt{
		Submission: model.AssignmentSubmission{
			ID:                  "submission-id",
			AssignmentID:        input.AssignmentID,
			StudentID:           input.StudentID,
			LatestAttemptNumber: input.ExpectedSubmissionVersion + 1,
			Version:             input.ExpectedSubmissionVersion + 1,
		},
		Attempt: model.AssignmentSubmissionAttempt{
			ID:            "attempt-id",
			SubmissionID:  "submission-id",
			AttemptNumber: input.ExpectedSubmissionVersion + 1,
			Content:       input.Content,
			Status:        model.SubmissionAttemptStatusSubmitted,
			SubmittedAt:   input.SubmittedAt,
			Version:       1,
		},
		Attachments: attachments,
	}, nil
}

func (f *submissionAttemptWriterFake) GetStudentHistory(
	_ context.Context,
	_ string,
	_ string,
	limit int,
	offset int,
) (*repository.StudentSubmissionHistory, error) {
	f.historyCalls++
	f.historyLimit = limit
	f.historyOffset = offset
	return f.history, f.historyErr
}

func (f *submissionAttemptWriterFake) ListByAssignment(
	_ context.Context,
	_ string,
	_ int,
	_ int,
) (*repository.AssignmentSubmissionListPage, error) {
	f.listCalls++
	return f.listResult, f.listErr
}

func (f *submissionAttemptWriterFake) GetManagedHistory(
	_ context.Context,
	_ string,
	_ int,
	_ int,
) (*repository.ManagedSubmissionHistory, error) {
	f.managedHistoryCalls++
	return f.managedHistory, f.managedHistoryErr
}

func (f *submissionAttemptWriterFake) GetManagedAttemptDetail(
	_ context.Context,
	_ string,
) (*repository.ManagedSubmissionAttemptDetail, error) {
	f.managedDetailCalls++
	return f.managedDetail, f.managedDetailErr
}

func (f *submissionAttemptWriterFake) GradeAttempt(
	_ context.Context,
	input repository.GradeSubmissionAttemptInput,
) (*model.AssignmentSubmissionAttempt, error) {
	f.gradeCalls++
	f.gradeInput = input
	return f.gradeResult, f.gradeErr
}

func (f *submissionAttemptWriterFake) PublishGrades(
	_ context.Context,
	assignmentID string,
	publishedAt time.Time,
) (int64, error) {
	f.publishCalls++
	f.publishAssignmentID = assignmentID
	f.publishedAt = publishedAt
	return f.publishCount, f.publishErr
}

func (f *submissionAttemptWriterFake) CreateAttemptIdempotent(
	_ context.Context,
	input repository.CreateIdempotentSubmissionAttemptInput,
) (*repository.SubmissionRequestResult, error) {
	return f.idempotent.create(input)
}

func (f *submissionAttemptWriterFake) GetRequestResult(
	_ context.Context,
	_ string,
	_ string,
	requestID string,
) (*repository.SubmissionRequestResult, error) {
	return f.idempotent.get(requestID)
}

// submissionIdempotentStoreFake 模拟幂等仓储的请求编号表。
//
// 它按请求编号保存指纹与提交结果：同编号同指纹返回已保存结果并标记为重放，
// 同编号不同指纹返回冲突，没有记录返回请求编号不存在。createHook 让并发用例
// 在进入创建分支时用通道对齐两个请求，从而确定性地固定赢家与落败者。
type submissionIdempotentStoreFake struct {
	mutex sync.Mutex

	results map[string]*repository.SubmissionRequestResult

	getErr error

	createErr error

	getCalls int

	createCalls int

	createInputs []repository.CreateIdempotentSubmissionAttemptInput

	createHook func(call int)
}

// ensure 初始化请求编号表，调用方必须已经持有互斥锁。
func (f *submissionIdempotentStoreFake) ensure() {
	if f.results == nil {
		f.results = make(map[string]*repository.SubmissionRequestResult)
	}
}

func (f *submissionIdempotentStoreFake) get(
	requestID string,
) (*repository.SubmissionRequestResult, error) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}

	f.ensure()

	stored, exists := f.results[requestID]
	if !exists {
		return nil, repository.ErrSubmissionRequestNotFound
	}

	replayed := *stored
	replayed.Replayed = true

	return &replayed, nil
}

func (f *submissionIdempotentStoreFake) create(
	input repository.CreateIdempotentSubmissionAttemptInput,
) (*repository.SubmissionRequestResult, error) {
	f.mutex.Lock()
	f.createCalls++
	callIndex := f.createCalls
	f.createInputs = append(f.createInputs, input)
	hook := f.createHook
	createErr := f.createErr
	f.mutex.Unlock()

	if hook != nil {
		hook(callIndex)
	}

	f.mutex.Lock()
	defer f.mutex.Unlock()

	if createErr != nil {
		return nil, createErr
	}

	f.ensure()

	if stored, exists := f.results[input.RequestID]; exists {
		if !bytes.Equal(
			stored.Request.RequestFingerprint,
			input.RequestFingerprint,
		) {
			return nil, repository.ErrSubmissionRequestConflict
		}

		replayed := *stored
		replayed.Replayed = true

		return &replayed, nil
	}

	result := submissionIdempotentResult(input)
	f.results[input.RequestID] = result

	return result, nil
}

// seed 预置一个请求编号的提交结果，用来复现重放和上传前冲突。
func (f *submissionIdempotentStoreFake) seed(
	requestID string,
	result *repository.SubmissionRequestResult,
) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.ensure()
	f.results[requestID] = result
}

// callCounts 返回查询与创建两个入口的调用次数。
func (f *submissionIdempotentStoreFake) callCounts() (int, int) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.getCalls, f.createCalls
}

// inputSnapshots 返回创建入口收到的全部输入副本。
func (f *submissionIdempotentStoreFake) inputSnapshots() []repository.CreateIdempotentSubmissionAttemptInput {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return append(
		[]repository.CreateIdempotentSubmissionAttemptInput(nil),
		f.createInputs...,
	)
}

// submissionIdempotentResult 按创建输入构造一次新提交结果。
// 附件元数据与真实仓储一致：对象键、摘要和字节数都来自上传阶段。
func submissionIdempotentResult(
	input repository.CreateIdempotentSubmissionAttemptInput,
) *repository.SubmissionRequestResult {
	attachments := make(
		[]model.SubmissionAttachment,
		0,
		len(input.Attachments),
	)
	for index, attachmentInput := range input.Attachments {
		attachments = append(
			attachments,
			model.SubmissionAttachment{
				ID:               string(rune('1' + index)),
				AttemptID:        "attempt-id",
				OriginalFilename: attachmentInput.OriginalFilename,
				ObjectKey:        attachmentInput.ObjectKey,
				ContentType:      attachmentInput.ContentType,
				SizeBytes:        attachmentInput.SizeBytes,
				SHA256:           attachmentInput.SHA256,
			},
		)
	}

	return &repository.SubmissionRequestResult{
		Request: model.AssignmentSubmissionRequest{
			RequestID:          input.RequestID,
			RequestFingerprint: input.RequestFingerprint,
			AttemptID:          "attempt-id",
			CreatedAt:          input.SubmittedAt,
		},
		Submission: model.AssignmentSubmission{
			ID:                  "submission-id",
			AssignmentID:        input.AssignmentID,
			StudentID:           input.StudentID,
			LatestAttemptNumber: input.ExpectedSubmissionVersion + 1,
			Version:             input.ExpectedSubmissionVersion + 1,
		},
		Attempt: model.AssignmentSubmissionAttempt{
			ID:            "attempt-id",
			SubmissionID:  "submission-id",
			AttemptNumber: input.ExpectedSubmissionVersion + 1,
			Content:       input.Content,
			Status:        model.SubmissionAttemptStatusSubmitted,
			SubmittedAt:   input.SubmittedAt,
			Version:       1,
		},
		Attachments: attachments,
		Replayed:    false,
	}
}

// submissionAttachmentReferenceReaderFake 记录附件引用检查调用。
//
// referenced 里的对象键视为仍被提交附件引用，检查失败时所有键都不允许删除。
// 它带互斥锁，可以被并发用例共享。
type submissionAttachmentReferenceReaderFake struct {
	mutex sync.Mutex

	referenced map[string]bool

	checkErr error

	calls []string
}

func newSubmissionAttachmentReferenceReaderFake() *submissionAttachmentReferenceReaderFake {
	return &submissionAttachmentReferenceReaderFake{
		referenced: make(map[string]bool),
	}
}

func (f *submissionAttachmentReferenceReaderFake) ExistsByObjectKey(
	_ context.Context,
	objectKey string,
) (bool, error) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls = append(f.calls, objectKey)
	if f.checkErr != nil {
		return false, f.checkErr
	}

	return f.referenced[objectKey], nil
}

// markReferenced 把一个对象键标记为仍被提交附件引用。
func (f *submissionAttachmentReferenceReaderFake) markReferenced(
	objectKey string,
) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.referenced[objectKey] = true
}

// callKeys 返回引用检查调用过的对象键副本。
func (f *submissionAttachmentReferenceReaderFake) callKeys() []string {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return append([]string(nil), f.calls...)
}

// submissionIdempotentTestFixture 在基础夹具上补齐幂等提交需要的依赖。
type submissionIdempotentTestFixture struct {
	service *SubmissionService

	dependencies *submissionServiceTestDependencies

	referenceReader *submissionAttachmentReferenceReaderFake
}

// newSubmissionIdempotentTestFixture 构建带安全清理依赖的幂等提交夹具。
// 传入 false 表示故意不注入附件引用检查依赖，用来验证缺少依赖时的失败路径。
func newSubmissionIdempotentTestFixture(
	withReferenceReader bool,
) *submissionIdempotentTestFixture {
	service, dependencies := newSubmissionServiceTestFixture()
	fixture := &submissionIdempotentTestFixture{
		service:      service,
		dependencies: dependencies,
	}

	if withReferenceReader {
		fixture.referenceReader = newSubmissionAttachmentReferenceReaderFake()
		service.attachmentReferenceReader = fixture.referenceReader
	}

	return fixture
}

// submissionCountingFile 提供带打开次数记录和逐次内容变化的附件输入。
//
// 第 n 次打开返回第 n 份内容，内容用尽后重复最后一份：这样既能记录打开次数，
// 也能复现两次读取之间文件被改写的情况。
type submissionCountingFile struct {
	mutex sync.Mutex

	filename string

	contentType string

	contents [][]byte

	openCalls int
}

func newSubmissionCountingFile(
	filename string,
	contentType string,
	contents ...[]byte,
) *submissionCountingFile {
	return &submissionCountingFile{
		filename:    filename,
		contentType: contentType,
		contents:    contents,
	}
}

func (f *submissionCountingFile) input() SubmissionFileInput {
	return SubmissionFileInput{
		OriginalFilename:    f.filename,
		DeclaredContentType: f.contentType,
		SizeBytes:           int64(len(f.contents[0])),
		Open: func() (io.ReadCloser, error) {
			f.mutex.Lock()
			index := f.openCalls
			f.openCalls++
			f.mutex.Unlock()

			if index >= len(f.contents) {
				index = len(f.contents) - 1
			}

			return io.NopCloser(bytes.NewReader(f.contents[index])), nil
		},
	}
}

// openCount 返回文件被打开的次数。
func (f *submissionCountingFile) openCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.openCalls
}

// errSubmissionTestStreamEnd 是测试流在超过声明字节数后返回的错误。
// 它出现在结果里就说明服务没有在读满声明字节数加一之后停下来。
var errSubmissionTestStreamEnd = errors.New("测试流不应该被继续读取")

// submissionEndlessReader 先按声明字节数多产出一个字节，再被读取就报错。
// 它用来证明附件读取有固定上界，不会被无界流拖住。
type submissionEndlessReader struct {
	produced int64

	limit int64
}

func (r *submissionEndlessReader) Read(buffer []byte) (int, error) {
	if r.produced >= r.limit {
		return 0, errSubmissionTestStreamEnd
	}

	remaining := r.limit - r.produced
	size := int64(len(buffer))
	if size > remaining {
		size = remaining
	}

	for index := int64(0); index < size; index++ {
		buffer[index] = 'x'
	}
	r.produced += size

	return int(size), nil
}

func (r *submissionEndlessReader) Close() error {
	return nil
}

// submissionLockedRandomSource 是带互斥锁的确定性随机源。
// 并发用例共享它生成不同对象键，避免共享读取器造成数据竞争。
type submissionLockedRandomSource struct {
	mutex sync.Mutex

	next byte
}

func (s *submissionLockedRandomSource) Read(buffer []byte) (int, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	for index := range buffer {
		buffer[index] = s.next
	}
	s.next++

	return len(buffer), nil
}

func newSubmissionTestFile(
	filename string,
	contentType string,
	data []byte,
) SubmissionFileInput {
	return SubmissionFileInput{
		OriginalFilename:    filename,
		DeclaredContentType: contentType,
		SizeBytes:           int64(len(data)),
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		},
	}
}

// submissionTestFingerprint 构造一个 32 字节的测试指纹。
func submissionTestFingerprint(fill byte) []byte {
	fingerprint := make([]byte, 32)
	for index := range fingerprint {
		fingerprint[index] = fill
	}

	return fingerprint
}

// TestSubmissionService_SubmitAssignmentIdempotent_Guards 验证校验和权限失败时
// 既不查询幂等结果，也不打开文件、不上传对象。
func TestSubmissionService_SubmitAssignmentIdempotent_Guards(t *testing.T) {
	userFailure := errors.New("用户查询失败")
	assignmentFailure := errors.New("作业查询失败")
	courseFailure := errors.New("课程查询失败")
	enrollmentFailure := errors.New("选课关系查询失败")
	content := "有效答案"
	fileData := []byte("%PDF-1.7\nguard")

	tests := []struct {
		name string

		change func(*submissionIdempotentTestFixture, *SubmitAssignmentIdempotentInput)

		userID string

		assignmentID string

		// noFiles 表示该用例故意不传附件（空提交）。
		noFiles bool

		files []*submissionCountingFile

		wantError error
	}{
		{
			name:         "作业编号无效",
			assignmentID: "invalid",
			wantError:    ErrInvalidAssignmentID,
		},
		{
			name: "请求编号为空",
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.RequestID = ""
			},
			wantError: ErrInvalidSubmissionRequestID,
		},
		{
			name: "请求编号只有空白字符",
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.RequestID = " \t "
			},
			wantError: ErrInvalidSubmissionRequestID,
		},
		{
			name: "期望版本为负",
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.ExpectedSubmissionVersion = -1
			},
			wantError: ErrInvalidSubmissionVersion,
		},
		{
			name: "期望版本超出上限",
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.ExpectedSubmissionVersion = 2147483647
			},
			wantError: ErrInvalidSubmissionVersion,
		},
		{
			name: "用户不存在",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.userReader.err = userFailure
			},
			wantError: userFailure,
		},
		{
			name: "用户已禁用",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.userReader.user.Status =
					model.UserStatusDisabled
			},
			wantError: ErrUserDisabled,
		},
		{
			name: "教师不能提交",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.userReader.user.Role =
					model.UserRoleTeacher
			},
			wantError: ErrSubmissionForbidden,
		},
		{
			name: "作业不存在",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.assignmentReader.err = assignmentFailure
			},
			wantError: assignmentFailure,
		},
		{
			name: "课程不存在",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.courseReader.err = courseFailure
			},
			wantError: courseFailure,
		},
		{
			name: "没有有效选课",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.enrollmentChecker.exists = false
			},
			wantError: repository.ErrActiveEnrollmentRequired,
		},
		{
			name: "选课查询失败",
			change: func(fixture *submissionIdempotentTestFixture, _ *SubmitAssignmentIdempotentInput) {
				fixture.dependencies.enrollmentChecker.err = enrollmentFailure
			},
			wantError: enrollmentFailure,
		},
		{
			name: "空提交",
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				blank := "   "
				input.Content = &blank
			},
			noFiles:   true,
			wantError: ErrEmptySubmission,
		},
		{
			name: "附件数量超限",
			files: []*submissionCountingFile{
				newSubmissionCountingFile("one.pdf", "application/pdf", fileData),
				newSubmissionCountingFile("two.pdf", "application/pdf", fileData),
				newSubmissionCountingFile("three.pdf", "application/pdf", fileData),
				newSubmissionCountingFile("four.pdf", "application/pdf", fileData),
				newSubmissionCountingFile("five.pdf", "application/pdf", fileData),
				newSubmissionCountingFile("six.pdf", "application/pdf", fileData),
			},
			wantError: ErrTooManySubmissionFiles,
		},
		{
			name: "附件文件名非法",
			files: []*submissionCountingFile{
				newSubmissionCountingFile("../答案.pdf", "application/pdf", fileData),
			},
			wantError: ErrInvalidSubmissionFilename,
		},
		{
			name: "附件声明大小超过上限",
			files: []*submissionCountingFile{
				newSubmissionCountingFile("答案.pdf", "application/pdf", fileData),
			},
			wantError: ErrSubmissionFileTooLarge,
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.Files[0].SizeBytes = MaxSubmissionFileSize + 1
			},
		},
		{
			name: "附件缺少打开函数",
			files: []*submissionCountingFile{
				newSubmissionCountingFile("答案.pdf", "application/pdf", fileData),
			},
			wantError: ErrSubmissionFileOpen,
			change: func(_ *submissionIdempotentTestFixture, input *SubmitAssignmentIdempotentInput) {
				input.Files[0].Open = nil
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			fixture := newSubmissionIdempotentTestFixture(true)

			files := test.files
			if len(files) == 0 {
				files = []*submissionCountingFile{
					newSubmissionCountingFile(
						"答案.pdf",
						"application/pdf",
						fileData,
					),
				}
			}

			input := SubmitAssignmentIdempotentInput{
				RequestID:                 "77000000-0000-4000-8000-000000000001",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
			}
			if !test.noFiles {
				for _, file := range files {
					input.Files = append(input.Files, file.input())
				}
			}
			if test.change != nil {
				test.change(fixture, &input)
			}

			userID := test.userID
			if userID == "" {
				userID = submissionTestUserID
			}
			assignmentID := test.assignmentID
			if assignmentID == "" {
				assignmentID = submissionTestAssignmentID
			}

			result, err := fixture.service.SubmitAssignmentIdempotent(
				context.Background(),
				userID,
				assignmentID,
				input,
			)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if result != nil {
				t.Fatal("校验失败时不应返回提交结果")
			}

			getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
			if getCalls != 0 || createCalls != 0 {
				t.Fatal("校验失败时不应查询或写入幂等仓储")
			}
			if len(fixture.dependencies.store.PutCalls()) != 0 {
				t.Fatal("校验失败时不应上传对象")
			}
			for _, file := range files {
				if file.openCount() != 0 {
					t.Fatal("校验失败时不应打开附件")
				}
			}
		})
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_SafetyDependency 验证附件引用
// 检查依赖只对带附件的提交必需：纯文本提交不依赖它，带附件提交缺它时必须在
// 打开文件、生成对象键和上传之前失败。
func TestSubmissionService_SubmitAssignmentIdempotent_SafetyDependency(
	t *testing.T,
) {
	t.Run("纯文本提交在缺少引用检查依赖时成功", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(false)
		content := "只包含文本的答案"

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 "78000000-0000-4000-8000-000000000001",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
			},
		)
		if err != nil || result == nil {
			t.Fatalf("纯文本提交不依赖附件引用检查：%v", err)
		}
		if result.Replayed {
			t.Fatal("首次文本提交不应标记为重放")
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("纯文本提交不应访问对象存储")
		}

		getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
		if getCalls != 1 || createCalls != 1 {
			t.Fatalf(
				"纯文本提交应正常走幂等入口：查询 %d 次，创建 %d 次",
				getCalls,
				createCalls,
			)
		}
	})

	t.Run("带附件提交在缺少依赖时打开文件之前失败", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(false)
		content := "带附件的答案"
		file := newSubmissionCountingFile(
			"answer.pdf",
			"application/pdf",
			[]byte("%PDF-1.7\nsafety"),
		)

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 "78000000-0000-4000-8000-000000000002",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				Files:                     []SubmissionFileInput{file.input()},
			},
		)
		if !errors.Is(err, ErrSubmissionSafetyUnavailable) || result != nil {
			t.Fatalf("缺少安全依赖时必须在打开文件前失败：%v", err)
		}
		if file.openCount() != 0 {
			t.Fatal("缺少安全依赖时不得打开附件")
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("缺少安全依赖时不得上传对象")
		}

		getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
		if getCalls != 0 || createCalls != 0 {
			t.Fatal("缺少安全依赖时不得查询或写入幂等仓储")
		}
	})
}

// TestSubmissionService_SubmitAssignmentIdempotent_RequestIDBoundary 验证业务层的
// 请求编号只拒绝空串和纯空白串：完整编号格式属于任务 11 的 HTTP 入口校验。
func TestSubmissionService_SubmitAssignmentIdempotent_RequestIDBoundary(
	t *testing.T,
) {
	fixture := newSubmissionIdempotentTestFixture(true)
	content := "非 UUID 请求编号"

	result, err := fixture.service.SubmitAssignmentIdempotent(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		SubmitAssignmentIdempotentInput{
			RequestID:                 "not-a-uuid",
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
		},
	)
	if err != nil || result == nil {
		t.Fatalf("非空请求编号在业务层必须被接受：%v", err)
	}
	if result.Replayed {
		t.Fatal("首次提交不应标记为重放")
	}

	inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
	if len(inputs) != 1 || inputs[0].RequestID != "not-a-uuid" {
		t.Fatal("仓储必须原样收到业务层传入的请求编号")
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_ReplayShortCircuit 验证同编号
// 同指纹的重放在读文件之后、上传之前短路返回原结果。
func TestSubmissionService_SubmitAssignmentIdempotent_ReplayShortCircuit(
	t *testing.T,
) {
	t.Run("带附件的重放", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		content := "重放答案"
		requestID := "79000000-0000-4000-8000-000000000001"
		file := newSubmissionCountingFile(
			"answer.pdf",
			"application/pdf",
			[]byte("%PDF-1.7\nreplay"),
		)
		input := SubmitAssignmentIdempotentInput{
			RequestID:                 requestID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			Files:                     []SubmissionFileInput{file.input()},
		}

		first, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			input,
		)
		if err != nil || first == nil || first.Replayed {
			t.Fatalf("首次提交应成功且不标记重放：%v", err)
		}
		if file.openCount() != 2 {
			t.Fatalf("新请求应打开文件两次：预检读取与上传读取，实际 %d 次", file.openCount())
		}
		if len(fixture.dependencies.store.PutCalls()) != 1 {
			t.Fatal("新请求应上传一次")
		}

		second, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			input,
		)
		if err != nil || second == nil || !second.Replayed {
			t.Fatalf("同编号同指纹必须返回原结果并标记重放：%v", err)
		}
		if second.Attempt.ID != first.Attempt.ID ||
			second.Submission.Version != first.Submission.Version {
			t.Fatal("重放必须返回原结果")
		}
		if file.openCount() != 3 {
			t.Fatalf("上传前命中的重放只应再读一次文件，实际 %d 次", file.openCount())
		}
		if len(fixture.dependencies.store.PutCalls()) != 1 {
			t.Fatal("上传前命中的重放不得再次上传")
		}

		getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
		if getCalls != 2 || createCalls != 1 {
			t.Fatalf(
				"重放不得创建新的提交尝试：查询 %d 次，创建 %d 次",
				getCalls,
				createCalls,
			)
		}
		if len(fixture.referenceReader.callKeys()) != 0 {
			t.Fatal("没有上传对象的重放不需要引用检查")
		}
	})

	t.Run("纯文本提交与重放", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		content := "只包含文本的答案"
		input := SubmitAssignmentIdempotentInput{
			RequestID:                 "79000000-0000-4000-8000-000000000002",
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
		}

		first, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			input,
		)
		if err != nil || first == nil || first.Replayed {
			t.Fatalf("首次文本提交应成功：%v", err)
		}

		second, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			input,
		)
		if err != nil || second == nil || !second.Replayed {
			t.Fatalf("文本提交同样支持重放：%v", err)
		}
		if second.Attempt.ID != first.Attempt.ID {
			t.Fatal("文本重放必须返回原结果")
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("文本提交不依赖对象存储")
		}
	})
}

// TestSubmissionService_SubmitAssignmentIdempotent_ReplayIgnoresWindow 验证合法
// 历史重放不会被截止时间、作业关闭、课程归档或已经推进的版本挡住。
func TestSubmissionService_SubmitAssignmentIdempotent_ReplayIgnoresWindow(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*submissionIdempotentTestFixture)
	}{
		{
			name: "截止之后",
			change: func(fixture *submissionIdempotentTestFixture) {
				deadline := fixture.dependencies.now.Add(-time.Minute)
				fixture.dependencies.assignmentReader.assignment.DueAt =
					&deadline
			},
		},
		{
			name: "作业已经关闭",
			change: func(fixture *submissionIdempotentTestFixture) {
				fixture.dependencies.assignmentReader.assignment.Status =
					model.AssignmentStatusDraft
			},
		},
		{
			name: "课程已经归档",
			change: func(fixture *submissionIdempotentTestFixture) {
				fixture.dependencies.courseReader.course.Status =
					model.CourseStatusArchived
			},
		},
		{
			name: "版本已经推进",
			change: func(fixture *submissionIdempotentTestFixture) {
				fixture.dependencies.writer.idempotent.createErr =
					repository.ErrSubmissionVersionConflict
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			fixture := newSubmissionIdempotentTestFixture(true)
			content := "重放答案"
			file := newSubmissionCountingFile(
				"answer.pdf",
				"application/pdf",
				[]byte("%PDF-1.7\nreplay window"),
			)
			input := SubmitAssignmentIdempotentInput{
				RequestID:                 "7a000000-0000-4000-8000-000000000001",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				Files:                     []SubmissionFileInput{file.input()},
			}

			first, err := fixture.service.SubmitAssignmentIdempotent(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				input,
			)
			if err != nil || first == nil || first.Replayed {
				t.Fatalf("首次提交应成功：%v", err)
			}
			putCount := len(fixture.dependencies.store.PutCalls())

			// 让任何新请求都必然失败：截止、关闭、归档或版本冲突。
			test.change(fixture)

			second, err := fixture.service.SubmitAssignmentIdempotent(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				input,
			)
			if err != nil {
				t.Fatalf("同编号同指纹的重放不能被提交窗口挡住：%v", err)
			}
			if second == nil || !second.Replayed {
				t.Fatal("重放必须标记为重放")
			}
			if second.Attempt.ID != first.Attempt.ID ||
				second.Submission.Version != first.Submission.Version {
				t.Fatal("重放必须返回原结果")
			}
			if len(fixture.dependencies.store.PutCalls()) != putCount {
				t.Fatal("重放不得再次上传")
			}

			_, createCalls := fixture.dependencies.writer.idempotent.callCounts()
			if createCalls != 1 {
				t.Fatal("重放不得创建新的提交尝试")
			}
		})
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_PreCheck 验证上传前短路的两条
// 分支：同编号异指纹返回冲突，预检查询失败时原样上报且零上传零创建。
func TestSubmissionService_SubmitAssignmentIdempotent_PreCheck(t *testing.T) {
	t.Run("同编号异指纹在上传前冲突", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		content := "重放答案"
		requestID := "7b000000-0000-4000-8000-000000000001"

		seededContent := "另一份内容"
		fixture.dependencies.writer.idempotent.seed(
			requestID,
			submissionIdempotentResult(
				repository.CreateIdempotentSubmissionAttemptInput{
					CreateSubmissionAttemptInput: repository.CreateSubmissionAttemptInput{
						AssignmentID: submissionTestAssignmentID,
						StudentID:    submissionTestUserID,
						Content:      &seededContent,
						SubmittedAt:  fixture.dependencies.now,
					},
					RequestID:          requestID,
					RequestFingerprint: submissionTestFingerprint(0x5a),
				},
			),
		)

		file := newSubmissionCountingFile(
			"answer.pdf",
			"application/pdf",
			[]byte("%PDF-1.7\nconflict"),
		)

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 requestID,
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				Files:                     []SubmissionFileInput{file.input()},
			},
		)
		if !errors.Is(err, repository.ErrSubmissionRequestConflict) ||
			result != nil {
			t.Fatalf("同编号不同指纹必须在上传前冲突：%v", err)
		}
		if file.openCount() != 1 {
			t.Fatalf("冲突判定前的预检读取只应打开一次文件，实际 %d 次", file.openCount())
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("冲突不得上传")
		}

		_, createCalls := fixture.dependencies.writer.idempotent.callCounts()
		if createCalls != 0 {
			t.Fatal("冲突不得创建提交尝试")
		}
		if len(fixture.referenceReader.callKeys()) != 0 {
			t.Fatal("没有上传对象就不需要引用检查")
		}
	})

	t.Run("预检查询失败时零上传零创建", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		queryFailure := errors.New("幂等预检查询失败")
		fixture.dependencies.writer.idempotent.getErr = queryFailure
		content := "预检失败"
		file := newSubmissionCountingFile(
			"answer.pdf",
			"application/pdf",
			[]byte("%PDF-1.7\nprecheck"),
		)

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 "7b000000-0000-4000-8000-000000000002",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				Files:                     []SubmissionFileInput{file.input()},
			},
		)
		if !errors.Is(err, queryFailure) || result != nil {
			t.Fatalf("幂等预检查询失败必须原样上报：%v", err)
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("预检查询失败时不得上传")
		}

		_, createCalls := fixture.dependencies.writer.idempotent.callCounts()
		if createCalls != 0 {
			t.Fatal("预检查询失败时不得创建提交尝试")
		}
	})
}

// TestSubmissionService_SubmitAssignmentIdempotent_PhaseOneFailures 验证第一阶段
// 任一失败都在上传和写库之前结束，并且读取有固定上界。
func TestSubmissionService_SubmitAssignmentIdempotent_PhaseOneFailures(
	t *testing.T,
) {
	content := "第一阶段失败"
	requestID := "7c000000-0000-4000-8000-000000000001"

	tests := []struct {
		name string

		files []SubmissionFileInput

		wantError error

		check func(*testing.T, error)
	}{
		{
			name: "声明大小大于实际内容",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "answer.pdf",
					DeclaredContentType: "application/pdf",
					SizeBytes:           int64(len("%PDF-1.7\nshort")) + 1,
					Open: func() (io.ReadCloser, error) {
						return io.NopCloser(
							bytes.NewReader([]byte("%PDF-1.7\nshort")),
						), nil
					},
				},
			},
			wantError: ErrSubmissionFileSizeMismatch,
		},
		{
			name: "声明大小小于实际内容",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "answer.pdf",
					DeclaredContentType: "application/pdf",
					SizeBytes:           int64(len("%PDF-1.7\nlonger")) - 1,
					Open: func() (io.ReadCloser, error) {
						return io.NopCloser(
							bytes.NewReader([]byte("%PDF-1.7\nlonger")),
						), nil
					},
				},
			},
			wantError: ErrSubmissionFileSizeMismatch,
		},
		{
			name: "打开失败",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "answer.pdf",
					DeclaredContentType: "application/pdf",
					SizeBytes:           16,
					Open: func() (io.ReadCloser, error) {
						return nil, errors.New("打开失败")
					},
				},
			},
			wantError: ErrSubmissionFileOpen,
		},
		{
			name: "媒体类型不受支持",
			files: []SubmissionFileInput{
				newSubmissionTestFile(
					"answer.gif",
					"image/gif",
					[]byte("GIF89a picture"),
				),
			},
			wantError: ErrUnsupportedSubmissionFileType,
		},
		{
			name: "后面的文件失败时前面的文件也不能上传",
			files: []SubmissionFileInput{
				newSubmissionTestFile(
					"answer.pdf",
					"application/pdf",
					[]byte("%PDF-1.7\nfirst valid"),
				),
				newSubmissionTestFile(
					"answer.gif",
					"image/gif",
					[]byte("GIF89a picture"),
				),
			},
			wantError: ErrUnsupportedSubmissionFileType,
		},
		{
			name: "无限流读取有固定上界",
			files: []SubmissionFileInput{
				{
					OriginalFilename:    "answer.txt",
					DeclaredContentType: "text/plain",
					SizeBytes:           4096,
					Open: func() (io.ReadCloser, error) {
						return &submissionEndlessReader{
							limit: 4097,
						}, nil
					},
				},
			},
			wantError: ErrSubmissionFileSizeMismatch,
			check: func(t *testing.T, err error) {
				if errors.Is(err, errSubmissionTestStreamEnd) {
					t.Fatal("读取必须在声明字节数加一之后停下")
				}
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			fixture := newSubmissionIdempotentTestFixture(true)

			result, err := fixture.service.SubmitAssignmentIdempotent(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				SubmitAssignmentIdempotentInput{
					RequestID:                 requestID,
					ExpectedSubmissionVersion: 0,
					Content:                   &content,
					Files:                     test.files,
				},
			)
			if !errors.Is(err, test.wantError) || result != nil {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if test.check != nil {
				test.check(t, err)
			}
			if len(fixture.dependencies.store.PutCalls()) != 0 {
				t.Fatal("第一阶段失败时不得上传")
			}

			getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
			if getCalls != 0 || createCalls != 0 {
				t.Fatal("第一阶段失败时不得查询或写入幂等仓储")
			}
		})
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_Upload 验证新请求的上传结果、
// 仓储输入和提交窗口规则。
func TestSubmissionService_SubmitAssignmentIdempotent_Upload(t *testing.T) {
	t.Run("新文本提交", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		content := "  新文本提交  "
		requestID := "7d000000-0000-4000-8000-000000000001"

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 requestID,
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
			},
		)
		if err != nil || result == nil {
			t.Fatalf("新文本提交应成功：%v", err)
		}
		if result.Replayed {
			t.Fatal("新请求不能标记为重放")
		}
		if result.Attempt.Content == nil || *result.Attempt.Content != "新文本提交" {
			t.Fatal("提交正文没有完成规范化")
		}
		if len(fixture.dependencies.store.PutCalls()) != 0 {
			t.Fatal("文本提交不应访问对象存储")
		}

		inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
		if len(inputs) != 1 {
			t.Fatalf("预期一次幂等创建，实际为 %d", len(inputs))
		}

		written := inputs[0]
		if written.RequestID != requestID {
			t.Fatal("仓储收到的请求编号不正确")
		}
		if len(written.RequestFingerprint) != 32 {
			t.Fatalf(
				"请求指纹必须是 32 字节，实际 %d 字节",
				len(written.RequestFingerprint),
			)
		}
		if len(written.Attachments) != 0 {
			t.Fatal("文本提交不应带附件元数据")
		}
		if written.AssignmentID != submissionTestAssignmentID ||
			written.StudentID != submissionTestUserID ||
			!written.SubmittedAt.Equal(fixture.dependencies.now) {
			t.Fatalf("仓储提交参数不正确：%+v", written)
		}
	})

	t.Run("新多附件提交", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		content := "多附件答案"
		firstData := []byte("%PDF-1.7\nfirst attachment")
		secondData := []byte("plain text attachment")

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			SubmitAssignmentIdempotentInput{
				RequestID:                 "7d000000-0000-4000-8000-000000000002",
				ExpectedSubmissionVersion: 0,
				Content:                   &content,
				Files: []SubmissionFileInput{
					newSubmissionTestFile(
						"  first.pdf  ",
						"application/pdf",
						firstData,
					),
					newSubmissionTestFile(
						"second.txt",
						"text/plain",
						secondData,
					),
				},
			},
		)
		if err != nil || result == nil {
			t.Fatalf("新多附件提交应成功：%v", err)
		}
		if result.Replayed || len(result.Attachments) != 2 {
			t.Fatal("新请求应返回两个附件且不标记重放")
		}

		inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
		if len(inputs) != 1 || len(inputs[0].Attachments) != 2 {
			t.Fatal("仓储应收到两个附件元数据")
		}

		firstSum := sha256.Sum256(firstData)
		secondSum := sha256.Sum256(secondData)
		first := inputs[0].Attachments[0]
		if first.OriginalFilename != "first.pdf" ||
			first.ContentType != "application/pdf" ||
			first.SizeBytes != int64(len(firstData)) ||
			first.SHA256 != hex.EncodeToString(firstSum[:]) {
			t.Fatalf("第一个附件元数据不正确：%+v", first)
		}
		second := inputs[0].Attachments[1]
		if second.OriginalFilename != "second.txt" ||
			second.ContentType != "text/plain" ||
			second.SizeBytes != int64(len(secondData)) ||
			second.SHA256 != hex.EncodeToString(secondSum[:]) {
			t.Fatalf("第二个附件元数据不正确：%+v", second)
		}
		if first.ObjectKey == second.ObjectKey {
			t.Fatal("每个附件必须使用独立对象键")
		}

		putCalls := fixture.dependencies.store.PutCalls()
		if len(putCalls) != 2 {
			t.Fatalf("预期两次上传，实际为 %d", len(putCalls))
		}
		if putCalls[0].ObjectKey != first.ObjectKey ||
			putCalls[1].ObjectKey != second.ObjectKey {
			t.Fatal("上传顺序必须与附件顺序一致")
		}
		wantPrefix := "submissions/" + submissionTestAssignmentID + "/" +
			submissionTestUserID + "/"
		for _, call := range putCalls {
			if !strings.HasPrefix(call.ObjectKey, wantPrefix) ||
				strings.Contains(call.ObjectKey, "first.pdf") ||
				strings.Contains(call.ObjectKey, "second.txt") {
				t.Fatalf("对象键不安全：%s", call.ObjectKey)
			}
		}

		// 上传期摘要必须等于预检摘要：对象存储里的字节就是本地读取的字节。
		for index, call := range putCalls {
			stored, exists := fixture.dependencies.store.Object(call.ObjectKey)
			if !exists {
				t.Fatal("上传对象不存在")
			}

			var want []byte
			if index == 0 {
				want = firstData
			} else {
				want = secondData
			}
			if !bytes.Equal(stored, want) {
				t.Fatal("上传内容与本地读取不一致")
			}
		}
	})

	tests := []struct {
		name string

		change func(*submissionIdempotentTestFixture)

		wantError error
	}{
		{
			name: "作业已经关闭",
			change: func(fixture *submissionIdempotentTestFixture) {
				fixture.dependencies.assignmentReader.assignment.Status =
					model.AssignmentStatusDraft
			},
			wantError: repository.ErrAssignmentNotOpenForSubmission,
		},
		{
			name: "课程已经归档",
			change: func(fixture *submissionIdempotentTestFixture) {
				fixture.dependencies.courseReader.course.Status =
					model.CourseStatusArchived
			},
			wantError: repository.ErrArchivedCourseSubmission,
		},
		{
			name: "提交已经截止",
			change: func(fixture *submissionIdempotentTestFixture) {
				deadline := fixture.dependencies.now.Add(-time.Second)
				fixture.dependencies.assignmentReader.assignment.DueAt =
					&deadline
			},
			wantError: repository.ErrSubmissionDeadlinePassed,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			fixture := newSubmissionIdempotentTestFixture(true)
			test.change(fixture)
			content := "窗口已关闭"
			file := newSubmissionCountingFile(
				"answer.pdf",
				"application/pdf",
				[]byte("%PDF-1.7\nwindow"),
			)

			result, err := fixture.service.SubmitAssignmentIdempotent(
				context.Background(),
				submissionTestUserID,
				submissionTestAssignmentID,
				SubmitAssignmentIdempotentInput{
					RequestID:                 "7d000000-0000-4000-8000-000000000003",
					ExpectedSubmissionVersion: 0,
					Content:                   &content,
					Files:                     []SubmissionFileInput{file.input()},
				},
			)
			if !errors.Is(err, test.wantError) || result != nil {
				t.Fatalf("预期错误 %v，实际为 %v", test.wantError, err)
			}
			if len(fixture.dependencies.store.PutCalls()) != 0 {
				t.Fatal("窗口关闭时不得上传")
			}
		})
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_FileChangedOnSecondOpen 验证
// 第二次打开内容变化时返回 ErrSubmissionFileChanged 并安全清理本轮对象。
func TestSubmissionService_SubmitAssignmentIdempotent_FileChangedOnSecondOpen(
	t *testing.T,
) {
	fixture := newSubmissionIdempotentTestFixture(true)
	content := "文件被改写"
	firstData := []byte("%PDF-1.7\noriginal")
	secondData := []byte("%PDF-1.7\nmodified")
	file := newSubmissionCountingFile(
		"answer.pdf",
		"application/pdf",
		firstData,
		secondData,
	)

	result, err := fixture.service.SubmitAssignmentIdempotent(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		SubmitAssignmentIdempotentInput{
			RequestID:                 "7e000000-0000-4000-8000-000000000001",
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			Files:                     []SubmissionFileInput{file.input()},
		},
	)
	if !errors.Is(err, ErrSubmissionFileChanged) || result != nil {
		t.Fatalf("第二次打开内容变化必须返回文件已变化：%v", err)
	}
	if file.openCount() != 2 {
		t.Fatalf("应打开文件两次，实际 %d 次", file.openCount())
	}

	putCalls := fixture.dependencies.store.PutCalls()
	if len(putCalls) != 1 {
		t.Fatalf("改写必须在第二次读取时被发现，上传次数为 %d", len(putCalls))
	}

	_, createCalls := fixture.dependencies.writer.idempotent.callCounts()
	if createCalls != 0 {
		t.Fatal("文件变化时不得创建提交尝试")
	}

	// 本轮对象必须按引用检查安全清理：查过引用才允许删除。
	checked := fixture.referenceReader.callKeys()
	if len(checked) != 1 || checked[0] != putCalls[0].ObjectKey {
		t.Fatal("清理前必须对每个本轮对象做引用检查")
	}
	deleteCalls := fixture.dependencies.store.DeleteCalls()
	if len(deleteCalls) != 1 || deleteCalls[0] != putCalls[0].ObjectKey {
		t.Fatal("未被引用的本轮对象必须删除")
	}
	if _, exists := fixture.dependencies.store.Object(deleteCalls[0]); exists {
		t.Fatal("被清理对象不应还在存储里")
	}
	if errors.Is(err, ErrSubmissionCleanupFailed) {
		t.Fatal("清理成功时不应出现清理失败标记")
	}
}

// TestSubmissionService_SubmitAssignmentIdempotent_Cleanup 验证确定性失败后的
// 安全补偿：先查引用，只删本轮上传且确认没有被引用的对象。
func TestSubmissionService_SubmitAssignmentIdempotent_Cleanup(t *testing.T) {
	requestID := "80000000-0000-4000-8000-000000000001"
	content := "补偿答案"

	// newCleanupInput 组装一次带两个附件的提交输入。
	newCleanupInput := func() SubmitAssignmentIdempotentInput {
		return SubmitAssignmentIdempotentInput{
			RequestID:                 requestID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			Files: []SubmissionFileInput{
				newSubmissionTestFile(
					"first.pdf",
					"application/pdf",
					[]byte("%PDF-1.7\nfirst cleanup"),
				),
				newSubmissionTestFile(
					"second.txt",
					"text/plain",
					[]byte("second cleanup"),
				),
			},
		}
	}

	// submitCleanupFailure 跑一次必然失败的提交：预检通过、上传完成，写库阶段
	// 返回确定性业务错误。
	submitCleanupFailure := func(
		t *testing.T,
		fixture *submissionIdempotentTestFixture,
	) error {
		t.Helper()

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			newCleanupInput(),
		)
		if result != nil {
			t.Fatal("确定性失败不应返回提交结果")
		}

		return err
	}

	t.Run("未被引用的本轮对象全部删除", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.writer.idempotent.createErr =
			repository.ErrSubmissionVersionConflict

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatalf("原错误必须保留：%v", err)
		}
		if errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("清理成功时不应标记清理失败")
		}

		putCalls := fixture.dependencies.store.PutCalls()
		if len(putCalls) != 2 {
			t.Fatalf("预期两次上传，实际为 %d", len(putCalls))
		}

		checked := fixture.referenceReader.callKeys()
		if len(checked) != 2 ||
			checked[0] != putCalls[1].ObjectKey ||
			checked[1] != putCalls[0].ObjectKey {
			t.Fatal("补偿必须按上传的倒序逐个做引用检查")
		}

		deleted := fixture.dependencies.store.DeleteCalls()
		if len(deleted) != 2 {
			t.Fatalf("未被引用的本轮对象必须全部删除，实际为 %d", len(deleted))
		}
		for _, call := range putCalls {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); exists {
				t.Fatal("被清理对象不应还在存储里")
			}
		}
	})

	t.Run("仍被引用的对象保留", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.writer.idempotent.createErr =
			repository.ErrSubmissionVersionConflict
		fixture.dependencies.writer.idempotent.createHook = func(int) {
			// 上传完成后，把第一个对象标记为已经被别的提交附件引用。
			putCalls := fixture.dependencies.store.PutCalls()
			if len(putCalls) > 0 {
				fixture.referenceReader.markReferenced(putCalls[0].ObjectKey)
			}
		}

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatalf("原错误必须保留：%v", err)
		}

		putCalls := fixture.dependencies.store.PutCalls()
		if len(putCalls) != 2 {
			t.Fatalf("预期两次上传，实际为 %d", len(putCalls))
		}

		deleted := fixture.dependencies.store.DeleteCalls()
		if len(deleted) != 1 || deleted[0] != putCalls[1].ObjectKey {
			t.Fatal("只允许删除确认没有被引用的对象")
		}
		if _, exists := fixture.dependencies.store.Object(
			putCalls[0].ObjectKey,
		); !exists {
			t.Fatal("仍被引用的对象不得删除")
		}
		if _, exists := fixture.dependencies.store.Object(
			putCalls[1].ObjectKey,
		); exists {
			t.Fatal("未被引用的对象必须删除")
		}
	})

	t.Run("引用检查失败时一律不删除", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		// 依赖方错误里故意带上对象键，用来验证返回错误不会泄漏它。
		fixture.referenceReader.checkErr = errors.New(
			"引用检查失败 submissions/leaked-object-key",
		)
		fixture.dependencies.writer.idempotent.createErr =
			repository.ErrSubmissionVersionConflict

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatal("引用检查失败也必须保留原错误")
		}
		if !errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("引用检查失败必须同时标记清理失败")
		}
		if strings.Contains(err.Error(), "submissions/leaked-object-key") {
			t.Fatal("返回错误不得打印对象键")
		}
		if len(fixture.referenceReader.callKeys()) != 2 {
			t.Fatal("每个本轮对象都要做引用检查")
		}
		if len(fixture.dependencies.store.DeleteCalls()) != 0 {
			t.Fatal("引用检查失败时不得删除任何对象")
		}

		for _, call := range fixture.dependencies.store.PutCalls() {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); !exists {
				t.Fatal("引用检查失败时必须保留对象交给孤儿清理")
			}
		}
	})

	t.Run("删除失败时返回组合错误", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.store.SetDeleteFailure(
			errors.New("删除失败 submissions/leaked-object-key"),
		)
		fixture.dependencies.writer.idempotent.createErr =
			repository.ErrSubmissionVersionConflict

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatal("删除失败也必须保留原错误")
		}
		if !errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("删除失败必须标记清理失败")
		}
		if strings.Contains(err.Error(), "submissions/leaked-object-key") {
			t.Fatal("返回错误不得打印对象键")
		}
		if len(fixture.dependencies.store.DeleteCalls()) != 2 {
			t.Fatal("每个本轮对象都要尝试删除")
		}

		for _, call := range fixture.dependencies.store.PutCalls() {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); !exists {
				t.Fatal("删除失败时对象必须保留给孤儿清理")
			}
		}
	})

	t.Run("只清理本轮上传的对象", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		historicalKey := "submissions/" + submissionTestAssignmentID + "/" +
			submissionTestUserID + "/historical-object"
		fixture.dependencies.store.SeedObject(
			historicalKey,
			[]byte("%PDF-1.7\nhistorical"),
			"application/pdf",
		)
		putFailure := errors.New("上传中断")
		fixture.dependencies.store.FailPutAt(2, putFailure)

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, putFailure) {
			t.Fatalf("上传中断必须原样上报：%v", err)
		}

		putCalls := fixture.dependencies.store.PutCalls()
		if len(putCalls) != 2 {
			t.Fatalf("预期两次上传尝试，实际为 %d", len(putCalls))
		}

		deleted := fixture.dependencies.store.DeleteCalls()
		if len(deleted) != 2 {
			t.Fatalf("本轮两个对象都要尝试删除，实际为 %d", len(deleted))
		}
		for _, objectKey := range deleted {
			if objectKey == historicalKey {
				t.Fatal("历史对象不得被本轮补偿删除")
			}
		}
		if _, exists := fixture.dependencies.store.Object(
			historicalKey,
		); !exists {
			t.Fatal("历史对象必须保留")
		}
	})

	t.Run("客户端上下文取消也要完成补偿", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.writer.idempotent.createErr =
			repository.ErrSubmissionVersionConflict

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fixture.dependencies.writer.idempotent.createHook = func(int) {
			// 写库之前客户端断开：补偿仍必须在一个独立上下文里跑完。
			cancel()
		}

		result, err := fixture.service.SubmitAssignmentIdempotent(
			ctx,
			submissionTestUserID,
			submissionTestAssignmentID,
			newCleanupInput(),
		)
		if result != nil || !errors.Is(err, repository.ErrSubmissionVersionConflict) {
			t.Fatalf("客户端取消不应改变失败原因：%v", err)
		}
		if errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("客户端取消不得让补偿失败")
		}
		if len(fixture.dependencies.store.DeleteCalls()) != 2 {
			t.Fatal("客户端取消之后仍必须删除未被引用的本轮对象")
		}

		for _, call := range fixture.dependencies.store.PutCalls() {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); exists {
				t.Fatal("被清理对象不应还在存储里")
			}
		}
	})

	t.Run("确定性冲突与清理失败同时成立", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.store.SetDeleteFailure(
			errors.New("删除失败 submissions/leaked-object-key"),
		)
		fixture.dependencies.writer.idempotent.createHook = func(int) {
			// 预检之后、创建之前，另一个实例以同编号不同指纹落库。
			winnerContent := "赢家内容"
			fixture.dependencies.writer.idempotent.seed(
				requestID,
				submissionIdempotentResult(
					repository.CreateIdempotentSubmissionAttemptInput{
						CreateSubmissionAttemptInput: repository.CreateSubmissionAttemptInput{
							AssignmentID: submissionTestAssignmentID,
							StudentID:    submissionTestUserID,
							Content:      &winnerContent,
							SubmittedAt:  fixture.dependencies.now,
						},
						RequestID:          requestID,
						RequestFingerprint: submissionTestFingerprint(0x77),
					},
				),
			)
		}

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionRequestConflict) {
			t.Fatalf("确定性冲突语义必须保留：%v", err)
		}
		if !errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("清理失败必须同时可以识别")
		}
		if strings.Contains(err.Error(), "submissions/leaked-object-key") {
			t.Fatal("返回错误不得打印对象键")
		}
		if len(fixture.dependencies.store.DeleteCalls()) != 2 {
			t.Fatal("冲突路径同样要清理本轮对象")
		}
	})

	t.Run("提交结果不确定时不删除", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.writer.idempotent.createErr = fmt.Errorf(
			"%w: %v",
			repository.ErrSubmissionCommitUncertain,
			errors.New("提交回查失败"),
		)

		err := submitCleanupFailure(t, fixture)
		if !errors.Is(err, repository.ErrSubmissionCommitUncertain) {
			t.Fatalf("提交结果不确定必须可以被识别：%v", err)
		}
		if errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("提交结果不确定不是清理失败")
		}
		if len(fixture.referenceReader.callKeys()) != 0 {
			t.Fatal("提交结果不确定时不得做引用检查")
		}
		if len(fixture.dependencies.store.DeleteCalls()) != 0 {
			t.Fatal("提交结果不确定时不得删除对象")
		}

		for _, call := range fixture.dependencies.store.PutCalls() {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); !exists {
				t.Fatal("提交结果不确定时必须保留对象")
			}
		}
	})

	t.Run("创建阶段重放时尽力清理且不影响结果", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		winnerKey := "submissions/" + submissionTestAssignmentID + "/" +
			submissionTestUserID + "/winner-object"
		fixture.dependencies.store.SeedObject(
			winnerKey,
			[]byte("%PDF-1.7\nwinner"),
			"application/pdf",
		)
		fixture.dependencies.writer.idempotent.createHook = func(int) {
			// 并发赢家已经落库：本次创建必须返回赢家结果。
			inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
			if len(inputs) == 0 {
				return
			}

			winnerContent := "赢家内容"
			winner := submissionIdempotentResult(
				repository.CreateIdempotentSubmissionAttemptInput{
					CreateSubmissionAttemptInput: repository.CreateSubmissionAttemptInput{
						AssignmentID: submissionTestAssignmentID,
						StudentID:    submissionTestUserID,
						Content:      &winnerContent,
						SubmittedAt:  fixture.dependencies.now,
						Attachments: []repository.NewSubmissionAttachment{
							{
								ObjectKey:        winnerKey,
								OriginalFilename: "winner.pdf",
								ContentType:      "application/pdf",
								SizeBytes:        15,
								SHA256:           "winner-digest",
							},
						},
					},
					RequestID:          inputs[0].RequestID,
					RequestFingerprint: inputs[0].RequestFingerprint,
				},
			)
			fixture.dependencies.writer.idempotent.seed(
				inputs[0].RequestID,
				winner,
			)
		}

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			newCleanupInput(),
		)
		if err != nil || result == nil || !result.Replayed {
			t.Fatalf("并发重放必须成功返回赢家结果：%v", err)
		}
		if len(result.Attachments) != 1 ||
			result.Attachments[0].ObjectKey != winnerKey {
			t.Fatal("必须返回赢家结果")
		}

		deleted := fixture.dependencies.store.DeleteCalls()
		if len(deleted) != 2 {
			t.Fatalf("重放也要尽力清理本轮对象，实际为 %d", len(deleted))
		}
		for _, objectKey := range deleted {
			if objectKey == winnerKey {
				t.Fatal("赢家对象不得被清理")
			}
		}
		if _, exists := fixture.dependencies.store.Object(winnerKey); !exists {
			t.Fatal("赢家对象必须保留")
		}
	})

	t.Run("创建阶段重放时清理失败不影响成功", func(t *testing.T) {
		fixture := newSubmissionIdempotentTestFixture(true)
		fixture.dependencies.store.SetDeleteFailure(errors.New("删除失败"))
		fixture.dependencies.writer.idempotent.createHook = func(int) {
			inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
			if len(inputs) == 0 {
				return
			}

			winnerContent := "赢家内容"
			fixture.dependencies.writer.idempotent.seed(
				inputs[0].RequestID,
				submissionIdempotentResult(
					repository.CreateIdempotentSubmissionAttemptInput{
						CreateSubmissionAttemptInput: repository.CreateSubmissionAttemptInput{
							AssignmentID: submissionTestAssignmentID,
							StudentID:    submissionTestUserID,
							Content:      &winnerContent,
							SubmittedAt:  fixture.dependencies.now,
						},
						RequestID:          inputs[0].RequestID,
						RequestFingerprint: inputs[0].RequestFingerprint,
					},
				),
			)
		}

		result, err := fixture.service.SubmitAssignmentIdempotent(
			context.Background(),
			submissionTestUserID,
			submissionTestAssignmentID,
			newCleanupInput(),
		)
		if err != nil {
			t.Fatalf("清理失败不得影响重放结果：%v", err)
		}
		if result == nil || !result.Replayed {
			t.Fatal("必须返回赢家结果并标记重放")
		}
		if errors.Is(err, ErrSubmissionCleanupFailed) {
			t.Fatal("尽力而为的清理失败不得泄漏给调用方")
		}

		for _, call := range fixture.dependencies.store.PutCalls() {
			if _, exists := fixture.dependencies.store.Object(
				call.ObjectKey,
			); !exists {
				t.Fatal("删除失败时本轮对象保留给孤儿清理")
			}
		}
	})
}

// TestSubmissionService_SubmitAssignmentIdempotent_ConcurrentLoser 验证并发同编号
// 提交：两边各自随机对象键上传，只有一个赢家，落败者只清理自己的键。
func TestSubmissionService_SubmitAssignmentIdempotent_ConcurrentLoser(
	t *testing.T,
) {
	fixture := newSubmissionIdempotentTestFixture(true)
	fixture.service.randomReader = &submissionLockedRandomSource{next: 1}
	fixture.service.enrollmentChecker = &submissionGuardedEnrollmentChecker{
		exists: true,
	}

	content := "并发答案"
	fileData := []byte("%PDF-1.7\nconcurrent")
	requestID := "81000000-0000-4000-8000-000000000001"

	// 两个请求使用同一批字节：指纹相同，只有随机对象键不同。
	newInput := func() SubmitAssignmentIdempotentInput {
		return SubmitAssignmentIdempotentInput{
			RequestID:                 requestID,
			ExpectedSubmissionVersion: 0,
			Content:                   &content,
			Files: []SubmissionFileInput{
				newSubmissionTestFile(
					"answer.pdf",
					"application/pdf",
					fileData,
				),
			},
		}
	}

	// 两个创建调用在屏障处会合：保证两边都已经上传完成，再一起写库。
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	fixture.dependencies.writer.idempotent.createHook = func(int) {
		arrived <- struct{}{}
		<-release
	}

	var calls [2]struct {
		result *repository.SubmissionRequestResult

		err error
	}
	var waitGroup sync.WaitGroup
	waitGroup.Add(2)

	for index := range calls {
		index := index
		go func() {
			defer waitGroup.Done()

			calls[index].result, calls[index].err =
				fixture.service.SubmitAssignmentIdempotent(
					context.Background(),
					submissionTestUserID,
					submissionTestAssignmentID,
					newInput(),
				)
		}()
	}

	for range calls {
		<-arrived
	}
	close(release)
	waitGroup.Wait()

	var winner, loser *repository.SubmissionRequestResult
	for index := range calls {
		if calls[index].err != nil {
			t.Fatalf("并发提交不应失败：%v", calls[index].err)
		}
		if calls[index].result == nil {
			t.Fatal("并发提交必须返回结果")
		}

		if calls[index].result.Replayed {
			loser = calls[index].result

			continue
		}
		if winner != nil {
			t.Fatal("并发同编号提交只能有一个赢家")
		}
		winner = calls[index].result
	}
	if winner == nil || loser == nil {
		t.Fatal("并发提交必须恰好有一个赢家和一个落败者")
	}
	if winner.Attempt.ID != loser.Attempt.ID {
		t.Fatal("落败者必须拿到赢家的提交编号")
	}

	putCalls := fixture.dependencies.store.PutCalls()
	if len(putCalls) != 2 {
		t.Fatalf("两边必须各自上传一次，实际为 %d", len(putCalls))
	}
	if putCalls[0].ObjectKey == putCalls[1].ObjectKey {
		t.Fatal("两次上传必须使用不同随机对象键")
	}

	if len(winner.Attachments) != 1 || len(loser.Attachments) != 1 {
		t.Fatal("两边都应返回一个附件")
	}

	// 落败者返回的仍然是赢家结果，但清理只能用自己本轮生成的对象键。
	winnerKey := winner.Attachments[0].ObjectKey
	if loser.Attachments[0].ObjectKey != winnerKey {
		t.Fatal("落败者必须返回赢家结果")
	}

	var loserKey string
	for _, call := range putCalls {
		if call.ObjectKey != winnerKey {
			if loserKey != "" {
				t.Fatal("本轮只应有一个落败者对象键")
			}
			loserKey = call.ObjectKey
		}
	}
	if loserKey == "" {
		t.Fatal("落败者必须自己上传过一个对象")
	}
	if _, exists := fixture.dependencies.store.Object(winnerKey); !exists {
		t.Fatal("赢家对象必须保留")
	}
	if _, exists := fixture.dependencies.store.Object(loserKey); exists {
		t.Fatal("落败者对象必须被清理")
	}

	deleted := fixture.dependencies.store.DeleteCalls()
	if len(deleted) != 1 || deleted[0] != loserKey {
		t.Fatal("落败者只能清理自己生成的对象键")
	}

	checked := fixture.referenceReader.callKeys()
	if len(checked) != 1 || checked[0] != loserKey {
		t.Fatal("落败者只允许对自己生成的对象键做引用检查")
	}

	getCalls, createCalls := fixture.dependencies.writer.idempotent.callCounts()
	if getCalls != 2 || createCalls != 2 {
		t.Fatalf(
			"两边都应各走一次幂等入口：查询 %d 次，创建 %d 次",
			getCalls,
			createCalls,
		)
	}
}

// submissionGuardedEnrollmentChecker 是并发用例专用的选课检查假实现。
// 基础夹具的假实现会写入调用计数，不能在多个协程之间共享。
type submissionGuardedEnrollmentChecker struct {
	mutex sync.Mutex

	exists bool

	err error

	calls int
}

func (f *submissionGuardedEnrollmentChecker) HasActiveEnrollment(
	_ context.Context,
	_ string,
	_ string,
) (bool, error) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls++

	return f.exists, f.err
}

func submissionStringPointer(value string) *string {
	return &value
}

// submissionFingerprintViaEntry 走完整业务入口提交一次，并返回写入仓储的请求指纹。
// 指纹用例因此验证的是生产路径上的真实指纹，而不是复制一份编码实现来比对。
func submissionFingerprintViaEntry(
	t *testing.T,
	fixture *submissionIdempotentTestFixture,
	requestID string,
	content *string,
	expectedVersion int,
	files []SubmissionFileInput,
) ([]byte, *repository.SubmissionRequestResult) {
	t.Helper()

	result, err := fixture.service.SubmitAssignmentIdempotent(
		context.Background(),
		submissionTestUserID,
		submissionTestAssignmentID,
		SubmitAssignmentIdempotentInput{
			RequestID:                 requestID,
			ExpectedSubmissionVersion: expectedVersion,
			Content:                   content,
			Files:                     files,
		},
	)
	if err != nil {
		t.Fatalf("提交失败：%v", err)
	}

	inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
	if len(inputs) == 0 {
		t.Fatal("提交没有调用幂等创建入口")
	}

	return inputs[len(inputs)-1].RequestFingerprint, result
}

// submissionFingerprintCase 描述一次指纹用例的提交内容。
type submissionFingerprintCase struct {
	content *string

	expectedVersion int

	files []SubmissionFileInput
}

// submissionFingerprintForCase 在独立夹具里提交一次并返回请求指纹。
func submissionFingerprintForCase(
	t *testing.T,
	requestID string,
	testCase submissionFingerprintCase,
) []byte {
	t.Helper()

	fixture := newSubmissionIdempotentTestFixture(true)
	fingerprint, _ := submissionFingerprintViaEntry(
		t,
		fixture,
		requestID,
		testCase.content,
		testCase.expectedVersion,
		testCase.files,
	)

	return fingerprint
}

// TestSubmissionFingerprint_ContentMatrix 用完整业务入口验证指纹只随提交内容变化。
// 每个用例的左右两侧都在独立夹具里提交，wantEqual 表示两侧必须得到同一个指纹。
func TestSubmissionFingerprint_ContentMatrix(t *testing.T) {
	answerData := []byte("%PDF-1.7\nbaseline")
	sameLengthData := []byte("%PDF-1.7\nother---")
	longerData := []byte("%PDF-1.7\nbaseline-longer")
	answer := "基准答案"
	requestID := "70000000-0000-4000-8000-000000000001"
	baselineFiles := []SubmissionFileInput{
		newSubmissionTestFile("答案.pdf", "application/pdf", answerData),
	}
	baselineCase := submissionFingerprintCase{
		content: &answer,
		files:   baselineFiles,
	}
	textData := []byte("a,b\n1,2")
	textFiles := func(declared string) []SubmissionFileInput {
		return []SubmissionFileInput{
			newSubmissionTestFile("答案.csv", declared, textData),
		}
	}

	tests := []struct {
		name string

		left submissionFingerprintCase

		right submissionFingerprintCase

		wantEqual bool
	}{
		{
			name: "同一化输入得到同一指纹",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: submissionStringPointer("  基准答案  "),
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"  答案.pdf  ",
						"APPLICATION/PDF",
						answerData,
					),
				},
			},
			wantEqual: true,
		},
		{
			name: "中文文件名编码稳定",
			left: submissionFingerprintCase{
				content: submissionStringPointer("中文文件名"),
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"期中答案卷.pdf",
						"application/pdf",
						answerData,
					),
				},
			},
			right: submissionFingerprintCase{
				content: submissionStringPointer("中文文件名"),
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"期中答案卷.pdf",
						"application/pdf",
						answerData,
					),
				},
			},
			wantEqual: true,
		},
		{
			name: "媒体类型规范化后相同",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"答案.pdf",
						"application/octet-stream",
						answerData,
					),
				},
			},
			wantEqual: true,
		},
		{
			name: "正文变化",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: submissionStringPointer("另一份答案"),
				files:   baselineFiles,
			},
		},
		{
			name: "正文从有到无",
			left: baselineCase,
			right: submissionFingerprintCase{
				files: baselineFiles,
			},
		},
		{
			name: "期望版本变化",
			left: baselineCase,
			right: submissionFingerprintCase{
				content:         &answer,
				expectedVersion: 3,
				files:           baselineFiles,
			},
		},
		{
			name: "附件数量变化",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"答案.pdf",
						"application/pdf",
						answerData,
					),
					newSubmissionTestFile(
						"附加.pdf",
						"application/pdf",
						[]byte("%PDF-1.7\nextra"),
					),
				},
			},
		},
		{
			name: "附件顺序变化",
			left: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"one.pdf",
						"application/pdf",
						answerData,
					),
					newSubmissionTestFile(
						"two.pdf",
						"application/pdf",
						sameLengthData,
					),
				},
			},
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"two.pdf",
						"application/pdf",
						sameLengthData,
					),
					newSubmissionTestFile(
						"one.pdf",
						"application/pdf",
						answerData,
					),
				},
			},
		},
		{
			name: "附件文件名变化",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"答案二.pdf",
						"application/pdf",
						answerData,
					),
				},
			},
		},
		{
			name: "附件媒体类型变化",
			left: submissionFingerprintCase{
				content: &answer,
				files:   textFiles("text/plain"),
			},
			right: submissionFingerprintCase{
				content: &answer,
				files:   textFiles("text/csv"),
			},
		},
		{
			name: "附件字节数变化",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"答案.pdf",
						"application/pdf",
						longerData,
					),
				},
			},
		},
		{
			name: "同名同大小不同字节",
			left: baselineCase,
			right: submissionFingerprintCase{
				content: &answer,
				files: []SubmissionFileInput{
					newSubmissionTestFile(
						"答案.pdf",
						"application/pdf",
						sameLengthData,
					),
				},
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			leftFingerprint := submissionFingerprintForCase(
				t,
				requestID,
				test.left,
			)
			rightFingerprint := submissionFingerprintForCase(
				t,
				requestID,
				test.right,
			)

			if len(leftFingerprint) != 32 || len(rightFingerprint) != 32 {
				t.Fatalf(
					"请求指纹必须是 32 字节：左侧 %d，右侧 %d",
					len(leftFingerprint),
					len(rightFingerprint),
				)
			}

			if bytes.Equal(leftFingerprint, rightFingerprint) != test.wantEqual {
				if test.wantEqual {
					t.Fatal("同一化后的输入必须得到同一个指纹")
				}

				t.Fatal("提交内容变化后必须得到不同指纹")
			}
		})
	}
}

// TestSubmissionFingerprint_UnaffectedByRequestIDTimeAndObjectKey 验证请求编号、
// 提交时间和随机对象键都不进入指纹：同一份内容用不同请求编号、不同提交时间和
// 不同随机对象键提交，指纹仍然一致，而对象键确实每次都不一样。
func TestSubmissionFingerprint_UnaffectedByRequestIDTimeAndObjectKey(
	t *testing.T,
) {
	fixture := newSubmissionIdempotentTestFixture(true)
	content := "同一份内容"
	fileData := []byte("%PDF-1.7\nsame bytes")

	firstFingerprint, _ := submissionFingerprintViaEntry(
		t,
		fixture,
		"71000000-0000-4000-8000-000000000001",
		&content,
		0,
		[]SubmissionFileInput{
			newSubmissionTestFile("answer.pdf", "application/pdf", fileData),
		},
	)

	// 第二次提交换请求编号、换提交时间，随机对象键也会随之改变。
	fixture.service.now = func() time.Time {
		return fixture.dependencies.now.Add(37 * time.Minute)
	}

	secondFingerprint, _ := submissionFingerprintViaEntry(
		t,
		fixture,
		"71000000-0000-4000-8000-000000000002",
		&content,
		0,
		[]SubmissionFileInput{
			newSubmissionTestFile("answer.pdf", "application/pdf", fileData),
		},
	)

	if !bytes.Equal(firstFingerprint, secondFingerprint) {
		t.Fatal("请求编号、提交时间和对象键都不能影响指纹")
	}

	inputs := fixture.dependencies.writer.idempotent.inputSnapshots()
	if len(inputs) != 2 {
		t.Fatalf("预期两次幂等创建，实际为 %d", len(inputs))
	}
	if inputs[0].RequestID == inputs[1].RequestID {
		t.Fatal("用例必须使用不同请求编号")
	}
	if !inputs[0].SubmittedAt.Equal(fixture.dependencies.now) ||
		!inputs[1].SubmittedAt.Equal(
			fixture.dependencies.now.Add(37*time.Minute),
		) {
		t.Fatal("用例必须使用不同提交时间")
	}
	if inputs[0].Attachments[0].ObjectKey ==
		inputs[1].Attachments[0].ObjectKey {
		t.Fatal("每次上传都必须使用新的随机对象键")
	}
}

// submissionPreparedFixture 构造一个已完成第一阶段读取的附件元数据。
func submissionPreparedFixture(
	filename string,
	contentType string,
	sizeBytes int64,
	fill byte,
) submissionPreparedFile {
	var digest [sha256.Size]byte
	for index := range digest {
		digest[index] = fill
	}

	return submissionPreparedFile{
		filename:    filename,
		contentType: contentType,
		sizeBytes:   sizeBytes,
		sha256Raw:   digest,
		sha256Hex:   hex.EncodeToString(digest[:]),
	}
}

// TestSubmissionFingerprint_PreparedFieldsChangeDigest 逐个字段验证指纹覆盖范围。
// 每个用例只改一个字段，因此能单独证明这个字段真的进入了指纹。
func TestSubmissionFingerprint_PreparedFieldsChangeDigest(t *testing.T) {
	content := "同一份答案"
	baseline := []submissionPreparedFile{
		submissionPreparedFixture("one.pdf", "application/pdf", 11, 0x21),
		submissionPreparedFixture("two.pdf", "application/pdf", 22, 0x22),
	}

	baseFingerprint, err := submissionRequestFingerprint(
		submissionTestAssignmentID,
		&content,
		0,
		baseline,
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string

		change func([]submissionPreparedFile) []submissionPreparedFile
	}{
		{
			name: "文件名",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				files[0].filename = "renamed.pdf"
				return files
			},
		},
		{
			name: "媒体类型",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				files[0].contentType = "application/octet-stream"
				return files
			},
		},
		{
			name: "字节数",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				files[0].sizeBytes = 12
				return files
			},
		},
		{
			name: "摘要",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				files[0].sha256Raw[0] = 0x7f
				return files
			},
		},
		{
			name: "顺序",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				files[0], files[1] = files[1], files[0]
				return files
			},
		},
		{
			name: "数量",
			change: func(files []submissionPreparedFile) []submissionPreparedFile {
				return files[:1]
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			changed := test.change(
				append([]submissionPreparedFile(nil), baseline...),
			)

			fingerprint, err := submissionRequestFingerprint(
				submissionTestAssignmentID,
				&content,
				0,
				changed,
			)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(fingerprint, baseFingerprint) {
				t.Fatalf("字段 %s 变化后指纹必须不同", test.name)
			}
		})
	}
}

// submissionCanonicalBuilder 按固定布局拼接预期的指纹字节。
type submissionCanonicalBuilder struct {
	buffer bytes.Buffer
}

func (b *submissionCanonicalBuilder) writeByte(value byte) {
	b.buffer.WriteByte(value)
}

func (b *submissionCanonicalBuilder) writeUint64(value uint64) {
	var buffer [8]byte
	binary.BigEndian.PutUint64(buffer[:], value)
	b.buffer.Write(buffer[:])
}

func (b *submissionCanonicalBuilder) writeBytes(value []byte) {
	b.writeUint64(uint64(len(value)))
	b.buffer.Write(value)
}

// writeRawDigest 裸写 32 字节摘要：冻结协议规定附件摘要不带长度前缀，
// 这里故意不与 writeBytes 共用实现，避免测试复刻被修正掉的错误编码。
func (b *submissionCanonicalBuilder) writeRawDigest(digest [sha256.Size]byte) {
	b.buffer.Write(digest[:])
}

// submissionCanonicalLength 独立推算规范字节流的总长度。
//
// 每一段都按协议手算，任何字段多出一个长度前缀都会让长度对不上。
func submissionCanonicalLength(
	assignmentID string,
	content *string,
	prepared []submissionPreparedFile,
) int {
	length := 0

	length += 8 + len([]byte(submissionFingerprintDomain)) // 长度前缀 + 域标识
	length += 8 + len([]byte(assignmentID))                // 长度前缀 + 作业编号
	length++                                               // 正文存在标记
	if content != nil {
		length += 8 + len([]byte(*content)) // 长度前缀 + 正文
	}
	length += 8 // 期望逻辑提交版本
	length += 8 // 附件数量

	for _, file := range prepared {
		length += 8                                 // 顺序编号
		length += 8 + len([]byte(file.filename))    // 长度前缀 + 文件名
		length += 8 + len([]byte(file.contentType)) // 长度前缀 + 媒体类型
		length += 8                                 // 字节数
		length += sha256.Size                       // 裸写的 32 字节摘要
	}

	return length
}

// requireDigestWithoutLengthPrefix 校验规范字节流里摘要前紧挨着字节数字段。
func requireDigestWithoutLengthPrefix(
	t *testing.T,
	stream []byte,
	digest [sha256.Size]byte,
	sizeBytes int64,
) {
	t.Helper()

	offset := bytes.Index(stream, digest[:])
	if offset < 0 {
		t.Fatal("规范字节流必须包含 32 字节原始摘要")
	}
	if offset < 8 {
		t.Fatal("摘要前必须有字节数字段")
	}

	var sizeField [8]byte
	copy(sizeField[:], stream[offset-8:offset])
	if binary.BigEndian.Uint64(sizeField[:]) != uint64(sizeBytes) {
		t.Fatal("摘要前必须是附件字节数，不能是长度前缀")
	}
}

// TestSubmissionFingerprint_CanonicalLayout 固定指纹的精确二进制布局。
//
// 它独立重建字节流并比较摘要：域标识、作业编号、正文存在标记与正文、期望版本、
// 附件数量，以及每个附件的顺序编号、文件名、媒体类型、字节数和 32 字节摘要。
// 整数为大端固定宽度，字节串带 uint64 长度前缀，只有附件摘要裸写 32 字节：
// 长度核算与摘要前字段检查专门锁住这一点。
func TestSubmissionFingerprint_CanonicalLayout(t *testing.T) {
	content := "布局答案"
	prepared := []submissionPreparedFile{
		submissionPreparedFixture("one.pdf", "application/pdf", 7, 0x31),
		submissionPreparedFixture("二.txt", "text/plain", 11, 0x32),
	}

	actual, err := submissionRequestFingerprint(
		submissionTestAssignmentID,
		&content,
		2,
		prepared,
	)
	if err != nil {
		t.Fatal(err)
	}

	builder := &submissionCanonicalBuilder{}
	builder.writeBytes([]byte(submissionFingerprintDomain))
	builder.writeBytes([]byte(submissionTestAssignmentID))
	builder.writeByte(0x01)
	builder.writeBytes([]byte(content))
	builder.writeUint64(2)
	builder.writeUint64(uint64(len(prepared)))
	for index, file := range prepared {
		builder.writeUint64(uint64(index))
		builder.writeBytes([]byte(file.filename))
		builder.writeBytes([]byte(file.contentType))
		builder.writeUint64(uint64(file.sizeBytes))
		builder.writeRawDigest(file.sha256Raw)
	}

	stream := builder.buffer.Bytes()
	expected := sha256.Sum256(stream)
	if !bytes.Equal(actual, expected[:]) {
		t.Fatal("请求指纹必须按固定布局编码")
	}

	wantLength := submissionCanonicalLength(
		submissionTestAssignmentID,
		&content,
		prepared,
	)
	if len(stream) != wantLength {
		t.Fatalf(
			"规范字节流长度不正确：预期 %d，实际 %d，附件摘要不得带长度前缀",
			wantLength,
			len(stream),
		)
	}
	for _, file := range prepared {
		requireDigestWithoutLengthPrefix(
			t,
			stream,
			file.sha256Raw,
			file.sizeBytes,
		)
	}

	// 只改附件字节：指纹必须随之变化。
	changedPrepared := []submissionPreparedFile{
		submissionPreparedFixture("one.pdf", "application/pdf", 7, 0x31),
		submissionPreparedFixture("二.txt", "text/plain", 11, 0x33),
	}
	changed, err := submissionRequestFingerprint(
		submissionTestAssignmentID,
		&content,
		2,
		changedPrepared,
	)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(changed, actual) {
		t.Fatal("附件字节变化后请求指纹必须不同")
	}

	// 没有正文时只写存在标记 0x00，不写长度也不写内容。
	withoutContent, err := submissionRequestFingerprint(
		submissionTestAssignmentID,
		nil,
		0,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	emptyBuilder := &submissionCanonicalBuilder{}
	emptyBuilder.writeBytes([]byte(submissionFingerprintDomain))
	emptyBuilder.writeBytes([]byte(submissionTestAssignmentID))
	emptyBuilder.writeByte(0x00)
	emptyBuilder.writeUint64(0)
	emptyBuilder.writeUint64(0)

	expectedEmpty := sha256.Sum256(emptyBuilder.buffer.Bytes())
	if !bytes.Equal(withoutContent, expectedEmpty[:]) {
		t.Fatal("无正文提交的指纹布局不正确")
	}
}

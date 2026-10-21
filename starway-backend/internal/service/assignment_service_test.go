package service

import (
	"context" // 为业务方法提供请求上下文。
	"errors"  // 构造测试错误，并判断错误是否正确返回。
	"reflect"
	"strings" // 构造标题长度边界测试数据。
	"testing" // 使用 Go 自带的测试框架。
	"time"    // 构造固定截止时间，避免测试依赖当前时间。

	// 比较实际与预期的状态切片、作业列表是否一致。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户、课程和作业测试数据。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 使用仓储错误，并检查实际仓储是否满足业务接口。
)

// 编译时检查接口是否与实际仓储兼容，不会创建数据库连接。
var (
	_ AssignmentUserReader        = (*repository.UserRepository)(nil)
	_ AssignmentCourseReader      = (*repository.CourseRepository)(nil)
	_ AssignmentRepository        = (*repository.AssignmentRepository)(nil)
	_ AssignmentEnrollmentChecker = (*repository.EnrollmentRepository)(nil)
)

const assignmentTestCourseID = "66666666-6666-6666-6666-666666666666"

const assignmentTestID = "77777777-7777-7777-7777-777777777777"

type fakeAssignmentUserReader struct {
	called         bool
	receivedUserID string
	user           *model.User
	err            error
}

func (f *fakeAssignmentUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	f.called = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

type fakeAssignmentCourseReader struct {
	called           bool
	receivedCourseID string
	course           *model.Course
	err              error
}

func (f *fakeAssignmentCourseReader) GetByID(
	ctx context.Context,
	courseID string,
) (*model.Course, error) {
	f.called = true
	f.receivedCourseID = courseID

	if f.err != nil {
		return nil, f.err
	}

	return f.course, nil
}

type fakeAssignmentRepository struct {
	createCalled      bool
	receivedCourseID  string
	receivedCreatorID string
	receivedInput     CreateAssignmentInput
	assignment        *model.Assignment
	err               error

	getCalled            bool
	receivedAssignmentID string
	getErr               error

	listCalled           bool
	receivedListCourseID string
	receivedStatuses     []string
	receivedLimit        int
	receivedOffset       int
	assignments          []model.Assignment
	listErr              error

	updateCalls                int
	receivedUpdateAssignmentID string
	receivedExpectedVersion    int
	receivedUpdateTitle        string
	receivedUpdateDescription  *string
	receivedUpdateDueAt        *time.Time
	receivedUpdateMaxScore     *string
	updatedAssignment          *model.Assignment
	updateErr                  error

	statusUpdateCalls             int
	receivedStatusAssignmentID    string
	receivedStatusExpectedVersion int
	receivedExpectedStatus        string
	receivedNewStatus             string
	statusUpdatedAssignment       *model.Assignment
	statusUpdateErr               error
}

func (f *fakeAssignmentRepository) Create(
	ctx context.Context,
	courseID string,
	creatorID string,
	title string,
	description *string,
	dueAt *time.Time,
	maxScore *string,
) (*model.Assignment, error) {
	f.createCalled = true
	f.receivedCourseID = courseID
	f.receivedCreatorID = creatorID
	f.receivedInput = CreateAssignmentInput{
		Title:       title,
		Description: description,
		DueAt:       dueAt,
		MaxScore:    maxScore,
	}

	if f.err != nil {
		return nil, f.err
	}

	return f.assignment, nil
}

// GetByID 模拟按作业编号查询。
func (f *fakeAssignmentRepository) GetByID(
	ctx context.Context,
	assignmentID string,
) (*model.Assignment, error) {
	f.getCalled = true
	f.receivedAssignmentID = assignmentID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.assignment, nil
}

// ListByCourse 模拟按课程、状态和分页参数查询作业。
func (f *fakeAssignmentRepository) ListByCourse(
	ctx context.Context,
	courseID string,
	statuses []string,
	limit int,
	offset int,
) ([]model.Assignment, error) {
	f.listCalled = true
	f.receivedListCourseID = courseID
	f.receivedStatuses = append([]string(nil), statuses...)
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.assignments, nil
}

// UpdateStatus 记录状态更新参数，并模拟返回递增版本后的新作业。
func (f *fakeAssignmentRepository) UpdateStatus(
	ctx context.Context,
	assignmentID string,
	expectedVersion int,
	expectedStatus string,
	newStatus string,
) (*model.Assignment, error) {
	f.statusUpdateCalls++
	f.receivedStatusAssignmentID = assignmentID
	f.receivedStatusExpectedVersion = expectedVersion
	f.receivedExpectedStatus = expectedStatus
	f.receivedNewStatus = newStatus

	if f.statusUpdateErr != nil {
		return nil, f.statusUpdateErr
	}

	// 返回新对象，避免修改 GetByID 提供的原始作业。
	updated := *f.assignment
	updated.Status = newStatus
	updated.Version++
	updated.UpdatedAt = updated.UpdatedAt.Add(time.Second)

	f.statusUpdatedAssignment = &updated
	return f.statusUpdatedAssignment, nil
}

// UpdateDetails 记录保存参数，并模拟仓储返回更新后的完整记录。
func (f *fakeAssignmentRepository) UpdateDetails(
	ctx context.Context,
	assignmentID string,
	expectedVersion int,
	title string,
	description *string,
	dueAt *time.Time,
	maxScore *string,
) (*model.Assignment, error) {
	f.updateCalls++
	f.receivedUpdateAssignmentID = assignmentID
	f.receivedExpectedVersion = expectedVersion
	f.receivedUpdateTitle = title
	f.receivedUpdateDescription = description
	f.receivedUpdateDueAt = dueAt
	f.receivedUpdateMaxScore = maxScore

	if f.updateErr != nil {
		return nil, f.updateErr
	}

	// 创建新记录，不修改 GetByID 返回的原始对象。
	updated := *f.assignment
	updated.Title = title
	updated.Description = description
	updated.DueAt = dueAt
	updated.MaxScore = maxScore
	updated.Version++
	updated.UpdatedAt = updated.UpdatedAt.Add(time.Second)

	f.updatedAssignment = &updated
	return f.updatedAssignment, nil
}

// fakeAssignmentEnrollmentChecker 模拟学生的有效选课检查。
type fakeAssignmentEnrollmentChecker struct {
	called            bool
	receivedCourseID  string
	receivedStudentID string
	exists            bool
	err               error
}

func (f *fakeAssignmentEnrollmentChecker) HasActiveEnrollment(
	ctx context.Context,
	courseID string,
	studentID string,
) (bool, error) {
	f.called = true
	f.receivedCourseID = courseID
	f.receivedStudentID = studentID

	if f.err != nil {
		return false, f.err
	}

	return f.exists, nil
}

type assignmentServiceTestFixture struct {
	users       *fakeAssignmentUserReader
	courses     *fakeAssignmentCourseReader
	assignments *fakeAssignmentRepository
	enrollments *fakeAssignmentEnrollmentChecker
	service     *AssignmentService
}

// newAssignmentServiceTestFixture 提供默认的正常教师及其草稿课程。
func newAssignmentServiceTestFixture() *assignmentServiceTestFixture {
	f := &assignmentServiceTestFixture{
		users: &fakeAssignmentUserReader{
			user: &model.User{
				ID:     "teacher-123",
				Role:   model.UserRoleTeacher,
				Status: model.UserStatusActive,
			},
		},
		courses: &fakeAssignmentCourseReader{
			course: &model.Course{
				ID:        assignmentTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusDraft,
			},
		},
		assignments: &fakeAssignmentRepository{
			assignment: &model.Assignment{
				ID:        assignmentTestID,
				CourseID:  assignmentTestCourseID,
				CreatorID: "teacher-123",
				Status:    model.AssignmentStatusDraft,
				Version:   1,
			},
		},
		enrollments: &fakeAssignmentEnrollmentChecker{},
	}

	f.service = NewAssignmentService(
		f.users,
		f.courses,
		f.assignments,
		f.enrollments,
	)

	return f
}

func TestAssignmentService_CreateAssignment(t *testing.T) {
	tests := []struct {
		name         string
		userID       string
		role         string
		courseStatus string
	}{
		{
			name:         "所属教师在草稿课程中创建",
			userID:       "teacher-123",
			role:         model.UserRoleTeacher,
			courseStatus: model.CourseStatusDraft,
		},
		{
			name:         "所属教师在已发布课程中创建",
			userID:       "teacher-123",
			role:         model.UserRoleTeacher,
			courseStatus: model.CourseStatusPublished,
		},
		{
			name:         "管理员在草稿课程中创建",
			userID:       "admin-123",
			role:         model.UserRoleAdmin,
			courseStatus: model.CourseStatusDraft,
		},
		{
			name:         "管理员在已发布课程中创建",
			userID:       "admin-123",
			role:         model.UserRoleAdmin,
			courseStatus: model.CourseStatusPublished,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = test.userID
			f.users.user.Role = test.role
			f.courses.course.Status = test.courseStatus

			description := "  完成课程练习  "
			maxScore := "  00099.5  "
			dueAt := time.Date(
				2026, time.September, 20,
				18, 0, 0, 0, time.UTC,
			)

			input := CreateAssignmentInput{
				Title:       "  Go 基础作业  ",
				Description: &description,
				DueAt:       &dueAt,
				MaxScore:    &maxScore,
			}

			got, err := f.service.CreateAssignment(
				context.Background(),
				test.userID,
				assignmentTestCourseID,
				input,
			)
			if err != nil {
				t.Fatal(err)
			}

			if !f.users.called ||
				f.users.receivedUserID != test.userID {
				t.Fatal("没有按当前用户编号查询用户")
			}

			if !f.courses.called ||
				f.courses.receivedCourseID != assignmentTestCourseID {
				t.Fatal("没有按请求中的课程编号查询课程")
			}

			if !f.assignments.createCalled {
				t.Fatal("应当调用作业创建方法")
			}

			if f.assignments.receivedCourseID != assignmentTestCourseID {
				t.Fatal("传入仓储的课程编号错误")
			}

			// 管理员创建时，创建人必须是管理员，而不是课程所属教师。
			if f.assignments.receivedCreatorID != test.userID {
				t.Fatal("创建人必须是实际操作者")
			}

			received := f.assignments.receivedInput

			if received.Title != "Go 基础作业" {
				t.Fatal("标题没有正确清理首尾空白")
			}

			if received.Description == nil ||
				*received.Description != "完成课程练习" {
				t.Fatal("描述没有正确清理首尾空白")
			}

			if received.MaxScore == nil ||
				*received.MaxScore != "99.50" {
				t.Fatal("满分没有规范化为两位小数")
			}

			if received.DueAt == nil ||
				!received.DueAt.Equal(dueAt) {
				t.Fatal("截止时间传递错误")
			}

			if got != f.assignments.assignment {
				t.Fatal("应当直接返回仓储创建的作业")
			}

			if input.Title != "  Go 基础作业  " ||
				description != "  完成课程练习  " ||
				maxScore != "  00099.5  " {
				t.Fatal("业务方法不应修改调用方的原始文本")
			}
		})
	}
}

func TestAssignmentService_CreateAssignment_OptionalFields(t *testing.T) {
	blankDescription := " \t\n "
	pastDueAt := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	tests := []struct {
		name        string
		description *string
		dueAt       *time.Time
	}{
		{name: "可选字段均未提供"},
		{
			name:        "空白描述转为未设置",
			description: &blankDescription,
		},
		{
			name:  "草稿允许过去的截止时间",
			dueAt: &pastDueAt,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()

			// 同时覆盖标题恰好为 120 个中文字符的边界。
			title := strings.Repeat("课", 120)

			_, err := f.service.CreateAssignment(
				context.Background(),
				"teacher-123",
				assignmentTestCourseID,
				CreateAssignmentInput{
					Title:       title,
					Description: test.description,
					DueAt:       test.dueAt,
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			if !f.assignments.createCalled {
				t.Fatal("合法输入应当调用创建方法")
			}

			received := f.assignments.receivedInput

			if received.Title != title {
				t.Fatal("120 个中文字符的标题应当保留")
			}

			if received.Description != nil || received.MaxScore != nil {
				t.Fatal("未设置的可选文本应当保持 nil")
			}

			if test.dueAt == nil {
				if received.DueAt != nil {
					t.Fatal("未设置的截止时间应当保持 nil")
				}
			} else if received.DueAt == nil ||
				!received.DueAt.Equal(*test.dueAt) {
				t.Fatal("截止时间没有正确传递")
			}
		})
	}
}

func TestAssignmentService_CreateAssignment_Forbidden(t *testing.T) {
	tests := []struct {
		name         string
		userID       string
		role         string
		userStatus   string
		courseStatus string
		expected     error
	}{
		{
			name:         "学生不能创建",
			userID:       "student-123",
			role:         model.UserRoleStudent,
			userStatus:   model.UserStatusActive,
			courseStatus: model.CourseStatusPublished,
			expected:     ErrAssignmentCreationForbidden,
		},
		{
			name:         "其他教师不能创建",
			userID:       "other-teacher",
			role:         model.UserRoleTeacher,
			userStatus:   model.UserStatusActive,
			courseStatus: model.CourseStatusDraft,
			expected:     ErrAssignmentCreationForbidden,
		},
		{
			name:         "停用教师不能创建",
			userID:       "teacher-123",
			role:         model.UserRoleTeacher,
			userStatus:   model.UserStatusDisabled,
			courseStatus: model.CourseStatusDraft,
			expected:     ErrUserDisabled,
		},
		{
			name:         "停用管理员不能创建",
			userID:       "admin-123",
			role:         model.UserRoleAdmin,
			userStatus:   model.UserStatusDisabled,
			courseStatus: model.CourseStatusDraft,
			expected:     ErrUserDisabled,
		},
		{
			name:         "所属教师不能在归档课程中创建",
			userID:       "teacher-123",
			role:         model.UserRoleTeacher,
			userStatus:   model.UserStatusActive,
			courseStatus: model.CourseStatusArchived,
			expected:     ErrArchivedCourseAssignmentCreation,
		},
		{
			name:         "管理员不能在归档课程中创建",
			userID:       "admin-123",
			role:         model.UserRoleAdmin,
			userStatus:   model.UserStatusActive,
			courseStatus: model.CourseStatusArchived,
			expected:     ErrArchivedCourseAssignmentCreation,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = test.userID
			f.users.user.Role = test.role
			f.users.user.Status = test.userStatus
			f.courses.course.Status = test.courseStatus

			got, err := f.service.CreateAssignment(
				context.Background(),
				test.userID,
				assignmentTestCourseID,
				CreateAssignmentInput{Title: "课程作业"},
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}

			if got != nil || f.assignments.createCalled {
				t.Fatal("权限或状态不满足时，不应创建作业")
			}

			if test.userStatus == model.UserStatusDisabled &&
				f.courses.called {
				t.Fatal("停用用户不应继续查询课程")
			}
		})
	}
}

func TestAssignmentService_CreateAssignment_InvalidCourseID(t *testing.T) {
	f := newAssignmentServiceTestFixture()

	got, err := f.service.CreateAssignment(
		context.Background(),
		"teacher-123",
		"invalid-course-id",
		CreateAssignmentInput{Title: "课程作业"},
	)

	if !errors.Is(err, ErrInvalidCourseID) {
		t.Fatalf("预期课程编号格式错误，实际为 %v", err)
	}

	if got != nil {
		t.Fatal("失败时不应返回作业")
	}

	if f.users.called || f.courses.called || f.assignments.createCalled {
		t.Fatal("课程编号无效时，不应调用数据访问依赖")
	}
}

func TestAssignmentService_CreateAssignment_InvalidFields(t *testing.T) {
	zeroTime := time.Time{}
	invalidYear := time.Date(
		10000, time.January, 1,
		0, 0, 0, 0, time.UTC,
	)
	tooPreciseScore := "100.001"

	tests := []struct {
		name     string
		input    CreateAssignmentInput
		expected error
	}{
		{
			name:     "标题为空白",
			input:    CreateAssignmentInput{Title: " \t "},
			expected: ErrInvalidAssignmentTitle,
		},
		{
			name: "标题超过120个字符",
			input: CreateAssignmentInput{
				Title: strings.Repeat("课", 121),
			},
			expected: ErrInvalidAssignmentTitle,
		},
		{
			name: "标题编码无效",
			input: CreateAssignmentInput{
				Title: string([]byte{0xff}),
			},
			expected: ErrInvalidAssignmentTitle,
		},
		{
			name: "截止时间为零值",
			input: CreateAssignmentInput{
				Title: "课程作业",
				DueAt: &zeroTime,
			},
			expected: ErrInvalidAssignmentDueAt,
		},
		{
			name: "截止时间年份越界",
			input: CreateAssignmentInput{
				Title: "课程作业",
				DueAt: &invalidYear,
			},
			expected: ErrInvalidAssignmentDueAt,
		},
		{
			name: "满分超过两位小数",
			input: CreateAssignmentInput{
				Title:    "课程作业",
				MaxScore: &tooPreciseScore,
			},
			expected: ErrInvalidAssignmentMaxScore,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()

			got, err := f.service.CreateAssignment(
				context.Background(),
				"teacher-123",
				assignmentTestCourseID,
				test.input,
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}

			if got != nil || f.assignments.createCalled {
				t.Fatal("字段无效时，不应创建作业")
			}
		})
	}
}

func TestAssignmentService_CreateAssignment_DependencyErrors(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		err   error
	}{
		{
			name:  "用户不存在",
			stage: "user", // 用户查询阶段。
			err:   repository.ErrUserNotFound,
		},
		{
			name:  "用户查询失败",
			stage: "user",
			err:   errors.New("用户查询失败"),
		},
		{
			name:  "课程不存在",
			stage: "course", // 课程查询阶段。
			err:   repository.ErrCourseNotFound,
		},
		{
			name:  "课程查询失败",
			stage: "course",
			err:   errors.New("课程查询失败"),
		},
		{
			name:  "作业创建失败",
			stage: "create", // 作业写入阶段。
			err:   errors.New("作业写入失败"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()

			switch test.stage {
			case "user":
				f.users.err = test.err
			case "course":
				f.courses.err = test.err
			case "create":
				f.assignments.err = test.err
			}

			got, err := f.service.CreateAssignment(
				context.Background(),
				"teacher-123",
				assignmentTestCourseID,
				CreateAssignmentInput{Title: "课程作业"},
			)

			if !errors.Is(err, test.err) {
				t.Fatalf("应当返回原始依赖错误，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("失败时不应返回作业")
			}

			wantCourseCall := test.stage != "user"
			wantCreateCall := test.stage == "create"

			if !f.users.called ||
				f.courses.called != wantCourseCall ||
				f.assignments.createCalled != wantCreateCall {
				t.Fatal("依赖出错后，不应继续执行后续步骤")
			}
		})
	}
}

func TestAssignmentService_MaxScoreValidation(t *testing.T) {
	tests := []struct {
		name    string
		input   *string
		want    string
		wantErr bool
	}{
		{name: "未设置"},
		{
			name:  "整数补齐小数",
			input: assignmentTestString("100"),
			want:  "100.00",
		},
		{
			name:  "一位小数补齐",
			input: assignmentTestString("99.5"),
			want:  "99.50",
		},
		{
			name:  "两位小数保持",
			input: assignmentTestString("99.25"),
			want:  "99.25",
		},
		{
			name:  "清理空白和前导零",
			input: assignmentTestString("  000100.5  "),
			want:  "100.50",
		},
		{
			name:  "允许最小满分",
			input: assignmentTestString("0.01"),
			want:  "0.01",
		},
		{
			name:  "允许最大满分",
			input: assignmentTestString("999999.99"),
			want:  "999999.99",
		},
		{name: "空字符串", input: assignmentTestString(""), wantErr: true},
		{name: "空白字符串", input: assignmentTestString(" \t "), wantErr: true},
		{name: "零", input: assignmentTestString("0"), wantErr: true},
		{name: "小数零", input: assignmentTestString("0.00"), wantErr: true},
		{name: "前导零组成的零", input: assignmentTestString("000.00"), wantErr: true},
		{name: "负数", input: assignmentTestString("-1"), wantErr: true},
		{name: "超过上限", input: assignmentTestString("1000000.00"), wantErr: true},
		{name: "三位小数", input: assignmentTestString("1.234"), wantErr: true},
		{name: "末尾零也不能超精度", input: assignmentTestString("1.230"), wantErr: true},
		{name: "缺少整数部分", input: assignmentTestString(".5"), wantErr: true},
		{name: "缺少小数部分", input: assignmentTestString("1."), wantErr: true},
		{name: "多个小数点", input: assignmentTestString("1.2.3"), wantErr: true},
		{name: "科学计数法", input: assignmentTestString("1e2"), wantErr: true},
		{name: "非数值标记", input: assignmentTestString("NaN"), wantErr: true},
		{name: "无穷大标记", input: assignmentTestString("Infinity"), wantErr: true},
		{name: "非数字文本", input: assignmentTestString("abc"), wantErr: true},
		{name: "全角数字", input: assignmentTestString("１００"), wantErr: true},
		{name: "内部空格", input: assignmentTestString("1 00"), wantErr: true},
		{name: "显式正号", input: assignmentTestString("+100"), wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var original string
			if test.input != nil {
				original = *test.input
			}

			got, err := normalizeAssignmentMaxScore(test.input)

			if test.input != nil && *test.input != original {
				t.Fatal("规范化过程不应修改原始字符串")
			}

			if test.wantErr {
				if !errors.Is(err, ErrInvalidAssignmentMaxScore) {
					t.Fatalf("预期满分校验错误，实际为 %v", err)
				}
				if got != nil {
					t.Fatal("校验失败时不应返回满分")
				}
				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if test.input == nil {
				if got != nil {
					t.Fatal("未设置满分时，应当保持 nil")
				}
				return
			}

			if got == nil || *got != test.want {
				t.Fatalf("满分规范化结果错误，预期 %s，实际为 %v", test.want, got)
			}
		})
	}
}

func assignmentTestString(value string) *string {
	return &value
}

func TestAssignmentService_GetAssignment_Managers(t *testing.T) {
	managers := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "课程所属教师",
			userID: "teacher-123",
			role:   model.UserRoleTeacher,
		},
		{
			name:   "管理员",
			userID: "admin-123",
			role:   model.UserRoleAdmin,
		},
	}

	courseStatuses := []string{
		model.CourseStatusDraft,
		model.CourseStatusPublished,
		model.CourseStatusArchived,
	}

	assignmentStatuses := []string{
		model.AssignmentStatusDraft,
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	}

	for _, manager := range managers {
		for _, courseStatus := range courseStatuses {
			for _, assignmentStatus := range assignmentStatuses {
				name := manager.name + "/" +
					courseStatus + "/" + assignmentStatus

				t.Run(name, func(t *testing.T) {
					f := newAssignmentServiceTestFixture()
					f.users.user.ID = manager.userID
					f.users.user.Role = manager.role
					f.courses.course.Status = courseStatus
					f.assignments.assignment.Status = assignmentStatus

					// 管理权限不要求当前用户是作业创建人。
					f.assignments.assignment.CreatorID = "another-creator"

					f.enrollments.err = errors.New(
						"管理者不应触发选课检查",
					)

					got, err := f.service.GetAssignment(
						context.Background(),
						manager.userID,
						assignmentTestID,
					)
					if err != nil {
						t.Fatal(err)
					}

					if got != f.assignments.assignment {
						t.Fatal("应当返回仓储查询到的完整作业")
					}

					if !f.users.called ||
						f.users.receivedUserID != manager.userID {
						t.Fatal("当前用户查询参数错误")
					}

					if !f.assignments.getCalled ||
						f.assignments.receivedAssignmentID != assignmentTestID {
						t.Fatal("作业查询参数错误")
					}

					if !f.courses.called ||
						f.courses.receivedCourseID !=
							f.assignments.assignment.CourseID {
						t.Fatal("应当查询作业实际所属的课程")
					}

					if f.enrollments.called {
						t.Fatal("管理者不需要学生选课关系")
					}

					if f.assignments.createCalled {
						t.Fatal("详情查询不应创建作业")
					}
				})
			}
		}
	}
}

func TestAssignmentService_GetAssignment_Student(t *testing.T) {
	statuses := []string{
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	}

	for _, status := range statuses {
		t.Run(status, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = "student-123"
			f.users.user.Role = model.UserRoleStudent
			f.courses.course.Status = model.CourseStatusPublished
			f.assignments.assignment.Status = status
			f.enrollments.exists = true

			pastDueAt := time.Date(
				2020, time.January, 1,
				12, 0, 0, 0, time.UTC,
			)
			f.assignments.assignment.DueAt = &pastDueAt

			got, err := f.service.GetAssignment(
				context.Background(),
				"student-123",
				assignmentTestID,
			)
			if err != nil {
				t.Fatal(err)
			}

			if got != f.assignments.assignment {
				t.Fatal("应当返回查询到的完整作业")
			}

			if !f.enrollments.called {
				t.Fatal("学生查看作业必须检查有效选课关系")
			}

			if f.enrollments.receivedCourseID != assignmentTestCourseID ||
				f.enrollments.receivedStudentID != "student-123" {
				t.Fatal("选课检查使用的课程或学生编号错误")
			}

			if f.assignments.createCalled {
				t.Fatal("详情查询不应创建作业")
			}
		})
	}
}

func TestAssignmentService_GetAssignment_Forbidden(t *testing.T) {
	tests := []struct {
		name               string
		userID             string
		role               string
		courseStatus       string
		assignmentStatus   string
		enrolled           bool
		isCreator          bool
		wantEnrollmentCall bool
	}{
		{
			name:             "学生不能查看草稿作业",
			userID:           "student-123",
			role:             model.UserRoleStudent,
			courseStatus:     model.CourseStatusPublished,
			assignmentStatus: model.AssignmentStatusDraft,
			enrolled:         true,
		},
		{
			name:               "学生没有有效选课关系",
			userID:             "student-123",
			role:               model.UserRoleStudent,
			courseStatus:       model.CourseStatusPublished,
			assignmentStatus:   model.AssignmentStatusPublished,
			wantEnrollmentCall: true,
		},
		{
			name:             "学生不能查看草稿课程中的作业",
			userID:           "student-123",
			role:             model.UserRoleStudent,
			courseStatus:     model.CourseStatusDraft,
			assignmentStatus: model.AssignmentStatusPublished,
			enrolled:         true,
		},
		{
			name:             "学生不能查看归档课程中的作业",
			userID:           "student-123",
			role:             model.UserRoleStudent,
			courseStatus:     model.CourseStatusArchived,
			assignmentStatus: model.AssignmentStatusPublished,
			enrolled:         true,
		},
		{
			name:             "其他教师即使是创建人也不能查看",
			userID:           "other-teacher",
			role:             model.UserRoleTeacher,
			courseStatus:     model.CourseStatusPublished,
			assignmentStatus: model.AssignmentStatusPublished,
			enrolled:         true,
			isCreator:        true,
		},
		{
			name:             "未知角色不能查看",
			userID:           "unknown-user",
			role:             "unknown",
			courseStatus:     model.CourseStatusPublished,
			assignmentStatus: model.AssignmentStatusPublished,
			enrolled:         true,
		},
		{
			name:             "学生不能查看未明确允许的作业状态",
			userID:           "student-123",
			role:             model.UserRoleStudent,
			courseStatus:     model.CourseStatusPublished,
			assignmentStatus: "unknown",
			enrolled:         true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = test.userID
			f.users.user.Role = test.role
			f.courses.course.Status = test.courseStatus
			f.assignments.assignment.Status = test.assignmentStatus
			f.enrollments.exists = test.enrolled

			if test.isCreator {
				f.assignments.assignment.CreatorID = test.userID
			}

			got, err := f.service.GetAssignment(
				context.Background(),
				test.userID,
				assignmentTestID,
			)

			if !errors.Is(err, ErrAssignmentAccessForbidden) {
				t.Fatalf("预期无权查看错误，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("无权查看时，不应返回作业内容")
			}

			if f.enrollments.called != test.wantEnrollmentCall {
				t.Fatal("选课检查调用情况不符合预期")
			}

			if f.assignments.createCalled {
				t.Fatal("详情查询不应创建作业")
			}
		})
	}
}

func TestAssignmentService_GetAssignment_UserDisabled(t *testing.T) {
	roles := []string{
		model.UserRoleStudent,
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {
		t.Run(role, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.Role = role
			f.users.user.Status = model.UserStatusDisabled

			got, err := f.service.GetAssignment(
				context.Background(),
				f.users.user.ID,
				assignmentTestID,
			)

			if !errors.Is(err, ErrUserDisabled) {
				t.Fatalf("预期用户停用错误，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("停用用户不应获得作业内容")
			}

			if f.assignments.getCalled ||
				f.courses.called ||
				f.enrollments.called ||
				f.assignments.createCalled {
				t.Fatal("确认用户停用后，不应继续访问作业及课程数据")
			}
		})
	}
}

func TestAssignmentService_GetAssignment_InvalidID(t *testing.T) {
	tests := []struct {
		name string
		id   string
	}{
		{name: "空编号", id: ""},
		{name: "普通字符串", id: "assignment-123"},
		{
			name: "缺少分隔符",
			id:   "77777777777777777777777777777777",
		},
		{
			name: "分隔符错误",
			id:   "77777777_7777-7777-7777-777777777777",
		},
		{
			name: "包含非十六进制字符",
			id:   "g7777777-7777-7777-7777-777777777777",
		},
		{
			name: "其他位置出现多余分隔符",
			id:   "77777777-7777-7777-7777-7777777777--",
		},
		{
			name: "包含额外空白",
			id:   assignmentTestID + " ",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()

			got, err := f.service.GetAssignment(
				context.Background(),
				"teacher-123",
				test.id,
			)

			if !errors.Is(err, ErrInvalidAssignmentID) {
				t.Fatalf("预期作业编号格式错误，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("失败时不应返回作业")
			}

			if f.users.called ||
				f.assignments.getCalled ||
				f.courses.called ||
				f.enrollments.called ||
				f.assignments.createCalled {
				t.Fatal("作业编号格式无效时，不应调用数据访问依赖")
			}
		})
	}
}

func TestAssignmentService_GetAssignment_DependencyErrors(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		err   error
	}{
		{
			name:  "用户不存在",
			stage: "用户",
			err:   repository.ErrUserNotFound,
		},
		{
			name:  "用户查询失败",
			stage: "用户",
			err:   errors.New("用户查询失败"),
		},
		{
			name:  "作业不存在",
			stage: "作业",
			err:   repository.ErrAssignmentNotFound,
		},
		{
			name:  "作业查询失败",
			stage: "作业",
			err:   errors.New("作业查询失败"),
		},
		{
			name:  "课程不存在",
			stage: "课程",
			err:   repository.ErrCourseNotFound,
		},
		{
			name:  "课程查询失败",
			stage: "课程",
			err:   errors.New("课程查询失败"),
		},
		{
			name:  "选课关系查询失败",
			stage: "选课",
			err:   errors.New("选课关系查询失败"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = "student-123"
			f.users.user.Role = model.UserRoleStudent
			f.courses.course.Status = model.CourseStatusPublished
			f.assignments.assignment.Status = model.AssignmentStatusPublished
			f.enrollments.exists = true

			switch test.stage {
			case "用户":
				f.users.err = test.err
			case "作业":
				f.assignments.getErr = test.err
			case "课程":
				f.courses.err = test.err
			case "选课":
				f.enrollments.err = test.err
			}

			got, err := f.service.GetAssignment(
				context.Background(),
				"student-123",
				assignmentTestID,
			)

			if !errors.Is(err, test.err) {
				t.Fatalf("应当返回原始依赖错误，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("依赖失败时不应返回作业内容")
			}

			wantAssignmentCall := test.stage != "用户"
			wantCourseCall := test.stage == "课程" || test.stage == "选课"
			wantEnrollmentCall := test.stage == "选课"

			if !f.users.called ||
				f.assignments.getCalled != wantAssignmentCall ||
				f.courses.called != wantCourseCall ||
				f.enrollments.called != wantEnrollmentCall {
				t.Fatal("依赖失败后，不应继续执行后续查询")
			}

			if f.assignments.createCalled {
				t.Fatal("详情查询不应创建作业")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_Access(t *testing.T) {
	allStatuses := []string{
		model.AssignmentStatusDraft,
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	}
	studentStatuses := []string{
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	}

	tests := []struct {
		name           string
		userID         string
		role           string
		courseStatus   string
		wantStatuses   []string
		wantEnrollment bool
	}{
		{
			name:   "所属教师查看草稿课程",
			userID: "teacher-123", role: model.UserRoleTeacher,
			courseStatus: model.CourseStatusDraft,
			wantStatuses: allStatuses,
		},
		{
			name:   "所属教师查看已发布课程",
			userID: "teacher-123", role: model.UserRoleTeacher,
			courseStatus: model.CourseStatusPublished,
			wantStatuses: allStatuses,
		},
		{
			name:   "所属教师查看归档课程",
			userID: "teacher-123", role: model.UserRoleTeacher,
			courseStatus: model.CourseStatusArchived,
			wantStatuses: allStatuses,
		},
		{
			name:   "管理员查看草稿课程",
			userID: "admin-123", role: model.UserRoleAdmin,
			courseStatus: model.CourseStatusDraft,
			wantStatuses: allStatuses,
		},
		{
			name:   "管理员查看已发布课程",
			userID: "admin-123", role: model.UserRoleAdmin,
			courseStatus: model.CourseStatusPublished,
			wantStatuses: allStatuses,
		},
		{
			name:   "管理员查看归档课程",
			userID: "admin-123", role: model.UserRoleAdmin,
			courseStatus: model.CourseStatusArchived,
			wantStatuses: allStatuses,
		},
		{
			name:   "有效选课学生查看已发布课程",
			userID: "student-123", role: model.UserRoleStudent,
			courseStatus: model.CourseStatusPublished,
			wantStatuses: studentStatuses, wantEnrollment: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = tt.userID
			f.users.user.Role = tt.role
			f.courses.course.Status = tt.courseStatus
			f.enrollments.exists = true

			// 管理者不应进入选课检查。
			if !tt.wantEnrollment {
				f.enrollments.err = errors.New("不应检查管理者的选课关系")
			}

			want := []model.Assignment{
				{
					ID:        assignmentTestID,
					CourseID:  assignmentTestCourseID,
					CreatorID: "another-creator",
					Title:     "课程作业",
					Status:    model.AssignmentStatusPublished,
					Version:   2,
				},
			}
			f.assignments.assignments = want

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				tt.userID,
				assignmentTestCourseID,
				15,
				5,
			)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, want) {
				t.Fatal("应原样返回仓储查询到的作业列表")
			}

			if !f.users.called || f.users.receivedUserID != tt.userID {
				t.Fatal("用户查询参数不正确")
			}
			if !f.courses.called ||
				f.courses.receivedCourseID != assignmentTestCourseID {
				t.Fatal("课程查询参数不正确")
			}
			if !f.assignments.listCalled ||
				f.assignments.receivedListCourseID != assignmentTestCourseID {
				t.Fatal("作业列表查询参数不正确")
			}

			if !reflect.DeepEqual(
				f.assignments.receivedStatuses,
				tt.wantStatuses,
			) {
				t.Fatalf(
					"状态范围错误：预期 %v，实际 %v",
					tt.wantStatuses,
					f.assignments.receivedStatuses,
				)
			}

			if f.assignments.receivedLimit != 15 ||
				f.assignments.receivedOffset != 5 {
				t.Fatal("分页参数传递错误")
			}

			if f.enrollments.called != tt.wantEnrollment {
				t.Fatal("选课检查调用情况不正确")
			}
			if tt.wantEnrollment &&
				(f.enrollments.receivedCourseID != assignmentTestCourseID ||
					f.enrollments.receivedStudentID != tt.userID) {
				t.Fatal("选课检查的课程或学生编号错误")
			}

			if f.assignments.createCalled || f.assignments.getCalled {
				t.Fatal("列表查询不应调用创建或单个作业详情方法")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_Forbidden(t *testing.T) {
	tests := []struct {
		name           string
		userID         string
		role           string
		courseStatus   string
		enrolled       bool
		wantEnrollment bool
	}{
		{
			name:   "其他教师不能查看",
			userID: "other-teacher", role: model.UserRoleTeacher,
			courseStatus: model.CourseStatusPublished,
			enrolled:     true,
		},
		{
			name:   "未知角色不能查看",
			userID: "unknown-user", role: "unknown",
			courseStatus: model.CourseStatusPublished,
			enrolled:     true,
		},
		{
			name:   "学生没有有效选课关系",
			userID: "student-123", role: model.UserRoleStudent,
			courseStatus:   model.CourseStatusPublished,
			wantEnrollment: true,
		},
		{
			name:   "学生不能查看草稿课程",
			userID: "student-123", role: model.UserRoleStudent,
			courseStatus: model.CourseStatusDraft,
			enrolled:     true,
		},
		{
			name:   "学生不能查看归档课程",
			userID: "student-123", role: model.UserRoleStudent,
			courseStatus: model.CourseStatusArchived,
			enrolled:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = tt.userID
			f.users.user.Role = tt.role
			f.courses.course.Status = tt.courseStatus
			f.enrollments.exists = tt.enrolled

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				tt.userID,
				assignmentTestCourseID,
				20,
				0,
			)

			if !errors.Is(err, ErrAssignmentAccessForbidden) {
				t.Fatalf("预期无权查看错误，实际为 %v", err)
			}
			if got != nil {
				t.Fatal("无权访问时不应返回作业")
			}
			if f.assignments.listCalled {
				t.Fatal("无权访问时不应查询作业列表")
			}
			if f.enrollments.called != tt.wantEnrollment {
				t.Fatal("选课检查调用情况不正确")
			}
			if f.assignments.createCalled || f.assignments.getCalled {
				t.Fatal("不应调用创建或详情方法")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_UserDisabled(t *testing.T) {
	for _, role := range []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
		model.UserRoleStudent,
	} {
		t.Run(role, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.Role = role
			f.users.user.Status = model.UserStatusDisabled

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				f.users.user.ID,
				assignmentTestCourseID,
				20,
				0,
			)

			if !errors.Is(err, ErrUserDisabled) {
				t.Fatalf("预期用户停用错误，实际为 %v", err)
			}
			if got != nil {
				t.Fatal("停用用户不应获得作业列表")
			}
			if !f.users.called {
				t.Fatal("必须查询当前用户状态")
			}
			if f.courses.called ||
				f.enrollments.called ||
				f.assignments.listCalled ||
				f.assignments.createCalled ||
				f.assignments.getCalled {
				t.Fatal("确认用户停用后，不应继续查询课程或作业")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_InvalidCourseID(t *testing.T) {
	tests := []struct {
		name string
		id   string
	}{
		{name: "空编号", id: ""},
		{name: "普通字符串", id: "course-123"},
		{
			name: "缺少分隔符",
			id:   strings.ReplaceAll(assignmentTestCourseID, "-", ""),
		},
		{
			name: "分隔符错误",
			id:   "66666666_6666-6666-6666-666666666666",
		},
		{
			name: "非十六进制字符",
			id:   "g6666666-6666-6666-6666-666666666666",
		},
		{
			name: "额外连字符",
			id:   "66666666-6666-6666-6666-6666666666--",
		},
		{name: "额外空白", id: assignmentTestCourseID + " "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				"teacher-123",
				tt.id,
				20,
				0,
			)

			if !errors.Is(err, ErrInvalidCourseID) {
				t.Fatalf("预期课程编号格式错误，实际为 %v", err)
			}
			if got != nil {
				t.Fatal("编号无效时不应返回作业")
			}
			if f.users.called ||
				f.courses.called ||
				f.enrollments.called ||
				f.assignments.listCalled ||
				f.assignments.createCalled ||
				f.assignments.getCalled {
				t.Fatal("编号格式无效时，不应访问数据依赖")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_Pagination(t *testing.T) {
	tests := []struct {
		name      string
		limit     int
		offset    int
		wantLimit int
		wantErr   bool
	}{
		{name: "默认数量", limit: 0, offset: 0, wantLimit: 20},
		{name: "默认数量保留偏移", limit: 0, offset: 7, wantLimit: 20},
		{name: "最小数量", limit: 1, offset: 0, wantLimit: 1},
		{name: "最大数量", limit: 100, offset: 12, wantLimit: 100},
		{name: "负数数量", limit: -1, offset: 0, wantErr: true},
		{name: "超过数量上限", limit: 101, offset: 0, wantErr: true},
		{name: "负数偏移", limit: 20, offset: -1, wantErr: true},
		{name: "默认数量也拒绝负偏移", limit: 0, offset: -1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.assignments.assignments = []model.Assignment{}

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				"teacher-123",
				assignmentTestCourseID,
				tt.limit,
				tt.offset,
			)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidAssignmentPagination) {
					t.Fatalf("预期分页参数错误，实际为 %v", err)
				}
				if got != nil || f.assignments.listCalled {
					t.Fatal("分页参数无效时，不应查询或返回作业列表")
				}
				return
			}

			if err != nil {
				t.Fatal(err)
			}
			if !f.assignments.listCalled {
				t.Fatal("合法分页参数应调用列表查询")
			}
			if f.assignments.receivedLimit != tt.wantLimit ||
				f.assignments.receivedOffset != tt.offset {
				t.Fatal("分页参数没有正确规范化或传递")
			}
			if got == nil || len(got) != 0 {
				t.Fatal("课程没有作业时，应正常返回非 nil 的空切片")
			}
		})
	}
}

func TestAssignmentService_ListCourseAssignments_DependencyErrors(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		err   error
	}{
		{
			name: "用户不存在", stage: "用户",
			err: repository.ErrUserNotFound,
		},
		{
			name: "用户查询失败", stage: "用户",
			err: errors.New("用户查询失败"),
		},
		{
			name: "课程不存在", stage: "课程",
			err: repository.ErrCourseNotFound,
		},
		{
			name: "课程查询失败", stage: "课程",
			err: errors.New("课程查询失败"),
		},
		{
			name: "选课关系查询失败", stage: "选课",
			err: errors.New("选课关系查询失败"),
		},
		{
			name: "作业列表查询失败", stage: "列表",
			err: errors.New("作业列表查询失败"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentServiceTestFixture()
			f.users.user.ID = "student-123"
			f.users.user.Role = model.UserRoleStudent
			f.courses.course.Status = model.CourseStatusPublished
			f.enrollments.exists = true

			switch tt.stage {
			case "用户":
				f.users.err = tt.err
			case "课程":
				f.courses.err = tt.err
			case "选课":
				f.enrollments.err = tt.err
			case "列表":
				f.assignments.listErr = tt.err
			}

			got, err := f.service.ListCourseAssignments(
				context.Background(),
				"student-123",
				assignmentTestCourseID,
				20,
				0,
			)

			if !errors.Is(err, tt.err) {
				t.Fatalf("应返回原始依赖错误，实际为 %v", err)
			}
			if got != nil {
				t.Fatal("查询失败时不应返回作业列表")
			}

			wantCourseCall := tt.stage != "用户"
			wantEnrollmentCall := tt.stage == "选课" || tt.stage == "列表"
			wantListCall := tt.stage == "列表"

			if !f.users.called ||
				f.courses.called != wantCourseCall ||
				f.enrollments.called != wantEnrollmentCall ||
				f.assignments.listCalled != wantListCall {
				t.Fatal("依赖失败后，不应继续执行后续查询")
			}
			if f.assignments.createCalled || f.assignments.getCalled {
				t.Fatal("列表查询不应调用创建或详情方法")
			}
		})
	}
}

// newAssignmentUpdateServiceTestFixture 提供内容完整、版本为 3 的草稿作业。
func newAssignmentUpdateServiceTestFixture() *assignmentServiceTestFixture {
	f := newAssignmentServiceTestFixture()

	description := "原始说明"
	dueAt := time.Date(2026, time.September, 20, 12, 0, 0, 0, time.UTC)
	maxScore := "80.00"

	assignment := f.assignments.assignment
	assignment.Title = "原始标题"
	assignment.Description = &description
	assignment.DueAt = &dueAt
	assignment.MaxScore = &maxScore
	assignment.Version = 3
	assignment.CreatorID = "another-creator"
	assignment.CreatedAt = time.Date(
		2026, time.September, 4, 10, 0, 0, 0, time.UTC,
	)
	assignment.UpdatedAt = assignment.CreatedAt.Add(time.Minute)

	return f
}

// validAssignmentUpdateTestInput 提供最小合法修改请求。
func validAssignmentUpdateTestInput() UpdateAssignmentDetailsInput {
	return UpdateAssignmentDetailsInput{
		ExpectedVersion: 3,
		TitleProvided:   true,
		Title:           assignmentTestString("修改后的标题"),
	}
}

// snapshotAssignmentUpdateTestRecord 复制记录和可选字段，避免快照共享指针。
func snapshotAssignmentUpdateTestRecord(
	assignment *model.Assignment,
) model.Assignment {
	snapshot := *assignment

	if assignment.Description != nil {
		value := *assignment.Description
		snapshot.Description = &value
	}
	if assignment.DueAt != nil {
		value := *assignment.DueAt
		snapshot.DueAt = &value
	}
	if assignment.MaxScore != nil {
		value := *assignment.MaxScore
		snapshot.MaxScore = &value
	}

	return snapshot
}

func TestAssignmentService_UpdateAssignmentDetails(t *testing.T) {
	managers := []struct {
		name   string
		userID string
		role   string
	}{
		{"所属教师", "teacher-123", model.UserRoleTeacher},
		{"管理员", "admin-123", model.UserRoleAdmin},
	}

	for _, manager := range managers {
		for _, courseStatus := range []string{
			model.CourseStatusDraft,
			model.CourseStatusPublished,
		} {
			t.Run(manager.name+"/"+courseStatus, func(t *testing.T) {
				f := newAssignmentUpdateServiceTestFixture()
				f.users.user.ID = manager.userID
				f.users.user.Role = manager.role
				f.courses.course.Status = courseStatus

				before := snapshotAssignmentUpdateTestRecord(
					f.assignments.assignment,
				)

				title := "  修改后的标题  "
				description := "  修改后的说明  "
				maxScore := "  00097.5  "
				// 与创建规则一致，草稿允许填写过去的截止时间。
				dueAt := time.Date(2020, time.January, 1, 12, 0, 0, 0, time.UTC)

				input := UpdateAssignmentDetailsInput{
					ExpectedVersion:     3,
					TitleProvided:       true,
					Title:               &title,
					DescriptionProvided: true,
					Description:         &description,
					DueAtProvided:       true,
					DueAt:               &dueAt,
					MaxScoreProvided:    true,
					MaxScore:            &maxScore,
				}

				got, err := f.service.UpdateAssignmentDetails(
					context.Background(),
					manager.userID,
					assignmentTestID,
					input,
				)
				if err != nil {
					t.Fatal(err)
				}

				if !f.users.called ||
					f.users.receivedUserID != manager.userID {
					t.Fatal("用户查询参数错误")
				}
				if !f.assignments.getCalled ||
					f.assignments.receivedAssignmentID != assignmentTestID {
					t.Fatal("作业查询参数错误")
				}
				if !f.courses.called ||
					f.courses.receivedCourseID != before.CourseID {
					t.Fatal("应根据作业记录查询所属课程")
				}

				if f.assignments.updateCalls != 1 ||
					f.assignments.receivedUpdateAssignmentID != assignmentTestID ||
					f.assignments.receivedExpectedVersion != 3 {
					t.Fatal("保存次数、作业编号或预期版本错误")
				}

				if f.assignments.receivedUpdateTitle != "修改后的标题" {
					t.Fatal("标题没有规范化")
				}
				if value := f.assignments.receivedUpdateDescription; value == nil || *value != "修改后的说明" {
					t.Fatal("说明没有规范化")
				}
				if value := f.assignments.receivedUpdateMaxScore; value == nil || *value != "97.50" {
					t.Fatal("满分没有规范化为精确的两位小数字符串")
				}
				if value := f.assignments.receivedUpdateDueAt; value == nil || !value.Equal(dueAt) {
					t.Fatal("截止时间传递错误")
				}

				if got == nil || got != f.assignments.updatedAssignment ||
					got.Version != 4 {
					t.Fatal("应返回仓储提供的新记录和新版本")
				}

				if f.assignments.createCalled ||
					f.assignments.listCalled ||
					f.enrollments.called {
					t.Fatal("修改作业不应调用创建、列表或选课检查")
				}

				if !reflect.DeepEqual(f.assignments.assignment, &before) {
					t.Fatal("不应修改读取到的原始作业对象")
				}
				if title != "  修改后的标题  " ||
					description != "  修改后的说明  " ||
					maxScore != "  00097.5  " {
					t.Fatal("不应修改调用方传入的原始字符串")
				}
			})
		}
	}
}

func TestAssignmentService_UpdateAssignmentDetails_PartialFields(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*UpdateAssignmentDetailsInput, *model.Assignment)
	}{
		{
			name: "只修改标题",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.TitleProvided = true
				input.Title = assignmentTestString("  新标题  ")
				want.Title = "新标题"
			},
		},
		{
			name: "只修改说明",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.DescriptionProvided = true
				input.Description = assignmentTestString("  新说明  ")
				want.Description = assignmentTestString("新说明")
			},
		},
		{
			name: "只修改截止时间",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				value := time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC)
				input.DueAtProvided = true
				input.DueAt = &value
				want.DueAt = &value
			},
		},
		{
			name: "只修改满分",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.MaxScoreProvided = true
				input.MaxScore = assignmentTestString("0008.5")
				want.MaxScore = assignmentTestString("8.50")
			},
		},
		{
			name: "明确清空说明",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.DescriptionProvided = true
				want.Description = nil
			},
		},
		{
			name: "空白说明转换为空值",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.DescriptionProvided = true
				input.Description = assignmentTestString(" \t ")
				want.Description = nil
			},
		},
		{
			name: "明确清空截止时间",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.DueAtProvided = true
				want.DueAt = nil
			},
		},
		{
			name: "明确清空满分",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.MaxScoreProvided = true
				want.MaxScore = nil
			},
		},
		{
			name: "没有提供标记的字段值必须忽略",
			prepare: func(input *UpdateAssignmentDetailsInput, want *model.Assignment) {
				input.TitleProvided = true
				input.Title = assignmentTestString(want.Title)

				// 这些字段没有提供标记，即使存在值，也不能参与修改或校验。
				input.Description = assignmentTestString("不应写入")
				input.DueAt = &time.Time{}
				input.MaxScore = assignmentTestString("不是数字")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentUpdateServiceTestFixture()
			before := snapshotAssignmentUpdateTestRecord(f.assignments.assignment)
			want := snapshotAssignmentUpdateTestRecord(f.assignments.assignment)
			input := UpdateAssignmentDetailsInput{ExpectedVersion: 3}
			tt.prepare(&input, &want)

			got, err := f.service.UpdateAssignmentDetails(
				context.Background(),
				"teacher-123",
				assignmentTestID,
				input,
			)
			if err != nil {
				t.Fatal(err)
			}

			if f.assignments.updateCalls != 1 {
				t.Fatal("合法修改应保存一次")
			}
			if f.assignments.receivedUpdateTitle != want.Title ||
				!reflect.DeepEqual(f.assignments.receivedUpdateDescription, want.Description) ||
				!reflect.DeepEqual(f.assignments.receivedUpdateDueAt, want.DueAt) ||
				!reflect.DeepEqual(f.assignments.receivedUpdateMaxScore, want.MaxScore) {
				t.Fatal("字段合并、保留或清空结果错误")
			}

			if got == nil || got != f.assignments.updatedAssignment ||
				got.Version != before.Version+1 {
				t.Fatal("应返回仓储更新结果")
			}
			if !reflect.DeepEqual(f.assignments.assignment, &before) {
				t.Fatal("字段合并不应修改原始作业")
			}
		})
	}
}

func TestAssignmentService_UpdateAssignmentDetails_Rejected(t *testing.T) {
	readErr := errors.New("模拟读取失败")
	writeErr := errors.New("模拟保存失败")

	type rejectedCase struct {
		name     string
		id       *string
		prepare  func(*assignmentServiceTestFixture, *UpdateAssignmentDetailsInput)
		expected error
		stopAt   string
	}

	tests := []rejectedCase{
		{
			name: "空作业编号", id: assignmentTestString(""),
			expected: ErrInvalidAssignmentID, stopAt: "输入",
		},
		{
			name: "错误作业编号", id: assignmentTestString("invalid-id"),
			expected: ErrInvalidAssignmentID, stopAt: "输入",
		},
		{
			name:     "编号包含额外连字符",
			id:       assignmentTestString("77777777-7777-7777-7777-7777777777--"),
			expected: ErrInvalidAssignmentID, stopAt: "输入",
		},
		{
			name: "没有修改字段",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				*input = UpdateAssignmentDetailsInput{ExpectedVersion: 3}
			},
			expected: ErrEmptyAssignmentUpdate, stopAt: "输入",
		},
		{
			name: "只有字段值但没有提供标记",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.TitleProvided = false
			},
			expected: ErrEmptyAssignmentUpdate, stopAt: "输入",
		},
		{
			name: "版本为零",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.ExpectedVersion = 0
			},
			expected: ErrInvalidAssignmentVersion, stopAt: "输入",
		},
		{
			name: "版本为负数",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.ExpectedVersion = -1
			},
			expected: ErrInvalidAssignmentVersion, stopAt: "输入",
		},
		{
			name: "版本没有递增空间",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.ExpectedVersion = 2147483647
			},
			expected: ErrInvalidAssignmentVersion, stopAt: "输入",
		},
		{
			name: "学生即使是创建人也不能修改",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.ID = "student-123"
				f.users.user.Role = model.UserRoleStudent
				f.assignments.assignment.CreatorID = "student-123"
			},
			expected: ErrAssignmentUpdateForbidden, stopAt: "课程",
		},
		{
			name: "其他教师即使是创建人也不能修改",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.ID = "other-teacher"
				f.assignments.assignment.CreatorID = "other-teacher"
			},
			expected: ErrAssignmentUpdateForbidden, stopAt: "课程",
		},
		{
			name: "未知角色不能修改",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.Role = "unknown"
			},
			expected: ErrAssignmentUpdateForbidden, stopAt: "课程",
		},
		{
			name: "所属教师不能修改归档课程作业",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.courses.course.Status = model.CourseStatusArchived
			},
			expected: ErrArchivedCourseAssignmentUpdate, stopAt: "课程",
		},
		{
			name: "管理员也不能修改归档课程作业",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.Role = model.UserRoleAdmin
				f.courses.course.Status = model.CourseStatusArchived
			},
			expected: ErrArchivedCourseAssignmentUpdate, stopAt: "课程",
		},
		{
			name: "管理员不能修改已发布作业",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.Role = model.UserRoleAdmin
				f.assignments.assignment.Status = model.AssignmentStatusPublished
			},
			expected: ErrAssignmentNotEditable, stopAt: "课程",
		},
		{
			name: "所属教师不能修改已关闭作业",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.assignment.Status = model.AssignmentStatusClosed
			},
			expected: ErrAssignmentNotEditable, stopAt: "课程",
		},
		{
			name: "未明确允许的作业状态不能修改",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.assignment.Status = "unknown"
			},
			expected: ErrAssignmentNotEditable, stopAt: "课程",
		},
		{
			name: "读取时发现旧版本",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.ExpectedVersion = 2
			},
			expected: repository.ErrAssignmentUpdateConflict, stopAt: "课程",
		},
		{
			name: "读取时发现不匹配的未来版本",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.ExpectedVersion = 4
			},
			expected: repository.ErrAssignmentUpdateConflict, stopAt: "课程",
		},
		{
			name: "标题不能清空",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.Title = nil
			},
			expected: ErrInvalidAssignmentTitle, stopAt: "课程",
		},
		{
			name: "标题不能是空白",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.Title = assignmentTestString(" \t ")
			},
			expected: ErrInvalidAssignmentTitle, stopAt: "课程",
		},
		{
			name: "标题不能超过字符上限",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.Title = assignmentTestString(strings.Repeat("课", 121))
			},
			expected: ErrInvalidAssignmentTitle, stopAt: "课程",
		},
		{
			name: "截止时间不能是零时间",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.DueAtProvided = true
				input.DueAt = &time.Time{}
			},
			expected: ErrInvalidAssignmentDueAt, stopAt: "课程",
		},
		{
			name: "截止时间年份不能越界",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				value := time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
				input.DueAtProvided = true
				input.DueAt = &value
			},
			expected: ErrInvalidAssignmentDueAt, stopAt: "课程",
		},
		{
			name: "空满分字符串不能代替清空",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.MaxScoreProvided = true
				input.MaxScore = assignmentTestString("")
			},
			expected: ErrInvalidAssignmentMaxScore, stopAt: "课程",
		},
		{
			name: "满分必须大于零",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.MaxScoreProvided = true
				input.MaxScore = assignmentTestString("0")
			},
			expected: ErrInvalidAssignmentMaxScore, stopAt: "课程",
		},
		{
			name: "满分最多两位小数",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				input.MaxScoreProvided = true
				input.MaxScore = assignmentTestString("1.234")
			},
			expected: ErrInvalidAssignmentMaxScore, stopAt: "课程",
		},
		{
			name: "用户不存在",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.err = repository.ErrUserNotFound
			},
			expected: repository.ErrUserNotFound, stopAt: "用户",
		},
		{
			name: "用户读取失败",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.err = readErr
			},
			expected: readErr, stopAt: "用户",
		},
		{
			name: "作业不存在",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.getErr = repository.ErrAssignmentNotFound
			},
			expected: repository.ErrAssignmentNotFound, stopAt: "作业",
		},
		{
			name: "作业读取失败",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.getErr = readErr
			},
			expected: readErr, stopAt: "作业",
		},
		{
			name: "课程不存在",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.courses.err = repository.ErrCourseNotFound
			},
			expected: repository.ErrCourseNotFound, stopAt: "课程",
		},
		{
			name: "课程读取失败",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.courses.err = readErr
			},
			expected: readErr, stopAt: "课程",
		},
		{
			name: "读取后保存时发生版本冲突",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.updateErr = repository.ErrAssignmentUpdateConflict
			},
			expected: repository.ErrAssignmentUpdateConflict, stopAt: "更新",
		},
		{
			name: "保存发生其他错误",
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.assignments.updateErr = writeErr
			},
			expected: writeErr, stopAt: "更新",
		},
	}

	// 三种角色都必须经过用户启用状态检查。
	for _, role := range []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
		model.UserRoleStudent,
	} {
		tests = append(tests, rejectedCase{
			name: "停用用户不能修改/" + role,
			prepare: func(f *assignmentServiceTestFixture, input *UpdateAssignmentDetailsInput) {
				f.users.user.Role = role
				f.users.user.Status = model.UserStatusDisabled
			},
			expected: ErrUserDisabled,
			stopAt:   "用户",
		})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentUpdateServiceTestFixture()
			input := validAssignmentUpdateTestInput()

			assignmentID := assignmentTestID
			if tt.id != nil {
				assignmentID = *tt.id
			}
			if tt.prepare != nil {
				tt.prepare(f, &input)
			}

			before := snapshotAssignmentUpdateTestRecord(f.assignments.assignment)

			got, err := f.service.UpdateAssignmentDetails(
				context.Background(),
				f.users.user.ID,
				assignmentID,
				input,
			)

			if !errors.Is(err, tt.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", tt.expected, err)
			}
			if got != nil {
				t.Fatal("修改失败时不应返回成功结果")
			}

			wantUserCall := tt.stopAt != "输入"
			wantAssignmentCall := tt.stopAt == "作业" ||
				tt.stopAt == "课程" || tt.stopAt == "更新"
			wantCourseCall := tt.stopAt == "课程" || tt.stopAt == "更新"
			wantUpdateCalls := 0
			if tt.stopAt == "更新" {
				wantUpdateCalls = 1
			}

			if f.users.called != wantUserCall ||
				f.assignments.getCalled != wantAssignmentCall ||
				f.courses.called != wantCourseCall ||
				f.assignments.updateCalls != wantUpdateCalls {
				t.Fatal("失败后不应继续访问后续依赖，也不应自动重试保存")
			}

			if wantUpdateCalls == 1 &&
				f.assignments.receivedExpectedVersion != input.ExpectedVersion {
				t.Fatal("保存必须使用客户端原始预期版本")
			}

			if f.assignments.createCalled ||
				f.assignments.listCalled ||
				f.enrollments.called {
				t.Fatal("修改过程不应调用创建、列表或选课检查")
			}

			if !reflect.DeepEqual(f.assignments.assignment, &before) {
				t.Fatal("失败时不应修改原始作业对象")
			}
		})
	}
}

func TestAssignmentService_UpdateAssignmentStatus(t *testing.T) {
	managers := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "所属教师",
			userID: "teacher-123",
			role:   model.UserRoleTeacher,
		},
		{
			name:   "管理员",
			userID: "admin-123",
			role:   model.UserRoleAdmin,
		},
	}

	transitions := []struct {
		name    string
		current string
		target  string
	}{
		{
			name:    "发布草稿",
			current: model.AssignmentStatusDraft,
			target:  model.AssignmentStatusPublished,
		},
		{
			name:    "关闭已发布作业",
			current: model.AssignmentStatusPublished,
			target:  model.AssignmentStatusClosed,
		},
	}

	courseStatuses := []string{
		model.CourseStatusDraft,
		model.CourseStatusPublished,
	}

	for _, manager := range managers {
		for _, courseStatus := range courseStatuses {
			for _, transition := range transitions {
				t.Run(
					manager.name+"/"+courseStatus+"/"+transition.name,
					func(t *testing.T) {
						f := newAssignmentUpdateServiceTestFixture()

						f.users.user.ID = manager.userID
						f.users.user.Role = manager.role
						f.courses.course.Status = courseStatus
						f.assignments.assignment.Status = transition.current
						f.assignments.assignment.Version = 3

						// 截止时间和满分不是发布或关闭的必填条件。
						f.assignments.assignment.DueAt = nil
						f.assignments.assignment.MaxScore = nil

						before := snapshotAssignmentUpdateTestRecord(
							f.assignments.assignment,
						)

						got, err := f.service.UpdateAssignmentStatus(
							context.Background(),
							manager.userID,
							assignmentTestID,
							UpdateAssignmentStatusInput{
								ExpectedVersion: 3,
								Status:          transition.target,
							},
						)
						if err != nil {
							t.Fatal(err)
						}

						if !f.users.called ||
							f.users.receivedUserID != manager.userID {
							t.Fatal("用户查询参数错误")
						}

						if !f.assignments.getCalled ||
							f.assignments.receivedAssignmentID != assignmentTestID {
							t.Fatal("作业查询参数错误")
						}

						if !f.courses.called ||
							f.courses.receivedCourseID != before.CourseID {
							t.Fatal("必须根据作业记录查询所属课程")
						}

						if f.assignments.statusUpdateCalls != 1 {
							t.Fatal("合法状态修改应保存一次")
						}

						if f.assignments.receivedStatusAssignmentID != assignmentTestID ||
							f.assignments.receivedStatusExpectedVersion != 3 ||
							f.assignments.receivedExpectedStatus != transition.current ||
							f.assignments.receivedNewStatus != transition.target {
							t.Fatal("状态更新参数传递错误")
						}

						if got == nil ||
							got != f.assignments.statusUpdatedAssignment ||
							got.Status != transition.target ||
							got.Version != 4 {
							t.Fatal("应返回仓储层提供的新状态和新版本")
						}

						if f.assignments.createCalled ||
							f.assignments.listCalled ||
							f.assignments.updateCalls != 0 ||
							f.enrollments.called {
							t.Fatal("状态修改不应调用其他作业操作或选课检查")
						}

						if !reflect.DeepEqual(
							f.assignments.assignment,
							&before,
						) {
							t.Fatal("业务层不应修改查询到的原始作业对象")
						}
					},
				)
			}
		}
	}
}

func TestAssignmentService_UpdateAssignmentStatus_Rejected(t *testing.T) {
	readErr := errors.New("模拟状态读取失败")
	writeErr := errors.New("模拟状态保存失败")

	type rejectedCase struct {
		name     string
		id       *string
		prepare  func(*assignmentServiceTestFixture, *UpdateAssignmentStatusInput)
		expected error
		stopAt   string
	}

	tests := []rejectedCase{
		{
			name:     "空作业编号",
			id:       assignmentTestString(""),
			expected: ErrInvalidAssignmentID,
			stopAt:   "输入",
		},
		{
			name:     "错误作业编号",
			id:       assignmentTestString("invalid-id"),
			expected: ErrInvalidAssignmentID,
			stopAt:   "输入",
		},
		{
			name: "编号包含额外连字符",
			id: assignmentTestString(
				"77777777-7777-7777-7777-7777777777--",
			),
			expected: ErrInvalidAssignmentID,
			stopAt:   "输入",
		},
		{
			name: "目标状态为空",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.Status = ""
			},
			expected: ErrInvalidAssignmentTargetStatus,
			stopAt:   "输入",
		},
		{
			name: "不能把草稿作为目标状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.Status = model.AssignmentStatusDraft
			},
			expected: ErrInvalidAssignmentTargetStatus,
			stopAt:   "输入",
		},
		{
			name: "目标状态未知",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.Status = "unknown"
			},
			expected: ErrInvalidAssignmentTargetStatus,
			stopAt:   "输入",
		},
		{
			name: "目标状态不能包含额外空白",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.Status = " published "
			},
			expected: ErrInvalidAssignmentTargetStatus,
			stopAt:   "输入",
		},
		{
			name: "版本为零",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.ExpectedVersion = 0
			},
			expected: ErrInvalidAssignmentVersion,
			stopAt:   "输入",
		},
		{
			name: "版本为负数",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.ExpectedVersion = -1
			},
			expected: ErrInvalidAssignmentVersion,
			stopAt:   "输入",
		},
		{
			name: "版本没有递增空间",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.ExpectedVersion = 2147483647
			},
			expected: ErrInvalidAssignmentVersion,
			stopAt:   "输入",
		},
		{
			name: "用户不存在",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.err = repository.ErrUserNotFound
			},
			expected: repository.ErrUserNotFound,
			stopAt:   "用户",
		},
		{
			name: "用户读取失败",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.err = readErr
			},
			expected: readErr,
			stopAt:   "用户",
		},
		{
			name: "作业不存在",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.getErr = repository.ErrAssignmentNotFound
			},
			expected: repository.ErrAssignmentNotFound,
			stopAt:   "作业",
		},
		{
			name: "作业读取失败",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.getErr = readErr
			},
			expected: readErr,
			stopAt:   "作业",
		},
		{
			name: "课程不存在",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.courses.err = repository.ErrCourseNotFound
			},
			expected: repository.ErrCourseNotFound,
			stopAt:   "课程",
		},
		{
			name: "课程读取失败",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.courses.err = readErr
			},
			expected: readErr,
			stopAt:   "课程",
		},
		{
			name: "学生即使是创建人也不能修改状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.user.ID = "student-123"
				f.users.user.Role = model.UserRoleStudent
				f.assignments.assignment.CreatorID = "student-123"
			},
			expected: ErrAssignmentStatusUpdateForbidden,
			stopAt:   "课程",
		},
		{
			name: "其他教师即使是创建人也不能修改状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.user.ID = "other-teacher"
				f.assignments.assignment.CreatorID = "other-teacher"
			},
			expected: ErrAssignmentStatusUpdateForbidden,
			stopAt:   "课程",
		},
		{
			name: "未知角色不能修改状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.user.Role = "unknown"
			},
			expected: ErrAssignmentStatusUpdateForbidden,
			stopAt:   "课程",
		},
		{
			name: "无权限用户不能探测版本",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.user.ID = "student-123"
				f.users.user.Role = model.UserRoleStudent
				input.ExpectedVersion = 2
			},
			expected: ErrAssignmentStatusUpdateForbidden,
			stopAt:   "课程",
		},
		{
			name: "所属教师不能修改归档课程作业状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.courses.course.Status = model.CourseStatusArchived
			},
			expected: ErrArchivedCourseAssignmentStatusUpdate,
			stopAt:   "课程",
		},
		{
			name: "管理员也不能修改归档课程作业状态",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.users.user.Role = model.UserRoleAdmin
				f.courses.course.Status = model.CourseStatusArchived
			},
			expected: ErrArchivedCourseAssignmentStatusUpdate,
			stopAt:   "课程",
		},
		{
			name: "归档课程优先于版本冲突",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.courses.course.Status = model.CourseStatusArchived
				input.ExpectedVersion = 2
			},
			expected: ErrArchivedCourseAssignmentStatusUpdate,
			stopAt:   "课程",
		},
		{
			name: "使用过期版本",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.ExpectedVersion = 2
			},
			expected: repository.ErrAssignmentStatusConflict,
			stopAt:   "课程",
		},
		{
			name: "使用不匹配的未来版本",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.ExpectedVersion = 4
			},
			expected: repository.ErrAssignmentStatusConflict,
			stopAt:   "课程",
		},
		{
			name: "草稿不能直接关闭",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				input.Status = model.AssignmentStatusClosed
			},
			expected: ErrInvalidAssignmentStatusTransition,
			stopAt:   "课程",
		},
		{
			name: "已发布不能重复发布",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.assignment.Status =
					model.AssignmentStatusPublished
			},
			expected: ErrInvalidAssignmentStatusTransition,
			stopAt:   "课程",
		},
		{
			name: "已关闭不能重新发布",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.assignment.Status =
					model.AssignmentStatusClosed
			},
			expected: ErrInvalidAssignmentStatusTransition,
			stopAt:   "课程",
		},
		{
			name: "已关闭不能重复关闭",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.assignment.Status =
					model.AssignmentStatusClosed
				input.Status = model.AssignmentStatusClosed
			},
			expected: ErrInvalidAssignmentStatusTransition,
			stopAt:   "课程",
		},
		{
			name: "未知当前状态不能发布",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.assignment.Status = "unknown"
			},
			expected: ErrInvalidAssignmentStatusTransition,
			stopAt:   "课程",
		},
		{
			name: "仓储保存时发生并发冲突",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.statusUpdateErr =
					repository.ErrAssignmentStatusConflict
			},
			expected: repository.ErrAssignmentStatusConflict,
			stopAt:   "状态更新",
		},
		{
			name: "仓储保存发生其他错误",
			prepare: func(
				f *assignmentServiceTestFixture,
				input *UpdateAssignmentStatusInput,
			) {
				f.assignments.statusUpdateErr = writeErr
			},
			expected: writeErr,
			stopAt:   "状态更新",
		},
	}

	// 三种角色都必须先通过用户启用状态检查。
	for _, role := range []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
		model.UserRoleStudent,
	} {
		tests = append(
			tests,
			rejectedCase{
				name: "停用用户不能修改状态/" + role,
				prepare: func(
					f *assignmentServiceTestFixture,
					input *UpdateAssignmentStatusInput,
				) {
					f.users.user.Role = role
					f.users.user.Status = model.UserStatusDisabled
				},
				expected: ErrUserDisabled,
				stopAt:   "用户",
			},
		)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAssignmentUpdateServiceTestFixture()

			input := UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
				Status:          model.AssignmentStatusPublished,
			}

			assignmentID := assignmentTestID
			if tt.id != nil {
				assignmentID = *tt.id
			}

			if tt.prepare != nil {
				tt.prepare(f, &input)
			}

			before := snapshotAssignmentUpdateTestRecord(
				f.assignments.assignment,
			)

			got, err := f.service.UpdateAssignmentStatus(
				context.Background(),
				f.users.user.ID,
				assignmentID,
				input,
			)

			if !errors.Is(err, tt.expected) {
				t.Fatalf(
					"预期错误 %v，实际为 %v",
					tt.expected,
					err,
				)
			}

			if got != nil {
				t.Fatal("状态修改失败时不应返回成功结果")
			}

			wantUserCall := tt.stopAt != "输入"
			wantAssignmentCall := tt.stopAt == "作业" ||
				tt.stopAt == "课程" ||
				tt.stopAt == "状态更新"
			wantCourseCall := tt.stopAt == "课程" ||
				tt.stopAt == "状态更新"

			wantStatusUpdateCalls := 0
			if tt.stopAt == "状态更新" {
				wantStatusUpdateCalls = 1
			}

			if f.users.called != wantUserCall ||
				f.assignments.getCalled != wantAssignmentCall ||
				f.courses.called != wantCourseCall ||
				f.assignments.statusUpdateCalls != wantStatusUpdateCalls {
				t.Fatal("失败后不应继续访问后续依赖或自动重试")
			}

			if wantStatusUpdateCalls == 1 {
				if f.assignments.receivedStatusAssignmentID !=
					assignmentTestID ||
					f.assignments.receivedStatusExpectedVersion !=
						input.ExpectedVersion ||
					f.assignments.receivedExpectedStatus !=
						f.assignments.assignment.Status ||
					f.assignments.receivedNewStatus != input.Status {
					t.Fatal("状态保存必须使用读取值和客户端原始版本")
				}
			}

			if f.assignments.createCalled ||
				f.assignments.listCalled ||
				f.assignments.updateCalls != 0 ||
				f.enrollments.called {
				t.Fatal("状态修改不能调用其他作业操作或选课检查")
			}

			if !reflect.DeepEqual(
				f.assignments.assignment,
				&before,
			) {
				t.Fatal("失败时不应修改原始作业对象")
			}
		})
	}
}

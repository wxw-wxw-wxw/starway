package handler

import (
	"context"           // 实现业务接口中的上下文参数。
	"encoding/json"     // 解析 JSON（数据交换格式）响应，检查字段和值。
	"errors"            // 构造无法识别的内部错误。
	"fmt"               // 包装业务错误，验证错误映射能够识别包装链。
	"net/http"          // 使用请求方法和响应状态码。
	"net/http/httptest" // 在内存中构造请求并记录响应。
	"reflect"           // 比较业务参数和响应结构中的字段值，包括指针指向的内容。
	"strings"           // 构造请求体读取器，并检查是否泄露内部错误。
	"testing"           // 使用 Go 自带的测试框架。
	"time"              // 构造固定时间并比较时间点。

	"github.com/gin-gonic/gin" // 创建测试用的请求处理引擎。
	"go.uber.org/zap"          // 创建不输出日志的测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 使用认证上下文中的用户编号键。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造业务层返回的作业。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 使用仓储错误测试响应映射。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 使用业务参数、错误和实际业务类型。
)

// 编译时确认实际业务服务满足处理器接口。
var _ AssignmentService = (*service.AssignmentService)(nil)

const assignmentHandlerTestCourseID = "66666666-6666-6666-6666-666666666666"

type fakeAssignmentHandlerService struct {
	createCalled bool

	receivedUserID   string
	receivedCourseID string
	receivedInput    service.CreateAssignmentInput

	assignment *model.Assignment
	createErr  error

	getCalled               bool
	receivedGetUserID       string
	receivedGetAssignmentID string
	getErr                  error

	listCalled           bool
	receivedListUserID   string
	receivedListCourseID string
	receivedLimit        int
	receivedOffset       int
	assignments          []model.Assignment
	listErr              error

	updateCalls                int
	receivedUpdateUserID       string
	receivedUpdateAssignmentID string
	receivedUpdateInput        service.UpdateAssignmentDetailsInput
	updateErr                  error

	statusUpdateCalls                int
	receivedStatusUpdateUserID       string
	receivedStatusUpdateAssignmentID string
	receivedStatusUpdateInput        service.UpdateAssignmentStatusInput
	statusUpdateErr                  error
}

func (f *fakeAssignmentHandlerService) CreateAssignment(
	ctx context.Context,
	userID string,
	courseID string,
	input service.CreateAssignmentInput,
) (*model.Assignment, error) {
	f.createCalled = true
	f.receivedUserID = userID
	f.receivedCourseID = courseID
	f.receivedInput = input

	if f.createErr != nil {
		return nil, f.createErr
	}

	return f.assignment, nil
}

// performAssignmentHandlerRequest 通过临时路由调用创建处理器。
func performAssignmentHandlerRequest(
	t *testing.T,
	h *AssignmentHandler,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.POST(
		"/courses/:course_id/assignments",
		func(c *gin.Context) {
			if userID != nil {
				c.Set(middleware.ContextUserID, userID)
			}

			h.Create(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		target,
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// newAssignmentHandlerTestAssignment 提供完整的基础返回数据。
func newAssignmentHandlerTestAssignment() *model.Assignment {
	createdAt := time.Date(
		2026, time.September, 4,
		10, 0, 0, 0, time.UTC,
	)

	return &model.Assignment{
		ID:        "77777777-7777-7777-7777-777777777777",
		CourseID:  assignmentHandlerTestCourseID,
		CreatorID: "teacher-123",
		Title:     "Go 基础作业",
		Status:    model.AssignmentStatusDraft,
		Version:   1,
		CreatedAt: createdAt,
		UpdatedAt: createdAt.Add(time.Minute),
	}
}

func TestAssignmentHandler_Create(t *testing.T) {
	description := "完成课程练习"
	maxScore := "99.50"
	dueAt := time.Date(
		2026, time.September, 20,
		10, 0, 0, 0, time.UTC,
	)

	expected := newAssignmentHandlerTestAssignment()
	expected.Description = &description
	expected.MaxScore = &maxScore
	expected.DueAt = &dueAt

	business := &fakeAssignmentHandlerService{
		assignment: expected,
	}

	h := NewAssignmentHandler(business, zap.NewNop())

	recorder := performAssignmentHandlerRequest(
		t,
		h,
		"/courses/"+assignmentHandlerTestCourseID+"/assignments",
		`{
			"title": "  Go 基础作业  ",
			"description": "  完成课程练习  ",
			"due_at": "2026-09-20T18:00:00+08:00",
			"max_score": "099.5",
			"course_id": "untrusted-course",
			"creator_id": "untrusted-user",
			"status": "published",
			"version": 99
		}`,
		"teacher-123",
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"预期状态码 201，实际为 %d，响应为 %s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !business.createCalled {
		t.Fatal("应当调用创建作业业务方法")
	}

	if business.receivedUserID != "teacher-123" {
		t.Fatal("用户编号必须来自认证上下文")
	}

	if business.receivedCourseID != assignmentHandlerTestCourseID {
		t.Fatal("课程编号必须来自请求路径")
	}

	input := business.receivedInput

	// 清理文本属于业务层职责，处理器应传递原始字段。
	if input.Title != "  Go 基础作业  " {
		t.Fatal("标题没有原样传递给业务层")
	}

	if input.Description == nil ||
		*input.Description != "  完成课程练习  " {
		t.Fatal("描述没有原样传递给业务层")
	}

	if input.MaxScore == nil || *input.MaxScore != "099.5" {
		t.Fatal("满分应当作为字符串原样传递")
	}

	// 东八区 18 点与零时区 10 点表示同一个时间点。
	if input.DueAt == nil || !input.DueAt.Equal(dueAt) {
		t.Fatal("截止时间或时区解析错误")
	}

	var response assignmentResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.ID != expected.ID ||
		response.CourseID != expected.CourseID ||
		response.CreatorID != expected.CreatorID ||
		response.Title != expected.Title ||
		response.Status != expected.Status ||
		response.Version != expected.Version {
		t.Fatal("作业基本字段应当来自业务层返回值")
	}

	if response.Description == nil ||
		*response.Description != description {
		t.Fatal("响应中的描述错误")
	}

	if response.MaxScore == nil || *response.MaxScore != maxScore {
		t.Fatal("响应中的满分应当是业务层返回的精确字符串")
	}

	if response.DueAt == nil || !response.DueAt.Equal(dueAt) {
		t.Fatal("响应中的截止时间错误")
	}

	if !response.CreatedAt.Equal(expected.CreatedAt) ||
		!response.UpdatedAt.Equal(expected.UpdatedAt) {
		t.Fatal("响应中的创建时间或更新时间错误")
	}
}

func TestAssignmentHandler_Create_NullableFields(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "省略可选字段",
			body: `{"title":"Go 基础作业"}`,
		},
		{
			name: "显式传入空值",
			body: `{
				"title":"Go 基础作业",
				"description":null,
				"due_at":null,
				"max_score":null
			}`,
		},
		{
			name: "合法对象后有空白",
			body: "{\"title\":\"Go 基础作业\"}\n\t ",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				assignment: newAssignmentHandlerTestAssignment(),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				test.body,
				"teacher-123",
			)

			if recorder.Code != http.StatusCreated {
				t.Fatalf(
					"预期状态码 201，实际为 %d",
					recorder.Code,
				)
			}

			if !business.createCalled {
				t.Fatal("应当调用创建业务")
			}

			input := business.receivedInput
			if input.Description != nil ||
				input.DueAt != nil ||
				input.MaxScore != nil {
				t.Fatal("未设置的可选字段应当传递为 nil")
			}

			var response map[string]json.RawMessage
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			for _, field := range []string{
				"description",
				"due_at",
				"max_score",
			} {
				value, exists := response[field]
				if !exists || string(value) != "null" {
					t.Fatalf(
						"响应字段 %s 应当存在且为 null",
						field,
					)
				}
			}
		})
	}
}

func TestAssignmentHandler_Create_InvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "空请求体", body: ""},
		{name: "请求体不完整", body: `{"title":`},
		{name: "整个请求体为空值", body: `null`},
		{name: "请求体为数组", body: `[]`},
		{name: "请求体为字符串", body: `"text"`},
		{name: "标题类型错误", body: `{"title":123}`},
		{
			name: "描述类型错误",
			body: `{"title":"作业","description":false}`,
		},
		{
			name: "满分误传为数字",
			body: `{"title":"作业","max_score":100}`,
		},
		{
			name: "截止时间格式错误",
			body: `{"title":"作业","due_at":"not-a-time"}`,
		},
		{
			name: "截止时间缺少时区",
			body: `{"title":"作业","due_at":"2026-09-20T18:00:00"}`,
		},
		{
			name: "截止时间类型错误",
			body: `{"title":"作业","due_at":123}`,
		},
		{
			name: "带空白的空值",
			body: " \n\t null \r\n ",
		},
		{
			name: "连续两个对象",
			body: `{"title":"作业"}{"title":"另一份作业"}`,
		},
		{
			name: "对象后附加空值",
			body: `{"title":"作业"} null`,
		},
		{
			name: "对象后附加无效文本",
			body: `{"title":"作业"} invalid`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				test.body,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_request",
			)

			if business.createCalled {
				t.Fatal("无法解析的请求不应调用业务层")
			}
		})
	}
}

func TestAssignmentHandler_Create_MissingContext(t *testing.T) {
	tests := []struct {
		name   string
		userID any
	}{
		{name: "未写入用户上下文", userID: nil},
		{name: "用户编号为空", userID: ""},
		{name: "用户编号类型错误", userID: 123},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				`{"title":"Go 基础作业"}`,
				test.userID,
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			if business.createCalled {
				t.Fatal("缺少有效用户上下文时，不应调用业务层")
			}
		})
	}
}

func TestAssignmentHandler_Create_ServiceErrors(t *testing.T) {
	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "课程编号无效",
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "标题无效",
			err:            service.ErrInvalidAssignmentTitle,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_assignment_title",
		},
		{
			name:           "截止时间无效",
			err:            service.ErrInvalidAssignmentDueAt,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_assignment_due_at",
		},
		{
			name:           "满分无效",
			err:            service.ErrInvalidAssignmentMaxScore,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_assignment_max_score",
		},
		{
			name:           "没有创建权限",
			err:            service.ErrAssignmentCreationForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "assignment_creation_forbidden",
		},
		{
			name:           "用户已停用",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "课程不存在",
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "用户不存在",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "课程已归档",
			err:            service.ErrArchivedCourseAssignmentCreation,
			expectedStatus: http.StatusConflict,
			expectedCode:   "archived_course_assignment_creation",
		},
		{
			name:           "未知内部错误",
			err:            errors.New("database-unavailable-marker"),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				// %w 在补充上下文时保留原始错误。
				createErr: fmt.Errorf("创建作业失败: %w", test.err),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				`{"title":"Go 基础作业"}`,
				"teacher-123",
			)

			response := requireAssignmentHandlerError(
				t,
				recorder,
				test.expectedStatus,
				test.expectedCode,
			)

			if !business.createCalled {
				t.Fatal("测试应当实际调用业务层并映射其错误")
			}

			if test.expectedStatus == http.StatusInternalServerError {
				if response.Message != "服务器内部错误" {
					t.Fatal("内部错误应当返回统一提示")
				}

				if strings.Contains(
					recorder.Body.String(),
					"database-unavailable-marker",
				) {
					t.Fatal("响应不应泄露内部错误细节")
				}
			}
		})
	}
}

// requireAssignmentHandlerError 检查状态码和统一错误响应。
func requireAssignmentHandlerError(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	expectedStatus int,
	expectedCode string,
) errorResponse {
	t.Helper()

	if recorder.Code != expectedStatus {
		t.Fatalf(
			"预期状态码 %d，实际为 %d，响应为 %s",
			expectedStatus,
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response errorResponse
	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.Code != expectedCode {
		t.Fatalf(
			"预期错误码 %s，实际为 %s",
			expectedCode,
			response.Code,
		)
	}

	if response.Message == "" {
		t.Fatal("错误响应应当包含提示信息")
	}

	return response
}

// GetAssignment 模拟作业详情查询业务。
func (f *fakeAssignmentHandlerService) GetAssignment(
	ctx context.Context,
	userID string,
	assignmentID string,
) (*model.Assignment, error) {
	f.getCalled = true
	f.receivedGetUserID = userID
	f.receivedGetAssignmentID = assignmentID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.assignment, nil
}

// performAssignmentGetHandlerRequest 通过临时路由调用详情处理器。
func performAssignmentGetHandlerRequest(
	t *testing.T,
	h *AssignmentHandler,
	target string,
	userID any,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.GET(
		"/assignments/:assignment_id",
		func(c *gin.Context) {
			if userID != nil {
				c.Set(middleware.ContextUserID, userID)
			}

			h.Get(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		target,
		nil,
	)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

func TestAssignmentHandler_Get(t *testing.T) {
	description := "请完成本周课程练习"
	maxScore := "98.75"
	dueAt := time.Date(
		2026, time.September, 20,
		10, 0, 0, 0, time.UTC,
	)

	expected := newAssignmentHandlerTestAssignment()
	expected.Description = &description
	expected.MaxScore = &maxScore
	expected.DueAt = &dueAt
	expected.Status = model.AssignmentStatusPublished
	expected.Version = 2

	business := &fakeAssignmentHandlerService{
		assignment: expected,
	}
	h := NewAssignmentHandler(business, zap.NewNop())

	// 查询参数中的同名字段不应覆盖路径编号和认证用户。
	target := "/assignments/" + expected.ID +
		"?assignment_id=other-assignment&user_id=other-user"

	recorder := performAssignmentGetHandlerRequest(
		t,
		h,
		target,
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d，响应为 %s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !business.getCalled {
		t.Fatal("应当调用作业详情查询业务")
	}

	if business.createCalled {
		t.Fatal("详情请求不应调用创建业务")
	}

	if business.receivedGetUserID != "student-123" {
		t.Fatal("用户编号必须来自认证上下文")
	}

	if business.receivedGetAssignmentID != expected.ID {
		t.Fatal("作业编号必须来自请求路径")
	}

	var response assignmentResponse
	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != expected.ID ||
		response.CourseID != expected.CourseID ||
		response.CreatorID != expected.CreatorID ||
		response.Title != expected.Title ||
		response.Status != expected.Status ||
		response.Version != expected.Version {
		t.Fatal("详情响应中的作业基本字段错误")
	}

	if response.Description == nil ||
		*response.Description != description {
		t.Fatal("详情响应中的描述错误")
	}

	if response.MaxScore == nil ||
		*response.MaxScore != maxScore {
		t.Fatal("详情响应中的满分必须保留精确字符串")
	}

	if response.DueAt == nil ||
		!response.DueAt.Equal(dueAt) {
		t.Fatal("详情响应中的截止时间错误")
	}

	if !response.CreatedAt.Equal(expected.CreatedAt) ||
		!response.UpdatedAt.Equal(expected.UpdatedAt) {
		t.Fatal("详情响应中的创建时间或更新时间错误")
	}
}

func TestAssignmentHandler_Get_NullableFields(t *testing.T) {
	expected := newAssignmentHandlerTestAssignment()

	business := &fakeAssignmentHandlerService{
		assignment: expected,
	}
	h := NewAssignmentHandler(business, zap.NewNop())

	recorder := performAssignmentGetHandlerRequest(
		t,
		h,
		"/assignments/"+expected.ID,
		"teacher-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d，响应为 %s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !business.getCalled || business.createCalled {
		t.Fatal("详情请求应当只调用查询业务")
	}

	var response map[string]json.RawMessage
	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{
		"description",
		"due_at",
		"max_score",
	} {
		value, exists := response[field]
		if !exists || string(value) != "null" {
			t.Fatalf(
				"响应字段 %s 应当存在且为 null",
				field,
			)
		}
	}
}

func TestAssignmentHandler_Get_MissingContext(t *testing.T) {
	tests := []struct {
		name   string
		userID any
	}{
		{name: "未写入用户上下文", userID: nil},
		{name: "用户编号为空", userID: ""},
		{name: "用户编号类型错误", userID: 123},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentGetHandlerRequest(
				t,
				h,
				"/assignments/77777777-7777-7777-7777-777777777777",
				test.userID,
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			if business.getCalled || business.createCalled {
				t.Fatal("缺少有效用户上下文时，不应调用业务层")
			}
		})
	}
}

func TestAssignmentHandler_Get_ServiceErrors(t *testing.T) {
	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "作业编号无效",
			err:            service.ErrInvalidAssignmentID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_assignment_id",
		},
		{
			name:           "没有查看权限",
			err:            service.ErrAssignmentAccessForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "assignment_access_forbidden",
		},
		{
			name:           "用户已停用",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "作业不存在",
			err:            repository.ErrAssignmentNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "assignment_not_found",
		},
		{
			name:           "课程不存在",
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "用户不存在",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "未知内部错误",
			err:            errors.New("assignment-query-internal-marker"),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				// 包装错误，确认处理器仍能识别原始业务错误。
				getErr: fmt.Errorf("查询作业失败: %w", test.err),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentGetHandlerRequest(
				t,
				h,
				"/assignments/77777777-7777-7777-7777-777777777777",
				"student-123",
			)

			response := requireAssignmentHandlerError(
				t,
				recorder,
				test.expectedStatus,
				test.expectedCode,
			)

			if !business.getCalled {
				t.Fatal("应当调用查询业务并映射其错误")
			}

			if business.createCalled {
				t.Fatal("详情请求不应调用创建业务")
			}

			if test.expectedStatus == http.StatusInternalServerError {
				if response.Message != "服务器内部错误" {
					t.Fatal("内部错误应当返回统一提示")
				}

				if strings.Contains(
					recorder.Body.String(),
					"assignment-query-internal-marker",
				) {
					t.Fatal("响应不应泄露内部错误细节")
				}
			}
		})
	}
}

// ListCourseAssignments 模拟课程作业列表业务。
func (f *fakeAssignmentHandlerService) ListCourseAssignments(
	ctx context.Context,
	userID string,
	courseID string,
	limit int,
	offset int,
) ([]model.Assignment, error) {
	f.listCalled = true
	f.receivedListUserID = userID
	f.receivedListCourseID = courseID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.assignments, nil
}

// performAssignmentListHandlerRequest 通过临时路由调用列表处理器。
func performAssignmentListHandlerRequest(
	t *testing.T,
	h *AssignmentHandler,
	target string,
	userID any,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.GET(
		"/courses/:course_id/assignments",
		func(c *gin.Context) {
			if userID != nil {
				c.Set(middleware.ContextUserID, userID)
			}

			h.ListByCourse(c)
		},
	)

	request := httptest.NewRequest(http.MethodGet, target, nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// requireAssignmentListHandlerResponse 检查成功响应并解析列表。
func requireAssignmentListHandlerResponse(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) assignmentListResponse {
	t.Helper()

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d，响应为 %s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response assignmentListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.Items == nil {
		t.Fatal("作业列表必须是数组，不能缺失或为 null")
	}

	return response
}

func TestAssignmentHandler_ListByCourse(t *testing.T) {
	description := "完成本周课程练习"
	maxScore := "98.75"
	dueAt := time.Date(
		2026, time.September, 20,
		10, 0, 0, 0, time.UTC,
	)

	first := newAssignmentHandlerTestAssignment()
	first.Description = &description
	first.MaxScore = &maxScore
	first.DueAt = &dueAt
	first.Status = model.AssignmentStatusPublished
	first.Version = 2

	second := newAssignmentHandlerTestAssignment()
	second.ID = "88888888-8888-8888-8888-888888888888"
	second.Title = "已关闭的作业"
	second.Status = model.AssignmentStatusClosed

	business := &fakeAssignmentHandlerService{
		assignments: []model.Assignment{*first, *second},
	}
	h := NewAssignmentHandler(business, zap.NewNop())

	target := "/courses/" + assignmentHandlerTestCourseID +
		"/assignments?limit=15&offset=5" +
		"&user_id=other-user&course_id=other-course&status=draft&role=admin"

	recorder := performAssignmentListHandlerRequest(
		t,
		h,
		target,
		"student-123",
	)

	response := requireAssignmentListHandlerResponse(t, recorder)

	if !business.listCalled || business.createCalled || business.getCalled {
		t.Fatal("列表请求应只调用列表业务方法")
	}
	if business.receivedListUserID != "student-123" {
		t.Fatal("用户编号必须来自认证上下文")
	}
	if business.receivedListCourseID != assignmentHandlerTestCourseID {
		t.Fatal("课程编号必须来自请求路径")
	}
	if business.receivedLimit != 15 || business.receivedOffset != 5 {
		t.Fatal("分页参数传递错误")
	}

	if response.Limit != 15 || response.Offset != 5 {
		t.Fatal("响应中的分页信息错误")
	}
	if len(response.Items) != 2 {
		t.Fatalf("预期两份作业，实际为 %d 份", len(response.Items))
	}

	got := response.Items[0]

	if got.ID != first.ID ||
		got.CourseID != first.CourseID ||
		got.CreatorID != first.CreatorID ||
		got.Title != first.Title ||
		got.Status != first.Status ||
		got.Version != first.Version {
		t.Fatal("第一份作业的基本字段错误")
	}

	if got.Description == nil || *got.Description != description {
		t.Fatal("作业描述错误")
	}
	if got.MaxScore == nil || *got.MaxScore != maxScore {
		t.Fatal("满分必须保留精确字符串")
	}
	if got.DueAt == nil || !got.DueAt.Equal(dueAt) {
		t.Fatal("截止时间错误")
	}
	if !got.CreatedAt.Equal(first.CreatedAt) ||
		!got.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatal("创建时间或更新时间错误")
	}

	if response.Items[1].ID != second.ID ||
		response.Items[1].Title != second.Title ||
		response.Items[1].Status != second.Status {
		t.Fatal("第二份作业错误，或处理器改变了返回顺序")
	}

	// 检查实际响应中，可空字段没有被省略。
	var rawResponse struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &rawResponse); err != nil {
		t.Fatal(err)
	}
	if len(rawResponse.Items) != 2 {
		t.Fatal("原始响应中的作业数量错误")
	}

	for _, field := range []string{"description", "due_at", "max_score"} {
		value, exists := rawResponse.Items[1][field]
		if !exists || string(value) != "null" {
			t.Fatalf("第二份作业的 %s 字段应存在且为 null", field)
		}
	}
}

func TestAssignmentHandler_ListByCourse_Pagination(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantLimit  int
		wantOffset int
		wantErr    bool
	}{
		{name: "省略参数"},
		{name: "空参数", query: "?limit=&offset="},
		{name: "显式零值", query: "?limit=0&offset=0"},
		{
			name: "只传数量", query: "?limit=15",
			wantLimit: 15,
		},
		{
			name: "只传偏移", query: "?offset=7",
			wantOffset: 7,
		},
		{
			name: "最大数量", query: "?limit=100&offset=5",
			wantLimit: 100, wantOffset: 5,
		},
		{
			name: "负数数量交给业务层拒绝", query: "?limit=-1",
			wantLimit: -1, wantErr: true,
		},
		{
			name: "超上限数量交给业务层拒绝", query: "?limit=101",
			wantLimit: 101, wantErr: true,
		},
		{
			name: "负数偏移交给业务层拒绝", query: "?limit=20&offset=-1",
			wantLimit: 20, wantOffset: -1, wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				assignments: []model.Assignment{},
			}
			if tt.wantErr {
				business.listErr = service.ErrInvalidAssignmentPagination
			}

			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentListHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+
					"/assignments"+tt.query,
				"teacher-123",
			)

			if !business.listCalled ||
				business.createCalled ||
				business.getCalled {
				t.Fatal("整数格式合法时，应只调用列表业务方法")
			}

			if business.receivedLimit != tt.wantLimit ||
				business.receivedOffset != tt.wantOffset {
				t.Fatal("解析后的分页参数错误")
			}

			if tt.wantErr {
				requireAssignmentHandlerError(
					t,
					recorder,
					http.StatusBadRequest,
					"invalid_pagination",
				)
				return
			}

			response := requireAssignmentListHandlerResponse(t, recorder)

			wantResponseLimit := tt.wantLimit
			if wantResponseLimit == 0 {
				wantResponseLimit = 20
			}

			if response.Limit != wantResponseLimit ||
				response.Offset != tt.wantOffset {
				t.Fatal("响应没有反映实际使用的分页参数")
			}
		})
	}
}

func TestAssignmentHandler_ListByCourse_InvalidPaginationFormat(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{name: "数量不是数字", query: "?limit=abc"},
		{name: "数量是小数", query: "?limit=1.5"},
		{name: "数量是空白", query: "?limit=%20"},
		{
			name:  "数量溢出",
			query: "?limit=999999999999999999999999999999999999",
		},
		{name: "偏移不是数字", query: "?offset=abc"},
		{name: "偏移是小数", query: "?offset=1.5"},
		{name: "偏移是空白", query: "?offset=%20"},
		{
			name:  "偏移溢出",
			query: "?offset=999999999999999999999999999999999999",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentListHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+
					"/assignments"+tt.query,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_pagination",
			)

			if business.listCalled || business.createCalled || business.getCalled {
				t.Fatal("分页格式无效时，不应调用业务层")
			}
		})
	}
}

func TestAssignmentHandler_ListByCourse_Empty(t *testing.T) {
	tests := []struct {
		name        string
		assignments []model.Assignment
	}{
		{name: "未初始化切片", assignments: nil},
		{name: "空切片", assignments: []model.Assignment{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				assignments: tt.assignments,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentListHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				"teacher-123",
			)

			response := requireAssignmentListHandlerResponse(t, recorder)

			if len(response.Items) != 0 {
				t.Fatal("没有作业时应返回空数组")
			}
			if response.Limit != 20 || response.Offset != 0 {
				t.Fatal("默认分页信息错误")
			}
			if !business.listCalled || business.createCalled || business.getCalled {
				t.Fatal("空列表也应来自正常的列表业务调用")
			}
		})
	}
}

func TestAssignmentHandler_ListByCourse_MissingContext(t *testing.T) {
	tests := []struct {
		name   string
		userID any
	}{
		{name: "没有用户上下文", userID: nil},
		{name: "用户编号为空", userID: ""},
		{name: "用户编号类型错误", userID: 123},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentListHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				tt.userID,
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			if business.listCalled || business.createCalled || business.getCalled {
				t.Fatal("缺少有效用户上下文时，不应调用业务层")
			}
		})
	}
}

func TestAssignmentHandler_ListByCourse_ServiceErrors(t *testing.T) {
	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "课程编号无效",
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "分页范围无效",
			err:            service.ErrInvalidAssignmentPagination,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_pagination",
		},
		{
			name:           "没有查看权限",
			err:            service.ErrAssignmentAccessForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "assignment_access_forbidden",
		},
		{
			name:           "用户已停用",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "课程不存在",
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "用户不存在",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "未知内部错误",
			err:            errors.New("assignment-list-internal-marker"),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				listErr: fmt.Errorf("查询作业列表失败: %w", tt.err),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentListHandlerRequest(
				t,
				h,
				"/courses/"+assignmentHandlerTestCourseID+"/assignments",
				"student-123",
			)

			response := requireAssignmentHandlerError(
				t,
				recorder,
				tt.expectedStatus,
				tt.expectedCode,
			)

			if !business.listCalled || business.createCalled || business.getCalled {
				t.Fatal("应只调用列表业务，并转换其返回的错误")
			}

			if tt.expectedStatus == http.StatusInternalServerError {
				if response.Message != "服务器内部错误" {
					t.Fatal("内部错误应返回统一提示")
				}
				if strings.Contains(
					recorder.Body.String(),
					"assignment-list-internal-marker",
				) {
					t.Fatal("响应不应泄露内部错误细节")
				}
			}
		})
	}
}

// UpdateAssignmentDetails 模拟修改作业业务，并记录收到的参数。
func (f *fakeAssignmentHandlerService) UpdateAssignmentDetails(
	ctx context.Context,
	userID string,
	assignmentID string,
	input service.UpdateAssignmentDetailsInput,
) (*model.Assignment, error) {
	f.updateCalls++
	f.receivedUpdateUserID = userID
	f.receivedUpdateAssignmentID = assignmentID
	f.receivedUpdateInput = input

	if f.updateErr != nil {
		return nil, f.updateErr
	}

	return f.assignment, nil
}

// UpdateAssignmentStatus 模拟修改作业状态，并记录收到的参数。
func (f *fakeAssignmentHandlerService) UpdateAssignmentStatus(
	ctx context.Context,
	userID string,
	assignmentID string,
	input service.UpdateAssignmentStatusInput,
) (*model.Assignment, error) {
	f.statusUpdateCalls++
	f.receivedStatusUpdateUserID = userID
	f.receivedStatusUpdateAssignmentID = assignmentID
	f.receivedStatusUpdateInput = input

	if f.statusUpdateErr != nil {
		return nil, f.statusUpdateErr
	}

	return f.assignment, nil
}

// performAssignmentUpdateHandlerRequest 通过临时路由调用修改处理器。
func performAssignmentUpdateHandlerRequest(
	t *testing.T,
	h *AssignmentHandler,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.PATCH(
		"/assignments/:assignment_id",
		func(c *gin.Context) {
			if userID != nil {
				c.Set(middleware.ContextUserID, userID)
			}

			h.Update(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		target,
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// requireAssignmentUpdateCalls 检查只调用了预期次数的修改方法。
func requireAssignmentUpdateCalls(
	t *testing.T,
	business *fakeAssignmentHandlerService,
	expectedCalls int,
) {
	t.Helper()

	if business.updateCalls != expectedCalls {
		t.Fatalf(
			"预期调用修改方法 %d 次，实际为 %d 次",
			expectedCalls,
			business.updateCalls,
		)
	}

	if business.createCalled || business.getCalled || business.listCalled {
		t.Fatal("修改处理器不应调用创建、详情或列表业务方法")
	}
}

// requireAssignmentUpdateResponse 检查响应来自业务层返回的完整作业。
func requireAssignmentUpdateResponse(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	expected *model.Assignment,
) {
	t.Helper()

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d，响应为 %s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response assignmentResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	want := assignmentResponse{
		ID:          expected.ID,
		CourseID:    expected.CourseID,
		CreatorID:   expected.CreatorID,
		Title:       expected.Title,
		Description: expected.Description,
		Status:      expected.Status,
		DueAt:       expected.DueAt,
		MaxScore:    expected.MaxScore,
		Version:     expected.Version,
		CreatedAt:   expected.CreatedAt,
		UpdatedAt:   expected.UpdatedAt,
	}

	if !reflect.DeepEqual(response, want) {
		t.Fatalf("响应内容错误：\n实际：%+v\n预期：%+v", response, want)
	}

	// 可空字段仍然必须出现在响应中，不能因为为空而被省略。
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"description", "due_at", "max_score"} {
		if _, exists := fields[name]; !exists {
			t.Fatalf("响应缺少字段 %s", name)
		}
	}
}

// assignmentUpdateHandlerTestString 为测试构造字符串指针。
func assignmentUpdateHandlerTestString(value string) *string {
	return &value
}

func TestAssignmentHandler_Update(t *testing.T) {
	description := "修改后的说明"
	maxScore := "99.50"
	dueAt := time.Date(
		2026, time.September, 20,
		10, 0, 0, 0, time.UTC,
	)

	expected := newAssignmentHandlerTestAssignment()
	expected.Title = "修改后的标题"
	expected.Description = &description
	expected.DueAt = &dueAt
	expected.MaxScore = &maxScore
	expected.Version = 4

	business := &fakeAssignmentHandlerService{
		assignment: expected,
	}
	h := NewAssignmentHandler(business, zap.NewNop())

	recorder := performAssignmentUpdateHandlerRequest(
		t,
		h,
		"/assignments/"+expected.ID,
		`{
			"expected_version": 3,
			"title": "  修改后的标题  ",
			"description": "  修改后的说明  ",
			"due_at": "2026-09-20T18:00:00+08:00",
			"max_score": "099.5",
			"user_id": "untrusted-user",
			"assignment_id": "untrusted-assignment",
			"course_id": "untrusted-course",
			"creator_id": "untrusted-creator",
			"status": "published",
			"version": 99
		}`+"\n\t ",
		"teacher-123",
	)

	requireAssignmentUpdateCalls(t, business, 1)
	requireAssignmentUpdateResponse(t, recorder, expected)

	if business.receivedUpdateUserID != "teacher-123" {
		t.Fatal("用户编号必须来自认证上下文")
	}

	if business.receivedUpdateAssignmentID != expected.ID {
		t.Fatal("作业编号必须来自请求路径")
	}

	input := business.receivedUpdateInput

	if input.ExpectedVersion != 3 {
		t.Fatal("必须传递客户端提供的预期版本，不能使用其他版本字段")
	}

	if !input.TitleProvided ||
		!input.DescriptionProvided ||
		!input.DueAtProvided ||
		!input.MaxScoreProvided {
		t.Fatal("四个修改字段都应标记为已提供")
	}

	if input.Title == nil || *input.Title != "  修改后的标题  " {
		t.Fatal("标题应当原样传给业务层")
	}

	if input.Description == nil ||
		*input.Description != "  修改后的说明  " {
		t.Fatal("描述应当原样传给业务层")
	}

	if input.MaxScore == nil || *input.MaxScore != "099.5" {
		t.Fatal("满分应当作为原始字符串传给业务层")
	}

	if input.DueAt == nil || !input.DueAt.Equal(dueAt) {
		t.Fatal("截止时间或时区解析错误")
	}
}

func TestAssignmentHandler_Update_PartialFields(t *testing.T) {
	dueAt := time.Date(
		2026, time.October, 1,
		12, 0, 0, 0, time.UTC,
	)

	tests := []struct {
		name string
		body string
		want service.UpdateAssignmentDetailsInput
		err  error
		code string
	}{
		{
			name: "只修改标题",
			body: `{"expected_version":3,"title":"  新标题  "}`,
			want: service.UpdateAssignmentDetailsInput{
				TitleProvided: true,
				Title:         assignmentUpdateHandlerTestString("  新标题  "),
			},
		},
		{
			name: "只修改描述",
			body: `{"expected_version":3,"description":"新描述"}`,
			want: service.UpdateAssignmentDetailsInput{
				DescriptionProvided: true,
				Description:         assignmentUpdateHandlerTestString("新描述"),
			},
		},
		{
			name: "只修改截止时间",
			body: `{"expected_version":3,"due_at":"2026-10-01T12:00:00Z"}`,
			want: service.UpdateAssignmentDetailsInput{
				DueAtProvided: true,
				DueAt:         &dueAt,
			},
		},
		{
			name: "只修改满分",
			body: `{"expected_version":3,"max_score":"0008.5"}`,
			want: service.UpdateAssignmentDetailsInput{
				MaxScoreProvided: true,
				MaxScore:         assignmentUpdateHandlerTestString("0008.5"),
			},
		},
		{
			name: "清空描述",
			body: `{"expected_version":3,"description":null}`,
			want: service.UpdateAssignmentDetailsInput{
				DescriptionProvided: true,
			},
		},
		{
			name: "清空截止时间",
			body: `{"expected_version":3,"due_at":null}`,
			want: service.UpdateAssignmentDetailsInput{
				DueAtProvided: true,
			},
		},
		{
			name: "清空满分",
			body: `{"expected_version":3,"max_score":null}`,
			want: service.UpdateAssignmentDetailsInput{
				MaxScoreProvided: true,
			},
		},
		{
			name: "同时清空三个可选字段",
			body: `{
				"expected_version":3,
				"description":null,
				"due_at":null,
				"max_score":null
			}`,
			want: service.UpdateAssignmentDetailsInput{
				DescriptionProvided: true,
				DueAtProvided:       true,
				MaxScoreProvided:    true,
			},
		},
		{
			name: "空字符串描述仍然原样传递",
			body: `{"expected_version":3,"description":""}`,
			want: service.UpdateAssignmentDetailsInput{
				DescriptionProvided: true,
				Description:         assignmentUpdateHandlerTestString(""),
			},
		},
		{
			name: "标题空值交给业务层拒绝",
			body: `{"expected_version":3,"title":null}`,
			want: service.UpdateAssignmentDetailsInput{
				TitleProvided: true,
			},
			err:  service.ErrInvalidAssignmentTitle,
			code: "invalid_assignment_title",
		},
		{
			name: "满分空字符串交给业务层拒绝",
			body: `{"expected_version":3,"max_score":""}`,
			want: service.UpdateAssignmentDetailsInput{
				MaxScoreProvided: true,
				MaxScore:         assignmentUpdateHandlerTestString(""),
			},
			err:  service.ErrInvalidAssignmentMaxScore,
			code: "invalid_assignment_max_score",
		},
		{
			name: "没有可修改字段",
			body: `{"expected_version":3}`,
			want: service.UpdateAssignmentDetailsInput{},
			err:  service.ErrEmptyAssignmentUpdate,
			code: "empty_assignment_update",
		},
		{
			name: "状态字段不属于内容修改",
			body: `{"expected_version":3,"status":"published"}`,
			want: service.UpdateAssignmentDetailsInput{},
			err:  service.ErrEmptyAssignmentUpdate,
			code: "empty_assignment_update",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expected := newAssignmentHandlerTestAssignment()
			expected.Version = 4

			business := &fakeAssignmentHandlerService{
				assignment: expected,
				updateErr:  tt.err,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+expected.ID,
				tt.body,
				"teacher-123",
			)

			requireAssignmentUpdateCalls(t, business, 1)

			want := tt.want
			want.ExpectedVersion = 3

			if !reflect.DeepEqual(business.receivedUpdateInput, want) {
				t.Fatalf(
					"修改参数错误：\n实际：%+v\n预期：%+v",
					business.receivedUpdateInput,
					want,
				)
			}

			if tt.err != nil {
				requireAssignmentHandlerError(
					t,
					recorder,
					http.StatusBadRequest,
					tt.code,
				)
				return
			}

			requireAssignmentUpdateResponse(t, recorder, expected)
		})
	}
}

func TestAssignmentHandler_Update_InvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "空请求体", body: ""},
		{name: "请求体不完整", body: `{"expected_version":`},
		{name: "整个请求体为空值", body: `null`},
		{name: "带空白的空值", body: " \n\t null \r\n "},
		{name: "请求体为数组", body: `[]`},
		{name: "请求体为字符串", body: `"text"`},
		{name: "请求体为数字", body: `123`},
		{name: "请求体为布尔值", body: `true`},
		{
			name: "版本号为字符串",
			body: `{"expected_version":"3","title":"标题"}`,
		},
		{
			name: "版本号为小数",
			body: `{"expected_version":3.5,"title":"标题"}`,
		},
		{
			name: "版本号为布尔值",
			body: `{"expected_version":true,"title":"标题"}`,
		},
		{
			name: "版本号超过整数解析范围",
			body: `{"expected_version":999999999999999999999999,"title":"标题"}`,
		},
		{
			name: "标题类型错误",
			body: `{"expected_version":3,"title":123}`,
		},
		{
			name: "标题为对象",
			body: `{"expected_version":3,"title":{}}`,
		},
		{
			name: "描述类型错误",
			body: `{"expected_version":3,"description":false}`,
		},
		{
			name: "满分误传为数字",
			body: `{"expected_version":3,"max_score":100}`,
		},
		{
			name: "截止时间格式错误",
			body: `{"expected_version":3,"due_at":"not-a-time"}`,
		},
		{
			name: "截止时间缺少时区",
			body: `{"expected_version":3,"due_at":"2026-09-20T18:00:00"}`,
		},
		{
			name: "截止时间为空字符串",
			body: `{"expected_version":3,"due_at":""}`,
		},
		{
			name: "截止时间类型错误",
			body: `{"expected_version":3,"due_at":123}`,
		},
		{
			name: "连续两个对象",
			body: `{"expected_version":3,"title":"标题"}{}`,
		},
		{
			name: "对象后附加空值",
			body: `{"expected_version":3,"title":"标题"} null`,
		},
		{
			name: "对象后附加无效文本",
			body: `{"expected_version":3,"title":"标题"} invalid`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expected := newAssignmentHandlerTestAssignment()
			business := &fakeAssignmentHandlerService{
				assignment: expected,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+expected.ID,
				tt.body,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_request",
			)

			requireAssignmentUpdateCalls(t, business, 0)
		})
	}
}

func TestAssignmentHandler_Update_InvalidVersion(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		version int
	}{
		{
			name:    "缺少预期版本",
			body:    `{"title":"标题"}`,
			version: 0,
		},
		{
			name:    "预期版本为空值",
			body:    `{"expected_version":null,"title":"标题"}`,
			version: 0,
		},
		{
			name:    "预期版本为零",
			body:    `{"expected_version":0,"title":"标题"}`,
			version: 0,
		},
		{
			name:    "预期版本为负数",
			body:    `{"expected_version":-1,"title":"标题"}`,
			version: -1,
		},
		{
			name:    "预期版本没有递增空间",
			body:    `{"expected_version":2147483647,"title":"标题"}`,
			version: 2147483647,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				updateErr: service.ErrInvalidAssignmentVersion,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+newAssignmentHandlerTestAssignment().ID,
				tt.body,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_assignment_version",
			)

			requireAssignmentUpdateCalls(t, business, 1)

			if business.receivedUpdateInput.ExpectedVersion != tt.version {
				t.Fatal("版本号应当原样传递给业务层，不能自动补成有效版本")
			}

			if !business.receivedUpdateInput.TitleProvided ||
				business.receivedUpdateInput.Title == nil ||
				*business.receivedUpdateInput.Title != "标题" {
				t.Fatal("标题字段传递错误")
			}
		})
	}
}

func TestAssignmentHandler_Update_MissingContext(t *testing.T) {
	tests := []struct {
		name   string
		userID any
	}{
		{name: "缺少用户上下文", userID: nil},
		{name: "用户编号为空", userID: ""},
		{name: "用户编号类型错误", userID: 123},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expected := newAssignmentHandlerTestAssignment()
			business := &fakeAssignmentHandlerService{
				assignment: expected,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+expected.ID,
				`{"expected_version":3,"title":"标题"}`,
				tt.userID,
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			requireAssignmentUpdateCalls(t, business, 0)
		})
	}
}

func TestAssignmentHandler_Update_ServiceErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{
			name:   "作业编号无效",
			err:    service.ErrInvalidAssignmentID,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_id",
		},
		{
			name:   "没有可修改字段",
			err:    service.ErrEmptyAssignmentUpdate,
			status: http.StatusBadRequest,
			code:   "empty_assignment_update",
		},
		{
			name:   "预期版本无效",
			err:    service.ErrInvalidAssignmentVersion,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_version",
		},
		{
			name:   "标题无效",
			err:    service.ErrInvalidAssignmentTitle,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_title",
		},
		{
			name:   "截止时间无效",
			err:    service.ErrInvalidAssignmentDueAt,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_due_at",
		},
		{
			name:   "满分无效",
			err:    service.ErrInvalidAssignmentMaxScore,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_max_score",
		},
		{
			name:   "没有修改权限",
			err:    service.ErrAssignmentUpdateForbidden,
			status: http.StatusForbidden,
			code:   "assignment_update_forbidden",
		},
		{
			name:   "用户被禁用",
			err:    service.ErrUserDisabled,
			status: http.StatusForbidden,
			code:   "user_disabled",
		},
		{
			name:   "作业不存在",
			err:    repository.ErrAssignmentNotFound,
			status: http.StatusNotFound,
			code:   "assignment_not_found",
		},
		{
			name:   "课程不存在",
			err:    repository.ErrCourseNotFound,
			status: http.StatusNotFound,
			code:   "course_not_found",
		},
		{
			name:   "用户不存在",
			err:    repository.ErrUserNotFound,
			status: http.StatusNotFound,
			code:   "user_not_found",
		},
		{
			name:   "课程已归档",
			err:    service.ErrArchivedCourseAssignmentUpdate,
			status: http.StatusConflict,
			code:   "archived_course_assignment_update",
		},
		{
			name:   "作业不是草稿",
			err:    service.ErrAssignmentNotEditable,
			status: http.StatusConflict,
			code:   "assignment_not_editable",
		},
		{
			name:   "版本冲突",
			err:    repository.ErrAssignmentUpdateConflict,
			status: http.StatusConflict,
			code:   "assignment_update_conflict",
		},
		{
			name:   "未知内部错误",
			err:    errors.New("assignment-update-internal-marker"),
			status: http.StatusInternalServerError,
			code:   "internal_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				// 包装错误，确认处理器能够通过错误链识别原始错误。
				updateErr: fmt.Errorf("修改作业失败: %w", tt.err),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			assignmentID := newAssignmentHandlerTestAssignment().ID

			recorder := performAssignmentUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+assignmentID,
				`{"expected_version":3,"title":"标题"}`,
				"teacher-123",
			)

			response := requireAssignmentHandlerError(
				t,
				recorder,
				tt.status,
				tt.code,
			)

			requireAssignmentUpdateCalls(t, business, 1)

			if business.receivedUpdateUserID != "teacher-123" ||
				business.receivedUpdateAssignmentID != assignmentID {
				t.Fatal("调用业务层时传递的身份或作业编号错误")
			}

			if tt.status == http.StatusInternalServerError {
				if response.Message != "服务器内部错误" {
					t.Fatal("内部错误应返回统一提示")
				}

				if strings.Contains(
					recorder.Body.String(),
					"assignment-update-internal-marker",
				) {
					t.Fatal("响应不能泄露内部错误详情")
				}
			}
		})
	}
}

// performAssignmentStatusUpdateHandlerRequest 通过临时路由调用状态处理器。
func performAssignmentStatusUpdateHandlerRequest(
	t *testing.T,
	h *AssignmentHandler,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.PATCH(
		"/assignments/:assignment_id/status",
		func(c *gin.Context) {
			if userID != nil {
				c.Set(middleware.ContextUserID, userID)
			}

			h.UpdateStatus(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		target,
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// requireAssignmentStatusUpdateCalls 检查只调用了状态修改业务。
func requireAssignmentStatusUpdateCalls(
	t *testing.T,
	business *fakeAssignmentHandlerService,
	expectedCalls int,
) {
	t.Helper()

	if business.statusUpdateCalls != expectedCalls {
		t.Fatalf(
			"预期调用状态修改方法 %d 次，实际为 %d 次",
			expectedCalls,
			business.statusUpdateCalls,
		)
	}

	if business.createCalled ||
		business.getCalled ||
		business.listCalled ||
		business.updateCalls != 0 {
		t.Fatal("状态修改处理器不应调用其他作业业务方法")
	}
}

func TestAssignmentHandler_UpdateStatus(t *testing.T) {
	tests := []struct {
		name   string
		status string
	}{
		{
			name:   "发布作业",
			status: model.AssignmentStatusPublished,
		},
		{
			name:   "关闭作业",
			status: model.AssignmentStatusClosed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expected := newAssignmentHandlerTestAssignment()
			expected.Status = tt.status
			expected.Version = 4

			business := &fakeAssignmentHandlerService{
				assignment: expected,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			body := fmt.Sprintf(
				`{
					"expected_version":3,
					"status":%q,
					"user_id":"untrusted-user",
					"assignment_id":"untrusted-assignment",
					"course_id":"untrusted-course",
					"version":99
				}`,
				tt.status,
			)

			recorder := performAssignmentStatusUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+expected.ID+
					"/status?user_id=other-user"+
					"&assignment_id=other-assignment",
				body+"\n\t ",
				"teacher-123",
			)

			requireAssignmentStatusUpdateCalls(t, business, 1)
			requireAssignmentUpdateResponse(t, recorder, expected)

			if business.receivedStatusUpdateUserID != "teacher-123" {
				t.Fatal("用户编号必须来自认证上下文")
			}

			if business.receivedStatusUpdateAssignmentID != expected.ID {
				t.Fatal("作业编号必须来自请求路径")
			}

			wantInput := service.UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
				Status:          tt.status,
			}

			if !reflect.DeepEqual(
				business.receivedStatusUpdateInput,
				wantInput,
			) {
				t.Fatalf(
					"状态修改参数错误：实际为 %+v，预期为 %+v",
					business.receivedStatusUpdateInput,
					wantInput,
				)
			}
		})
	}
}

func TestAssignmentHandler_UpdateStatus_InvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "空请求体", body: ""},
		{name: "请求体不完整", body: `{"status":`},
		{name: "整个请求体为空值", body: `null`},
		{name: "带空白的空值", body: " \n\t null \r\n "},
		{name: "请求体为数组", body: `[]`},
		{name: "请求体为字符串", body: `"published"`},
		{name: "请求体为数字", body: `123`},
		{name: "请求体为布尔值", body: `true`},
		{
			name: "状态为数字",
			body: `{"expected_version":3,"status":1}`,
		},
		{
			name: "状态为布尔值",
			body: `{"expected_version":3,"status":true}`,
		},
		{
			name: "状态为数组",
			body: `{"expected_version":3,"status":[]}`,
		},
		{
			name: "状态为对象",
			body: `{"expected_version":3,"status":{}}`,
		},
		{
			name: "版本为字符串",
			body: `{"expected_version":"3","status":"published"}`,
		},
		{
			name: "版本为小数",
			body: `{"expected_version":3.5,"status":"published"}`,
		},
		{
			name: "版本为布尔值",
			body: `{"expected_version":true,"status":"published"}`,
		},
		{
			name: "版本超过整数解析范围",
			body: `{
				"expected_version":999999999999999999999999,
				"status":"published"
			}`,
		},
		{
			name: "连续两个对象",
			body: `{"expected_version":3,"status":"published"}{}`,
		},
		{
			name: "对象后附加空值",
			body: `{"expected_version":3,"status":"published"} null`,
		},
		{
			name: "对象后附加无效文本",
			body: `{"expected_version":3,"status":"published"} invalid`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				assignment: newAssignmentHandlerTestAssignment(),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentStatusUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+
					newAssignmentHandlerTestAssignment().ID+
					"/status",
				tt.body,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_request",
			)

			requireAssignmentStatusUpdateCalls(t, business, 0)
		})
	}
}

func TestAssignmentHandler_UpdateStatus_BusinessValidation(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		input service.UpdateAssignmentStatusInput
		err   error
		code  string
	}{
		{
			name: "缺少状态",
			body: `{"expected_version":3}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
			},
			err:  service.ErrInvalidAssignmentTargetStatus,
			code: "invalid_assignment_target_status",
		},
		{
			name: "状态为空值",
			body: `{"expected_version":3,"status":null}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
			},
			err:  service.ErrInvalidAssignmentTargetStatus,
			code: "invalid_assignment_target_status",
		},
		{
			name: "状态为空字符串",
			body: `{"expected_version":3,"status":""}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
			},
			err:  service.ErrInvalidAssignmentTargetStatus,
			code: "invalid_assignment_target_status",
		},
		{
			name: "草稿不能作为目标状态",
			body: `{"expected_version":3,"status":"draft"}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: 3,
				Status:          model.AssignmentStatusDraft,
			},
			err:  service.ErrInvalidAssignmentTargetStatus,
			code: "invalid_assignment_target_status",
		},
		{
			name: "缺少预期版本",
			body: `{"status":"published"}`,
			input: service.UpdateAssignmentStatusInput{
				Status: model.AssignmentStatusPublished,
			},
			err:  service.ErrInvalidAssignmentVersion,
			code: "invalid_assignment_version",
		},
		{
			name: "预期版本为空值",
			body: `{"expected_version":null,"status":"published"}`,
			input: service.UpdateAssignmentStatusInput{
				Status: model.AssignmentStatusPublished,
			},
			err:  service.ErrInvalidAssignmentVersion,
			code: "invalid_assignment_version",
		},
		{
			name: "预期版本为负数",
			body: `{"expected_version":-1,"status":"published"}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: -1,
				Status:          model.AssignmentStatusPublished,
			},
			err:  service.ErrInvalidAssignmentVersion,
			code: "invalid_assignment_version",
		},
		{
			name: "预期版本没有递增空间",
			body: `{
				"expected_version":2147483647,
				"status":"published"
			}`,
			input: service.UpdateAssignmentStatusInput{
				ExpectedVersion: 2147483647,
				Status:          model.AssignmentStatusPublished,
			},
			err:  service.ErrInvalidAssignmentVersion,
			code: "invalid_assignment_version",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				statusUpdateErr: tt.err,
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			assignmentID := newAssignmentHandlerTestAssignment().ID

			recorder := performAssignmentStatusUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+assignmentID+"/status",
				tt.body,
				"teacher-123",
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusBadRequest,
				tt.code,
			)

			requireAssignmentStatusUpdateCalls(t, business, 1)

			if !reflect.DeepEqual(
				business.receivedStatusUpdateInput,
				tt.input,
			) {
				t.Fatalf(
					"业务参数错误：实际为 %+v，预期为 %+v",
					business.receivedStatusUpdateInput,
					tt.input,
				)
			}
		})
	}
}

func TestAssignmentHandler_UpdateStatus_MissingContext(t *testing.T) {
	tests := []struct {
		name   string
		userID any
	}{
		{name: "没有用户上下文", userID: nil},
		{name: "用户编号为空", userID: ""},
		{name: "用户编号类型错误", userID: 123},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				assignment: newAssignmentHandlerTestAssignment(),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			recorder := performAssignmentStatusUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+
					newAssignmentHandlerTestAssignment().ID+
					"/status",
				`{"expected_version":3,"status":"published"}`,
				tt.userID,
			)

			requireAssignmentHandlerError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			requireAssignmentStatusUpdateCalls(t, business, 0)
		})
	}
}

func TestAssignmentHandler_UpdateStatus_ServiceErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{
			name:   "作业编号无效",
			err:    service.ErrInvalidAssignmentID,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_id",
		},
		{
			name:   "目标状态无效",
			err:    service.ErrInvalidAssignmentTargetStatus,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_target_status",
		},
		{
			name:   "预期版本无效",
			err:    service.ErrInvalidAssignmentVersion,
			status: http.StatusBadRequest,
			code:   "invalid_assignment_version",
		},
		{
			name:   "没有状态修改权限",
			err:    service.ErrAssignmentStatusUpdateForbidden,
			status: http.StatusForbidden,
			code:   "assignment_status_update_forbidden",
		},
		{
			name:   "用户已停用",
			err:    service.ErrUserDisabled,
			status: http.StatusForbidden,
			code:   "user_disabled",
		},
		{
			name:   "作业不存在",
			err:    repository.ErrAssignmentNotFound,
			status: http.StatusNotFound,
			code:   "assignment_not_found",
		},
		{
			name:   "课程不存在",
			err:    repository.ErrCourseNotFound,
			status: http.StatusNotFound,
			code:   "course_not_found",
		},
		{
			name:   "用户不存在",
			err:    repository.ErrUserNotFound,
			status: http.StatusNotFound,
			code:   "user_not_found",
		},
		{
			name:   "课程已经归档",
			err:    service.ErrArchivedCourseAssignmentStatusUpdate,
			status: http.StatusConflict,
			code:   "archived_course_assignment_status_update",
		},
		{
			name:   "状态流转无效",
			err:    service.ErrInvalidAssignmentStatusTransition,
			status: http.StatusConflict,
			code:   "invalid_assignment_status_transition",
		},
		{
			name:   "状态或版本冲突",
			err:    repository.ErrAssignmentStatusConflict,
			status: http.StatusConflict,
			code:   "assignment_status_conflict",
		},
		{
			name:   "未知内部错误",
			err:    errors.New("assignment-status-internal-marker"),
			status: http.StatusInternalServerError,
			code:   "internal_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			business := &fakeAssignmentHandlerService{
				// 包装错误，确认处理器能够识别错误链。
				statusUpdateErr: fmt.Errorf(
					"修改作业状态失败: %w",
					tt.err,
				),
			}
			h := NewAssignmentHandler(business, zap.NewNop())

			assignmentID := newAssignmentHandlerTestAssignment().ID

			recorder := performAssignmentStatusUpdateHandlerRequest(
				t,
				h,
				"/assignments/"+assignmentID+"/status",
				`{"expected_version":3,"status":"published"}`,
				"teacher-123",
			)

			response := requireAssignmentHandlerError(
				t,
				recorder,
				tt.status,
				tt.code,
			)

			requireAssignmentStatusUpdateCalls(t, business, 1)

			if business.receivedStatusUpdateUserID != "teacher-123" ||
				business.receivedStatusUpdateAssignmentID != assignmentID {
				t.Fatal("业务层收到的用户或作业编号错误")
			}

			if tt.status == http.StatusInternalServerError {
				if response.Message != "服务器内部错误" {
					t.Fatal("未知错误应返回统一提示")
				}

				if strings.Contains(
					recorder.Body.String(),
					"assignment-status-internal-marker",
				) {
					t.Fatal("响应不能泄露内部错误详情")
				}
			}
		})
	}
}

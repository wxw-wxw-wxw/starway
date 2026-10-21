package handler

import (
	"context"       // 定义业务接口使用的请求上下文。
	"encoding/json" // 使用标准库解析请求体，不经过 Gin 的结构校验器。
	"errors"        // 识别业务错误，包括被包装过的错误。
	"io"            // 使用 EOF（输入结束标记），检查请求体是否已完整读取。
	"net/http"      // 使用 HTTP（网络请求协议）状态码。
	"time"          // 表示请求和响应中的时间字段。

	"github.com/gin-gonic/gin" // 读取请求参数、绑定请求体和发送响应。
	"go.uber.org/zap"          // 记录服务器内部错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用作业数据模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别用户、课程不存在等仓储错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 使用创建作业的业务参数和业务错误。
)

// AssignmentService 定义作业处理器所需的业务能力。
type AssignmentService interface {
	CreateAssignment(
		ctx context.Context,
		userID string,
		courseID string,
		input service.CreateAssignmentInput,
	) (*model.Assignment, error)

	GetAssignment(
		ctx context.Context,
		userID string,
		assignmentID string,
	) (*model.Assignment, error)

	ListCourseAssignments(
		ctx context.Context,
		userID string,
		courseID string,
		limit int,
		offset int,
	) ([]model.Assignment, error)

	UpdateAssignmentDetails(
		ctx context.Context,
		userID string,
		assignmentID string,
		input service.UpdateAssignmentDetailsInput,
	) (*model.Assignment, error)

	UpdateAssignmentStatus(
		ctx context.Context,
		userID string,
		assignmentID string,
		input service.UpdateAssignmentStatusInput,
	) (*model.Assignment, error)
}

// AssignmentHandler 负责作业相关的请求与响应。
type AssignmentHandler struct {
	assignmentService AssignmentService
	logger            *zap.Logger
}

// NewAssignmentHandler 创建作业请求处理器。
func NewAssignmentHandler(
	assignmentService AssignmentService,
	logger *zap.Logger,
) *AssignmentHandler {
	return &AssignmentHandler{
		assignmentService: assignmentService,
		logger:            logger,
	}
}

// createAssignmentRequest 表示客户端可以提供的创建字段。
type createAssignmentRequest struct {
	Title       string     `json:"title"`
	Description *string    `json:"description"`
	DueAt       *time.Time `json:"due_at"`
	MaxScore    *string    `json:"max_score"`
}

// updateAssignmentDetailsRequest 表示修改作业内容的请求体。
type updateAssignmentDetailsRequest struct {
	ExpectedVersion int `json:"expected_version"`

	Title       json.RawMessage `json:"title"`
	Description json.RawMessage `json:"description"`
	DueAt       json.RawMessage `json:"due_at"`
	MaxScore    json.RawMessage `json:"max_score"`
}

// serviceInput 保留字段是否传入的信息，并转换为业务层参数。
func (r updateAssignmentDetailsRequest) serviceInput() (
	service.UpdateAssignmentDetailsInput,
	error,
) {
	input := service.UpdateAssignmentDetailsInput{
		ExpectedVersion: r.ExpectedVersion,
	}

	if r.Title != nil {
		input.TitleProvided = true

		if err := json.Unmarshal(r.Title, &input.Title); err != nil {
			return service.UpdateAssignmentDetailsInput{}, err
		}
	}

	if r.Description != nil {
		input.DescriptionProvided = true

		if err := json.Unmarshal(
			r.Description,
			&input.Description,
		); err != nil {
			return service.UpdateAssignmentDetailsInput{}, err
		}
	}

	if r.DueAt != nil {
		input.DueAtProvided = true

		if err := json.Unmarshal(r.DueAt, &input.DueAt); err != nil {
			return service.UpdateAssignmentDetailsInput{}, err
		}
	}

	if r.MaxScore != nil {
		input.MaxScoreProvided = true

		if err := json.Unmarshal(
			r.MaxScore,
			&input.MaxScore,
		); err != nil {
			return service.UpdateAssignmentDetailsInput{}, err
		}
	}

	return input, nil
}

// updateAssignmentStatusRequest 表示发布或关闭作业的请求体。
type updateAssignmentStatusRequest struct {
	ExpectedVersion int    `json:"expected_version"`
	Status          string `json:"status"`
}

// assignmentResponse 表示返回给客户端的作业信息。
type assignmentResponse struct {
	ID          string     `json:"id"`
	CourseID    string     `json:"course_id"`
	CreatorID   string     `json:"creator_id"`
	Title       string     `json:"title"`
	Description *string    `json:"description"`
	Status      string     `json:"status"`
	DueAt       *time.Time `json:"due_at"`
	MaxScore    *string    `json:"max_score"`
	Version     int        `json:"version"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// assignmentListResponse 表示作业列表及其分页位置。
type assignmentListResponse struct {
	Items  []assignmentResponse `json:"items"`
	Limit  int                  `json:"limit"`
	Offset int                  `json:"offset"`
}

// Create 处理教师或管理员创建作业的请求。
func (h *AssignmentHandler) Create(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error(
			"user ID missing from request context",
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	courseID := c.Param("course_id")

	// 直接解析请求体，避免空指针进入 Gin 的结构校验器。
	var request *createAssignmentRequest

	decoder := json.NewDecoder(c.Request.Body)

	if err := decoder.Decode(&request); err != nil || request == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效，请检查字段类型和时间格式",
			},
		)
		return
	}

	// 请求体只允许包含一个对象，后面可以有空白，但不能有其他内容。
	var extra json.RawMessage

	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体只能包含一个 JSON 对象",
			},
		)
		return
	}

	assignment, err := h.assignmentService.CreateAssignment(
		c.Request.Context(),
		userID,
		courseID,
		service.CreateAssignmentInput{
			Title:       request.Title,
			Description: request.Description,
			DueAt:       request.DueAt,
			MaxScore:    request.MaxScore,
		},
	)
	if err != nil {
		h.writeAssignmentError(
			c,
			userID,
			courseID,
			"",
			"create assignment failed",
			err,
		)
		return
	}

	c.JSON(
		http.StatusCreated,
		newAssignmentResponse(assignment),
	)
}

// Get 处理查询作业详情的请求。
func (h *AssignmentHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error(
			"user ID missing from request context",
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	assignmentID := c.Param("assignment_id")

	assignment, err := h.assignmentService.GetAssignment(
		c.Request.Context(),
		userID,
		assignmentID,
	)
	if err != nil {
		h.writeAssignmentError(
			c,
			userID,
			"",
			assignmentID,
			"get assignment failed",
			err,
		)
		return
	}

	c.JSON(
		http.StatusOK,
		newAssignmentResponse(assignment),
	)
}

// ListByCourse 处理查询指定课程作业列表的请求。
func (h *AssignmentHandler) ListByCourse(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error(
			"user ID missing from request context",
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	courseID := c.Param("course_id")

	// 与现有课程、选课列表保持一致，只解析分页参数的整数格式。
	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "分页参数格式无效",
			},
		)
		return
	}

	assignments, err := h.assignmentService.ListCourseAssignments(
		c.Request.Context(),
		userID,
		courseID,
		limit,
		offset,
	)
	if err != nil {
		h.writeAssignmentError(
			c,
			userID,
			courseID,
			"",
			"list course assignments failed",
			err,
		)
		return
	}

	c.JSON(
		http.StatusOK,
		newAssignmentListResponse(assignments, limit, offset),
	)
}

// Update 处理作业内容的部分修改请求。
func (h *AssignmentHandler) Update(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error(
			"user ID missing from request context",
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	assignmentID := c.Param("assignment_id")

	// 使用标准库解析，避免整个请求体为空值时进入 Gin 的指针校验逻辑。
	var request *updateAssignmentDetailsRequest
	decoder := json.NewDecoder(c.Request.Body)

	if err := decoder.Decode(&request); err != nil || request == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效，请检查字段类型",
			},
		)
		return
	}

	// 只允许一个完整对象，末尾可以有空白，不能有其他内容。
	var extra json.RawMessage

	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体只能包含一个 JSON 对象",
			},
		)
		return
	}

	input, err := request.serviceInput()
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "作业字段格式无效，请检查字段类型和时间格式",
			},
		)
		return
	}

	assignment, err := h.assignmentService.UpdateAssignmentDetails(
		c.Request.Context(),
		userID,
		assignmentID,
		input,
	)
	if err != nil {
		h.writeAssignmentError(
			c,
			userID,
			"",
			assignmentID,
			"update assignment details failed",
			err,
		)
		return
	}

	c.JSON(
		http.StatusOK,
		newAssignmentResponse(assignment),
	)
}

// UpdateStatus 处理发布或关闭作业的请求。
func (h *AssignmentHandler) UpdateStatus(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error(
			"user ID missing from request context",
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	assignmentID := c.Param("assignment_id")

	// 使用标准库解析，避免整个请求体为空值时进入 Gin 的指针校验逻辑。
	var request *updateAssignmentStatusRequest
	decoder := json.NewDecoder(c.Request.Body)

	if err := decoder.Decode(&request); err != nil || request == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效，请检查状态和版本字段类型",
			},
		)
		return
	}

	// 请求体只能包含一个对象，末尾可以有空白。
	var extra json.RawMessage

	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体只能包含一个 JSON 对象",
			},
		)
		return
	}

	assignment, err := h.assignmentService.UpdateAssignmentStatus(
		c.Request.Context(),
		userID,
		assignmentID,
		service.UpdateAssignmentStatusInput{
			ExpectedVersion: request.ExpectedVersion,
			Status:          request.Status,
		},
	)
	if err != nil {
		h.writeAssignmentError(
			c,
			userID,
			"",
			assignmentID,
			"update assignment status failed",
			err,
		)
		return
	}

	c.JSON(
		http.StatusOK,
		newAssignmentResponse(assignment),
	)
}

// writeAssignmentError 将业务错误转换为接口响应。
func (h *AssignmentHandler) writeAssignmentError(
	c *gin.Context,
	userID string,
	courseID string,
	assignmentID string,
	logMessage string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidAssignmentTargetStatus):
		status = http.StatusBadRequest
		code = "invalid_assignment_target_status"
		message = "作业目标状态只能是 published 或 closed"

	case errors.Is(err, service.ErrAssignmentStatusUpdateForbidden):
		status = http.StatusForbidden
		code = "assignment_status_update_forbidden"
		message = "当前用户无权修改该作业状态"

	case errors.Is(err, service.ErrArchivedCourseAssignmentStatusUpdate):
		status = http.StatusConflict
		code = "archived_course_assignment_status_update"
		message = "已归档课程不能修改作业状态"

	case errors.Is(err, service.ErrInvalidAssignmentStatusTransition):
		status = http.StatusConflict
		code = "invalid_assignment_status_transition"
		message = "作业当前状态不允许执行该操作"

	case errors.Is(err, repository.ErrAssignmentStatusConflict):
		status = http.StatusConflict
		code = "assignment_status_conflict"
		message = "作业状态或版本已经发生变化，请刷新后重试"

	case errors.Is(err, service.ErrEmptyAssignmentUpdate):
		status = http.StatusBadRequest
		code = "empty_assignment_update"
		message = "至少需要提供一个可修改字段"

	case errors.Is(err, service.ErrInvalidAssignmentVersion):
		status = http.StatusBadRequest
		code = "invalid_assignment_version"
		message = "预期版本号必须为 1 到 2147483646 的整数"

	case errors.Is(err, service.ErrAssignmentUpdateForbidden):
		status = http.StatusForbidden
		code = "assignment_update_forbidden"
		message = "当前用户无权修改该作业"

	case errors.Is(err, service.ErrArchivedCourseAssignmentUpdate):
		status = http.StatusConflict
		code = "archived_course_assignment_update"
		message = "已归档课程不能修改作业内容"

	case errors.Is(err, service.ErrAssignmentNotEditable):
		status = http.StatusConflict
		code = "assignment_not_editable"
		message = "只有草稿作业允许修改内容"

	case errors.Is(err, repository.ErrAssignmentUpdateConflict):
		status = http.StatusConflict
		code = "assignment_update_conflict"
		message = "作业已经发生变化，请刷新后重新确认修改内容"

	case errors.Is(err, service.ErrInvalidAssignmentPagination):
		status = http.StatusBadRequest
		code = "invalid_pagination"
		message = "返回数量必须为 1 到 100，省略或为 0 时默认 20；跳过数量不能小于 0"

	case errors.Is(err, service.ErrInvalidCourseID):
		status = http.StatusBadRequest
		code = "invalid_course_id"
		message = "课程编号格式无效"

	case errors.Is(err, service.ErrInvalidAssignmentID):
		status = http.StatusBadRequest
		code = "invalid_assignment_id"
		message = "作业编号格式无效"

	case errors.Is(err, service.ErrInvalidAssignmentTitle):
		status = http.StatusBadRequest
		code = "invalid_assignment_title"
		message = "作业标题必须为有效文本，且长度为 1 到 120 个字符"

	case errors.Is(err, service.ErrInvalidAssignmentDueAt):
		status = http.StatusBadRequest
		code = "invalid_assignment_due_at"
		message = "作业截止时间无效"

	case errors.Is(err, service.ErrInvalidAssignmentMaxScore):
		status = http.StatusBadRequest
		code = "invalid_assignment_max_score"
		message = "作业满分必须为 0.01 到 999999.99，且最多包含两位小数"

	case errors.Is(err, service.ErrAssignmentCreationForbidden):
		status = http.StatusForbidden
		code = "assignment_creation_forbidden"
		message = "当前用户无权在该课程中创建作业"

	case errors.Is(err, service.ErrAssignmentAccessForbidden):
		status = http.StatusForbidden
		code = "assignment_access_forbidden"
		message = "当前用户无权查看该作业"

	case errors.Is(err, service.ErrUserDisabled):
		status = http.StatusForbidden
		code = "user_disabled"
		message = "用户已被禁用"

	case errors.Is(err, repository.ErrAssignmentNotFound):
		status = http.StatusNotFound
		code = "assignment_not_found"
		message = "作业不存在"

	case errors.Is(err, repository.ErrCourseNotFound):
		status = http.StatusNotFound
		code = "course_not_found"
		message = "课程不存在"

	case errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = "user_not_found"
		message = "用户不存在"

	case errors.Is(err, service.ErrArchivedCourseAssignmentCreation):
		status = http.StatusConflict
		code = "archived_course_assignment_creation"
		message = "已归档课程不能新增作业"

	default:
		h.logger.Error(
			logMessage,
			zap.String("user_id", userID),
			zap.String("course_id", courseID),
			zap.String("assignment_id", assignmentID),
			zap.Error(err),
		)
	}

	c.JSON(
		status,
		errorResponse{
			Code:    code,
			Message: message,
		},
	)
}

// newAssignmentResponse 将内部模型转换为客户端响应。
func newAssignmentResponse(
	assignment *model.Assignment,
) assignmentResponse {
	return assignmentResponse{
		ID:          assignment.ID,
		CourseID:    assignment.CourseID,
		CreatorID:   assignment.CreatorID,
		Title:       assignment.Title,
		Description: assignment.Description,
		Status:      assignment.Status,
		DueAt:       assignment.DueAt,
		MaxScore:    assignment.MaxScore,
		Version:     assignment.Version,
		CreatedAt:   assignment.CreatedAt,
		UpdatedAt:   assignment.UpdatedAt,
	}
}

// newAssignmentListResponse 将作业模型列表转换为客户端响应。
func newAssignmentListResponse(
	assignments []model.Assignment,
	limit int,
	offset int,
) assignmentListResponse {
	if limit == 0 {
		limit = service.DefaultAssignmentListLimit
	}

	items := make([]assignmentResponse, 0, len(assignments))

	for i := range assignments {
		items = append(
			items,
			newAssignmentResponse(&assignments[i]),
		)
	}

	return assignmentListResponse{
		Items:  items,
		Limit:  limit,
		Offset: offset,
	}
}

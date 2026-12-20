package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// CourseService 定义 CourseHandler 所需要的课程业务能力。
type CourseService interface {
	CreateCourse(
		ctx context.Context,
		userID string,
		title string,
		description *string,
		capacity *int,
	) (*model.Course, error)

	GetCourse(
		ctx context.Context,
		userID string,
		courseID string,
	) (*model.Course, error)

	UpdateCourseStatus(
		ctx context.Context,
		userID string,
		courseID string,
		newStatus string,
	) (*model.Course, error)

	UpdateCourseDetails(
		ctx context.Context,
		userID string,
		courseID string,
		input service.UpdateCourseDetailsInput,
	) (*model.Course, error)

	ListMyCourses(
		ctx context.Context,
		userID string,
		limit int,
		offset int,
	) ([]model.Course, error)

	ListPublishedCoursePage(
		ctx context.Context,
		userID string,
		search *model.CourseSearch,
		limit int,
		offset int,
		cursor string,
	) (service.PublishedCoursePage, error)
}

// CourseHandler 负责课程相关的 HTTP 请求与响应。
type CourseHandler struct {
	courseService CourseService
	logger        *zap.Logger
}

// NewCourseHandler 创建课程 HTTP 处理器。
func NewCourseHandler(
	courseService CourseService,
	logger *zap.Logger,
) *CourseHandler {

	return &CourseHandler{
		courseService: courseService,
		logger:        logger,
	}
}

// createCourseRequest 表示创建课程的请求体。
type createCourseRequest struct {
	Title string `json:"title"`

	Description *string `json:"description"`

	Capacity *int `json:"capacity"`
}

// updateCourseStatusRequest 表示修改课程状态的请求体。
type updateCourseStatusRequest struct {
	Status string `json:"status"`
}

// updateCourseDetailsRequest 表示修改课程基本信息的请求体。
type updateCourseDetailsRequest struct {
	ExpectedUpdatedAt time.Time `json:"expected_updated_at"`

	Title json.RawMessage `json:"title"`

	Description json.RawMessage `json:"description"`

	Capacity json.RawMessage `json:"capacity"`
}

// courseResponse 表示返回给客户端的课程信息。
type courseResponse struct {
	ID string `json:"id"`

	TeacherID string `json:"teacher_id"`

	Title string `json:"title"`

	Description *string `json:"description"`

	Status string `json:"status"`

	Capacity *int `json:"capacity"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// courseListResponse 表示课程列表及其分页位置。
type courseListResponse struct {
	Items []courseResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	NextCursor string `json:"next_cursor,omitempty"`
}

// serviceInput 将原始 JSON 字段转换为业务层更新参数。
func (r updateCourseDetailsRequest) serviceInput() (service.UpdateCourseDetailsInput, error) {

	input := service.UpdateCourseDetailsInput{
		ExpectedUpdatedAt: r.ExpectedUpdatedAt,
	}

	if r.Title != nil {

		input.TitleProvided = true

		if err := json.Unmarshal(
			r.Title,
			&input.Title,
		); err != nil {

			return service.UpdateCourseDetailsInput{}, err
		}
	}

	if r.Description != nil {

		input.DescriptionProvided = true

		if err := json.Unmarshal(
			r.Description,
			&input.Description,
		); err != nil {

			return service.UpdateCourseDetailsInput{}, err
		}
	}

	if r.Capacity != nil {

		input.CapacityProvided = true

		if err := json.Unmarshal(
			r.Capacity,
			&input.Capacity,
		); err != nil {

			return service.UpdateCourseDetailsInput{}, err
		}
	}

	return input, nil
}

// Create 处理教师创建课程的请求。
func (h *CourseHandler) Create(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	var request createCourseRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
			},
		)

		return
	}

	course, err := h.courseService.CreateCourse(
		c.Request.Context(),
		userID,
		request.Title,
		request.Description,
		request.Capacity,
	)

	switch {

	case errors.Is(
		err,
		service.ErrInvalidCourseTitle,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_title",
				Message: "课程标题长度必须为 1 到 120 个字符",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseCapacity,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_capacity",
				Message: "课程容量必须大于 0",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrCourseCreationForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_creation_forbidden",
				Message: "当前用户无权创建课程",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrUserDisabled,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrUserNotFound,
	) ||
		errors.Is(
			err,
			repository.ErrCourseTeacherNotFound,
		):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

		return

	case err != nil:

		h.logger.Error(
			"create course failed",
			zap.String(
				"user_id",
				userID,
			),
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)

		return
	}

	c.JSON(
		http.StatusCreated,
		newCourseResponse(
			course,
		),
	)
}

// Get 返回当前用户有权查看的课程详情。
func (h *CourseHandler) Get(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	courseID := c.Param(
		"course_id",
	)

	course, err := h.courseService.GetCourse(
		c.Request.Context(),
		userID,
		courseID,
	)

	switch {

	case errors.Is(
		err,
		service.ErrInvalidCourseID,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_id",
				Message: "课程 ID 格式无效",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrCourseAccessForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_access_forbidden",
				Message: "当前用户无权查看该课程",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrUserDisabled,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "course_not_found",
				Message: "课程不存在",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrUserNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

		return

	case err != nil:

		h.logger.Error(
			"get course failed",
			zap.String(
				"user_id",
				userID,
			),
			zap.String(
				"course_id",
				courseID,
			),
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newCourseResponse(
			course,
		),
	)
}

// Update 处理课程基本信息修改请求。
func (h *CourseHandler) Update(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	courseID := c.Param(
		"course_id",
	)

	var request updateCourseDetailsRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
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
				Message: "课程字段格式无效",
			},
		)

		return
	}

	course, err := h.courseService.UpdateCourseDetails(
		c.Request.Context(),
		userID,
		courseID,
		input,
	)

	switch {

	case errors.Is(
		err,
		service.ErrInvalidCourseID,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_id",
				Message: "课程 ID 格式无效",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrEmptyCourseUpdate,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "empty_course_update",
				Message: "至少需要提供一个可更新字段",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseUpdatedAt,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_updated_at",
				Message: "expected_updated_at 不能为空",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseTitle,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_title",
				Message: "课程标题长度必须为 1 到 120 个字符",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseCapacity,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_capacity",
				Message: "课程容量必须大于 0",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrCourseDetailsUpdateForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_details_update_forbidden",
				Message: "当前用户无权修改该课程",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrUserDisabled,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "course_not_found",
				Message: "课程不存在",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrUserNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrArchivedCourseUpdate,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "archived_course_update",
				Message: "已归档课程不能继续编辑",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseUpdateConflict,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "course_update_conflict",
				Message: "课程已经发生变化，请刷新后重试",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseCapacityBelowEnrollment,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "course_capacity_below_enrollment",
				Message: "课程容量不能低于当前有效选课人数",
			},
		)

		return
	case err != nil:

		h.logger.Error(
			"update course details failed",
			zap.String(
				"user_id",
				userID,
			),
			zap.String(
				"course_id",
				courseID,
			),
			zap.Time(
				"expected_updated_at",
				request.ExpectedUpdatedAt,
			),
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newCourseResponse(
			course,
		),
	)
}

// UpdateStatus 处理课程发布和归档请求。
func (h *CourseHandler) UpdateStatus(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	courseID := c.Param(
		"course_id",
	)

	var request updateCourseStatusRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
			},
		)

		return
	}

	course, err := h.courseService.UpdateCourseStatus(
		c.Request.Context(),
		userID,
		courseID,
		request.Status,
	)

	switch {

	case errors.Is(
		err,
		service.ErrInvalidCourseID,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_id",
				Message: "课程 ID 格式无效",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseTargetStatus,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_course_target_status",
				Message: "目标状态只能是 published 或 archived",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrCourseStatusUpdateForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_status_update_forbidden",
				Message: "当前用户无权修改该课程状态",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrUserDisabled,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "course_not_found",
				Message: "课程不存在",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrUserNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

		return

	case errors.Is(
		err,
		service.ErrInvalidCourseStatusTransition,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "invalid_course_status_transition",
				Message: "课程当前状态不允许执行该操作",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseStatusConflict,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "course_status_conflict",
				Message: "课程状态已经发生变化，请刷新后重试",
			},
		)

		return

	case err != nil:

		h.logger.Error(
			"update course status failed",
			zap.String(
				"user_id",
				userID,
			),
			zap.String(
				"course_id",
				courseID,
			),
			zap.String(
				"target_status",
				request.Status,
			),
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newCourseResponse(
			course,
		),
	)
}

// ListPublished 返回当前用户可以查看的已发布课程。
func (h *CourseHandler) ListPublished(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	limit, offset, err := parseCoursePagination(
		c,
	)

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

	ctx := c.Request.Context()
	query := c.Request.URL.Query()
	cursor := query.Get("cursor")
	if query.Has("cursor") && (cursor == "" || query.Has("offset") || len(query["cursor"]) != 1) {
		h.writeCourseListError(c, userID, "list published courses failed", service.ErrInvalidPublishedCourseCursor)
		return
	}
	var search *model.CourseSearch
	if query.Has("search_by") || query.Has("q") || query.Has("match") {
		search = &model.CourseSearch{
			Field:   model.CourseSearchField(query.Get("search_by")),
			Keyword: query.Get("q"),
			Match:   model.TeacherNameMatch(query.Get("match")),
		}
	}
	page, err := h.courseService.ListPublishedCoursePage(ctx, userID, search, limit, offset, cursor)

	if err != nil {

		h.writeCourseListError(
			c,
			userID,
			"list published courses failed",
			err,
		)

		return
	}

	response := newCourseListResponse(page.Courses, limit, offset)
	response.NextCursor = page.NextCursor
	c.JSON(http.StatusOK, response)
}

// ListMine 返回当前教师创建的课程。
func (h *CourseHandler) ListMine(
	c *gin.Context,
) {

	userID, valid := authenticatedUserID(
		c,
	)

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

	limit, offset, err := parseCoursePagination(
		c,
	)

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

	courses, err := h.courseService.ListMyCourses(
		c.Request.Context(),
		userID,
		limit,
		offset,
	)

	if err != nil {

		h.writeCourseListError(
			c,
			userID,
			"list teacher courses failed",
			err,
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newCourseListResponse(
			courses,
			limit,
			offset,
		),
	)
}

// newCourseListResponse 将课程模型列表转换为 API 列表响应。
func newCourseListResponse(
	courses []model.Course,
	limit int,
	offset int,
) courseListResponse {

	if limit == 0 {
		limit = service.DefaultCourseListLimit
	}

	items := make(
		[]courseResponse,
		0,
		len(courses),
	)

	for index := range courses {

		items = append(
			items,
			newCourseResponse(
				&courses[index],
			),
		)
	}

	return courseListResponse{
		Items:  items,
		Limit:  limit,
		Offset: offset,
	}
}

// parseCoursePagination 解析课程列表的分页查询参数。
func parseCoursePagination(
	c *gin.Context,
) (int, int, error) {

	limit, err := parseOptionalInteger(
		c.Query("limit"),
	)

	if err != nil {
		return 0, 0, err
	}

	offset, err := parseOptionalInteger(
		c.Query("offset"),
	)

	if err != nil {
		return 0, 0, err
	}

	return limit, offset, nil
}

// parseOptionalInteger 解析可省略的整数查询参数。
func parseOptionalInteger(
	value string,
) (int, error) {

	if value == "" {
		return 0, nil
	}

	return strconv.Atoi(
		value,
	)
}

// writeCourseListError 将课程列表业务错误转换为 HTTP 响应。
func (h *CourseHandler) writeCourseListError(
	c *gin.Context,
	userID string,
	logMessage string,
	err error,
) {

	switch {

	case errors.Is(err, service.ErrPublishedCourseListBusy):
		c.Header("Retry-After", "1")
		c.JSON(
			http.StatusServiceUnavailable,
			errorResponse{
				Code:    "course_list_busy",
				Message: "课程列表暂时繁忙，请稍后重试",
			},
		)

	case errors.Is(err, service.ErrInvalidCourseSearch):
		c.JSON(http.StatusBadRequest, errorResponse{
			Code:    "invalid_course_search",
			Message: "请输入所选搜索方式对应的名称或完整教师编号",
		})

	case errors.Is(err, service.ErrPublishedCourseCursorRequired):
		c.JSON(http.StatusBadRequest, errorResponse{
			Code:    "course_cursor_required",
			Message: "第 21 页起请使用上一页返回的 cursor 翻页",
		})

	case errors.Is(err, service.ErrInvalidPublishedCourseCursor):
		c.JSON(http.StatusBadRequest, errorResponse{
			Code:    "invalid_course_cursor",
			Message: "课程分页游标无效，请返回前 20 页重新翻页",
		})

	case errors.Is(
		err,
		service.ErrInvalidCoursePagination,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "limit 必须为 1 到 100，offset 不能小于 0",
			},
		)

	case errors.Is(
		err,
		service.ErrCourseListingForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_listing_forbidden",
				Message: "当前用户无权查看教师课程列表",
			},
		)

	case errors.Is(
		err,
		service.ErrUserDisabled,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

	case errors.Is(
		err,
		repository.ErrUserNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

	default:

		h.logger.Error(
			logMessage,
			zap.String(
				"user_id",
				userID,
			),
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)
	}
}

// newCourseResponse 将内部课程模型转换为 API 响应。
func newCourseResponse(
	course *model.Course,
) courseResponse {

	return courseResponse{
		ID:          course.ID,
		TeacherID:   course.TeacherID,
		Title:       course.Title,
		Description: course.Description,
		Status:      course.Status,
		Capacity:    course.Capacity,
		CreatedAt:   course.CreatedAt,
		UpdatedAt:   course.UpdatedAt,
	}
}

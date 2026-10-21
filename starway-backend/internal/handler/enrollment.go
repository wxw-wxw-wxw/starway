package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// EnrollmentService 定义 EnrollmentHandler 所需要的选课业务能力。
type EnrollmentService interface {
	EnrollCourse(
		ctx context.Context,
		userID string,
		courseID string,
	) (*model.CourseEnrollment, error)

	ListMyCourses(
		ctx context.Context,
		userID string,
		limit int,
		offset int,
	) ([]model.EnrolledCourse, error)
}

// EnrollmentHandler 负责学生选课相关的 HTTP 请求与响应。
type EnrollmentHandler struct {
	enrollmentService EnrollmentService
	logger            *zap.Logger
}

// NewEnrollmentHandler 创建选课 HTTP 处理器。
func NewEnrollmentHandler(
	enrollmentService EnrollmentService,
	logger *zap.Logger,
) *EnrollmentHandler {

	return &EnrollmentHandler{
		enrollmentService: enrollmentService,
		logger:            logger,
	}
}

// enrollmentResponse 表示选课成功后返回给客户端的信息。
type enrollmentResponse struct {
	ID string `json:"id"`

	CourseID string `json:"course_id"`

	StudentID string `json:"student_id"`

	Status string `json:"status"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// enrolledCourseResponse 表示一条选课关系及其对应的课程信息。
type enrolledCourseResponse struct {
	Enrollment enrollmentResponse `json:"enrollment"`

	Course courseResponse `json:"course"`
}

// enrolledCourseListResponse 表示学生已选课程列表及分页位置。
type enrolledCourseListResponse struct {
	Items []enrolledCourseResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`
}

// Enroll 处理当前学生加入课程的请求。
func (h *EnrollmentHandler) Enroll(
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

	enrollment, err := h.enrollmentService.EnrollCourse(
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
		service.ErrCourseEnrollmentForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "course_enrollment_forbidden",
				Message: "当前用户身份不允许加入课程",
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
		repository.ErrCourseNotOpenForEnrollment,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "course_not_open_for_enrollment",
				Message: "课程当前不允许加入",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrEnrollmentAlreadyExists,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "enrollment_already_exists",
				Message: "你已经加入过该课程",
			},
		)

		return

	case errors.Is(
		err,
		repository.ErrCourseCapacityReached,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "course_capacity_reached",
				Message: "课程人数已满",
			},
		)

		return

	case err != nil:

		h.logger.Error(
			"enroll course failed",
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
		http.StatusCreated,
		newEnrollmentResponse(
			enrollment,
		),
	)
}

// ListMine 返回当前学生有效且可访问的已选课程。
func (h *EnrollmentHandler) ListMine(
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

	enrolledCourses, err :=
		h.enrollmentService.ListMyCourses(
			c.Request.Context(),
			userID,
			limit,
			offset,
		)

	switch {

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

		return

	case errors.Is(
		err,
		service.ErrEnrollmentListingForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "enrollment_listing_forbidden",
				Message: "当前用户无权查看学生已选课程",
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
			"list enrolled courses failed",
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
		http.StatusOK,
		newEnrolledCourseListResponse(
			enrolledCourses,
			limit,
			offset,
		),
	)
}

// newEnrolledCourseListResponse 将已选课程模型转换为 API 列表响应。
func newEnrolledCourseListResponse(
	enrolledCourses []model.EnrolledCourse,
	limit int,
	offset int,
) enrolledCourseListResponse {

	if limit == 0 {
		limit = service.DefaultCourseListLimit
	}

	items := make(
		[]enrolledCourseResponse,
		0,
		len(enrolledCourses),
	)

	for index := range enrolledCourses {

		items = append(
			items,
			enrolledCourseResponse{
				Enrollment: newEnrollmentResponse(
					&enrolledCourses[index].Enrollment,
				),
				Course: newCourseResponse(
					&enrolledCourses[index].Course,
				),
			},
		)
	}

	return enrolledCourseListResponse{
		Items:  items,
		Limit:  limit,
		Offset: offset,
	}
}

// newEnrollmentResponse 将内部选课模型转换为 API 响应。
func newEnrollmentResponse(
	enrollment *model.CourseEnrollment,
) enrollmentResponse {

	return enrollmentResponse{
		ID:        enrollment.ID,
		CourseID:  enrollment.CourseID,
		StudentID: enrollment.StudentID,
		Status:    enrollment.Status,
		CreatedAt: enrollment.CreatedAt,
		UpdatedAt: enrollment.UpdatedAt,
	}
}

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

// LessonService 定义 LessonHandler 所需要的课时业务能力。
type LessonService interface {
	CreateLesson(
		ctx context.Context,
		userID string,
		courseID string,
		input service.CreateLessonInput,
	) (*model.Lesson, error)

	ListCourseLessons(
		ctx context.Context,
		userID string,
		courseID string,
	) ([]model.Lesson, error)
}

// LessonHandler 负责课时相关的 HTTP 请求与响应。
type LessonHandler struct {
	lessonService LessonService
	logger        *zap.Logger
}

// NewLessonHandler 创建课时 HTTP 处理器。
func NewLessonHandler(
	lessonService LessonService,
	logger *zap.Logger,
) *LessonHandler {

	return &LessonHandler{
		lessonService: lessonService,
		logger:        logger,
	}
}

// createLessonRequest 表示创建课时的请求体。
type createLessonRequest struct {
	Title string `json:"title"`

	Description *string `json:"description"`

	VideoURL *string `json:"video_url"`

	Position int `json:"position"`

	DurationSeconds *int `json:"duration_seconds"`
}

// lessonResponse 表示返回给客户端的课时信息。
type lessonResponse struct {
	ID string `json:"id"`

	CourseID string `json:"course_id"`

	Title string `json:"title"`

	Description *string `json:"description"`

	VideoURL *string `json:"video_url"`

	Position int `json:"position"`

	DurationSeconds *int `json:"duration_seconds"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// lessonListResponse 表示课程课时列表。
type lessonListResponse struct {
	Items []lessonResponse `json:"items"`
}

// Create 处理教师或管理员创建课时的请求。
func (h *LessonHandler) Create(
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

	var request createLessonRequest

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

	lesson, err := h.lessonService.CreateLesson(
		c.Request.Context(),
		userID,
		courseID,
		service.CreateLessonInput{
			Title:           request.Title,
			Description:     request.Description,
			VideoURL:        request.VideoURL,
			Position:        request.Position,
			DurationSeconds: request.DurationSeconds,
		},
	)

	if err != nil {

		h.writeLessonError(
			c,
			userID,
			courseID,
			"create lesson failed",
			err,
		)

		return
	}

	c.JSON(
		http.StatusCreated,
		newLessonResponse(
			lesson,
		),
	)
}

// List 返回当前用户有权查看的课程课时目录。
func (h *LessonHandler) List(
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

	lessons, err :=
		h.lessonService.ListCourseLessons(
			c.Request.Context(),
			userID,
			courseID,
		)

	if err != nil {

		h.writeLessonError(
			c,
			userID,
			courseID,
			"list course lessons failed",
			err,
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newLessonListResponse(
			lessons,
		),
	)
}

// writeLessonError 将课时业务错误转换为 HTTP 响应。
func (h *LessonHandler) writeLessonError(
	c *gin.Context,
	userID string,
	courseID string,
	logMessage string,
	err error,
) {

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

	case errors.Is(
		err,
		service.ErrInvalidLessonTitle,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_lesson_title",
				Message: "课时标题长度必须为 1 到 120 个字符",
			},
		)

	case errors.Is(
		err,
		service.ErrInvalidLessonPosition,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_lesson_position",
				Message: "课时位置必须大于 0",
			},
		)

	case errors.Is(
		err,
		service.ErrInvalidLessonDuration,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_lesson_duration",
				Message: "课时时长必须大于 0",
			},
		)

	case errors.Is(
		err,
		service.ErrLessonCreationForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "lesson_creation_forbidden",
				Message: "当前用户无权在该课程中创建课时",
			},
		)

	case errors.Is(
		err,
		service.ErrLessonAccessForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "lesson_access_forbidden",
				Message: "当前用户无权查看该课程的课时",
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
		repository.ErrCourseNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "course_not_found",
				Message: "课程不存在",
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

	case errors.Is(
		err,
		service.ErrArchivedCourseLessonCreation,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "archived_course_lesson_creation",
				Message: "已归档课程不能新增课时",
			},
		)

	case errors.Is(
		err,
		repository.ErrLessonPositionConflict,
	):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "lesson_position_conflict",
				Message: "该课时位置已经被占用",
			},
		)

	default:

		h.logger.Error(
			logMessage,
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
	}
}

// newLessonResponse 将内部课时模型转换为 API 响应。
func newLessonResponse(
	lesson *model.Lesson,
) lessonResponse {

	return lessonResponse{
		ID:              lesson.ID,
		CourseID:        lesson.CourseID,
		Title:           lesson.Title,
		Description:     lesson.Description,
		VideoURL:        lesson.VideoURL,
		Position:        lesson.Position,
		DurationSeconds: lesson.DurationSeconds,
		CreatedAt:       lesson.CreatedAt,
		UpdatedAt:       lesson.UpdatedAt,
	}
}

// newLessonListResponse 将课时模型列表转换为 API 列表响应。
func newLessonListResponse(
	lessons []model.Lesson,
) lessonListResponse {

	items := make(
		[]lessonResponse,
		0,
		len(lessons),
	)

	for index := range lessons {

		items = append(
			items,
			newLessonResponse(
				&lessons[index],
			),
		)
	}

	return lessonListResponse{
		Items: items,
	}
}

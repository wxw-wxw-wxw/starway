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

// LessonProgressService 定义进度处理器所需要的业务能力。
type LessonProgressService interface {
	UpdateProgress(
		ctx context.Context,
		userID string,
		lessonID string,
		input service.UpdateLessonProgressInput,
	) (*model.LessonProgress, error)

	GetProgress(
		ctx context.Context,
		userID string,
		lessonID string,
	) (*model.LessonProgress, error)
}

// LessonProgressHandler 负责课时进度相关的 HTTP 请求与响应。
type LessonProgressHandler struct {
	progressService LessonProgressService
	logger          *zap.Logger
}

// NewLessonProgressHandler 创建课时进度 HTTP 处理器。
func NewLessonProgressHandler(
	progressService LessonProgressService,
	logger *zap.Logger,
) *LessonProgressHandler {

	return &LessonProgressHandler{
		progressService: progressService,
		logger:          logger,
	}
}

// updateLessonProgressRequest 表示更新课时进度的请求体。
type updateLessonProgressRequest struct {
	ProgressSeconds *int `json:"progress_seconds"`

	Completed bool `json:"completed"`
}

// lessonProgressResponse 表示返回给客户端的课时进度。
type lessonProgressResponse struct {
	ID string `json:"id"`

	LessonID string `json:"lesson_id"`

	StudentID string `json:"student_id"`

	ProgressSeconds int `json:"progress_seconds"`

	Completed bool `json:"completed"`

	CompletedAt *time.Time `json:"completed_at"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// Update 创建或更新当前学生的课时进度。
func (h *LessonProgressHandler) Update(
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

	lessonID := c.Param(
		"lesson_id",
	)

	var request updateLessonProgressRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil ||
		request.ProgressSeconds == nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效或缺少 progress_seconds",
			},
		)

		return
	}

	progress, err := h.progressService.UpdateProgress(
		c.Request.Context(),
		userID,
		lessonID,
		service.UpdateLessonProgressInput{
			ProgressSeconds: *request.ProgressSeconds,
			Completed:       request.Completed,
		},
	)

	if err != nil {

		h.writeProgressError(
			c,
			userID,
			lessonID,
			"update lesson progress failed",
			err,
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newLessonProgressResponse(
			progress,
		),
	)
}

// Get 返回当前学生在指定课时中的学习进度。
func (h *LessonProgressHandler) Get(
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

	lessonID := c.Param(
		"lesson_id",
	)

	progress, err := h.progressService.GetProgress(
		c.Request.Context(),
		userID,
		lessonID,
	)

	if err != nil {

		h.writeProgressError(
			c,
			userID,
			lessonID,
			"get lesson progress failed",
			err,
		)

		return
	}

	c.JSON(
		http.StatusOK,
		newLessonProgressResponse(
			progress,
		),
	)
}

// writeProgressError 将进度业务错误转换为 HTTP 响应。
func (h *LessonProgressHandler) writeProgressError(
	c *gin.Context,
	userID string,
	lessonID string,
	logMessage string,
	err error,
) {

	switch {

	case errors.Is(
		err,
		service.ErrInvalidLessonID,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_lesson_id",
				Message: "课时 ID 格式无效",
			},
		)

	case errors.Is(
		err,
		service.ErrInvalidProgressSeconds,
	):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_progress_seconds",
				Message: "学习进度秒数不能小于 0",
			},
		)

	case errors.Is(
		err,
		service.ErrLessonProgressForbidden,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "lesson_progress_forbidden",
				Message: "当前用户身份不能操作学习进度",
			},
		)

	case errors.Is(
		err,
		service.ErrLessonProgressUnavailable,
	):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "lesson_progress_unavailable",
				Message: "当前课时暂不允许该学生学习",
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
		repository.ErrLessonNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "lesson_not_found",
				Message: "课时不存在",
			},
		)

	case errors.Is(
		err,
		repository.ErrLessonProgressNotFound,
	):

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "lesson_progress_not_found",
				Message: "尚未产生该课时的学习进度",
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

	default:

		h.logger.Error(
			logMessage,
			zap.String(
				"user_id",
				userID,
			),
			zap.String(
				"lesson_id",
				lessonID,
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

// newLessonProgressResponse 将内部进度模型转换为 API 响应。
func newLessonProgressResponse(
	progress *model.LessonProgress,
) lessonProgressResponse {

	return lessonProgressResponse{
		ID:              progress.ID,
		LessonID:        progress.LessonID,
		StudentID:       progress.StudentID,
		ProgressSeconds: progress.ProgressSeconds,
		Completed:       progress.CompletedAt != nil,
		CompletedAt:     progress.CompletedAt,
		CreatedAt:       progress.CreatedAt,
		UpdatedAt:       progress.UpdatedAt,
	}
}

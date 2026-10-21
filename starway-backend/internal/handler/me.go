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
)

// UserService 定义 UserHandler 所需要的用户业务能力。
type UserService interface {
	GetProfile(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// UserHandler 负责用户资料相关的 HTTP 请求与响应。
type UserHandler struct {
	userService UserService
	logger      *zap.Logger
}

// NewUserHandler 创建用户 HTTP 处理器。
func NewUserHandler(
	userService UserService,
	logger *zap.Logger,
) *UserHandler {

	return &UserHandler{
		userService: userService,
		logger:      logger,
	}
}

// userProfileResponse 表示当前用户的个人资料。
type userProfileResponse struct {
	ID string `json:"id"`

	Username string `json:"username"`

	Role string `json:"role"`

	Status string `json:"status"`

	CreatedAt time.Time `json:"created_at"`
}

// Me 返回当前认证用户的真实个人资料。
func (h *UserHandler) Me(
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

	user, err := h.userService.GetProfile(
		c.Request.Context(),
		userID,
	)

	if errors.Is(
		err,
		repository.ErrUserNotFound,
	) {

		c.JSON(
			http.StatusNotFound,
			errorResponse{
				Code:    "user_not_found",
				Message: "用户不存在",
			},
		)

		return
	}

	if err != nil {

		h.logger.Error(
			"get current user failed",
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
		userProfileResponse{
			ID:        user.ID,
			Username:  user.Username,
			Role:      user.Role,
			Status:    user.Status,
			CreatedAt: user.CreatedAt,
		},
	)
}

package handler

import (
	"context"  // 传递 Pin HTTP 请求的取消信号和超时。
	"errors"   // 将业务与仓储错误映射为稳定响应。
	"net/http" // 返回 Pin 接口使用的 HTTP 状态码。
	"time"     // 序列化 Pin 的创建和更新时间。

	"github.com/gin-gonic/gin" // 读取请求并生成 JSON 响应。
	"go.uber.org/zap"          // 记录未分类的 Pin 服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造 Pin 响应 DTO。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 映射 Pin 仓储错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用 Pin 业务服务。
)

// ConversationPinService 定义 Pin HTTP 处理器需要的业务能力。
type ConversationPinService interface {
	GetPin(
		ctx context.Context,
		userID string,
		conversationID string,
	) (*model.ConversationPin, error)

	SetPin(
		ctx context.Context,
		userID string,
		conversationID string,
		input service.SetConversationPinInput,
	) (*model.ConversationPin, error)

	RemovePin(
		ctx context.Context,
		userID string,
		conversationID string,
		expectedVersion int,
	) error
}

// ConversationPinHandler 负责会话 Pin 的 HTTP 请求与响应。
type ConversationPinHandler struct {
	service ConversationPinService

	logger *zap.Logger
}

// NewConversationPinHandler 创建会话 Pin HTTP 处理器。
func NewConversationPinHandler(
	pinService ConversationPinService,
	logger *zap.Logger,
) *ConversationPinHandler {
	return &ConversationPinHandler{
		service: pinService,
		logger:  logger,
	}
}

type setConversationPinRequest struct {
	MessageID string `json:"message_id"`

	MessageVersion *int `json:"message_version"`

	ExpectedVersion *int `json:"expected_version"`
}

type removeConversationPinRequest struct {
	ExpectedVersion *int `json:"expected_version"`
}

type conversationPinResponse struct {
	ID string `json:"id"`

	ConversationID string `json:"conversation_id"`

	MessageID string `json:"message_id"`

	MessageVersion int `json:"message_version"`

	Version int `json:"version"`

	DriftCount int `json:"drift_count"`

	LastDriftNoticeAt *time.Time `json:"last_drift_notice_at"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// Get 返回当前用户指定会话的 Pin 元数据。
func (h *ConversationPinHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	conversationID := c.Param("conversation_id")
	pin, err := h.service.GetPin(
		c.Request.Context(),
		userID,
		conversationID,
	)
	if err != nil {
		h.writePinError(c, userID, conversationID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newConversationPinResponse(pin),
	)
}

// Set 创建或原子替换当前会话的 Pin。
func (h *ConversationPinHandler) Set(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request setConversationPinRequest
	if err := c.ShouldBindJSON(&request); err != nil ||
		request.MessageVersion == nil ||
		request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "设置 Pin 请求格式无效或缺少版本信息",
			},
		)
		return
	}

	conversationID := c.Param("conversation_id")
	pin, err := h.service.SetPin(
		c.Request.Context(),
		userID,
		conversationID,
		service.SetConversationPinInput{
			MessageID:       request.MessageID,
			MessageVersion:  *request.MessageVersion,
			ExpectedVersion: *request.ExpectedVersion,
		},
	)
	if err != nil {
		h.writePinError(c, userID, conversationID, err)
		return
	}

	status := http.StatusOK
	if *request.ExpectedVersion == 0 {
		status = http.StatusCreated
	}
	c.JSON(
		status,
		newConversationPinResponse(pin),
	)
}

// Remove 按当前版本解除 Pin。
func (h *ConversationPinHandler) Remove(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request removeConversationPinRequest
	if err := c.ShouldBindJSON(&request); err != nil ||
		request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "解除 Pin 请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	conversationID := c.Param("conversation_id")
	if err := h.service.RemovePin(
		c.Request.Context(),
		userID,
		conversationID,
		*request.ExpectedVersion,
	); err != nil {
		h.writePinError(c, userID, conversationID, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func (h *ConversationPinHandler) writeMissingContext(c *gin.Context) {
	if h.logger != nil {
		h.logger.Error("user ID missing from request context")
	}
	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

func (h *ConversationPinHandler) writePinError(
	c *gin.Context,
	userID string,
	conversationID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"
	switch {
	case errors.Is(err, service.ErrInvalidConversationPinID):
		status, code, message = http.StatusBadRequest, "invalid_conversation_id", "会话编号格式无效"
	case errors.Is(err, service.ErrInvalidConversationPinMessageID):
		status, code, message = http.StatusBadRequest, "invalid_message_id", "消息编号格式无效"
	case errors.Is(err, service.ErrInvalidConversationPinMessageVersion):
		status, code, message = http.StatusBadRequest, "invalid_message_version", "消息版本必须是有效的正整数"
	case errors.Is(err, service.ErrInvalidConversationPinVersion):
		status, code, message = http.StatusBadRequest, "invalid_conversation_pin_version", "Pin 版本无效"
	case errors.Is(err, repository.ErrConversationPinMessageInvalid):
		status, code, message = http.StatusBadRequest, "message_not_pin_eligible", "只能固定当前会话中已完成的 AI 回答"
	case errors.Is(err, service.ErrAIConversationForbidden):
		status, code, message = http.StatusForbidden, "ai_conversation_forbidden", "当前用户角色不能使用 AI 学习功能"
	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"
	case errors.Is(err, repository.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "user_not_found", "用户不存在"
	case errors.Is(err, repository.ErrConversationPinNotFound):
		status, code, message = http.StatusNotFound, "conversation_pin_not_found", "会话 Pin 不存在"
	case errors.Is(err, repository.ErrConversationNotFound):
		status, code, message = http.StatusNotFound, "conversation_not_found", "会话不存在"
	case errors.Is(err, repository.ErrConversationPinVersionConflict):
		status, code, message = http.StatusConflict, "conversation_pin_version_conflict", "Pin 已被修改，请刷新后重试"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"conversation pin request failed",
			zap.String("user_id", userID),
			zap.String("resource_id", conversationID),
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

func newConversationPinResponse(
	pin *model.ConversationPin,
) conversationPinResponse {
	return conversationPinResponse{
		ID:                pin.ID,
		ConversationID:    pin.ConversationID,
		MessageID:         pin.MessageID,
		MessageVersion:    pin.MessageVersion,
		Version:           pin.Version,
		DriftCount:        pin.DriftCount,
		LastDriftNoticeAt: pin.LastDriftNoticeAt,
		CreatedAt:         pin.CreatedAt,
		UpdatedAt:         pin.UpdatedAt,
	}
}

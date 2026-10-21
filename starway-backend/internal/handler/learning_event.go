package handler

import (
	"context"  // 传递学习事件 HTTP 请求的取消信号和超时。
	"errors"   // 将服务与仓储错误映射为稳定响应。
	"net/http" // 返回学习事件接口使用的 HTTP 状态码。
	"strconv"  // 解析列表分页查询参数。
	"time"     // 序列化学习事件的持久化时间字段。

	"github.com/gin-gonic/gin" // 读取学习事件路由参数并生成 JSON 响应。
	"go.uber.org/zap"          // 记录未分类的学习事件服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造不暴露向量数据的学习事件 DTO。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 映射仓储错误并返回分页结构。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用学习事件业务规则。
)

// LearningEventService 定义学习事件 HTTP 处理器需要的业务能力。
type LearningEventService interface {
	ListLearningEvents(
		ctx context.Context,
		userID string,
		input service.ListLearningEventsInput,
	) (*repository.LearningEventListPage, error)

	ResolveLearningEvent(
		ctx context.Context,
		userID string,
		eventID string,
		expectedVersion int,
	) (*model.LearningEvent, error)

	RestoreLearningEvent(
		ctx context.Context,
		userID string,
		eventID string,
		expectedVersion int,
	) (*model.LearningEvent, error)

	DisputeLearningEvent(
		ctx context.Context,
		userID string,
		eventID string,
		expectedVersion int,
	) (*model.LearningEvent, error)

	DeleteLearningEvent(
		ctx context.Context,
		userID string,
		eventID string,
	) error
}

// LearningEventHandler 负责当前用户学习事件的查询和生命周期操作。
type LearningEventHandler struct {
	service LearningEventService

	logger *zap.Logger
}

// NewLearningEventHandler 创建学习事件 HTTP 处理器。
func NewLearningEventHandler(
	learningEventService LearningEventService,
	logger *zap.Logger,
) *LearningEventHandler {
	return &LearningEventHandler{
		service: learningEventService,
		logger:  logger,
	}
}

type learningEventStatusRequest struct {
	ExpectedVersion *int `json:"expected_version"`
}

type learningEventResponse struct {
	ID string `json:"id"`

	Subject *string `json:"subject,omitempty"`

	EducationStage *string `json:"education_stage,omitempty"`

	KnowledgePointKey string `json:"knowledge_point_key"`

	KnowledgePointLabel string `json:"knowledge_point_label"`

	KnowledgePointID *string `json:"knowledge_point_id,omitempty"`

	EventType string `json:"event_type"`

	EvidenceDirection string `json:"evidence_direction"`

	EvidenceStrength string `json:"evidence_strength"`

	Confidence float64 `json:"confidence"`

	Summary string `json:"summary"`

	SourceType string `json:"source_type"`

	SourceID string `json:"source_id"`

	ConversationID *string `json:"conversation_id,omitempty"`

	SourceAgentRunID *string `json:"source_agent_run_id,omitempty"`

	Status string `json:"status"`

	OccurredAt time.Time `json:"occurred_at"`

	ResolvedAt *time.Time `json:"resolved_at,omitempty"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type learningEventListResponse struct {
	Items []learningEventResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

// List 查询当前认证用户的学习事件及分页元数据。
func (h *LearningEventHandler) List(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	limit, err := learningEventQueryInteger(c, "limit")
	if err != nil {
		h.writeLearningEventError(c, userID, "", err)
		return
	}
	offset, err := learningEventQueryInteger(c, "offset")
	if err != nil {
		h.writeLearningEventError(c, userID, "", err)
		return
	}

	page, err := h.service.ListLearningEvents(
		c.Request.Context(),
		userID,
		service.ListLearningEventsInput{
			Subject:           learningEventQueryText(c, "subject"),
			EducationStage:    learningEventQueryText(c, "education_stage"),
			KnowledgePointKey: learningEventQueryText(c, "knowledge_point_key"),
			Status:            learningEventQueryText(c, "status"),
			Limit:             limit,
			Offset:            offset,
		},
	)
	if err != nil {
		h.writeLearningEventError(c, userID, "", err)
		return
	}
	c.JSON(http.StatusOK, newLearningEventListResponse(page))
}

// Resolve 将事件标记为用户已掌握，并返回更新后的原事件。
func (h *LearningEventHandler) Resolve(c *gin.Context) {
	h.changeLearningEventStatus(c, h.service.ResolveLearningEvent)
}

// Restore 撤销用户斩掉状态并恢复原事件。
func (h *LearningEventHandler) Restore(c *gin.Context) {
	h.changeLearningEventStatus(c, h.service.RestoreLearningEvent)
}

// Dispute 将用户认为不准确的 AI 派生事件标记为争议。
func (h *LearningEventHandler) Dispute(c *gin.Context) {
	h.changeLearningEventStatus(c, h.service.DisputeLearningEvent)
}

// Delete 删除当前用户拥有且来源为主线或旁路 AI 的事件。
func (h *LearningEventHandler) Delete(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	eventID := c.Param("event_id")
	if err := h.service.DeleteLearningEvent(
		c.Request.Context(),
		userID,
		eventID,
	); err != nil {
		h.writeLearningEventError(c, userID, eventID, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type learningEventStatusOperation func(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error)

func (h *LearningEventHandler) changeLearningEventStatus(
	c *gin.Context,
	operation learningEventStatusOperation,
) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	var request learningEventStatusRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "学习事件状态请求格式无效或缺少 expected_version",
			},
		)
		return
	}
	eventID := c.Param("event_id")
	event, err := operation(
		c.Request.Context(),
		userID,
		eventID,
		*request.ExpectedVersion,
	)
	if err != nil {
		h.writeLearningEventError(c, userID, eventID, err)
		return
	}
	c.JSON(http.StatusOK, newLearningEventResponse(event))
}

func learningEventQueryInteger(c *gin.Context, name string) (int, error) {
	value := c.Query(name)
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, service.ErrInvalidLearningEventPagination
	}
	return parsed, nil
}

func learningEventQueryText(c *gin.Context, name string) *string {
	if _, exists := c.GetQuery(name); !exists {
		return nil
	}
	value := c.Query(name)
	return &value
}

func (h *LearningEventHandler) writeMissingContext(c *gin.Context) {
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

func (h *LearningEventHandler) writeLearningEventError(
	c *gin.Context,
	userID string,
	eventID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"
	switch {
	case errors.Is(err, service.ErrInvalidLearningEventID):
		status, code, message = http.StatusBadRequest, "invalid_learning_event_id", "学习事件编号格式无效"
	case errors.Is(err, service.ErrInvalidLearningEventVersion):
		status, code, message = http.StatusBadRequest, "invalid_learning_event_version", "学习事件版本必须为正整数"
	case errors.Is(err, service.ErrInvalidLearningEventFilter),
		errors.Is(err, repository.ErrLearningEventInvalidFilter):
		status, code, message = http.StatusBadRequest, "invalid_learning_event_filter", "学习事件筛选条件无效"
	case errors.Is(err, service.ErrInvalidLearningEventPagination),
		errors.Is(err, repository.ErrLearningEventInvalidPagination):
		status, code, message = http.StatusBadRequest, "invalid_pagination", "分页参数超出允许范围"
	case errors.Is(err, service.ErrAIConversationForbidden):
		status, code, message = http.StatusForbidden, "ai_conversation_forbidden", "当前用户角色不能使用 AI 学习功能"
	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"
	case errors.Is(err, repository.ErrLearningEventNotFound),
		errors.Is(err, repository.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "learning_event_not_found", "学习事件不存在"
	case errors.Is(err, service.ErrLearningEventInvalidTransition):
		status, code, message = http.StatusConflict, "learning_event_invalid_transition", "当前学习事件状态不允许此操作"
	case errors.Is(err, repository.ErrLearningEventVersionConflict):
		status, code, message = http.StatusConflict, "learning_event_version_conflict", "学习事件已被修改，请刷新后重试"
	case errors.Is(err, repository.ErrLearningEventNotDeletable):
		status, code, message = http.StatusConflict, "learning_event_not_deletable", "该学习事件来自正式业务记录，不能删除"
	case errors.Is(err, repository.ErrLearningEventInvalidStatus):
		status, code, message = http.StatusConflict, "learning_event_invalid_status", "学习事件状态不允许此操作"
	case errors.Is(err, repository.ErrLearningEventInvalidSource),
		errors.Is(err, repository.ErrAgentRunNotFound),
		errors.Is(err, repository.ErrConversationNotFound):
		status, code, message = http.StatusConflict, "learning_event_source_unavailable", "学习事件来源已不可用，请刷新后重试"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"learning event request failed",
			zap.String("user_id", userID),
			zap.String("event_id", eventID),
			zap.Error(err),
		)
	}
	c.JSON(status, errorResponse{Code: code, Message: message})
}

func newLearningEventListResponse(
	page *repository.LearningEventListPage,
) learningEventListResponse {
	items := make([]learningEventResponse, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, newLearningEventResponse(&page.Items[i]))
	}
	return learningEventListResponse{
		Items:   items,
		Limit:   page.Limit,
		Offset:  page.Offset,
		Total:   page.Total,
		HasMore: page.HasMore,
	}
}

func newLearningEventResponse(
	event *model.LearningEvent,
) learningEventResponse {
	return learningEventResponse{
		ID:                  event.ID,
		Subject:             event.Subject,
		EducationStage:      event.EducationStage,
		KnowledgePointKey:   event.KnowledgePointKey,
		KnowledgePointLabel: event.KnowledgePointLabel,
		KnowledgePointID:    event.KnowledgePointID,
		EventType:           event.EventType,
		EvidenceDirection:   event.EvidenceDirection,
		EvidenceStrength:    event.EvidenceStrength,
		Confidence:          event.Confidence,
		Summary:             event.Summary,
		SourceType:          event.SourceType,
		SourceID:            event.SourceID,
		ConversationID:      event.ConversationID,
		SourceAgentRunID:    event.SourceAgentRunID,
		Status:              event.Status,
		OccurredAt:          event.OccurredAt,
		ResolvedAt:          event.ResolvedAt,
		Version:             event.Version,
		CreatedAt:           event.CreatedAt,
		UpdatedAt:           event.UpdatedAt,
	}
}

package handler

import (
	"context"  // 传递旁路 HTTP 请求的取消信号。
	"errors"   // 把旁路业务错误映射为稳定的 HTTP 错误码。
	"net/http" // 返回旁路资源使用的 HTTP 状态码。
	"time"     // 序列化线程、轮次和运行的时间字段。

	"github.com/gin-gonic/gin" // 读取路径、查询和 JSON 请求参数。
	"go.uber.org/zap"          // 记录未分类的旁路服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造旁路线程和轮次响应。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用旁路分页结果和运行摘要。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用旁路业务校验和原子操作。
)

// SideInteractionService 定义旁路 HTTP 处理器需要的业务能力。
type SideInteractionService interface {
	CreateThread(
		ctx context.Context,
		userID string,
		input service.CreateSideThreadInput,
	) (*model.SideThread, bool, error)

	GetThread(
		ctx context.Context,
		userID string,
		threadID string,
	) (*model.SideThread, error)

	CreateReviewThread(
		ctx context.Context,
		userID string,
		input service.CreateReviewSideThreadInput,
	) (*model.SideThread, bool, error)

	ListThreads(
		ctx context.Context,
		userID string,
		conversationID string,
		limit int,
		offset int,
	) (*service.SideThreadPage, error)

	DeleteThread(
		ctx context.Context,
		userID string,
		threadID string,
		expectedVersion int,
	) (*model.SideThread, error)

	CreateInteraction(
		ctx context.Context,
		userID string,
		threadID string,
		input service.CreateSideInteractionInput,
	) (*repository.CreatedSideInteraction, error)

	GetInteraction(
		ctx context.Context,
		userID string,
		interactionID string,
	) (*repository.SideInteractionRun, error)

	ListInteractions(
		ctx context.Context,
		userID string,
		threadID string,
		limit int,
		offset int,
	) (*service.SideInteractionPage, error)

	RetryInteraction(
		ctx context.Context,
		userID string,
		parentRequestID string,
		input service.RetrySideInteractionInput,
	) (*repository.SideInteractionRun, error)
}

// SideInteractionHandler 负责旁路线程和轮次 HTTP 请求与响应。
type SideInteractionHandler struct {
	service SideInteractionService

	logger *zap.Logger
}

// NewSideInteractionHandler 创建旁路 HTTP 处理器。
func NewSideInteractionHandler(
	sideService SideInteractionService,
	logger *zap.Logger,
) *SideInteractionHandler {
	return &SideInteractionHandler{
		service: sideService,
		logger:  logger,
	}
}

type createSideThreadRequest struct {
	AnchorMessageID string `json:"anchor_message_id"`
}

type deleteSideThreadRequest struct {
	ExpectedVersion *int `json:"expected_version"`
}

type createSideInteractionRequest struct {
	RequestID string `json:"request_id"`

	Content string `json:"content"`

	MemorySearchMode string `json:"memory_search_mode"`
}

type sideThreadResponse struct {
	ID string `json:"id"`

	ConversationID string `json:"conversation_id"`

	AnchorMessageID string `json:"anchor_message_id"`

	NextTurnNumber int64 `json:"next_turn_number"`

	SummaryContent *string `json:"summary_content,omitempty"`

	SummaryThroughTurnNumber int64 `json:"summary_through_turn_number"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`

	ClosedAt *time.Time `json:"closed_at,omitempty"`

	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

type sideThreadListResponse struct {
	Items []sideThreadResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

type sideInteractionResponse struct {
	ID string `json:"id"`

	SideThreadID string `json:"side_thread_id"`

	TurnNumber int64 `json:"turn_number"`

	QuestionContent string `json:"question_content"`

	AnswerContent string `json:"answer_content"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`

	LatestRun *agentRunResponse `json:"latest_run,omitempty"`
}

type sideInteractionListResponse struct {
	Items []sideInteractionResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

type createdSideInteractionResponse struct {
	Thread sideThreadResponse `json:"thread"`

	Interaction sideInteractionResponse `json:"interaction"`

	Run agentRunResponse `json:"run"`
}

// CreateThread 创建或取得一条锚定主回答的旁路线程。
func (h *SideInteractionHandler) CreateThread(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request createSideThreadRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "旁路线程请求格式无效",
			},
		)
		return
	}

	thread, created, err := h.service.CreateThread(
		c.Request.Context(),
		userID,
		service.CreateSideThreadInput{
			ConversationID:  c.Param("conversation_id"),
			AnchorMessageID: request.AnchorMessageID,
		},
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("conversation_id"), err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, newSideThreadResponse(thread))
}

// CreateReviewThread 创建锚定已结束复习题目的旁路线程。
//
// 复习题目没有可以让客户端挑选的锚点消息：请求只带复习会话与题目编号，锚点
// 由服务端按题目解析出的公开反馈决定，客户端伪造不出追问对象。
func (h *SideInteractionHandler) CreateReviewThread(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	thread, created, err := h.service.CreateReviewThread(
		c.Request.Context(),
		userID,
		service.CreateReviewSideThreadInput{
			SessionID: c.Param("session_id"),
			ItemID:    c.Param("item_id"),
		},
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("session_id"), err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, newSideThreadResponse(thread))
}

// ListThreads 分页返回当前会话的旁路线程。
func (h *SideInteractionHandler) ListThreads(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, errorResponse{Code: "invalid_pagination", Message: "分页参数必须是整数"})
		return
	}
	page, err := h.service.ListThreads(
		c.Request.Context(),
		userID,
		c.Param("conversation_id"),
		limit,
		offset,
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("conversation_id"), err)
		return
	}
	items := make([]sideThreadResponse, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, newSideThreadResponse(&page.Items[i]))
	}
	c.JSON(
		http.StatusOK,
		sideThreadListResponse{
			Items:   items,
			Limit:   page.Limit,
			Offset:  page.Offset,
			Total:   page.Total,
			HasMore: page.HasMore,
		},
	)
}

// GetThread 返回当前用户可见的旁路线程详情。
func (h *SideInteractionHandler) GetThread(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	thread, err := h.service.GetThread(
		c.Request.Context(),
		userID,
		c.Param("side_thread_id"),
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("side_thread_id"), err)
		return
	}
	c.JSON(http.StatusOK, newSideThreadResponse(thread))
}

// DeleteThread 按版本号软删除当前用户的旁路线程。
func (h *SideInteractionHandler) DeleteThread(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	var request deleteSideThreadRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "删除旁路线程请求格式无效或缺少 expected_version",
			},
		)
		return
	}
	thread, err := h.service.DeleteThread(
		c.Request.Context(),
		userID,
		c.Param("side_thread_id"),
		*request.ExpectedVersion,
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("side_thread_id"), err)
		return
	}
	c.JSON(http.StatusOK, newSideThreadResponse(thread))
}

// CreateInteraction 创建一轮旁路问题并返回待执行运行摘要。
func (h *SideInteractionHandler) CreateInteraction(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	var request createSideInteractionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "旁路问题请求格式无效",
			},
		)
		return
	}
	created, err := h.service.CreateInteraction(
		c.Request.Context(),
		userID,
		c.Param("side_thread_id"),
		service.CreateSideInteractionInput{
			RequestID:        request.RequestID,
			Content:          request.Content,
			MemorySearchMode: request.MemorySearchMode,
		},
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("side_thread_id"), err)
		return
	}
	c.JSON(
		http.StatusAccepted,
		createdSideInteractionResponse{
			Thread: newSideThreadResponse(
				&created.Thread,
			),
			Interaction: newSideInteractionResponse(
				&repository.SideInteractionRun{
					Interaction: created.Interaction,
					LatestRun:   &created.Run,
				},
			),
			Run: newAgentRunResponse(
				&created.Run,
			),
		},
	)
}

// ListInteractions 分页返回旁路线程历史。
func (h *SideInteractionHandler) ListInteractions(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "分页参数必须是整数",
			},
		)
		return
	}
	page, err := h.service.ListInteractions(
		c.Request.Context(),
		userID,
		c.Param("side_thread_id"),
		limit,
		offset,
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("side_thread_id"), err)
		return
	}
	items := make([]sideInteractionResponse, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, newSideInteractionResponse(&page.Items[i]))
	}
	c.JSON(
		http.StatusOK,
		sideInteractionListResponse{
			Items:   items,
			Limit:   page.Limit,
			Offset:  page.Offset,
			Total:   page.Total,
			HasMore: page.HasMore,
		},
	)
}

// GetInteraction 返回一轮旁路问题及其最新运行摘要。
func (h *SideInteractionHandler) GetInteraction(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	interaction, err := h.service.GetInteraction(
		c.Request.Context(),
		userID,
		c.Param("interaction_id"),
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("interaction_id"), err)
		return
	}
	c.JSON(http.StatusOK, newSideInteractionResponse(interaction))
}

// RetryInteraction 为失败或取消的旁路运行创建新的待执行运行。
func (h *SideInteractionHandler) RetryInteraction(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}
	var request createSideInteractionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "旁路重试请求格式无效",
			},
		)
		return
	}
	result, err := h.service.RetryInteraction(
		c.Request.Context(),
		userID,
		c.Param("request_id"),
		service.RetrySideInteractionInput{
			RequestID:        request.RequestID,
			MemorySearchMode: request.MemorySearchMode,
		},
	)
	if err != nil {
		h.writeSideError(c, userID, c.Param("request_id"), err)
		return
	}
	c.JSON(http.StatusAccepted, newSideInteractionResponse(result))
}

func (h *SideInteractionHandler) writeMissingContext(c *gin.Context) {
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

func (h *SideInteractionHandler) writeSideError(
	c *gin.Context,
	userID string,
	resourceID string,
	err error,
) {
	// 准入失败先分流：额度耗尽与依赖不可用各有专属响应，既不能落进内部
	// 错误，也不能被下面的业务错误映射覆盖。
	if isAdmissionError(err) {
		writeAdmissionError(c, err)

		return
	}

	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"
	switch {
	case errors.Is(err, service.ErrInvalidMemorySearchMode):
		status, code, message = http.StatusBadRequest, "invalid_memory_search_mode", "记忆检索模式必须是 off、auto 或 force"
	case errors.Is(err, service.ErrInvalidSideConversationID):
		status, code, message = http.StatusBadRequest, "invalid_conversation_id", "会话编号格式无效"
	case errors.Is(err, service.ErrInvalidSideThreadID):
		status, code, message = http.StatusBadRequest, "invalid_side_thread_id", "旁路线程编号格式无效"
	case errors.Is(err, service.ErrInvalidSideAnchorMessageID):
		status, code, message = http.StatusBadRequest, "invalid_anchor_message_id", "锚点消息编号格式无效"
	case errors.Is(err, service.ErrInvalidSideInteractionID):
		status, code, message = http.StatusBadRequest, "invalid_side_interaction_id", "旁路轮次编号格式无效"
	case errors.Is(err, service.ErrInvalidSideRequestID):
		status, code, message = http.StatusBadRequest, "invalid_agent_request_id", "请求编号格式无效"
	case errors.Is(
		err,
		service.ErrInvalidSideQuestion,
	), errors.Is(
		err,
		service.ErrInvalidSideInteractionContent,
	):
		status, code, message = http.StatusBadRequest, "invalid_side_question", "旁路问题不能为空或超过长度限制"
	case errors.Is(err, service.ErrInvalidSidePagination):
		status, code, message = http.StatusBadRequest, "invalid_pagination", "分页参数超出允许范围"
	case errors.Is(err, service.ErrInvalidSideThreadVersion):
		status, code, message = http.StatusBadRequest, "invalid_side_thread_version", "旁路线程版本必须是有效的正整数"
	case errors.Is(err, service.ErrInvalidReviewSessionID):
		status, code, message = http.StatusBadRequest, "invalid_review_session_id", "复习会话编号格式无效"
	case errors.Is(err, service.ErrInvalidReviewItemID):
		status, code, message = http.StatusBadRequest, "invalid_review_item_id", "复习题目编号格式无效"
	case errors.Is(err, repository.ErrSideReviewNotSettled):
		status, code, message = http.StatusConflict, "side_review_not_settled", "该题还没有完成评价或反馈还没有写回，暂不能追问"
	case errors.Is(err, service.ErrSideInteractionForbidden):
		status, code, message = http.StatusForbidden, "side_interaction_forbidden", "当前用户角色不能使用旁路问答"
	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"
	case errors.Is(err, repository.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "user_not_found", "用户不存在"
	case errors.Is(
		err,
		repository.ErrConversationNotFound,
	), errors.Is(
		err,
		repository.ErrSideThreadNotFound,
	), errors.Is(
		err,
		repository.ErrSideAnchorNotFound,
	), errors.Is(
		err,
		repository.ErrSideInteractionNotFound,
	), errors.Is(
		err,
		repository.ErrAgentRunNotFound,
	):
		status, code, message = http.StatusNotFound, "side_resource_not_found", "旁路资源不存在"
	case errors.Is(err, repository.ErrAgentRunRequestConflict):
		status, code, message = http.StatusConflict, "agent_request_conflict", "请求编号已经被其他请求使用"
	case errors.Is(
		err,
		repository.ErrAgentRunActiveConflict,
	), errors.Is(
		err,
		repository.ErrSideThreadActiveRunConflict,
	):
		status, code, message = http.StatusConflict, "side_active_run_conflict", "同一会话已有进行中的旁路运行"
	case errors.Is(err, repository.ErrSideThreadClosed):
		status, code, message = http.StatusConflict, "side_thread_closed", "旁路线程已经关闭"
	case errors.Is(err, repository.ErrSideThreadConflict):
		status, code, message = http.StatusConflict, "side_thread_conflict", "旁路线程已经发生变化，请刷新后重试"
	case errors.Is(err, repository.ErrSideInteractionStateConflict):
		status, code, message = http.StatusConflict, "side_interaction_state_conflict", "旁路运行状态已经发生变化"
	case errors.Is(err, repository.ErrSideRetryNotAllowed):
		status, code, message = http.StatusConflict, "side_retry_not_allowed", "该旁路运行当前不可重试"
	case errors.Is(err, repository.ErrSideRetryConflict):
		status, code, message = http.StatusConflict, "side_retry_conflict", "该旁路运行已经创建过重试"
	}
	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"side interaction request failed",
			zap.String("user_id", userID),
			zap.String("resource_id", resourceID),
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

func newSideThreadResponse(thread *model.SideThread) sideThreadResponse {
	return sideThreadResponse{
		ID:                       thread.ID,
		ConversationID:           thread.ConversationID,
		AnchorMessageID:          thread.AnchorMessageID,
		NextTurnNumber:           thread.NextTurnNumber,
		SummaryContent:           thread.SummaryContent,
		SummaryThroughTurnNumber: thread.SummaryThroughTurnNumber,
		Version:                  thread.Version,
		CreatedAt:                thread.CreatedAt,
		UpdatedAt:                thread.UpdatedAt,
		ClosedAt:                 thread.ClosedAt,
		DeletedAt:                thread.DeletedAt,
	}
}

func newSideInteractionResponse(result *repository.SideInteractionRun) sideInteractionResponse {
	response := sideInteractionResponse{
		ID:              result.Interaction.ID,
		SideThreadID:    result.Interaction.SideThreadID,
		TurnNumber:      result.Interaction.TurnNumber,
		QuestionContent: result.Interaction.QuestionContent,
		AnswerContent:   result.Interaction.AnswerContent,
		Version:         result.Interaction.Version,
		CreatedAt:       result.Interaction.CreatedAt,
		UpdatedAt:       result.Interaction.UpdatedAt,
	}
	if result.LatestRun != nil {
		run := newAgentRunResponse(result.LatestRun)
		response.LatestRun = &run
	}
	return response
}

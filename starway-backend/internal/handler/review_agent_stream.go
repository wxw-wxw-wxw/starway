package handler

import (
	"context"       // 传递 HTTP 请求取消信号并读取运行模式。
	"encoding/json" // 编码复习 SSE（服务器发送事件）数据载荷。
	"errors"        // 区分客户端断开和业务错误。
	"net/http"      // 设置流式响应头和普通错误状态码。
	"strings"       // 组装标准 SSE 帧。
	"time"          // 格式化下次复习时间。

	"github.com/gin-gonic/gin" // 读取认证上下文并写入 HTTP 响应。
	"go.uber.org/zap"          // 记录流建立后的内部错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 识别复习运行模式。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别复习会话资源错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用复习流式编排服务。
)

// ReviewAgentRunModeReader 按幂等编号读取运行模式。
//
// 统一入口在写出任何响应之前必须先知道这次运行属于哪种编排：只有复习模式
// 走复习服务和白名单载荷，其余模式原样交给既有处理器。
type ReviewAgentRunModeReader interface {
	GetMode(
		ctx context.Context,
		userID string,
		requestID string,
	) (string, error)
}

// AgentRunSSEHandler 定义既有 main/side SSE 处理器在统一入口里的能力。
type AgentRunSSEHandler interface {
	Stream(c *gin.Context)
}

// ReviewAgentStreamService 定义复习流式编排的业务能力。
type ReviewAgentStreamService interface {
	Stream(
		ctx context.Context,
		userID string,
		requestID string,
		emit func(service.ReviewAgentStreamEvent) error,
	) error
}

// ReviewAgentStreamHandler 在同一个 AgentRun 流式入口上按运行模式分流。
//
// 对外只有一个流式地址（POST /api/v1/agent-runs/:request_id/stream），模式
// 决定由谁编排：主线和旁路由既有处理器按原样实时转发，复习运行由复习服务
// 编排并使用下面的白名单载荷。复习载荷不包含标准答案、评分规则和模型内部
// 理由，隐藏内容因此没有进入通用 SSE 载荷的路径。
type ReviewAgentStreamHandler struct {
	modeReader ReviewAgentRunModeReader

	fallback AgentRunSSEHandler

	review ReviewAgentStreamService

	logger *zap.Logger
}

// NewReviewAgentStreamHandler 创建统一入口上的复习分流处理器。
func NewReviewAgentStreamHandler(
	modeReader ReviewAgentRunModeReader,
	fallback AgentRunSSEHandler,
	review ReviewAgentStreamService,
	logger *zap.Logger,
) *ReviewAgentStreamHandler {
	return &ReviewAgentStreamHandler{
		modeReader: modeReader,
		fallback:   fallback,
		review:     review,
		logger:     logger,
	}
}

// Stream 在同一个入口上按模式分流：复习走复习编排，其余交给既有处理器。
func (h *ReviewAgentStreamHandler) Stream(c *gin.Context) {
	if h == nil || h.fallback == nil {
		c.JSON(
			http.StatusServiceUnavailable,
			errorResponse{
				Code:    "agent_runtime_unavailable",
				Message: "AI 服务暂时不可用，请稍后重试",
			},
		)
		return
	}

	// 模式未知（运行不存在、查询失败）或不是复习模式时，一律交给既有
	// 处理器：越权和不存在在那里已经被映射成同一套安全响应。
	mode, err := h.reviewMode(c)
	if err != nil || !model.AgentRunModeIsReview(mode) {
		h.fallback.Stream(c)
		return
	}

	if h.review == nil {
		c.JSON(
			http.StatusServiceUnavailable,
			errorResponse{
				Code:    "agent_runtime_unavailable",
				Message: "复习功能暂时不可用，请稍后重试",
			},
		)
		return
	}

	flusher, supported := c.Writer.(http.Flusher)
	if !supported {
		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "streaming_unsupported",
				Message: "当前服务器不支持流式响应",
			},
		)
		return
	}

	requestID := c.Param("request_id")
	headersWritten := false
	terminalWritten := false
	runID := ""

	emit := func(event service.ReviewAgentStreamEvent) error {
		if event.RunID != "" {
			runID = event.RunID
		}

		if !headersWritten {
			c.Header("Content-Type", "text/event-stream; charset=utf-8")
			c.Header("Cache-Control", "no-cache")
			c.Header("Connection", "keep-alive")
			c.Header("X-Accel-Buffering", "no")
			c.Status(http.StatusOK)
			headersWritten = true
		}

		if event.Type == service.ReviewAgentStreamEventError ||
			event.Type == service.ReviewAgentStreamEventCompleted {
			terminalWritten = true
		}

		return writeReviewAgentSSEEvent(c, flusher, event)
	}

	userID, valid := authenticatedUserID(c)
	if !valid {
		c.JSON(
			http.StatusUnauthorized,
			errorResponse{
				Code:    "invalid_token",
				Message: "认证失败",
			},
		)
		return
	}

	err = h.review.Stream(
		c.Request.Context(),
		userID,
		requestID,
		emit,
	)
	if err == nil {
		return
	}

	if !headersWritten {
		h.writeReviewStreamError(c, userID, requestID, err)
		return
	}

	if terminalWritten ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return
	}

	// started 之后不能再修改 HTTP 状态，只能发送安全 SSE error 事件。
	_ = writeReviewAgentSSEEvent(
		c,
		flusher,
		service.ReviewAgentStreamEvent{
			Type:         service.ReviewAgentStreamEventError,
			RunID:        runID,
			RequestID:    requestID,
			ErrorCode:    "internal_error",
			ErrorMessage: "复习运行失败，请重试",
			Retryable:    true,
		},
	)
}

// reviewMode 读取本次运行的持久化模式。
func (h *ReviewAgentStreamHandler) reviewMode(
	c *gin.Context,
) (string, error) {
	if h.modeReader == nil {
		return "", errors.New("review agent stream mode reader is required")
	}

	userID, valid := authenticatedUserID(c)
	if !valid {
		return "", errors.New("review agent stream requires authentication")
	}

	return h.modeReader.GetMode(
		c.Request.Context(),
		userID,
		c.Param("request_id"),
	)
}

// writeReviewAgentSSEEvent 写入一帧复习事件并立即刷新。
//
// 复习载荷是白名单：只有公开题面或公开反馈、题号难度、评价结论和下一步
// 动作，隐藏字段在这个结构里没有对应的大小写形式，也就不可能被序列化。
func writeReviewAgentSSEEvent(
	c *gin.Context,
	flusher http.Flusher,
	event service.ReviewAgentStreamEvent,
) error {
	var frame strings.Builder
	frame.WriteString("event: ")
	frame.WriteString(string(event.Type))
	frame.WriteString("\n")

	if event.Type != service.ReviewAgentStreamEventHeartbeat {
		payloadValue := reviewAgentSSEPayload{
			RunID:          event.RunID,
			RequestID:      event.RequestID,
			Stage:          string(event.Stage),
			Content:        event.Content,
			Retryable:      reviewRetryablePointer(event),
			ItemOrdinal:    event.ItemOrdinal,
			ItemDifficulty: event.ItemDifficulty,
			Result:         event.Result,
			SessionResult:  event.SessionResult,
			SessionStatus:  event.SessionStatus,
			NextAction:     event.NextAction,
			NextRequestID:  event.NextRequestID,
		}
		if event.NextReviewAt != nil {
			payloadValue.NextReviewAt = event.NextReviewAt.UTC().Format(
				time.RFC3339,
			)
		}

		payloadValue.Code = event.ErrorCode
		payloadValue.Message = event.ErrorMessage

		payload, err := json.Marshal(payloadValue)
		if err != nil {
			return err
		}

		frame.WriteString("data: ")
		frame.Write(payload)
		frame.WriteString("\n")
	} else {
		frame.Reset()
		frame.WriteString(": heartbeat\n")
	}

	frame.WriteString("\n")
	if _, err := c.Writer.Write([]byte(frame.String())); err != nil {
		return err
	}

	flusher.Flush()

	return nil
}

// reviewAgentSSEPayload 是复习运行对外公开的全部字段。
type reviewAgentSSEPayload struct {
	RunID string `json:"run_id,omitempty"`

	RequestID string `json:"request_id,omitempty"`

	Stage string `json:"stage,omitempty"`

	// Content 是公开题面或公开反馈。
	Content string `json:"content,omitempty"`

	Code string `json:"code,omitempty"`

	Message string `json:"message,omitempty"`

	Retryable *bool `json:"retryable,omitempty"`

	ItemOrdinal int `json:"item_ordinal,omitempty"`

	ItemDifficulty string `json:"item_difficulty,omitempty"`

	Result string `json:"result,omitempty"`

	SessionResult string `json:"session_result,omitempty"`

	SessionStatus string `json:"session_status,omitempty"`

	NextAction string `json:"next_action,omitempty"`

	NextRequestID string `json:"next_request_id,omitempty"`

	// NextReviewAt 是整场复习结算后的下次复习时间，使用 RFC3339 文本。
	NextReviewAt string `json:"next_review_at,omitempty"`
}

func reviewRetryablePointer(
	event service.ReviewAgentStreamEvent,
) *bool {
	if event.Type != service.ReviewAgentStreamEventError {
		return nil
	}

	value := event.Retryable

	return &value
}

// writeReviewStreamError 把建流之前的业务错误映射成安全 HTTP 响应。
func (h *ReviewAgentStreamHandler) writeReviewStreamError(
	c *gin.Context,
	userID string,
	requestID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidAgentRequestID):
		status = http.StatusBadRequest
		code = "invalid_agent_request_id"
		message = "请求编号格式无效"

	case errors.Is(err, service.ErrAgentRunNotStreamable),
		errors.Is(err, repository.ErrReviewSessionRunConflict),
		errors.Is(err, repository.ErrReviewSessionInvalidState):
		status = http.StatusConflict
		code = "agent_run_not_streamable"
		message = "该运行当前不可启动流式回答"

	case errors.Is(err, service.ErrAgentRunExpired):
		status = http.StatusConflict
		code = "agent_run_expired"
		message = "该运行已超过启动有效期，请重新发起本次复习"

	case errors.Is(err, service.ErrAgentRuntimeUnavailable):
		status = http.StatusServiceUnavailable
		code = "agent_runtime_unavailable"
		message = "AI 服务暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIConversationForbidden):
		status = http.StatusForbidden
		code = "ai_conversation_forbidden"
		message = "当前用户角色不能使用 AI 学习功能"

	case errors.Is(err, service.ErrUserDisabled):
		status = http.StatusForbidden
		code = "user_disabled"
		message = "用户已被禁用"

	case errors.Is(err, repository.ErrReviewSessionNotFound),
		errors.Is(err, repository.ErrReviewPlanNotFound):
		status = http.StatusNotFound
		code = "review_session_not_found"
		message = "复习会话不存在"

	case errors.Is(err, service.ErrAgentRunRuntimeContextInvalid):
		status = http.StatusInternalServerError
		code = "agent_runtime_context_invalid"
		message = "复习上下文暂时不可用"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"review agent stream failed before response",
			zap.String("user_id", userID),
			zap.String("request_id", requestID),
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

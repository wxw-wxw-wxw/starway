package handler

import (
	"context"  // 传递 HTTP 请求取消信号给流式业务服务。
	"errors"   // 区分客户端断开和业务错误。
	"io"       // 识别短写：整帧字节没有全部写出。
	"net/http" // 设置流式响应头、写出期限与普通错误状态码。
	"strings"  // 组装标准 SSE 帧。
	"time"     // 每帧独立的写出期限。

	"github.com/gin-gonic/gin" // 读取认证上下文并写入 HTTP 响应。
	"go.uber.org/zap"          // 记录流建立后的内部错误。

	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别 AgentRun 资源错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用主回答流式编排服务。
)

// AgentRunStreamService 定义流式 Handler 所需的业务能力。
type AgentRunStreamService interface {
	Stream(
		ctx context.Context,
		userID string,
		requestID string,
		emit func(service.AgentRunStreamEvent) error,
	) error
}

// AgentRunStreamHandler 负责把领域事件编码为标准 SSE 响应。
type AgentRunStreamHandler struct {
	streamService AgentRunStreamService

	logger *zap.Logger
}

// NewAgentRunStreamHandler 创建 AgentRun 流式 HTTP 处理器。
func NewAgentRunStreamHandler(
	streamService AgentRunStreamService,
	logger *zap.Logger,
) *AgentRunStreamHandler {
	return &AgentRunStreamHandler{
		streamService: streamService,
		logger:        logger,
	}
}

// Stream 建立主回答 SSE，并处理建立前后的两类错误。
func (h *AgentRunStreamHandler) Stream(c *gin.Context) {
	if h == nil || h.streamService == nil {
		c.JSON(
			http.StatusServiceUnavailable,
			errorResponse{
				Code:    "agent_runtime_unavailable",
				Message: "AI 服务暂时不可用，请稍后重试",
			},
		)
		return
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

	// 写出能力检查：必须能拿到**可观察的刷新错误**，否则刷新失败永远不可见，
	// 写出也就谈不上有界。这是**受控停止**（固定 500），不是"记个 bounded=false
	// 继续写"的降级——那种降级会让"有界"变成一句空话。
	if _, observable := observableFlushWriter(c.Writer); !observable {
		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "streaming_unsupported",
				Message: "当前服务器不支持可观测的有界流式响应",
			},
		)
		return
	}

	requestID := c.Param("request_id")
	headersWritten := false
	// terminalWritten 只在终帧**完整写出**之后置位：编码完成不等于交付完成，
	// 也不能在真正写出之前就宣称终态已交付。
	terminalWritten := false
	// writeBroken 表示写出已经失败（短写或连接错误）：此后不再追加任何帧，
	// 既不补伪成功帧，也不在坏连接上继续拼半帧。
	writeBroken := false
	runID := ""

	emit := func(event service.AgentRunStreamEvent) error {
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

		outcome, err := writeAgentRunSSEEvent(c, flusher, streamWriteDeadline, event)
		if err != nil {
			writeBroken = true
			return err
		}
		if outcome.wroteAll && outcome.flushed &&
			(event.Type == service.AgentRunStreamEventError ||
				event.Type == service.AgentRunStreamEventCompleted) {
			// 只有**整帧写出且刷新可观察成功**之后才算终帧已交付。
			terminalWritten = true
		}
		return nil
	}

	err := h.streamService.Stream(
		c.Request.Context(),
		userID,
		requestID,
		emit,
	)
	if err == nil {
		return
	}

	if !headersWritten {
		h.writeStreamError(c, userID, requestID, err)
		return
	}

	if terminalWritten || writeBroken {
		return
	}

	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {

		// 客户端真实取消/请求期限：可以停止继续写出。但**提交结果未知**即使
		// 包装了一个独立的持久化期限错误，也必须仍然对客户端可见——不能因为
		// errors.Is(DeadlineExceeded) 成立就被静默吞掉。
		if !errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown) {
			return
		}
	}

	code, message, retryable := streamErrorFrame(err)

	// started 之后不能再修改 HTTP 状态，只能发送安全 SSE error 事件。
	_, _ = writeAgentRunSSEEvent(
		c,
		flusher,
		streamWriteDeadline,
		service.AgentRunStreamEvent{
			Type:         service.AgentRunStreamEventError,
			RunID:        runID,
			RequestID:    requestID,
			ErrorCode:    code,
			ErrorMessage: message,
			Retryable:    retryable,
		},
	)
}

// errWriteDeadlineUnsupported 表示写出期限无法被支持：按冻结策略受控停止。
var errWriteDeadlineUnsupported = errors.New("stream write deadline unsupported")

// streamWriteDeadline 是**每帧写出**的独立短期限。
//
// 它与运行总时限（9 分钟）无关：拿总时限当写出期限等于没有期限。生产默认
// 10 秒；测试通过包级变量注入更短的值来稳定触发期限错误。
var streamWriteDeadline = 10 * time.Second

// maxUnwrapDepth 限制 Unwrap 链长度，避免异常包装造成无限下钻。
const maxUnwrapDepth = 8

// flushErrorWriter 是"能报告刷新错误"的实际 writer。
type flushErrorWriter interface {
	FlushError() error
}

// observableFlushWriter 沿 Unwrap 链找到**具有可观察 FlushError** 的实际 writer。
//
// 不能直接把 gin 的 Writer 交给 http.NewResponseController：标准库的分支顺序是
// FlushError → Flusher → Unwrap，而 Gin 自己实现了 Flusher，会被先命中并返回
// nil，从而**拿不到真实刷新错误**。这里显式沿 Unwrap 链下钻，找到真正能报告
// 刷新错误的那个 writer。
func observableFlushWriter(writer http.ResponseWriter) (http.ResponseWriter, bool) {
	current := writer
	for depth := 0; depth < maxUnwrapDepth && current != nil; depth++ {
		if _, ok := current.(flushErrorWriter); ok {
			return current, true
		}
		unwrapper, ok := current.(interface {
			Unwrap() http.ResponseWriter
		})
		if !ok {
			return nil, false
		}
		next := unwrapper.Unwrap()
		if next == nil || next == current {
			return nil, false
		}
		current = next
	}
	return nil, false
}

// streamWriteOutcome 是一次写出的**真实结果**：写出与刷新分开记录。
type streamWriteOutcome struct {
	// wroteAll 表示整帧字节都写出了（不是短写）。
	wroteAll bool

	// flushed 表示刷新**可观察且成功**；不可观察时保持 false，不冒充已送达。
	flushed bool

	// bounded 表示本次写出确实被期限覆盖；unsupported 时保持 false，
	// 此时**不得声称写出有界**。
	bounded bool
}

// streamErrorFrame 把服务层错误映射成 SSE 错误帧的固定码与安全文案。
func streamErrorFrame(err error) (string, string, bool) {
	switch {
	case errors.Is(err, service.ErrDualPathUnavailable):
		return "dual_path_unavailable", "双路径回答功能暂时不可用，请稍后重试", true
	case errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown):
		// 提交结果未知：保守收口，不追加 Fail/Cancel，也不上报成功。
		return "run_outcome_unknown", "本次回答状态暂时无法确认，请稍后在历史中查看", false
	case errors.Is(err, service.ErrMainResultTooLarge):
		return "main_result_too_large", "AI 回答超过允许的大小", false
	default:
		return "internal_error", "AI 回答失败，请重试", true
	}
}

// writeAgentRunSSEEvent 写入一帧事件并立即刷新，保持流式可见性。
func writeAgentRunSSEEvent(
	c *gin.Context,
	flusher http.Flusher,
	deadline time.Duration,
	event service.AgentRunStreamEvent,
) (streamWriteOutcome, error) {
	var outcome streamWriteOutcome

	var frame strings.Builder
	frame.WriteString("event: ")
	frame.WriteString(string(event.Type))
	frame.WriteString("\n")

	if event.Type != service.AgentRunStreamEventHeartbeat {
		// 载荷优先取服务层**已经编码并校验过**的字节：dual_path 的 completed
		// 载荷在完成事务之前就编好了，因此"被校验的字节"就是"被写出的字节"，
		// 写出的正是校验过的那一串。没有预编码时才在这里编（同一编码器）。
		payload := event.PreEncoded
		if payload == nil {
			encoded, err := service.EncodeAgentRunSSEPayload(event)
			if err != nil {
				return outcome, err
			}
			payload = encoded
		}

		frame.WriteString("data: ")
		frame.Write(payload)
		frame.WriteString("\n")
	} else {
		frame.Reset()
		frame.WriteString(": heartbeat\n")
	}

	frame.WriteString("\n")
	raw := []byte(frame.String())

	// 刷新的目标：优先用**能报告刷新错误**的实际 writer；拿不到就退回 Gin 的
	// Flusher（那时刷新错误不可观察，因此不置 flushed，也不声称有界）。
	target, observable := observableFlushWriter(c.Writer)
	var controller *http.ResponseController
	if observable {
		controller = http.NewResponseController(target)
	}

	// 每帧独立期限：写出前设置、成功后清除，避免空闲等待期间旧期限自行过期。
	//
	// 期限**必须真的被支持**：返回 ErrNotSupported 说明这次写出无法有界，
	// 按冻结策略**受控停止**，不继续写出。
	if controller == nil || deadline <= 0 {
		return outcome, errWriteDeadlineUnsupported
	}
	if err := controller.SetWriteDeadline(time.Now().Add(deadline)); err != nil {
		return outcome, errWriteDeadlineUnsupported
	}
	outcome.bounded = true

	written, err := c.Writer.Write(raw)
	if err != nil {
		// 部分写出：连接已坏，交给调用方停止追加。
		return outcome, err
	}
	if written != len(raw) {
		return outcome, io.ErrShortWrite
	}
	outcome.wroteAll = true

	if controller != nil {
		if err := controller.Flush(); err != nil {
			return outcome, err
		}
		outcome.flushed = true
	} else {
		flusher.Flush()
	}

	// 成功后清除期限；清除失败同样是受控停止（期限可能已在空闲等待中过期）。
	if err := controller.SetWriteDeadline(time.Time{}); err != nil {
		return outcome, errWriteDeadlineUnsupported
	}
	return outcome, nil
}

func (h *AgentRunStreamHandler) writeStreamError(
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
		errors.Is(err, repository.ErrAgentRunStateConflict):
		status = http.StatusConflict
		code = "agent_run_not_streamable"
		message = "该运行当前不可启动流式回答"

	case errors.Is(err, service.ErrAgentRunExpired):
		status = http.StatusConflict
		code = "agent_run_expired"
		message = "该运行已超过启动有效期，请重新提问"

	case errors.Is(err, service.ErrAgentRuntimeUnavailable):
		status = http.StatusServiceUnavailable
		code = "agent_runtime_unavailable"
		message = "AI 服务暂时不可用，请稍后重试"

	// 图片读取通道不可用（签名失败或读图依赖缺失）发生在建立 SSE 之前，此时
	// 还能如实返回状态码。哨兵错误里没有对象键、临时地址或底层错误文本，而这个
	// 分支不是 500，也不会把错误写进日志。
	case errors.Is(err, service.ErrAgentRunObjectStorageUnavailable):
		status = http.StatusServiceUnavailable
		code = "object_storage_unavailable"
		message = "图片读取通道暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIConversationForbidden):
		status = http.StatusForbidden
		code = "ai_conversation_forbidden"
		message = "当前用户角色不能使用 AI 学习功能"

	case errors.Is(err, service.ErrUserDisabled):
		status = http.StatusForbidden
		code = "user_disabled"
		message = "用户已被禁用"

	case errors.Is(err, repository.ErrAgentRunNotFound):
		status = http.StatusNotFound
		code = "agent_run_not_found"
		message = "Agent 运行记录不存在"

	// 以下分支必须与创建入口（handler.conversation）的固定映射一致：同一批哨兵
	// 错误既可能在建流之前抛出，也可能在首帧写出之前抛出，那时 HTTP 状态仍可
	// 修改，就必须给出与创建入口相同的状态码、错误码与可重试语义，不能让同一个
	// 失败在两个入口上呈现两种含义。

	case errors.Is(err, service.ErrInvalidAnswerMode):
		status = http.StatusBadRequest
		code = "invalid_answer_mode"
		message = "回答模式必须是 auto、concise 或 deep"

	case errors.Is(err, service.ErrInvalidSourceRunID):
		status = http.StatusBadRequest
		code = "invalid_source_run_id"
		message = "来源运行编号必须是合法的运行编号"

	case errors.Is(err, service.ErrDualPathUnavailable):
		// 请求事实要求双路径新能力但当前不可用：固定 503，不回落旧路径执行。
		status = http.StatusServiceUnavailable
		code = "dual_path_unavailable"
		message = "双路径回答功能暂时不可用，请稍后重试"

	case errors.Is(err, repository.ErrClarificationSourceInvalid):
		// 越权、不存在、跨会话、软删、非补问统一不可用，不泄露来源存在性。
		status = http.StatusNotFound
		code = "clarification_source_unavailable"
		message = "所引用的补问来源不可用"

	case errors.Is(err, repository.ErrClarificationChainCycle):
		status = http.StatusBadRequest
		code = "clarification_chain_cycle"
		message = "补问来源关系不合法"

	case errors.Is(err, repository.ErrClarificationChainTooDeep):
		status = http.StatusBadRequest
		code = "clarification_chain_too_deep"
		message = "补问来源层数超出允许范围"

	case errors.Is(err, repository.ErrClarificationChainOutOfContext):
		status = http.StatusBadRequest
		code = "clarification_chain_out_of_context"
		message = "补问来源超出本次可加载的历史范围"

	case errors.Is(err, repository.ErrAgentRunAdmissionTimeout):
		c.Header("Retry-After", "1")
		status = http.StatusServiceUnavailable
		code = "agent_run_admission_timeout"
		message = "请求正在处理中，请稍后重试"

	case errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown):
		// 提交结果未知：不谎报成功也不谎报失败。
		status = http.StatusServiceUnavailable
		code = "run_outcome_unknown"
		message = "本次回答状态暂时无法确认，请稍后在历史中查看"

	case errors.Is(err, service.ErrAgentRunRuntimeContextInvalid):
		status = http.StatusInternalServerError
		code = "agent_runtime_context_invalid"
		message = "AI 会话上下文暂时不可用"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"agent run stream failed before response",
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

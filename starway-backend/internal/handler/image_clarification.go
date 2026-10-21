package handler

import (
	"context"       // 定义处理器依赖的最小业务接口。
	"encoding/json" // 严格解码回答请求体。
	"errors"        // 定义构造哨兵并识别业务错误。
	"io"            // 判断严格解码后是否还有额外 JSON。
	"net/http"      // 设置 HTTP 状态码。
	"time"          // 表示响应里的时间字段。

	"github.com/gin-gonic/gin" // 读取认证上下文、路由参数并发送响应。
	"go.uber.org/zap"          // 只记录不含回答与分析内容的固定运维事件。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 把澄清模型投影为安全响应。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别仓储层稳定哨兵。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用澄清业务服务的输入输出与错误。
)

// ErrInvalidImageClarificationHandlerConfig 表示澄清处理器的依赖非法。
//
// 构造失败一律返回这个哨兵：装配缺失必须在启动时就暴露，而不是等到第一个
// 回答请求进来才在处理器里崩溃。
var ErrInvalidImageClarificationHandlerConfig = errors.New(
	"invalid image clarification handler config",
)

// imageClarificationHTTPRequestIDKey 是 RequestID 中间件写入 gin 上下文的键。
//
// 处理器只读取中间件已经写好的值，不自己生成编号：同一个 HTTP 请求在日志、
// 中间件与处理器里必须是同一个编号。
const imageClarificationHTTPRequestIDKey = "request_id"

// ImageClarificationService 是澄清处理器需要的最小业务能力。
//
// HTTP 层只调用业务服务：仓储不注入处理器，所有权校验、图片可用性判断与
// 事务边界都不会被绕过去。
type ImageClarificationService interface {
	Answer(
		context.Context,
		string,
		service.ImageClarificationAnswerInput,
	) (*service.ImageClarificationAnswerResult, error)
}

// ImageClarificationHandler 暴露回答图片澄清的受保护接口。
type ImageClarificationHandler struct {
	clarificationService ImageClarificationService

	logger *zap.Logger
}

// NewImageClarificationHandler 构造澄清处理器。
//
// 依赖为空必须构造失败：生产路由不能挂上一个永远返回 503 的处理器。
func NewImageClarificationHandler(
	clarificationService ImageClarificationService,
	logger *zap.Logger,
) (*ImageClarificationHandler, error) {

	if clarificationService == nil || logger == nil {
		return nil, ErrInvalidImageClarificationHandlerConfig
	}

	return &ImageClarificationHandler{
		clarificationService: clarificationService,
		logger:               logger,
	}, nil
}

// imageClarificationAnswerRequest 是回答澄清接口的请求体。
//
// 两个字段都不允许缺失之外的宽松处理：未知字段由严格解码拒绝，编号与回答
// 的取值边界由业务层收口。
type imageClarificationAnswerRequest struct {
	RequestID string `json:"request_id"`

	Content string `json:"content"`
}

// imageClarificationResponse 是澄清快照的对外投影。
//
// 只有展示与幂等需要的十个字段：来源运行编号、来源指纹、分析 JSON、对象键、
// 摘要与任何临时地址都不在这里，也不复用图片管理接口的响应结构。
type imageClarificationResponse struct {
	ID string `json:"id"`

	ConversationID string `json:"conversation_id"`

	SourceMessageID string `json:"source_message_id"`

	QuestionContent string `json:"question_content"`

	AnswerContent *string `json:"answer_content"`

	Status string `json:"status"`

	ResolvedAt *time.Time `json:"resolved_at"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// imageClarificationSnapshotResponse 是运行详情里的澄清快照。
//
// 比回答响应更窄：运行详情只用于"SSE 最后一帧丢失后恢复澄清编号与状态"，
// 因此只给编号、问题、状态、版本与两个时间。
type imageClarificationSnapshotResponse struct {
	ID string `json:"id"`

	QuestionContent string `json:"question_content"`

	Status string `json:"status"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// imageClarificationAnswerResponse 是回答接口的成功响应。
//
// continuation 直接复用主线运行的安全响应，不复制第二套运行契约。
type imageClarificationAnswerResponse struct {
	Clarification imageClarificationResponse `json:"clarification"`

	Continuation agentRunTurnResponse `json:"continuation"`

	// Replayed 明确区分首次回答与幂等重放：客户端不能只靠状态码判断。
	Replayed bool `json:"replayed"`
}

// Answer 回答一次图片澄清并继续主线运行。
//
// 首次成功返回 201，幂等重放返回 200；跨用户与不存在统一返回 404，不通过
// 错误码区分"存在但属于别人"。
func (h *ImageClarificationHandler) Answer(c *gin.Context) {
	if h == nil || h.clarificationService == nil {
		c.JSON(
			http.StatusServiceUnavailable,
			errorResponse{
				Code:    "image_clarification_unavailable",
				Message: "澄清服务暂时不可用，请稍后重试",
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

	clarificationID := c.Param("clarification_id")

	request, err := decodeImageClarificationAnswerRequest(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_image_clarification_answer",
				Message: "澄清回答请求体格式无效",
			},
		)
		return
	}

	result, err := h.clarificationService.Answer(
		c.Request.Context(),
		userID,
		service.ImageClarificationAnswerInput{
			ClarificationID: clarificationID,
			RequestID:       request.RequestID,
			Answer:          request.Content,
		},
	)
	if err != nil {
		h.writeImageClarificationAnswerError(
			c,
			userID,
			clarificationID,
			err,
		)
		return
	}

	if result == nil {
		h.writeImageClarificationAnswerError(
			c,
			userID,
			clarificationID,
			service.ErrImageClarificationUnavailable,
		)
		return
	}

	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}

	c.JSON(
		status,
		imageClarificationAnswerResponse{
			Clarification: newImageClarificationResponse(
				&result.Clarification,
			),
			Continuation: newAgentRunTurnResponse(&result.Turn),
			Replayed:     result.Replayed,
		},
	)
}

// decodeImageClarificationAnswerRequest 严格解析回答请求体。
//
// 拒绝的情况：空正文、null、未知字段、字段类型不匹配、多个 JSON 值。
// 这些都属于"请求体本身不可用"，统一由调用方映射成 400；取值级边界
// （编号格式、回答长度）留给业务层收口，错误码更精确。
func decodeImageClarificationAnswerRequest(
	c *gin.Context,
) (*imageClarificationAnswerRequest, error) {

	var request *imageClarificationAnswerRequest

	decoder := json.NewDecoder(c.Request.Body)

	// 未知字段一律拒绝：静默忽略会让调用方以为字段已经生效。
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil || request == nil {
		return nil, errInvalidImageClarificationAnswerRequest
	}

	// 请求体只允许包含一个对象，后面可以有空白，但不能有其他内容。
	var extra json.RawMessage

	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errInvalidImageClarificationAnswerRequest
	}

	return request, nil
}

// errInvalidImageClarificationAnswerRequest 表示请求体结构本身不可用。
var errInvalidImageClarificationAnswerRequest = errors.New(
	"invalid image clarification answer request",
)

// writeImageClarificationAnswerError 把业务错误映射成稳定的 HTTP 响应。
//
// 已定义哨兵各自对应固定状态码与文案；未登记的失败统一 500，并只记录用户
// 编号、澄清编号与 HTTP 请求编号——回答正文、分析 JSON、对象键与签名地址
// 都不允许进入日志。
func (h *ImageClarificationHandler) writeImageClarificationAnswerError(
	c *gin.Context,
	userID string,
	clarificationID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidImageClarificationID):
		status = http.StatusBadRequest
		code = "invalid_image_clarification_id"
		message = "澄清编号格式无效"

	case errors.Is(err, service.ErrInvalidImageClarificationAnswer),
		errors.Is(err, repository.ErrImageClarificationAnswerInvalid):
		status = http.StatusBadRequest
		code = "invalid_image_clarification_answer"
		message = "澄清回答格式无效"

	case errors.Is(err, service.ErrInvalidAgentRequestID):
		status = http.StatusBadRequest
		code = "invalid_agent_request_id"
		message = "请求编号格式无效"

	case errors.Is(err, repository.ErrImageClarificationNotFound):
		status = http.StatusNotFound
		code = "image_clarification_not_found"
		message = "图片澄清记录不存在"

	case errors.Is(err, repository.ErrImageClarificationConflict):
		status = http.StatusConflict
		code = "image_clarification_conflict"
		message = "该澄清已经用其他回答或编号解决"

	case errors.Is(err, repository.ErrAgentRunActiveConflict):
		status = http.StatusConflict
		code = "agent_run_active"
		message = "该会话已有正在进行的回答"

	// 原图过期、进入删除流程或不再属于当前用户，对客户端是同一种事实：
	// 这组图片已经不能继续运行，必须重新上传。三种情况共用同一个码，
	// 不把图片的所有权细节透出去。
	case errors.Is(err, repository.ErrAIImageNotFound),
		errors.Is(err, repository.ErrAIImageExpired),
		errors.Is(err, repository.ErrAIImageNotBindable),
		errors.Is(err, repository.ErrAIImageStateConflict):
		status = http.StatusConflict
		code = "ai_image_unavailable"
		message = "原图已不可用，请重新上传"

	case errors.Is(err, repository.ErrImageClarificationUnavailable),
		errors.Is(err, service.ErrImageClarificationUnavailable):
		status = http.StatusServiceUnavailable
		code = "image_clarification_unavailable"
		message = "澄清服务暂时不可用，请稍后重试"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"image clarification answer failed",
			zap.String("user_id", userID),
			zap.String("clarification_id", clarificationID),
			zap.String(
				"request_id",
				c.GetString(imageClarificationHTTPRequestIDKey),
			),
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

// newImageClarificationResponse 把澄清模型投影为安全响应。
func newImageClarificationResponse(
	clarification *model.ImageClarification,
) imageClarificationResponse {
	if clarification == nil {
		return imageClarificationResponse{}
	}

	return imageClarificationResponse{
		ID:              clarification.ID,
		ConversationID:  clarification.ConversationID,
		SourceMessageID: clarification.SourceMessageID,
		QuestionContent: clarification.QuestionContent,
		AnswerContent:   clarification.AnswerContent,
		Status:          clarification.Status,
		ResolvedAt:      clarification.ResolvedAt,
		Version:         clarification.Version,
		CreatedAt:       clarification.CreatedAt,
		UpdatedAt:       clarification.UpdatedAt,
	}
}

// newImageClarificationSnapshotResponses 把澄清快照投影为运行详情字段。
//
// 没有澄清时返回 nil，让 omitempty 省略整个字段：纯文字、sufficient 与
// needs_reupload 的运行响应与接入澄清之前逐字节一致。
func newImageClarificationSnapshotResponses(
	clarification *model.ImageClarification,
) *imageClarificationSnapshotResponse {
	if clarification == nil {
		return nil
	}

	return &imageClarificationSnapshotResponse{
		ID:              clarification.ID,
		QuestionContent: clarification.QuestionContent,
		Status:          clarification.Status,
		Version:         clarification.Version,
		CreatedAt:       clarification.CreatedAt,
		UpdatedAt:       clarification.UpdatedAt,
	}
}

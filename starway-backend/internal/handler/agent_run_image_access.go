package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// 任务 4 内部图片访问端点的 HTTP 层：只服务服务端组件（Python 运行时），
// 由中间件校验共享凭据，不使用任何用户认证。
//
// 请求体严格解析：未知字段、缺失字段、格式不符一律 400；请求体有硬上限；
// 服务层的拒绝与依赖不可用分别映射 404 与 503（未知错误也按 503 失败关闭）。
// 成功响应按 Python 端的精确契约输出——顶层恰好两个键，每条图片恰好十个键。
const agentRunImageAccessMaxRequestBodyBytes = 8 * 1024

// 成功响应正文的硬上限：先完整紧凑编码并校验，合格后才写出；超限不输出
// 任何部分（尤其不输出部分签名地址）响应。
const agentRunImageAccessMaxResponseBytes = 8 * 1024

// ErrInvalidAgentRunImageAccessHandlerConfig 表示处理器构造参数不完整。
var ErrInvalidAgentRunImageAccessHandlerConfig = errors.New(
	"invalid agent run image access handler config",
)

// AgentRunImageAccessService 定义处理器需要的访问判定能力。
type AgentRunImageAccessService interface {
	CheckAccess(
		ctx context.Context,
		input service.AgentRunImageAccessInput,
	) (*service.AgentRunImageAccessResult, error)
}

// AgentRunImageAccessHandler 处理内部图片访问请求。
type AgentRunImageAccessHandler struct {
	accessService AgentRunImageAccessService
}

// NewAgentRunImageAccessHandler 构造内部图片访问处理器。
//
// 失败关闭：业务服务为空时返回哨兵错误，不构造半成品处理器。
func NewAgentRunImageAccessHandler(
	accessService AgentRunImageAccessService,
) (*AgentRunImageAccessHandler, error) {

	if accessService == nil {
		return nil, ErrInvalidAgentRunImageAccessHandlerConfig
	}

	return &AgentRunImageAccessHandler{
		accessService: accessService,
	}, nil
}

// agentRunImageAccessRequest 是内部访问请求的线上形状。
//
// Renew 用指针接住"字段缺失"：契约要求它必须存在，缺失按格式错误处理。
type agentRunImageAccessRequest struct {
	UserID string `json:"user_id"`

	ConversationID string `json:"conversation_id"`

	RunID string `json:"run_id"`

	RequestID string `json:"request_id"`

	MessageID string `json:"message_id"`

	ImageIDs []string `json:"image_ids"`

	Renew *bool `json:"renew"`
}

// agentRunImageAccessResponse 是成功响应的顶层形状。
type agentRunImageAccessResponse struct {
	ObservedAt string `json:"observed_at"`

	Images []agentRunImageAccessImageResponse `json:"images"`
}

// agentRunImageAccessImageResponse 是成功响应的单条图片形状。
//
// 键集合与 Python 端 _GRANT_FIELDS 逐字一致；非续签时 fetch_url 与
// url_expires_at 必须显式输出 null。
type agentRunImageAccessImageResponse struct {
	ImageID string `json:"image_id"`

	Ordinal int `json:"ordinal"`

	State string `json:"state"`

	SHA256 string `json:"sha256"`

	MIMEType string `json:"mime_type"`

	SizeBytes int64 `json:"size_bytes"`

	Width int `json:"width"`

	Height int `json:"height"`

	FetchURL *string `json:"fetch_url"`

	URLExpiresAt *string `json:"url_expires_at"`
}

// CheckAccess 解析请求、调用服务并把结果按契约序列化。
func (h *AgentRunImageAccessHandler) CheckAccess(
	c *gin.Context,
) {
	if h == nil || h.accessService == nil {
		writeAgentRunImageAccessError(
			c,
			http.StatusServiceUnavailable,
			"image_access_unavailable",
			"图片访问依赖暂不可用",
		)

		return
	}

	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		agentRunImageAccessMaxRequestBodyBytes,
	)

	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()

	var request agentRunImageAccessRequest

	if err := decoder.Decode(&request); err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			writeAgentRunImageAccessError(
				c,
				http.StatusRequestEntityTooLarge,
				"image_access_request_too_large",
				"内部图片访问请求体过大",
			)

			return
		}

		writeAgentRunImageAccessError(
			c,
			http.StatusBadRequest,
			"invalid_image_access_request",
			"内部图片访问请求格式无效",
		)

		return
	}

	// JSON 之后不允许再有多余内容：发现第二个值或残留字节即拒绝。
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeAgentRunImageAccessError(
			c,
			http.StatusBadRequest,
			"invalid_image_access_request",
			"内部图片访问请求格式无效",
		)

		return
	}

	input, ok := parseAgentRunImageAccessRequest(request)
	if !ok {
		writeAgentRunImageAccessError(
			c,
			http.StatusBadRequest,
			"invalid_image_access_request",
			"内部图片访问请求格式无效",
		)

		return
	}

	result, err := h.accessService.CheckAccess(
		c.Request.Context(),
		input,
	)
	if err != nil {
		if errors.Is(err, service.ErrAgentRunImageAccessDenied) {
			writeAgentRunImageAccessError(
				c,
				http.StatusNotFound,
				"image_access_denied",
				"图片访问被拒绝",
			)

			return
		}

		writeAgentRunImageAccessError(
			c,
			http.StatusServiceUnavailable,
			"image_access_unavailable",
			"图片访问依赖暂不可用",
		)

		return
	}

	if result == nil {
		writeAgentRunImageAccessError(
			c,
			http.StatusServiceUnavailable,
			"image_access_unavailable",
			"图片访问依赖暂不可用",
		)

		return
	}

	response := agentRunImageAccessResponse{
		ObservedAt: formatAgentRunImageAccessTime(result.ObservedAt),

		Images: make(
			[]agentRunImageAccessImageResponse,
			0,
			len(result.Images),
		),
	}

	for _, image := range result.Images {
		grant := agentRunImageAccessImageResponse{
			ImageID: image.ImageID,

			Ordinal: image.Ordinal,

			State: image.State,

			SHA256: image.SHA256,

			MIMEType: image.MIMEType,

			SizeBytes: image.SizeBytes,

			Width: image.Width,

			Height: image.Height,
		}

		if image.FetchURL != nil {
			fetchURL := *image.FetchURL

			grant.FetchURL = &fetchURL
		}

		if image.URLExpiresAt != nil {
			formatted := formatAgentRunImageAccessTime(*image.URLExpiresAt)

			grant.URLExpiresAt = &formatted
		}

		response.Images = append(response.Images, grant)
	}

	payload, err := json.Marshal(response)
	if err != nil || len(payload) > agentRunImageAccessMaxResponseBytes {
		writeAgentRunImageAccessError(
			c,
			http.StatusServiceUnavailable,
			"image_access_unavailable",
			"图片访问依赖暂不可用",
		)

		return
	}

	// 成功响应携带短期签名地址：显式禁止任何中间层缓存。
	c.Header("Cache-Control", "no-store")

	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}

// parseAgentRunImageAccessRequest 校验并归一化请求字段。
//
// 五个编号里四个必须是 8-4-4-4-12 的规范 uuid 文本并统一转成小写；
// request_id 是幂等编号（非 UUID），只做 TrimSpace 与 1..100 的长度检查，
// 与运行创建时的口径一致。image_ids 必须是 1..3 个不重复的规范编号。
func parseAgentRunImageAccessRequest(
	request agentRunImageAccessRequest,
) (service.AgentRunImageAccessInput, bool) {

	var input service.AgentRunImageAccessInput

	if !isCanonicalAIImageID(request.UserID) ||
		!isCanonicalAIImageID(request.ConversationID) ||
		!isCanonicalAIImageID(request.RunID) ||
		!isCanonicalAIImageID(request.MessageID) {
		return input, false
	}

	if request.Renew == nil {
		return input, false
	}

	requestID := strings.TrimSpace(request.RequestID)
	if !utf8.ValidString(requestID) ||
		utf8.RuneCountInString(requestID) < 1 ||
		utf8.RuneCountInString(requestID) > service.MaxAgentRequestIDLength {
		return input, false
	}

	if len(request.ImageIDs) < 1 ||
		len(request.ImageIDs) > service.AgentRunImageAccessMaxImages {
		return input, false
	}

	seen := make(map[string]bool, len(request.ImageIDs))

	imageIDs := make([]string, 0, len(request.ImageIDs))

	for _, rawImageID := range request.ImageIDs {
		if !isCanonicalAIImageID(rawImageID) {
			return input, false
		}

		normalized := strings.ToLower(rawImageID)
		if seen[normalized] {
			return input, false
		}

		seen[normalized] = true

		imageIDs = append(imageIDs, normalized)
	}

	input = service.AgentRunImageAccessInput{
		UserID: strings.ToLower(request.UserID),

		ConversationID: strings.ToLower(request.ConversationID),

		RunID: strings.ToLower(request.RunID),

		RequestID: requestID,

		MessageID: strings.ToLower(request.MessageID),

		ImageIDs: imageIDs,

		Renew: *request.Renew,
	}

	return input, true
}

// formatAgentRunImageAccessTime 统一用带时区的 RFC3339 输出时间。
//
// 零点偏移输出 "Z" 后缀；Python 端的 fromisoformat 在解析前把 Z/z 换成
// +00:00，两种写法都能接。
func formatAgentRunImageAccessTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

// writeAgentRunImageAccessError 输出内部端点的稳定错误形状。
func writeAgentRunImageAccessError(
	c *gin.Context,
	status int,
	code string,
	message string,
) {
	c.AbortWithStatusJSON(status, errorResponse{
		Code: code,

		Message: message,
	})
}

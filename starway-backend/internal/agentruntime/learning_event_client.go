package agentruntime

import (
	"bytes"         // 缓冲学习事件提取接口的有界 JSON 请求与响应。
	"context"       // 让后台提取请求支持取消和截止时间。
	"encoding/json" // 编解码 Go 与 Python 的学习事件候选契约。
	"errors"        // 识别响应体尾随数据。
	"fmt"           // 构造不包含对话正文的安全错误。
	"io"            // 限制 Runtime 响应体大小。
	"math"          // 拒绝非有限置信度。
	"net"           // 为内部 Runtime 请求设置连接超时。
	"net/http"      // 调用 Python 内部候选提取接口。
	"net/url"       // 在经过校验的 Runtime 地址上构造端点。
	"strings"       // 校验 URL 路径、来源和非空候选文本。
	"unicode/utf8"  // 按字符数执行候选和输入边界校验。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 使用集中校验后的 Python Runtime 配置。
)

const (
	learningEventExtractionPath            = "/internal/v1/learning-events/extract"
	learningEventExtractionMaxResponseSize = 512 * 1024
	learningEventExtractionMaxCandidates   = 5
)

// ErrLearningEventRuntimeInvalidResponse 表示 Runtime 响应不符合提取契约。
var ErrLearningEventRuntimeInvalidResponse = errors.New("invalid learning event runtime response")

// LearningEventExtractionSource 固定候选所属用户、会话、运行和具体来源记录。
type LearningEventExtractionSource struct {
	UserID         string `json:"user_id"`
	ConversationID string `json:"conversation_id"`
	AgentRunID     string `json:"agent_run_id"`
	SourceType     string `json:"source_type"`
	SourceID       string `json:"source_id"`
}

// LearningEventExtractionRequest 提供已持久化问答及数据库确认的精确来源。
type LearningEventExtractionRequest struct {
	Source         LearningEventExtractionSource `json:"source"`
	Subject        *string                       `json:"subject,omitempty"`
	EducationStage *string                       `json:"education_stage,omitempty"`
	Question       string                        `json:"question"`
	Answer         string                        `json:"answer"`
	AnchorQuestion *string                       `json:"anchor_question,omitempty"`
	AnchorAnswer   *string                       `json:"anchor_answer,omitempty"`
}

// LearningEventCandidate 包含模型判断的学习信号，不包含可由模型修改的来源字段。
type LearningEventCandidate struct {
	KnowledgePointKey   string  `json:"knowledge_point_key"`
	KnowledgePointLabel string  `json:"knowledge_point_label"`
	EvidenceDirection   string  `json:"evidence_direction"`
	EvidenceStrength    string  `json:"evidence_strength"`
	Confidence          float64 `json:"confidence"`
	Summary             string  `json:"summary"`
}

// LearningEventExtractionResponse 返回 Python 候选和必须与请求完全相同的来源。
type LearningEventExtractionResponse struct {
	Source     LearningEventExtractionSource `json:"source"`
	Candidates []LearningEventCandidate      `json:"candidates"`
}

// LearningEventClient 调用 Python Runtime 生成不可直接持久化的候选。
type LearningEventClient struct {
	httpClient      *http.Client
	endpoint        string
	sharedSecret    string
	maxRequestBytes int64
}

// NewLearningEventClient 根据已校验配置创建学习事件提取客户端。
func NewLearningEventClient(
	runtimeConfig config.AgentRuntimeConfig,
) (*LearningEventClient, error) {
	if !runtimeConfig.Enabled {
		return nil, ErrRuntimeDisabled
	}
	baseURL, err := url.Parse(runtimeConfig.BaseURL)
	if err != nil ||
		(baseURL.Scheme != "http" && baseURL.Scheme != "https") ||
		baseURL.Host == "" || baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" {
		return nil, fmt.Errorf("%w: invalid learning event runtime base URL", ErrLearningEventRuntimeInvalidResponse)
	}
	if runtimeConfig.MaxRequestBytes <= 0 || runtimeConfig.ConnectTimeout <= 0 {
		return nil, fmt.Errorf("%w: invalid learning event runtime limits", ErrLearningEventRuntimeInvalidResponse)
	}
	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: runtimeConfig.ConnectTimeout}).DialContext,
	}
	return &LearningEventClient{
		httpClient:      &http.Client{Transport: transport},
		endpoint:        memoryEndpoint(baseURL, learningEventExtractionPath),
		sharedSecret:    runtimeConfig.SharedSecret,
		maxRequestBytes: runtimeConfig.MaxRequestBytes,
	}, nil
}

// Extract 请求 Python 分析已完成问答，并核验其返回的来源没有被改写。
func (c *LearningEventClient) Extract(
	ctx context.Context,
	input LearningEventExtractionRequest,
) (*LearningEventExtractionResponse, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}
	if err := validateLearningEventExtractionRequest(input); err != nil {
		return nil, err
	}
	requestBody, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode learning event request: %w", err)
	}
	if int64(len(requestBody)) > c.maxRequestBytes {
		return nil, fmt.Errorf("%w: learning event request too large", ErrLearningEventRuntimeInvalidResponse)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(requestBody))
	if err != nil {
		return nil, fmt.Errorf("create learning event request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Starway-Internal-Token", c.sharedSecret)
	response, err := c.httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("learning event runtime request failed: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, learningEventExtractionMaxResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read learning event response", ErrLearningEventRuntimeInvalidResponse)
	}
	if len(responseBody) > learningEventExtractionMaxResponseSize {
		return nil, fmt.Errorf("%w: learning event response too large", ErrLearningEventRuntimeInvalidResponse)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("learning event runtime returned status %d", response.StatusCode)
	}
	decoder := json.NewDecoder(bytes.NewReader(responseBody))
	decoder.DisallowUnknownFields()
	var result LearningEventExtractionResponse
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("%w: decode learning event response", ErrLearningEventRuntimeInvalidResponse)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing learning event response data", ErrLearningEventRuntimeInvalidResponse)
	}
	if err := validateLearningEventExtractionResponse(input, result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Close 释放客户端持有的空闲 Runtime 连接。
func (c *LearningEventClient) Close() {
	if c == nil || c.httpClient == nil {
		return
	}
	if transport, ok := c.httpClient.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}

func validateLearningEventExtractionRequest(
	input LearningEventExtractionRequest,
) error {
	source := input.Source
	if !validMemoryUUID(source.UserID) ||
		!validMemoryUUID(source.ConversationID) ||
		!validMemoryUUID(source.AgentRunID) ||
		!validMemoryUUID(source.SourceID) ||
		(source.SourceType != "main" && source.SourceType != "side") ||
		strings.TrimSpace(input.Question) == "" ||
		strings.TrimSpace(input.Answer) == "" ||
		utf8.RuneCountInString(input.Question) > 20_000 ||
		utf8.RuneCountInString(input.Answer) > 20_000 {
		return fmt.Errorf("%w: invalid learning event extraction source", ErrLearningEventRuntimeInvalidResponse)
	}
	for _, value := range []*string{
		input.Subject,
		input.EducationStage,
		input.AnchorQuestion,
		input.AnchorAnswer,
	} {
		if value != nil && utf8.RuneCountInString(*value) > 20_000 {
			return fmt.Errorf("%w: learning event source field too large", ErrLearningEventRuntimeInvalidResponse)
		}
	}
	if (input.Subject != nil && utf8.RuneCountInString(*input.Subject) > 100) ||
		(input.EducationStage != nil && utf8.RuneCountInString(*input.EducationStage) > 100) {
		return fmt.Errorf("%w: learning event scope too large", ErrLearningEventRuntimeInvalidResponse)
	}
	return nil
}

func validateLearningEventExtractionResponse(
	input LearningEventExtractionRequest,
	response LearningEventExtractionResponse,
) error {
	if response.Source != input.Source || len(response.Candidates) > learningEventExtractionMaxCandidates {
		return fmt.Errorf("%w: learning event source or candidate count mismatch", ErrLearningEventRuntimeInvalidResponse)
	}
	seenKeys := make(map[string]struct{}, len(response.Candidates))
	for _, candidate := range response.Candidates {
		if !validLearningEventText(candidate.KnowledgePointKey, 200) ||
			!validLearningEventText(candidate.KnowledgePointLabel, 200) ||
			!validLearningEventText(candidate.Summary, 2_000) ||
			(candidate.EvidenceDirection != "positive" && candidate.EvidenceDirection != "neutral" && candidate.EvidenceDirection != "negative") ||
			(candidate.EvidenceStrength != "low" && candidate.EvidenceStrength != "medium" && candidate.EvidenceStrength != "high") ||
			math.IsNaN(candidate.Confidence) || math.IsInf(candidate.Confidence, 0) ||
			candidate.Confidence < 0 || candidate.Confidence > 1 {
			return fmt.Errorf("%w: invalid learning event candidate", ErrLearningEventRuntimeInvalidResponse)
		}
		if _, exists := seenKeys[candidate.KnowledgePointKey]; exists {
			return fmt.Errorf("%w: duplicate learning event knowledge point", ErrLearningEventRuntimeInvalidResponse)
		}
		seenKeys[candidate.KnowledgePointKey] = struct{}{}
	}
	return nil
}

func validLearningEventText(value string, maxLength int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= maxLength
}

package agentruntime

import (
	"bytes"         // 缓冲有界的 JSON 记忆请求和响应。
	"context"       // 让记忆 Runtime 请求可取消并受调用方截止时间控制。
	"encoding/json" // 编解码 Go 与 Python 之间的记忆契约。
	"errors"        // 区分未启用客户端和不符合契约的响应。
	"fmt"           // 构造不包含第三方响应正文的安全错误。
	"io"            // 限制 Runtime 响应体大小。
	"math"          // 拒绝 NaN 和无穷向量、相似度与置信度。
	"net"           // 为内部 Runtime 请求设置连接超时。
	"net/http"      // 调用 Python Runtime 的内部 JSON 接口。
	"net/url"       // 在经过校验的 Runtime 基地址上拼接接口路径。
	"strings"       // 校验 URL 路径、文本边界和 UUID 格式。
	"time"          // 校验记忆候选的发生时间。
	"unicode/utf8"  // 按 Unicode 字符数校验 Python 字段长度。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 使用集中校验后的 Python Runtime 配置。
)

const (
	memoryEmbeddingPath       = "/internal/v1/memory/embeddings"
	memorySearchPath          = "/internal/v1/memory/search"
	memoryDetailPath          = "/internal/v1/memory/detail"
	memoryMaxResponseBytes    = 8 * 1024 * 1024
	memoryEmbeddingModel      = "text-embedding-v4"
	memoryEmbeddingDimensions = 1024
	memoryEmbeddingVersion    = "g7-v1"
	memorySearchDefaultLimit  = 3
	memorySearchMaxLimit      = 5
	memoryDetailMaxFragments  = 10
	memoryMaxExclusions       = 100
)

var ErrMemoryRuntimeInvalidResponse = errors.New("invalid memory runtime response")

// MemoryExcludedRange 表示当前 Pin 或近期上下文已经覆盖的来源位置。
type MemoryExcludedRange struct {
	ScopeType     string `json:"scope_type"`
	ScopeID       string `json:"scope_id"`
	StartPosition int64  `json:"start_position"`
	EndPosition   int64  `json:"end_position"`
}

// MemoryEmbeddingRequest 请求 Python 为待保存的学习记忆生成文档向量。
type MemoryEmbeddingRequest struct {
	Texts []string `json:"texts"`
}

// MemoryEmbeddingResponse 返回仅供 Go 持久化的向量及版本信息。
type MemoryEmbeddingResponse struct {
	Model      string      `json:"model"`
	Version    string      `json:"version"`
	Dimensions int         `json:"dimensions"`
	Vectors    [][]float64 `json:"vectors"`
}

// MemorySearchRequest 固定用户、学习范围和已由 Go 授权的排除来源。
type MemorySearchRequest struct {
	UserID            string                `json:"user_id"`
	Query             string                `json:"query"`
	Limit             int                   `json:"limit"`
	Subject           string                `json:"subject,omitempty"`
	EducationStage    string                `json:"education_stage,omitempty"`
	KnowledgePointKey string                `json:"knowledge_point_key,omitempty"`
	ExcludedSourceIDs []string              `json:"excluded_source_ids,omitempty"`
	ExcludedRanges    []MemoryExcludedRange `json:"excluded_ranges,omitempty"`
}

// MemorySearchCandidate 是不包含向量原值的精简长期记忆候选。
type MemorySearchCandidate struct {
	MemoryID         string    `json:"memory_id"`
	MemoryType       string    `json:"memory_type"`
	Summary          string    `json:"summary"`
	Relevance        float64   `json:"relevance"`
	Confidence       *float64  `json:"confidence"`
	SourceType       string    `json:"source_type"`
	SourceID         *string   `json:"source_id"`
	ConversationID   *string   `json:"conversation_id"`
	SourceAgentRunID *string   `json:"source_agent_run_id"`
	ScopeType        *string   `json:"scope_type"`
	ScopeID          *string   `json:"scope_id"`
	StartPosition    *int64    `json:"start_position"`
	EndPosition      *int64    `json:"end_position"`
	OccurredAt       time.Time `json:"occurred_at"`
}

// MemorySearchResponse 返回不超过请求上限的候选记忆。
type MemorySearchResponse struct {
	Candidates []MemorySearchCandidate `json:"candidates"`
}

// MemoryDetailRequest 只通过已授权的用户和记忆 ID 请求必要来源内容。
type MemoryDetailRequest struct {
	UserID   string `json:"user_id"`
	MemoryID string `json:"memory_id"`
}

// MemorySourceFragment 是一轮已完成的主线或旁路问答原文。
type MemorySourceFragment struct {
	Position         int64  `json:"position"`
	UserContent      string `json:"user_content"`
	AssistantContent string `json:"assistant_content"`
}

// MemoryDetailResponse 返回记忆摘要及经过归属校验的有限来源片段。
type MemoryDetailResponse struct {
	MemoryID         string                 `json:"memory_id"`
	MemoryType       string                 `json:"memory_type"`
	Summary          string                 `json:"summary"`
	SourceType       string                 `json:"source_type"`
	SourceID         *string                `json:"source_id"`
	ConversationID   *string                `json:"conversation_id"`
	SourceAgentRunID *string                `json:"source_agent_run_id"`
	ScopeType        *string                `json:"scope_type"`
	ScopeID          *string                `json:"scope_id"`
	StartPosition    *int64                 `json:"start_position"`
	EndPosition      *int64                 `json:"end_position"`
	Fragments        []MemorySourceFragment `json:"fragments"`
}

// MemoryClient 调用 Python Runtime 的向量生成、搜索和详情读取接口。
type MemoryClient struct {
	httpClient      *http.Client
	embeddingURL    string
	searchURL       string
	detailURL       string
	sharedSecret    string
	maxRequestBytes int64
}

// NewMemoryClient 根据已校验配置创建只用于内部记忆接口的客户端。
func NewMemoryClient(runtimeConfig config.AgentRuntimeConfig) (*MemoryClient, error) {
	if !runtimeConfig.Enabled {
		return nil, ErrRuntimeDisabled
	}
	baseURL, err := url.Parse(runtimeConfig.BaseURL)
	if err != nil ||
		(baseURL.Scheme != "http" && baseURL.Scheme != "https") ||
		baseURL.Host == "" ||
		baseURL.User != nil ||
		baseURL.RawQuery != "" ||
		baseURL.Fragment != "" {
		return nil, fmt.Errorf("%w: invalid memory runtime base URL", ErrMemoryRuntimeInvalidResponse)
	}
	if runtimeConfig.MaxRequestBytes <= 0 || runtimeConfig.ConnectTimeout <= 0 {
		return nil, fmt.Errorf("%w: invalid memory runtime request limits", ErrMemoryRuntimeInvalidResponse)
	}
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: runtimeConfig.ConnectTimeout}).DialContext,
		ResponseHeaderTimeout: runtimeConfig.ResponseHeaderTimeout,
	}
	return &MemoryClient{
		httpClient:      &http.Client{Transport: transport},
		embeddingURL:    memoryEndpoint(baseURL, memoryEmbeddingPath),
		searchURL:       memoryEndpoint(baseURL, memorySearchPath),
		detailURL:       memoryEndpoint(baseURL, memoryDetailPath),
		sharedSecret:    runtimeConfig.SharedSecret,
		maxRequestBytes: runtimeConfig.MaxRequestBytes,
	}, nil
}

// EmbedDocuments 生成模型与维度均固定的文档向量。
func (c *MemoryClient) EmbedDocuments(
	ctx context.Context,
	input MemoryEmbeddingRequest,
) (*MemoryEmbeddingResponse, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}
	if len(input.Texts) == 0 || len(input.Texts) > 10 {
		return nil, fmt.Errorf("%w: invalid embedding batch size", ErrMemoryRuntimeInvalidResponse)
	}
	for _, text := range input.Texts {
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("%w: empty embedding text", ErrMemoryRuntimeInvalidResponse)
		}
	}
	var response MemoryEmbeddingResponse
	if err := c.postJSON(ctx, c.embeddingURL, input, &response); err != nil {
		return nil, err
	}
	if response.Model != memoryEmbeddingModel ||
		response.Version != memoryEmbeddingVersion ||
		response.Dimensions != memoryEmbeddingDimensions ||
		len(response.Vectors) != len(input.Texts) {
		return nil, fmt.Errorf("%w: embedding metadata mismatch", ErrMemoryRuntimeInvalidResponse)
	}
	for _, vector := range response.Vectors {
		if len(vector) != memoryEmbeddingDimensions {
			return nil, fmt.Errorf("%w: embedding dimension mismatch", ErrMemoryRuntimeInvalidResponse)
		}
		for _, value := range vector {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, fmt.Errorf("%w: non-finite embedding value", ErrMemoryRuntimeInvalidResponse)
			}
		}
	}
	return &response, nil
}

// Search 按固定的用户与来源边界检索长期记忆候选。
func (c *MemoryClient) Search(
	ctx context.Context,
	input MemorySearchRequest,
) (*MemorySearchResponse, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}
	if input.Limit == 0 {
		input.Limit = memorySearchDefaultLimit
	}
	if err := validateMemorySearchRequest(input); err != nil {
		return nil, err
	}
	var response MemorySearchResponse
	if err := c.postJSON(ctx, c.searchURL, input, &response); err != nil {
		return nil, err
	}
	if len(response.Candidates) > input.Limit {
		return nil, fmt.Errorf("%w: too many memory candidates", ErrMemoryRuntimeInvalidResponse)
	}
	for _, candidate := range response.Candidates {
		if err := validateMemorySearchCandidate(candidate); err != nil {
			return nil, err
		}
	}
	return &response, nil
}

// GetDetail 读取 Python 已按用户归属过滤的有限原始来源片段。
func (c *MemoryClient) GetDetail(
	ctx context.Context,
	input MemoryDetailRequest,
) (*MemoryDetailResponse, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}
	if !validMemoryUUID(input.UserID) || !validMemoryUUID(input.MemoryID) {
		return nil, fmt.Errorf("%w: invalid memory detail identifier", ErrMemoryRuntimeInvalidResponse)
	}
	var response MemoryDetailResponse
	if err := c.postJSON(ctx, c.detailURL, input, &response); err != nil {
		return nil, err
	}
	if err := validateMemoryDetailResponse(input, response); err != nil {
		return nil, err
	}
	return &response, nil
}

// Close 释放客户端持有的空闲 HTTP 连接。
func (c *MemoryClient) Close() {
	if c == nil || c.httpClient == nil {
		return
	}
	if transport, ok := c.httpClient.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}

func (c *MemoryClient) postJSON(
	ctx context.Context,
	endpoint string,
	input any,
	output any,
) error {
	if c == nil || c.httpClient == nil {
		return ErrRuntimeDisabled
	}
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode memory runtime request: %w", err)
	}
	if int64(len(body)) > c.maxRequestBytes {
		return fmt.Errorf("%w: memory request too large", ErrMemoryRuntimeInvalidResponse)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create memory runtime request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Starway-Internal-Token", c.sharedSecret)
	response, err := c.httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("memory runtime request failed: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, memoryMaxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%w: read memory response", ErrMemoryRuntimeInvalidResponse)
	}
	if len(responseBody) > memoryMaxResponseBytes {
		return fmt.Errorf("%w: memory response too large", ErrMemoryRuntimeInvalidResponse)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("memory runtime returned status %d", response.StatusCode)
	}
	decoder := json.NewDecoder(bytes.NewReader(responseBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("%w: decode memory response", ErrMemoryRuntimeInvalidResponse)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing memory response data", ErrMemoryRuntimeInvalidResponse)
	}
	return nil
}

func memoryEndpoint(baseURL *url.URL, path string) string {
	endpoint := *baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	return endpoint.String()
}

func validateMemorySearchRequest(input MemorySearchRequest) error {
	if !validMemoryUUID(input.UserID) ||
		utf8.RuneCountInString(input.Query) == 0 ||
		utf8.RuneCountInString(input.Query) > 2000 ||
		strings.TrimSpace(input.Query) == "" ||
		input.Limit < 1 || input.Limit > memorySearchMaxLimit {
		return fmt.Errorf("%w: invalid memory search input", ErrMemoryRuntimeInvalidResponse)
	}
	if (input.Subject != "" && (strings.TrimSpace(input.Subject) == "" || utf8.RuneCountInString(input.Subject) > 100)) ||
		(input.EducationStage != "" && (strings.TrimSpace(input.EducationStage) == "" || utf8.RuneCountInString(input.EducationStage) > 100)) ||
		(input.KnowledgePointKey != "" && (strings.TrimSpace(input.KnowledgePointKey) == "" || utf8.RuneCountInString(input.KnowledgePointKey) > 200)) {
		return fmt.Errorf("%w: invalid memory search filters", ErrMemoryRuntimeInvalidResponse)
	}
	if len(input.ExcludedSourceIDs) > memoryMaxExclusions || len(input.ExcludedRanges) > memoryMaxExclusions {
		return fmt.Errorf("%w: too many memory exclusions", ErrMemoryRuntimeInvalidResponse)
	}
	seenIDs := make(map[string]struct{}, len(input.ExcludedSourceIDs))
	for _, id := range input.ExcludedSourceIDs {
		if !validMemoryUUID(id) {
			return fmt.Errorf("%w: invalid excluded source identifier", ErrMemoryRuntimeInvalidResponse)
		}
		if _, exists := seenIDs[strings.ToLower(id)]; exists {
			return fmt.Errorf("%w: duplicate excluded source identifier", ErrMemoryRuntimeInvalidResponse)
		}
		seenIDs[strings.ToLower(id)] = struct{}{}
	}
	for _, excluded := range input.ExcludedRanges {
		if (excluded.ScopeType != "main" && excluded.ScopeType != "side") ||
			!validMemoryUUID(excluded.ScopeID) ||
			excluded.StartPosition < 1 || excluded.EndPosition < excluded.StartPosition {
			return fmt.Errorf("%w: invalid excluded memory range", ErrMemoryRuntimeInvalidResponse)
		}
	}
	return nil
}

func validateMemorySearchCandidate(candidate MemorySearchCandidate) error {
	if !validMemoryUUID(candidate.MemoryID) ||
		(candidate.MemoryType != "learning_event" && candidate.MemoryType != "context_summary_segment") ||
		strings.TrimSpace(candidate.Summary) == "" || utf8.RuneCountInString(candidate.Summary) > 4000 ||
		math.IsNaN(candidate.Relevance) || math.IsInf(candidate.Relevance, 0) ||
		candidate.Relevance < 0 || candidate.Relevance > 1 ||
		candidate.SourceType == "" || utf8.RuneCountInString(candidate.SourceType) > 50 ||
		candidate.OccurredAt.IsZero() {
		return fmt.Errorf("%w: invalid memory candidate", ErrMemoryRuntimeInvalidResponse)
	}
	if candidate.Confidence != nil &&
		(math.IsNaN(*candidate.Confidence) || math.IsInf(*candidate.Confidence, 0) || *candidate.Confidence < 0 || *candidate.Confidence > 1) {
		return fmt.Errorf("%w: invalid memory confidence", ErrMemoryRuntimeInvalidResponse)
	}
	for _, id := range []*string{candidate.SourceID, candidate.ConversationID, candidate.SourceAgentRunID} {
		if id != nil && !validMemoryUUID(*id) {
			return fmt.Errorf("%w: invalid memory candidate source identifier", ErrMemoryRuntimeInvalidResponse)
		}
	}
	if candidate.MemoryType == "context_summary_segment" {
		if candidate.ScopeType == nil || (*candidate.ScopeType != "main" && *candidate.ScopeType != "side") ||
			candidate.ScopeID == nil || !validMemoryUUID(*candidate.ScopeID) ||
			candidate.StartPosition == nil || candidate.EndPosition == nil ||
			*candidate.StartPosition < 1 || *candidate.EndPosition < *candidate.StartPosition {
			return fmt.Errorf("%w: invalid memory summary range", ErrMemoryRuntimeInvalidResponse)
		}
	} else if candidate.ScopeType != nil || candidate.ScopeID != nil ||
		candidate.StartPosition != nil || candidate.EndPosition != nil {
		return fmt.Errorf("%w: learning event has summary scope", ErrMemoryRuntimeInvalidResponse)
	}
	return nil
}

func validateMemoryDetailResponse(input MemoryDetailRequest, response MemoryDetailResponse) error {
	if !strings.EqualFold(input.MemoryID, response.MemoryID) ||
		!validMemoryUUID(response.MemoryID) ||
		(response.MemoryType != "learning_event" && response.MemoryType != "context_summary_segment") ||
		strings.TrimSpace(response.Summary) == "" || utf8.RuneCountInString(response.Summary) > 20_000 ||
		response.SourceType == "" || utf8.RuneCountInString(response.SourceType) > 50 ||
		len(response.Fragments) > memoryDetailMaxFragments {
		return fmt.Errorf("%w: invalid memory detail", ErrMemoryRuntimeInvalidResponse)
	}
	for _, id := range []*string{response.SourceID, response.ConversationID, response.SourceAgentRunID} {
		if id != nil && !validMemoryUUID(*id) {
			return fmt.Errorf("%w: invalid memory detail source identifier", ErrMemoryRuntimeInvalidResponse)
		}
	}
	if response.MemoryType == "context_summary_segment" {
		if response.ScopeType == nil || (*response.ScopeType != "main" && *response.ScopeType != "side") ||
			response.ScopeID == nil || !validMemoryUUID(*response.ScopeID) ||
			response.StartPosition == nil || response.EndPosition == nil ||
			*response.StartPosition < 1 || *response.EndPosition < *response.StartPosition {
			return fmt.Errorf("%w: invalid memory detail range", ErrMemoryRuntimeInvalidResponse)
		}
	} else if response.ScopeType != nil || response.ScopeID != nil ||
		response.StartPosition != nil || response.EndPosition != nil {
		return fmt.Errorf("%w: learning event has summary scope", ErrMemoryRuntimeInvalidResponse)
	}
	for _, fragment := range response.Fragments {
		if fragment.Position < 1 || utf8.RuneCountInString(fragment.UserContent) > 60_000 ||
			utf8.RuneCountInString(fragment.AssistantContent) > 60_000 ||
			strings.TrimSpace(fragment.UserContent) == "" || strings.TrimSpace(fragment.AssistantContent) == "" {
			return fmt.Errorf("%w: invalid memory source fragment", ErrMemoryRuntimeInvalidResponse)
		}
		if response.MemoryType == "context_summary_segment" &&
			(fragment.Position < *response.StartPosition || fragment.Position > *response.EndPosition) {
			return fmt.Errorf("%w: memory fragment outside summary range", ErrMemoryRuntimeInvalidResponse)
		}
	}
	return nil
}

func validMemoryUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

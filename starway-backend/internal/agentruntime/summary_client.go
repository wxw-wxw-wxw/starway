package agentruntime

import (
	"bytes"         // 缓冲有界的 JSON 请求和响应数据。
	"context"       // 让后台摘要请求可取消并受调用方超时控制。
	"encoding/json" // 编解码 Python 摘要候选契约。
	"errors"        // 区分 Runtime 未启用和摘要协议错误。
	"fmt"           // 构造不暴露模型响应正文的安全错误。
	"io"            // 限制 Python Runtime 响应体大小。
	"net"           // 为内部 Runtime 请求设置连接超时。
	"net/http"      // 调用内部摘要候选接口。
	"net/url"       // 在校验过的 Runtime 基地址上拼接端点。
	"strings"       // 校验摘要边界和非空摘要内容。
	"unicode/utf8"  // 按字符数校验摘要长度。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 使用集中校验后的 Python Runtime 配置。
)

const (
	contextSummaryCandidatePath       = "/internal/v1/context-summaries/candidate"
	contextSummaryMaxResponseBytes    = 256 * 1024
	contextSummaryMaxSourceCharacters = 60_000
	contextSummaryMaxOverviewSegments = 256
)

var ErrContextSummaryRuntimeInvalidResponse = errors.New("invalid context summary runtime response")

// ContextSummarySourceTurn 表示一轮已经成功持久化的摘要来源。
type ContextSummarySourceTurn struct {
	Position         int64  `json:"position"`
	UserContent      string `json:"user_content"`
	AssistantContent string `json:"assistant_content"`
	TokenUpperBound  int    `json:"token_upper_bound"`
}

// ContextSummarySegmentSource 表示总览摘要使用的一条历史分段摘要。
type ContextSummarySegmentSource struct {
	StartPosition     int64  `json:"start_position"`
	EndPosition       int64  `json:"end_position"`
	Content           string `json:"content"`
	SummaryTokenCount int    `json:"summary_token_count"`
}

// ContextSummaryCandidateRequest 固定 Python 只能摘要的来源范围和版本。
type ContextSummaryCandidateRequest struct {
	ScopeType        string                        `json:"scope_type"`
	SummaryType      string                        `json:"summary_type"`
	StartPosition    int64                         `json:"start_position"`
	EndPosition      int64                         `json:"end_position"`
	CoverageVersion  int64                         `json:"coverage_version"`
	SourceTurns      []ContextSummarySourceTurn    `json:"source_turns"`
	SegmentSummaries []ContextSummarySegmentSource `json:"segment_summaries"`
	PreviousOverview string                        `json:"previous_overview,omitempty"`
	Rebuild          bool                          `json:"rebuild"`
}

// ContextSummaryCandidate 是 Python 生成、Go 最终校验并持久化的摘要候选。
type ContextSummaryCandidate struct {
	SummaryType       string `json:"summary_type"`
	StartPosition     int64  `json:"start_position"`
	EndPosition       int64  `json:"end_position"`
	CoverageVersion   int64  `json:"coverage_version"`
	Content           string `json:"content"`
	SourceTokenCount  int    `json:"source_token_count"`
	SummaryTokenCount int    `json:"summary_token_count"`
}

// ContextSummaryClient 调用 Python Runtime 生成非持久化摘要候选。
type ContextSummaryClient struct {
	httpClient      *http.Client
	endpoint        string
	sharedSecret    string
	maxRequestBytes int64
}

// NewContextSummaryClient 根据已校验配置创建摘要 Runtime 客户端。
func NewContextSummaryClient(runtimeConfig config.AgentRuntimeConfig) (*ContextSummaryClient, error) {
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
		return nil, fmt.Errorf("%w: invalid runtime base URL", ErrContextSummaryRuntimeInvalidResponse)
	}
	if runtimeConfig.MaxRequestBytes <= 0 || runtimeConfig.ConnectTimeout <= 0 {
		return nil, fmt.Errorf("%w: invalid runtime request limits", ErrContextSummaryRuntimeInvalidResponse)
	}
	baseURL.Path = strings.TrimRight(baseURL.Path, "/") + contextSummaryCandidatePath
	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: runtimeConfig.ConnectTimeout}).DialContext,
	}
	return &ContextSummaryClient{
		httpClient:      &http.Client{Transport: transport},
		endpoint:        baseURL.String(),
		sharedSecret:    runtimeConfig.SharedSecret,
		maxRequestBytes: runtimeConfig.MaxRequestBytes,
	}, nil
}

// Generate 请求 Python 生成候选；调用方必须传入有界且可取消的上下文。
func (c *ContextSummaryClient) Generate(
	ctx context.Context,
	input ContextSummaryCandidateRequest,
) (*ContextSummaryCandidate, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}
	if err := validateContextSummaryCandidateRequest(input); err != nil {
		return nil, err
	}
	requestBody, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode context summary request: %w", err)
	}
	if int64(len(requestBody)) > c.maxRequestBytes {
		return nil, fmt.Errorf("%w: request too large", ErrContextSummaryRuntimeInvalidResponse)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(requestBody))
	if err != nil {
		return nil, fmt.Errorf("create context summary request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Starway-Internal-Token", c.sharedSecret)
	response, err := c.httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("context summary runtime request failed: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, contextSummaryMaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read response", ErrContextSummaryRuntimeInvalidResponse)
	}
	if len(responseBody) > contextSummaryMaxResponseBytes {
		return nil, fmt.Errorf("%w: response too large", ErrContextSummaryRuntimeInvalidResponse)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("context summary runtime returned status %d", response.StatusCode)
	}
	decoder := json.NewDecoder(bytes.NewReader(responseBody))
	decoder.DisallowUnknownFields()
	var candidate ContextSummaryCandidate
	if err := decoder.Decode(&candidate); err != nil {
		return nil, fmt.Errorf("%w: decode candidate", ErrContextSummaryRuntimeInvalidResponse)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing response data", ErrContextSummaryRuntimeInvalidResponse)
	}
	if err := validateContextSummaryCandidate(input, candidate); err != nil {
		return nil, err
	}
	return &candidate, nil
}

// Close 释放该客户端持有的空闲 HTTP 连接。
func (c *ContextSummaryClient) Close() {
	if c == nil || c.httpClient == nil {
		return
	}
	if transport, ok := c.httpClient.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}

func validateContextSummaryCandidateRequest(input ContextSummaryCandidateRequest) error {
	if (input.ScopeType != "main" && input.ScopeType != "side") ||
		(input.SummaryType != "segment" && input.SummaryType != "overview") ||
		input.StartPosition < 1 || input.EndPosition < input.StartPosition || input.CoverageVersion < 1 {
		return fmt.Errorf("%w: invalid source boundary", ErrContextSummaryRuntimeInvalidResponse)
	}
	if input.SummaryType == "segment" {
		if len(input.SourceTurns) == 0 || len(input.SourceTurns) > 10 || len(input.SegmentSummaries) != 0 {
			return fmt.Errorf("%w: invalid segment sources", ErrContextSummaryRuntimeInvalidResponse)
		}
		previousPosition := int64(0)
		tokenUpperBound := 0
		for _, turn := range input.SourceTurns {
			if turn.Position <= previousPosition || turn.Position < input.StartPosition || turn.Position > input.EndPosition ||
				turn.UserContent == "" || turn.AssistantContent == "" || turn.TokenUpperBound < 0 ||
				utf8.RuneCountInString(turn.UserContent) > contextSummaryMaxSourceCharacters ||
				utf8.RuneCountInString(turn.AssistantContent) > contextSummaryMaxSourceCharacters {
				return fmt.Errorf("%w: invalid segment source", ErrContextSummaryRuntimeInvalidResponse)
			}
			previousPosition = turn.Position
			tokenUpperBound += turn.TokenUpperBound
		}
		if len(input.SourceTurns) > 1 && tokenUpperBound > 12_000 {
			return fmt.Errorf("%w: segment source token limit exceeded", ErrContextSummaryRuntimeInvalidResponse)
		}
		if input.SourceTurns[0].Position != input.StartPosition || input.SourceTurns[len(input.SourceTurns)-1].Position != input.EndPosition {
			return fmt.Errorf("%w: segment range does not match sources", ErrContextSummaryRuntimeInvalidResponse)
		}
		return nil
	}
	if len(input.SourceTurns) != 0 || len(input.SegmentSummaries) == 0 || len(input.SegmentSummaries) > contextSummaryMaxOverviewSegments {
		return fmt.Errorf("%w: invalid overview sources", ErrContextSummaryRuntimeInvalidResponse)
	}
	previousEnd := int64(0)
	for _, segment := range input.SegmentSummaries {
		if segment.StartPosition <= previousEnd || segment.StartPosition < input.StartPosition || segment.EndPosition > input.EndPosition ||
			segment.EndPosition < segment.StartPosition || segment.Content == "" || segment.SummaryTokenCount < 0 {
			return fmt.Errorf("%w: invalid overview source", ErrContextSummaryRuntimeInvalidResponse)
		}
		if utf8.RuneCountInString(segment.Content) > contextSummaryMaxSourceCharacters {
			return fmt.Errorf("%w: overview source too large", ErrContextSummaryRuntimeInvalidResponse)
		}
		previousEnd = segment.EndPosition
	}
	return nil
}

func validateContextSummaryCandidate(input ContextSummaryCandidateRequest, candidate ContextSummaryCandidate) error {
	maxSummaryTokens := 600
	if input.SummaryType == "overview" {
		maxSummaryTokens = 1_200
	}
	if candidate.SummaryType != input.SummaryType || candidate.StartPosition != input.StartPosition ||
		candidate.EndPosition != input.EndPosition || candidate.CoverageVersion != input.CoverageVersion ||
		strings.TrimSpace(candidate.Content) == "" || candidate.SourceTokenCount < 0 || candidate.SummaryTokenCount < 1 ||
		candidate.SummaryTokenCount > maxSummaryTokens ||
		utf8.RuneCountInString(candidate.Content) > contextSummaryMaxSourceCharacters {
		return fmt.Errorf("%w: candidate does not match requested source", ErrContextSummaryRuntimeInvalidResponse)
	}
	return nil
}

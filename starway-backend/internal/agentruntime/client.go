package agentruntime

import (
	"bufio"         // 逐行读取 Runtime 返回的 NDJSON。
	"context"       // 传递请求取消和生命周期截止时间。
	"encoding/json" // 编码发送给 Runtime 的严格请求体。
	"errors"        // 判断 EOF、取消和客户端错误类型。
	"fmt"           // 构造不泄露响应正文的协议错误。
	"io"            // 识别流结束和读取错误。
	"mime"          // 校验 Runtime 响应的媒体类型。
	"net"           // 配置带连接超时的 HTTP 拨号器。
	"net/http"      // 调用内部 Python Runtime。
	"net/url"       // 在安全基地址上拼接流式接口路径。
	"strings"       // 处理 URL 路径、媒体类型和回答内容。
	"time"          // 管理无事件和连接级超时。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 使用集中校验后的 Runtime 配置。
)

const runtimeStreamPath = "/internal/v1/agent-runs/stream"

const runtimeHealthMaxResponseBytes = 64 * 1024

// Different processes can read slightly different wall clocks on the same host.
// This tolerance only bounds future checked_at values; it does not extend the
// readiness TTL, which is measured separately using Go's monotonic ObservedAt.
const dualPathMaxFutureClockSkew = time.Second

type runtimeHealthResponse struct {
	Service         string `json:"service"`
	ContractVersion string `json:"contract_version"`
	Status          string `json:"status"`
	Dependencies    struct {
		Database string `json:"database"`
		Model    string `json:"model"`
		Workflow string `json:"workflow"`
		RAG      string `json:"rag"`
	} `json:"dependencies"`
	DualPath json.RawMessage `json:"dual_path"`
}

type runtimeDualPathHealth struct {
	Status          string          `json:"status"`
	AssemblyVersion string          `json:"assembly_version"`
	CheckedAt       json.RawMessage `json:"checked_at"`
}

var (
	// ErrRuntimeDisabled 表示 Runtime 未配置，当前客户端不能调用。
	ErrRuntimeDisabled = errors.New("agent runtime disabled")

	// ErrRuntimeInvalidResponse 表示 Runtime 返回不符合内部协议。
	ErrRuntimeInvalidResponse = errors.New("invalid agent runtime response")

	// ErrRuntimeEventTooLarge 表示单条内部事件超过配置上限。
	ErrRuntimeEventTooLarge = errors.New("agent runtime event too large")

	// ErrRuntimeAnswerTooLarge 表示累计回答超过主线或旁路上限。
	ErrRuntimeAnswerTooLarge = errors.New("agent runtime answer too large")

	// ErrRuntimeNoEventTimeout 表示连续一段时间没有收到任何事件。
	ErrRuntimeNoEventTimeout = errors.New("agent runtime no event timeout")

	// ErrRuntimeMissingTerminal 表示流结束时没有收到终态事件。
	ErrRuntimeMissingTerminal = errors.New("agent runtime missing terminal event")

	// ErrRuntimeEventOrder 表示事件顺序或终态规则不合法。
	ErrRuntimeEventOrder = errors.New("agent runtime event order conflict")
)

// RuntimeError 表示 Python Runtime 主动返回的安全业务错误。
type RuntimeError struct {
	Code      string
	Message   string
	Retryable bool
}

// Error 返回不包含第三方原始响应的安全错误摘要。
func (e *RuntimeError) Error() string {
	return fmt.Sprintf(
		"agent runtime error: %s",
		e.Code,
	)
}

// Client 负责调用 Python Runtime 的内部流式接口。
type Client struct {
	httpClient *http.Client

	endpoint string

	healthEndpoint string

	sharedSecret string

	config config.AgentRuntimeConfig
}

// NewClient 根据已校验配置创建 Runtime 客户端。
func NewClient(
	runtimeConfig config.AgentRuntimeConfig,
) (*Client, error) {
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
		return nil, fmt.Errorf(
			"%w: invalid runtime base URL",
			ErrRuntimeInvalidResponse,
		)
	}

	healthURL := *baseURL
	healthURL.Path = strings.TrimRight(healthURL.Path, "/") + "/internal/v1/health"
	baseURL.Path = strings.TrimRight(baseURL.Path, "/") + runtimeStreamPath

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: runtimeConfig.ConnectTimeout,
		}).DialContext,
		ResponseHeaderTimeout: runtimeConfig.ResponseHeaderTimeout,
	}

	return &Client{
		httpClient: &http.Client{
			Transport: transport,
		},
		endpoint:       baseURL.String(),
		healthEndpoint: healthURL.String(),
		sharedSecret:   runtimeConfig.SharedSecret,
		config:         runtimeConfig,
	}, nil
}

// CheckHealth 探测并校验 Python Runtime 健康端点。
func (c *Client) CheckHealth(ctx context.Context) error {
	_, err := c.CheckHealthSnapshot(ctx)
	return err
}

// CheckHealthSnapshot probes the core health and independently parses optional
// dual-path metadata. Malformed optional metadata never disables legacy health.
func (c *Client) CheckHealthSnapshot(ctx context.Context) (*DualPathReadiness, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrRuntimeDisabled
	}

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		c.healthEndpoint,
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("create runtime health request: %w", err)
	}
	request.Header.Set("X-Starway-Internal-Token", c.sharedSecret)

	response, err := c.httpClient.Do(request)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) ||
			errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("agent runtime health request failed: %w", err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(
		io.LimitReader(
			response.Body,
			runtimeHealthMaxResponseBytes+1,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: read health response", ErrRuntimeInvalidResponse)
	}
	if int64(len(body)) > runtimeHealthMaxResponseBytes {
		return nil, fmt.Errorf("%w: health response too large", ErrRuntimeInvalidResponse)
	}

	var health runtimeHealthResponse
	if err := json.Unmarshal(body, &health); err != nil {
		return nil, fmt.Errorf("%w: decode health response", ErrRuntimeInvalidResponse)
	}
	if health.Service != "starway-agent-runtime" ||
		health.ContractVersion != ContractVersion ||
		(health.Status != "ok" && health.Status != "degraded") ||
		health.Dependencies.Database != "available" ||
		health.Dependencies.Model != "available" ||
		health.Dependencies.Workflow != "available" {
		return nil, fmt.Errorf("%w: health payload is not ready", ErrRuntimeInvalidResponse)
	}

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: health status %d", ErrRuntimeInvalidResponse, response.StatusCode)
	}
	return parseDualPathReadiness(health.DualPath), nil
}

func parseDualPathReadiness(raw json.RawMessage) *DualPathReadiness {
	return parseDualPathReadinessAt(raw, time.Now())
}

func parseDualPathReadinessAt(raw json.RawMessage, now time.Time) *DualPathReadiness {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var value runtimeDualPathHealth
	if err := json.Unmarshal(raw, &value); err != nil ||
		value.Status != "available" || value.AssemblyVersion == "" || len(value.CheckedAt) == 0 {
		return nil
	}
	var checkedText string
	if err := json.Unmarshal(value.CheckedAt, &checkedText); err != nil {
		return nil
	}
	checkedAt, err := time.Parse(time.RFC3339Nano, checkedText)
	if err != nil || checkedAt.Location() == nil || checkedAt.After(now.Add(dualPathMaxFutureClockSkew)) {
		return nil
	}
	return &DualPathReadiness{
		Status:          value.Status,
		AssemblyVersion: value.AssemblyVersion,
		CheckedAt:       checkedAt.UTC(),
	}
}

// Close 释放客户端连接池中的空闲连接。
func (c *Client) Close() {
	if c == nil || c.httpClient == nil {
		return
	}

	if transport, ok := c.httpClient.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}

// Stream 调用 Runtime 并按顺序把校验后的事件交给回调。
func (c *Client) Stream(
	ctx context.Context,
	request AgentRuntimeRequest,
	onEvent func(AgentRuntimeEvent) error,
) error {
	if c == nil || c.httpClient == nil {
		return ErrRuntimeDisabled
	}

	if err := request.Validate(); err != nil {
		return fmt.Errorf("invalid agent runtime request: %w", err)
	}

	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode agent runtime request: %w", err)
	}

	if int64(len(body)) > c.config.MaxRequestBytes {
		return fmt.Errorf("%w: request body", ErrRuntimeInvalidResponse)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	httpRequest, err := http.NewRequestWithContext(
		streamCtx,
		http.MethodPost,
		c.endpoint,
		strings.NewReader(string(body)),
	)
	if err != nil {
		return fmt.Errorf("create agent runtime request: %w", err)
	}

	httpRequest.Header.Set(
		"X-Starway-Internal-Token",
		c.sharedSecret,
	)
	httpRequest.Header.Set(
		"Content-Type",
		"application/json",
	)
	httpRequest.Header.Set(
		"Accept",
		"application/x-ndjson",
	)

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) ||
			errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ctx.Err()
		}

		return fmt.Errorf("agent runtime request failed: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf(
			"%w: unexpected HTTP status %d",
			ErrRuntimeInvalidResponse,
			response.StatusCode,
		)
	}

	mediaType, _, err := mime.ParseMediaType(
		response.Header.Get("Content-Type"),
	)
	if err != nil || mediaType != "application/x-ndjson" {
		return fmt.Errorf(
			"%w: unexpected media type",
			ErrRuntimeInvalidResponse,
		)
	}

	return c.consumeEvents(
		ctx,
		streamCtx,
		response.Body,
		request,
		onEvent,
	)
}

func (c *Client) consumeEvents(
	ctx context.Context,
	streamCtx context.Context,
	body io.Reader,
	request AgentRuntimeRequest,
	onEvent func(AgentRuntimeEvent) error,
) error {
	reader := bufio.NewReader(body)
	readResults := make(chan runtimeReadResult)

	go func() {
		for {
			line, err := readRuntimeLine(
				reader,
				c.config.MaxEventBytes,
			)
			if err != nil {
				select {
				case readResults <- runtimeReadResult{err: err}:
				case <-streamCtx.Done():
				}
				return
			}

			select {
			case readResults <- runtimeReadResult{line: line}:
			case <-streamCtx.Done():
				return
			}
		}
	}()

	timer := time.NewTimer(c.config.NoEventTimeout)
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(c.config.NoEventTimeout)
	}

	seenDelta := false
	seenTerminal := false
	seenVision := false
	visionStatus := AgentVisionStatus("")
	answerLength := 0
	lastStepSequence := 0
	var remoteError *RuntimeError

	// hasImages 表示本次请求是否携带图片：带图请求必须先收到恰好一条视觉
	// 事件才能进入回答阶段，纯文字请求一条都不允许出现。
	hasImages := len(request.Images) > 0

	// visionSettled 判断读图结论是否已经终结回答流程。非充分状态只把澄清
	// 问题或重传原因交给用户，其后不得再出现规划、提示或回答增量。
	visionSettled := func() bool {
		return visionStatus == AgentVisionStatusNeedsClarification ||
			visionStatus == AgentVisionStatusNeedsReupload
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-timer.C:
			return ErrRuntimeNoEventTimeout

		case result := <-readResults:
			if result.err != nil {
				if errors.Is(result.err, io.EOF) {
					if !seenTerminal {
						return ErrRuntimeMissingTerminal
					}

					if remoteError != nil {
						return remoteError
					}

					return nil
				}

				if errors.Is(result.err, ErrRuntimeEventTooLarge) {
					return ErrRuntimeEventTooLarge
				}

				if errors.Is(ctx.Err(), context.Canceled) ||
					errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return ctx.Err()
				}

				return fmt.Errorf("%w: read stream", ErrRuntimeInvalidResponse)
			}

			resetTimer()

			event, err := DecodeEvent(result.line)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrRuntimeInvalidResponse, err)
			}

			if event.RequestID != request.RequestID {
				return fmt.Errorf(
					"%w: request_id mismatch",
					ErrRuntimeInvalidResponse,
				)
			}

			// 按原始请求二次校验：宽松解码出来的 completed.output 必须与本次
			// 运行的模式相符，隐藏内容不能被错模式的运行消费；视觉事件还必须
			// 真的属于一次带图请求，并与请求里的图片逐项一致。状态机只补时序
			// 规则，结构校验一律复用请求级实现，不在客户端另写一份。
			if err := event.ValidateForRequest(request); err != nil {
				return fmt.Errorf(
					"%w: %v",
					ErrRuntimeInvalidResponse,
					err,
				)
			}

			if seenTerminal {
				return fmt.Errorf(
					"%w: event after terminal",
					ErrRuntimeEventOrder,
				)
			}

			switch event.Type {
			case AgentRuntimeEventProgress:
				if seenDelta {
					return fmt.Errorf(
						"%w: progress after delta",
						ErrRuntimeEventOrder,
					)
				}

				// 带图请求在视觉事件之前只允许读图自身的进度；规划、
				// 检索等后续阶段必须等读图结论落定。
				if hasImages && !seenVision &&
					event.Stage != AgentProgressStageAnalyzingImages {
					return fmt.Errorf(
						"%w: progress before vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				if visionSettled() {
					return fmt.Errorf(
						"%w: progress after settled vision",
						ErrRuntimeEventOrder,
					)
				}

			case AgentRuntimeEventNotice:
				if hasImages && !seenVision {
					return fmt.Errorf(
						"%w: notice before vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				if visionSettled() {
					return fmt.Errorf(
						"%w: notice after settled vision",
						ErrRuntimeEventOrder,
					)
				}

			case AgentRuntimeEventDelta:
				if request.isDualPath() {
					// 双路径主线的正式正文只在 completed 的主结果载荷里给出：
					// 客户端据此校验，绝不提前把候选正文交给回调。
					return fmt.Errorf(
						"%w: delta not allowed for dual_path runs",
						ErrRuntimeEventOrder,
					)
				}

				if hasImages && !seenVision {
					return fmt.Errorf(
						"%w: delta before vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				// 非充分结论必须零 delta：澄清与重传都要等用户下一步
				// 动作，模型不得先写一段回答再被业务丢弃。
				if visionSettled() {
					return fmt.Errorf(
						"%w: delta after settled vision",
						ErrRuntimeEventOrder,
					)
				}

				seenDelta = true
				answerLength += len([]rune(event.Content))
				if answerLength > maxAnswerLengthForMode(request.Mode) {
					return ErrRuntimeAnswerTooLarge
				}

			case AgentRuntimeEventVisionAnalysis:
				if seenVision {
					return fmt.Errorf(
						"%w: duplicate vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				// 视觉事件必须先把来源交代清楚，回答不得抢在它前面。
				//
				// 这是兜底分支：带图请求的 delta 在到达这里之前就已经被拒，
				// 只有绕过请求级校验的调用方才会走到。
				if seenDelta {
					return fmt.Errorf(
						"%w: vision analysis after delta",
						ErrRuntimeEventOrder,
					)
				}

				seenVision = true
				visionStatus = event.VisionAnalysis.Status

			case AgentRuntimeEventStep:
				// 视觉闸门先行：带图运行在读图结论落定之前不允许任何下游步骤。
				if hasImages && !seenVision {
					return fmt.Errorf(
						"%w: step before vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				if visionSettled() {
					return fmt.Errorf(
						"%w: step after settled vision",
						ErrRuntimeEventOrder,
					)
				}

				// 步骤编号是请求范围内稳定递增的事实编号：重复或乱序一律拒绝，
				// 不把第二次工作当成同一编号的重复上报。
				if event.Step.Sequence <= lastStepSequence {
					return fmt.Errorf(
						"%w: step sequence is not increasing",
						ErrRuntimeEventOrder,
					)
				}

				lastStepSequence = event.Step.Sequence

			case AgentRuntimeEventCompleted:
				// 带图运行必须先由一条视觉事件交代读图结论，成功路径
				// 缺了它就等于让回答失去可追溯的来源。
				if hasImages && !seenVision {
					return fmt.Errorf(
						"%w: completed before vision analysis",
						ErrRuntimeEventOrder,
					)
				}

				// 复习模式的可见文本是题目与公开反馈，隐藏结论放在结构化
				// 输出里，因此不要求 delta 累积出整段回答。
				//
				// 双路径主线的正式正文放在主结果载荷里：终帧必须给出主结果，
				// 唯一例外是"已收到匹配的非充分视觉结果"的视觉提前完成（零
				// 答案）；反之，非充分视觉结论之后不得再放行主结果。
				//
				// 非充分结论本来就该零 delta 收尾，允许没有回答文本。
				if request.isDualPath() {
					if event.Output != nil && visionSettled() {
						return fmt.Errorf(
							"%w: main_result after settled vision",
							ErrRuntimeEventOrder,
						)
					}

					if event.Output == nil && !visionSettled() {
						return fmt.Errorf(
							"%w: dual_path completed requires main_result",
							ErrRuntimeEventOrder,
						)
					}
				} else if !isReviewMode(request.Mode) && !visionSettled() &&
					(!seenDelta || answerLength == 0) {
					return fmt.Errorf(
						"%w: completed without answer",
						ErrRuntimeEventOrder,
					)
				}
				seenTerminal = true

			case AgentRuntimeEventError:
				// 技术错误在视觉事件前后都可以终止，不做先后要求。
				seenTerminal = true
				remoteError = &RuntimeError{
					Code:      event.Code,
					Message:   event.Message,
					Retryable: event.Retryable,
				}

			case AgentRuntimeEventHeartbeat:
			}

			if onEvent != nil {
				if err := onEvent(event); err != nil {
					return err
				}
			}
		}
	}
}

type runtimeReadResult struct {
	line []byte
	err  error
}

// maxAnswerLengthForMode 返回各模式允许累计的可见文本字符上限。
//
// 主线回答最长；旁路和复习的可见文本是追问或题目/公开反馈，上限更小。
func maxAnswerLengthForMode(mode AgentRunMode) int {
	switch mode {
	case AgentRunModeSide,
		AgentRunModeReviewGenerate,
		AgentRunModeReviewEvaluate:
		return MaxSideAnswerLength

	default:
		return MaxMainAnswerLength
	}
}

func readRuntimeLine(
	reader *bufio.Reader,
	maxBytes int64,
) ([]byte, error) {
	line := make([]byte, 0, 4096)

	for {
		fragment, err := reader.ReadSlice('\n')
		line = append(line, fragment...)
		if int64(len(line)) > maxBytes {
			return nil, ErrRuntimeEventTooLarge
		}

		switch err {
		case nil:
			line = bytesTrimLineEnding(line)
			if len(line) == 0 {
				continue
			}
			return line, nil

		case bufio.ErrBufferFull:
			continue

		case io.EOF:
			line = bytesTrimLineEnding(line)
			if len(line) == 0 {
				return nil, io.EOF
			}
			return line, nil

		default:
			return nil, err
		}
	}
}

func bytesTrimLineEnding(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line
}

package agentruntime

import (
	"context"           // 控制 Runtime 流的取消和测试生命周期。
	"encoding/json"     // 构造并检查内部请求和事件 JSON。
	"errors"            // 判断客户端返回的稳定错误类型。
	"fmt"               // 拼接测试用的 NDJSON 行。
	"io"                // 读取假 Runtime 收到的请求体。
	"net/http"          // 设置假 Runtime 的响应状态和请求头。
	"net/http/httptest" // 创建不依赖真实网络的 HTTP 服务。
	"reflect"           // 比较 JSON 往返后的请求结构。
	"strings"           // 构造超长文本和错误响应。
	"testing"           // 提供 Go 测试能力。
	"time"              // 设置短超时和事件截止时间。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 构造客户端所需的已校验配置。
)

func TestClient_Stream_Success(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	var receivedRequest AgentRuntimeRequest

	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		httpRequest *http.Request,
	) {
		if httpRequest.Method != http.MethodPost {
			t.Errorf("预期 POST，实际为 %s", httpRequest.Method)
		}
		if httpRequest.Header.Get("X-Starway-Internal-Token") !=
			"test-runtime-shared-secret-0123456789" {
			t.Error("内部鉴权头不正确")
		}
		if httpRequest.Header.Get("Content-Type") != "application/json" {
			t.Error("请求 Content-Type 不正确")
		}
		if httpRequest.Header.Get("Accept") != "application/x-ndjson" {
			t.Error("请求 Accept 不正确")
		}

		if err := json.NewDecoder(httpRequest.Body).Decode(&receivedRequest); err != nil {
			t.Errorf("请求体不是合法 JSON：%v", err)
		}

		writer.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		flusher, ok := writer.(http.Flusher)
		if !ok {
			t.Fatal("测试服务器不支持刷新")
		}

		for _, event := range []AgentRuntimeEvent{
			{
				Type:      AgentRuntimeEventProgress,
				RequestID: request.RequestID,
				Stage:     AgentProgressStagePlanning,
			},
			{
				Type:      AgentRuntimeEventNotice,
				RequestID: request.RequestID,
				Code:      "pin_drift",
			},
			{
				Type:      AgentRuntimeEventDelta,
				RequestID: request.RequestID,
				Content:   "这是回答。",
			},
			{
				Type:      AgentRuntimeEventHeartbeat,
				RequestID: request.RequestID,
			},
			{
				Type:      AgentRuntimeEventCompleted,
				RequestID: request.RequestID,
			},
		} {
			payload, err := json.Marshal(event)
			if err != nil {
				t.Errorf("编码事件失败：%v", err)
				return
			}
			writeRuntimeLineFragments(writer, flusher, append(payload, '\n'))
		}
	}))
	defer server.Close()

	client, err := NewClient(testRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	var received []AgentRuntimeEvent
	err = client.Stream(
		context.Background(),
		request,
		func(event AgentRuntimeEvent) error {
			received = append(received, event)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	receivedDeadline := receivedRequest.DeadlineAt
	expectedDeadline := request.DeadlineAt
	receivedRequest.DeadlineAt = time.Time{}
	request.DeadlineAt = time.Time{}
	if !reflect.DeepEqual(receivedRequest, request) ||
		!receivedDeadline.Equal(expectedDeadline) {
		t.Fatalf("Runtime 收到的请求不正确：%+v", receivedRequest)
	}
	if len(received) != 5 ||
		received[0].Type != AgentRuntimeEventProgress ||
		received[1].Type != AgentRuntimeEventNotice ||
		received[2].Type != AgentRuntimeEventDelta ||
		received[3].Type != AgentRuntimeEventHeartbeat ||
		received[4].Type != AgentRuntimeEventCompleted {
		t.Fatalf("收到的事件顺序不正确：%+v", received)
	}
}

func TestClient_Stream_RemoteError(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	server := newRuntimeEventServer(t, []AgentRuntimeEvent{
		{
			Type:      AgentRuntimeEventError,
			RequestID: request.RequestID,
			Code:      "model_unavailable",
			Message:   "模型暂时不可用",
			Retryable: true,
		},
	})
	defer server.Close()

	client, err := NewClient(testRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	var received AgentRuntimeEvent
	err = client.Stream(
		context.Background(),
		request,
		func(event AgentRuntimeEvent) error {
			received = event
			return nil
		},
	)
	var runtimeError *RuntimeError
	if !errors.As(err, &runtimeError) ||
		runtimeError.Code != "model_unavailable" ||
		!runtimeError.Retryable {
		t.Fatalf("预期 RuntimeError，实际为 %v", err)
	}
	if received.Type != AgentRuntimeEventError {
		t.Fatal("错误事件应先交给回调")
	}
}

func TestClient_Stream_RejectsHTTPAndMediaType(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)

	tests := []struct {
		name        string
		status      int
		contentType string
	}{
		{
			name:        "unexpected_status",
			status:      http.StatusBadGateway,
			contentType: "application/x-ndjson",
		},
		{
			name:        "unexpected_media_type",
			status:      http.StatusOK,
			contentType: "application/json",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(
				writer http.ResponseWriter,
				_ *http.Request,
			) {
				writer.Header().Set("Content-Type", test.contentType)
				writer.WriteHeader(test.status)
			}))
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(context.Background(), request, nil)
			if !errors.Is(err, ErrRuntimeInvalidResponse) {
				t.Fatalf("预期协议响应错误，实际为 %v", err)
			}
		})
	}
}

func TestClient_Stream_RejectsProtocolViolations(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)

	tests := []struct {
		name   string
		events []AgentRuntimeEvent
		want   error
	}{
		{
			name: "request_id_mismatch",
			events: []AgentRuntimeEvent{
				{
					Type:      AgentRuntimeEventDelta,
					RequestID: "another-request",
					Content:   "回答",
				},
			},
			want: ErrRuntimeInvalidResponse,
		},
		{
			name: "progress_after_delta",
			events: []AgentRuntimeEvent{
				{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "回答",
				},
				{
					Type:      AgentRuntimeEventProgress,
					RequestID: request.RequestID,
					Stage:     AgentProgressStagePlanning,
				},
			},
			want: ErrRuntimeEventOrder,
		},
		{
			name: "duplicate_terminal",
			events: []AgentRuntimeEvent{
				{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "回答",
				},
				{
					Type:      AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
				{
					Type: AgentRuntimeEventError, RequestID: request.RequestID,
					Code: "model_error", Message: "失败", Retryable: false,
				},
			},
			want: ErrRuntimeEventOrder,
		},
		{
			name: "notice_after_terminal",
			events: []AgentRuntimeEvent{
				{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "回答",
				},
				{
					Type:      AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
				{
					Type:      AgentRuntimeEventNotice,
					RequestID: request.RequestID,
					Code:      "pin_drift",
				},
			},
			want: ErrRuntimeEventOrder,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newRuntimeEventServer(t, test.events)
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(context.Background(), request, nil)
			if !errors.Is(err, test.want) {
				t.Fatalf("预期 %v，实际为 %v", test.want, err)
			}
		})
	}
}

func TestClient_Stream_RejectsMalformedEvents(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)

	tests := []struct {
		name string
		line string
	}{
		{
			name: "unknown_field",
			line: fmt.Sprintf(
				`{"type":"heartbeat","request_id":"%s","unexpected":true}`,
				request.RequestID,
			),
		},
		{
			name: "invalid_json",
			line: `{"type":"heartbeat"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newRuntimeRawEventServer(t, test.line)
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(context.Background(), request, nil)
			if !errors.Is(err, ErrRuntimeInvalidResponse) {
				t.Fatalf("预期非法事件响应，实际为 %v", err)
			}
		})
	}
}

func TestClient_Stream_RejectsLimitsAndMissingTerminal(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)

	t.Run("event_too_large", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = fmt.Fprintf(
				writer,
				`{"type":"delta","request_id":"%s","content":"%s"}`+"\n",
				request.RequestID,
				strings.Repeat("a", 300),
			)
		}))
		defer server.Close()

		client, err := NewClient(testRuntimeConfigWithEventLimit(server.URL, 256))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		err = client.Stream(context.Background(), request, nil)
		if !errors.Is(err, ErrRuntimeEventTooLarge) {
			t.Fatalf("预期事件超限，实际为 %v", err)
		}
	})

	t.Run("missing_terminal", func(t *testing.T) {
		server := newRuntimeEventServer(t, []AgentRuntimeEvent{
			{
				Type:      AgentRuntimeEventDelta,
				RequestID: request.RequestID,
				Content:   "未完成回答",
			},
		})
		defer server.Close()

		client, err := NewClient(testRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		err = client.Stream(context.Background(), request, nil)
		if !errors.Is(err, ErrRuntimeMissingTerminal) {
			t.Fatalf("预期缺少终态错误，实际为 %v", err)
		}
	})

	t.Run("answer_too_large", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.Header().Set("Content-Type", "application/x-ndjson")
			for range 13 {
				payload, _ := json.Marshal(AgentRuntimeEvent{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   strings.Repeat("a", MaxDeltaBytes),
				})
				_, _ = writer.Write(append(payload, '\n'))
			}
		}))
		defer server.Close()

		client, err := NewClient(testRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		err = client.Stream(context.Background(), request, nil)
		if !errors.Is(err, ErrRuntimeAnswerTooLarge) {
			t.Fatalf("预期回答超限，实际为 %v", err)
		}
	})
}

func TestClient_Stream_NoEventTimeoutAndCancel(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)

	t.Run("no_event_timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.Header().Set("Content-Type", "application/x-ndjson")
			writer.WriteHeader(http.StatusOK)
			writer.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}))
		defer server.Close()

		client, err := NewClient(testRuntimeConfigWithNoEventTimeout(server.URL, 20*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		err = client.Stream(context.Background(), request, nil)
		if !errors.Is(err, ErrRuntimeNoEventTimeout) {
			t.Fatalf("预期无事件超时，实际为 %v", err)
		}
	})

	t.Run("caller_cancel", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(
			writer http.ResponseWriter,
			httpRequest *http.Request,
		) {
			writer.Header().Set("Content-Type", "application/x-ndjson")
			writer.WriteHeader(http.StatusOK)
			writer.(http.Flusher).Flush()
			<-httpRequest.Context().Done()
		}))
		defer server.Close()

		client, err := NewClient(testRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			result <- client.Stream(ctx, request, nil)
		}()
		time.Sleep(20 * time.Millisecond)
		cancel()

		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("预期调用取消，实际为 %v", err)
		}
	})
}

func TestNewClient_Disabled(t *testing.T) {
	if _, err := NewClient(config.AgentRuntimeConfig{}); !errors.Is(err, ErrRuntimeDisabled) {
		t.Fatalf("预期 Runtime 禁用错误，实际为 %v", err)
	}
}

func TestClient_Stream_ValidatesCompletedOutputAgainstMode(t *testing.T) {
	generationOutput := func() *AgentRuntimeEventOutput {
		return &AgentRuntimeEventOutput{
			Kind: AgentRuntimeEventOutputReviewGeneration,
			Generation: &AgentRuntimeReviewGenerationOutput{
				Question:       "解方程 2x + 3 = 7。",
				StandardAnswer: "x = 2",
				GradingRules:   json.RawMessage(`{"steps":[]}`),
				Difficulty:     AgentRuntimeReviewDifficultyMedium,
			},
		}
	}

	evaluationOutput := func() *AgentRuntimeEventOutput {
		return &AgentRuntimeEventOutput{
			Kind: AgentRuntimeEventOutputReviewEvaluation,
			Evaluation: &AgentRuntimeReviewEvaluationOutput{
				Result:     AgentRuntimeReviewResultPassed,
				Confidence: 0.9,
				Feedback:   "解答完整。",
				Reason:     "步骤正确。",
			},
		}
	}

	tests := []struct {
		name    string
		mode    AgentRunMode
		output  *AgentRuntimeEventOutput
		delta   bool
		wantErr bool
	}{
		{
			name:   "review_generate_completes_with_output",
			mode:   AgentRunModeReviewGenerate,
			output: generationOutput(),
		},
		{
			name:   "review_evaluate_completes_with_output",
			mode:   AgentRunModeReviewEvaluate,
			output: evaluationOutput(),
		},
		{
			name:    "review_generate_with_evaluation_output",
			mode:    AgentRunModeReviewGenerate,
			output:  evaluationOutput(),
			wantErr: true,
		},
		{
			name:    "review_evaluate_with_generation_output",
			mode:    AgentRunModeReviewEvaluate,
			output:  generationOutput(),
			wantErr: true,
		},
		{
			name:    "review_generate_without_output",
			mode:    AgentRunModeReviewGenerate,
			wantErr: true,
		},
		{
			name:    "review_evaluate_without_output",
			mode:    AgentRunModeReviewEvaluate,
			wantErr: true,
		},
		{
			name:    "main_with_output",
			mode:    AgentRunModeMain,
			output:  generationOutput(),
			delta:   true,
			wantErr: true,
		},
		{
			name:    "side_with_output",
			mode:    AgentRunModeSide,
			output:  evaluationOutput(),
			delta:   true,
			wantErr: true,
		},
		{
			name:  "main_without_output",
			mode:  AgentRunModeMain,
			delta: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := validAgentRuntimeRequest(test.mode)
			if isReviewMode(test.mode) {
				request = validReviewRuntimeRequest(test.mode)
			}

			events := make([]AgentRuntimeEvent, 0, 2)
			if test.delta {
				events = append(events, AgentRuntimeEvent{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "回答片段",
				})
			}
			events = append(events, AgentRuntimeEvent{
				Type:      AgentRuntimeEventCompleted,
				RequestID: request.RequestID,
				Output:    test.output,
			})

			server := newRuntimeEventServer(t, events)
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(
				context.Background(),
				request,
				func(AgentRuntimeEvent) error { return nil },
			)

			if test.wantErr {
				if !errors.Is(err, ErrRuntimeInvalidResponse) {
					t.Fatalf("模式与输出不匹配时应拒绝：%v", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("合法复习事件流被拒绝：%v", err)
			}
		})
	}
}

func newRuntimeEventServer(
	t *testing.T,
	events []AgentRuntimeEvent,
) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		writer.Header().Set("Content-Type", "application/x-ndjson")
		for _, event := range events {
			payload, err := json.Marshal(event)
			if err != nil {
				t.Errorf("编码测试事件失败：%v", err)
				return
			}
			_, _ = writer.Write(append(payload, '\n'))
		}
	}))
}

func newRuntimeRawEventServer(
	t *testing.T,
	line string,
) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		writer.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprintln(writer, line)
	}))
}

func writeRuntimeLineFragments(
	writer http.ResponseWriter,
	flusher http.Flusher,
	line []byte,
) {
	for start := 0; start < len(line); {
		end := start + 3
		if end > len(line) {
			end = len(line)
		}
		_, _ = writer.Write(line[start:end])
		flusher.Flush()
		start = end
	}
}

// maxSizeImageRequest 构造一份带 64 KiB 边界复用候选的带图主线请求。
func maxSizeImageRequest(t *testing.T) AgentRuntimeRequest {
	t.Helper()

	baseline := analysisWithObservationText(
		t,
		MaxVisionObservationsPerImage,
	)
	target := MaxVisionAnalysisBytes -
		compactAnalysisSize(t, baseline) +
		MaxVisionObservationsPerImage

	analysis := analysisWithObservationText(t, target)
	if size := compactAnalysisSize(t, analysis); size !=
		MaxVisionAnalysisBytes {
		t.Fatalf("边界分析字节数错误：%d", size)
	}

	request := validImageRuntimeRequest()
	request.ReusableVisionAnalysis = &AgentRuntimeReusableVisionAnalysis{
		Analysis: analysis,
		Source: AgentRuntimeVisionSource{
			ModelName:                "deepseek-flash",
			PromptVersion:            "vision-v1",
			PersistenceSchemaVersion: "vision-schema-v1",
			Repaired:                 true,
		},
	}

	return request
}

// imageStreamEvents 写出一段合法的带图主线事件序列。
func imageStreamEvents(requestID string) []AgentRuntimeEvent {
	return []AgentRuntimeEvent{
		{
			Type:      AgentRuntimeEventProgress,
			RequestID: requestID,
			Stage:     AgentProgressStageAnalyzingImages,
		},
		{
			Type:      AgentRuntimeEventVisionAnalysis,
			RequestID: requestID,
			VisionAnalysis: analysisPointer(
				validVisionAnalysis(AgentVisionStatusSufficient),
			),
			VisionSource: &AgentRuntimeVisionSource{
				ModelName:                "deepseek-flash",
				PromptVersion:            "vision-v1",
				PersistenceSchemaVersion: "vision-schema-v1",
			},
		},
		{
			Type:      AgentRuntimeEventDelta,
			RequestID: requestID,
			Content:   "图上 AB 垂直于 CD。",
		},
		{
			Type:      AgentRuntimeEventCompleted,
			RequestID: requestID,
		},
	}
}

func TestClient_Stream_EncodesMaxSizeReusableCandidate(t *testing.T) {
	request := maxSizeImageRequest(t)

	expectedCandidate, err := json.Marshal(request.ReusableVisionAnalysis)
	if err != nil {
		t.Fatal(err)
	}

	received := make(chan string, 1)
	receivedBody := make(chan int, 1)

	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		httpRequest *http.Request,
	) {
		body, err := io.ReadAll(httpRequest.Body)
		if err != nil {
			t.Errorf("读取请求体失败：%v", err)
			return
		}

		receivedBody <- len(body)

		var envelope struct {
			Reusable json.RawMessage `json:"reusable_vision_analysis"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Errorf("请求体不是合法 JSON：%v", err)
			return
		}

		received <- string(envelope.Reusable)

		writer.Header().Set(
			"Content-Type",
			"application/x-ndjson; charset=utf-8",
		)

		for _, event := range imageStreamEvents(request.RequestID) {
			line, err := json.Marshal(event)
			if err != nil {
				t.Errorf("事件编码失败：%v", err)
				return
			}

			_, _ = writer.Write(append(line, '\n'))
		}

		if flusher, ok := writer.(http.Flusher); ok {
			flusher.Flush()
		}
	}))
	defer server.Close()

	client, err := NewClient(testRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	var answer strings.Builder
	if err := client.Stream(
		context.Background(),
		request,
		func(event AgentRuntimeEvent) error {
			answer.WriteString(event.Content)
			return nil
		},
	); err != nil {
		t.Fatal(err)
	}

	if got := <-received; got != string(expectedCandidate) {
		t.Fatalf("最大合法候选未能原样编码：长度 %d", len(got))
	}

	// 64 KiB 的分析必须能随请求一起装进 256 KiB 的请求上限。
	if size := <-receivedBody; size > 256*1024 {
		t.Fatalf("请求体超过配置上限：%d", size)
	}
}

func TestClient_Stream_FailsClosedWhenRequestLimitIsTooSmall(t *testing.T) {
	request := validImageRuntimeRequest()

	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		called <- struct{}{}
		writer.Header().Set("Content-Type", "application/x-ndjson")
	}))
	defer server.Close()

	runtimeConfig := testRuntimeConfig(server.URL)
	// 人为把请求上限压到最小：必须安全失败，不能截断请求、
	// 更不能退回“不带图片重新调用”的另一条路径。
	runtimeConfig.MaxRequestBytes = 64

	client, err := NewClient(runtimeConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	err = client.Stream(context.Background(), request, nil)
	if !errors.Is(err, ErrRuntimeInvalidResponse) {
		t.Fatalf("预期稳定协议错误，实际为 %v", err)
	}

	if strings.Contains(err.Error(), visionImageFetchURL) ||
		strings.Contains(err.Error(), "objects.test") {
		t.Fatalf("错误文本泄漏临时地址：%v", err)
	}

	select {
	case <-called:
		t.Fatal("请求超限时不应发出任何 HTTP 调用")
	default:
	}
}

func testRuntimeConfig(
	baseURL string,
) config.AgentRuntimeConfig {
	return testRuntimeConfigWithEventLimit(baseURL, 512*1024)
}

func testRuntimeConfigWithEventLimit(
	baseURL string,
	maxEventBytes int64,
) config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:               true,
		BaseURL:               baseURL,
		SharedSecret:          "test-runtime-shared-secret-0123456789",
		ConnectTimeout:        time.Second,
		ResponseHeaderTimeout: time.Second,
		NoEventTimeout:        200 * time.Millisecond,
		MainTotalTimeout:      2 * time.Second,
		SideTotalTimeout:      time.Second,
		CleanupTimeout:        time.Second,
		PendingStartTTL:       time.Minute,
		HealthCheckInterval:   time.Minute,
		HealthCheckTimeout:    time.Second,
		MaxRequestBytes:       256 * 1024,
		MaxEventBytes:         maxEventBytes,
	}
}

func testRuntimeConfigWithNoEventTimeout(
	baseURL string,
	noEventTimeout time.Duration,
) config.AgentRuntimeConfig {
	config := testRuntimeConfig(baseURL)
	config.NoEventTimeout = noEventTimeout
	return config
}

// imageAnalyzingImagesEvent 构造读图阶段的进度事件。
func imageAnalyzingImagesEvent(requestID string) AgentRuntimeEvent {
	return AgentRuntimeEvent{
		Type:      AgentRuntimeEventProgress,
		RequestID: requestID,
		Stage:     AgentProgressStageAnalyzingImages,
	}
}

// imageProgressEvent 构造读图之后的普通进度事件。
func imageProgressEvent(
	requestID string,
	stage AgentProgressStage,
) AgentRuntimeEvent {
	return AgentRuntimeEvent{
		Type:      AgentRuntimeEventProgress,
		RequestID: requestID,
		Stage:     stage,
	}
}

// imageVisionEvent 构造一条来源齐全的视觉事件。
//
// 分析里的图片编号与 ordinal 必须与 validImageRuntimeRequest 的图片逐项一致：
// 客户端会按请求级校验逐序比较，时序用例不能先被结构校验挡下来。
func imageVisionEvent(
	requestID string,
	status AgentVisionStatus,
) AgentRuntimeEvent {
	return AgentRuntimeEvent{
		Type:           AgentRuntimeEventVisionAnalysis,
		RequestID:      requestID,
		VisionAnalysis: analysisPointer(validVisionAnalysis(status)),
		VisionSource: &AgentRuntimeVisionSource{
			ModelName:                "deepseek-flash",
			PromptVersion:            "vision-v1",
			PersistenceSchemaVersion: "vision-schema-v1",
		},
	}
}

// imageDeltaEvent 构造一条带正文的回答增量事件。
func imageDeltaEvent(requestID string, content string) AgentRuntimeEvent {
	return AgentRuntimeEvent{
		Type:      AgentRuntimeEventDelta,
		RequestID: requestID,
		Content:   content,
	}
}

// runImageEventStream 用真实客户端跑一段带图主线事件流，返回 delta 次数与错误。
func runImageEventStream(
	t *testing.T,
	build func(requestID string) []AgentRuntimeEvent,
) (int, error) {
	t.Helper()

	request := validImageRuntimeRequest()

	server := newRuntimeEventServer(t, build(request.RequestID))
	defer server.Close()

	client, err := NewClient(testRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	deltas := 0
	err = client.Stream(
		context.Background(),
		request,
		func(event AgentRuntimeEvent) error {
			if event.Type == AgentRuntimeEventDelta {
				deltas++
			}

			return nil
		},
	)

	return deltas, err
}

// TestClient_Stream_AcceptsVisionEventOrder 覆盖带图主线的合法时序：读图进度、
// 视觉事件、其后的规划与回答，以及三种视觉结论各自的收尾方式。
func TestClient_Stream_AcceptsVisionEventOrder(t *testing.T) {
	tests := []struct {
		name             string
		build            func(requestID string) []AgentRuntimeEvent
		wantDeltas       int
		wantRuntimeError bool
	}{
		{
			name: "sufficient 走完整回答流程",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					imageProgressEvent(requestID, AgentProgressStagePlanning),
					imageDeltaEvent(requestID, "图上 AB 垂直于 CD。"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantDeltas: 1,
		},
		{
			name: "needs_clarification 零 delta 完成",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					imageVisionEvent(
						requestID,
						AgentVisionStatusNeedsClarification,
					),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
		},
		{
			name: "needs_reupload 零 delta 完成",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(
						requestID,
						AgentVisionStatusNeedsReupload,
					),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
		},
		{
			name: "心跳可以出现在任意非终态阶段",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					{Type: AgentRuntimeEventHeartbeat, RequestID: requestID},
					imageAnalyzingImagesEvent(requestID),
					{Type: AgentRuntimeEventHeartbeat, RequestID: requestID},
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					{Type: AgentRuntimeEventHeartbeat, RequestID: requestID},
					imageProgressEvent(
						requestID,
						AgentProgressStageCalculating,
					),
					imageDeltaEvent(requestID, "回答片段"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantDeltas: 1,
		},
		{
			name: "技术错误在视觉事件之前终止",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					{
						Type:      AgentRuntimeEventError,
						RequestID: requestID,
						Code:      "model_unavailable",
						Message:   "模型暂时不可用",
						Retryable: true,
					},
				}
			},
			wantRuntimeError: true,
		},
		{
			name: "技术错误在视觉事件之后终止",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					{
						Type:      AgentRuntimeEventError,
						RequestID: requestID,
						Code:      "model_unavailable",
						Message:   "模型暂时不可用",
						Retryable: true,
					},
				}
			},
			wantRuntimeError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deltas, err := runImageEventStream(t, test.build)

			if test.wantRuntimeError {
				var runtimeError *RuntimeError
				if !errors.As(err, &runtimeError) {
					t.Fatalf("预期 RuntimeError，实际为 %v", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("合法带图事件流被拒绝：%v", err)
			}

			if deltas != test.wantDeltas {
				t.Fatalf(
					"delta 次数 = %d，期望 %d",
					deltas,
					test.wantDeltas,
				)
			}
		})
	}
}

// TestClient_Stream_RejectsVisionEventOrder 覆盖带图主线的时序反例：重复视觉、
// 视觉缺失、回答事件抢在视觉之前，以及非充分结论之后继续走回答流程。
//
// 每个用例都断言命中的具体规则，而不是只看哨兵：只断言 ErrRuntimeEventOrder
// 的话，"completed 缺视觉"会被更早的规则顺带拒掉，看起来通过、其实没有验证
// 目标规则，等于空证明。
func TestClient_Stream_RejectsVisionEventOrder(t *testing.T) {
	tests := []struct {
		name       string
		build      func(requestID string) []AgentRuntimeEvent
		wantReason string
	}{
		{
			name: "重复视觉事件",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					imageDeltaEvent(requestID, "回答片段"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "duplicate vision analysis",
		},
		{
			name: "带图 completed 之前没有视觉事件",
			build: func(requestID string) []AgentRuntimeEvent {
				// 只有读图进度与心跳：中间不放任何会被更早规则拒掉的
				// 事件，命中的必须是"缺视觉"这一条。
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					{Type: AgentRuntimeEventHeartbeat, RequestID: requestID},
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "completed before vision analysis",
		},
		{
			name: "delta 抢在视觉事件之前",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					imageDeltaEvent(requestID, "回答片段"),
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "delta before vision analysis",
		},
		{
			name: "规划抢在视觉事件之前",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageProgressEvent(requestID, AgentProgressStagePlanning),
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					imageDeltaEvent(requestID, "回答片段"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "progress before vision analysis",
		},
		{
			name: "提示抢在视觉事件之前",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					{
						Type:      AgentRuntimeEventNotice,
						RequestID: requestID,
						Code:      "pin_drift",
					},
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					imageDeltaEvent(requestID, "回答片段"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "notice before vision analysis",
		},
		{
			name: "sufficient 之后没有 delta 就 completed",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageAnalyzingImagesEvent(requestID),
					imageVisionEvent(requestID, AgentVisionStatusSufficient),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "completed without answer",
		},
		{
			name: "needs_clarification 之后出现规划",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(
						requestID,
						AgentVisionStatusNeedsClarification,
					),
					imageProgressEvent(requestID, AgentProgressStagePlanning),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "progress after settled vision",
		},
		{
			name: "needs_reupload 之后出现提示",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(
						requestID,
						AgentVisionStatusNeedsReupload,
					),
					{
						Type:      AgentRuntimeEventNotice,
						RequestID: requestID,
						Code:      "pin_related",
					},
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "notice after settled vision",
		},
		{
			name: "needs_clarification 之后出现 delta",
			build: func(requestID string) []AgentRuntimeEvent {
				return []AgentRuntimeEvent{
					imageVisionEvent(
						requestID,
						AgentVisionStatusNeedsClarification,
					),
					imageDeltaEvent(requestID, "回答片段"),
					{
						Type:      AgentRuntimeEventCompleted,
						RequestID: requestID,
					},
				}
			},
			wantReason: "delta after settled vision",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := runImageEventStream(t, test.build)

			if !errors.Is(err, ErrRuntimeEventOrder) {
				t.Fatalf("预期 ErrRuntimeEventOrder，实际为 %v", err)
			}

			if !strings.Contains(err.Error(), test.wantReason) {
				t.Fatalf(
					"命中的规则不是 %q：%v",
					test.wantReason,
					err,
				)
			}
		})
	}
}

// TestClient_Stream_RejectsVisionEventsForTextOnlyRequest 验证纯文字请求继续
// 拒绝读图进度与视觉事件：请求级校验要求视觉事件真的属于一次带图请求，
// 时序状态机不复制这份结构校验。
func TestClient_Stream_RejectsVisionEventsForTextOnlyRequest(t *testing.T) {
	tests := []struct {
		name  string
		event func(requestID string) AgentRuntimeEvent
	}{
		{
			name:  "纯文字请求收到读图进度",
			event: imageAnalyzingImagesEvent,
		},
		{
			name: "纯文字请求收到视觉事件",
			event: func(requestID string) AgentRuntimeEvent {
				return imageVisionEvent(
					requestID,
					AgentVisionStatusSufficient,
				)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := validAgentRuntimeRequest(AgentRunModeMain)

			server := newRuntimeEventServer(t, []AgentRuntimeEvent{
				test.event(request.RequestID),
				{
					Type:      AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
			})
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(
				context.Background(),
				request,
				func(AgentRuntimeEvent) error { return nil },
			)

			if !errors.Is(err, ErrRuntimeInvalidResponse) {
				t.Fatalf("纯文字请求必须拒绝视觉事件：%v", err)
			}
		})
	}
}

package agentruntime

import (
	"context"           // 验证摘要请求的取消边界。
	"encoding/json"     // 检查发送给 Python Runtime 的摘要契约。
	"errors"            // 断言取消请求返回标准上下文错误。
	"fmt"               // 构造超出响应上限的测试内容。
	"net/http"          // 检查内部鉴权和构造模拟 Runtime 响应。
	"net/http/httptest" // 启动本地 HTTP 服务测试摘要客户端。
	"strings"           // 构造测试凭证、超长响应和来源内容。
	"testing"           // 运行摘要 Runtime 客户端测试。
	"time"              // 设置连接超时和取消测试等待上限。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 构造有效的 Runtime 客户端配置。
)

func testContextSummaryRequest() ContextSummaryCandidateRequest {
	return ContextSummaryCandidateRequest{
		ScopeType:       "main",
		SummaryType:     "segment",
		StartPosition:   1,
		EndPosition:     2,
		CoverageVersion: 99,
		SourceTurns: []ContextSummarySourceTurn{
			{Position: 1, UserContent: "问题一", AssistantContent: "回答一", TokenUpperBound: 20},
			{Position: 2, UserContent: "问题二", AssistantContent: "回答二", TokenUpperBound: 20},
		},
	}
}

func testContextSummaryCandidate() ContextSummaryCandidate {
	return ContextSummaryCandidate{
		SummaryType:       "segment",
		StartPosition:     1,
		EndPosition:       2,
		CoverageVersion:   99,
		Content:           "学生比较了速度与加速度。",
		SourceTokenCount:  40,
		SummaryTokenCount: 12,
	}
}

func testContextSummaryRuntimeConfig(baseURL string) config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:         true,
		BaseURL:         baseURL,
		SharedSecret:    strings.Repeat("s", 32),
		ConnectTimeout:  time.Second,
		MaxRequestBytes: 64 * 1024,
	}
}

func TestContextSummaryClient_Generate(t *testing.T) {
	requestBody := testContextSummaryRequest()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/runtime/internal/v1/context-summaries/candidate" {
			t.Fatalf("摘要端点路径不正确：%s", request.URL.Path)
		}
		if request.Method != http.MethodPost || request.Header.Get("Content-Type") != "application/json" {
			t.Fatal("摘要请求方法或 Content-Type 不正确")
		}
		if request.Header.Get("X-Starway-Internal-Token") != strings.Repeat("s", 32) {
			t.Fatal("摘要请求没有携带内部认证头")
		}
		var received ContextSummaryCandidateRequest
		if err := json.NewDecoder(request.Body).Decode(&received); err != nil {
			t.Fatalf("解码请求失败：%v", err)
		}
		if received.CoverageVersion != requestBody.CoverageVersion || received.SourceTurns[1].Position != 2 {
			t.Fatal("摘要请求来源范围或版本不正确")
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(testContextSummaryCandidate())
	}))
	defer server.Close()

	client, err := NewContextSummaryClient(testContextSummaryRuntimeConfig(server.URL + "/runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	candidate, err := client.Generate(context.Background(), requestBody)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Content != "学生比较了速度与加速度。" || candidate.CoverageVersion != 99 {
		t.Fatalf("候选摘要内容或覆盖版本不正确：%+v", candidate)
	}
}

func TestContextSummaryClient_GenerateRejectsUnsafeResponses(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "malformed JSON", body: `{"summary_type":`},
		{name: "unknown field", body: `{"unexpected":true}`},
		{name: "trailing JSON", body: `{} {}`},
		{name: "mismatched source boundary", body: `{"summary_type":"segment","start_position":1,"end_position":3,"coverage_version":99,"content":"摘要","source_token_count":40,"summary_token_count":12}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(testCase.body))
			}))
			defer server.Close()
			client, err := NewContextSummaryClient(testContextSummaryRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if _, err := client.Generate(context.Background(), testContextSummaryRequest()); !errors.Is(err, ErrContextSummaryRuntimeInvalidResponse) {
				t.Fatalf("预期摘要协议错误，实际为：%v", err)
			}
		})
	}
}

func TestContextSummaryClient_GenerateDoesNotExposeErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = writer.Write([]byte("model-key=secret-provider-detail"))
	}))
	defer server.Close()
	client, err := NewContextSummaryClient(testContextSummaryRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Generate(context.Background(), testContextSummaryRequest())
	if err == nil || strings.Contains(err.Error(), "secret-provider-detail") {
		t.Fatalf("响应正文不应泄露到错误：%v", err)
	}
}

func TestContextSummaryClient_GenerateRejectsOversizedRequestAndResponse(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("超限请求不应发到 Runtime")
		}))
		defer server.Close()
		config := testContextSummaryRuntimeConfig(server.URL)
		config.MaxRequestBytes = 1
		client, err := NewContextSummaryClient(config)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.Generate(context.Background(), testContextSummaryRequest()); !errors.Is(err, ErrContextSummaryRuntimeInvalidResponse) {
			t.Fatalf("预期请求超限错误，实际为：%v", err)
		}
	})

	t.Run("response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			_, _ = writer.Write([]byte(fmt.Sprintf(`{"oversized":"%s"}`, strings.Repeat("x", contextSummaryMaxResponseBytes))))
		}))
		defer server.Close()
		client, err := NewContextSummaryClient(testContextSummaryRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.Generate(context.Background(), testContextSummaryRequest()); !errors.Is(err, ErrContextSummaryRuntimeInvalidResponse) {
			t.Fatalf("预期响应超限错误，实际为：%v", err)
		}
	})
}

func TestContextSummaryClient_GenerateHonorsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond)
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, err := NewContextSummaryClient(testContextSummaryRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = client.Generate(ctx, testContextSummaryRequest())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("预期调用超时取消，实际为：%v", err)
	}
}

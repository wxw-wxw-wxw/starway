package agentruntime

import (
	"context"           // 验证可取消请求的客户端调用。
	"encoding/json"     // 检查请求契约并生成伪 Runtime 响应。
	"errors"            // 断言无效响应统一归类为协议错误。
	"fmt"               // 构造超限响应体。
	"net/http"          // 校验内部接口方法和认证头。
	"net/http/httptest" // 启动本地伪 Runtime 服务。
	"strings"           // 构造凭证、向量和错误响应内容。
	"testing"           // 运行记忆 Runtime 客户端测试。
	"time"              // 构造超时设置与候选时间。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 构造有效的 Runtime 客户端配置。
)

func testMemoryRuntimeConfig(baseURL string) config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:               true,
		BaseURL:               baseURL,
		SharedSecret:          strings.Repeat("s", 32),
		ConnectTimeout:        time.Second,
		ResponseHeaderTimeout: time.Second,
		MaxRequestBytes:       512 * 1024,
	}
}

func testMemoryVector() []float64 {
	return make([]float64, memoryEmbeddingDimensions)
}

func testMemoryCandidate() MemorySearchCandidate {
	confidence := 0.8
	sourceID := "30000000-0000-4000-8000-000000000001"
	conversationID := "20000000-0000-4000-8000-000000000001"
	return MemorySearchCandidate{
		MemoryID:       "10000000-0000-4000-8000-000000000001",
		MemoryType:     "learning_event",
		Summary:        "学生经常遗漏受力方向条件。",
		Relevance:      0.9,
		Confidence:     &confidence,
		SourceType:     "main",
		SourceID:       &sourceID,
		ConversationID: &conversationID,
		OccurredAt:     time.Date(2026, time.September, 13, 10, 0, 0, 0, time.UTC),
	}
}

func TestMemoryClient_EmbedDocuments(t *testing.T) {
	input := MemoryEmbeddingRequest{Texts: []string{"学习事件", "历史摘要"}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/runtime"+memoryEmbeddingPath {
			t.Fatalf("记忆向量端点路径错误：%s", request.URL.Path)
		}
		if request.Method != http.MethodPost || request.Header.Get("Content-Type") != "application/json" {
			t.Fatal("记忆向量请求方法或 Content-Type 不正确")
		}
		if request.Header.Get("X-Starway-Internal-Token") != strings.Repeat("s", 32) {
			t.Fatal("记忆向量请求没有携带内部认证头")
		}
		var received MemoryEmbeddingRequest
		if err := json.NewDecoder(request.Body).Decode(&received); err != nil {
			t.Fatalf("解码文档向量请求失败：%v", err)
		}
		if len(received.Texts) != 2 || received.Texts[0] != input.Texts[0] {
			t.Fatalf("文档向量请求内容不正确：%+v", received)
		}
		_ = json.NewEncoder(writer).Encode(MemoryEmbeddingResponse{
			Model:      memoryEmbeddingModel,
			Version:    memoryEmbeddingVersion,
			Dimensions: memoryEmbeddingDimensions,
			Vectors:    [][]float64{testMemoryVector(), testMemoryVector()},
		})
	}))
	defer server.Close()

	client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL + "/runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	response, err := client.EmbedDocuments(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if response.Model != memoryEmbeddingModel || response.Dimensions != memoryEmbeddingDimensions || len(response.Vectors) != 2 {
		t.Fatalf("文档向量响应元数据错误：model=%s dimensions=%d count=%d", response.Model, response.Dimensions, len(response.Vectors))
	}
}

func TestMemoryClient_EmbedDocumentsRejectsIncompatibleResponses(t *testing.T) {
	cases := []struct {
		name     string
		response MemoryEmbeddingResponse
	}{
		{
			name: "wrong model",
			response: MemoryEmbeddingResponse{
				Model: "text-embedding-v3", Version: memoryEmbeddingVersion,
				Dimensions: memoryEmbeddingDimensions, Vectors: [][]float64{testMemoryVector()},
			},
		},
		{
			name: "wrong metadata dimensions",
			response: MemoryEmbeddingResponse{
				Model: memoryEmbeddingModel, Version: memoryEmbeddingVersion,
				Dimensions: 768, Vectors: [][]float64{testMemoryVector()},
			},
		},
		{
			name: "wrong vector dimensions",
			response: MemoryEmbeddingResponse{
				Model: memoryEmbeddingModel, Version: memoryEmbeddingVersion,
				Dimensions: memoryEmbeddingDimensions, Vectors: [][]float64{make([]float64, 768)},
			},
		},
		{
			name: "wrong vector count",
			response: MemoryEmbeddingResponse{
				Model: memoryEmbeddingModel, Version: memoryEmbeddingVersion,
				Dimensions: memoryEmbeddingDimensions, Vectors: [][]float64{},
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(writer).Encode(testCase.response)
			}))
			defer server.Close()
			client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			_, err = client.EmbedDocuments(context.Background(), MemoryEmbeddingRequest{Texts: []string{"记忆"}})
			if !errors.Is(err, ErrMemoryRuntimeInvalidResponse) {
				t.Fatalf("预期向量契约错误，实际为：%v", err)
			}
		})
	}
}

func TestMemoryClient_SearchUsesDefaultAndValidatesResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/runtime"+memorySearchPath {
			t.Fatalf("记忆搜索端点路径错误：%s", request.URL.Path)
		}
		var received MemorySearchRequest
		if err := json.NewDecoder(request.Body).Decode(&received); err != nil {
			t.Fatalf("解码记忆搜索请求失败：%v", err)
		}
		if received.Limit != memorySearchDefaultLimit || received.UserID != "60000000-0000-4000-8000-000000000001" {
			t.Fatalf("默认搜索边界不正确：%+v", received)
		}
		_ = json.NewEncoder(writer).Encode(MemorySearchResponse{Candidates: []MemorySearchCandidate{testMemoryCandidate()}})
	}))
	defer server.Close()

	client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL + "/runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	response, err := client.Search(context.Background(), MemorySearchRequest{
		UserID: "60000000-0000-4000-8000-000000000001",
		Query:  "受力方向分析",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Candidates) != 1 || response.Candidates[0].MemoryType != "learning_event" {
		t.Fatalf("记忆搜索候选错误：%+v", response)
	}
}

func TestMemoryClient_SearchRejectsUnsafeRequestsAndResponses(t *testing.T) {
	t.Run("invalid request is not sent", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("无效请求不应发送到 Runtime")
		}))
		defer server.Close()
		client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, err = client.Search(context.Background(), MemorySearchRequest{UserID: "not-a-uuid", Query: "query"})
		if !errors.Is(err, ErrMemoryRuntimeInvalidResponse) {
			t.Fatalf("预期无效输入错误，实际为：%v", err)
		}
	})

	t.Run("malformed candidate", func(t *testing.T) {
		candidate := testMemoryCandidate()
		candidate.Relevance = 1.1
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(writer).Encode(MemorySearchResponse{Candidates: []MemorySearchCandidate{candidate}})
		}))
		defer server.Close()
		client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, err = client.Search(context.Background(), MemorySearchRequest{
			UserID: "60000000-0000-4000-8000-000000000001", Query: "query",
		})
		if !errors.Is(err, ErrMemoryRuntimeInvalidResponse) {
			t.Fatalf("预期候选契约错误，实际为：%v", err)
		}
	})
}

func TestMemoryClient_GetDetailChecksAuthorizedMemoryID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/runtime"+memoryDetailPath {
			t.Fatalf("记忆详情端点路径错误：%s", request.URL.Path)
		}
		response := MemoryDetailResponse{
			MemoryID:   "10000000-0000-4000-8000-000000000001",
			MemoryType: "learning_event",
			Summary:    "学生在受力方向上有过困惑。",
			SourceType: "main",
			Fragments: []MemorySourceFragment{{
				Position: 1, UserContent: "法向力朝哪里？", AssistantContent: "垂直于接触面。",
			}},
		}
		_ = json.NewEncoder(writer).Encode(response)
	}))
	defer server.Close()
	client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL + "/runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	response, err := client.GetDetail(context.Background(), MemoryDetailRequest{
		UserID:   "60000000-0000-4000-8000-000000000001",
		MemoryID: "10000000-0000-4000-8000-000000000001",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Fragments) != 1 || response.Fragments[0].Position != 1 {
		t.Fatalf("记忆来源片段解析错误：%+v", response)
	}
}

func TestMemoryClient_DoesNotExposeRuntimeErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = writer.Write([]byte("provider-key=do-not-leak"))
	}))
	defer server.Close()
	client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Search(context.Background(), MemorySearchRequest{
		UserID: "60000000-0000-4000-8000-000000000001", Query: "query",
	})
	if err == nil || strings.Contains(err.Error(), "do-not-leak") {
		t.Fatalf("Runtime 错误正文不应出现在客户端错误中：%v", err)
	}
}

func TestMemoryClient_RejectsOversizedResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(fmt.Sprintf(`{"oversized":"%s"}`, strings.Repeat("x", memoryMaxResponseBytes))))
	}))
	defer server.Close()
	client, err := NewMemoryClient(testMemoryRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Search(context.Background(), MemorySearchRequest{
		UserID: "60000000-0000-4000-8000-000000000001", Query: "query",
	})
	if !errors.Is(err, ErrMemoryRuntimeInvalidResponse) {
		t.Fatalf("预期超限响应错误，实际为：%v", err)
	}
}

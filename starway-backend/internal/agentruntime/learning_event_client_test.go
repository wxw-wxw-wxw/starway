package agentruntime

import (
	"context"           // 测试 Runtime 请求的取消和超时行为。
	"encoding/json"     // 检查 Go 发出的来源契约并构造响应。
	"errors"            // 判断协议错误是否映射到稳定错误。
	"net/http"          // 构造内部 Runtime 测试接口。
	"net/http/httptest" // 在本地启动可控 HTTP Runtime。
	"strings"           // 构造越界输入和响应。
	"testing"           // 定义 Runtime 客户端测试。
	"time"              // 构造最小 Runtime 请求超时。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 构造合法的 Runtime 客户端配置。
)

func TestLearningEventClientExtract(t *testing.T) {
	var received LearningEventExtractionRequest
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != learningEventExtractionPath {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
		if request.Header.Get("X-Starway-Internal-Token") != "test-secret" {
			t.Fatal("missing Runtime authentication token")
		}
		if err := json.NewDecoder(request.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(writer).Encode(LearningEventExtractionResponse{
			Source: received.Source,
			Candidates: []LearningEventCandidate{
				validLearningEventClientCandidate(),
			},
		})
	}))
	defer server.Close()

	client := newTestLearningEventClient(t, server.URL)
	defer client.Close()
	input := validLearningEventClientRequest()
	response, err := client.Extract(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if received.Source != input.Source || received.Question != input.Question {
		t.Fatalf("request source or question mismatch: %+v", received)
	}
	if len(response.Candidates) != 1 || response.Candidates[0].EvidenceDirection != "neutral" {
		t.Fatalf("unexpected extraction response: %+v", response)
	}
}

func TestLearningEventClientRejectsInvalidResponse(t *testing.T) {
	tests := []struct {
		name     string
		response func(LearningEventExtractionRequest) LearningEventExtractionResponse
	}{
		{
			name: "source changed",
			response: func(input LearningEventExtractionRequest) LearningEventExtractionResponse {
				result := LearningEventExtractionResponse{Source: input.Source}
				result.Source.UserID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				return result
			},
		},
		{
			name: "invalid direction",
			response: func(input LearningEventExtractionRequest) LearningEventExtractionResponse {
				return LearningEventExtractionResponse{
					Source: input.Source,
					Candidates: []LearningEventCandidate{{
						KnowledgePointKey:   "physics.kinematics",
						KnowledgePointLabel: "匀变速直线运动",
						EvidenceDirection:   "not_mastered",
						EvidenceStrength:    "high",
						Confidence:          0.9,
						Summary:             "无效方向",
					}},
				}
			},
		},
		{
			name: "too many candidates",
			response: func(input LearningEventExtractionRequest) LearningEventExtractionResponse {
				candidates := make([]LearningEventCandidate, learningEventExtractionMaxCandidates+1)
				for index := range candidates {
					candidates[index] = validLearningEventClientCandidate()
					candidates[index].KnowledgePointKey = strings.Repeat("x", index+1)
				}
				return LearningEventExtractionResponse{Source: input.Source, Candidates: candidates}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := validLearningEventClientRequest()
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(writer).Encode(test.response(input))
			}))
			defer server.Close()
			client := newTestLearningEventClient(t, server.URL)
			defer client.Close()
			if _, err := client.Extract(context.Background(), input); !errors.Is(err, ErrLearningEventRuntimeInvalidResponse) {
				t.Fatalf("预期拒绝无效响应，实际为：%v", err)
			}
		})
	}
}

func TestLearningEventClientRejectsInvalidRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("invalid request reached Runtime")
	}))
	defer server.Close()
	client := newTestLearningEventClient(t, server.URL)
	defer client.Close()

	input := validLearningEventClientRequest()
	input.Source.SourceID = "invalid"
	if _, err := client.Extract(context.Background(), input); !errors.Is(err, ErrLearningEventRuntimeInvalidResponse) {
		t.Fatalf("预期拒绝无效来源编号，实际为：%v", err)
	}

	input = validLearningEventClientRequest()
	input.Question = strings.Repeat("问题", 10_001)
	if _, err := client.Extract(context.Background(), input); !errors.Is(err, ErrLearningEventRuntimeInvalidResponse) {
		t.Fatalf("预期拒绝超长问题，实际为：%v", err)
	}
}

func TestLearningEventClientRequestCanBeCancelled(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_ = json.NewEncoder(writer).Encode(LearningEventExtractionResponse{
			Source: validLearningEventClientRequest().Source,
		})
	}))
	defer server.Close()
	defer close(release)
	client := newTestLearningEventClient(t, server.URL)
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := client.Extract(ctx, validLearningEventClientRequest())
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("Runtime request did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("预期请求取消，实际为：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消 Runtime 请求没有及时返回")
	}
}

func newTestLearningEventClient(t *testing.T, serverURL string) *LearningEventClient {
	t.Helper()
	client, err := NewLearningEventClient(config.AgentRuntimeConfig{
		Enabled:         true,
		BaseURL:         serverURL,
		SharedSecret:    "test-secret",
		ConnectTimeout:  time.Second,
		MaxRequestBytes: 1_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func validLearningEventClientRequest() LearningEventExtractionRequest {
	return LearningEventExtractionRequest{
		Source: LearningEventExtractionSource{
			UserID:         "11111111-1111-4111-8111-111111111111",
			ConversationID: "22222222-2222-4222-8222-222222222222",
			AgentRunID:     "33333333-3333-4333-8333-333333333333",
			SourceType:     "main",
			SourceID:       "44444444-4444-4444-8444-444444444444",
		},
		Subject:        stringPointer("物理"),
		EducationStage: stringPointer("高中"),
		Question:       "请解释匀变速直线运动。",
		Answer:         "速度随时间均匀变化的直线运动。",
	}
}

func validLearningEventClientCandidate() LearningEventCandidate {
	return LearningEventCandidate{
		KnowledgePointKey:   "physics.kinematics.uniform_acceleration",
		KnowledgePointLabel: "匀变速直线运动",
		EvidenceDirection:   "neutral",
		EvidenceStrength:    "low",
		Confidence:          0.65,
		Summary:             "学生询问匀变速直线运动的概念。",
	}
}

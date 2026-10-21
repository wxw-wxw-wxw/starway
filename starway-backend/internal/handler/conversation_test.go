package handler

import (
	"context"           // 实现会话业务测试替身接口。
	"encoding/json"     // 解析 JSON 响应。
	"errors"            // 构造未知内部错误。
	"net/http"          // 使用 HTTP 方法和状态码。
	"net/http/httptest" // 在内存中执行 HTTP 请求。
	"strings"           // 构造请求体并检查响应内容。
	"testing"           // 编写和运行自动化测试。
	"time"              // 构造固定响应时间。

	"github.com/gin-gonic/gin"         // 创建测试路由。
	"go.uber.org/zap"                  // 创建不输出日志的测试记录器。
	"go.uber.org/zap/zapcore"          // 声明测试日志的最低记录级别。
	"go.uber.org/zap/zaptest/observer" // 捕获日志条目，核对图片错误不写内部日志。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造会话和消息模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言准入失败映射。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造 Agent 运行结果和仓储错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 检查 Handler 传给业务层的参数。
)

const (
	conversationHandlerUserID = "11111111-1111-4111-8111-111111111111"

	conversationHandlerConversationID = "22222222-2222-4222-8222-222222222222"

	conversationHandlerRequestID = "request-001"
)

func TestConversationResponses_HasRetry(t *testing.T) {
	for _, hasRetry := range []bool{false, true} {
		responses := []any{
			newAgentRunResponse(&model.AgentRun{HasRetry: hasRetry}),
			newMessageHistoryRunFactsResponse(&repository.MessageHistoryRunFacts{HasRetry: hasRetry}),
		}
		for _, response := range responses {
			encoded, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			var actual bool
			if value, ok := fields["has_retry"]; !ok {
				t.Fatal("has_retry 必须显式返回，false 不得省略")
			} else if err := json.Unmarshal(value, &actual); err != nil || actual != hasRetry {
				t.Fatal("has_retry 应来自仓储读取事实")
			}
		}
	}
}

func TestConversationHandler_Create(
	t *testing.T,
) {
	now := time.Date(
		2026,
		time.September,
		7,
		10,
		0,
		0,
		0,
		time.UTC,
	)
	title := "高等数学"
	subject := "math"
	stage := "high"

	serviceFake := &conversationHandlerServiceFake{
		createFunc: func(
			ctx context.Context,
			userID string,
			input service.CreateConversationInput,
		) (*model.Conversation, error) {
			if userID != conversationHandlerUserID ||
				input.Title == nil ||
				*input.Title != title ||
				input.Subject == nil ||
				*input.Subject != subject ||
				input.EducationStage == nil ||
				*input.EducationStage != stage {
				t.Fatal("创建会话参数没有正确传给业务层")
			}

			return &model.Conversation{
				ID:             conversationHandlerConversationID,
				UserID:         userID,
				Title:          input.Title,
				Subject:        input.Subject,
				EducationStage: input.EducationStage,
				Version:        1,
				CreatedAt:      now,
				UpdatedAt:      now,
			}, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodPost,
		"/api/v1/conversations",
		"/api/v1/conversations",
		`{
			"title":"高等数学",
			"subject":"math",
			"education_stage":"high"
		}`,
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Create
		},
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"预期状态码 201，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response conversationResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.ID != conversationHandlerConversationID ||
		response.UserID != conversationHandlerUserID ||
		response.Version != 1 {
		t.Fatalf("创建会话响应不正确：%+v", response)
	}
}

func TestConversationHandler_ListAndGet(
	t *testing.T,
) {
	now := time.Date(
		2026,
		time.September,
		7,
		11,
		0,
		0,
		0,
		time.UTC,
	)
	title := "物理复习"

	conversation := model.Conversation{
		ID:        conversationHandlerConversationID,
		UserID:    conversationHandlerUserID,
		Title:     &title,
		Version:   2,
		CreatedAt: now,
		UpdatedAt: now,
	}

	t.Run("list", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			listFunc: func(
				ctx context.Context,
				userID string,
				limit int,
				offset int,
			) (*service.ConversationPage, error) {
				if userID != conversationHandlerUserID ||
					limit != 5 ||
					offset != 10 {
					t.Fatal("会话分页参数没有正确传给业务层")
				}

				return &service.ConversationPage{
					Items:   []model.Conversation{conversation},
					Limit:   5,
					Offset:  10,
					Total:   16,
					HasMore: true,
				}, nil
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodGet,
			"/api/v1/conversations",
			"/api/v1/conversations?limit=5&offset=10",
			"",
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.List
			},
		)

		if recorder.Code != http.StatusOK {
			t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
		}

		var response conversationListResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}

		if len(response.Items) != 1 ||
			response.Total != 16 ||
			!response.HasMore ||
			response.Limit != 5 ||
			response.Offset != 10 {
			t.Fatalf("会话列表响应不正确：%+v", response)
		}
	})

	t.Run("get", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			getFunc: func(
				ctx context.Context,
				userID string,
				conversationID string,
			) (*model.Conversation, error) {
				if userID != conversationHandlerUserID ||
					conversationID != conversationHandlerConversationID {
					t.Fatal("会话查询参数没有正确传给业务层")
				}

				return &conversation, nil
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodGet,
			"/api/v1/conversations/:conversation_id",
			"/api/v1/conversations/"+conversationHandlerConversationID,
			"",
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Get
			},
		)

		if recorder.Code != http.StatusOK {
			t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
		}
	})
}

func TestConversationHandler_Delete(
	t *testing.T,
) {
	deletedAt := time.Date(
		2026,
		time.September,
		7,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	serviceFake := &conversationHandlerServiceFake{
		deleteFunc: func(
			ctx context.Context,
			userID string,
			conversationID string,
			expectedVersion int,
		) (*model.Conversation, error) {
			if userID != conversationHandlerUserID ||
				conversationID != conversationHandlerConversationID ||
				expectedVersion != 3 {
				t.Fatal("删除会话参数没有正确传给业务层")
			}

			return &model.Conversation{
				ID:        conversationID,
				UserID:    userID,
				Version:   4,
				CreatedAt: deletedAt,
				UpdatedAt: deletedAt,
				DeletedAt: &deletedAt,
			}, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodDelete,
		"/api/v1/conversations/:conversation_id",
		"/api/v1/conversations/"+conversationHandlerConversationID,
		`{"expected_version":3}`,
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Delete
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response conversationResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.Version != 4 ||
		response.DeletedAt == nil {
		t.Fatalf("删除会话响应不正确：%+v", response)
	}
}

func TestConversationHandler_AskAndGetRun(
	t *testing.T,
) {
	now := time.Date(
		2026,
		time.September,
		7,
		13,
		0,
		0,
		0,
		time.UTC,
	)
	turn := newConversationHandlerTurn(now)

	t.Run("ask", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			askFunc: func(
				ctx context.Context,
				userID string,
				conversationID string,
				input service.AskConversationInput,
			) (*repository.AgentRunTurn, error) {
				if userID != conversationHandlerUserID ||
					conversationID != conversationHandlerConversationID ||
					input.RequestID != conversationHandlerRequestID ||
					input.Content != "请解释牛顿第二定律" ||
					input.MemorySearchMode != model.AgentRunMemorySearchModeAuto {
					t.Fatal("提问参数没有正确传给业务层")
				}

				return turn, nil
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodPost,
			"/api/v1/conversations/:conversation_id/messages",
			"/api/v1/conversations/"+
				conversationHandlerConversationID+
				"/messages",
			`{
			"request_id":"request-001",
			"memory_search_mode":"auto",
			"content":"请解释牛顿第二定律"
			}`,
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Ask
			},
		)

		if recorder.Code != http.StatusAccepted {
			t.Fatalf(
				"预期状态码 202，实际为 %d：%s",
				recorder.Code,
				recorder.Body.String(),
			)
		}

		if strings.Contains(
			recorder.Body.String(),
			"private provider error",
		) {
			t.Fatal("响应泄露了内部 Agent 错误详情")
		}

		var response agentRunTurnResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}

		if response.Run.RequestID != conversationHandlerRequestID ||
			response.Run.MemorySearchMode != model.AgentRunMemorySearchModeAuto ||
			response.UserMessage.Content != "请解释牛顿第二定律" ||
			response.AssistantMessage.Status != model.MessageStatusPending {
			t.Fatalf("提问响应不正确：%+v", response)
		}
	})

	t.Run("ask_active_run_conflict", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			askFunc: func(
				ctx context.Context,
				userID string,
				conversationID string,
				input service.AskConversationInput,
			) (*repository.AgentRunTurn, error) {
				if userID != conversationHandlerUserID ||
					conversationID != conversationHandlerConversationID ||
					input.RequestID != conversationHandlerRequestID ||
					input.Content != "请解释牛顿第二定律" ||
					input.MemorySearchMode != model.AgentRunMemorySearchModeAuto {
					t.Fatal("提问参数没有正确传给业务层")
				}

				return nil, repository.ErrAgentRunActiveConflict
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodPost,
			"/api/v1/conversations/:conversation_id/messages",
			"/api/v1/conversations/"+
				conversationHandlerConversationID+
				"/messages",
			`{
				"request_id":"request-001",
				"memory_search_mode":"auto",
				"content":"请解释牛顿第二定律"
				}`,
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Ask
			},
		)

		if recorder.Code != http.StatusConflict {
			t.Fatalf(
				"活跃主线运行冲突不应落到 500 internal_error，实际为 %d：%s",
				recorder.Code,
				recorder.Body.String(),
			)
		}

		var response errorResponse
		if err := json.Unmarshal(
			recorder.Body.Bytes(),
			&response,
		); err != nil {
			t.Fatal(err)
		}

		if response.Code != "conversation_has_active_run" {
			t.Fatalf(
				"预期错误码 conversation_has_active_run，实际为 %s",
				response.Code,
			)
		}

		if response.Message !=
			"同一会话已有进行中的 AI 回答，请等待结束后再提问" {
			t.Fatalf(
				"活跃主线运行冲突提示不正确：%s",
				response.Message,
			)
		}

		if strings.Contains(
			recorder.Body.String(),
			"idx_agent_runs_conversation_mode_active_unique",
		) {
			t.Fatal("响应泄露了数据库唯一索引名")
		}

		if strings.Contains(
			recorder.Body.String(),
			"agent run active conflict",
		) {
			t.Fatal("响应泄露了仓储内部错误文本")
		}
	})

	t.Run("get_run", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			getRunFunc: func(
				ctx context.Context,
				userID string,
				requestID string,
			) (*repository.AgentRunTurn, error) {
				if userID != conversationHandlerUserID ||
					requestID != conversationHandlerRequestID {
					t.Fatal("运行状态查询参数没有正确传给业务层")
				}

				return turn, nil
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodGet,
			"/api/v1/agent-runs/:request_id",
			"/api/v1/agent-runs/"+conversationHandlerRequestID,
			"",
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.GetRun
			},
		)

		if recorder.Code != http.StatusOK {
			t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
		}
	})
}

func TestConversationHandler_Retry(t *testing.T) {
	now := time.Date(
		2026,
		time.September,
		7,
		15,
		0,
		0,
		0,
		time.UTC,
	)
	turn := newConversationHandlerTurn(now)

	t.Run("success", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			retryFunc: func(
				ctx context.Context,
				userID string,
				parentRequestID string,
				input service.RetryAgentRunInput,
			) (*repository.AgentRunTurn, error) {
				if userID != conversationHandlerUserID ||
					parentRequestID != conversationHandlerRequestID ||
					input.RequestID != "retry-request" {
					t.Fatal("重试参数没有正确传给业务层")
				}
				return turn, nil
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodPost,
			"/api/v1/agent-runs/:request_id/retries",
			"/api/v1/agent-runs/"+conversationHandlerRequestID+"/retries",
			`{"request_id":"retry-request"}`,
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			},
		)

		if recorder.Code != http.StatusAccepted {
			t.Fatalf("预期状态码 202，实际为 %d：%s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		recorder := performConversationHandlerRequest(
			t,
			&conversationHandlerServiceFake{},
			http.MethodPost,
			"/api/v1/agent-runs/:request_id/retries",
			"/api/v1/agent-runs/"+conversationHandlerRequestID+"/retries",
			`{`,
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			},
		)

		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("非法重试请求预期状态码 400，实际为 %d", recorder.Code)
		}
	})

	t.Run("not_retryable", func(t *testing.T) {
		serviceFake := &conversationHandlerServiceFake{
			retryFunc: func(
				ctx context.Context,
				userID string,
				parentRequestID string,
				input service.RetryAgentRunInput,
			) (*repository.AgentRunTurn, error) {
				return nil, repository.ErrAgentRunRetryNotAllowed
			},
		}

		recorder := performConversationHandlerRequest(
			t,
			serviceFake,
			http.MethodPost,
			"/api/v1/agent-runs/:request_id/retries",
			"/api/v1/agent-runs/"+conversationHandlerRequestID+"/retries",
			`{"request_id":"retry-request"}`,
			true,
			func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			},
		)

		var response errorResponse
		if recorder.Code != http.StatusConflict ||
			json.Unmarshal(recorder.Body.Bytes(), &response) != nil ||
			response.Code != "agent_run_not_retryable" {
			t.Fatalf("不可重试错误响应不正确：%d %s", recorder.Code, recorder.Body.String())
		}
	})
}

func TestConversationHandler_ListMessages(
	t *testing.T,
) {
	now := time.Date(
		2026,
		time.September,
		7,
		14,
		0,
		0,
		0,
		time.UTC,
	)

	serviceFake := &conversationHandlerServiceFake{
		listMessagesFunc: func(
			ctx context.Context,
			userID string,
			conversationID string,
			limit int,
			offset int,
		) (*service.ConversationMessagePage, error) {
			if userID != conversationHandlerUserID ||
				conversationID != conversationHandlerConversationID ||
				limit != 20 ||
				offset != 2 {
				t.Fatal("消息分页参数没有正确传给业务层")
			}

			return &service.ConversationMessagePage{
				Items: []repository.MessageHistoryItem{
					{
						Message: model.Message{
							ID:             "message-id",
							ConversationID: conversationID,
							SequenceNumber: 3,
							Role:           model.MessageRoleUser,
							Content:        "测试问题",
							Status:         model.MessageStatusCompleted,
							Version:        1,
							CreatedAt:      now,
							UpdatedAt:      now,
						},
						Images: []repository.MessageHistoryImage{
							{
								ID:               "image-id",
								Ordinal:          1,
								OriginalFilename: "question.png",
								MIMEType:         "image/png",
								SizeBytes:        12345,
								Width:            1280,
								Height:           720,
								Availability:     repository.MessageImageAvailabilityAvailable,
							},
						},
						VisionAnalysis: []byte(
							`{"status":"sufficient","combined_problem_text":"a<b"}`,
						),
					},
				},
				Limit:   20,
				Offset:  2,
				Total:   4,
				HasMore: true,
			}, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+
			conversationHandlerConversationID+
			"/messages?limit=20&offset=2",
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.ListMessages
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
	}

	var response conversationMessageListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if len(response.Items) != 1 ||
		response.Total != 4 ||
		!response.HasMore ||
		len(response.Items[0].Images) != 1 ||
		response.Items[0].Images[0].Ordinal != 1 ||
		response.Items[0].Images[0].Availability !=
			repository.MessageImageAvailabilityAvailable {
		t.Fatalf("消息列表响应不正确：%+v", response)
	}

	// 视觉分析必须是 JSON 对象，不能被双重编码成字符串；`<` 这类字符编码后
	// 仍必须解码回原值。
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}

	var rawItems []map[string]json.RawMessage
	if err := json.Unmarshal(
		envelope["items"],
		&rawItems,
	); err != nil {
		t.Fatal(err)
	}

	var analysis map[string]any
	if err := json.Unmarshal(
		rawItems[0]["vision_analysis"],
		&analysis,
	); err != nil {
		t.Fatalf("vision_analysis 必须是 JSON 对象：%v", err)
	}

	if analysis["status"] != "sufficient" ||
		analysis["combined_problem_text"] != "a<b" {
		t.Fatalf("vision_analysis 内容不正确：%+v", analysis)
	}
}

func TestConversationHandler_ListMessagesPlainTextShape(
	t *testing.T,
) {
	now := time.Date(
		2026,
		time.September,
		7,
		14,
		0,
		0,
		0,
		time.UTC,
	)

	serviceFake := &conversationHandlerServiceFake{
		listMessagesFunc: func(
			ctx context.Context,
			userID string,
			conversationID string,
			limit int,
			offset int,
		) (*service.ConversationMessagePage, error) {
			return &service.ConversationMessagePage{
				Items: []repository.MessageHistoryItem{
					{
						Message: model.Message{
							ID:             "user-message",
							ConversationID: conversationID,
							SequenceNumber: 1,
							Role:           model.MessageRoleUser,
							Content:        "纯文字问题",
							Status:         model.MessageStatusCompleted,
							Version:        1,
							CreatedAt:      now,
							UpdatedAt:      now,
						},
					},
					{
						Message: model.Message{
							ID:             "assistant-message",
							ConversationID: conversationID,
							SequenceNumber: 2,
							Role:           model.MessageRoleAssistant,
							Content:        "纯文字回答",
							Status:         model.MessageStatusCompleted,
							Version:        1,
							CreatedAt:      now,
							UpdatedAt:      now,
						},
						// 仓储层不会给助手消息装配这些字段；这里故意写入，
						// 证明处理器本身也不会把它们发给客户端。
						Images: []repository.MessageHistoryImage{
							{ID: "image-id", Ordinal: 1},
						},
						VisionAnalysis: []byte(`{"status":"sufficient"}`),
					},
				},
				Limit:   20,
				Offset:  0,
				Total:   2,
				HasMore: false,
			}, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+
			conversationHandlerConversationID+
			"/messages?limit=20&offset=0",
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.ListMessages
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("预期状态码 200，实际为 %d", recorder.Code)
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}

	var rawItems []map[string]json.RawMessage
	if err := json.Unmarshal(
		envelope["items"],
		&rawItems,
	); err != nil {
		t.Fatal(err)
	}

	if len(rawItems) != 2 {
		t.Fatalf("消息数量不正确：%d", len(rawItems))
	}

	for index, rawItem := range rawItems {
		if _, ok := rawItem["images"]; ok {
			t.Fatalf("纯文字消息 %d 不应出现 images 字段", index)
		}
		if _, ok := rawItem["vision_analysis"]; ok {
			t.Fatalf("纯文字消息 %d 不应出现 vision_analysis 字段", index)
		}
	}

	for _, required := range []string{
		"id",
		"conversation_id",
		"sequence_number",
		"role",
		"content",
		"status",
		"version",
		"created_at",
		"updated_at",
	} {
		if _, ok := rawItems[0][required]; !ok {
			t.Fatalf("旧消息字段 %s 缺失", required)
		}
	}
}

func TestConversationHandler_ListMessagesAnalysisConflict(
	t *testing.T,
) {
	serviceFake := &conversationHandlerServiceFake{
		listMessagesFunc: func(
			ctx context.Context,
			userID string,
			conversationID string,
			limit int,
			offset int,
		) (*service.ConversationMessagePage, error) {
			return nil, repository.ErrMessageHistoryAnalysisConflict
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+
			conversationHandlerConversationID+
			"/messages?limit=20&offset=0",
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.ListMessages
		},
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("预期状态码 500，实际为 %d", recorder.Code)
	}

	if strings.Contains(
		recorder.Body.String(),
		"analysis",
	) {
		t.Fatal("内部冲突细节不得出现在响应中")
	}
}

func TestConversationHandler_InvalidRequests(
	t *testing.T,
) {
	tests := []struct {
		name string

		method string

		route string

		target string

		body string

		action func(*ConversationHandler) gin.HandlerFunc
	}{
		{
			name:   "invalid_create_json",
			method: http.MethodPost,
			route:  "/api/v1/conversations",
			target: "/api/v1/conversations",
			body:   `{`,
			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Create
			},
		},
		{
			name:   "delete_without_version",
			method: http.MethodDelete,
			route:  "/api/v1/conversations/:conversation_id",
			target: "/api/v1/conversations/" +
				conversationHandlerConversationID,
			body: `{}`,
			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Delete
			},
		},
		{
			name:   "invalid_ask_json",
			method: http.MethodPost,
			route: "/api/v1/conversations/" +
				":conversation_id/messages",
			target: "/api/v1/conversations/" +
				conversationHandlerConversationID +
				"/messages",
			body: `{`,
			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Ask
			},
		},
		{
			name:   "invalid_list_pagination",
			method: http.MethodGet,
			route:  "/api/v1/conversations",
			target: "/api/v1/conversations?limit=wrong",
			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.List
			},
		},
	}

	for _, test := range tests {
		test := test

		t.Run(test.name, func(t *testing.T) {
			recorder := performConversationHandlerRequest(
				t,
				&conversationHandlerServiceFake{},
				test.method,
				test.route,
				test.target,
				test.body,
				true,
				test.action,
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"预期状态码 400，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}
		})
	}
}

func TestConversationHandler_MissingContext(
	t *testing.T,
) {
	recorder := performConversationHandlerRequest(
		t,
		&conversationHandlerServiceFake{},
		http.MethodPost,
		"/api/v1/conversations",
		"/api/v1/conversations",
		`{}`,
		false,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Create
		},
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"预期状态码 500，实际为 %d",
			recorder.Code,
		)
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.Code != "missing_context" {
		t.Fatalf("错误码不正确：%s", response.Code)
	}
}

func TestConversationHandler_ErrorMapping(
	t *testing.T,
) {
	tests := []struct {
		name string

		err error

		status int

		code string

		// message 只在需要区分共用同一错误码的分支时断言。
		message string
	}{
		{
			name:   "invalid_conversation_id",
			err:    service.ErrInvalidConversationID,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_id",
		},
		{
			name:   "invalid_metadata",
			err:    service.ErrInvalidConversationTitle,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_metadata",
		},
		{
			name:   "invalid_subject",
			err:    service.ErrInvalidConversationSubject,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_metadata",
		},
		{
			name:   "invalid_education_stage",
			err:    service.ErrInvalidConversationEducationStage,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_metadata",
		},
		{
			name:   "invalid_pagination",
			err:    service.ErrInvalidConversationPagination,
			status: http.StatusBadRequest,
			code:   "invalid_pagination",
		},
		{
			name:   "invalid_version",
			err:    service.ErrInvalidConversationVersion,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_version",
		},
		{
			name:   "invalid_request_id",
			err:    service.ErrInvalidAgentRequestID,
			status: http.StatusBadRequest,
			code:   "invalid_agent_request_id",
		},
		{
			name:   "invalid_message",
			err:    service.ErrInvalidConversationMessage,
			status: http.StatusBadRequest,
			code:   "invalid_conversation_message",
		},
		{
			name:   "invalid_memory_search_mode",
			err:    service.ErrInvalidMemorySearchMode,
			status: http.StatusBadRequest,
			code:   "invalid_memory_search_mode",
		},
		{
			name:   "forbidden",
			err:    service.ErrAIConversationForbidden,
			status: http.StatusForbidden,
			code:   "ai_conversation_forbidden",
		},
		{
			name:   "disabled",
			err:    service.ErrUserDisabled,
			status: http.StatusForbidden,
			code:   "user_disabled",
		},
		{
			name:   "user_not_found",
			err:    repository.ErrUserNotFound,
			status: http.StatusNotFound,
			code:   "user_not_found",
		},
		{
			name:   "conversation_not_found",
			err:    repository.ErrConversationNotFound,
			status: http.StatusNotFound,
			code:   "conversation_not_found",
		},
		{
			name:   "run_not_found",
			err:    repository.ErrAgentRunNotFound,
			status: http.StatusNotFound,
			code:   "agent_run_not_found",
		},
		{
			name:   "conversation_conflict",
			err:    repository.ErrConversationUpdateConflict,
			status: http.StatusConflict,
			code:   "conversation_update_conflict",
		},
		{
			name:   "conversation_active_run",
			err:    repository.ErrConversationActiveRunConflict,
			status: http.StatusConflict,
			code:   "conversation_has_active_run",

			// 删除会话的提示必须与提问冲突区分开。
			message: "会话仍有进行中的 AI 运行，请等待结束后再删除",
		},
		{
			name:    "ask_active_run_conflict",
			err:     repository.ErrAgentRunActiveConflict,
			status:  http.StatusConflict,
			code:    "conversation_has_active_run",
			message: "同一会话已有进行中的 AI 回答，请等待结束后再提问",
		},
		{
			name:   "request_conflict",
			err:    repository.ErrAgentRunRequestConflict,
			status: http.StatusConflict,
			code:   "agent_request_conflict",
		},
		{
			name:   "internal",
			err:    errors.New("database failed"),
			status: http.StatusInternalServerError,
			code:   "internal_error",
		},
	}

	for _, test := range tests {
		test := test

		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)

			handler := NewConversationHandler(
				&conversationHandlerServiceFake{},
				zap.NewNop(),
			)

			handler.writeConversationError(
				c,
				conversationHandlerUserID,
				conversationHandlerConversationID,
				test.err,
			)

			if recorder.Code != test.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d",
					test.status,
					recorder.Code,
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != test.code {
				t.Fatalf(
					"预期错误码 %s，实际为 %s",
					test.code,
					response.Code,
				)
			}

			if test.message != "" &&
				response.Message != test.message {

				t.Fatalf(
					"预期消息 %s，实际为 %s",
					test.message,
					response.Message,
				)
			}
		})
	}
}

type conversationHandlerServiceFake struct {
	createFunc func(
		context.Context,
		string,
		service.CreateConversationInput,
	) (*model.Conversation, error)

	getFunc func(
		context.Context,
		string,
		string,
	) (*model.Conversation, error)

	listFunc func(
		context.Context,
		string,
		int,
		int,
	) (*service.ConversationPage, error)

	deleteFunc func(
		context.Context,
		string,
		string,
		int,
	) (*model.Conversation, error)

	askFunc func(
		context.Context,
		string,
		string,
		service.AskConversationInput,
	) (*repository.AgentRunTurn, error)

	listMessagesFunc func(
		context.Context,
		string,
		string,
		int,
		int,
	) (*service.ConversationMessagePage, error)

	getRunFunc func(
		context.Context,
		string,
		string,
	) (*repository.AgentRunTurn, error)

	retryFunc func(
		context.Context,
		string,
		string,
		service.RetryAgentRunInput,
	) (*repository.AgentRunTurn, error)
}

func (f *conversationHandlerServiceFake) CreateConversation(
	ctx context.Context,
	userID string,
	input service.CreateConversationInput,
) (*model.Conversation, error) {
	if f.createFunc == nil {
		panic("unexpected CreateConversation call")
	}

	return f.createFunc(ctx, userID, input)
}

func (f *conversationHandlerServiceFake) GetConversation(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.Conversation, error) {
	if f.getFunc == nil {
		panic("unexpected GetConversation call")
	}

	return f.getFunc(ctx, userID, conversationID)
}

func (f *conversationHandlerServiceFake) ListConversations(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) (*service.ConversationPage, error) {
	if f.listFunc == nil {
		panic("unexpected ListConversations call")
	}

	return f.listFunc(ctx, userID, limit, offset)
}

func (f *conversationHandlerServiceFake) DeleteConversation(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) (*model.Conversation, error) {
	if f.deleteFunc == nil {
		panic("unexpected DeleteConversation call")
	}

	return f.deleteFunc(
		ctx,
		userID,
		conversationID,
		expectedVersion,
	)
}

func (f *conversationHandlerServiceFake) AskConversation(
	ctx context.Context,
	userID string,
	conversationID string,
	input service.AskConversationInput,
) (*repository.AgentRunTurn, error) {
	if f.askFunc == nil {
		panic("unexpected AskConversation call")
	}

	return f.askFunc(ctx, userID, conversationID, input)
}

func (f *conversationHandlerServiceFake) ListMessages(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
	offset int,
) (*service.ConversationMessagePage, error) {
	if f.listMessagesFunc == nil {
		panic("unexpected ListMessages call")
	}

	return f.listMessagesFunc(
		ctx,
		userID,
		conversationID,
		limit,
		offset,
	)
}

func (f *conversationHandlerServiceFake) GetAgentRun(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.AgentRunTurn, error) {
	if f.getRunFunc == nil {
		panic("unexpected GetAgentRun call")
	}

	return f.getRunFunc(ctx, userID, requestID)
}

func (f *conversationHandlerServiceFake) RetryAgentRun(
	ctx context.Context,
	userID string,
	parentRequestID string,
	input service.RetryAgentRunInput,
) (*repository.AgentRunTurn, error) {
	if f.retryFunc == nil {
		panic("unexpected RetryAgentRun call")
	}

	return f.retryFunc(ctx, userID, parentRequestID, input)
}

func performConversationHandlerRequest(
	t *testing.T,
	serviceFake ConversationService,
	method string,
	route string,
	target string,
	body string,
	withUser bool,
	action func(*ConversationHandler) gin.HandlerFunc,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	handler := NewConversationHandler(
		serviceFake,
		zap.NewNop(),
	)

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if withUser {
			c.Set(
				middleware.ContextUserID,
				conversationHandlerUserID,
			)
		}

		c.Next()
	})
	engine.Handle(method, route, action(handler))

	request := httptest.NewRequest(
		method,
		target,
		strings.NewReader(body),
	)
	if body != "" {
		request.Header.Set(
			"Content-Type",
			"application/json",
		)
	}

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

func newConversationHandlerTurn(
	now time.Time,
) *repository.AgentRunTurn {
	userMessageID := "user-message-id"
	assistantMessageID := "assistant-message-id"
	errorCode := "provider_unavailable"
	internalErrorMessage := "private provider error"

	return &repository.AgentRunTurn{
		UserMessage: model.Message{
			ID:             userMessageID,
			ConversationID: conversationHandlerConversationID,
			SequenceNumber: 1,
			Role:           model.MessageRoleUser,
			Content:        "请解释牛顿第二定律",
			Status:         model.MessageStatusCompleted,
			Version:        1,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		AssistantMessage: model.Message{
			ID:             assistantMessageID,
			ConversationID: conversationHandlerConversationID,
			SequenceNumber: 2,
			Role:           model.MessageRoleAssistant,
			Content:        "",
			Status:         model.MessageStatusPending,
			Version:        1,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		Run: model.AgentRun{
			ID:                 "agent-run-id",
			ConversationID:     conversationHandlerConversationID,
			Mode:               model.AgentRunModeMain,
			MemorySearchMode:   model.AgentRunMemorySearchModeAuto,
			UserMessageID:      &userMessageID,
			AssistantMessageID: &assistantMessageID,
			RequestID:          conversationHandlerRequestID,
			Status:             model.AgentRunStatusPending,
			ErrorCode:          &errorCode,
			ErrorMessage:       &internalErrorMessage,
			Version:            1,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
	}
}

// TestConversationHandler_RateLimitResponses 确认主线提问与主线主动重试把 AI 准入
// 失败映射成 429/503：既不落进 500，也不改写原有业务错误的映射。
func TestConversationHandler_RateLimitResponses(t *testing.T) {
	testCases := []struct {
		name string

		entry string

		err error

		expectedStatus int

		expectedCode string

		expectedRetryAfter string
	}{
		{
			name: "主线提问额度耗尽",

			entry: "ask",

			err: ratelimit.NewRateLimitedError(30),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "30",
		},
		{
			name: "主线提问限流不可用",

			entry: "ask",

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
		{
			name: "主线重试额度耗尽",

			entry: "retry",

			err: ratelimit.NewRateLimitedError(7),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: "rate_limited",

			expectedRetryAfter: "7",
		},
		{
			name: "主线重试限流不可用",

			entry: "retry",

			err: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "rate_limit_unavailable",
		},
		{
			name: "重试业务冲突仍按原样映射",

			entry: "retry",

			err: repository.ErrAgentRunRetryNotAllowed,

			expectedStatus: http.StatusConflict,

			expectedCode: "agent_run_not_retryable",
		},
		{
			name: "父运行不可见仍按原样映射",

			entry: "retry",

			err: repository.ErrAgentRunNotFound,

			expectedStatus: http.StatusNotFound,

			expectedCode: "agent_run_not_found",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			askErr := error(nil)
			retryErr := error(nil)
			if testCase.entry == "ask" {
				askErr = testCase.err
			} else {
				retryErr = testCase.err
			}

			serviceFake := &conversationHandlerServiceFake{
				askFunc: func(
					ctx context.Context,
					userID string,
					conversationID string,
					input service.AskConversationInput,
				) (*repository.AgentRunTurn, error) {
					return nil, askErr
				},

				retryFunc: func(
					ctx context.Context,
					userID string,
					parentRequestID string,
					input service.RetryAgentRunInput,
				) (*repository.AgentRunTurn, error) {
					return nil, retryErr
				},
			}

			route := "/api/v1/agent-runs/:request_id/retries"
			path := "/api/v1/agent-runs/" + conversationHandlerRequestID + "/retries"
			body := `{"request_id":"retry-request"}`
			handlerSelector := func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			}
			if testCase.entry == "ask" {
				route = "/api/v1/conversations/:conversation_id/messages"
				path = "/api/v1/conversations/" +
					conversationHandlerConversationID +
					"/messages"
				body = `{"request_id":"ask-request","content":"请解释准入顺序"}`
				handlerSelector = func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.Ask
				}
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				http.MethodPost,
				route,
				path,
				body,
				true,
				handlerSelector,
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d：%s",
					recorder.Code,
					testCase.expectedStatus,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != testCase.expectedCode {
				t.Fatalf("错误码 = %q，期望 %q", response.Code, testCase.expectedCode)
			}
			if recorder.Header().Get("Retry-After") != testCase.expectedRetryAfter {
				t.Fatalf(
					"Retry-After = %q，期望 %q",
					recorder.Header().Get("Retry-After"),
					testCase.expectedRetryAfter,
				)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 任务 7：主线提问与重试的图片 HTTP 语义。
// ---------------------------------------------------------------------------

// conversationHandlerImageIDPrefix 是夹具图片编号的前 35 位，加一位数字即得
// 规范 UUID 文本（版本 4、变体 8）。
const conversationHandlerImageIDPrefix = "55555555-5555-4555-8555-55555555555"

// conversationHandlerRetryRoute 是主动重试路由。
const conversationHandlerRetryRoute = "/api/v1/agent-runs/:request_id/retry"

// conversationHandlerParentRequestID 是重试用例的父运行编号。
const conversationHandlerParentRequestID = "request-parent"

// conversationHandlerImageID 返回第 index 张夹具图片的编号。
func conversationHandlerImageID(index int) string {
	return conversationHandlerImageIDPrefix + string(rune('0'+index))
}

// conversationHandlerImageAllowedKeys 是安全图片响应允许出现的全部字段。
var conversationHandlerImageAllowedKeys = map[string]bool{
	"id":                true,
	"ordinal":           true,
	"original_filename": true,
	"mime_type":         true,
	"size_bytes":        true,
	"width":             true,
	"height":            true,
}

// conversationHandlerImageForbiddenKeys 是不允许出现在运行响应里的字段名。
//
// 只收运行响应里本来就不存在的名字：status 与 version 是消息和运行的合法
// 字段，不能整篇禁止；图片对象上是否混入额外字段由逐字段集合断言负责。
var conversationHandlerImageForbiddenKeys = []string{
	"user_id",
	"upload_request_id",
	"object_key",
	"sha256",
	"last_effective_bound_at",
	"expires_at",
	"delete_after",
	"delete_reason",
	"cleanup_attempt_count",
	"cleanup_lease_until",
	"next_cleanup_at",
	"deleted_at",
	"preview_url",
	"read_url",
	"url",
	"etag",
}

// conversationHandlerImageLeakMarker 返回第 index 张夹具图片在内部字段上的
// 标记值：内部字段一旦被序列化，响应正文里就会出现这些标记。
func conversationHandlerImageLeakMarker(
	field string,
	index int,
) string {
	return "leak-" + field + "-" + string(rune('0'+index))
}

// conversationHandlerImageTurn 返回带指定数量图片的主线运行结果。
//
// 每张图片的敏感字段都填入了可搜索的标记值，安全响应一旦复用模型或图片
// 管理接口的结构，正文里就会出现这些标记。
func conversationHandlerImageTurn(
	now time.Time,
	imageCount int,
) *repository.AgentRunTurn {
	turn := newConversationHandlerTurn(now)

	for index := 0; index < imageCount; index++ {
		objectKey := conversationHandlerImageLeakMarker(
			"object-key",
			index,
		)
		deleteReason := conversationHandlerImageLeakMarker(
			"delete-reason",
			index,
		)
		deleteAfter := now.Add(time.Duration(index) * time.Hour)
		leaseUntil := now.Add(time.Duration(index+1) * time.Hour)
		nextCleanupAt := now.Add(time.Duration(index+2) * time.Hour)
		deletedAt := now.Add(time.Duration(index+3) * time.Hour)

		turn.Images = append(turn.Images, model.AIImage{
			ID: conversationHandlerImageID(index),

			UserID: conversationHandlerUserID,

			UploadRequestID: conversationHandlerImageLeakMarker(
				"upload-request-id",
				index,
			),

			ObjectKey: &objectKey,

			OriginalFilename: "第" + string(rune('一'+index)) + "张图.png",

			MIMEType: "image/png",

			SizeBytes: int64(1024 * (index + 1)),

			Width: 800 + index,

			Height: 600 + index,

			SHA256: []byte(conversationHandlerImageLeakMarker(
				"sha256",
				index,
			)),

			Status: model.AIImageStatusDeletePending,

			LastEffectiveBoundAt: &now,

			ExpiresAt: now.Add(time.Duration(index+4) * time.Hour),

			DeleteAfter: &deleteAfter,

			DeleteReason: &deleteReason,

			CleanupAttemptCount: index + 1,

			CleanupLeaseUntil: &leaseUntil,

			NextCleanupAt: &nextCleanupAt,

			CreatedAt: now,

			UpdatedAt: now,

			DeletedAt: &deletedAt,

			Version: index + 7,
		})
	}

	return turn
}

// conversationHandlerImageMarkers 返回夹具图片在内部字段上留下的全部标记。
func conversationHandlerImageMarkers(imageCount int) []string {
	markers := make([]string, 0, imageCount*3)

	for index := 0; index < imageCount; index++ {
		for _, field := range []string{
			"object-key",
			"delete-reason",
			"upload-request-id",
			"sha256",
		} {
			markers = append(
				markers,
				conversationHandlerImageLeakMarker(field, index),
			)
		}
	}

	return markers
}

// requireConversationHandlerBodyIsSafe 断言响应正文不含任何内部标记与字段名。
func requireConversationHandlerBodyIsSafe(
	t *testing.T,
	body string,
	imageCount int,
) {
	t.Helper()

	for _, marker := range conversationHandlerImageMarkers(imageCount) {
		if strings.Contains(body, marker) {
			t.Fatalf("响应泄露了内部字段值 %s：%s", marker, body)
		}
	}

	for _, forbiddenKey := range conversationHandlerImageForbiddenKeys {
		if strings.Contains(body, `"`+forbiddenKey+`"`) {
			t.Fatalf(
				"响应出现了不允许的字段 %s：%s",
				forbiddenKey,
				body,
			)
		}
	}
}

// requireConversationHandlerImageShape 断言 images 数组的字段集合与顺序。
func requireConversationHandlerImageShape(
	t *testing.T,
	body []byte,
	imageCount int,
) {
	t.Helper()

	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}

	images, exists := response["images"]
	if !exists {
		t.Fatalf("响应缺少 images 字段：%s", string(body))
	}

	imageList, ok := images.([]any)
	if !ok {
		t.Fatalf("images 不是数组：%s", string(body))
	}
	if len(imageList) != imageCount {
		t.Fatalf(
			"图片数量 = %d，期望 %d",
			len(imageList),
			imageCount,
		)
	}

	for index, item := range imageList {
		imageMap, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("图片不是对象：%v", item)
		}

		if len(imageMap) != len(
			conversationHandlerImageAllowedKeys,
		) {
			t.Fatalf(
				"图片字段数量 = %d，期望 %d：%v",
				len(imageMap),
				len(conversationHandlerImageAllowedKeys),
				imageMap,
			)
		}

		for key := range imageMap {
			if !conversationHandlerImageAllowedKeys[key] {
				t.Fatalf("图片出现不允许的字段 %s", key)
			}
		}

		if imageMap["id"] != conversationHandlerImageID(index) {
			t.Fatalf(
				"第 %d 张图片编号 = %v，期望 %s",
				index+1,
				imageMap["id"],
				conversationHandlerImageID(index),
			)
		}

		ordinal, ok := imageMap["ordinal"].(float64)
		if !ok || int(ordinal) != index+1 {
			t.Fatalf(
				"第 %d 张图片 ordinal = %v，期望 %d",
				index+1,
				imageMap["ordinal"],
				index+1,
			)
		}
	}
}

// TestConversationHandler_AskImages 确认提问请求的图片编号按原顺序进入业务层，
// 并且响应只带安全图片元数据。
func TestConversationHandler_AskImages(t *testing.T) {
	now := time.Date(2026, time.September, 27, 9, 0, 0, 0, time.UTC)
	imageIDs := []string{
		conversationHandlerImageID(2),
		conversationHandlerImageID(0),
	}

	serviceFake := &conversationHandlerServiceFake{
		askFunc: func(
			ctx context.Context,
			userID string,
			conversationID string,
			input service.AskConversationInput,
		) (*repository.AgentRunTurn, error) {
			if userID != conversationHandlerUserID ||
				conversationID != conversationHandlerConversationID ||
				input.RequestID != conversationHandlerRequestID {
				t.Fatal("提问的基本参数没有正确传给业务层")
			}

			if len(input.ImageIDs) != len(imageIDs) {
				t.Fatalf(
					"图片编号数量 = %d，期望 %d",
					len(input.ImageIDs),
					len(imageIDs),
				)
			}

			for index := range imageIDs {
				if input.ImageIDs[index] != imageIDs[index] {
					t.Fatalf(
						"图片编号顺序被改写：%v，期望 %v",
						input.ImageIDs,
						imageIDs,
					)
				}
			}

			return conversationHandlerImageTurn(now, len(imageIDs)), nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodPost,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+
			conversationHandlerConversationID+
			"/messages",
		`{
			"request_id":"request-001",
			"content":"这两张图有什么不同？",
			"image_ids":["`+imageIDs[0]+`","`+imageIDs[1]+`"]
		}`,
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Ask
		},
	)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf(
			"预期状态码 202，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	requireConversationHandlerImageShape(
		t,
		recorder.Body.Bytes(),
		len(imageIDs),
	)
	requireConversationHandlerBodyIsSafe(
		t,
		recorder.Body.String(),
		len(imageIDs),
	)
}

// TestConversationHandler_AskTextOnlyOmitsImages 确认缺失、null 与空数组都
// 等价于纯文本：业务层收到空图片编号，响应省略 images 字段。
func TestConversationHandler_AskTextOnlyOmitsImages(t *testing.T) {
	bodies := map[string]string{
		"字段缺失": `{"request_id":"request-001","content":"纯文本提问"}`,
		"显式 null": `{
			"request_id":"request-001",
			"content":"纯文本提问",
			"image_ids":null
		}`,
		"空数组": `{
			"request_id":"request-001",
			"content":"纯文本提问",
			"image_ids":[]
		}`,
	}

	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			now := time.Date(
				2026,
				time.September,
				27,
				9,
				30,
				0,
				0,
				time.UTC,
			)

			serviceFake := &conversationHandlerServiceFake{
				askFunc: func(
					ctx context.Context,
					userID string,
					conversationID string,
					input service.AskConversationInput,
				) (*repository.AgentRunTurn, error) {
					if len(input.ImageIDs) != 0 {
						t.Fatalf(
							"纯文本提问不得收到图片编号：%v",
							input.ImageIDs,
						)
					}

					return newConversationHandlerTurn(now), nil
				},
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				http.MethodPost,
				"/api/v1/conversations/:conversation_id/messages",
				"/api/v1/conversations/"+
					conversationHandlerConversationID+
					"/messages",
				body,
				true,
				func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.Ask
				},
			)

			if recorder.Code != http.StatusAccepted {
				t.Fatalf(
					"预期状态码 202，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if strings.Contains(
				recorder.Body.String(),
				`"images"`,
			) {
				t.Fatalf(
					"纯文本消息必须省略 images 字段：%s",
					recorder.Body.String(),
				)
			}
		})
	}
}

// TestConversationHandler_AskImageFieldWrongType 确认提问路径的字段类型由
// JSON 绑定统一把关：非数组取值落到既有的 invalid_request，不进入业务层。
func TestConversationHandler_AskImageFieldWrongType(t *testing.T) {
	bodies := map[string]string{
		"字符串": `{
			"request_id":"request-001",
			"content":"提问",
			"image_ids":"not-an-array"
		}`,
		"对象": `{
			"request_id":"request-001",
			"content":"提问",
			"image_ids":{"first":"x"}
		}`,
		"数字": `{
			"request_id":"request-001",
			"content":"提问",
			"image_ids":3
		}`,
	}

	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			// 空替身：任何业务调用都会 panic，证明请求没有进入业务层。
			recorder := performConversationHandlerRequest(
				t,
				&conversationHandlerServiceFake{},
				http.MethodPost,
				"/api/v1/conversations/:conversation_id/messages",
				"/api/v1/conversations/"+
					conversationHandlerConversationID+
					"/messages",
				body,
				true,
				func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.Ask
				},
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"预期状态码 400，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != "invalid_request" {
				t.Fatalf(
					"预期错误码 invalid_request，实际为 %s",
					response.Code,
				)
			}
		})
	}
}

// TestConversationHandler_RetryRejectsImageField 确认重试请求只要显式带上
// 图片字段就一律拒绝：null、空数组、非空数组、对象、字符串、数字与布尔值
// 都不例外，且请求不会进入业务层。
func TestConversationHandler_RetryRejectsImageField(t *testing.T) {
	bodies := map[string]string{
		"null": `{
			"request_id":"request-002",
			"image_ids":null
		}`,
		"空数组": `{
			"request_id":"request-002",
			"image_ids":[]
		}`,
		"带空白的空数组": `{
			"request_id":"request-002",
			"image_ids":[ ]
		}`,
		"非空数组": `{
			"request_id":"request-002",
			"image_ids":["` + conversationHandlerImageID(0) + `"]
		}`,
		"对象": `{
			"request_id":"request-002",
			"image_ids":{"first":"x"}
		}`,
		"字符串": `{
			"request_id":"request-002",
			"image_ids":"` + conversationHandlerImageID(0) + `"
		}`,
		"数字": `{
			"request_id":"request-002",
			"image_ids":3
		}`,
		"布尔值": `{
			"request_id":"request-002",
			"image_ids":true
		}`,
	}

	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			// 空替身：重试一旦被调用就会 panic。
			recorder := performConversationHandlerRequest(
				t,
				&conversationHandlerServiceFake{},
				http.MethodPost,
				conversationHandlerRetryRoute,
				"/api/v1/agent-runs/"+
					conversationHandlerParentRequestID+
					"/retry",
				body,
				true,
				func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.Retry
				},
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"预期状态码 400，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != "invalid_image_ids" {
				t.Fatalf(
					"预期错误码 invalid_image_ids，实际为 %s",
					response.Code,
				)
			}

			// 拒绝响应不得回显请求里的图片编号。
			if strings.Contains(
				recorder.Body.String(),
				conversationHandlerImageID(0),
			) {
				t.Fatal("重试拒绝响应不得回显图片编号")
			}
		})
	}
}

// TestConversationHandler_RetryWithoutImageField 确认不出现图片字段的重试
// 请求照常通过，图片由仓储沿父运行复制。
func TestConversationHandler_RetryWithoutImageField(t *testing.T) {
	now := time.Date(2026, time.September, 27, 10, 0, 0, 0, time.UTC)

	serviceFake := &conversationHandlerServiceFake{
		retryFunc: func(
			ctx context.Context,
			userID string,
			parentRequestID string,
			input service.RetryAgentRunInput,
		) (*repository.AgentRunTurn, error) {
			if userID != conversationHandlerUserID ||
				parentRequestID != conversationHandlerParentRequestID ||
				input.RequestID != "request-002" {
				t.Fatal("重试参数没有正确传给业务层")
			}

			return conversationHandlerImageTurn(now, 1), nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodPost,
		conversationHandlerRetryRoute,
		"/api/v1/agent-runs/"+
			conversationHandlerParentRequestID+
			"/retry",
		`{"request_id":"request-002"}`,
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Retry
		},
	)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf(
			"预期状态码 202，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	requireConversationHandlerImageShape(t, recorder.Body.Bytes(), 1)
	requireConversationHandlerBodyIsSafe(
		t,
		recorder.Body.String(),
		1,
	)
}

// TestConversationHandler_ImageResponseIsSafeOnEveryPath 确认提问、查询运行与
// 重试三条路径共用同一套安全图片响应。
func TestConversationHandler_ImageResponseIsSafeOnEveryPath(t *testing.T) {
	now := time.Date(2026, time.September, 27, 11, 0, 0, 0, time.UTC)
	turn := conversationHandlerImageTurn(now, 3)

	paths := []struct {
		name string

		method string

		route string

		target string

		body string

		action func(*ConversationHandler) gin.HandlerFunc
	}{
		{
			name: "提问",

			method: http.MethodPost,

			route: "/api/v1/conversations/:conversation_id/messages",

			target: "/api/v1/conversations/" +
				conversationHandlerConversationID +
				"/messages",

			body: `{
				"request_id":"request-001",
				"content":"三张图片"
			}`,

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Ask
			},
		},
		{
			name: "查询运行",

			method: http.MethodGet,

			route: "/api/v1/agent-runs/:request_id",

			target: "/api/v1/agent-runs/" +
				conversationHandlerRequestID,

			body: "",

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.GetRun
			},
		},
		{
			name: "重试",

			method: http.MethodPost,

			route: conversationHandlerRetryRoute,

			target: "/api/v1/agent-runs/" +
				conversationHandlerParentRequestID +
				"/retry",

			body: `{"request_id":"request-002"}`,

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			},
		},
	}

	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			serviceFake := &conversationHandlerServiceFake{
				askFunc: func(
					ctx context.Context,
					userID string,
					conversationID string,
					input service.AskConversationInput,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
				getRunFunc: func(
					ctx context.Context,
					userID string,
					requestID string,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
				retryFunc: func(
					ctx context.Context,
					userID string,
					parentRequestID string,
					input service.RetryAgentRunInput,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				path.method,
				path.route,
				path.target,
				path.body,
				true,
				path.action,
			)

			if recorder.Code != http.StatusAccepted &&
				recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200 或 202，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			requireConversationHandlerImageShape(
				t,
				recorder.Body.Bytes(),
				3,
			)
			requireConversationHandlerBodyIsSafe(
				t,
				recorder.Body.String(),
				3,
			)
		})
	}
}

// TestConversationHandler_ImageResponseKeepsUnicodeFilename 确认文件名里的
// 非 ASCII 字符原样往返：响应是合法 JSON，且不引入转义噪声。
func TestConversationHandler_ImageResponseKeepsUnicodeFilename(t *testing.T) {
	now := time.Date(2026, time.September, 27, 12, 0, 0, 0, time.UTC)
	turn := conversationHandlerImageTurn(now, 1)
	filename := "作业草稿📐-final.png"
	turn.Images[0].OriginalFilename = filename

	serviceFake := &conversationHandlerServiceFake{
		getRunFunc: func(
			ctx context.Context,
			userID string,
			requestID string,
		) (*repository.AgentRunTurn, error) {
			return turn, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/agent-runs/:request_id",
		"/api/v1/agent-runs/"+conversationHandlerRequestID,
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.GetRun
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期状态码 200，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response agentRunTurnResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if len(response.Images) != 1 {
		t.Fatalf("图片数量 = %d，期望 1", len(response.Images))
	}
	if response.Images[0].OriginalFilename != filename {
		t.Fatalf(
			"文件名 = %s，期望 %s",
			response.Images[0].OriginalFilename,
			filename,
		)
	}
	if response.Images[0].MIMEType != "image/png" ||
		response.Images[0].SizeBytes != 1024 ||
		response.Images[0].Width != 800 ||
		response.Images[0].Height != 600 {
		t.Fatalf("图片元数据不正确：%+v", response.Images[0])
	}
}

// conversationHandlerClarificationID 是澄清快照夹具的澄清编号。
const conversationHandlerClarificationID = "4e6f8b02-3d5c-4a71-9b8e-0c1d2e3f4a5b"

// conversationHandlerClarificationQuestion 是学生能看到的那句澄清问题。
const conversationHandlerClarificationQuestion = "请问题干最后一行写的是什么？"

// conversationHandlerClarificationLeakMarkers 返回澄清夹具在内部字段上留下的
// 全部标记：来源运行、来源指纹、分析 JSON、持久化投影、回答正文与两个请求编号。
//
// 运行详情只恢复编号、问题、状态、版本与两个时间，任何一个标记出现在响应里
// 都说明有内部事实被投影出去了。
func conversationHandlerClarificationLeakMarkers() []string {
	return []string{
		"clarification-leak-source-run",
		"clarification-leak-source-fingerprint",
		"clarification-leak-analysis-json",
		"clarification-leak-compact-projection",
		"clarification-leak-answer",
		"clarification-leak-answer-request",
		"clarification-leak-continuation-request",
	}
}

// conversationHandlerClarification 构造一条带内部字段的澄清快照。
//
// status 决定三个可空字段的组合：pending 时回答、两个请求编号与 resolved_at
// 全为空；resolved / abandoned 时四者全部非空并写入泄漏标记。
func conversationHandlerClarification(
	now time.Time,
	status string,
) *model.ImageClarification {
	sourceRunID := "clarification-leak-source-run"
	answerRequestID := "clarification-leak-answer-request"
	continuationRequestID := "clarification-leak-continuation-request"
	answerContent := "clarification-leak-answer"
	resolvedAt := now.Add(30 * time.Minute)

	clarification := &model.ImageClarification{
		ID: conversationHandlerClarificationID,

		ConversationID: conversationHandlerConversationID,

		SourceMessageID: "user-message-id",

		SourceRunID: &sourceRunID,

		QuestionContent: conversationHandlerClarificationQuestion,

		Status: status,

		CreatedAt: now,

		UpdatedAt: now.Add(time.Minute),

		Version: 3,
	}

	if status == model.ImageClarificationStatusPending {
		return clarification
	}

	clarification.AnswerContent = &answerContent
	clarification.AnswerRequestID = &answerRequestID
	clarification.ContinuationRequestID = &continuationRequestID
	clarification.ResolvedAt = &resolvedAt

	return clarification
}

// TestConversationHandler_RunDetailRecoversImageClarification 验证卡片 5.5：
// SSE 最后一帧丢失后，客户端仍然可以从运行详情恢复澄清编号、问题、状态与版本，
// 三种状态都能恢复，且内部字段一个都不出现。
func TestConversationHandler_RunDetailRecoversImageClarification(t *testing.T) {
	now := time.Date(2026, time.September, 27, 14, 0, 0, 0, time.UTC)

	statuses := []string{
		model.ImageClarificationStatusPending,
		model.ImageClarificationStatusResolved,
		model.ImageClarificationStatusAbandoned,
	}

	for _, status := range statuses {
		t.Run(status, func(t *testing.T) {
			turn := newConversationHandlerTurn(now)
			turn.Clarification = conversationHandlerClarification(now, status)

			serviceFake := &conversationHandlerServiceFake{
				getRunFunc: func(
					ctx context.Context,
					userID string,
					requestID string,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				http.MethodGet,
				"/api/v1/agent-runs/:request_id",
				"/api/v1/agent-runs/"+conversationHandlerRequestID,
				"",
				true,
				func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.GetRun
				},
			)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			body := recorder.Body.String()

			var response map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}

			raw, exists := response["image_clarification"]
			if !exists {
				t.Fatalf("运行详情缺少澄清快照：%s", body)
			}

			snapshot, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("澄清快照不是对象：%v", raw)
			}

			allowed := map[string]bool{
				"id":               true,
				"question_content": true,
				"status":           true,
				"version":          true,
				"created_at":       true,
				"updated_at":       true,
			}

			if len(snapshot) != len(allowed) {
				t.Fatalf(
					"澄清快照字段数量 = %d，期望 %d：%v",
					len(snapshot),
					len(allowed),
					snapshot,
				)
			}

			for key := range snapshot {
				if !allowed[key] {
					t.Fatalf("澄清快照出现不允许的字段 %s", key)
				}
			}

			if snapshot["id"] != conversationHandlerClarificationID ||
				snapshot["question_content"] !=
					conversationHandlerClarificationQuestion ||
				snapshot["status"] != status {
				t.Fatalf("澄清快照内容不正确：%v", snapshot)
			}

			if version, ok := snapshot["version"].(float64); !ok ||
				int(version) != 3 {
				t.Fatalf("澄清版本 = %v，期望 3", snapshot["version"])
			}

			for _, marker := range conversationHandlerClarificationLeakMarkers() {
				if strings.Contains(body, marker) {
					t.Fatalf("运行详情泄露了内部字段 %s：%s", marker, body)
				}
			}

			// 注意：source_run_id 是任务 15 之后**有意公开**的运行事实
			//（Ask/GetRun/Retry 都要返回来源运行），因此不再属于禁止字段。
			for _, forbiddenKey := range []string{
				"answer_content",
				"resolved_at",
				"source_message_id",
				"source_fingerprint",
				"analysis_json",
				"compact_projection",
			} {
				if strings.Contains(body, `"`+forbiddenKey+`"`) {
					t.Fatalf(
						"运行详情出现了不允许的字段 %s：%s",
						forbiddenKey,
						body,
					)
				}
			}
		})
	}
}

// TestConversationHandler_TextOnlyResponseOmitsImagesOnEveryPath 确认三条路径
// 在纯文本运行上都省略 images 字段。
func TestConversationHandler_TextOnlyResponseOmitsImagesOnEveryPath(t *testing.T) {
	now := time.Date(2026, time.September, 27, 13, 0, 0, 0, time.UTC)
	turn := newConversationHandlerTurn(now)

	paths := []struct {
		name string

		method string

		route string

		target string

		body string

		action func(*ConversationHandler) gin.HandlerFunc
	}{
		{
			name: "提问",

			method: http.MethodPost,

			route: "/api/v1/conversations/:conversation_id/messages",

			target: "/api/v1/conversations/" +
				conversationHandlerConversationID +
				"/messages",

			body: `{
				"request_id":"request-001",
				"content":"纯文本提问"
			}`,

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Ask
			},
		},
		{
			name: "查询运行",

			method: http.MethodGet,

			route: "/api/v1/agent-runs/:request_id",

			target: "/api/v1/agent-runs/" +
				conversationHandlerRequestID,

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.GetRun
			},
		},
		{
			name: "重试",

			method: http.MethodPost,

			route: conversationHandlerRetryRoute,

			target: "/api/v1/agent-runs/" +
				conversationHandlerParentRequestID +
				"/retry",

			body: `{"request_id":"request-002"}`,

			action: func(handler *ConversationHandler) gin.HandlerFunc {
				return handler.Retry
			},
		},
	}

	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			serviceFake := &conversationHandlerServiceFake{
				askFunc: func(
					ctx context.Context,
					userID string,
					conversationID string,
					input service.AskConversationInput,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
				getRunFunc: func(
					ctx context.Context,
					userID string,
					requestID string,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
				retryFunc: func(
					ctx context.Context,
					userID string,
					parentRequestID string,
					input service.RetryAgentRunInput,
				) (*repository.AgentRunTurn, error) {
					return turn, nil
				},
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				path.method,
				path.route,
				path.target,
				path.body,
				true,
				path.action,
			)

			if recorder.Code != http.StatusAccepted &&
				recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200 或 202，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			// 没有澄清的运行为 nil，快照字段必须整体省略：响应体与接入澄清
			// 之前逐字节一致，客户端不会看到空的澄清对象。
			for _, omitted := range []string{
				`"images"`,
				`"image_clarification"`,
			} {
				if strings.Contains(recorder.Body.String(), omitted) {
					t.Fatalf(
						"纯文本运行必须省略 %s 字段：%s",
						omitted,
						recorder.Body.String(),
					)
				}
			}
		})
	}
}

// TestConversationHandler_ImageErrorMapping 确认图片错误的完整映射：
// 非法编号与仓储非法输入 400、图片不存在 404、过期 409、不可绑定与状态冲突 409。
func TestConversationHandler_ImageErrorMapping(t *testing.T) {
	tests := []struct {
		name string

		err error

		status int

		code string

		message string
	}{
		{
			name:   "业务层非法图片编号",
			err:    service.ErrInvalidConversationImageIDs,
			status: http.StatusBadRequest,
			code:   "invalid_image_ids",
		},
		{
			name:   "仓储非法图片输入",
			err:    repository.ErrInvalidAIImageInput,
			status: http.StatusBadRequest,
			code:   "invalid_image_ids",
		},
		{
			name:    "图片不存在或不属于当前用户",
			err:     repository.ErrAIImageNotFound,
			status:  http.StatusNotFound,
			code:    "ai_image_not_found",
			message: "图片不存在",
		},
		{
			name:    "图片已过期",
			err:     repository.ErrAIImageExpired,
			status:  http.StatusConflict,
			code:    "ai_image_expired",
			message: "图片已过期，请重新上传后再提问",
		},
		{
			name:   "图片不可绑定",
			err:    repository.ErrAIImageNotBindable,
			status: http.StatusConflict,
			code:   "ai_image_unavailable",
		},
		{
			name:   "图片状态冲突",
			err:    repository.ErrAIImageStateConflict,
			status: http.StatusConflict,
			code:   "ai_image_unavailable",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)

			handler := NewConversationHandler(
				&conversationHandlerServiceFake{},
				zap.NewNop(),
			)

			handler.writeConversationError(
				c,
				conversationHandlerUserID,
				conversationHandlerImageID(0),
				test.err,
			)

			if recorder.Code != test.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d",
					test.status,
					recorder.Code,
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != test.code {
				t.Fatalf(
					"预期错误码 %s，实际为 %s",
					test.code,
					response.Code,
				)
			}

			if test.message != "" &&
				response.Message != test.message {

				t.Fatalf(
					"预期消息 %s，实际为 %s",
					test.message,
					response.Message,
				)
			}

			// 错误详情不得泄露图片编号或所有权信息。
			if strings.Contains(
				recorder.Body.String(),
				conversationHandlerImageID(0),
			) {
				t.Fatal("错误响应不得回显图片编号")
			}
		})
	}
}

// TestConversationHandler_ImageErrorsDoNotLogInternals 确认已知图片错误不写
// 内部错误日志，未知错误仍写固定日志且正文不含图片编号。
func TestConversationHandler_ImageErrorsDoNotLogInternals(t *testing.T) {
	logCore, logs := observer.New(zapcore.DebugLevel)

	handler := NewConversationHandler(
		&conversationHandlerServiceFake{},
		zap.New(logCore),
	)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)

	handler.writeConversationError(
		c,
		conversationHandlerUserID,
		conversationHandlerImageID(0),
		repository.ErrAIImageExpired,
	)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("预期状态码 409，实际为 %d", recorder.Code)
	}
	if logs.Len() != 0 {
		t.Fatalf(
			"已知图片错误不得写内部错误日志：%+v",
			logs.All(),
		)
	}

	unknownRecorder := httptest.NewRecorder()
	unknownContext, _ := gin.CreateTestContext(unknownRecorder)

	// 资源编号按生产路径传会话编号：Ask 传 conversation_id，GetRun 与 Retry
	// 传 request_id，任何一条路径都不会把图片编号当作资源编号。
	handler.writeConversationError(
		unknownContext,
		conversationHandlerUserID,
		conversationHandlerConversationID,
		errors.New("database failed"),
	)

	if unknownRecorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"预期状态码 500，实际为 %d",
			unknownRecorder.Code,
		)
	}
	if logs.Len() != 1 {
		t.Fatalf("未知错误必须写一条固定日志：%d", logs.Len())
	}

	entry := logs.All()[0]
	if entry.Message != "AI conversation request failed" {
		t.Fatalf("日志消息 = %s", entry.Message)
	}

	for _, field := range entry.Context {
		if strings.Contains(field.String, conversationHandlerImageID(0)) {
			t.Fatalf("内部错误日志不得包含图片编号：%s", field.String)
		}
	}

	// 图片过期不是 500，因此也不能借用内部错误日志；这里再确认一次响应
	// 正文没有把仓储错误文本原样回显：公开错误码 ai_image_expired 是冻结
	// 契约，而仓储的 "ai image expired" 原文不得出现在任何响应里。
	if strings.Contains(
		recorder.Body.String(),
		repository.ErrAIImageExpired.Error(),
	) {
		t.Fatal("错误响应不得回显仓储错误文本")
	}
}

// ---------------------------------------------------------------------------
// 任务 15 补修：新增关键字段的真实请求输入与公开投影
// ---------------------------------------------------------------------------

// dualCriticalAskRequest 用给定的关键字段片段拼接提问请求正文。
func dualCriticalAskRequest(fragment string) string {
	body := `{"request_id":"request-001","memory_search_mode":"auto","content":"请解释牛顿第二定律"`
	if fragment != "" {
		body += "," + fragment
	}
	return body + "}"
}

// TestConversationHandler_AskDualPathCriticalFields 用**真实 handler 请求**覆盖
// 新增关键字段的省略、显式 null、非法形状、转义与大小写重复键，以及新错误状态。
//
// 每条用例都**先**断言业务层与准入回调的调用次数，**再**断言响应状态与错误码：
// 顺序反了就会把"已经错误地调用了业务层"这种缺陷掩盖掉。
func TestConversationHandler_AskDualPathCriticalFields(t *testing.T) {
	type caseRow struct {
		name string

		fragment string

		wantStatus int

		wantCode string

		// 期望业务层被调用的次数。
		wantAskCalls int

		// 期望业务层收到的关键字段取值。
		wantAnswerMode *string
		wantSourceRun  *string
	}

	auto := model.AnswerModeAuto
	sourceRunID := "33333333-3333-4333-8333-333333333333"
	fragment := func(text string) string { return `"source_run_id":"` + text + `"` }

	cases := []caseRow{
		{
			name:           "省略：两个字段都不出现",
			fragment:       "",
			wantStatus:     http.StatusAccepted,
			wantAskCalls:   1,
			wantAnswerMode: nil,
			wantSourceRun:  nil,
		},
		{
			name:           "合法取值原样传递",
			fragment:       `"answer_mode":"auto","source_run_id":"` + sourceRunID + `"`,
			wantStatus:     http.StatusAccepted,
			wantAskCalls:   1,
			wantAnswerMode: &auto,
			wantSourceRun:  &sourceRunID,
		},
		{
			name:         "answer_mode 显式 null 必须拒绝",
			fragment:     `"answer_mode":null`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_answer_mode",
			wantAskCalls: 0,
		},
		{
			name:         "answer_mode 是数字必须拒绝",
			fragment:     `"answer_mode":1`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_answer_mode",
			wantAskCalls: 0,
		},
		{
			name:         "answer_mode 是对象必须拒绝",
			fragment:     `"answer_mode":{"mode":"auto"}`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_answer_mode",
			wantAskCalls: 0,
		},
		{
			name:         "source_run_id 显式 null 必须拒绝",
			fragment:     `"source_run_id":null`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_source_run_id",
			wantAskCalls: 0,
		},
		{
			name:         "source_run_id 是数组必须拒绝",
			fragment:     `"source_run_id":["x"]`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_source_run_id",
			wantAskCalls: 0,
		},
		{
			name:         "source_run_id 是布尔必须拒绝",
			fragment:     `"source_run_id":true`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "invalid_source_run_id",
			wantAskCalls: 0,
		},
		{
			name:         "大小写别名重复键必须拒绝",
			fragment:     `"answer_mode":"auto","Answer_Mode":"deep"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			name:         "全大写别名重复键必须拒绝",
			fragment:     `"source_run_id":"a","SOURCE_RUN_ID":"b"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			name:         "转义同名键必须拒绝",
			fragment:     `"answer_mode":"auto","answer\u005fmode":"deep"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			name:         "转义大小写混合重复键必须拒绝",
			fragment:     `"so\u0075rce_run_id":"a","Source_Run_Id":"b"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			// 长 s（U+017F）与 ASCII s 在 Unicode 简单大小写折叠下是同一个字符，
			// 因此 `anſwer_mode` 与 `answer_mode` 是同一个键的两种写法。
			name:         "长 s 折叠重复键（answer_mode）",
			fragment:     `"answer_mode":"auto","an\u017fwer_mode":"deep"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			// 同上，只是折叠发生在第一个字符上。
			name:         "长 s 折叠重复键（source_run_id）",
			fragment:     `"source_run_id":"a","\u017fource_run_id":"b"`,
			wantStatus:   http.StatusBadRequest,
			wantCode:     "duplicate_request_field",
			wantAskCalls: 0,
		},
		{
			name:           "空串原样传递（形状合法，取值语义由业务层判定）",
			fragment:       fragment(""),
			wantStatus:     http.StatusAccepted,
			wantAskCalls:   1,
			wantAnswerMode: nil,
			wantSourceRun:  emptyStringPointerForTest(),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			now := time.Date(2026, time.September, 7, 13, 0, 0, 0, time.UTC)
			turn := newConversationHandlerTurn(now)

			askCalls := 0
			var gotAnswerMode, gotSourceRun *string

			serviceFake := &conversationHandlerServiceFake{
				askFunc: func(
					ctx context.Context,
					userID string,
					conversationID string,
					input service.AskConversationInput,
				) (*repository.AgentRunTurn, error) {
					askCalls++
					gotAnswerMode = input.AnswerMode
					gotSourceRun = input.SourceRunID
					return turn, nil
				},
			}

			recorder := performConversationHandlerRequest(
				t,
				serviceFake,
				http.MethodPost,
				"/api/v1/conversations/:conversation_id/messages",
				"/api/v1/conversations/"+
					conversationHandlerConversationID+
					"/messages",
				dualCriticalAskRequest(testCase.fragment),
				true,
				func(handler *ConversationHandler) gin.HandlerFunc {
					return handler.Ask
				},
			)

			// 先看调用次数：非法输入绝不允许已经调进业务层。
			if askCalls != testCase.wantAskCalls {
				t.Fatalf(
					"业务层调用次数不符：期望 %d，实际 %d",
					testCase.wantAskCalls,
					askCalls,
				)
			}

			if recorder.Code != testCase.wantStatus {
				t.Fatalf(
					"状态码不符：期望 %d，实际 %d（%s）",
					testCase.wantStatus,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if testCase.wantCode != "" {
				var payload struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
					t.Fatalf("错误响应必须是 JSON：%v", err)
				}
				if payload.Code != testCase.wantCode {
					t.Fatalf("错误码不符：期望 %q，实际 %q", testCase.wantCode, payload.Code)
				}
				return
			}

			switch {
			case testCase.wantAnswerMode == nil && gotAnswerMode != nil:
				t.Fatalf("回答模式必须保持省略：%v", *gotAnswerMode)
			case testCase.wantAnswerMode != nil &&
				(gotAnswerMode == nil || *gotAnswerMode != *testCase.wantAnswerMode):
				t.Fatalf("回答模式传递错误：%v", gotAnswerMode)
			}

			switch {
			case testCase.wantSourceRun == nil && gotSourceRun != nil:
				t.Fatalf("来源运行必须保持省略：%v", *gotSourceRun)
			case testCase.wantSourceRun != nil &&
				(gotSourceRun == nil || *gotSourceRun != *testCase.wantSourceRun):
				t.Fatalf("来源运行传递错误：%v", gotSourceRun)
			}
		})
	}
}

// TestConversationHandler_AskAdmissionTimeoutCarriesRetryAfter 断言创建串行点
// 等待超时在**创建入口**上同样是 503 且带 Retry-After。
func TestConversationHandler_AskAdmissionTimeoutCarriesRetryAfter(t *testing.T) {
	serviceFake := &conversationHandlerServiceFake{
		askFunc: func(
			context.Context,
			string,
			string,
			service.AskConversationInput,
		) (*repository.AgentRunTurn, error) {
			return nil, repository.ErrAgentRunAdmissionTimeout
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodPost,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+conversationHandlerConversationID+"/messages",
		dualCriticalAskRequest(""),
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.Ask
		},
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("等待超时必须返回 503，实际 %d", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("等待超时必须带 Retry-After: 1，实际 %q", got)
	}

	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("错误响应必须是 JSON：%v", err)
	}
	if payload.Code != "agent_run_admission_timeout" {
		t.Fatalf("错误码不符：%q", payload.Code)
	}
}

// dualRunFacts 构造一份**完整**的运行事实投影（每个字段都是已知值）。
func dualRunFacts() *repository.MessageHistoryRunFacts {
	answerMode := model.AnswerModeAuto
	executionPath := model.ExecutionPathAgent
	upgraded := false
	resultKind := model.AgentRunResultKindAnswer
	strength := model.CheckStrengthSemantic
	termination := model.TerminationReasonAnswerReleased
	source := "44444444-4444-4444-8444-444444444444"

	solverTurns := 0
	modelRequests := 3
	toolCalls := 0
	verificationTurns := 1
	revisions := 0
	charged := int64(0)
	estimated := false
	config := "run-config.1"
	prompt := "agent-loop-prompt.1"
	schemaVersion := "agent-loop-schema.1"
	protocol := "1.5"

	return &repository.MessageHistoryRunFacts{
		RunID:                    "55555555-5555-4555-8555-555555555555",
		RequestID:                conversationHandlerRequestID,
		Status:                   model.AgentRunStatusCompleted,
		AnswerMode:               &answerMode,
		ExecutionPath:            &executionPath,
		UpgradedFromSimple:       &upgraded,
		ResultKind:               &resultKind,
		CheckStrength:            &strength,
		TerminationReason:        &termination,
		SourceRunID:              &source,
		SolverTurnsStarted:       &solverTurns,
		ModelRequestsStarted:     &modelRequests,
		ToolCallsStarted:         &toolCalls,
		VerificationTurnsStarted: &verificationTurns,
		RevisionCount:            &revisions,
		ChargedTokens:            &charged,
		UsageEstimated:           &estimated,
		ConfigVersion:            &config,
		PromptVersion:            &prompt,
		SchemaVersion:            &schemaVersion,
		ProtocolVersion:          &protocol,
	}
}

// TestConversationHandler_HistoryRunFactsProjection 断言公开历史投影：字段完整、
// 仅在助手消息上挂载、分页元数据不变、且"未知"与"已知零"在响应里可区分。
func TestConversationHandler_HistoryRunFactsProjection(t *testing.T) {
	now := time.Date(2026, time.September, 7, 13, 0, 0, 0, time.UTC)

	assistantMessageID := "66666666-6666-4666-8666-666666666666"
	userMessageID := "77777777-7777-4777-8777-777777777777"

	page := &service.ConversationMessagePage{
		Items: []repository.MessageHistoryItem{
			{
				Message: model.Message{
					ID:             userMessageID,
					ConversationID: conversationHandlerConversationID,
					SequenceNumber: 1,
					Role:           model.MessageRoleUser,
					Content:        "请解释牛顿第二定律",
					Status:         model.MessageStatusCompleted,
					Version:        1,
					CreatedAt:      now,
					UpdatedAt:      now,
				},
				// 事实只挂助手消息：用户消息这一项不带 Run。
				Run: nil,
			},
			{
				Message: model.Message{
					ID:             assistantMessageID,
					ConversationID: conversationHandlerConversationID,
					SequenceNumber: 2,
					Role:           model.MessageRoleAssistant,
					Content:        "结论：F = ma。",
					Status:         model.MessageStatusCompleted,
					Version:        1,
					CreatedAt:      now,
					UpdatedAt:      now,
				},
				Run: dualRunFacts(),
			},
		},
		Limit:   20,
		Offset:  0,
		Total:   2,
		HasMore: false,
	}

	serviceFake := &conversationHandlerServiceFake{
		listMessagesFunc: func(
			context.Context,
			string,
			string,
			int,
			int,
		) (*service.ConversationMessagePage, error) {
			return page, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/conversations/:conversation_id/messages",
		"/api/v1/conversations/"+conversationHandlerConversationID+
			"/messages?limit=20&offset=0",
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.ListMessages
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码不符：%d（%s）", recorder.Code, recorder.Body.String())
	}

	var payload struct {
		Items []struct {
			ID  string `json:"id"`
			Run *struct {
				RunID                    string  `json:"run_id"`
				RequestID                string  `json:"request_id"`
				Status                   string  `json:"status"`
				AnswerMode               *string `json:"answer_mode"`
				ResultKind               *string `json:"result_kind"`
				ExecutionPath            *string `json:"execution_path"`
				UpgradedFromSimple       *bool   `json:"upgraded_from_simple"`
				CheckStrength            *string `json:"check_strength"`
				TerminationReason        *string `json:"termination_reason"`
				SourceRunID              *string `json:"source_run_id"`
				SolverTurnsStarted       *int    `json:"solver_turns_started"`
				ModelRequestsStarted     *int    `json:"model_requests_started"`
				ToolCallsStarted         *int    `json:"tool_calls_started"`
				VerificationTurnsStarted *int    `json:"verification_turns_started"`
				RevisionCount            *int    `json:"revision_count"`
				ChargedTokens            *int64  `json:"charged_tokens"`
				UsageEstimated           *bool   `json:"usage_estimated"`
				ConfigVersion            *string `json:"config_version"`
				PromptVersion            *string `json:"prompt_version"`
				SchemaVersion            *string `json:"schema_version"`
				ProtocolVersion          *string `json:"protocol_version"`
			} `json:"run"`
		} `json:"items"`
		Limit   int   `json:"limit"`
		Offset  int   `json:"offset"`
		Total   int64 `json:"total"`
		HasMore bool  `json:"has_more"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("历史响应必须是 JSON：%v", err)
	}

	if len(payload.Items) != 2 {
		t.Fatalf("历史条目数不符：%d", len(payload.Items))
	}
	if payload.Items[0].ID != userMessageID || payload.Items[0].Run != nil {
		t.Fatal("用户消息不得携带运行事实投影")
	}
	if payload.Items[1].ID != assistantMessageID {
		t.Fatal("历史条目顺序被改变")
	}

	facts := payload.Items[1].Run
	if facts == nil {
		t.Fatal("助手消息必须携带运行事实投影")
	}

	if facts.RunID != "55555555-5555-4555-8555-555555555555" {
		t.Fatalf("历史投影必须带运行编号：%q", facts.RunID)
	}
	if facts.RequestID != conversationHandlerRequestID ||
		facts.Status != model.AgentRunStatusCompleted {
		t.Fatal("历史投影的身份与状态不符")
	}
	if facts.AnswerMode == nil || *facts.AnswerMode != model.AnswerModeAuto {
		t.Fatal("回答模式投影错误")
	}
	if facts.ExecutionPath == nil || *facts.ExecutionPath != model.ExecutionPathAgent {
		t.Fatal("执行路径投影错误")
	}
	if facts.ResultKind == nil || *facts.ResultKind != model.AgentRunResultKindAnswer {
		t.Fatal("结果类别投影错误")
	}
	if facts.CheckStrength == nil || *facts.CheckStrength != model.CheckStrengthSemantic {
		t.Fatal("核查强度投影错误")
	}
	if facts.TerminationReason == nil ||
		*facts.TerminationReason != model.TerminationReasonAnswerReleased {
		t.Fatal("终止原因投影错误")
	}
	if facts.SourceRunID == nil ||
		*facts.SourceRunID != "44444444-4444-4444-8444-444444444444" {
		t.Fatal("来源关系投影错误")
	}
	if facts.ProtocolVersion == nil || *facts.ProtocolVersion != "1.5" {
		t.Fatal("协议版本投影错误")
	}

	// **已知零与假**必须原样保留（nil 才是"未知"）。
	if facts.UpgradedFromSimple == nil || *facts.UpgradedFromSimple {
		t.Fatal("已知的 false 升级标记必须原样保留")
	}
	if facts.SolverTurnsStarted == nil || *facts.SolverTurnsStarted != 0 {
		t.Fatal("已知的 0 轮求解必须原样保留")
	}
	if facts.ToolCallsStarted == nil || *facts.ToolCallsStarted != 0 {
		t.Fatal("已知的 0 次工具调用必须原样保留")
	}
	if facts.RevisionCount == nil || *facts.RevisionCount != 0 {
		t.Fatal("已知的 0 次修正必须原样保留")
	}
	if facts.ChargedTokens == nil || *facts.ChargedTokens != 0 {
		t.Fatal("已知的 0 令牌必须原样保留")
	}
	if facts.UsageEstimated == nil || *facts.UsageEstimated {
		t.Fatal("已知的 false 用量估计必须原样保留")
	}

	// 分页元数据不变。
	if payload.Limit != 20 || payload.Offset != 0 ||
		payload.Total != 2 || payload.HasMore {
		t.Fatalf("分页元数据被改变：%+v", payload)
	}

	// 未知必须序列化成 null，而不是被省略或被写成零值。
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("解析原始历史响应失败：%v", err)
	}
	if _, present := raw.Items[0]["run"]; present {
		t.Fatal("用户消息不得出现 run 键")
	}
	if _, present := raw.Items[1]["run"]; !present {
		t.Fatal("助手消息必须出现 run 键")
	}
}

// TestConversationHandler_RunSummaryProjection 断言运行详情接口的公开投影：
// 完整字段、未知保持 null、已知零与假原样保留、且不泄漏内部字段。
func TestConversationHandler_RunSummaryProjection(t *testing.T) {
	now := time.Date(2026, time.September, 7, 13, 0, 0, 0, time.UTC)
	turn := newConversationHandlerTurn(now)

	run := &turn.Run
	answerMode := model.AnswerModeAuto
	executionPath := model.ExecutionPathAgent
	upgraded := false
	resultKind := model.AgentRunResultKindAnswer
	strength := model.CheckStrengthSemantic
	termination := model.TerminationReasonAnswerReleased
	source := "44444444-4444-4444-8444-444444444444"

	zero := 0
	charged := int64(0)

	run.AnswerMode = &answerMode
	run.ExecutionPath = &executionPath
	run.UpgradedFromSimple = &upgraded
	run.ResultKind = &resultKind
	run.CheckStrength = &strength
	run.TerminationReason = &termination
	run.SourceRunID = &source
	run.RevisionCount = &zero
	run.ChargedTokens = &charged

	serviceFake := &conversationHandlerServiceFake{
		getRunFunc: func(
			context.Context,
			string,
			string,
		) (*repository.AgentRunTurn, error) {
			return turn, nil
		},
	}

	recorder := performConversationHandlerRequest(
		t,
		serviceFake,
		http.MethodGet,
		"/api/v1/agent-runs/:request_id",
		"/api/v1/agent-runs/"+conversationHandlerRequestID,
		"",
		true,
		func(handler *ConversationHandler) gin.HandlerFunc {
			return handler.GetRun
		},
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码不符：%d（%s）", recorder.Code, recorder.Body.String())
	}

	var payload struct {
		Run struct {
			ID                 string  `json:"id"`
			AnswerMode         *string `json:"answer_mode"`
			ExecutionPath      *string `json:"execution_path"`
			UpgradedFromSimple *bool   `json:"upgraded_from_simple"`
			ResultKind         *string `json:"result_kind"`
			CheckStrength      *string `json:"check_strength"`
			TerminationReason  *string `json:"termination_reason"`
			SourceRunID        *string `json:"source_run_id"`
			RevisionCount      *int    `json:"revision_count"`
			ChargedTokens      *int64  `json:"charged_tokens"`
			UsageEstimated     *bool   `json:"usage_estimated"`
			ConfigVersion      *string `json:"config_version"`
			ProtocolVersion    *string `json:"protocol_version"`
		} `json:"run"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("运行详情必须是 JSON：%v", err)
	}

	if payload.Run.ID != run.ID {
		t.Fatalf("运行编号投影错误：%q", payload.Run.ID)
	}
	if payload.Run.AnswerMode == nil || *payload.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatal("回答模式投影错误")
	}
	if payload.Run.ExecutionPath == nil ||
		*payload.Run.ExecutionPath != model.ExecutionPathAgent {
		t.Fatal("执行路径投影错误")
	}
	if payload.Run.ResultKind == nil ||
		*payload.Run.ResultKind != model.AgentRunResultKindAnswer {
		t.Fatal("结果类别投影错误")
	}
	if payload.Run.CheckStrength == nil ||
		*payload.Run.CheckStrength != model.CheckStrengthSemantic {
		t.Fatal("核查强度投影错误")
	}
	if payload.Run.TerminationReason == nil ||
		*payload.Run.TerminationReason != model.TerminationReasonAnswerReleased {
		t.Fatal("终止原因投影错误")
	}
	if payload.Run.SourceRunID == nil ||
		*payload.Run.SourceRunID != "44444444-4444-4444-8444-444444444444" {
		t.Fatal("来源关系投影错误")
	}
	if payload.Run.UpgradedFromSimple == nil || *payload.Run.UpgradedFromSimple {
		t.Fatal("已知的 false 升级标记必须原样保留")
	}
	if payload.Run.RevisionCount == nil || *payload.Run.RevisionCount != 0 {
		t.Fatal("已知的 0 次修正必须原样保留")
	}
	if payload.Run.ChargedTokens == nil || *payload.Run.ChargedTokens != 0 {
		t.Fatal("已知的 0 令牌必须原样保留")
	}

	// 未知字段必须序列化成 null，而不是省略。
	var raw struct {
		Run map[string]json.RawMessage `json:"run"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("解析原始运行详情失败：%v", err)
	}
	for _, key := range []string{
		"protocol_version", "config_version", "prompt_version", "schema_version",
		"usage_estimated", "solver_turns_started", "model_requests_started",
		"tool_calls_started", "verification_turns_started",
	} {
		value, present := raw.Run[key]
		if !present {
			t.Fatalf("公开投影必须保留 %q 键（未知也要显式表达）", key)
		}
		if string(value) != "null" {
			t.Fatalf("%q 未知时必须为 null，实际 %s", key, value)
		}
	}
}

func emptyStringPointerForTest() *string {
	value := ""
	return &value
}

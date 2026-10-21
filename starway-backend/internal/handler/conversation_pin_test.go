package handler

import (
	"context"           // 为 Pin Handler 假服务提供上下文参数。
	"encoding/json"     // 检查响应 DTO 和稳定错误码。
	"net/http"          // 断言 Pin 接口状态码。
	"net/http/httptest" // 在内存中执行 Gin Handler。
	"strings"           // 构造 JSON 请求体。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造 Pin 响应时间。

	"github.com/gin-gonic/gin" // 创建 Pin 接口测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 设置认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造 Pin 测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储错误和传递参数。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现 Pin Handler 业务接口。
)

const (
	conversationPinHandlerUserID = "11111111-1111-1111-1111-111111111111"

	conversationPinHandlerConversationID = "22222222-2222-2222-2222-222222222222"

	conversationPinHandlerMessageID = "33333333-3333-3333-3333-333333333333"
)

type conversationPinHandlerFakeService struct {
	pin *model.ConversationPin

	err error

	operation string

	receivedUserID string

	receivedConversationID string

	receivedInput service.SetConversationPinInput

	receivedExpectedVersion int
}

func (f *conversationPinHandlerFakeService) GetPin(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.ConversationPin, error) {
	f.operation = "get"
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	return f.pin, f.err
}

func (f *conversationPinHandlerFakeService) SetPin(
	ctx context.Context,
	userID string,
	conversationID string,
	input service.SetConversationPinInput,
) (*model.ConversationPin, error) {
	f.operation = "set"
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	f.receivedInput = input
	return f.pin, f.err
}

func (f *conversationPinHandlerFakeService) RemovePin(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) error {
	f.operation = "remove"
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	f.receivedExpectedVersion = expectedVersion
	return f.err
}

func newConversationPinHandlerFakeService() *conversationPinHandlerFakeService {
	now := time.Date(2026, time.September, 12, 1, 2, 3, 0, time.UTC)
	return &conversationPinHandlerFakeService{
		pin: &model.ConversationPin{
			ID:             "44444444-4444-4444-4444-444444444444",
			ConversationID: conversationPinHandlerConversationID,
			MessageID:      conversationPinHandlerMessageID,
			MessageVersion: 3,
			Version:        2,
			DriftCount:     1,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
	}
}

func performConversationPinHandlerRequest(
	t *testing.T,
	handler *ConversationPinHandler,
	method string,
	path string,
	body string,
	authenticated bool,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Any("/conversations/:conversation_id/pin", func(c *gin.Context) {
		if authenticated {
			c.Set(middleware.ContextUserID, conversationPinHandlerUserID)
		}
		switch c.Request.Method {
		case http.MethodGet:
			handler.Get(c)
		case http.MethodPut:
			handler.Set(c)
		case http.MethodDelete:
			handler.Remove(c)
		}
	})
	request := httptest.NewRequest(
		method,
		path,
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestConversationPinHandler_Resources(t *testing.T) {
	serviceFake := newConversationPinHandlerFakeService()
	handler := NewConversationPinHandler(serviceFake, zap.NewNop())
	path := "/conversations/" + conversationPinHandlerConversationID + "/pin"

	recorder := performConversationPinHandlerRequest(
		t,
		handler,
		http.MethodGet,
		path,
		"",
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "get" {
		t.Fatalf("查询 Pin 响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	var pinResponse conversationPinResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &pinResponse); err != nil {
		t.Fatal(err)
	}
	if pinResponse.MessageID != conversationPinHandlerMessageID ||
		pinResponse.MessageVersion != 3 ||
		pinResponse.Version != 2 {
		t.Fatal("Pin 响应没有返回源消息编号及两个版本字段")
	}
	if strings.Contains(recorder.Body.String(), "当前固定回答") ||
		strings.Contains(recorder.Body.String(), "content") {
		t.Fatal("Pin 响应不应复制消息正文")
	}

	recorder = performConversationPinHandlerRequest(
		t,
		handler,
		http.MethodPut,
		path,
		`{"message_id":"`+conversationPinHandlerMessageID+`","message_version":3,"expected_version":0}`,
		true,
	)
	if recorder.Code != http.StatusCreated || serviceFake.operation != "set" {
		t.Fatalf("首次设置 Pin 应返回 201：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedUserID != conversationPinHandlerUserID ||
		serviceFake.receivedConversationID != conversationPinHandlerConversationID ||
		serviceFake.receivedInput.ExpectedVersion != 0 ||
		serviceFake.receivedInput.MessageVersion != 3 {
		t.Fatal("Pin 设置没有传递认证用户、路径会话或版本信息")
	}

	recorder = performConversationPinHandlerRequest(
		t,
		handler,
		http.MethodPut,
		path,
		`{"message_id":"`+conversationPinHandlerMessageID+`","message_version":3,"expected_version":2}`,
		true,
	)
	if recorder.Code != http.StatusOK {
		t.Fatal("替换 Pin 应返回 200")
	}

	recorder = performConversationPinHandlerRequest(
		t,
		handler,
		http.MethodDelete,
		path,
		`{"expected_version":2}`,
		true,
	)
	if recorder.Code != http.StatusNoContent ||
		serviceFake.operation != "remove" ||
		serviceFake.receivedExpectedVersion != 2 {
		t.Fatalf("解除 Pin 响应或版本参数不正确：%d", recorder.Code)
	}
}

func TestConversationPinHandler_InvalidRequestsAndMissingAuthentication(t *testing.T) {
	path := "/conversations/" + conversationPinHandlerConversationID + "/pin"
	tests := []struct {
		name   string
		method string
		body   string
	}{
		{
			name:   "非法 JSON",
			method: http.MethodPut,
			body:   "{",
		},
		{
			name:   "缺少源消息版本",
			method: http.MethodPut,
			body:   `{"message_id":"` + conversationPinHandlerMessageID + `","expected_version":0}`,
		},
		{
			name:   "缺少 Pin 预期版本",
			method: http.MethodPut,
			body:   `{"message_id":"` + conversationPinHandlerMessageID + `","message_version":1}`,
		},
		{
			name:   "解除时缺少预期版本",
			method: http.MethodDelete,
			body:   `{}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := newConversationPinHandlerFakeService()
			handler := NewConversationPinHandler(serviceFake, zap.NewNop())
			recorder := performConversationPinHandlerRequest(
				t,
				handler,
				test.method,
				path,
				test.body,
				true,
			)
			if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
				t.Fatal("格式错误或缺少版本时应在 Handler 层返回 400")
			}
		})
	}

	serviceFake := newConversationPinHandlerFakeService()
	handler := NewConversationPinHandler(serviceFake, zap.NewNop())
	recorder := performConversationPinHandlerRequest(
		t,
		handler,
		http.MethodGet,
		path,
		"",
		false,
	)
	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusInternalServerError ||
		response.Code != "missing_context" ||
		serviceFake.operation != "" {
		t.Fatal("缺少认证上下文时不得访问业务服务")
	}
}

func TestConversationPinHandler_ErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		statusCode int
		code       string
	}{
		{
			name:       "资源不存在",
			err:        repository.ErrConversationPinNotFound,
			statusCode: http.StatusNotFound,
			code:       "conversation_pin_not_found",
		},
		{
			name:       "会话越权隐藏为不存在",
			err:        repository.ErrConversationNotFound,
			statusCode: http.StatusNotFound,
			code:       "conversation_not_found",
		},
		{
			name:       "版本冲突",
			err:        repository.ErrConversationPinVersionConflict,
			statusCode: http.StatusConflict,
			code:       "conversation_pin_version_conflict",
		},
		{
			name:       "源消息不允许固定",
			err:        repository.ErrConversationPinMessageInvalid,
			statusCode: http.StatusBadRequest,
			code:       "message_not_pin_eligible",
		},
		{
			name:       "账号禁用",
			err:        service.ErrUserDisabled,
			statusCode: http.StatusForbidden,
			code:       "user_disabled",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := newConversationPinHandlerFakeService()
			serviceFake.err = test.err
			handler := NewConversationPinHandler(serviceFake, zap.NewNop())
			path := "/conversations/" + conversationPinHandlerConversationID + "/pin"
			recorder := performConversationPinHandlerRequest(
				t,
				handler,
				http.MethodGet,
				path,
				"",
				true,
			)
			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != test.statusCode || response.Code != test.code {
				t.Fatalf("错误映射不正确：%d %+v", recorder.Code, response)
			}
		})
	}
}

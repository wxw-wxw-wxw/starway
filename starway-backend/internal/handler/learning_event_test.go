package handler

import (
	"context"           // 为学习事件 Handler 假服务提供上下文参数。
	"encoding/json"     // 检查列表 DTO 和稳定错误响应。
	"errors"            // 注入服务错误并检查响应状态。
	"net/http"          // 断言学习事件接口的 HTTP 状态码。
	"net/http/httptest" // 在内存中运行 Gin Handler。
	"strings"           // 构造 JSON 请求体和检查敏感字段。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造学习事件响应时间。

	"github.com/gin-gonic/gin" // 创建学习事件测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 设置认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造学习事件测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储分页结果和错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现 Handler 假业务服务。
)

const (
	learningEventHandlerUserID  = "11111111-1111-1111-1111-111111111111"
	learningEventHandlerEventID = "22222222-2222-2222-2222-222222222222"

	// learningEventHandlerKnowledgePointID 是事件关联的规范知识点编号。
	learningEventHandlerKnowledgePointID = "66666666-6666-6666-6666-666666666666"
)

type learningEventHandlerFakeService struct {
	page  *repository.LearningEventListPage
	event *model.LearningEvent

	err error

	operation string

	receivedUserID string

	receivedEventID string

	receivedVersion int

	receivedListInput service.ListLearningEventsInput
}

func (f *learningEventHandlerFakeService) ListLearningEvents(
	ctx context.Context,
	userID string,
	input service.ListLearningEventsInput,
) (*repository.LearningEventListPage, error) {
	f.operation = "list"
	f.receivedUserID = userID
	f.receivedListInput = input
	return f.page, f.err
}

func (f *learningEventHandlerFakeService) ResolveLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	return f.captureStatusOperation("resolve", userID, eventID, expectedVersion)
}

func (f *learningEventHandlerFakeService) RestoreLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	return f.captureStatusOperation("restore", userID, eventID, expectedVersion)
}

func (f *learningEventHandlerFakeService) DisputeLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	return f.captureStatusOperation("dispute", userID, eventID, expectedVersion)
}

func (f *learningEventHandlerFakeService) DeleteLearningEvent(
	ctx context.Context,
	userID string,
	eventID string,
) error {
	f.operation = "delete"
	f.receivedUserID = userID
	f.receivedEventID = eventID
	return f.err
}

func (f *learningEventHandlerFakeService) captureStatusOperation(
	operation string,
	userID string,
	eventID string,
	expectedVersion int,
) (*model.LearningEvent, error) {
	f.operation = operation
	f.receivedUserID = userID
	f.receivedEventID = eventID
	f.receivedVersion = expectedVersion
	return f.event, f.err
}

func newLearningEventHandlerFixture() (
	*LearningEventHandler,
	*learningEventHandlerFakeService,
) {
	now := time.Date(2026, time.September, 12, 1, 2, 3, 0, time.UTC)
	subject := "物理"
	stage := "高中"
	conversationID := "33333333-3333-3333-3333-333333333333"
	runID := "44444444-4444-4444-4444-444444444444"
	serviceFake := &learningEventHandlerFakeService{
		page: &repository.LearningEventListPage{
			Items: []model.LearningEvent{
				{
					ID:                  learningEventHandlerEventID,
					UserID:              learningEventHandlerUserID,
					Subject:             &subject,
					EducationStage:      &stage,
					KnowledgePointKey:   "physics.kinematics.acceleration",
					KnowledgePointLabel: "匀加速直线运动",
					KnowledgePointID:    learningEventHandlerStringPointer(learningEventHandlerKnowledgePointID),
					EventType:           "repeated_confusion",
					EvidenceDirection:   model.LearningEventEvidenceDirectionNegative,
					EvidenceStrength:    model.LearningEventEvidenceStrengthMedium,
					Confidence:          0.8,
					Summary:             "混淆速度与加速度",
					SourceType:          model.LearningEventSourceMain,
					SourceID:            "55555555-5555-5555-5555-555555555555",
					ConversationID:      &conversationID,
					SourceAgentRunID:    &runID,
					Status:              model.LearningEventStatusActive,
					OccurredAt:          now,
					Version:             2,
					Embedding:           []float32{0.1, 0.2},
					EmbeddingModel:      learningEventHandlerStringPointer("internal-embedding-model"),
					EmbeddingVersion:    learningEventHandlerStringPointer("v1"),
					CreatedAt:           now,
					UpdatedAt:           now,
				},
			},
			Limit:   20,
			Offset:  0,
			Total:   1,
			HasMore: false,
		},
	}
	serviceFake.event = &serviceFake.page.Items[0]
	return NewLearningEventHandler(serviceFake, zap.NewNop()), serviceFake
}

func performLearningEventHandlerRequest(
	t *testing.T,
	handler *LearningEventHandler,
	method string,
	path string,
	body string,
	authenticated bool,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if authenticated {
		engine.Use(func(c *gin.Context) {
			c.Set(middleware.ContextUserID, learningEventHandlerUserID)
		})
	}
	engine.GET("/me/learning-events", handler.List)
	engine.POST("/me/learning-events/:event_id/resolve", handler.Resolve)
	engine.POST("/me/learning-events/:event_id/restore", handler.Restore)
	engine.POST("/me/learning-events/:event_id/dispute", handler.Dispute)
	engine.DELETE("/me/learning-events/:event_id", handler.Delete)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestLearningEventHandler_List_ReturnsPageWithoutEmbedding(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	serviceFake.page.Limit = 10
	serviceFake.page.Offset = 2
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/learning-events?subject=%E7%89%A9%E7%90%86&limit=10&offset=2&status=active",
		"",
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "list" {
		t.Fatalf("列表响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedUserID != learningEventHandlerUserID ||
		serviceFake.receivedListInput.Limit != 10 ||
		serviceFake.receivedListInput.Offset != 2 ||
		serviceFake.receivedListInput.Subject == nil ||
		*serviceFake.receivedListInput.Subject != "物理" {
		t.Fatal("列表 Handler 未传递认证用户或查询条件")
	}
	var response learningEventListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 1 || response.Limit != 10 || response.Offset != 2 || response.HasMore ||
		len(response.Items) != 1 || response.Items[0].ID != learningEventHandlerEventID {
		t.Fatalf("分页或事件 DTO 不正确：%+v", response)
	}
	if response.Items[0].KnowledgePointID == nil ||
		*response.Items[0].KnowledgePointID != learningEventHandlerKnowledgePointID {
		t.Fatalf(
			"列表 DTO 应暴露事件的规范知识点编号：%+v",
			response.Items[0],
		)
	}
	if strings.Contains(recorder.Body.String(), "embedding") ||
		strings.Contains(recorder.Body.String(), "internal-embedding-model") {
		t.Fatal("用户 API 不应暴露向量或嵌入模型元数据")
	}
}

// TestLearningEventHandler_List_OmitsLegacyKnowledgePointID 验证历史事件缺少编号时省略字段。
func TestLearningEventHandler_List_OmitsLegacyKnowledgePointID(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	serviceFake.page.Items[0].KnowledgePointID = nil

	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/learning-events",
		"",
		true,
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("列表响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "knowledge_point_id") {
		t.Fatal("历史事件没有规范知识点编号时不应返回该字段")
	}
}

func TestLearningEventHandler_List_RejectsMalformedPagination(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/learning-events?limit=not-a-number",
		"",
		true,
	)
	if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
		t.Fatalf("非法分页必须在调用服务前返回 400：%d %s", recorder.Code, recorder.Body.String())
	}
}

func TestLearningEventHandler_StatusOperations_RequireVersionAndUseAuthenticatedUser(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		operation string
	}{
		{name: "斩掉", path: "/me/learning-events/" + learningEventHandlerEventID + "/resolve", operation: "resolve"},
		{name: "恢复", path: "/me/learning-events/" + learningEventHandlerEventID + "/restore", operation: "restore"},
		{name: "争议", path: "/me/learning-events/" + learningEventHandlerEventID + "/dispute", operation: "dispute"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newLearningEventHandlerFixture()
			recorder := performLearningEventHandlerRequest(
				t,
				handler,
				http.MethodPost,
				test.path,
				`{"expected_version":2}`,
				true,
			)
			if recorder.Code != http.StatusOK || serviceFake.operation != test.operation ||
				serviceFake.receivedVersion != 2 ||
				serviceFake.receivedUserID != learningEventHandlerUserID ||
				serviceFake.receivedEventID != learningEventHandlerEventID {
				t.Fatalf("状态操作未传递认证身份、路径事件或版本：%d %s %+v", recorder.Code, recorder.Body.String(), serviceFake)
			}
		})
	}
}

func TestLearningEventHandler_StatusOperations_RejectMissingExpectedVersion(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/learning-events/"+learningEventHandlerEventID+"/resolve",
		`{}`,
		true,
	)
	if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
		t.Fatalf("缺少 expected_version 应直接返回 400：%d %s", recorder.Code, recorder.Body.String())
	}
}

func TestLearningEventHandler_DeleteAndErrors(t *testing.T) {
	t.Run("删除成功", func(t *testing.T) {
		handler, serviceFake := newLearningEventHandlerFixture()
		recorder := performLearningEventHandlerRequest(
			t,
			handler,
			http.MethodDelete,
			"/me/learning-events/"+learningEventHandlerEventID,
			"",
			true,
		)
		if recorder.Code != http.StatusNoContent || serviceFake.operation != "delete" ||
			serviceFake.receivedUserID != learningEventHandlerUserID {
			t.Fatalf("删除成功响应不正确：%d %s", recorder.Code, recorder.Body.String())
		}
	})
	tests := []struct {
		name string
		err  error
		code int
	}{
		{name: "跨用户或不存在", err: repository.ErrLearningEventNotFound, code: http.StatusNotFound},
		{name: "版本冲突", err: repository.ErrLearningEventVersionConflict, code: http.StatusConflict},
		{name: "正式来源不可删", err: repository.ErrLearningEventNotDeletable, code: http.StatusConflict},
		{name: "重复状态操作", err: service.ErrLearningEventInvalidTransition, code: http.StatusConflict},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, serviceFake := newLearningEventHandlerFixture()
			serviceFake.err = test.err
			recorder := performLearningEventHandlerRequest(
				t,
				handler,
				http.MethodPost,
				"/me/learning-events/"+learningEventHandlerEventID+"/restore",
				`{"expected_version":2}`,
				true,
			)
			if recorder.Code != test.code {
				t.Fatalf("错误 %v 应映射到 %d，实际 %d：%s", test.err, test.code, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestLearningEventHandler_RejectsMissingAuthenticationContext(t *testing.T) {
	handler, _ := newLearningEventHandlerFixture()
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/learning-events",
		"",
		false,
	)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("缺失认证上下文应返回 500，实际为 %d", recorder.Code)
	}
}

func TestLearningEventHandler_MapsServiceNotFoundToSameResponse(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	serviceFake.err = repository.ErrLearningEventNotFound
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodPost,
		"/me/learning-events/"+learningEventHandlerEventID+"/resolve",
		`{"expected_version":2}`,
		true,
	)
	if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "learning_event_not_found") {
		t.Fatalf("资源不存在应按不可见映射：%d %s", recorder.Code, recorder.Body.String())
	}
}

func TestLearningEventHandler_RejectsUnknownServiceFailureWithoutLeaking(t *testing.T) {
	handler, serviceFake := newLearningEventHandlerFixture()
	serviceFake.err = errors.New("database internals")
	recorder := performLearningEventHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"/me/learning-events",
		"",
		true,
	)
	if recorder.Code != http.StatusInternalServerError || strings.Contains(recorder.Body.String(), "database internals") {
		t.Fatalf("内部错误不应泄漏底层信息：%d %s", recorder.Code, recorder.Body.String())
	}
}

func learningEventHandlerStringPointer(value string) *string {
	return &value
}

package handler

import (
	"context"           // 为画像 Handler 假服务提供上下文参数。
	"encoding/json"     // 构造 JSON PATCH 并检查响应 DTO。
	"net/http"          // 断言画像接口状态码。
	"net/http/httptest" // 在内存中执行 Gin Handler。
	"strings"           // 构造内存 HTTP 请求体。
	"testing"           // 提供 Go 测试框架。
	"time"              // 构造画像响应时间。

	"github.com/gin-gonic/gin" // 创建画像接口测试路由和上下文。
	"go.uber.org/zap"          // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 设置认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造画像测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造画像版本冲突等错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 实现画像 Handler 业务接口。
)

const learningProfileHandlerUserID = "11111111-1111-1111-1111-111111111111"

type learningProfileHandlerFakeService struct {
	profile *model.LearningProfile

	err error

	operation string

	receivedUserID string

	receivedExpectedVersion int

	receivedPatch service.LearningProfilePatch
}

func (f *learningProfileHandlerFakeService) GetProfile(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	f.operation = "get"
	f.receivedUserID = userID
	return f.profile, f.err
}

func (f *learningProfileHandlerFakeService) PatchProfile(
	ctx context.Context,
	userID string,
	expectedVersion int,
	patch service.LearningProfilePatch,
) (*model.LearningProfile, error) {
	f.operation = "patch"
	f.receivedUserID = userID
	f.receivedExpectedVersion = expectedVersion
	f.receivedPatch = patch
	return f.profile, f.err
}

func newLearningProfileHandlerFakeService() *learningProfileHandlerFakeService {
	now := time.Date(2026, time.September, 12, 1, 2, 3, 0, time.UTC)
	return &learningProfileHandlerFakeService{
		profile: &model.LearningProfile{
			UserID:                 learningProfileHandlerUserID,
			EducationStage:         stringPointer("university"),
			GradeLevel:             stringPointer("year_2"),
			PrimarySubject:         stringPointer("physics"),
			LearningGoal:           stringPointer("掌握力学"),
			DetailLevel:            model.LearningProfileDetailLevelStandard,
			GuidanceMode:           model.LearningProfileGuidanceModeHintFirst,
			PreferExamples:         true,
			PersonalizationEnabled: true,
			Version:                3,
			CreatedAt:              now,
			UpdatedAt:              now,
		},
	}
}

func performLearningProfileHandlerRequest(
	t *testing.T,
	handler *LearningProfileHandler,
	method string,
	body string,
	authenticated bool,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Any("/me/learning-profile", func(c *gin.Context) {
		if authenticated {
			c.Set(middleware.ContextUserID, learningProfileHandlerUserID)
		}
		switch c.Request.Method {
		case http.MethodGet:
			handler.Get(c)
		case http.MethodPatch:
			handler.Patch(c)
		}
	})
	request := httptest.NewRequest(
		method,
		"/me/learning-profile",
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestLearningProfileHandler_GetReturnsSafeDefaults(t *testing.T) {
	serviceFake := newLearningProfileHandlerFakeService()
	serviceFake.profile = &model.LearningProfile{
		UserID:                 learningProfileHandlerUserID,
		DetailLevel:            model.LearningProfileDetailLevelStandard,
		GuidanceMode:           model.LearningProfileGuidanceModeHintFirst,
		PersonalizationEnabled: true,
	}
	handler := NewLearningProfileHandler(serviceFake, zap.NewNop())
	recorder := performLearningProfileHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"",
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "get" {
		t.Fatalf("查询默认画像失败：%d %s", recorder.Code, recorder.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["version"] != float64(0) ||
		response["detail_level"] != model.LearningProfileDetailLevelStandard ||
		response["guidance_mode"] != model.LearningProfileGuidanceModeHintFirst ||
		response["personalization_enabled"] != true {
		t.Fatalf("返回的安全默认画像不正确：%s", recorder.Body.String())
	}
	if _, exists := response["created_at"]; exists {
		t.Fatal("未持久化的默认画像不应伪造创建时间")
	}
}

func TestLearningProfileHandler_PatchPreservesOmittedAndNullFields(t *testing.T) {
	serviceFake := newLearningProfileHandlerFakeService()
	handler := NewLearningProfileHandler(serviceFake, zap.NewNop())
	body := `{"user_id":"99999999-9999-4999-8999-999999999999","expected_version":3,"education_stage":null,"primary_subject":" physics ","learning_goal":"","prefer_examples":false}`
	recorder := performLearningProfileHandlerRequest(
		t,
		handler,
		http.MethodPatch,
		body,
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.operation != "patch" {
		t.Fatalf("画像 PATCH 响应不正确：%d %s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.receivedUserID != learningProfileHandlerUserID ||
		serviceFake.receivedExpectedVersion != 3 {
		t.Fatal("画像 PATCH 应使用认证上下文中的用户和请求版本")
	}
	if serviceFake.receivedPatch.EducationStage == nil ||
		serviceFake.receivedPatch.EducationStage.Value != nil {
		t.Fatal("显式 null 应被解释为清空画像字段")
	}
	if serviceFake.receivedPatch.GradeLevel != nil {
		t.Fatal("省略的字段应保持未提供状态")
	}
	if serviceFake.receivedPatch.PrimarySubject == nil ||
		serviceFake.receivedPatch.PrimarySubject.Value == nil ||
		*serviceFake.receivedPatch.PrimarySubject.Value != " physics " {
		t.Fatal("画像文本应原样交给业务层清理")
	}
	if serviceFake.receivedPatch.LearningGoal == nil ||
		serviceFake.receivedPatch.LearningGoal.Value == nil ||
		*serviceFake.receivedPatch.LearningGoal.Value != "" {
		t.Fatal("空字符串应保留为显式更新，而不是误判成字段缺省")
	}
	if serviceFake.receivedPatch.PreferExamples == nil ||
		*serviceFake.receivedPatch.PreferExamples {
		t.Fatal("显式 false 布尔值应保留为更新值")
	}
}

func TestLearningProfileHandler_RejectsMalformedRequests(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "非法 JSON",
			body: "{",
		},
		{
			name: "缺少预期版本",
			body: `{"detail_level":"detailed"}`,
		},
		{
			name: "文本字段类型错误",
			body: `{"expected_version":1,"education_stage":7}`,
		},
		{
			name: "枚举字段显式 null",
			body: `{"expected_version":1,"detail_level":null}`,
		},
		{
			name: "布尔字段显式 null",
			body: `{"expected_version":1,"prefer_examples":null}`,
		},
		{
			name: "布尔字段类型错误",
			body: `{"expected_version":1,"review_reminders":"yes"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := newLearningProfileHandlerFakeService()
			handler := NewLearningProfileHandler(serviceFake, zap.NewNop())
			recorder := performLearningProfileHandlerRequest(
				t,
				handler,
				http.MethodPatch,
				test.body,
				true,
			)
			if recorder.Code != http.StatusBadRequest || serviceFake.operation != "" {
				t.Fatal("画像请求不完整或字段类型错误时应返回 400")
			}
		})
	}

	serviceFake := newLearningProfileHandlerFakeService()
	handler := NewLearningProfileHandler(serviceFake, zap.NewNop())
	recorder := performLearningProfileHandlerRequest(
		t,
		handler,
		http.MethodGet,
		"",
		false,
	)
	if recorder.Code != http.StatusInternalServerError || serviceFake.operation != "" {
		t.Fatal("缺少认证上下文时不得访问画像业务服务")
	}
}

func TestLearningProfileHandler_ErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		statusCode int
		code       string
	}{
		{
			name:       "枚举无效",
			err:        service.ErrInvalidLearningProfileField,
			statusCode: http.StatusBadRequest,
			code:       "invalid_learning_profile",
		},
		{
			name:       "空更新",
			err:        repository.ErrLearningProfileEmptyPatch,
			statusCode: http.StatusBadRequest,
			code:       "empty_learning_profile_patch",
		},
		{
			name:       "画像不存在",
			err:        repository.ErrLearningProfileNotFound,
			statusCode: http.StatusNotFound,
			code:       "learning_profile_not_found",
		},
		{
			name:       "版本冲突",
			err:        repository.ErrLearningProfileVersionConflict,
			statusCode: http.StatusConflict,
			code:       "learning_profile_version_conflict",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := newLearningProfileHandlerFakeService()
			serviceFake.err = test.err
			handler := NewLearningProfileHandler(serviceFake, zap.NewNop())
			recorder := performLearningProfileHandlerRequest(
				t,
				handler,
				http.MethodGet,
				"",
				true,
			)
			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != test.statusCode || response.Code != test.code {
				t.Fatalf("画像错误映射不正确：%d %+v", recorder.Code, response)
			}
		})
	}
}

func stringPointer(value string) *string {
	return &value
}

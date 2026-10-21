package handler

import (
	"context"           // 记录业务调用上下文。
	"encoding/json"     // 解析响应正文并比对字段集合。
	"errors"            // 构造并判定模拟业务错误。
	"net/http"          // 设置测试请求方法并断言响应状态。
	"net/http/httptest" // 创建不依赖真实网络的测试请求。
	"strings"           // 组装请求体与检查响应正文。
	"testing"           // 提供 Go 测试能力。
	"time"              // 构造固定时间字段。

	"github.com/gin-gonic/gin"         // 创建最小化测试上下文与路由参数。
	"go.uber.org/zap"                  // 构造可观测的测试日志器。
	"go.uber.org/zap/zapcore"          // 设置捕获日志级别。
	"go.uber.org/zap/zaptest/observer" // 捕获日志条目，核对脱敏边界。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造澄清事实。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储哨兵与运行结果。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 构造业务输入输出与错误。
)

const (
	imageClarificationHandlerUserID = "9a7f0f4c-6b1e-4f2a-9c3d-5e8b7a6c5d41"

	imageClarificationHandlerClarificationID = "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f"

	imageClarificationHandlerSourceMessageID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f"

	imageClarificationHandlerConversationID = "2b3c4d5e-6f70-4a1b-8c2d-3e4f5a6b7c8d"

	imageClarificationHandlerRequestID = "clar-answer-request-1"

	imageClarificationHandlerQuestion = "请问题干最后一行写的是什么？"

	imageClarificationHandlerAnswer = "题干最后一行写的是求 ∠ABC"

	imageClarificationHandlerRoute = "/api/v1/image-clarifications/:clarification_id/answers"
)

// imageClarificationHandlerServiceFake 记录业务调用并返回固定结果。
type imageClarificationHandlerServiceFake struct {
	result *service.ImageClarificationAnswerResult

	err error

	calls []imageClarificationHandlerCall
}

type imageClarificationHandlerCall struct {
	userID string

	input service.ImageClarificationAnswerInput
}

func (f *imageClarificationHandlerServiceFake) Answer(
	_ context.Context,
	userID string,
	input service.ImageClarificationAnswerInput,
) (*service.ImageClarificationAnswerResult, error) {
	f.calls = append(
		f.calls,
		imageClarificationHandlerCall{userID: userID, input: input},
	)

	if f.err != nil {
		return nil, f.err
	}

	if f.result == nil {
		return nil, errors.New("测试夹具缺少业务结果")
	}

	return f.result, nil
}

// imageClarificationHandlerResolvedAt 是夹具里固定的解决时间。
func imageClarificationHandlerResolvedAt() time.Time {
	return time.Date(2026, time.September, 29, 10, 0, 0, 0, time.UTC)
}

// imageClarificationHandlerResult 构造一次首次回答成功的结果。
func imageClarificationHandlerResult() *service.ImageClarificationAnswerResult {
	answer := imageClarificationHandlerAnswer
	resolvedAt := imageClarificationHandlerResolvedAt()
	sourceRunID := "7c8d9e0f-1a2b-4c3d-9e4f-5a6b7c8d9e0f"

	return &service.ImageClarificationAnswerResult{
		Clarification: model.ImageClarification{
			ID:                    imageClarificationHandlerClarificationID,
			ConversationID:        imageClarificationHandlerConversationID,
			SourceMessageID:       imageClarificationHandlerSourceMessageID,
			SourceRunID:           &sourceRunID,
			QuestionContent:       imageClarificationHandlerQuestion,
			AnswerContent:         &answer,
			Status:                model.ImageClarificationStatusResolved,
			AnswerRequestID:       imageClarificationHandlerStringPointer(imageClarificationHandlerRequestID),
			ContinuationRequestID: imageClarificationHandlerStringPointer(imageClarificationHandlerRequestID),
			ResolvedAt:            &resolvedAt,
			CreatedAt:             resolvedAt.Add(-time.Hour),
			UpdatedAt:             resolvedAt,
			Version:               2,
		},
		Turn: *conversationHandlerImageTurn(resolvedAt, 1),
	}
}

// imageClarificationHandlerStringPointer 返回字符串指针，供可空字段构造使用。
func imageClarificationHandlerStringPointer(value string) *string {
	return &value
}

// newImageClarificationHandlerFixture 构造处理器并捕获日志。
func newImageClarificationHandlerFixture(
	t *testing.T,
	clarificationService ImageClarificationService,
) (*ImageClarificationHandler, *observer.ObservedLogs) {
	t.Helper()

	core, logs := observer.New(zapcore.DebugLevel)

	clarificationHandler, err := NewImageClarificationHandler(
		clarificationService,
		zap.New(core),
	)
	if err != nil {
		t.Fatalf("构造澄清处理器失败: %v", err)
	}

	return clarificationHandler, logs
}

// performImageClarificationAnswerRequest 执行一次回答请求。
//
// 路径参数直接写入路由参数：处理器只读取 c.Param("clarification_id")，
// 带空白、URN 前缀这类非法编号放不进真实 URL，注入参数才能覆盖到校验分支。
func performImageClarificationAnswerRequest(
	t *testing.T,
	clarificationHandler *ImageClarificationHandler,
	clarificationID string,
	body string,
	withUser bool,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)

	context.Request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/image-clarifications/route-param-placeholder/answers",
		strings.NewReader(body),
	)
	context.Request.Header.Set("Content-Type", "application/json")

	// 与 RequestID 中间件写入的键完全一致：处理器只读取上下文里的值。
	context.Set("request_id", "http-request-1")

	context.Params = gin.Params{
		{Key: "clarification_id", Value: clarificationID},
	}

	if withUser {
		context.Set(middleware.ContextUserID, imageClarificationHandlerUserID)
	}

	clarificationHandler.Answer(context)

	return recorder
}

// decodeImageClarificationAnswerBody 把响应正文解析成顶层字段表。
func decodeImageClarificationAnswerBody(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) map[string]json.RawMessage {
	t.Helper()

	var body map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析回答响应失败: %v", err)
	}

	return body
}

// requireImageClarificationAnswerKeys 断言对象字段集合完全一致。
func requireImageClarificationAnswerKeys(
	t *testing.T,
	body map[string]json.RawMessage,
	label string,
	expected []string,
) {
	t.Helper()

	if len(body) != len(expected) {
		t.Fatalf(
			"%s 字段集合不一致：%v，期望 %v",
			label,
			imageClarificationHandlerKeys(body),
			expected,
		)
	}

	for _, key := range expected {
		if _, exists := body[key]; !exists {
			t.Fatalf(
				"%s 缺少字段 %s：%v",
				label,
				key,
				imageClarificationHandlerKeys(body),
			)
		}
	}
}

// imageClarificationHandlerKeys 返回对象的字段名列表，用于失败输出。
func imageClarificationHandlerKeys(
	body map[string]json.RawMessage,
) []string {
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}

	return keys
}

func TestImageClarificationHandler_AnswerCreatesOnFirstSuccess(t *testing.T) {
	serviceFake := &imageClarificationHandlerServiceFake{
		result: imageClarificationHandlerResult(),
	}
	clarificationHandler, _ := newImageClarificationHandlerFixture(
		t,
		serviceFake,
	)

	recorder := performImageClarificationAnswerRequest(
		t,
		clarificationHandler,
		imageClarificationHandlerClarificationID,
		`{"request_id":"`+imageClarificationHandlerRequestID+
			`","content":"`+imageClarificationHandlerAnswer+`"}`,
		true,
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"预期状态码 201，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if len(serviceFake.calls) != 1 {
		t.Fatalf("预期一次业务调用，实际为 %d", len(serviceFake.calls))
	}

	call := serviceFake.calls[0]
	if call.userID != imageClarificationHandlerUserID {
		t.Fatalf("用户编号必须来自认证上下文：%s", call.userID)
	}
	if call.input.ClarificationID != imageClarificationHandlerClarificationID ||
		call.input.RequestID != imageClarificationHandlerRequestID ||
		call.input.Answer != imageClarificationHandlerAnswer {
		t.Fatalf("业务层收到的输入不正确：%+v", call.input)
	}

	body := decodeImageClarificationAnswerBody(t, recorder)
	requireImageClarificationAnswerKeys(
		t,
		body,
		"顶层对象",
		[]string{"clarification", "continuation", "replayed"},
	)

	// 澄清对象逐字节冻结：字段集合、顺序与取值都是接口契约的一部分。
	expectedClarification := `{"id":"` +
		imageClarificationHandlerClarificationID +
		`","conversation_id":"` + imageClarificationHandlerConversationID +
		`","source_message_id":"` + imageClarificationHandlerSourceMessageID +
		`","question_content":"` + imageClarificationHandlerQuestion +
		`","answer_content":"` + imageClarificationHandlerAnswer +
		`","status":"resolved","resolved_at":"2026-09-29T10:00:00Z",` +
		`"version":2,"created_at":"2026-09-29T09:00:00Z",` +
		`"updated_at":"2026-09-29T10:00:00Z"}`

	if string(body["clarification"]) != expectedClarification {
		t.Fatalf(
			"澄清对象与契约不一致：\n实际 %s\n期望 %s",
			string(body["clarification"]),
			expectedClarification,
		)
	}

	if string(body["replayed"]) != "false" {
		t.Fatalf("首次成功必须标记为非重放：%s", string(body["replayed"]))
	}

	var continuation map[string]json.RawMessage
	if err := json.Unmarshal(body["continuation"], &continuation); err != nil {
		t.Fatalf("解析 continuation 失败: %v", err)
	}
	requireImageClarificationAnswerKeys(
		t,
		continuation,
		"continuation 对象",
		[]string{"user_message", "assistant_message", "run", "images"},
	)

	requireConversationHandlerBodyIsSafe(t, recorder.Body.String(), 1)
}

func TestImageClarificationHandler_AnswerReplaysWithOKStatus(t *testing.T) {
	result := imageClarificationHandlerResult()
	result.Replayed = true

	serviceFake := &imageClarificationHandlerServiceFake{result: result}
	clarificationHandler, _ := newImageClarificationHandlerFixture(
		t,
		serviceFake,
	)

	recorder := performImageClarificationAnswerRequest(
		t,
		clarificationHandler,
		imageClarificationHandlerClarificationID,
		`{"request_id":"`+imageClarificationHandlerRequestID+
			`","content":"`+imageClarificationHandlerAnswer+`"}`,
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"幂等重放预期状态码 200，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	// 重放不只靠状态码区分：正文里的 replayed 必须为真。
	body := decodeImageClarificationAnswerBody(t, recorder)
	if string(body["replayed"]) != "true" {
		t.Fatalf("重放响应没有标记 replayed：%s", recorder.Body.String())
	}

	requireConversationHandlerBodyIsSafe(t, recorder.Body.String(), 1)
}

func TestImageClarificationHandler_AnswerRejectsMalformedRequests(t *testing.T) {
	cases := []struct {
		name            string
		clarificationID string
		body            string
		withUser        bool
		status          int
		code            string

		// serviceErr 模拟业务层对取值级边界的拒绝：请求体结构没问题，但编号或
		// 回答不合法，由业务层收口。为 nil 表示处理器必须在读体阶段就挡住。
		serviceErr error
	}{
		{
			name:            "缺少认证",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"request_id":"r-1","content":"回答"}`,
			withUser:        false,
			status:          http.StatusUnauthorized,
			code:            "invalid_token",
		},
		{
			name:            "空请求体",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            "",
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
		},
		{
			name:            "请求体为 null",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            "null",
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
		},
		{
			name:            "未知字段",
			clarificationID: imageClarificationHandlerClarificationID,
			body: `{"request_id":"r-1","content":"回答",` +
				`"user_id":"` + imageClarificationHandlerUserID + `"}`,
			withUser: true,
			status:   http.StatusBadRequest,
			code:     "invalid_image_clarification_answer",
		},
		{
			name:            "多个 JSON 值",
			clarificationID: imageClarificationHandlerClarificationID,
			body: `{"request_id":"r-1","content":"回答"}` +
				`{"request_id":"r-2","content":"回答"}`,
			withUser: true,
			status:   http.StatusBadRequest,
			code:     "invalid_image_clarification_answer",
		},
		{
			name:            "错误类型",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"request_id":"r-1","content":3}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
		},
		{
			name:            "请求体是数组",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `[{"request_id":"r-1"}]`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
		},
		{
			name:            "请求编号不是字符串",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"request_id":7,"content":"回答"}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
		},
		{
			name:            "缺少请求编号",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"content":"回答"}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_agent_request_id",
			serviceErr:      service.ErrInvalidAgentRequestID,
		},
		{
			name:            "请求编号超长",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"request_id":"` + strings.Repeat("a", 101) + `","content":"回答"}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_agent_request_id",
			serviceErr:      service.ErrInvalidAgentRequestID,
		},
		{
			name:            "缺少回答",
			clarificationID: imageClarificationHandlerClarificationID,
			body:            `{"request_id":"r-1"}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_answer",
			serviceErr:      service.ErrInvalidImageClarificationAnswer,
		},
		{
			name:            "路径编号不是 UUID",
			clarificationID: "clarification-1",
			body:            `{"request_id":"r-1","content":"回答"}`,
			withUser:        true,
			status:          http.StatusBadRequest,
			code:            "invalid_image_clarification_id",
			serviceErr:      service.ErrInvalidImageClarificationID,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			serviceFake := &imageClarificationHandlerServiceFake{
				err: testCase.serviceErr,
			}
			clarificationHandler, _ := newImageClarificationHandlerFixture(
				t,
				serviceFake,
			)

			recorder := performImageClarificationAnswerRequest(
				t,
				clarificationHandler,
				testCase.clarificationID,
				testCase.body,
				testCase.withUser,
			)

			if recorder.Code != testCase.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d：%s",
					testCase.status,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatalf("解析错误响应失败: %v", err)
			}

			if response.Code != testCase.code {
				t.Fatalf(
					"预期错误码 %s，实际为 %s",
					testCase.code,
					response.Code,
				)
			}

			expectedCalls := 1
			if testCase.serviceErr == nil {
				expectedCalls = 0
			}
			if len(serviceFake.calls) != expectedCalls {
				t.Fatalf(
					"预期业务调用 %d 次，实际为 %d",
					expectedCalls,
					len(serviceFake.calls),
				)
			}
		})
	}
}

func TestImageClarificationHandler_AnswerMapsBusinessErrors(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		status  int
		code    string
		message string
	}{
		{
			name:    "澄清不存在或不属于用户",
			err:     repository.ErrImageClarificationNotFound,
			status:  http.StatusNotFound,
			code:    "image_clarification_not_found",
			message: "图片澄清记录不存在",
		},
		{
			name:    "澄清已解决但内容或编号不同",
			err:     repository.ErrImageClarificationConflict,
			status:  http.StatusConflict,
			code:    "image_clarification_conflict",
			message: "该澄清已经用其他回答或编号解决",
		},
		{
			name:    "澄清已废弃",
			err:     repository.ErrImageClarificationConflict,
			status:  http.StatusConflict,
			code:    "image_clarification_conflict",
			message: "该澄清已经用其他回答或编号解决",
		},
		{
			name:    "会话已有其他活跃主线",
			err:     repository.ErrAgentRunActiveConflict,
			status:  http.StatusConflict,
			code:    "agent_run_active",
			message: "该会话已有正在进行的回答",
		},
		{
			name:    "原图已过期",
			err:     repository.ErrAIImageExpired,
			status:  http.StatusConflict,
			code:    "ai_image_unavailable",
			message: "原图已不可用，请重新上传",
		},
		{
			name:    "原图进入删除流程",
			err:     repository.ErrAIImageNotBindable,
			status:  http.StatusConflict,
			code:    "ai_image_unavailable",
			message: "原图已不可用，请重新上传",
		},
		{
			name:    "原图不属于当前用户",
			err:     repository.ErrAIImageNotFound,
			status:  http.StatusConflict,
			code:    "ai_image_unavailable",
			message: "原图已不可用，请重新上传",
		},
		{
			name:    "依赖不可用",
			err:     repository.ErrImageClarificationUnavailable,
			status:  http.StatusServiceUnavailable,
			code:    "image_clarification_unavailable",
			message: "澄清服务暂时不可用，请稍后重试",
		},
		{
			name:    "回答文本非法",
			err:     repository.ErrImageClarificationAnswerInvalid,
			status:  http.StatusBadRequest,
			code:    "invalid_image_clarification_answer",
			message: "澄清回答格式无效",
		},
		{
			name:    "请求编号非法",
			err:     service.ErrInvalidAgentRequestID,
			status:  http.StatusBadRequest,
			code:    "invalid_agent_request_id",
			message: "请求编号格式无效",
		},
		{
			name:    "澄清编号非法",
			err:     service.ErrInvalidImageClarificationID,
			status:  http.StatusBadRequest,
			code:    "invalid_image_clarification_id",
			message: "澄清编号格式无效",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			serviceFake := &imageClarificationHandlerServiceFake{
				err: testCase.err,
			}
			clarificationHandler, logs := newImageClarificationHandlerFixture(
				t,
				serviceFake,
			)

			recorder := performImageClarificationAnswerRequest(
				t,
				clarificationHandler,
				imageClarificationHandlerClarificationID,
				`{"request_id":"`+imageClarificationHandlerRequestID+
					`","content":"`+imageClarificationHandlerAnswer+`"}`,
				true,
			)

			if recorder.Code != testCase.status {
				t.Fatalf(
					"预期状态码 %d，实际为 %d：%s",
					testCase.status,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			var response errorResponse
			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatalf("解析错误响应失败: %v", err)
			}

			if response.Code != testCase.code ||
				response.Message != testCase.message {
				t.Fatalf(
					"错误响应不正确：%+v，期望 %s / %s",
					response,
					testCase.code,
					testCase.message,
				)
			}

			// 对外正文不得回显回答、分析 JSON、对象键或底层错误文本。
			requireImageClarificationAnswerBodyIsSafe(t, recorder.Body.String())

			if testCase.status < http.StatusInternalServerError &&
				logs.Len() != 0 {
				t.Fatalf("可判定的业务错误不应写内部日志：%+v", logs.All())
			}
		})
	}
}

func TestImageClarificationHandler_AnswerHidesOwnership(t *testing.T) {
	// 跨用户与不存在共用同一个仓储哨兵：响应必须完全一致，不能变成存在性探测。
	responses := make([]string, 0, 2)

	for _, label := range []string{"不存在", "不属于当前用户"} {
		serviceFake := &imageClarificationHandlerServiceFake{
			err: repository.ErrImageClarificationNotFound,
		}
		clarificationHandler, _ := newImageClarificationHandlerFixture(
			t,
			serviceFake,
		)

		recorder := performImageClarificationAnswerRequest(
			t,
			clarificationHandler,
			imageClarificationHandlerClarificationID,
			`{"request_id":"`+imageClarificationHandlerRequestID+
				`","content":"`+imageClarificationHandlerAnswer+`"}`,
			true,
		)

		if recorder.Code != http.StatusNotFound {
			t.Fatalf(
				"%s 预期状态码 404，实际为 %d",
				label,
				recorder.Code,
			)
		}

		bodyText := recorder.Body.String()
		if strings.Contains(
			bodyText,
			imageClarificationHandlerClarificationID,
		) {
			t.Fatalf("%s 的响应回显了澄清编号：%s", label, bodyText)
		}

		responses = append(responses, bodyText)
	}

	if responses[0] != responses[1] {
		t.Fatalf(
			"跨用户与不存在的响应必须逐字节一致：%q / %q",
			responses[0],
			responses[1],
		)
	}
}

func TestImageClarificationHandler_AnswerLogsOnlySafeFields(t *testing.T) {
	// 底层驱动错误带 SQL 片段与约束名，日志与响应都不得出现它们。
	driverError := errors.New(
		`ERROR: insert or update on table "image_clarifications" violates ` +
			`foreign key constraint "image_clarifications_source_run_id_fkey"`,
	)

	serviceFake := &imageClarificationHandlerServiceFake{err: driverError}
	clarificationHandler, logs := newImageClarificationHandlerFixture(
		t,
		serviceFake,
	)

	recorder := performImageClarificationAnswerRequest(
		t,
		clarificationHandler,
		imageClarificationHandlerClarificationID,
		`{"request_id":"`+imageClarificationHandlerRequestID+
			`","content":"`+imageClarificationHandlerAnswer+`"}`,
		true,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"未知业务错误预期状态码 500，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	requireImageClarificationAnswerBodyIsSafe(t, recorder.Body.String())

	if logs.Len() != 1 {
		t.Fatalf("预期一条内部错误日志，实际为 %d", logs.Len())
	}

	entry := logs.All()[0]
	allowed := map[string]bool{
		"user_id":          true,
		"clarification_id": true,
		"request_id":       true,
	}

	contextMap := entry.ContextMap()

	for key := range contextMap {
		if !allowed[key] {
			t.Fatalf("内部错误日志出现了多余字段 %s", key)
		}
	}

	// HTTP 请求编号取的是中间件写入上下文的值，不另生成一个。
	if contextMap["user_id"] != imageClarificationHandlerUserID ||
		contextMap["clarification_id"] !=
			imageClarificationHandlerClarificationID ||
		contextMap["request_id"] != "http-request-1" {
		t.Fatalf("内部错误日志字段不正确：%+v", contextMap)
	}

	entryText := entry.Message
	for key, value := range contextMap {
		entryText += " " + key + "=" + jsonTextOf(value)
	}

	// 答案正文、分析 JSON、对象键与签名地址都不允许进入日志。
	for _, forbidden := range []string{
		imageClarificationHandlerAnswer,
		"image_clarifications_source_run_id_fkey",
		"foreign key constraint",
	} {
		if strings.Contains(entryText, forbidden) {
			t.Fatalf("内部错误日志泄露了 %q：%s", forbidden, entryText)
		}
	}
}

// jsonTextOf 把日志字段值转成可搜索文本。
func jsonTextOf(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}

	return string(encoded)
}

func TestImageClarificationHandler_AnswerGuardsUnavailableService(t *testing.T) {
	// 零值处理器：业务依赖与日志器都缺失。处理器必须失败关闭，而不是
	// 在空接口上调用方法崩溃。
	clarificationHandler := &ImageClarificationHandler{}

	recorder := performImageClarificationAnswerRequest(
		t,
		clarificationHandler,
		imageClarificationHandlerClarificationID,
		`{"request_id":"`+imageClarificationHandlerRequestID+
			`","content":"`+imageClarificationHandlerAnswer+`"}`,
		true,
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"缺少业务依赖预期状态码 503，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}
}

func TestImageClarificationHandler_ConstructorRejectsMissingDependencies(t *testing.T) {
	cases := []struct {
		name                 string
		clarificationService ImageClarificationService
		logger               *zap.Logger
	}{
		{
			name:                 "缺少业务服务",
			clarificationService: nil,
			logger:               zap.NewNop(),
		},
		{
			name: "缺少日志器",
			clarificationService: &imageClarificationHandlerServiceFake{
				result: imageClarificationHandlerResult(),
			},
			logger: nil,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clarificationHandler, err := NewImageClarificationHandler(
				testCase.clarificationService,
				testCase.logger,
			)

			if !errors.Is(
				err,
				ErrInvalidImageClarificationHandlerConfig,
			) {
				t.Fatalf("依赖缺失必须构造失败：%v", err)
			}
			if clarificationHandler != nil {
				t.Fatal("构造失败不应返回处理器")
			}
		})
	}
}

// requireImageClarificationAnswerBodyIsSafe 断言错误响应不含敏感字段与内部文本。
func requireImageClarificationAnswerBodyIsSafe(
	t *testing.T,
	body string,
) {
	t.Helper()

	for _, forbidden := range []string{
		"object_key",
		"sha256",
		"source_fingerprint",
		"analysis_json",
		"compact_projection",
		"model_name",
		"prompt_version",
		"preview_url",
		"read_url",
		"SQLSTATE",
		"constraint",
		imageClarificationHandlerAnswer,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("错误响应泄露了 %q：%s", forbidden, body)
		}
	}
}

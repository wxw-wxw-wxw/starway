package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// 本文件覆盖任务 4 内部图片访问端点的 HTTP 契约：
// 严格解析七字段请求体（含 renew 必须存在）、五个编号与 1..3 张图片的格式、
// 请求体上限、把服务层拒绝/依赖不可用映射到 404/503，以及成功响应与
// Python 端逐字段解析的精确形状（顶层恰好两个键、每条图片恰好十个键、
// 非续签不带签名地址、续签必须带地址）。
const agentRunImageAccessTestUserID = "11111111-1111-4111-8111-111111111111"

const agentRunImageAccessTestConversationID = "22222222-2222-4222-8222-222222222222"

const agentRunImageAccessTestRunID = "33333333-3333-4333-8333-333333333333"

const agentRunImageAccessTestMessageID = "44444444-4444-4444-8444-444444444444"

const agentRunImageAccessTestImageID = "55555555-5555-4555-8555-555555555555"

const agentRunImageAccessTestImageID2 = "66666666-6666-4666-8666-666666666666"

// fakeAgentRunImageAccessService 记录调用并把预设结果交给处理器。
type fakeAgentRunImageAccessService struct {
	calls int

	gotInput service.AgentRunImageAccessInput

	result *service.AgentRunImageAccessResult

	err error
}

func (f *fakeAgentRunImageAccessService) CheckAccess(
	ctx context.Context,
	input service.AgentRunImageAccessInput,
) (*service.AgentRunImageAccessResult, error) {

	f.calls++
	f.gotInput = input

	return f.result, f.err
}

// newAgentRunImageAccessTestRouter 构造挂载被测处理器的测试引擎。
func newAgentRunImageAccessTestRouter(
	t *testing.T,
	accessService AgentRunImageAccessService,
) *gin.Engine {
	t.Helper()

	handler, err := NewAgentRunImageAccessHandler(accessService)
	if err != nil {
		t.Fatalf("构造处理器失败：%v", err)
	}

	gin.SetMode(gin.TestMode)

	router := gin.New()

	router.POST(
		"/internal/v1/agent-run-image-access",
		handler.CheckAccess,
	)

	return router
}

// agentRunImageAccessValidPayload 返回一份形状完全合法的请求体映射。
func agentRunImageAccessValidPayload() map[string]any {
	return map[string]any{
		"user_id": agentRunImageAccessTestUserID,

		"conversation_id": agentRunImageAccessTestConversationID,

		"run_id": agentRunImageAccessTestRunID,

		"request_id": "req-20261007-task4-go",

		"message_id": agentRunImageAccessTestMessageID,

		"image_ids": []string{agentRunImageAccessTestImageID},

		"renew": false,
	}
}

// sendAgentRunImageAccessRequest 发送一次原始请求体请求。
func sendAgentRunImageAccessRequest(
	t *testing.T,
	router *gin.Engine,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	return recorder
}

// marshalAgentRunImageAccessPayload 把请求体映射序列化成 JSON 文本。
func marshalAgentRunImageAccessPayload(
	t *testing.T,
	payload map[string]any,
) string {
	t.Helper()

	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("序列化请求体失败：%v", err)
	}

	return string(encoded)
}

// decodeAgentRunImageAccessError 解出错误响应的 code。
func decodeAgentRunImageAccessError(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) string {
	t.Helper()

	var body struct {
		Code string `json:"code"`

		Message string `json:"message"`
	}

	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误响应不是 JSON：%v，内容=%q", err, recorder.Body.String())
	}

	if body.Message == "" {
		t.Fatal("错误响应必须带非空 message")
	}

	return body.Code
}

func TestNewAgentRunImageAccessHandler_RejectsNilService(
	t *testing.T,
) {
	handler, err := NewAgentRunImageAccessHandler(nil)

	if !errors.Is(err, ErrInvalidAgentRunImageAccessHandlerConfig) {
		t.Fatalf("空服务必须失败关闭：期望哨兵错误，实际 %v", err)
	}

	if handler != nil {
		t.Fatal("构造失败时必须返回空处理器")
	}
}

func TestAgentRunImageAccessHandler_RejectsMalformedRequests(
	t *testing.T,
) {
	cases := []struct {
		name string

		body func(t *testing.T) string

		expectedStatus int

		expectedCode string
	}{
		{
			name: "空请求体",
			body: func(t *testing.T) string {
				return ""
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "非法 JSON",
			body: func(t *testing.T) string {
				return "{not-json"
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "JSON 后带多余内容",
			body: func(t *testing.T) string {
				return marshalAgentRunImageAccessPayload(
					t,
					agentRunImageAccessValidPayload(),
				) + "{}"
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "未知字段",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["extra_field"] = "boom"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "缺少 renew",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				delete(payload, "renew")

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "renew 类型错误",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["renew"] = "false"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "user_id 非法",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["user_id"] = "not-a-uuid"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "conversation_id 非法",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["conversation_id"] = "22222222-2222-4222-8222"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "run_id 非法",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["run_id"] = "33333333_3333_4333_8333_333333333333"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "message_id 非法",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["message_id"] = ""

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "request_id 为空",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["request_id"] = "   "

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "request_id 超长",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["request_id"] = strings.Repeat("r", 101)

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "image_ids 为空",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["image_ids"] = []string{}

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "image_ids 超过三张",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["image_ids"] = []string{
					agentRunImageAccessTestImageID,
					agentRunImageAccessTestImageID2,
					"77777777-7777-4777-8777-777777777777",
					"88888888-8888-4888-8888-888888888888",
				}

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "image_ids 重复",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["image_ids"] = []string{
					agentRunImageAccessTestImageID,
					agentRunImageAccessTestImageID,
				}

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "image_ids 非规范编号",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["image_ids"] = []string{"abc"}

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "image_ids 类型错误",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["image_ids"] = "55555555-5555-4555-8555-555555555555"

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_image_access_request",
		},
		{
			name: "请求体超过上限",
			body: func(t *testing.T) string {
				payload := agentRunImageAccessValidPayload()
				payload["request_id"] = strings.Repeat(
					"r",
					agentRunImageAccessMaxRequestBodyBytes+1,
				)

				return marshalAgentRunImageAccessPayload(t, payload)
			},
			expectedStatus: http.StatusRequestEntityTooLarge,
			expectedCode:   "image_access_request_too_large",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			accessService := &fakeAgentRunImageAccessService{}

			router := newAgentRunImageAccessTestRouter(t, accessService)

			recorder := sendAgentRunImageAccessRequest(
				t,
				router,
				testCase.body(t),
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码不符：期望 %d，实际 %d，响应=%q",
					testCase.expectedStatus,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if code := decodeAgentRunImageAccessError(t, recorder); code != testCase.expectedCode {
				t.Fatalf(
					"错误 code 不符：期望 %q，实际 %q",
					testCase.expectedCode,
					code,
				)
			}

			if accessService.calls != 0 {
				t.Fatalf(
					"请求体未通过校验时不得调用服务：实际调用 %d 次",
					accessService.calls,
				)
			}
		})
	}
}

func TestAgentRunImageAccessHandler_NormalizesIDsAndTrimsRequestID(
	t *testing.T,
) {
	accessService := &fakeAgentRunImageAccessService{
		result: &service.AgentRunImageAccessResult{
			ObservedAt: time.Date(2026, 10, 7, 3, 4, 5, 0, time.UTC),

			Images: []service.AgentRunImageAccessImage{},
		},
	}

	router := newAgentRunImageAccessTestRouter(t, accessService)

	payload := agentRunImageAccessValidPayload()
	payload["user_id"] = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
	payload["conversation_id"] = "BBBBBBBB-BBBB-4BBB-8BBB-BBBBBBBBBBBB"
	payload["run_id"] = "CCCCCCCC-CCCC-4CCC-8CCC-CCCCCCCCCCCC"
	payload["message_id"] = "DDDDDDDD-DDDD-4DDD-8DDD-DDDDDDDDDDDD"
	payload["image_ids"] = []string{"EEEEEEEE-EEEE-4EEE-8EEE-EEEEEEEEEEEE"}
	payload["request_id"] = "  req-trimmed-by-handler  "
	payload["renew"] = true

	recorder := sendAgentRunImageAccessRequest(
		t,
		router,
		marshalAgentRunImageAccessPayload(t, payload),
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"合法请求应 200：实际 %d，响应=%q",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if accessService.calls != 1 {
		t.Fatalf("服务应被调用一次：实际 %d", accessService.calls)
	}

	got := accessService.gotInput

	if got.UserID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("user_id 应转小写：实际 %q", got.UserID)
	}

	if got.ConversationID != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
		t.Fatalf("conversation_id 应转小写：实际 %q", got.ConversationID)
	}

	if got.RunID != "cccccccc-cccc-4ccc-8ccc-cccccccccccc" {
		t.Fatalf("run_id 应转小写：实际 %q", got.RunID)
	}

	if got.MessageID != "dddddddd-dddd-4ddd-8ddd-dddddddddddd" {
		t.Fatalf("message_id 应转小写：实际 %q", got.MessageID)
	}

	if len(got.ImageIDs) != 1 ||
		got.ImageIDs[0] != "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee" {
		t.Fatalf("image_ids 应转小写：实际 %v", got.ImageIDs)
	}

	if got.RequestID != "req-trimmed-by-handler" {
		t.Fatalf("request_id 应去掉首尾空白：实际 %q", got.RequestID)
	}

	if !got.Renew {
		t.Fatal("renew=true 应原样传给服务")
	}
}

func TestAgentRunImageAccessHandler_KeepsRequestImageOrder(
	t *testing.T,
) {
	accessService := &fakeAgentRunImageAccessService{
		result: &service.AgentRunImageAccessResult{
			ObservedAt: time.Date(2026, 10, 7, 3, 4, 5, 0, time.UTC),

			Images: []service.AgentRunImageAccessImage{},
		},
	}

	router := newAgentRunImageAccessTestRouter(t, accessService)

	payload := agentRunImageAccessValidPayload()
	payload["image_ids"] = []string{
		agentRunImageAccessTestImageID2,
		agentRunImageAccessTestImageID,
	}
	payload["renew"] = false

	recorder := sendAgentRunImageAccessRequest(
		t,
		router,
		marshalAgentRunImageAccessPayload(t, payload),
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"合法请求应 200：实际 %d，响应=%q",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	got := accessService.gotInput.ImageIDs

	if len(got) != 2 ||
		got[0] != agentRunImageAccessTestImageID2 ||
		got[1] != agentRunImageAccessTestImageID {
		t.Fatalf("image_ids 应保持请求顺序：实际 %v", got)
	}
}

func TestAgentRunImageAccessHandler_MapsServiceErrors(
	t *testing.T,
) {
	cases := []struct {
		name string

		err error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "拒绝访问映射为 404",

			err: service.ErrAgentRunImageAccessDenied,

			expectedStatus: http.StatusNotFound,

			expectedCode: "image_access_denied",
		},
		{
			name: "依赖不可用映射为 503",

			err: service.ErrAgentRunImageAccessUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "image_access_unavailable",
		},
		{
			name: "未知错误也按依赖不可用失败关闭",

			err: errors.New("unexpected"),

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: "image_access_unavailable",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			accessService := &fakeAgentRunImageAccessService{
				err: testCase.err,
			}

			router := newAgentRunImageAccessTestRouter(t, accessService)

			recorder := sendAgentRunImageAccessRequest(
				t,
				router,
				marshalAgentRunImageAccessPayload(
					t,
					agentRunImageAccessValidPayload(),
				),
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码不符：期望 %d，实际 %d，响应=%q",
					testCase.expectedStatus,
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if code := decodeAgentRunImageAccessError(t, recorder); code != testCase.expectedCode {
				t.Fatalf(
					"错误 code 不符：期望 %q，实际 %q",
					testCase.expectedCode,
					code,
				)
			}
		})
	}
}

// decodeAgentRunImageAccessSuccess 解出成功响应并校验精确键集合。
func decodeAgentRunImageAccessSuccess(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) (time.Time, []map[string]any) {
	t.Helper()

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"成功响应应为 200：实际 %d，响应=%q",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if contentType := recorder.Header().Get("Content-Type"); !strings.HasPrefix(
		contentType,
		"application/json",
	) {
		t.Fatalf("成功响应应为 JSON：实际 Content-Type=%q", contentType)
	}

	if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
		t.Fatalf(
			"成功响应必须显式禁止缓存：实际 Cache-Control=%q",
			cacheControl,
		)
	}

	// 成功响应必须是紧凑编码：紧凑化前后字节数一致。
	var compacted bytes.Buffer

	if err := json.Compact(&compacted, recorder.Body.Bytes()); err != nil {
		t.Fatalf("成功响应不是合法 JSON：%v", err)
	}

	if compacted.Len() != recorder.Body.Len() {
		t.Fatalf(
			"成功响应必须是紧凑编码：原始 %d 字节，紧凑后 %d 字节",
			recorder.Body.Len(),
			compacted.Len(),
		)
	}

	if recorder.Body.Len() >= 32*1024 {
		t.Fatalf(
			"成功响应必须留在 Python 端 32 KiB 解析上限内：实际 %d 字节",
			recorder.Body.Len(),
		)
	}

	var payload map[string]json.RawMessage

	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("成功响应不是 JSON 对象：%v，内容=%q", err, recorder.Body.String())
	}

	if len(payload) != 2 {
		t.Fatalf(
			"成功响应顶层必须恰好 observed_at 与 images 两个键：实际 %d 个",
			len(payload),
		)
	}

	var observedAtText string
	if err := json.Unmarshal(payload["observed_at"], &observedAtText); err != nil {
		t.Fatalf("observed_at 应为字符串：%v", err)
	}

	observedAt, err := time.Parse(time.RFC3339Nano, observedAtText)
	if err != nil {
		t.Fatalf("observed_at 应为带时区 RFC3339：%v", err)
	}

	var images []map[string]any
	if err := json.Unmarshal(payload["images"], &images); err != nil {
		t.Fatalf("images 应为数组：%v", err)
	}

	expectedKeys := map[string]bool{
		"image_id": true,

		"ordinal": true,

		"state": true,

		"sha256": true,

		"mime_type": true,

		"size_bytes": true,

		"width": true,

		"height": true,

		"fetch_url": true,

		"url_expires_at": true,
	}

	for index, image := range images {
		if len(image) != len(expectedKeys) {
			t.Fatalf(
				"第 %d 条图片必须恰好十个契约键：实际 %d 个",
				index,
				len(image),
			)
		}

		for key := range expectedKeys {
			if _, ok := image[key]; !ok {
				t.Fatalf(
					"第 %d 条图片缺少契约键 %q",
					index,
					key,
				)
			}
		}
	}

	return observedAt, images
}

func TestAgentRunImageAccessHandler_ReturnsContractShapeWithoutRenew(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 4, 5, 123456789, time.UTC)

	accessService := &fakeAgentRunImageAccessService{
		result: &service.AgentRunImageAccessResult{
			ObservedAt: observedAt,

			Images: []service.AgentRunImageAccessImage{
				{
					ImageID: agentRunImageAccessTestImageID,

					Ordinal: 1,

					State: "accessible",

					SHA256: "abababababababababababababababababababababababababababababababab",

					MIMEType: "image/png",

					SizeBytes: 2048,

					Width: 640,

					Height: 480,
				},
				{
					ImageID: agentRunImageAccessTestImageID2,

					Ordinal: 2,

					State: "deleted",

					SHA256: "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd",

					MIMEType: "image/jpeg",

					SizeBytes: 4096,

					Width: 800,

					Height: 600,
				},
			},
		},
	}

	router := newAgentRunImageAccessTestRouter(t, accessService)

	payload := agentRunImageAccessValidPayload()
	payload["image_ids"] = []string{
		agentRunImageAccessTestImageID,
		agentRunImageAccessTestImageID2,
	}
	payload["renew"] = false

	recorder := sendAgentRunImageAccessRequest(
		t,
		router,
		marshalAgentRunImageAccessPayload(t, payload),
	)

	gotObservedAt, images := decodeAgentRunImageAccessSuccess(t, recorder)

	if !gotObservedAt.Equal(observedAt) {
		t.Fatalf(
			"observed_at 不符：期望 %s，实际 %s",
			observedAt,
			gotObservedAt,
		)
	}

	if len(images) != 2 {
		t.Fatalf("应返回两条图片：实际 %d", len(images))
	}

	if images[0]["image_id"] != agentRunImageAccessTestImageID {
		t.Fatalf("第一条 image_id 不符：实际 %v", images[0]["image_id"])
	}

	if images[0]["state"] != "accessible" {
		t.Fatalf("第一条 state 不符：实际 %v", images[0]["state"])
	}

	if images[0]["sha256"] != "abababababababababababababababababababababababababababababababab" {
		t.Fatalf("第一条 sha256 不符：实际 %v", images[0]["sha256"])
	}

	if images[1]["state"] != "deleted" {
		t.Fatalf("第二条 state 不符：实际 %v", images[1]["state"])
	}

	if images[0]["fetch_url"] != nil || images[1]["fetch_url"] != nil {
		t.Fatal("非续签响应不得携带签名地址")
	}

	if images[0]["url_expires_at"] != nil || images[1]["url_expires_at"] != nil {
		t.Fatal("非续签响应不得携带地址到期时间")
	}
}

func TestAgentRunImageAccessHandler_ReturnsSignedURLsOnRenew(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 4, 5, 0, time.UTC)

	expiresAt := time.Date(2026, 10, 7, 3, 9, 7, 500000000, time.UTC)

	accessService := &fakeAgentRunImageAccessService{
		result: &service.AgentRunImageAccessResult{
			ObservedAt: observedAt,

			Images: []service.AgentRunImageAccessImage{
				{
					ImageID: agentRunImageAccessTestImageID,

					Ordinal: 1,

					State: "accessible",

					SHA256: "abababababababababababababababababababababababababababababababab",

					MIMEType: "image/png",

					SizeBytes: 2048,

					Width: 640,

					Height: 480,

					FetchURL: stringPointer(
						"https://storage.invalid/starway/object-a?signature=abc",
					),

					URLExpiresAt: &expiresAt,
				},
			},
		},
	}

	router := newAgentRunImageAccessTestRouter(t, accessService)

	payload := agentRunImageAccessValidPayload()
	payload["renew"] = true

	recorder := sendAgentRunImageAccessRequest(
		t,
		router,
		marshalAgentRunImageAccessPayload(t, payload),
	)

	_, images := decodeAgentRunImageAccessSuccess(t, recorder)

	if len(images) != 1 {
		t.Fatalf("应返回一条图片：实际 %d", len(images))
	}

	fetchURL, ok := images[0]["fetch_url"].(string)
	if !ok || fetchURL == "" {
		t.Fatalf("续签响应必须携带签名地址：实际 %v", images[0]["fetch_url"])
	}

	if strings.ContainsAny(fetchURL, " \t\r\n") {
		t.Fatalf("签名地址不得含空白：实际 %q", fetchURL)
	}

	expiresText, ok := images[0]["url_expires_at"].(string)
	if !ok || expiresText == "" {
		t.Fatalf("续签响应必须携带地址到期时间：实际 %v", images[0]["url_expires_at"])
	}

	parsedExpiresAt, err := time.Parse(time.RFC3339Nano, expiresText)
	if err != nil {
		t.Fatalf("url_expires_at 应为带时区 RFC3339：%v", err)
	}

	if !parsedExpiresAt.Equal(expiresAt) {
		t.Fatalf(
			"url_expires_at 不符：期望 %s，实际 %s",
			expiresAt,
			parsedExpiresAt,
		)
	}

	if !parsedExpiresAt.After(observedAt) {
		t.Fatal("url_expires_at 必须晚于 observed_at")
	}
}

func TestAgentRunImageAccessHandler_BoundsEncodedResponseSize(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 4, 5, 0, time.UTC)

	expiresAt := time.Date(2026, 10, 7, 3, 9, 7, 0, time.UTC)

	// 用与处理器完全相同的响应结构测出"空地址"基准长度：签名地址逐字
	// 追加，正好把编码后的总长度精确落到 8 KiB 边界上。
	baseline := agentRunImageAccessResponse{
		ObservedAt: formatAgentRunImageAccessTime(observedAt),

		Images: []agentRunImageAccessImageResponse{
			{
				ImageID: agentRunImageAccessTestImageID,

				Ordinal: 1,

				State: "accessible",

				SHA256: strings.Repeat("ab", 32),

				MIMEType: "image/png",

				SizeBytes: 2048,

				Width: 640,

				Height: 480,

				FetchURL: stringPointer(""),

				URLExpiresAt: stringPointer(
					formatAgentRunImageAccessTime(expiresAt),
				),
			},
		},
	}

	encoded, err := json.Marshal(baseline)
	if err != nil {
		t.Fatalf("基准响应编码失败：%v", err)
	}

	const signaturePrefix = "https://storage.invalid/t4?signature="

	const signatureMarker = "t4-size-marker-"

	padding := agentRunImageAccessMaxResponseBytes -
		len(encoded) -
		len(signaturePrefix) -
		len(signatureMarker)
	if padding <= 0 {
		t.Fatalf("基准响应过大，无法构造边界用例：%d 字节", len(encoded))
	}

	exactURL := signaturePrefix + signatureMarker + strings.Repeat("a", padding)

	routerFor := func(t *testing.T, fetchURL string) *gin.Engine {
		t.Helper()

		return newAgentRunImageAccessTestRouter(
			t,
			&fakeAgentRunImageAccessService{
				result: &service.AgentRunImageAccessResult{
					ObservedAt: observedAt,

					Images: []service.AgentRunImageAccessImage{
						{
							ImageID: agentRunImageAccessTestImageID,

							Ordinal: 1,

							State: "accessible",

							SHA256: strings.Repeat("ab", 32),

							MIMEType: "image/png",

							SizeBytes: 2048,

							Width: 640,

							Height: 480,

							FetchURL: stringPointer(fetchURL),

							URLExpiresAt: &expiresAt,
						},
					},
				},
			},
		)
	}

	payload := agentRunImageAccessValidPayload()
	payload["renew"] = true

	t.Run("恰好命中上限仍完整输出", func(t *testing.T) {
		router := routerFor(t, exactURL)

		recorder := sendAgentRunImageAccessRequest(
			t,
			router,
			marshalAgentRunImageAccessPayload(t, payload),
		)

		if recorder.Code != http.StatusOK {
			t.Fatalf(
				"恰好 %d 字节的成功响应应输出：实际 %d，响应=%q",
				agentRunImageAccessMaxResponseBytes,
				recorder.Code,
				recorder.Body.String(),
			)
		}

		if recorder.Body.Len() != agentRunImageAccessMaxResponseBytes {
			t.Fatalf(
				"边界响应应恰为 %d 字节：实际 %d",
				agentRunImageAccessMaxResponseBytes,
				recorder.Body.Len(),
			)
		}

		if !strings.Contains(recorder.Body.String(), signatureMarker) {
			t.Fatal("边界响应必须完整携带签名地址")
		}
	})

	t.Run("超限返回固定错误且不输出部分签名", func(t *testing.T) {
		router := routerFor(t, exactURL+"x")

		recorder := sendAgentRunImageAccessRequest(
			t,
			router,
			marshalAgentRunImageAccessPayload(t, payload),
		)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf(
				"超限响应必须失败关闭为 503：实际 %d，响应=%q",
				recorder.Code,
				recorder.Body.String(),
			)
		}

		if code := decodeAgentRunImageAccessError(t, recorder); code != "image_access_unavailable" {
			t.Fatalf("超限必须返回固定依赖不可用错误：实际 %q", code)
		}

		if strings.Contains(recorder.Body.String(), signatureMarker) {
			t.Fatalf(
				"超限响应不得输出任何部分签名：响应=%q",
				recorder.Body.String(),
			)
		}
	})
}

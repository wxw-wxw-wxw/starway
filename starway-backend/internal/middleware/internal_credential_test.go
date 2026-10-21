package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 本文件覆盖任务 4 内部凭据中间件的失败关闭行为：
// 头部缺失、取值错误、未配置密钥时必须 401 且不进入下游；
// 只有逐字节相等的凭据才放行。比较用常量时间实现，行为上只验证
// "相等放行、不等拒绝"这一可观测契约，不试图验证耗时。
const internalCredentialTestSecret = "starway-internal-credential-test-secret-0123456789"

// newInternalCredentialTestRouter 构造只挂一条内部路由的测试引擎。
func newInternalCredentialTestRouter(
	configuredSecret string,
	downstream gin.HandlerFunc,
) *gin.Engine {
	gin.SetMode(gin.TestMode)

	router := gin.New()

	router.POST(
		"/internal/v1/agent-run-image-access",
		InternalCredential(configuredSecret),
		downstream,
	)

	return router
}

// performInternalCredentialRequest 发送一次带指定头部取值的请求。
func performInternalCredentialRequest(
	t *testing.T,
	router *gin.Engine,
	headerValues []string,
) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		nil,
	)

	for _, value := range headerValues {
		request.Header.Add(
			InternalCredentialHeader,
			value,
		)
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	return recorder
}

// decodeInternalCredentialBody 解出 401 响应体的 code 与 message。
func decodeInternalCredentialBody(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) (string, string) {
	t.Helper()

	var body struct {
		Code string `json:"code"`

		Message string `json:"message"`
	}

	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应体不是 JSON：%v，内容=%q", err, recorder.Body.String())
	}

	return body.Code, body.Message
}

func TestInternalCredentialMiddleware_AcceptsExactSecret(
	t *testing.T,
) {
	downstreamCalled := false

	router := newInternalCredentialTestRouter(
		internalCredentialTestSecret,
		func(c *gin.Context) {
			downstreamCalled = true
			c.Status(http.StatusNoContent)
		},
	)

	recorder := performInternalCredentialRequest(
		t,
		router,
		[]string{internalCredentialTestSecret},
	)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf(
			"正确凭据应放行：期望 %d，实际 %d，响应=%q",
			http.StatusNoContent,
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !downstreamCalled {
		t.Fatal("正确凭据应进入下游处理器")
	}
}

func TestInternalCredentialMiddleware_RejectsWrongCredential(
	t *testing.T,
) {
	cases := []struct {
		name string

		configuredSecret string

		headerValues []string
	}{
		{
			name:             "缺少头部",
			configuredSecret: internalCredentialTestSecret,
		},
		{
			name:             "空取值",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{""},
		},
		{
			name:             "取值错误",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{"wrong-secret"},
		},
		{
			name:             "前缀相同但更短",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{internalCredentialTestSecret[:10]},
		},
		{
			name:             "尾部带空格",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{internalCredentialTestSecret + " "},
		},
		{
			name:             "首部带空格",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{" " + internalCredentialTestSecret},
		},
		{
			name:             "大小写变化",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{"STARWAY-INTERNAL-CREDENTIAL-TEST-SECRET-0123456789"},
		},
		{
			name:             "未配置密钥且不带头部",
			configuredSecret: "",
		},
		{
			name:             "未配置密钥且带任意取值",
			configuredSecret: "",
			headerValues:     []string{internalCredentialTestSecret},
		},
		{
			name:             "首值为错误取值",
			configuredSecret: internalCredentialTestSecret,
			headerValues:     []string{"wrong-secret", internalCredentialTestSecret},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			downstreamCalled := false

			router := newInternalCredentialTestRouter(
				testCase.configuredSecret,
				func(c *gin.Context) {
					downstreamCalled = true
					c.Status(http.StatusNoContent)
				},
			)

			recorder := performInternalCredentialRequest(
				t,
				router,
				testCase.headerValues,
			)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"错误凭据必须 401：实际 %d，响应=%q",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if downstreamCalled {
				t.Fatal("凭据未通过时不得进入下游处理器")
			}

			code, message := decodeInternalCredentialBody(t, recorder)

			if code != "invalid_internal_credential" {
				t.Fatalf(
					"401 响应 code 应为 invalid_internal_credential：实际 %q",
					code,
				)
			}

			if message == "" {
				t.Fatal("401 响应必须带非空 message")
			}
		})
	}
}

func TestInternalCredentialMiddleware_UsesFirstHeaderValue(
	t *testing.T,
) {
	// HTTP 头部允许重复：这里锁定"只看第一个取值"的确定行为，
	// 第二值是不是正确凭据都不能救回第一个错误取值。
	downstreamCalled := false

	router := newInternalCredentialTestRouter(
		internalCredentialTestSecret,
		func(c *gin.Context) {
			downstreamCalled = true
			c.Status(http.StatusNoContent)
		},
	)

	recorder := performInternalCredentialRequest(
		t,
		router,
		[]string{internalCredentialTestSecret, "wrong-secret"},
	)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf(
			"首值正确时应放行：实际 %d，响应=%q",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !downstreamCalled {
		t.Fatal("首值正确时应进入下游处理器")
	}
}

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// setCookieValues 返回响应里全部 Set-Cookie 原始取值。
func setCookieValues(
	recorder *httptest.ResponseRecorder,
) []string {

	return recorder.Result().Header.Values(
		"Set-Cookie",
	)
}

// findSetCookie 按名称查找响应里的 Cookie。
//
// 同时返回解析后的 Cookie 与原始响应头取值：属性看解析结果，Max-Age 这类
// 不参与往返比较的属性只能看原文。
func findSetCookie(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	name string,
) (*http.Cookie, string) {

	t.Helper()

	for _, rawValue := range setCookieValues(recorder) {

		cookie, err := http.ParseSetCookie(rawValue)

		if err != nil {

			t.Fatalf(
				"无法解析 Set-Cookie 响应头: %v",
				err,
			)
		}

		if cookie.Name == name {
			return cookie, rawValue
		}
	}

	t.Fatalf(
		"响应缺少 %s Cookie",
		name,
	)

	return nil, ""
}

// assertNoCookiesWritten 断言响应没有写出任何 Cookie。
//
// 失败响应绝不能清除或覆盖旧 Cookie：晚到的失败会抹掉其他请求刚写入的新凭据。
func assertNoCookiesWritten(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) {

	t.Helper()

	if values := setCookieValues(recorder); len(values) != 0 {

		t.Fatalf(
			"响应不应写出任何 Cookie，实际写出 %d 枚",
			len(values),
		)
	}
}

// assertCookieAttributes 断言一枚 Cookie 的公共安全属性。
func assertCookieAttributes(
	t *testing.T,
	cookie *http.Cookie,
	rawValue string,
	value string,
	httpOnly bool,
	production bool,
) {

	t.Helper()

	if cookie.Value != value {

		t.Fatal(
			"Cookie 取值与业务层返回的凭据不一致",
		)
	}

	if cookie.Path != "/" {

		t.Fatalf(
			"期望 Cookie 路径为 /，实际为 %s",
			cookie.Path,
		)
	}

	if cookie.Domain != "" {

		t.Fatal(
			"Cookie 不得设置 Domain：它必须只属于当前主机",
		)
	}

	if cookie.SameSite != http.SameSiteStrictMode {

		t.Fatal(
			"期望 SameSite=Strict",
		)
	}

	if cookie.HttpOnly != httpOnly {

		t.Fatalf(
			"期望 HttpOnly=%t，实际为 %t",
			httpOnly,
			cookie.HttpOnly,
		)
	}

	if cookie.Secure != production {

		t.Fatalf(
			"期望 Secure=%t，实际为 %t",
			production,
			cookie.Secure,
		)
	}

	// 到期时间只能是数据库给出的绝对时间：本机时钟偏差会让数据库里仍然有效的
	// 会话在浏览器侧提前失效，因此不允许用本机时间换算出的 Max-Age。
	if !cookie.Expires.Equal(testSessionExpiresAt) {

		t.Fatalf(
			"期望 Cookie 到期时间为数据库返回的绝对时间，实际为 %s",
			cookie.Expires.UTC(),
		)
	}

	if strings.Contains(
		strings.ToLower(rawValue),
		"max-age",
	) {

		t.Fatal(
			"不得设置 Max-Age：它只能由本机时钟计算，多实例时钟偏差会让有效会话提前过期",
		)
	}
}

// assertLoginCookies 断言登录成功写出的两枚 Cookie 名称、取值与属性。
func assertLoginCookies(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	refreshToken string,
	csrfValue string,
) {

	t.Helper()

	if values := setCookieValues(recorder); len(values) != 2 {

		t.Fatalf(
			"登录成功应写出两枚 Cookie，实际写出 %d 枚",
			len(values),
		)
	}

	refreshCookie, refreshRawValue := findSetCookie(
		t,
		recorder,
		productionRefreshCookieName,
	)

	assertCookieAttributes(
		t,
		refreshCookie,
		refreshRawValue,
		refreshToken,
		true,
		true,
	)

	csrfCookie, csrfRawValue := findSetCookie(
		t,
		recorder,
		productionCSRFCookieName,
	)

	assertCookieAttributes(
		t,
		csrfCookie,
		csrfRawValue,
		csrfValue,
		false,
		true,
	)
}

// TestAuthHandler_CookieAttributes_Production 验证生产模式两枚 Cookie 的属性。
func TestAuthHandler_CookieAttributes_Production(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	recorder := httptest.NewRecorder()

	context, _ := gin.CreateTestContext(
		recorder,
	)

	settings := testAuthSettings()

	settings.writeLoginCookies(
		context,
		"test-refresh-token",
		"test-csrf-value",
		testSessionExpiresAt,
	)

	assertLoginCookies(
		t,
		recorder,
		"test-refresh-token",
		"test-csrf-value",
	)

	// __Host- 前缀不是装饰：浏览器会拒绝任何不带 Secure、带 Domain 或路径不为 /
	// 的同名 Cookie，因此名称本身就是这几条属性的运行时校验。
	refreshCookie, _ := findSetCookie(
		t,
		recorder,
		productionRefreshCookieName,
	)

	if !strings.HasPrefix(
		refreshCookie.Name,
		"__Host-",
	) {

		t.Fatalf(
			"生产模式刷新 Cookie 必须带 __Host- 前缀，实际为 %s",
			refreshCookie.Name,
		)
	}
}

// TestAuthHandler_CookieAttributes_Local 验证本地模式改用非前缀且不安全的 Cookie。
//
// 本地是明文 HTTP，带 __Host- 前缀的 Cookie 必须是 Secure，浏览器会直接丢弃，
// 因此本地模式必须换名称并关掉 Secure；这条路径只允许出现在显式 local 模式。
func TestAuthHandler_CookieAttributes_Local(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	recorder := httptest.NewRecorder()

	context, _ := gin.CreateTestContext(
		recorder,
	)

	settings := AuthSettings{
		AllowedOrigin: "http://localhost:8080",

		Production: false,
	}

	settings.writeLoginCookies(
		context,
		"test-refresh-token",
		"test-csrf-value",
		testSessionExpiresAt,
	)

	if values := setCookieValues(recorder); len(values) != 2 {

		t.Fatalf(
			"登录成功应写出两枚 Cookie，实际写出 %d 枚",
			len(values),
		)
	}

	refreshCookie, refreshRawValue := findSetCookie(
		t,
		recorder,
		localRefreshCookieName,
	)

	assertCookieAttributes(
		t,
		refreshCookie,
		refreshRawValue,
		"test-refresh-token",
		true,
		false,
	)

	csrfCookie, csrfRawValue := findSetCookie(
		t,
		recorder,
		localCSRFCookieName,
	)

	assertCookieAttributes(
		t,
		csrfCookie,
		csrfRawValue,
		"test-csrf-value",
		false,
		false,
	)

	if strings.HasPrefix(
		refreshCookie.Name,
		"__Host-",
	) {

		t.Fatal(
			"本地模式不得使用 __Host- 前缀",
		)
	}
}

// TestAuthHandler_RefreshCookieWrite 验证刷新成功只写一枚新的刷新 Cookie。
//
// CSRF 校验值在会话内保持不变，库中摘要也没有变：重写它既无必要，也会把同一个值
// 再发一遍。
func TestAuthHandler_RefreshCookieWrite(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	recorder := httptest.NewRecorder()

	context, _ := gin.CreateTestContext(
		recorder,
	)

	settings := testAuthSettings()

	settings.writeRefreshCookie(
		context,
		"refreshed-refresh-token",
		testSessionExpiresAt,
	)

	if values := setCookieValues(recorder); len(values) != 1 {

		t.Fatalf(
			"刷新成功应只写出一枚 Cookie，实际写出 %d 枚",
			len(values),
		)
	}

	refreshCookie, refreshRawValue := findSetCookie(
		t,
		recorder,
		productionRefreshCookieName,
	)

	assertCookieAttributes(
		t,
		refreshCookie,
		refreshRawValue,
		"refreshed-refresh-token",
		true,
		true,
	)
}

// TestAuthHandler_CSRFCookieIsHostScoped 固定「前端与 API 同主机名」的部署前提。
//
// CSRF Cookie 不带 Domain，浏览器只把它发回设置它的主机，页面脚本也必须与 API 同主机
// 才读得到它。前端与 API 分处不同子域时，页面填不出 X-Starway-CSRF 请求头，刷新接口
// 必然失败。谁要是为了让跨子域可读而给它加上 Domain，这条测试会直接失败。
func TestAuthHandler_CSRFCookieIsHostScoped(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	recorder := httptest.NewRecorder()

	context, _ := gin.CreateTestContext(
		recorder,
	)

	settings := testAuthSettings()

	settings.writeLoginCookies(
		context,
		"test-refresh-token",
		"test-csrf-value",
		testSessionExpiresAt,
	)

	for _, rawValue := range setCookieValues(recorder) {

		cookie, err := http.ParseSetCookie(rawValue)

		if err != nil {

			t.Fatalf(
				"无法解析 Set-Cookie 响应头: %v",
				err,
			)
		}

		if cookie.Domain != "" {

			t.Fatalf(
				"%s Cookie 不得设置 Domain",
				cookie.Name,
			)
		}
	}
}

// TestAuthHandler_CSRFValuesMatch 验证常量时间比较的判定边界。
func TestAuthHandler_CSRFValuesMatch(
	t *testing.T,
) {

	cases := []struct {
		name string

		headerValue string
		cookieValue string

		expected bool
	}{
		{
			name: "取值一致",

			headerValue: "csrf-value",
			cookieValue: "csrf-value",

			expected: true,
		},
		{
			name: "取值不一致",

			headerValue: "csrf-value",
			cookieValue: "other-value",

			expected: false,
		},
		{
			name: "请求头为空",

			cookieValue: "csrf-value",

			expected: false,
		},
		{
			name: "Cookie 为空",

			headerValue: "csrf-value",

			expected: false,
		},
		{
			name: "长度不同",

			headerValue: "csrf-value",
			cookieValue: "csrf-value-longer",

			expected: false,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				actual := csrfValuesMatch(
					test.headerValue,
					test.cookieValue,
				)

				if actual != test.expected {

					t.Fatalf(
						"期望 %t，实际 %t",
						test.expected,
						actual,
					)
				}
			},
		)
	}
}

// TestAuthHandler_RequestCSRFHeader 验证请求头提取只接受唯一非空取值。
func TestAuthHandler_RequestCSRFHeader(
	t *testing.T,
) {

	cases := []struct {
		name string

		values []string

		expectedValue string
		expectedOK    bool
	}{
		{
			name: "唯一取值",

			values: []string{"csrf-value"},

			expectedValue: "csrf-value",
			expectedOK:    true,
		},
		{
			name: "缺少请求头",

			expectedOK: false,
		},
		{
			name: "空取值",

			values: []string{""},

			expectedOK: false,
		},
		{
			name: "多个取值",

			values: []string{"csrf-value", "csrf-value"},

			expectedOK: false,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				gin.SetMode(
					gin.TestMode,
				)

				recorder := httptest.NewRecorder()

				context, _ := gin.CreateTestContext(
					recorder,
				)

				context.Request = httptest.NewRequest(
					http.MethodPost,
					"/api/v1/auth/refresh",
					nil,
				)

				for _, value := range test.values {

					context.Request.Header.Add(
						CSRFFieldHeaderName,
						value,
					)
				}

				value, ok := requestCSRFHeader(context)

				if ok != test.expectedOK {

					t.Fatalf(
						"期望 ok=%t，实际 ok=%t",
						test.expectedOK,
						ok,
					)
				}

				if value != test.expectedValue {

					t.Fatalf(
						"期望取值 %q，实际 %q",
						test.expectedValue,
						value,
					)
				}
			},
		)
	}
}

// assertDeletionCookie 断言一枚删除语义的 Cookie 与签发时的属性完全一致。
//
// 名称、Path、Domain、Secure、SameSite 与 HttpOnly 必须与签发时相同，浏览器才会用这
// 一枚覆盖掉原来那枚；取值为空、到期时间是固定的过去时间、Max-Age 为删除指令。
func assertDeletionCookie(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	name string,
	httpOnly bool,
	production bool,
) {

	t.Helper()

	cookie, rawValue := findSetCookie(
		t,
		recorder,
		name,
	)

	if cookie.Value != "" {

		t.Fatalf(
			"删除 Cookie 的值必须为空，实际为 %q",
			cookie.Value,
		)
	}

	if cookie.Path != "/" {

		t.Fatalf(
			"删除 Cookie 的路径必须与签发时一致，实际为 %s",
			cookie.Path,
		)
	}

	if cookie.Domain != "" {

		t.Fatal(
			"删除 Cookie 不得设置 Domain：它必须只作用于当前主机",
		)
	}

	if cookie.SameSite != http.SameSiteStrictMode {

		t.Fatal(
			"删除 Cookie 的 SameSite 必须与签发时一致",
		)
	}

	if cookie.HttpOnly != httpOnly {

		t.Fatalf(
			"期望 HttpOnly=%t，实际为 %t",
			httpOnly,
			cookie.HttpOnly,
		)
	}

	if cookie.Secure != production {

		t.Fatalf(
			"期望 Secure=%t，实际为 %t",
			production,
			cookie.Secure,
		)
	}

	// 到期时间只能是那个固定的过去时间：删除指令不依赖本机时钟。
	if !cookie.Expires.Equal(authCookieDeletionExpires) {

		t.Fatalf(
			"删除 Cookie 的到期时间应为固定的过去时间 %s，实际为 %s",
			authCookieDeletionExpires.UTC(),
			cookie.Expires.UTC(),
		)
	}

	if !cookie.Expires.Before(time.Now()) {

		t.Fatal(
			"删除 Cookie 的到期时间必须已经过去，否则浏览器不会丢弃它",
		)
	}

	// MaxAge 为负是删除指令，Go 把它序列化成 Max-Age=0。它不是按本机时钟算出的
	// 有效期，与签发 Cookie 不设 Max-Age 的约束不冲突。
	if cookie.MaxAge != -1 {

		t.Fatalf(
			"删除 Cookie 应带 MaxAge=-1，实际为 %d",
			cookie.MaxAge,
		)
	}

	if !strings.Contains(
		strings.ToLower(rawValue),
		"max-age=0",
	) {

		t.Fatalf(
			"删除 Cookie 应序列化出 Max-Age=0，实际为 %q",
			rawValue,
		)
	}
}

// assertClearedAuthCookies 断言两枚 Cookie 都按当前模式的属性被清除。
func assertClearedAuthCookies(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	settings AuthSettings,
) {

	t.Helper()

	if values := setCookieValues(recorder); len(values) != 2 {

		t.Fatalf(
			"清除凭据应写出两枚 Cookie，实际写出 %d 枚",
			len(values),
		)
	}

	assertDeletionCookie(
		t,
		recorder,
		settings.refreshCookieName(),
		true,
		settings.Production,
	)

	assertDeletionCookie(
		t,
		recorder,
		settings.csrfCookieName(),
		false,
		settings.Production,
	)
}

// TestAuthHandler_Logout_ClearsCookies_Production 验证生产模式的删除 Cookie 属性。
func TestAuthHandler_Logout_ClearsCookies_Production(
	t *testing.T,
) {

	authHandler, _ := newAccountSecurityHandler(
		testAuthSettings(),
	)

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/auth/logout",
		authHandler.Logout,
		validAccountSecurityRequestOptions(),
	)

	assertClearedAuthCookies(
		t,
		recorder,
		authHandler.authSettings,
	)

	if _, rawValue := findSetCookie(
		t,
		recorder,
		productionRefreshCookieName,
	); !strings.Contains(rawValue, productionRefreshCookieName) {

		t.Fatal("生产模式必须删除带 __Host- 前缀的刷新 Cookie")
	}
}

// TestAuthHandler_Logout_ClearsCookies_Local 验证本地模式的删除 Cookie 属性。
func TestAuthHandler_Logout_ClearsCookies_Local(
	t *testing.T,
) {

	settings := AuthSettings{
		AllowedOrigin: "http://localhost:5173",

		Production: false,
	}

	authHandler, _ := newAccountSecurityHandler(
		settings,
	)

	options := validAccountSecurityRequestOptions()
	options.origin = settings.AllowedOrigin

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/auth/logout",
		authHandler.Logout,
		options,
	)

	assertClearedAuthCookies(
		t,
		recorder,
		settings,
	)

	if _, rawValue := findSetCookie(
		t,
		recorder,
		localRefreshCookieName,
	); strings.Contains(rawValue, "__Host-") {

		t.Fatal("本地模式不得使用 __Host- 前缀：明文 HTTP 下浏览器会丢弃它")
	}
}

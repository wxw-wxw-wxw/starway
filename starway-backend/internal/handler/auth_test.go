package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/middleware"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit" // 准入错误与替身类型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// fakeAuthService 是 AuthHandler 单元测试使用的假认证服务。
//
// 登录不走这里：AuthHandler 只依赖它的注册能力，登录由假登录会话服务覆盖。
type fakeAuthService struct {
	registerCalled bool

	receivedUsername string
	receivedPassword string
	receivedRoles    []string

	user *model.User
	err  error
}

// Register 模拟认证业务层的用户注册行为。
func (f *fakeAuthService) Register(
	ctx context.Context,
	username string,
	password string,
	roles ...string,
) (*model.User, error) {

	f.registerCalled = true

	f.receivedUsername = username
	f.receivedPassword = password
	f.receivedRoles = roles

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

// fakeSessionLoginService 是 AuthHandler 测试使用的假登录会话服务。
type fakeSessionLoginService struct {
	called bool

	receivedUsername string
	receivedPassword string

	result *service.SessionLoginResult
	err    error
}

// LoginWithSession 模拟登录校验、建立会话与签发凭据。
func (f *fakeSessionLoginService) LoginWithSession(
	ctx context.Context,
	username string,
	password string,
) (*service.SessionLoginResult, error) {

	f.called = true

	f.receivedUsername = username
	f.receivedPassword = password

	if f.err != nil {
		return nil, f.err
	}

	return f.result, nil
}

// fakeRefreshService 是 AuthHandler 测试使用的假刷新服务。
type fakeRefreshService struct {
	called bool

	receivedRefreshToken string
	receivedCSRFToken    string

	receivedClientAddress string

	result *service.RefreshResult
	err    error
}

// Refresh 模拟刷新令牌轮换。
func (f *fakeRefreshService) Refresh(
	ctx context.Context,
	rawRefreshToken string,
	csrfToken string,
	clientAddress string,
) (*service.RefreshResult, error) {

	f.called = true

	f.receivedRefreshToken = rawRefreshToken
	f.receivedCSRFToken = csrfToken
	f.receivedClientAddress = clientAddress

	if f.err != nil {
		return nil, f.err
	}

	return f.result, nil
}

// testAllowedOrigin 是认证处理器测试中唯一允许的请求来源。
const testAllowedOrigin = "https://app.example.com"

// testAuthSettings 返回生产模式的认证设置，来源固定为测试来源。
func testAuthSettings() AuthSettings {

	return AuthSettings{
		AllowedOrigin: testAllowedOrigin,

		Production: true,
	}
}

// testSessionExpiresAt 是测试用会话绝对到期时间。
var testSessionExpiresAt = time.Date(
	2026,
	time.September,
	25,
	12,
	0,
	0,
	0,
	time.UTC,
)

// testSessionLoginResult 返回一份字段齐全的登录结果。
func testSessionLoginResult() *service.SessionLoginResult {

	return &service.SessionLoginResult{
		AccessToken: "test-access-token",

		RefreshToken: "test-refresh-token",

		CSRFValue: "test-csrf-value",

		SessionExpiresAt: testSessionExpiresAt,

		SessionID: "session-123",

		UserID: "user-123",
	}
}

// testRefreshResult 返回一份字段齐全的刷新结果。
func testRefreshResult() *service.RefreshResult {

	return &service.RefreshResult{
		AccessToken: "refreshed-access-token",

		RefreshToken: "refreshed-refresh-token",

		SessionExpiresAt: testSessionExpiresAt,

		SessionID: "session-123",

		UserID: "user-123",
	}
}

// performRegisterRequest 构造注册 HTTP 请求并返回响应记录器。
func performRegisterRequest(
	t *testing.T,
	authHandler *AuthHandler,
	body string,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/register",
		authHandler.Register,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/register",
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

// TestAuthHandler_Register_Success 验证合法注册请求返回 201。
func TestAuthHandler_Register_Success(
	t *testing.T,
) {

	createdAt := time.Date(
		2026,
		time.August,
		19,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	authService := &fakeAuthService{
		user: &model.User{
			ID:           "test-user-id",
			Username:     "alice",
			PasswordHash: "secret-password-hash",
			Role:         "student",
			Status:       "active",
			CreatedAt:    createdAt,
		},
	}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "  alice  ",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusCreated,
			recorder.Code,
		)
	}

	if !authService.registerCalled {
		t.Fatal(
			"expected AuthService.Register to be called",
		)
	}

	if authService.receivedUsername != "alice" {
		t.Fatalf(
			"expected trimmed username alice, got %s",
			authService.receivedUsername,
		)
	}

	if authService.receivedPassword != "starway-test-password" {
		t.Fatalf(
			"unexpected password received by AuthService",
		)
	}

	var response registerResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.ID != "test-user-id" {
		t.Fatalf(
			"expected user id test-user-id, got %s",
			response.ID,
		)
	}

	if response.Username != "alice" {
		t.Fatalf(
			"expected username alice, got %s",
			response.Username,
		)
	}

	if response.Role != "student" {
		t.Fatalf(
			"expected role student, got %s",
			response.Role,
		)
	}

	if response.Status != "active" {
		t.Fatalf(
			"expected status active, got %s",
			response.Status,
		)
	}

	if strings.Contains(
		recorder.Body.String(),
		"password_hash",
	) {
		t.Fatal(
			"response must not expose password_hash",
		)
	}
}

// TestAuthHandler_Register_InvalidJSON 验证非法 JSON 返回 400。
func TestAuthHandler_Register_InvalidJSON(
	t *testing.T,
) {

	authService := &fakeAuthService{}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{"username":`,
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if authService.registerCalled {
		t.Fatal(
			"AuthService.Register must not be called for invalid JSON",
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
			"expected error code invalid_request, got %s",
			response.Code,
		)
	}
}

// TestAuthHandler_Register_InvalidUsername 验证非法用户名返回 400。
func TestAuthHandler_Register_InvalidUsername(
	t *testing.T,
) {

	authService := &fakeAuthService{}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "ab",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if authService.registerCalled {
		t.Fatal(
			"AuthService.Register must not be called for invalid username",
		)
	}

	var response errorResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.Code != "invalid_username" {
		t.Fatalf(
			"expected error code invalid_username, got %s",
			response.Code,
		)
	}
}

// TestAuthHandler_Register_InvalidPassword 验证非法密码返回 400。
func TestAuthHandler_Register_InvalidPassword(
	t *testing.T,
) {

	authService := &fakeAuthService{}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "123456"
		}`,
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if authService.registerCalled {
		t.Fatal(
			"AuthService.Register must not be called for invalid password",
		)
	}

	var response errorResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.Code != "invalid_password" {
		t.Fatalf(
			"expected error code invalid_password, got %s",
			response.Code,
		)
	}
}

// TestAuthHandler_Register_UsernameAlreadyExists 验证重复用户名返回 409。
func TestAuthHandler_Register_UsernameAlreadyExists(
	t *testing.T,
) {

	authService := &fakeAuthService{
		err: repository.ErrUserAlreadyExists,
	}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusConflict {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusConflict,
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

	if response.Code != "username_already_exists" {
		t.Fatalf(
			"expected error code username_already_exists, got %s",
			response.Code,
		)
	}
}

// TestAuthHandler_Register_InternalError 验证未知业务异常返回 500。
func TestAuthHandler_Register_InternalError(
	t *testing.T,
) {

	authService := &fakeAuthService{
		err: errors.New(
			"unexpected service error",
		),
	}

	authHandler := newTestAuthHandler(
		t,
		authService,
		&fakeSessionLoginService{},
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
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

	if response.Code != "internal_error" {
		t.Fatalf(
			"expected error code internal_error, got %s",
			response.Code,
		)
	}
}

// performLoginRequest 用允许的来源构造登录 HTTP 请求并返回响应记录器。
func performLoginRequest(
	t *testing.T,
	authHandler *AuthHandler,
	body string,
) *httptest.ResponseRecorder {

	t.Helper()

	return performLoginRequestWithOrigin(
		t,
		authHandler,
		body,
		testAllowedOrigin,
	)
}

// performLoginRequestWithOrigin 用指定来源构造登录 HTTP 请求。
//
// origin 为空字符串时不设置 Origin 请求头，用于覆盖来源缺失的分支。
func performLoginRequestWithOrigin(
	t *testing.T,
	authHandler *AuthHandler,
	body string,
	origin string,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/login",
		authHandler.Login,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/login",
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	if origin != "" {

		request.Header.Set(
			"Origin",
			origin,
		)
	}

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

// TestAuthHandler_Login_Success 验证正确凭证会建立会话并写两枚 Cookie。
func TestAuthHandler_Login_Success(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		result: testSessionLoginResult(),
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "  alice  ",
			"password": "plain_password"
		}`,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !sessionLoginService.called {
		t.Fatal(
			"expected SessionLoginService.LoginWithSession to be called",
		)
	}

	if sessionLoginService.receivedUsername != "alice" {
		t.Fatalf(
			"expected username alice, got %s",
			sessionLoginService.receivedUsername,
		)
	}

	if sessionLoginService.receivedPassword != "plain_password" {
		t.Fatal(
			"unexpected password received by SessionLoginService",
		)
	}

	var response loginResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.AccessToken != "test-access-token" {
		t.Fatalf(
			"unexpected access token: %s",
			response.AccessToken,
		)
	}

	if response.TokenType != "Bearer" {
		t.Fatalf(
			"expected token type Bearer, got %s",
			response.TokenType,
		)
	}

	result := testSessionLoginResult()

	assertLoginCookies(
		t,
		recorder,
		result.RefreshToken,
		result.CSRFValue,
	)

	// 明文凭据只能出现在 Cookie 里：响应体出现任何一个都算泄露。
	if strings.Contains(
		recorder.Body.String(),
		result.RefreshToken,
	) {

		t.Fatal(
			"response body must not contain the refresh token",
		)
	}

	if strings.Contains(
		recorder.Body.String(),
		result.CSRFValue,
	) {

		t.Fatal(
			"response body must not contain the csrf value",
		)
	}
}

// TestAuthHandler_Login_InvalidCredentials 验证错误凭证返回 401 且不写 Cookie。
func TestAuthHandler_Login_InvalidCredentials(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		err: service.ErrInvalidCredentials,
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "wrong_password"
		}`,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusUnauthorized,
			recorder.Code,
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// TestAuthHandler_Login_UserDisabled 验证禁用用户返回 403 且不写 Cookie。
func TestAuthHandler_Login_UserDisabled(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		err: service.ErrUserDisabled,
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "plain_password"
		}`,
	)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusForbidden,
			recorder.Code,
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// TestAuthHandler_Login_Unavailable 验证依赖不可用时返回 503 且不写 Cookie。
func TestAuthHandler_Login_Unavailable(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		err: service.ErrSessionLoginUnavailable,
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "plain_password"
		}`,
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusServiceUnavailable,
			recorder.Code,
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// TestAuthHandler_Login_IncompleteResult 验证凭据不完整时按不可用处理。
//
// 半枚 Cookie 比没有 Cookie 更难排查：宁可让客户端重新登录，也不写出半份凭据。
func TestAuthHandler_Login_IncompleteResult(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		result: &service.SessionLoginResult{
			AccessToken: "test-access-token",

			RefreshToken: "test-refresh-token",
		},
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "plain_password"
		}`,
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusServiceUnavailable,
			recorder.Code,
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// TestAuthHandler_Login_InvalidBody 验证请求体格式非法返回 400。
func TestAuthHandler_Login_InvalidBody(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		result: testSessionLoginResult(),
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{"username":`,
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if sessionLoginService.called {
		t.Fatal(
			"SessionLoginService must not be called for an invalid request body",
		)
	}
}

// TestAuthHandler_Login_OriginRejected 验证来源不合法时拒绝且不触达业务层。
//
// 缺失、空值、"null"、多个取值与其他来源都必须拒绝：拒绝发生在校验密码与查库之前，
// 因此既不调用登录服务，也不写任何 Cookie。
func TestAuthHandler_Login_OriginRejected(
	t *testing.T,
) {

	cases := []struct {
		name string

		origin string
	}{
		{
			name: "缺少来源请求头",
		},
		{
			name:   "空来源",
			origin: " ",
		},
		{
			name:   "沙箱的空来源",
			origin: "null",
		},
		{
			name:   "其他来源",
			origin: "https://evil.example.com",
		},
		{
			name:   "协议不同",
			origin: "http://app.example.com",
		},
		{
			name:   "端口不同",
			origin: "https://app.example.com:8443",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				sessionLoginService := &fakeSessionLoginService{
					result: testSessionLoginResult(),
				}

				authHandler := newTestAuthHandler(
					t,
					&fakeAuthService{},
					sessionLoginService,
					&fakeRefreshService{},
					&fakeAccountSecurityService{},
				)

				recorder := performLoginRequestWithOrigin(
					t,
					authHandler,
					`{
						"username": "alice",
						"password": "plain_password"
					}`,
					test.origin,
				)

				if recorder.Code != http.StatusForbidden {
					t.Fatalf(
						"expected status %d, got %d",
						http.StatusForbidden,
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

				if response.Code != "origin_not_allowed" {
					t.Fatalf(
						"expected error code origin_not_allowed, got %s",
						response.Code,
					)
				}

				if sessionLoginService.called {
					t.Fatal(
						"SessionLoginService must not be called when the origin is rejected",
					)
				}

				assertNoCookiesWritten(t, recorder)
			},
		)
	}
}

// TestAuthHandler_Login_MultipleOriginHeaders 验证多个来源取值一律拒绝。
func TestAuthHandler_Login_MultipleOriginHeaders(
	t *testing.T,
) {

	sessionLoginService := &fakeSessionLoginService{
		result: testSessionLoginResult(),
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		sessionLoginService,
		&fakeRefreshService{},
		&fakeAccountSecurityService{},
	)

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/login",
		authHandler.Login,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/login",
		strings.NewReader(
			`{
				"username": "alice",
				"password": "plain_password"
			}`,
		),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	request.Header.Add(
		"Origin",
		testAllowedOrigin,
	)

	// 代理拼接出的第二个取值不能被当成客户端本意。
	request.Header.Add(
		"Origin",
		"https://evil.example.com",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusForbidden,
			recorder.Code,
		)
	}

	if sessionLoginService.called {
		t.Fatal(
			"SessionLoginService must not be called for multiple origin headers",
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// refreshRequestOptions 描述一次刷新请求要带的来源与凭据。
//
// 空字符串表示"不带这一项"，用于覆盖缺失分支；这样不必为每种缺失单独写一个辅助函数。
type refreshRequestOptions struct {
	origin string

	refreshCookieValue string

	csrfCookieValue string

	csrfHeaderValue string
}

// validRefreshRequestOptions 返回一份各项齐全的刷新请求参数。
func validRefreshRequestOptions() refreshRequestOptions {

	return refreshRequestOptions{
		origin: testAllowedOrigin,

		refreshCookieValue: "test-refresh-token",

		csrfCookieValue: "test-csrf-value",

		csrfHeaderValue: "test-csrf-value",
	}
}

// performRefreshRequest 构造刷新 HTTP 请求并返回响应记录器。
func performRefreshRequest(
	t *testing.T,
	authHandler *AuthHandler,
	options refreshRequestOptions,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/refresh",
		authHandler.Refresh,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/refresh",
		nil,
	)

	if options.origin != "" {

		request.Header.Set(
			"Origin",
			options.origin,
		)
	}

	if options.refreshCookieValue != "" {

		request.AddCookie(
			&http.Cookie{
				Name: productionRefreshCookieName,

				Value: options.refreshCookieValue,
			},
		)
	}

	if options.csrfCookieValue != "" {

		request.AddCookie(
			&http.Cookie{
				Name: productionCSRFCookieName,

				Value: options.csrfCookieValue,
			},
		)
	}

	if options.csrfHeaderValue != "" {

		request.Header.Set(
			CSRFFieldHeaderName,
			options.csrfHeaderValue,
		)
	}

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

// TestAuthHandler_AuthRefresh_Success 验证刷新成功返回新访问令牌与新刷新 Cookie。
func TestAuthHandler_AuthRefresh_Success(
	t *testing.T,
) {

	refreshService := &fakeRefreshService{
		result: testRefreshResult(),
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		&fakeSessionLoginService{},
		refreshService,
		&fakeAccountSecurityService{},
	)

	options := validRefreshRequestOptions()

	recorder := performRefreshRequest(
		t,
		authHandler,
		options,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !refreshService.called {
		t.Fatal(
			"expected RefreshService.Refresh to be called",
		)
	}

	// 业务层拿到的必须是 Cookie 原文与请求头取值本身，处理器不做任何转换。
	if refreshService.receivedRefreshToken != options.refreshCookieValue {

		t.Fatal(
			"刷新服务收到的刷新令牌与请求 Cookie 不一致",
		)
	}

	if refreshService.receivedCSRFToken != options.csrfHeaderValue {

		t.Fatal(
			"刷新服务收到的 CSRF 取值与请求头不一致",
		)
	}

	var response loginResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.AccessToken != "refreshed-access-token" {
		t.Fatalf(
			"unexpected access token: %s",
			response.AccessToken,
		)
	}

	if response.TokenType != "Bearer" {
		t.Fatalf(
			"expected token type Bearer, got %s",
			response.TokenType,
		)
	}

	// 刷新成功只换刷新令牌：CSRF 校验值与会话绝对到期时间都不变。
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

	if strings.Contains(
		recorder.Body.String(),
		"refreshed-refresh-token",
	) {

		t.Fatal(
			"response body must not contain the refresh token",
		)
	}
}

// TestAuthHandler_AuthRefresh_MissingCookie 验证没有刷新 Cookie 时返回 401。
func TestAuthHandler_AuthRefresh_MissingCookie(
	t *testing.T,
) {

	cases := []struct {
		name string

		cookieValue string
	}{
		{
			name: "没有刷新 Cookie",
		},
		{
			name: "刷新 Cookie 为空",

			cookieValue: "",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				refreshService := &fakeRefreshService{
					result: testRefreshResult(),
				}

				authHandler := newTestAuthHandler(
					t,
					&fakeAuthService{},
					&fakeSessionLoginService{},
					refreshService,
					&fakeAccountSecurityService{},
				)

				options := validRefreshRequestOptions()

				options.refreshCookieValue = test.cookieValue

				recorder := performRefreshRequest(
					t,
					authHandler,
					options,
				)

				if recorder.Code != http.StatusUnauthorized {
					t.Fatalf(
						"expected status %d, got %d",
						http.StatusUnauthorized,
						recorder.Code,
					)
				}

				assertErrorCode(
					t,
					recorder,
					"invalid_refresh_credentials",
				)

				if refreshService.called {
					t.Fatal(
						"RefreshService must not be called without a refresh cookie",
					)
				}

				assertNoCookiesWritten(t, recorder)
			},
		)
	}
}

// TestAuthHandler_AuthRefresh_CSRFRejected 验证 CSRF 双提交校验失败返回 403。
//
// 请求头缺失、Cookie 缺失、两者不一致都在触达业务层之前就被拒绝：业务层与库中摘要的
// 比较是第二道校验，不该为显然不合法的请求白跑一次。
func TestAuthHandler_AuthRefresh_CSRFRejected(
	t *testing.T,
) {

	cases := []struct {
		name string

		csrfCookieValue string
		csrfHeaderValue string
	}{
		{
			name: "缺少 CSRF 请求头",

			csrfCookieValue: "test-csrf-value",
		},
		{
			name: "缺少 CSRF Cookie",

			csrfHeaderValue: "test-csrf-value",
		},
		{
			name: "请求头与 Cookie 不一致",

			csrfCookieValue: "test-csrf-value",
			csrfHeaderValue: "other-csrf-value",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				refreshService := &fakeRefreshService{
					result: testRefreshResult(),
				}

				authHandler := newTestAuthHandler(
					t,
					&fakeAuthService{},
					&fakeSessionLoginService{},
					refreshService,
					&fakeAccountSecurityService{},
				)

				options := validRefreshRequestOptions()

				options.csrfCookieValue = test.csrfCookieValue

				options.csrfHeaderValue = test.csrfHeaderValue

				recorder := performRefreshRequest(
					t,
					authHandler,
					options,
				)

				if recorder.Code != http.StatusForbidden {
					t.Fatalf(
						"expected status %d, got %d",
						http.StatusForbidden,
						recorder.Code,
					)
				}

				assertErrorCode(
					t,
					recorder,
					"refresh_csrf_mismatch",
				)

				if refreshService.called {
					t.Fatal(
						"RefreshService must not be called when csrf validation fails",
					)
				}

				assertNoCookiesWritten(t, recorder)
			},
		)
	}
}

// TestAuthHandler_AuthRefresh_OriginRejected 验证来源不合法时拒绝且不触达业务层。
func TestAuthHandler_AuthRefresh_OriginRejected(
	t *testing.T,
) {

	cases := []struct {
		name string

		origin string
	}{
		{
			name: "缺少来源请求头",
		},
		{
			name: "沙箱的空来源",

			origin: "null",
		},
		{
			name: "其他来源",

			origin: "https://evil.example.com",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				refreshService := &fakeRefreshService{
					result: testRefreshResult(),
				}

				authHandler := newTestAuthHandler(
					t,
					&fakeAuthService{},
					&fakeSessionLoginService{},
					refreshService,
					&fakeAccountSecurityService{},
				)

				options := validRefreshRequestOptions()

				options.origin = test.origin

				recorder := performRefreshRequest(
					t,
					authHandler,
					options,
				)

				if recorder.Code != http.StatusForbidden {
					t.Fatalf(
						"expected status %d, got %d",
						http.StatusForbidden,
						recorder.Code,
					)
				}

				assertErrorCode(
					t,
					recorder,
					"origin_not_allowed",
				)

				if refreshService.called {
					t.Fatal(
						"RefreshService must not be called when the origin is rejected",
					)
				}

				assertNoCookiesWritten(t, recorder)
			},
		)
	}
}

// TestAuthHandler_AuthRefresh_ServiceErrors 验证刷新业务错误到 HTTP 的映射。
//
// 401 的三种来源合并成同一个错误码：客户端处置都是重新登录，也不给攻击者留下
// "重放是否被识别"的探针。失败一律不写也不清 Cookie。
func TestAuthHandler_AuthRefresh_ServiceErrors(
	t *testing.T,
) {

	cases := []struct {
		name string

		err error

		expectedStatus int
		expectedCode   string
	}{
		{
			name: "令牌未知",

			err: service.ErrRefreshInvalidCredentials,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "invalid_refresh_credentials",
		},
		{
			name: "会话已撤销或到期",

			err: service.ErrRefreshSessionInvalid,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "invalid_refresh_credentials",
		},
		{
			name: "超窗重放",

			err: service.ErrRefreshReplayDetected,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "invalid_refresh_credentials",
		},
		{
			name: "会话摘要不匹配",

			err: service.ErrRefreshCSRFMismatch,

			expectedStatus: http.StatusForbidden,
			expectedCode:   "refresh_csrf_mismatch",
		},
		{
			name: "用户已被禁用",

			err: service.ErrRefreshUserDisabled,

			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name: "并发冲突",

			err: service.ErrRefreshConflict,

			expectedStatus: http.StatusConflict,
			expectedCode:   "refresh_conflict",
		},
		{
			name: "依赖不可用",

			err: service.ErrRefreshUnavailable,

			expectedStatus: http.StatusServiceUnavailable,
			expectedCode:   "auth_unavailable",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				refreshService := &fakeRefreshService{
					err: test.err,
				}

				authHandler := newTestAuthHandler(
					t,
					&fakeAuthService{},
					&fakeSessionLoginService{},
					refreshService,
					&fakeAccountSecurityService{},
				)

				recorder := performRefreshRequest(
					t,
					authHandler,
					validRefreshRequestOptions(),
				)

				if recorder.Code != test.expectedStatus {
					t.Fatalf(
						"expected status %d, got %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				assertErrorCode(
					t,
					recorder,
					test.expectedCode,
				)

				// 并发败者尤其重要：不清 Cookie，客户端才能保留凭据稍后重试。
				assertNoCookiesWritten(t, recorder)
			},
		)
	}
}

// TestAuthHandler_AuthRefresh_IncompleteResult 验证刷新结果不完整时按不可用处理。
func TestAuthHandler_AuthRefresh_IncompleteResult(
	t *testing.T,
) {

	refreshService := &fakeRefreshService{
		result: &service.RefreshResult{
			AccessToken: "refreshed-access-token",
		},
	}

	authHandler := newTestAuthHandler(
		t,
		&fakeAuthService{},
		&fakeSessionLoginService{},
		refreshService,
		&fakeAccountSecurityService{},
	)

	recorder := performRefreshRequest(
		t,
		authHandler,
		validRefreshRequestOptions(),
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusServiceUnavailable,
			recorder.Code,
		)
	}

	assertNoCookiesWritten(t, recorder)
}

// assertErrorCode 断言错误响应的业务错误码。
func assertErrorCode(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	expectedCode string,
) {

	t.Helper()

	var response errorResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.Code != expectedCode {
		t.Fatalf(
			"expected error code %s, got %s",
			expectedCode,
			response.Code,
		)
	}
}

// fakeAccountSecurityService 是 AuthHandler 测试使用的假账号安全服务。
type fakeAccountSecurityService struct {
	logoutCalled bool

	receivedLogoutUserID    string
	receivedLogoutSessionID string

	logoutErr error

	logoutAllCalled bool

	receivedLogoutAllUserID string

	logoutAllErr error

	changePasswordCalled bool

	receivedChangeUserID          string
	receivedChangeCurrentPassword string
	receivedChangeNewPassword     string

	changePasswordErr error
}

// Logout 模拟撤销当前设备会话。
func (f *fakeAccountSecurityService) Logout(
	ctx context.Context,
	userID string,
	sessionID string,
) error {

	f.logoutCalled = true

	f.receivedLogoutUserID = userID
	f.receivedLogoutSessionID = sessionID

	return f.logoutErr
}

// LogoutAll 模拟撤销该用户全部会话。
func (f *fakeAccountSecurityService) LogoutAll(
	ctx context.Context,
	userID string,
) error {

	f.logoutAllCalled = true
	f.receivedLogoutAllUserID = userID

	return f.logoutAllErr
}

// ChangePassword 模拟改密码。
func (f *fakeAccountSecurityService) ChangePassword(
	ctx context.Context,
	userID string,
	currentPassword string,
	newPassword string,
) error {

	f.changePasswordCalled = true

	f.receivedChangeUserID = userID
	f.receivedChangeCurrentPassword = currentPassword
	f.receivedChangeNewPassword = newPassword

	return f.changePasswordErr
}

// anyCalled 报告三个业务方法是否被调用过。
//
// 前置校验失败的请求必须在调用业务层之前就被拒绝，用这个断言表达"服务零调用"。
func (f *fakeAccountSecurityService) anyCalled() bool {

	return f.logoutCalled ||
		f.logoutAllCalled ||
		f.changePasswordCalled
}

const (
	// testAccountSecurityUserID 是测试用的认证用户编号。
	testAccountSecurityUserID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1c01"

	// testAccountSecuritySessionID 是测试用的认证会话编号。
	testAccountSecuritySessionID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1c02"

	// testCurrentPassword 是测试用的当前密码，长度满足注册规则。
	testCurrentPassword = "starway-current-password"

	// testNewPassword 是测试用的新密码，长度合法且与当前密码不同。
	testNewPassword = "starway-brand-new-password"
)

// testPasswordChangeBody 返回一份字段齐全的改密请求体。
func testPasswordChangeBody() string {

	return `{"current_password": "` + testCurrentPassword +
		`", "new_password": "` + testNewPassword + `"}`
}

// accountSecurityRequestOptions 描述一次退出或改密请求要带的来源、CSRF 与认证上下文。
//
// 空字符串表示"不带这一项"，用于覆盖缺失分支；omitUserID 与 omitSessionID 单独表达
// "认证中间件没有写入某一项上下文"。
type accountSecurityRequestOptions struct {
	origin string

	csrfCookieValue string

	csrfHeaderValue string

	userID string

	sessionID string

	omitUserID bool

	omitSessionID bool

	body string
}

// validAccountSecurityRequestOptions 返回一份各项齐全的状态变更请求参数。
func validAccountSecurityRequestOptions() accountSecurityRequestOptions {

	return accountSecurityRequestOptions{
		origin: testAllowedOrigin,

		csrfCookieValue: "test-csrf-value",

		csrfHeaderValue: "test-csrf-value",

		userID: testAccountSecurityUserID,

		sessionID: testAccountSecuritySessionID,
	}
}

// accountSecurityRoute 描述一条账号安全路由，供共用用例遍历。
type accountSecurityRoute struct {
	name string

	method string

	path string

	handler func(*AuthHandler) gin.HandlerFunc
}

// accountSecurityRoutes 返回任务 6 的三条状态变更路由。
func accountSecurityRoutes() []accountSecurityRoute {

	return []accountSecurityRoute{
		{
			name:   "当前设备退出",
			method: http.MethodPost,
			path:   "/auth/logout",

			handler: func(
				authHandler *AuthHandler,
			) gin.HandlerFunc {

				return authHandler.Logout
			},
		},
		{
			name:   "全部设备退出",
			method: http.MethodPost,
			path:   "/auth/logout-all",

			handler: func(
				authHandler *AuthHandler,
			) gin.HandlerFunc {

				return authHandler.LogoutAll
			},
		},
		{
			name:   "改密码",
			method: http.MethodPost,
			path:   "/me/password",

			handler: func(
				authHandler *AuthHandler,
			) gin.HandlerFunc {

				return authHandler.ChangePassword
			},
		},
	}
}

// performAccountSecurityRequest 构造一次账号安全请求并返回响应记录器。
//
// 认证上下文由一段测试中间件写入，模拟受保护路由上的 SessionAuth 已经通过校验；
// CSRF Cookie 的名称取自处理器当前模式，因此同一套用例在生产与本地模式下都成立。
func performAccountSecurityRequest(
	t *testing.T,
	authHandler *AuthHandler,
	method string,
	path string,
	handlerFunc gin.HandlerFunc,
	options accountSecurityRequestOptions,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.Use(
		func(c *gin.Context) {

			if !options.omitUserID {

				c.Set(
					middleware.ContextUserID,
					options.userID,
				)
			}

			if !options.omitSessionID {

				c.Set(
					middleware.ContextSessionID,
					options.sessionID,
				)
			}

			c.Next()
		},
	)

	engine.Handle(
		method,
		path,
		handlerFunc,
	)

	request := httptest.NewRequest(
		method,
		path,
		strings.NewReader(options.body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	if options.origin != "" {

		request.Header.Set(
			"Origin",
			options.origin,
		)
	}

	if options.csrfCookieValue != "" {

		request.AddCookie(
			&http.Cookie{
				Name: authHandler.authSettings.csrfCookieName(),

				Value: options.csrfCookieValue,
			},
		)
	}

	if options.csrfHeaderValue != "" {

		request.Header.Set(
			CSRFFieldHeaderName,
			options.csrfHeaderValue,
		)
	}

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

// newAccountSecurityHandler 用假服务创建认证处理器，返回处理器与假服务。
//
// 该辅助函数固定搭配内建替身，装配不可能失败，因此不接收 testing.T：
// 这样不持有 *testing.T 的调用点也能共用同一个构造入口。
func newAccountSecurityHandler(
	settings AuthSettings,
) (*AuthHandler, *fakeAccountSecurityService) {

	accountSecurityService := &fakeAccountSecurityService{}

	authHandler, err := buildTestAuthHandler(testAuthHandlerOptions{
		authService: &fakeAuthService{},

		sessionLoginService: &fakeSessionLoginService{},

		refreshService: &fakeRefreshService{},

		accountSecurityService: accountSecurityService,

		authSettings: &settings,
	})
	if err != nil {

		panic("创建认证处理器失败：" + err.Error())
	}

	return authHandler, accountSecurityService
}

// assertAccountSecuritySuccess 断言状态变更成功：204 且响应体为空。
func assertAccountSecuritySuccess(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) {

	t.Helper()

	if recorder.Code != http.StatusNoContent {

		t.Fatalf(
			"期望状态码 %d，实际为 %d",
			http.StatusNoContent,
			recorder.Code,
		)
	}

	if body := recorder.Body.String(); body != "" {

		t.Fatalf(
			"成功响应不得返回任何响应体，实际为 %q",
			body,
		)
	}
}

// TestAuthHandler_Logout_Success 验证当前设备退出返回 204 并清除两枚 Cookie。
func TestAuthHandler_Logout_Success(
	t *testing.T,
) {

	authHandler, accountSecurityService := newAccountSecurityHandler(
		testAuthSettings(),
	)

	options := validAccountSecurityRequestOptions()

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/auth/logout",
		authHandler.Logout,
		options,
	)

	assertAccountSecuritySuccess(t, recorder)
	assertClearedAuthCookies(
		t,
		recorder,
		authHandler.authSettings,
	)

	if accountSecurityService.receivedLogoutUserID != testAccountSecurityUserID ||
		accountSecurityService.receivedLogoutSessionID != testAccountSecuritySessionID {

		t.Fatalf(
			"退出应只撤销上下文里的用户与会话 %s/%s，实际为 %s/%s",
			testAccountSecurityUserID,
			testAccountSecuritySessionID,
			accountSecurityService.receivedLogoutUserID,
			accountSecurityService.receivedLogoutSessionID,
		)
	}
}

// TestAuthHandler_LogoutAll_Success 验证全部设备退出返回 204 并清除两枚 Cookie。
func TestAuthHandler_LogoutAll_Success(
	t *testing.T,
) {

	authHandler, accountSecurityService := newAccountSecurityHandler(
		testAuthSettings(),
	)

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/auth/logout-all",
		authHandler.LogoutAll,
		validAccountSecurityRequestOptions(),
	)

	assertAccountSecuritySuccess(t, recorder)
	assertClearedAuthCookies(
		t,
		recorder,
		authHandler.authSettings,
	)

	if accountSecurityService.receivedLogoutAllUserID != testAccountSecurityUserID {

		t.Fatalf(
			"全部退出应作用于上下文里的用户 %s，实际为 %s",
			testAccountSecurityUserID,
			accountSecurityService.receivedLogoutAllUserID,
		)
	}
}

// TestAuthHandler_PasswordChange_Success 验证改密成功返回 204 并清除两枚 Cookie。
func TestAuthHandler_PasswordChange_Success(
	t *testing.T,
) {

	authHandler, accountSecurityService := newAccountSecurityHandler(
		testAuthSettings(),
	)

	options := validAccountSecurityRequestOptions()
	options.body = testPasswordChangeBody()

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/me/password",
		authHandler.ChangePassword,
		options,
	)

	assertAccountSecuritySuccess(t, recorder)
	assertClearedAuthCookies(
		t,
		recorder,
		authHandler.authSettings,
	)

	if accountSecurityService.receivedChangeUserID != testAccountSecurityUserID ||
		accountSecurityService.receivedChangeCurrentPassword != testCurrentPassword ||
		accountSecurityService.receivedChangeNewPassword != testNewPassword {

		t.Fatal("改密应把上下文用户与两个明文密码原样交给业务层")
	}
}

// TestAuthHandler_AccountSecurity_RejectsBadOrigin 验证来源校验先于业务调用。
func TestAuthHandler_AccountSecurity_RejectsBadOrigin(
	t *testing.T,
) {

	originCases := []struct {
		name   string
		origin string
	}{
		{
			name:   "缺失来源",
			origin: "",
		},
		{
			name:   "来源不匹配",
			origin: "https://evil.example.com",
		},
		{
			name:   "来源多了结尾斜杠",
			origin: testAllowedOrigin + "/",
		},
	}

	for _, route := range accountSecurityRoutes() {
		for _, originCase := range originCases {
			t.Run(route.name+"在"+originCase.name+"时返回 403", func(t *testing.T) {
				authHandler, accountSecurityService := newAccountSecurityHandler(
					testAuthSettings(),
				)

				options := validAccountSecurityRequestOptions()
				options.origin = originCase.origin
				options.body = testPasswordChangeBody()

				recorder := performAccountSecurityRequest(
					t,
					authHandler,
					route.method,
					route.path,
					route.handler(authHandler),
					options,
				)

				if recorder.Code != http.StatusForbidden {
					t.Fatalf(
						"期望状态码 %d，实际为 %d",
						http.StatusForbidden,
						recorder.Code,
					)
				}

				assertErrorCode(t, recorder, "origin_not_allowed")

				if accountSecurityService.anyCalled() {
					t.Fatal("来源校验失败时不得调用业务服务")
				}

				assertNoCookiesWritten(t, recorder)
			})
		}
	}

	t.Run("来源出现多次时也拒绝", func(t *testing.T) {
		authHandler, accountSecurityService := newAccountSecurityHandler(
			testAuthSettings(),
		)

		engine := gin.New()

		engine.POST(
			"/auth/logout",
			authHandler.Logout,
		)

		request := httptest.NewRequest(
			http.MethodPost,
			"/auth/logout",
			nil,
		)

		request.Header.Add(
			"Origin",
			testAllowedOrigin,
		)

		request.Header.Add(
			"Origin",
			"https://evil.example.com",
		)

		recorder := httptest.NewRecorder()

		engine.ServeHTTP(
			recorder,
			request,
		)

		assertErrorCode(t, recorder, "origin_not_allowed")

		if accountSecurityService.anyCalled() {
			t.Fatal("来源校验失败时不得调用业务服务")
		}

		assertNoCookiesWritten(t, recorder)
	})
}

// TestAuthHandler_AccountSecurity_RejectsBadCSRF 验证 CSRF 双提交校验先于业务调用。
func TestAuthHandler_AccountSecurity_RejectsBadCSRF(
	t *testing.T,
) {

	csrfCases := []struct {
		name string

		modify func(*accountSecurityRequestOptions)
	}{
		{
			name: "缺失 CSRF 请求头",

			modify: func(options *accountSecurityRequestOptions) {
				options.csrfHeaderValue = ""
			},
		},
		{
			name: "缺失 CSRF Cookie",

			modify: func(options *accountSecurityRequestOptions) {
				options.csrfCookieValue = ""
			},
		},
		{
			name: "请求头与 Cookie 不一致",

			modify: func(options *accountSecurityRequestOptions) {
				options.csrfHeaderValue = "another-csrf-value"
			},
		},
	}

	for _, route := range accountSecurityRoutes() {
		for _, csrfCase := range csrfCases {
			t.Run(route.name+"在"+csrfCase.name+"时返回 403", func(t *testing.T) {
				authHandler, accountSecurityService := newAccountSecurityHandler(
					testAuthSettings(),
				)

				options := validAccountSecurityRequestOptions()
				options.body = testPasswordChangeBody()

				csrfCase.modify(&options)

				recorder := performAccountSecurityRequest(
					t,
					authHandler,
					route.method,
					route.path,
					route.handler(authHandler),
					options,
				)

				if recorder.Code != http.StatusForbidden {
					t.Fatalf(
						"期望状态码 %d，实际为 %d",
						http.StatusForbidden,
						recorder.Code,
					)
				}

				assertErrorCode(t, recorder, "refresh_csrf_mismatch")

				if accountSecurityService.anyCalled() {
					t.Fatal("CSRF 校验失败时不得调用业务服务")
				}

				assertNoCookiesWritten(t, recorder)
			})
		}
	}
}

// TestAuthHandler_AccountSecurity_MissingContext 验证认证上下文缺失时服务零调用。
func TestAuthHandler_AccountSecurity_MissingContext(
	t *testing.T,
) {

	contextCases := []struct {
		name string

		modify func(*accountSecurityRequestOptions)
	}{
		{
			name: "缺失用户编号",

			modify: func(options *accountSecurityRequestOptions) {
				options.omitUserID = true
			},
		},
		{
			name: "缺失会话编号",

			modify: func(options *accountSecurityRequestOptions) {
				options.omitSessionID = true
			},
		},
	}

	for _, route := range accountSecurityRoutes() {
		for _, contextCase := range contextCases {
			t.Run(route.name+"在"+contextCase.name+"时返回 missing_context", func(t *testing.T) {
				authHandler, accountSecurityService := newAccountSecurityHandler(
					testAuthSettings(),
				)

				options := validAccountSecurityRequestOptions()
				options.body = testPasswordChangeBody()

				contextCase.modify(&options)

				recorder := performAccountSecurityRequest(
					t,
					authHandler,
					route.method,
					route.path,
					route.handler(authHandler),
					options,
				)

				// 沿用仓库既有的 missing_context 约定：这是装配问题，属于 500。
				if recorder.Code != http.StatusInternalServerError {
					t.Fatalf(
						"期望状态码 %d，实际为 %d",
						http.StatusInternalServerError,
						recorder.Code,
					)
				}

				assertErrorCode(t, recorder, "missing_context")

				if accountSecurityService.anyCalled() {
					t.Fatal("上下文缺失时不得调用业务服务")
				}

				assertNoCookiesWritten(t, recorder)
			})
		}
	}
}

// TestAuthHandler_Logout_ServiceErrors 验证当前设备退出的错误映射。
func TestAuthHandler_Logout_ServiceErrors(
	t *testing.T,
) {

	errorCases := []struct {
		name string

		serviceErr error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "会话已消失",

			serviceErr: service.ErrAccountSessionInvalid,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "依赖故障",

			serviceErr: errors.New("database is down at secret-host"),

			expectedStatus: http.StatusServiceUnavailable,
			expectedCode:   "auth_unavailable",
		},
	}

	for _, testCase := range errorCases {
		t.Run(testCase.name, func(t *testing.T) {
			authHandler, accountSecurityService := newAccountSecurityHandler(
				testAuthSettings(),
			)

			accountSecurityService.logoutErr = testCase.serviceErr

			recorder := performAccountSecurityRequest(
				t,
				authHandler,
				http.MethodPost,
				"/auth/logout",
				authHandler.Logout,
				validAccountSecurityRequestOptions(),
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"期望状态码 %d，实际为 %d",
					testCase.expectedStatus,
					recorder.Code,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			if !accountSecurityService.logoutCalled {
				t.Fatal("应调用业务服务")
			}

			assertNoCookiesWritten(t, recorder)

			assertNoInternalDetails(t, recorder)
		})
	}
}

// TestAuthHandler_LogoutAll_ServiceErrors 验证全部设备退出的错误映射。
func TestAuthHandler_LogoutAll_ServiceErrors(
	t *testing.T,
) {

	authHandler, accountSecurityService := newAccountSecurityHandler(
		testAuthSettings(),
	)

	accountSecurityService.logoutAllErr = errors.New(
		"database is down at secret-host",
	)

	recorder := performAccountSecurityRequest(
		t,
		authHandler,
		http.MethodPost,
		"/auth/logout-all",
		authHandler.LogoutAll,
		validAccountSecurityRequestOptions(),
	)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"期望状态码 %d，实际为 %d",
			http.StatusServiceUnavailable,
			recorder.Code,
		)
	}

	assertErrorCode(t, recorder, "auth_unavailable")
	assertNoCookiesWritten(t, recorder)
	assertNoInternalDetails(t, recorder)
}

// TestAuthHandler_PasswordChange_InvalidRequests 验证请求体与密码规则的错误码划分。
//
// 解析不了的请求体是 invalid_request，解析成功但字段或规则不合规是
// invalid_password_change：两者的客户端处置不同。
func TestAuthHandler_PasswordChange_InvalidRequests(
	t *testing.T,
) {

	invalidCases := []struct {
		name string

		body string

		expectedCode string
	}{
		{
			name: "空请求体",

			body: "",

			expectedCode: "invalid_request",
		},
		{
			name: "JSON 语法错误",

			body: `{"current_password":`,

			expectedCode: "invalid_request",
		},
		{
			name: "字段类型不对",

			body: `{"current_password": 1, "new_password": 2}`,

			expectedCode: "invalid_request",
		},
		{
			name: "缺少字段",

			body: `{}`,

			expectedCode: "invalid_password_change",
		},
		{
			name: "缺少新密码",

			body: `{"current_password": "` + testCurrentPassword + `"}`,

			expectedCode: "invalid_password_change",
		},
		{
			name: "当前密码为空",

			body: `{"current_password": "", "new_password": "` + testNewPassword + `"}`,

			expectedCode: "invalid_password_change",
		},
		{
			name: "新密码太短",

			body: `{"current_password": "` + testCurrentPassword + `", "new_password": "short"}`,

			expectedCode: "invalid_password_change",
		},
		{
			name: "新密码太长",

			body: `{"current_password": "` + testCurrentPassword +
				`", "new_password": "` + strings.Repeat("a", 129) + `"}`,

			expectedCode: "invalid_password_change",
		},
		{
			name: "新旧密码相同",

			body: `{"current_password": "` + testCurrentPassword +
				`", "new_password": "` + testCurrentPassword + `"}`,

			expectedCode: "invalid_password_change",
		},
	}

	for _, testCase := range invalidCases {
		t.Run(testCase.name+"时返回 400 且服务零调用", func(t *testing.T) {
			authHandler, accountSecurityService := newAccountSecurityHandler(
				testAuthSettings(),
			)

			options := validAccountSecurityRequestOptions()
			options.body = testCase.body

			recorder := performAccountSecurityRequest(
				t,
				authHandler,
				http.MethodPost,
				"/me/password",
				authHandler.ChangePassword,
				options,
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"期望状态码 %d，实际为 %d",
					http.StatusBadRequest,
					recorder.Code,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			if accountSecurityService.anyCalled() {
				t.Fatal("请求不合法时不得调用业务服务")
			}

			assertNoCookiesWritten(t, recorder)
		})
	}
}

// TestAuthHandler_PasswordChange_ServiceErrors 验证改密业务错误的映射。
func TestAuthHandler_PasswordChange_ServiceErrors(
	t *testing.T,
) {

	errorCases := []struct {
		name string

		serviceErr error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "当前密码不正确",

			serviceErr: service.ErrCurrentPasswordIncorrect,

			expectedStatus: http.StatusBadRequest,
			expectedCode:   "current_password_incorrect",
		},
		{
			name: "新密码不合法",

			serviceErr: service.ErrInvalidPasswordChange,

			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_password_change",
		},
		{
			name: "并发改密冲突",

			serviceErr: service.ErrAccountPasswordConflict,

			expectedStatus: http.StatusConflict,
			expectedCode:   "password_change_conflict",
		},
		{
			name: "用户已消失",

			serviceErr: service.ErrAccountSessionInvalid,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "用户被禁用",

			serviceErr: service.ErrUserDisabled,

			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name: "依赖故障",

			serviceErr: errors.New("argon2id failed at secret-host"),

			expectedStatus: http.StatusServiceUnavailable,
			expectedCode:   "auth_unavailable",
		},
	}

	for _, testCase := range errorCases {
		t.Run(testCase.name, func(t *testing.T) {
			authHandler, accountSecurityService := newAccountSecurityHandler(
				testAuthSettings(),
			)

			accountSecurityService.changePasswordErr = testCase.serviceErr

			options := validAccountSecurityRequestOptions()
			options.body = testPasswordChangeBody()

			recorder := performAccountSecurityRequest(
				t,
				authHandler,
				http.MethodPost,
				"/me/password",
				authHandler.ChangePassword,
				options,
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"期望状态码 %d，实际为 %d",
					testCase.expectedStatus,
					recorder.Code,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			if !accountSecurityService.changePasswordCalled {
				t.Fatal("应调用业务服务")
			}

			// 失败响应绝不能清除 Cookie：那会抹掉并发请求刚写入的有效凭据。
			assertNoCookiesWritten(t, recorder)

			assertNoInternalDetails(t, recorder)
		})
	}

	t.Run("旧密码错误不得返回 401", func(t *testing.T) {
		authHandler, accountSecurityService := newAccountSecurityHandler(
			testAuthSettings(),
		)

		accountSecurityService.changePasswordErr = service.ErrCurrentPasswordIncorrect

		recorder := performAccountSecurityRequest(
			t,
			authHandler,
			http.MethodPost,
			"/me/password",
			authHandler.ChangePassword,
			validAccountSecurityRequestOptions(),
		)

		if recorder.Code == http.StatusUnauthorized {
			t.Fatal("旧密码错误返回 401 会让前端误判访问令牌失效并强制登出")
		}
	})
}

// assertNoInternalDetails 断言响应文本没有带出内部错误细节。
func assertNoInternalDetails(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) {

	t.Helper()

	body := recorder.Body.String()

	for _, leaked := range []string{
		"secret-host",
		"database is down",
		"argon2id failed",
	} {
		if strings.Contains(body, leaked) {
			t.Fatalf(
				"响应不得带出内部错误细节 %q",
				leaked,
			)
		}
	}
}

// testClientAddress 是测试用的规范化客户端地址。
const testClientAddress = "203.0.113.9"

// fakeClientAddressResolver 是客户端地址解析的测试替身。
type fakeClientAddressResolver struct {
	address string

	err error
}

// Resolve 返回预设地址或预设错误。
func (r *fakeClientAddressResolver) Resolve(
	request *http.Request,
) (string, error) {

	if r.err != nil {
		return "", r.err
	}

	return r.address, nil
}

// fakeAdmissionLoginCall 记录一次登录准入的入参。
type fakeAdmissionLoginCall struct {
	ClientAddress string

	Username string
}

// fakeAdmissionSessionCall 记录一次刷新会话准入的入参。
type fakeAdmissionSessionCall struct {
	ClientAddress string

	SessionID string
}

// fakeAdmission 是受限入口准入的测试替身。
//
// 逐入口记录入参：卡片要求断言准入发生在业务调用之前、登录准入拿到的是去掉首尾
// 空白的用户名、刷新入口区分"只用 IP"与"IP＋会话"两种判定。摘要与密钥不在这里
// 出现，替身只看得见调用方给出的规范值。
type fakeAdmission struct {
	err error

	loginCalls []fakeAdmissionLoginCall

	registerCalls []string

	refreshIPCalls []string

	refreshSessionCalls []fakeAdmissionSessionCall

	aiCalls []string
}

// AllowLogin 记录一次登录准入。
func (f *fakeAdmission) AllowLogin(
	ctx context.Context,
	clientAddress string,
	username string,
) error {

	f.loginCalls = append(f.loginCalls, fakeAdmissionLoginCall{
		ClientAddress: clientAddress,
		Username:      username,
	})

	return f.err
}

// AllowRegister 记录一次注册准入。
func (f *fakeAdmission) AllowRegister(
	ctx context.Context,
	clientAddress string,
) error {

	f.registerCalls = append(f.registerCalls, clientAddress)

	return f.err
}

// AllowRefreshIP 记录一次只用 IP 的刷新准入。
func (f *fakeAdmission) AllowRefreshIP(
	ctx context.Context,
	clientAddress string,
) error {

	f.refreshIPCalls = append(f.refreshIPCalls, clientAddress)

	return f.err
}

// AllowRefreshSession 记录一次 IP＋会话的刷新准入。
func (f *fakeAdmission) AllowRefreshSession(
	ctx context.Context,
	clientAddress string,
	sessionID string,
) error {

	f.refreshSessionCalls = append(f.refreshSessionCalls, fakeAdmissionSessionCall{
		ClientAddress: clientAddress,
		SessionID:     sessionID,
	})

	return f.err
}

// AllowAI 记录一次 AI 新工作准入。
func (f *fakeAdmission) AllowAI(
	ctx context.Context,
	userID string,
) error {

	f.aiCalls = append(f.aiCalls, userID)

	return f.err
}

// testAuthHandlerOptions 收集认证处理器测试的依赖覆盖项：零值表示使用默认替身。
type testAuthHandlerOptions struct {
	authService AuthService

	sessionLoginService SessionLoginService

	refreshService RefreshService

	accountSecurityService AccountSecurityService

	admission ratelimit.Admission

	clientAddressResolver ClientAddressResolver

	authSettings *AuthSettings
}

// buildTestAuthHandler 用显式依赖构造认证处理器，装配错误原样返回。
func buildTestAuthHandler(
	options testAuthHandlerOptions,
) (*AuthHandler, error) {

	if options.authService == nil {
		options.authService = &fakeAuthService{}
	}

	if options.sessionLoginService == nil {
		options.sessionLoginService = &fakeSessionLoginService{}
	}

	if options.refreshService == nil {
		options.refreshService = &fakeRefreshService{}
	}

	if options.accountSecurityService == nil {
		options.accountSecurityService = &fakeAccountSecurityService{}
	}

	if options.admission == nil {
		options.admission = &fakeAdmission{}
	}

	if options.clientAddressResolver == nil {
		options.clientAddressResolver = &fakeClientAddressResolver{
			address: testClientAddress,
		}
	}

	authSettings := testAuthSettings()

	if options.authSettings != nil {
		authSettings = *options.authSettings
	}

	authHandler, err := NewAuthHandler(
		options.authService,
		options.sessionLoginService,
		options.refreshService,
		options.accountSecurityService,
		options.admission,
		options.clientAddressResolver,
		authSettings,
		zap.NewNop(),
	)
	if err != nil {

		return nil, err
	}

	return authHandler, nil
}

// newTestAuthHandlerWithOptions 用显式依赖创建认证处理器。
func newTestAuthHandlerWithOptions(
	t *testing.T,
	options testAuthHandlerOptions,
) *AuthHandler {

	t.Helper()

	authHandler, err := buildTestAuthHandler(options)
	if err != nil {
		t.Fatalf("创建认证处理器失败：%v", err)
	}

	return authHandler
}

// newTestAuthHandler 用默认替身创建认证处理器。
func newTestAuthHandler(
	t *testing.T,
	authService AuthService,
	sessionLoginService SessionLoginService,
	refreshService RefreshService,
	accountSecurityService AccountSecurityService,
) *AuthHandler {

	t.Helper()

	return newTestAuthHandlerWithOptions(t, testAuthHandlerOptions{
		authService: authService,

		sessionLoginService: sessionLoginService,

		refreshService: refreshService,

		accountSecurityService: accountSecurityService,
	})
}

// newTestAuthHandlerWithSettings 用自定义认证设置创建认证处理器。
func newTestAuthHandlerWithSettings(
	t *testing.T,
	settings AuthSettings,
	authService AuthService,
	sessionLoginService SessionLoginService,
	refreshService RefreshService,
	accountSecurityService AccountSecurityService,
) *AuthHandler {

	t.Helper()

	return newTestAuthHandlerWithOptions(t, testAuthHandlerOptions{
		authService: authService,

		sessionLoginService: sessionLoginService,

		refreshService: refreshService,

		accountSecurityService: accountSecurityService,

		authSettings: &settings,
	})
}

// TestAuthHandler_Register_RateLimitRejected 确认注册被限流时返回统一错误并且
// 不创建用户。
func TestAuthHandler_Register_RateLimitRejected(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		resolverErr error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "额度耗尽",

			admissionErr: ratelimit.NewRateLimitedError(30),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: rateLimitedCode,
		},
		{
			name: "限流不可用",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: rateLimitUnavailableCode,
		},
		{
			name: "准入参数缺陷按不可用处理",

			admissionErr: ratelimit.ErrInvalidBucket,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: rateLimitUnavailableCode,
		},
		{
			name: "转发链非法",

			resolverErr: middleware.ErrInvalidForwardedChain,

			expectedStatus: http.StatusBadRequest,

			expectedCode: invalidClientAddressCode,
		},
		{
			name: "直接对端非法",

			resolverErr: middleware.ErrInvalidRemoteAddress,

			expectedStatus: http.StatusBadRequest,

			expectedCode: invalidClientAddressCode,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			authService := &fakeAuthService{}

			admission := &fakeAdmission{err: testCase.admissionErr}

			authHandler := newTestAuthHandlerWithOptions(
				t,
				testAuthHandlerOptions{
					authService: authService,

					admission: admission,

					clientAddressResolver: &fakeClientAddressResolver{
						address: testClientAddress,
						err:     testCase.resolverErr,
					},
				},
			)

			recorder := performRegisterRequest(
				t,
				authHandler,
				`{
					"username": "alice",
					"password": "starway-test-password"
				}`,
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d",
					recorder.Code,
					testCase.expectedStatus,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			if authService.registerCalled {
				t.Fatal("被限流时不得创建用户")
			}

			expectedAdmissionCalls := 1

			if testCase.resolverErr != nil {
				expectedAdmissionCalls = 0
			}

			if len(admission.registerCalls) != expectedAdmissionCalls {
				t.Fatalf(
					"注册准入次数 = %d，期望 %d",
					len(admission.registerCalls),
					expectedAdmissionCalls,
				)
			}

			if testCase.expectedStatus == http.StatusTooManyRequests {
				if header := recorder.Header().Get("Retry-After"); header != "30" {
					t.Fatalf("Retry-After = %q，期望 30", header)
				}
			}
		})
	}
}

// TestAuthHandler_Register_RateLimitReceivesAddress 确认放行路径把可信客户端
// 地址交给准入，然后才创建用户。
func TestAuthHandler_Register_RateLimitReceivesAddress(t *testing.T) {
	authService := &fakeAuthService{
		user: &model.User{
			ID: "test-user-id",
		},
	}

	admission := &fakeAdmission{}

	authHandler := newTestAuthHandlerWithOptions(
		t,
		testAuthHandlerOptions{
			authService: authService,

			admission: admission,
		},
	)

	recorder := performRegisterRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("状态码 = %d，期望 %d", recorder.Code, http.StatusCreated)
	}

	if len(admission.registerCalls) != 1 {
		t.Fatalf("注册准入次数 = %d，期望 1", len(admission.registerCalls))
	}

	if admission.registerCalls[0] != testClientAddress {
		t.Fatalf(
			"准入收到的客户端地址 = %q，期望 %q",
			admission.registerCalls[0],
			testClientAddress,
		)
	}

	if !authService.registerCalled {
		t.Fatal("准入放行后必须继续创建用户")
	}
}

// TestAuthHandler_Login_RateLimitRejected 确认登录被限流时返回统一错误，且密码
// 校验、会话创建与 Cookie 写入都是零次。
func TestAuthHandler_Login_RateLimitRejected(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		resolverErr error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "额度耗尽",

			admissionErr: ratelimit.NewRateLimitedError(45),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: rateLimitedCode,
		},
		{
			name: "限流不可用",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: rateLimitUnavailableCode,
		},
		{
			name: "转发链非法",

			resolverErr: middleware.ErrInvalidForwardedChain,

			expectedStatus: http.StatusBadRequest,

			expectedCode: invalidClientAddressCode,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			sessionLoginService := &fakeSessionLoginService{
				result: testSessionLoginResult(),
			}

			authHandler := newTestAuthHandlerWithOptions(
				t,
				testAuthHandlerOptions{
					sessionLoginService: sessionLoginService,

					admission: &fakeAdmission{err: testCase.admissionErr},

					clientAddressResolver: &fakeClientAddressResolver{
						address: testClientAddress,
						err:     testCase.resolverErr,
					},
				},
			)

			recorder := performLoginRequest(
				t,
				authHandler,
				`{
					"username": "alice",
					"password": "starway-test-password"
				}`,
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d",
					recorder.Code,
					testCase.expectedStatus,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			if sessionLoginService.called {
				t.Fatal("被限流时不得校验密码或创建会话")
			}

			assertNoCookiesWritten(t, recorder)

			if testCase.expectedStatus == http.StatusTooManyRequests {
				if header := recorder.Header().Get("Retry-After"); header != "45" {
					t.Fatalf("Retry-After = %q，期望 45", header)
				}
			}
		})
	}
}

// TestAuthHandler_Login_RateLimitReceivesNormalizedInput 确认放行路径交给准入的
// 是规范化用户名与可信地址，并且准入之后才校验凭据。
func TestAuthHandler_Login_RateLimitReceivesNormalizedInput(t *testing.T) {
	sessionLoginService := &fakeSessionLoginService{
		result: testSessionLoginResult(),
	}

	admission := &fakeAdmission{}

	authHandler := newTestAuthHandlerWithOptions(
		t,
		testAuthHandlerOptions{
			sessionLoginService: sessionLoginService,

			admission: admission,
		},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "  alice  ",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 %d", recorder.Code, http.StatusOK)
	}

	if len(admission.loginCalls) != 1 {
		t.Fatalf("登录准入次数 = %d，期望 1", len(admission.loginCalls))
	}

	call := admission.loginCalls[0]

	if call.ClientAddress != testClientAddress {
		t.Fatalf(
			"准入收到的客户端地址 = %q，期望 %q",
			call.ClientAddress,
			testClientAddress,
		)
	}

	if call.Username != "alice" {
		t.Fatalf("准入收到的用户名 = %q，期望去掉首尾空白的 alice", call.Username)
	}

	if !sessionLoginService.called {
		t.Fatal("准入放行后必须继续校验凭据")
	}
}

// TestAuthHandler_Login_RateLimitQuotaOnCredentialError 确认凭据错误发生在准入
// 之后：密码校验失败不返还已经消耗的额度。
func TestAuthHandler_Login_RateLimitQuotaOnCredentialError(t *testing.T) {
	sessionLoginService := &fakeSessionLoginService{
		err: service.ErrInvalidCredentials,
	}

	admission := &fakeAdmission{}

	authHandler := newTestAuthHandlerWithOptions(
		t,
		testAuthHandlerOptions{
			sessionLoginService: sessionLoginService,

			admission: admission,
		},
	)

	recorder := performLoginRequest(
		t,
		authHandler,
		`{
			"username": "alice",
			"password": "starway-test-password"
		}`,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 %d", recorder.Code, http.StatusUnauthorized)
	}

	assertErrorCode(t, recorder, "invalid_credentials")

	if len(admission.loginCalls) != 1 {
		t.Fatalf("登录准入次数 = %d，期望 1", len(admission.loginCalls))
	}

	assertNoCookiesWritten(t, recorder)
}

// TestAuthHandler_InvalidRequestSkipsRateLimitQuota 确认格式非法的注册与登录请求既
// 不消耗额度，也不进入业务层。
func TestAuthHandler_InvalidRequestSkipsRateLimitQuota(t *testing.T) {
	testCases := []struct {
		name string

		register bool

		body string
	}{
		{
			name: "注册 JSON 非法",

			register: true,

			body: `{"username":`,
		},
		{
			name: "注册用户名非法",

			register: true,

			body: `{"username":"ab","password":"starway-test-password"}`,
		},
		{
			name: "注册密码非法",

			register: true,

			body: `{"username":"alice","password":"123456"}`,
		},
		{
			name: "登录 JSON 非法",

			body: `{"username":`,
		},
		{
			name: "登录凭据字段非法",

			body: `{"username":"ab","password":""}`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			authService := &fakeAuthService{}

			sessionLoginService := &fakeSessionLoginService{
				result: testSessionLoginResult(),
			}

			admission := &fakeAdmission{}

			authHandler := newTestAuthHandlerWithOptions(
				t,
				testAuthHandlerOptions{
					authService: authService,

					sessionLoginService: sessionLoginService,

					admission: admission,
				},
			)

			var recorder *httptest.ResponseRecorder

			if testCase.register {
				recorder = performRegisterRequest(t, authHandler, testCase.body)
			} else {
				recorder = performLoginRequest(t, authHandler, testCase.body)
			}

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"状态码 = %d，期望 %d",
					recorder.Code,
					http.StatusBadRequest,
				)
			}

			if len(admission.loginCalls)+len(admission.registerCalls) != 0 {
				t.Fatal("格式非法的请求不得消耗额度")
			}

			if authService.registerCalled || sessionLoginService.called {
				t.Fatal("格式非法的请求不得进入业务层")
			}
		})
	}
}

// TestAuthHandler_Refresh_RateLimitRejected 确认刷新入口的准入失败映射成统一的
// 429 或 503，且不写任何 Cookie。
func TestAuthHandler_Refresh_RateLimitRejected(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		expectedStatus int

		expectedCode string
	}{
		{
			name: "额度耗尽",

			admissionErr: ratelimit.NewRateLimitedError(20),

			expectedStatus: http.StatusTooManyRequests,

			expectedCode: rateLimitedCode,
		},
		{
			name: "限流不可用",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: rateLimitUnavailableCode,
		},
		{
			name: "准入参数缺陷按不可用处理",

			admissionErr: ratelimit.ErrInvalidBucket,

			expectedStatus: http.StatusServiceUnavailable,

			expectedCode: rateLimitUnavailableCode,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			refreshService := &fakeRefreshService{
				result: testRefreshResult(),

				err: testCase.admissionErr,
			}

			authHandler := newTestAuthHandlerWithOptions(
				t,
				testAuthHandlerOptions{
					refreshService: refreshService,
				},
			)

			recorder := performRefreshRequest(
				t,
				authHandler,
				validRefreshRequestOptions(),
			)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d",
					recorder.Code,
					testCase.expectedStatus,
				)
			}

			assertErrorCode(t, recorder, testCase.expectedCode)

			assertNoCookiesWritten(t, recorder)

			if testCase.expectedStatus == http.StatusTooManyRequests {
				if header := recorder.Header().Get("Retry-After"); header != "20" {
					t.Fatalf("Retry-After = %q，期望 20", header)
				}
			}
		})
	}
}

// TestAuthHandler_Refresh_RateLimitReceivesAddress 确认刷新业务拿到的是按受信代理
// 规则解析出的客户端地址。
func TestAuthHandler_Refresh_RateLimitReceivesAddress(t *testing.T) {
	refreshService := &fakeRefreshService{
		result: testRefreshResult(),
	}

	authHandler := newTestAuthHandlerWithOptions(
		t,
		testAuthHandlerOptions{
			refreshService: refreshService,
		},
	)

	options := validRefreshRequestOptions()

	recorder := performRefreshRequest(
		t,
		authHandler,
		options,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 %d", recorder.Code, http.StatusOK)
	}

	if !refreshService.called {
		t.Fatal("准入放行后必须继续刷新")
	}

	if refreshService.receivedClientAddress != testClientAddress {
		t.Fatalf(
			"刷新业务收到的客户端地址 = %q，期望 %q",
			refreshService.receivedClientAddress,
			testClientAddress,
		)
	}

	if refreshService.receivedRefreshToken != options.refreshCookieValue {
		t.Fatal("刷新业务收到的刷新令牌与请求 Cookie 不一致")
	}

	if refreshService.receivedCSRFToken != options.csrfHeaderValue {
		t.Fatal("刷新业务收到的 CSRF 取值与请求头不一致")
	}
}

// TestAuthHandler_Refresh_RateLimitInvalidClientAddress 确认地址无法可信解析时返回
// 400，并且在解析之前不进入刷新业务。
func TestAuthHandler_Refresh_RateLimitInvalidClientAddress(t *testing.T) {
	refreshService := &fakeRefreshService{
		result: testRefreshResult(),
	}

	authHandler := newTestAuthHandlerWithOptions(
		t,
		testAuthHandlerOptions{
			refreshService: refreshService,

			clientAddressResolver: &fakeClientAddressResolver{
				address: testClientAddress,

				err: middleware.ErrInvalidForwardedChain,
			},
		},
	)

	recorder := performRefreshRequest(
		t,
		authHandler,
		validRefreshRequestOptions(),
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"状态码 = %d，期望 %d",
			recorder.Code,
			http.StatusBadRequest,
		)
	}

	assertErrorCode(t, recorder, invalidClientAddressCode)

	assertNoCookiesWritten(t, recorder)

	if refreshService.called {
		t.Fatal("地址无法可信解析时不得进入刷新业务")
	}
}

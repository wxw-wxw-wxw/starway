package middleware

import (
	"context"           // 构造带取消信号与标记值的请求上下文。
	"encoding/json"     // 解析响应体中的错误码。
	"errors"            // 构造查询失败并判断哨兵错误。
	"net/http"          // 断言 HTTP 状态码。
	"net/http/httptest" // 构造请求与记录响应。
	"strings"           // 构造大写编号。
	"testing"           // 提供 Go 单元测试能力。
	"time"              // 构造会话时间字段。

	"github.com/gin-gonic/gin"     // 执行中间件与检查上下文。
	"github.com/golang-jwt/jwt/v5" // 构造令牌声明。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户角色与状态常量。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造认证查询结果与哨兵错误。
	"github.com/wxw-wxw-wxw/starway/internal/token"      // 构造令牌声明类型。
)

// 会话编号与用户编号都使用 uuid 形式，与数据库主键一致。
const (
	testSessionUserID = "11111111-1111-4111-8111-111111111111"

	testSessionID = "22222222-2222-4222-8222-222222222222"
)

// recordingTokenParser 记录解析次数，并返回预置的声明或错误。
type recordingTokenParser struct {
	claims *token.Claims

	err error

	calls int

	gotToken string
}

func (f *recordingTokenParser) Parse(
	tokenString string,
) (*token.Claims, error) {

	f.calls++

	f.gotToken = tokenString

	if f.err != nil {
		return nil, f.err
	}

	return f.claims, nil
}

// fakeSessionLookup 记录是否查库、传入了什么，并返回预置的查询结果。
type fakeSessionLookup struct {
	principal *repository.AuthSessionPrincipal

	err error

	calls int

	gotContext context.Context

	gotUserID string

	gotSessionID string
}

func (f *fakeSessionLookup) GetSessionForAuth(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.AuthSessionPrincipal, error) {

	f.calls++

	f.gotContext = ctx
	f.gotUserID = userID
	f.gotSessionID = sessionID

	if f.err != nil {
		return nil, f.err
	}

	return f.principal, nil
}

// newSessionAuthClaims 构造一枚有效会话令牌的声明。
//
// 角色写成 student：它只是历史字段，中间件必须忽略它。
func newSessionAuthClaims() *token.Claims {

	now := time.Now()

	return &token.Claims{
		Role: model.UserRoleStudent,

		SessionID: testSessionID,

		RegisteredClaims: jwt.RegisteredClaims{
			Subject: testSessionUserID,

			IssuedAt: jwt.NewNumericDate(
				now,
			),

			ExpiresAt: jwt.NewNumericDate(
				now.Add(
					time.Hour,
				),
			),
		},
	}
}

// newSessionAuthClaimsWith 构造指定编号的令牌声明。
func newSessionAuthClaimsWith(
	userID string,
	sessionID string,
) *token.Claims {

	claims := newSessionAuthClaims()

	claims.Subject = userID
	claims.SessionID = sessionID

	return claims
}

// newSessionAuthPrincipal 构造一条有效期一小时、用户启用的会话查询结果。
func newSessionAuthPrincipal(
	observedAt time.Time,
) *repository.AuthSessionPrincipal {

	return newSessionAuthPrincipalAt(
		observedAt,
		observedAt.Add(
			time.Hour,
		),
	)
}

// newSessionAuthPrincipalAt 构造指定观察时间与到期时间的会话查询结果。
//
// 角色写成 teacher，与令牌里的 student 不同：只有数据库角色被使用时，后续处理器
// 才会看到 teacher。
func newSessionAuthPrincipalAt(
	observedAt time.Time,
	expiresAt time.Time,
) *repository.AuthSessionPrincipal {

	return &repository.AuthSessionPrincipal{
		Session: model.AuthSession{
			ID: testSessionID,

			UserID: testSessionUserID,

			CreatedAt: observedAt.Add(
				-time.Hour,
			),

			ExpiresAt: expiresAt,
		},

		Role: model.UserRoleTeacher,

		Status: model.UserStatusActive,

		ObservedAt: observedAt,
	}
}

// newRevokedSessionAuthPrincipal 构造一条已撤销但仍未到期的会话。
func newRevokedSessionAuthPrincipal(
	observedAt time.Time,
) *repository.AuthSessionPrincipal {

	principal := newSessionAuthPrincipal(
		observedAt,
	)

	revokedAt := observedAt.Add(
		-time.Minute,
	)

	principal.Session.RevokedAt = &revokedAt

	return principal
}

// runSessionAuth 直接执行中间件，返回响应与 Gin 上下文。
//
// 用 CreateTestContext 而不是路由：被拒绝的请求不会执行下游处理器，只有直接拿到
// 上下文才能断言“失败时没有写入任何身份”。authorization 为空表示不带请求头；
// requestContext 为空表示使用请求自带的上下文。
func runSessionAuth(
	t *testing.T,
	parser TokenParser,
	lookup SessionLookup,
	authorization string,
	requestContext context.Context,
) (*httptest.ResponseRecorder, *gin.Context) {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	recorder := httptest.NewRecorder()

	ginContext, _ := gin.CreateTestContext(
		recorder,
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/test",
		nil,
	)

	if authorization != "" {
		request.Header.Set(
			"Authorization",
			authorization,
		)
	}

	if requestContext != nil {
		request = request.WithContext(
			requestContext,
		)
	}

	ginContext.Request = request

	SessionAuth(
		parser,
		lookup,
	)(ginContext)

	return recorder, ginContext
}

// requireSessionAuthResponse 断言状态码与响应体中的错误码。
func requireSessionAuthResponse(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	expectedStatus int,
	expectedCode string,
) {

	t.Helper()

	if recorder.Code != expectedStatus {
		t.Fatalf(
			"预期状态码 %d，实际 %d：%s",
			expectedStatus,
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var payload struct {
		Code string `json:"code"`
	}

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&payload,
	); err != nil {
		t.Fatalf(
			"解析响应体失败：%v",
			err,
		)
	}

	if payload.Code != expectedCode {
		t.Fatalf(
			"预期错误码 %q，实际 %q",
			expectedCode,
			payload.Code,
		)
	}
}

// requireSessionAuthAborted 断言请求被终止，且没有写入任何身份。
func requireSessionAuthAborted(
	t *testing.T,
	ginContext *gin.Context,
) {

	t.Helper()

	if !ginContext.IsAborted() {
		t.Fatal(
			"认证失败必须终止请求，不得进入下游处理器",
		)
	}

	for _, key := range []string{
		ContextUserID,
		ContextRole,
		ContextSessionID,
	} {

		if value, exists := ginContext.Get(
			key,
		); exists {
			t.Fatalf(
				"认证失败不得写入身份 %s：%v",
				key,
				value,
			)
		}
	}
}

// TestSessionAuthMiddleware_Success 验证有效会话放行，且角色取自数据库。
func TestSessionAuthMiddleware_Success(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	lookup := &fakeSessionLookup{
		principal: newSessionAuthPrincipal(
			time.Now(),
		),
	}

	router := gin.New()

	router.Use(
		SessionAuth(
			&recordingTokenParser{
				claims: newSessionAuthClaims(),
			},
			lookup,
		),
	)

	var (
		handlerCalled bool

		gotUserID any

		gotRole any

		gotSessionID any
	)

	router.GET(
		"/test",
		func(c *gin.Context) {

			handlerCalled = true

			gotUserID, _ = c.Get(
				ContextUserID,
			)

			gotRole, _ = c.Get(
				ContextRole,
			)

			gotSessionID, _ = c.Get(
				ContextSessionID,
			)

			c.Status(
				http.StatusOK,
			)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/test",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	router.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期 200，实际 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if !handlerCalled {
		t.Fatal(
			"有效会话必须进入下游处理器",
		)
	}

	// 角色来自数据库查询：令牌里的 student 不生效。
	if gotUserID != testSessionUserID ||
		gotRole != model.UserRoleTeacher ||
		gotSessionID != testSessionID {

		t.Fatalf(
			"处理器取得的身份不正确：userID=%v role=%v sessionID=%v",
			gotUserID,
			gotRole,
			gotSessionID,
		)
	}

	if lookup.calls != 1 {
		t.Fatalf(
			"预期查询一次会话，实际 %d 次",
			lookup.calls,
		)
	}

	if lookup.gotUserID != testSessionUserID ||
		lookup.gotSessionID != testSessionID {

		t.Fatalf(
			"查询参数应取自令牌声明：userID=%q sessionID=%q",
			lookup.gotUserID,
			lookup.gotSessionID,
		)
	}

	if lookup.gotContext == nil {
		t.Fatal(
			"查库必须带上请求上下文",
		)
	}
}

// TestSessionAuthMiddleware_RejectsOldTokenWithoutSessionID 验证无 sid 的旧令牌被拒绝。
func TestSessionAuthMiddleware_RejectsOldTokenWithoutSessionID(
	t *testing.T,
) {

	lookup := &fakeSessionLookup{
		principal: newSessionAuthPrincipal(
			time.Now(),
		),
	}

	oldClaims := &token.Claims{
		Role: model.UserRoleStudent,

		RegisteredClaims: jwt.RegisteredClaims{
			Subject: testSessionUserID,
		},
	}

	recorder, ginContext := runSessionAuth(
		t,
		&recordingTokenParser{
			claims: oldClaims,
		},
		lookup,
		"Bearer old-token",
		nil,
	)

	requireSessionAuthResponse(
		t,
		recorder,
		http.StatusUnauthorized,
		"invalid_token",
	)

	requireSessionAuthAborted(
		t,
		ginContext,
	)

	if lookup.calls != 0 {
		t.Fatalf(
			"无 sid 的旧令牌不得查库，实际查询 %d 次",
			lookup.calls,
		)
	}
}

// TestSessionAuthMiddleware_RejectsMissingOrMalformedBearer 验证请求头问题一律不查库。
func TestSessionAuthMiddleware_RejectsMissingOrMalformedBearer(
	t *testing.T,
) {

	cases := []struct {
		name string

		authorization string

		expectedCode string
	}{
		{
			name:          "缺少请求头",
			authorization: "",
			expectedCode:  "missing_token",
		},
		{
			name:          "缺少 Bearer 前缀",
			authorization: "test-token",
			expectedCode:  "invalid_token",
		},
		{
			name:          "只有 Bearer",
			authorization: "Bearer",
			expectedCode:  "invalid_token",
		},
		{
			name:          "前缀大小写不符",
			authorization: "bearer test-token",
			expectedCode:  "invalid_token",
		},
		{
			name:          "换用其他认证方案",
			authorization: "Token test-token",
			expectedCode:  "invalid_token",
		},
		{
			name:          "Bearer 后为空",
			authorization: "Bearer ",
			expectedCode:  "invalid_token",
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				parser := &recordingTokenParser{
					claims: newSessionAuthClaims(),
				}

				lookup := &fakeSessionLookup{
					principal: newSessionAuthPrincipal(
						time.Now(),
					),
				}

				recorder, ginContext := runSessionAuth(
					t,
					parser,
					lookup,
					testCase.authorization,
					nil,
				)

				requireSessionAuthResponse(
					t,
					recorder,
					http.StatusUnauthorized,
					testCase.expectedCode,
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)

				if parser.calls != 0 {
					t.Fatalf(
						"请求头不合法时不得解析令牌，实际解析 %d 次",
						parser.calls,
					)
				}

				if lookup.calls != 0 {
					t.Fatalf(
						"请求头不合法时不得查库，实际查询 %d 次",
						lookup.calls,
					)
				}
			},
		)
	}
}

// TestSessionAuthMiddleware_RejectsInvalidToken 验证解析失败与编号非法都不查库。
func TestSessionAuthMiddleware_RejectsInvalidToken(
	t *testing.T,
) {

	cases := []struct {
		name string

		parseError error

		claims *token.Claims
	}{
		{
			name:       "解析失败",
			parseError: errors.New("invalid token"),
			claims:     newSessionAuthClaims(),
		},
		{
			name:   "解析返回空声明",
			claims: nil,
		},
		{
			name:   "用户编号不是 uuid",
			claims: newSessionAuthClaimsWith("user-123", testSessionID),
		},
		{
			name:   "用户编号为空",
			claims: newSessionAuthClaimsWith("", testSessionID),
		},
		{
			name:   "会话编号不是 uuid",
			claims: newSessionAuthClaimsWith(testSessionUserID, "session-123"),
		},
		{
			name:   "会话编号为空",
			claims: newSessionAuthClaimsWith(testSessionUserID, ""),
		},
		{
			name:   "会话编号连字符错位",
			claims: newSessionAuthClaimsWith(testSessionUserID, "22222222-2222-4222-8222-22222222222"),
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				parser := &recordingTokenParser{
					claims: testCase.claims,

					err: testCase.parseError,
				}

				lookup := &fakeSessionLookup{
					principal: newSessionAuthPrincipal(
						time.Now(),
					),
				}

				recorder, ginContext := runSessionAuth(
					t,
					parser,
					lookup,
					"Bearer test-token",
					nil,
				)

				requireSessionAuthResponse(
					t,
					recorder,
					http.StatusUnauthorized,
					"invalid_token",
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)

				if lookup.calls != 0 {
					t.Fatalf(
						"令牌不可用时不得查库，实际查询 %d 次",
						lookup.calls,
					)
				}
			},
		)
	}
}

// TestSessionAuthMiddleware_RejectsSessionStates 验证不存在、撤销、过期的会话都被拒绝。
func TestSessionAuthMiddleware_RejectsSessionStates(
	t *testing.T,
) {

	observedAt := time.Now()

	cases := []struct {
		name string

		lookup *fakeSessionLookup
	}{
		{
			name: "会话不存在或不属于该用户",

			lookup: &fakeSessionLookup{
				err: repository.ErrAuthSessionNotFound,
			},
		},
		{
			name: "会话已撤销",

			lookup: &fakeSessionLookup{
				principal: newRevokedSessionAuthPrincipal(
					observedAt,
				),
			},
		},
		{
			name: "会话已过期",

			lookup: &fakeSessionLookup{
				principal: newSessionAuthPrincipalAt(
					observedAt,
					observedAt.Add(
						-time.Microsecond,
					),
				),
			},
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				recorder, ginContext := runSessionAuth(
					t,
					&recordingTokenParser{
						claims: newSessionAuthClaims(),
					},
					testCase.lookup,
					"Bearer test-token",
					nil,
				)

				// 三种情况同一种拒绝：不泄露会话是否存在、是否属于别人。
				requireSessionAuthResponse(
					t,
					recorder,
					http.StatusUnauthorized,
					"session_invalid",
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)

				if testCase.lookup.calls != 1 {
					t.Fatalf(
						"预期查询一次会话，实际 %d 次",
						testCase.lookup.calls,
					)
				}
			},
		)
	}
}

// TestSessionAuthMiddleware_AcceptsUppercaseSessionIdentifiers 验证大写编号同样能认证。
//
// uuid 的文本形式大小写都合法，数据库也认得出，因此不能出现“查得到、却因为大小写
// 不同而被中间件拒绝”的落差。
func TestSessionAuthMiddleware_AcceptsUppercaseSessionIdentifiers(
	t *testing.T,
) {

	uppercaseUserID := strings.ToUpper(
		testSessionUserID,
	)

	uppercaseSessionID := strings.ToUpper(
		testSessionID,
	)

	lookup := &fakeSessionLookup{
		principal: newSessionAuthPrincipal(
			time.Now(),
		),
	}

	recorder, ginContext := runSessionAuth(
		t,
		&recordingTokenParser{
			claims: newSessionAuthClaimsWith(
				uppercaseUserID,
				uppercaseSessionID,
			),
		},
		lookup,
		"Bearer test-token",
		nil,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"大写编号应通过认证，实际 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if ginContext.IsAborted() {
		t.Fatal(
			"大写编号不应终止请求",
		)
	}

	// 写入上下文的身份取数据库的规范小写形式，与库里的值逐字符一致。
	if userID, _ := ginContext.Get(
		ContextUserID,
	); userID != testSessionUserID {

		t.Fatalf(
			"上下文里的用户编号应为规范小写，实际 %v",
			userID,
		)
	}

	if sessionID, _ := ginContext.Get(
		ContextSessionID,
	); sessionID != testSessionID {

		t.Fatalf(
			"上下文里的会话编号应为规范小写，实际 %v",
			sessionID,
		)
	}

	// 查询参数原样使用令牌里的编号：数据库认得任何一种合法的 uuid 写法。
	if lookup.gotUserID != uppercaseUserID ||
		lookup.gotSessionID != uppercaseSessionID {

		t.Fatalf(
			"查询参数应为令牌里的原编号：userID=%q sessionID=%q",
			lookup.gotUserID,
			lookup.gotSessionID,
		)
	}
}

// TestSessionAuthMiddleware_RejectsMismatchedSession 验证查询结果与令牌不符时拒绝。
func TestSessionAuthMiddleware_RejectsMismatchedSession(
	t *testing.T,
) {

	observedAt := time.Now()

	otherSessionPrincipal := newSessionAuthPrincipal(
		observedAt,
	)

	otherSessionPrincipal.Session.ID = "33333333-3333-4333-8333-333333333333"

	otherUserPrincipal := newSessionAuthPrincipal(
		observedAt,
	)

	otherUserPrincipal.Session.UserID = "44444444-4444-4444-8444-444444444444"

	cases := []struct {
		name string

		principal *repository.AuthSessionPrincipal
	}{
		{
			name:      "查询返回空结果",
			principal: nil,
		},
		{
			name:      "查询返回了别的会话",
			principal: otherSessionPrincipal,
		},
		{
			name:      "查询返回了别人的会话",
			principal: otherUserPrincipal,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				recorder, ginContext := runSessionAuth(
					t,
					&recordingTokenParser{
						claims: newSessionAuthClaims(),
					},
					&fakeSessionLookup{
						principal: testCase.principal,
					},
					"Bearer test-token",
					nil,
				)

				requireSessionAuthResponse(
					t,
					recorder,
					http.StatusUnauthorized,
					"session_invalid",
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)
			},
		)
	}
}

// TestSessionAuthMiddleware_RejectsDisabledUser 验证禁用用户返回 403。
func TestSessionAuthMiddleware_RejectsDisabledUser(
	t *testing.T,
) {

	principal := newSessionAuthPrincipal(
		time.Now(),
	)

	principal.Status = model.UserStatusDisabled

	lookup := &fakeSessionLookup{
		principal: principal,
	}

	recorder, ginContext := runSessionAuth(
		t,
		&recordingTokenParser{
			claims: newSessionAuthClaims(),
		},
		lookup,
		"Bearer test-token",
		nil,
	)

	requireSessionAuthResponse(
		t,
		recorder,
		http.StatusForbidden,
		"user_disabled",
	)

	requireSessionAuthAborted(
		t,
		ginContext,
	)

	if lookup.calls != 1 {
		t.Fatalf(
			"预期查询一次会话，实际 %d 次",
			lookup.calls,
		)
	}
}

// TestSessionAuthMiddleware_DatabaseFailureReturnsServiceUnavailable 验证数据库故障失败关闭。
func TestSessionAuthMiddleware_DatabaseFailureReturnsServiceUnavailable(
	t *testing.T,
) {

	cases := []struct {
		name string

		lookupError error
	}{
		{
			name:        "连接失败",
			lookupError: errors.New("connection refused"),
		},
		{
			name:        "查询超时",
			lookupError: context.DeadlineExceeded,
		},
		{
			name:        "请求上下文取消",
			lookupError: context.Canceled,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				lookup := &fakeSessionLookup{
					err: testCase.lookupError,
				}

				recorder, ginContext := runSessionAuth(
					t,
					&recordingTokenParser{
						claims: newSessionAuthClaims(),
					},
					lookup,
					"Bearer test-token",
					nil,
				)

				// 绝不退化成“签名验过就放行”。
				requireSessionAuthResponse(
					t,
					recorder,
					http.StatusServiceUnavailable,
					"auth_unavailable",
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)

				if lookup.calls != 1 {
					t.Fatalf(
						"预期查询一次会话，实际 %d 次",
						lookup.calls,
					)
				}
			},
		)
	}
}

// sessionAuthContextKey 是测试用的上下文键类型，避免与其他包的键冲突。
type sessionAuthContextKey struct{}

// TestSessionAuthMiddleware_PassesRequestContextToLookup 验证请求取消会传给查询。
func TestSessionAuthMiddleware_PassesRequestContextToLookup(
	t *testing.T,
) {

	lookup := &fakeSessionLookup{
		principal: newSessionAuthPrincipal(
			time.Now(),
		),
	}

	requestContext, cancel := context.WithCancel(
		context.WithValue(
			context.Background(),
			sessionAuthContextKey{},
			"request-context-value",
		),
	)

	// 请求已经取消：上下文必须原样传给查询，由查询自行失败。
	cancel()

	recorder, ginContext := runSessionAuth(
		t,
		&recordingTokenParser{
			claims: newSessionAuthClaims(),
		},
		lookup,
		"Bearer test-token",
		requestContext,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"预期 200，实际 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if ginContext.IsAborted() {
		t.Fatal(
			"有效会话不应终止请求",
		)
	}

	if lookup.gotContext == nil {
		t.Fatal(
			"查库必须带上请求上下文",
		)
	}

	if !errors.Is(
		lookup.gotContext.Err(),
		context.Canceled,
	) {
		t.Fatalf(
			"请求取消必须传给查询，实际 %v",
			lookup.gotContext.Err(),
		)
	}

	if value, _ := lookup.gotContext.Value(
		sessionAuthContextKey{},
	).(string); value != "request-context-value" {

		t.Fatalf(
			"请求上下文的值未传给查询：%v",
			value,
		)
	}
}

// TestSessionAuthMiddleware_ExpiryUsesDatabaseObservationTime 验证到期只看数据库时间。
//
// 令牌自身的期限由解析器负责；本中间件只比较数据库观察时间与会话到期时间，
// 因此令牌里写成“一小时后过期”也不影响判断。
func TestSessionAuthMiddleware_ExpiryUsesDatabaseObservationTime(
	t *testing.T,
) {

	observedAt := time.Date(
		2026,
		time.September,
		18,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	localNow := time.Now()

	cases := []struct {
		name string

		observedAt time.Time

		expiresAt time.Time

		expectedStatus int

		expectedCode string
	}{
		{
			name:       "到期时间晚于观察时间一小时",
			observedAt: observedAt,
			expiresAt:  observedAt.Add(time.Hour),

			expectedStatus: http.StatusOK,
		},
		{
			name:       "边界：到期时间晚于观察时间一微秒",
			observedAt: observedAt,
			expiresAt:  observedAt.Add(time.Microsecond),

			expectedStatus: http.StatusOK,
		},
		{
			name:       "边界：到期时间等于观察时间",
			observedAt: observedAt,
			expiresAt:  observedAt,

			expectedStatus: http.StatusUnauthorized,

			expectedCode: "session_invalid",
		},
		{
			name:       "边界：到期时间早于观察时间一微秒",
			observedAt: observedAt,
			expiresAt:  observedAt.Add(-time.Microsecond),

			expectedStatus: http.StatusUnauthorized,

			expectedCode: "session_invalid",
		},
		{
			// 本机时钟认为早就过期，数据库时间说还没到期：必须放行。
			name:       "本机时钟判断过期、数据库时间判断有效",
			observedAt: localNow.Add(-49 * time.Hour),
			expiresAt:  localNow.Add(-48 * time.Hour),

			expectedStatus: http.StatusOK,
		},
		{
			// 本机时钟认为还没到期，数据库时间说已经过期：必须拒绝。
			name:       "本机时钟判断有效、数据库时间判断过期",
			observedAt: localNow.Add(48 * time.Hour),
			expiresAt:  localNow.Add(47 * time.Hour),

			expectedStatus: http.StatusUnauthorized,

			expectedCode: "session_invalid",
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				recorder, ginContext := runSessionAuth(
					t,
					&recordingTokenParser{
						claims: newSessionAuthClaims(),
					},
					&fakeSessionLookup{
						principal: newSessionAuthPrincipalAt(
							testCase.observedAt,
							testCase.expiresAt,
						),
					},
					"Bearer test-token",
					nil,
				)

				if testCase.expectedStatus == http.StatusOK {

					if recorder.Code != http.StatusOK {
						t.Fatalf(
							"预期 200，实际 %d：%s",
							recorder.Code,
							recorder.Body.String(),
						)
					}

					if ginContext.IsAborted() {
						t.Fatal(
							"有效会话不应终止请求",
						)
					}

					return
				}

				requireSessionAuthResponse(
					t,
					recorder,
					testCase.expectedStatus,
					testCase.expectedCode,
				)

				requireSessionAuthAborted(
					t,
					ginContext,
				)
			},
		)
	}
}

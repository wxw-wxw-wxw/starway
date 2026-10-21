package service

import (
	"bytes"           // 比较摘要字节，确认写库的是摘要而非明文。
	"context"         // 传请求上下文与已取消的上下文。
	"crypto/rand"     // 校验生产默认随机源。
	"encoding/base64" // 解码生成的凭据，核对其熵长度。
	"encoding/json"   // 断言凭据不参与 JSON 序列化。
	"errors"          // 断言可区分的业务错误。
	"strings"         // 断言错误文本不泄露内部细节。
	"testing"         // 测试框架。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户与会话模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用建会话参数与错误哨兵。
)

// 登录会话服务假依赖的步骤名。
//
// 复用刷新测试里的 refreshStepLog：它是一个通用的调用顺序记录器，这里只换一套步骤名。
const (
	stepVerify = "校验凭据"

	stepRandomCredential = "生成凭据随机字节"

	stepCreateSession = "写入会话"

	stepSignSession = "签发访问令牌"
)

// testLoginPassword 是测试用明文密码。
//
// 它必须不出现在任何对外错误文本里：服务只把它转交给凭据校验方。
const testLoginPassword = "starway-test-password"

// fakeSessionLoginVerifier 是登录会话服务的假凭据校验方。
type fakeSessionLoginVerifier struct {
	steps *refreshStepLog

	user *model.User
	err  error

	calls int

	gotUsername string

	gotPassword string
}

// Login 模拟凭据与用户状态校验。
func (f *fakeSessionLoginVerifier) Login(
	ctx context.Context,
	username string,
	password string,
) (*model.User, error) {

	f.calls++

	f.gotUsername = username
	f.gotPassword = password

	f.steps.record(stepVerify)

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

// fakeSessionLoginRepository 是登录会话服务的假仓储。
type fakeSessionLoginRepository struct {
	steps *refreshStepLog

	session *model.AuthSession
	token   *model.AuthRefreshToken
	err     error

	createCalls int

	gotCreateParams repository.CreateAuthSessionParams

	revokeSession *model.AuthSession
	revokeErr     error

	revokeCalls int

	gotRevokeUserID string

	gotRevokeSessionID string

	// gotRevokeContextErr 记录撤销收到上下文时的取消状态。
	//
	// 签发失败后的清理必须用去掉了取消信号的上下文：请求已经取消时仍然要尝试一次
	// 撤销，否则会留下客户端永远拿不到凭据的会话。
	gotRevokeContextErr error
}

// CreateSession 模拟事务化写入会话与首个刷新令牌。
func (f *fakeSessionLoginRepository) CreateSession(
	ctx context.Context,
	params repository.CreateAuthSessionParams,
) (*model.AuthSession, *model.AuthRefreshToken, error) {

	f.createCalls++

	f.gotCreateParams = params

	f.steps.record(stepCreateSession)

	if f.err != nil {
		return nil, nil, f.err
	}

	return f.session, f.token, nil
}

// RevokeSession 模拟撤销单条设备会话。
func (f *fakeSessionLoginRepository) RevokeSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.AuthSession, error) {

	f.revokeCalls++

	f.gotRevokeUserID = userID
	f.gotRevokeSessionID = sessionID

	f.gotRevokeContextErr = ctx.Err()

	f.steps.record(stepRevoke)

	if f.revokeErr != nil {
		return nil, f.revokeErr
	}

	return f.revokeSession, nil
}

// sequenceRandomReader 依次输出递增字节。
//
// 登录会连续生成两枚凭据：用固定值的随机源会让两者完全相同，也就无法证明刷新令牌摘要
// 与 CSRF 摘要分别写进了正确的字段。指针接收者让计数跨调用保留。
type sequenceRandomReader struct {
	steps *refreshStepLog

	next byte
}

// Read 用递增字节填满缓冲区。
func (r *sequenceRandomReader) Read(
	target []byte,
) (int, error) {

	r.steps.record(stepRandomCredential)

	for index := range target {

		target[index] = r.next

		r.next++
	}

	return len(target), nil
}

// newLoginDependencies 构造一组互不干扰的假依赖。
func newLoginDependencies() (
	*fakeSessionLoginVerifier,
	*fakeSessionLoginRepository,
	*fakeSessionTokenSigner,
	*refreshStepLog,
) {

	steps := &refreshStepLog{}

	verifier := &fakeSessionLoginVerifier{
		steps: steps,

		user: &model.User{
			ID:       testRefreshUserID,
			Username: "alice",
			Role:     "student",
			Status:   "active",
		},
	}

	sessionRepository := &fakeSessionLoginRepository{
		steps: steps,

		session: newCreatedSession(),
	}

	signer := &fakeSessionTokenSigner{
		steps: steps,

		accessToken: "test-access-token",
	}

	return verifier,
		sessionRepository,
		signer,
		steps
}

// newCreatedSession 构造建会话成功后返回的会话事实。
func newCreatedSession() *model.AuthSession {

	return &model.AuthSession{
		ID: testRefreshSessionID,

		UserID: testRefreshUserID,

		CreatedAt: testRefreshIssuedAt,

		ExpiresAt: testRefreshExpiresAt,
	}
}

// newLoginService 用给定依赖创建服务，并注入确定性随机源。
func newLoginService(
	t *testing.T,
	steps *refreshStepLog,
	verifier CredentialVerifier,
	sessionRepository SessionLoginRepository,
	signer SessionTokenSigner,
) *SessionLoginService {

	t.Helper()

	loginService := NewSessionLoginService(
		verifier,
		sessionRepository,
		signer,
	)

	loginService.randomReader = &sequenceRandomReader{
		steps: steps,
	}

	return loginService
}

// TestSessionLoginService_Success 验证成功登录的调用顺序与返回凭据。
func TestSessionLoginService_Success(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	result, err := loginService.LoginWithSession(
		context.Background(),
		"  alice  ",
		testLoginPassword,
	)

	if err != nil {

		t.Fatalf(
			"预期登录成功，实际返回错误 %v",
			err,
		)
	}

	// 顺序即安全性：先校验凭据，再生成明文凭据、只写摘要，最后才签发访问令牌。
	steps.requireSteps(
		t,
		[]string{
			stepVerify,
			stepRandomCredential,
			stepRandomCredential,
			stepCreateSession,
			stepSignSession,
		},
	)

	if verifier.calls != 1 {
		t.Fatalf(
			"预期校验凭据 1 次，实际 %d 次",
			verifier.calls,
		)
	}

	if verifier.gotUsername != "  alice  " {
		t.Fatal(
			"服务不得改写用户名：去空格由 HTTP 层负责",
		)
	}

	if result.SessionID != testRefreshSessionID {

		t.Fatal(
			"返回的会话编号与建会话结果不一致",
		)
	}

	if result.UserID != testRefreshUserID {

		t.Fatal(
			"返回的用户与建会话结果不一致",
		)
	}

	if result.AccessToken != "test-access-token" {

		t.Fatal(
			"返回的访问令牌与签发器结果不一致",
		)
	}

	// 到期时间必须原样取自数据库：任何"现在加七天"的重算都得不到这个人为时间点。
	if !result.SessionExpiresAt.Equal(
		testRefreshExpiresAt,
	) {

		t.Fatalf(
			"预期沿用数据库返回的绝对到期时间，实际为 %s",
			result.SessionExpiresAt.UTC(),
		)
	}

	if signer.gotUserID != testRefreshUserID ||
		signer.gotSessionID != testRefreshSessionID {

		t.Fatal(
			"签发访问令牌时必须带上会话编号",
		)
	}

	assertCredentialEntropy(
		t,
		result.RefreshToken,
		refreshTokenBytes,
	)

	assertCredentialEntropy(
		t,
		result.CSRFValue,
		csrfValueBytes,
	)

	if result.RefreshToken == result.CSRFValue {

		t.Fatal(
			"刷新令牌与 CSRF 校验值必须是两次独立生成的随机凭据",
		)
	}

	assertOnlyDigestsWritten(
		t,
		sessionRepository.gotCreateParams,
		result,
	)
}

// TestSessionLoginService_MultipleLoginsCreateSeparateSessions 验证多次登录各自独立建会话。
//
// 同一账号在两台设备上登录必须得到两条会话：只有共用会话才谈得上互相撤销或顶号，
// 而本任务不做顶号，因此每次登录都要新建一条，并各自签发独立的凭据。
func TestSessionLoginService_MultipleLoginsCreateSeparateSessions(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	first, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if err != nil {
		t.Fatal(err)
	}

	second, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if err != nil {
		t.Fatal(err)
	}

	if sessionRepository.createCalls != 2 {

		t.Fatalf(
			"预期每次登录各建一条会话，实际建会话 %d 次",
			sessionRepository.createCalls,
		)
	}

	if first.RefreshToken == second.RefreshToken ||
		first.CSRFValue == second.CSRFValue {

		t.Fatal(
			"两次登录必须得到彼此独立的明文凭据",
		)
	}
}

// TestSessionLoginService_SessionParameters 验证建会话参数使用固定七天与用户归属。
func TestSessionLoginService_SessionParameters(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	if _, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	); err != nil {

		t.Fatalf(
			"预期登录成功，实际返回错误 %v",
			err,
		)
	}

	params := sessionRepository.gotCreateParams

	if params.UserID != testRefreshUserID {

		t.Fatal(
			"建会话参数里的用户与校验结果不一致",
		)
	}

	if params.TTLSeconds != 7*24*3600 {

		t.Fatalf(
			"预期会话有效期固定为七天，实际 %d 秒",
			params.TTLSeconds,
		)
	}
}

// TestSessionLoginService_CredentialErrors 验证凭据错误原样向上传递。
//
// 用户枚举与禁用状态属于既有语义，登录会话服务不得改写错误类型，也不得在失败路径上
// 写库、生成凭据或签发令牌。
func TestSessionLoginService_CredentialErrors(
	t *testing.T,
) {

	cases := []struct {
		name string

		err error
	}{
		{
			name: "用户名或密码错误",

			err: ErrInvalidCredentials,
		},
		{
			name: "用户已被禁用",

			err: ErrUserDisabled,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				verifier,
					sessionRepository,
					signer,
					steps := newLoginDependencies()

				verifier.err = test.err

				loginService := newLoginService(
					t,
					steps,
					verifier,
					sessionRepository,
					signer,
				)

				result, err := loginService.LoginWithSession(
					context.Background(),
					"alice",
					testLoginPassword,
				)

				if !errors.Is(err, test.err) {

					t.Fatalf(
						"预期 %v，实际 %v",
						test.err,
						err,
					)
				}

				if result != nil {

					t.Fatal(
						"失败时不得返回任何凭据",
					)
				}

				steps.requireSteps(
					t,
					[]string{stepVerify},
				)

				if sessionRepository.createCalls != 0 ||
					signer.calls != 0 {

					t.Fatal(
						"凭据校验失败后不得写库或签发令牌",
					)
				}
			},
		)
	}
}

// TestSessionLoginService_IncompleteUser 验证校验结果不完整时按不可用处理。
func TestSessionLoginService_IncompleteUser(
	t *testing.T,
) {

	cases := []struct {
		name string

		user *model.User
	}{
		{
			name: "校验方返回空用户",
		},
		{
			name: "用户编号为空",

			user: &model.User{},
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				verifier,
					sessionRepository,
					signer,
					steps := newLoginDependencies()

				verifier.user = test.user

				loginService := newLoginService(
					t,
					steps,
					verifier,
					sessionRepository,
					signer,
				)

				result, err := loginService.LoginWithSession(
					context.Background(),
					"alice",
					testLoginPassword,
				)

				if !errors.Is(
					err,
					ErrSessionLoginUnavailable,
				) {

					t.Fatalf(
						"预期 %v，实际 %v",
						ErrSessionLoginUnavailable,
						err,
					)
				}

				if result != nil {

					t.Fatal(
						"失败时不得返回任何凭据",
					)
				}

				if sessionRepository.createCalls != 0 {

					t.Fatal(
						"用户不完整时不得写库",
					)
				}
			},
		)
	}
}

// TestSessionLoginService_RandomFailure 验证随机源不可用时中止且不写库。
func TestSessionLoginService_RandomFailure(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	loginService.randomReader = failingRandomReader{}

	_, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if !errors.Is(
		err,
		ErrSessionLoginUnavailable,
	) {

		t.Fatalf(
			"预期 %v，实际 %v",
			ErrSessionLoginUnavailable,
			err,
		)
	}

	if sessionRepository.createCalls != 0 {

		t.Fatal(
			"随机源不可用时不得写库",
		)
	}

	if signer.calls != 0 {

		t.Fatal(
			"随机源不可用时不得签发令牌",
		)
	}
}

// TestSessionLoginService_CreateSessionFailure 验证建会话失败按不可用处理。
func TestSessionLoginService_CreateSessionFailure(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	sessionRepository.err = testSensitiveCause

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	result, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if !errors.Is(
		err,
		ErrSessionLoginUnavailable,
	) {

		t.Fatalf(
			"预期 %v，实际 %v",
			ErrSessionLoginUnavailable,
			err,
		)
	}

	if result != nil {

		t.Fatal(
			"失败时不得返回任何凭据",
		)
	}

	if signer.calls != 0 {

		t.Fatal(
			"会话没建成功就不得签发令牌",
		)
	}

	assertNoSensitiveText(
		t,
		err,
	)
}

// TestSessionLoginService_IncompleteSession 验证建会话结果不完整时按不可用处理。
//
// 会话编号、归属与绝对到期时间缺任何一项，HTTP 层都写不出正确的 Cookie。
func TestSessionLoginService_IncompleteSession(
	t *testing.T,
) {

	cases := []struct {
		name string

		session *model.AuthSession
	}{
		{
			name: "仓储返回空会话",
		},
		{
			name: "会话编号为空",

			session: &model.AuthSession{
				UserID: testRefreshUserID,

				ExpiresAt: testRefreshExpiresAt,
			},
		},
		{
			name: "会话归属与校验用户不一致",

			session: &model.AuthSession{
				ID: testRefreshSessionID,

				UserID: "55555555-5555-4555-8555-555555555555",

				ExpiresAt: testRefreshExpiresAt,
			},
		},
		{
			name: "缺少绝对到期时间",

			session: &model.AuthSession{
				ID: testRefreshSessionID,

				UserID: testRefreshUserID,
			},
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				verifier,
					sessionRepository,
					signer,
					steps := newLoginDependencies()

				sessionRepository.session = test.session

				loginService := newLoginService(
					t,
					steps,
					verifier,
					sessionRepository,
					signer,
				)

				result, err := loginService.LoginWithSession(
					context.Background(),
					"alice",
					testLoginPassword,
				)

				if !errors.Is(
					err,
					ErrSessionLoginUnavailable,
				) {

					t.Fatalf(
						"预期 %v，实际 %v",
						ErrSessionLoginUnavailable,
						err,
					)
				}

				if result != nil {

					t.Fatal(
						"失败时不得返回任何凭据",
					)
				}

				if signer.calls != 0 {

					t.Fatal(
						"会话事实不完整时不得签发令牌",
					)
				}
			},
		)
	}
}

// TestSessionLoginService_SigningFailureRevokesSession 验证签发失败后尽力撤销新会话。
//
// 请求上下文已经取消时仍然要尝试一次撤销：否则会留下一条客户端永远拿不到凭据、
// 却仍然有效的会话。撤销用独立超时，不跟随已取消的请求上下文。
func TestSessionLoginService_SigningFailureRevokesSession(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	signer.err = testSensitiveCause

	sessionRepository.revokeSession = newRevokedSession(
		testRefreshUserID,
		testRefreshSessionID,
	)

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	cancelledContext, cancel := context.WithCancel(
		context.Background(),
	)

	cancel()

	result, err := loginService.LoginWithSession(
		cancelledContext,
		"alice",
		testLoginPassword,
	)

	if !errors.Is(
		err,
		ErrSessionLoginUnavailable,
	) {

		t.Fatalf(
			"预期 %v，实际 %v",
			ErrSessionLoginUnavailable,
			err,
		)
	}

	if result != nil {

		t.Fatal(
			"签发失败时不得返回任何凭据",
		)
	}

	if sessionRepository.revokeCalls != 1 {

		t.Fatalf(
			"预期尽力撤销新会话 1 次，实际 %d 次",
			sessionRepository.revokeCalls,
		)
	}

	if sessionRepository.gotRevokeUserID != testRefreshUserID ||
		sessionRepository.gotRevokeSessionID != testRefreshSessionID {

		t.Fatal(
			"撤销的必须就是刚建立的那条会话",
		)
	}

	if sessionRepository.gotRevokeContextErr != nil {

		t.Fatal(
			"清理不得跟随已取消的请求上下文",
		)
	}

	assertNoSensitiveText(
		t,
		err,
	)
}

// TestSessionLoginService_RevokeFailureStillUnavailable 验证撤销失败也不谎称清理成功。
func TestSessionLoginService_RevokeFailureStillUnavailable(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	signer.err = errors.New("签发失败")

	sessionRepository.revokeErr = testSensitiveCause

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	result, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if !errors.Is(
		err,
		ErrSessionLoginUnavailable,
	) {

		t.Fatalf(
			"预期 %v，实际 %v",
			ErrSessionLoginUnavailable,
			err,
		)
	}

	if result != nil {

		t.Fatal(
			"失败时不得返回任何凭据",
		)
	}

	if sessionRepository.revokeCalls != 1 {

		t.Fatalf(
			"预期尝试撤销 1 次，实际 %d 次",
			sessionRepository.revokeCalls,
		)
	}

	assertNoSensitiveText(
		t,
		err,
	)

	// 对外文本与"撤销成功"那条路径必须完全一致：调用方无从判断清理是否成功，
	// 也就不会被误导成"会话已经没了"。
	if err.Error() != ErrSessionLoginUnavailable.Error() {

		t.Fatal(
			"不可用错误必须使用固定对外文本",
		)
	}
}

// TestSessionLoginService_InvalidCredentialsTextUnchanged 验证凭据错误文本不被包装改写。
func TestSessionLoginService_InvalidCredentialsTextUnchanged(
	t *testing.T,
) {

	verifier,
		sessionRepository,
		signer,
		steps := newLoginDependencies()

	verifier.err = ErrInvalidCredentials

	loginService := newLoginService(
		t,
		steps,
		verifier,
		sessionRepository,
		signer,
	)

	_, err := loginService.LoginWithSession(
		context.Background(),
		"alice",
		testLoginPassword,
	)

	if err == nil {

		t.Fatal(
			"预期返回凭据错误",
		)
	}

	if err != ErrInvalidCredentials {

		t.Fatal(
			"凭据错误必须原样传递，不得包装",
		)
	}

	if strings.Contains(
		err.Error(),
		testLoginPassword,
	) {

		t.Fatal(
			"错误文本不得包含明文密码",
		)
	}
}

// TestSessionLoginService_DefaultRandomReader 验证生产默认使用 crypto/rand。
func TestSessionLoginService_DefaultRandomReader(
	t *testing.T,
) {

	loginService := NewSessionLoginService(
		&fakeSessionLoginVerifier{},
		&fakeSessionLoginRepository{},
		&fakeSessionTokenSigner{},
	)

	if loginService.randomReader != rand.Reader {

		t.Fatal(
			"生产默认随机源必须是 crypto/rand.Reader",
		)
	}
}

// TestSessionLoginService_ResultSerialization 验证明文凭据不参与 JSON 序列化。
//
// 结果结构会在 HTTP 层被处理，处理器一旦顺手序列化整个结果，带 json 标签的字段就会
// 直接进入响应体。
func TestSessionLoginService_ResultSerialization(
	t *testing.T,
) {

	result := &SessionLoginResult{
		AccessToken: "test-access-token",

		RefreshToken: "test-refresh-token",

		CSRFValue: "test-csrf-value",

		SessionExpiresAt: testRefreshExpiresAt,

		SessionID: testRefreshSessionID,

		UserID: testRefreshUserID,
	}

	encoded, err := json.Marshal(result)

	if err != nil {

		t.Fatal(err)
	}

	body := string(encoded)

	if strings.Contains(body, "test-refresh-token") {

		t.Fatal(
			"刷新令牌不得进入 JSON",
		)
	}

	if strings.Contains(body, "test-csrf-value") {

		t.Fatal(
			"CSRF 校验值不得进入 JSON",
		)
	}

	if !strings.Contains(body, "test-access-token") {

		t.Fatal(
			"访问令牌应当进入 JSON",
		)
	}
}

// TestSessionLoginService_UnavailableErrorMessage 验证不可用错误的对外文本固定。
func TestSessionLoginService_UnavailableErrorMessage(
	t *testing.T,
) {

	err := sessionLoginUnavailable(
		testSensitiveCause,
	)

	if err.Error() != "session login unavailable" {

		t.Fatalf(
			"对外文本必须固定，实际为 %s",
			err.Error(),
		)
	}

	if !errors.Is(
		err,
		ErrSessionLoginUnavailable,
	) {

		t.Fatal(
			"不可用错误必须能通过 errors.Is 判定",
		)
	}

	if !errors.Is(
		err,
		testSensitiveCause,
	) {

		t.Fatal(
			"内部原因必须保留，供调用方判断",
		)
	}

	assertNoSensitiveText(
		t,
		err,
	)
}

// assertCredentialEntropy 断言明文凭据是 URL 安全编码的指定熵长度随机值。
func assertCredentialEntropy(
	t *testing.T,
	credential string,
	expectedBytes int,
) {

	t.Helper()

	decoded, err := base64.RawURLEncoding.DecodeString(
		credential,
	)

	if err != nil {

		t.Fatal(
			"明文凭据必须是 URL 安全且无填充的 Base64",
		)
	}

	if len(decoded) != expectedBytes {

		t.Fatalf(
			"预期明文凭据含 %d 字节熵，实际 %d 字节",
			expectedBytes,
			len(decoded),
		)
	}
}

// assertOnlyDigestsWritten 断言写库的只有摘要，而不是明文凭据。
func assertOnlyDigestsWritten(
	t *testing.T,
	params repository.CreateAuthSessionParams,
	result *SessionLoginResult,
) {

	t.Helper()

	if !bytes.Equal(
		params.RefreshTokenHash,
		testHash(result.RefreshToken),
	) {

		t.Fatal(
			"写库的刷新令牌摘要与返回的明文不匹配",
		)
	}

	if !bytes.Equal(
		params.CSRFTokenHash,
		testHash(result.CSRFValue),
	) {

		t.Fatal(
			"写库的 CSRF 摘要与返回的明文不匹配",
		)
	}

	if bytes.Equal(
		params.RefreshTokenHash,
		[]byte(result.RefreshToken),
	) {

		t.Fatal(
			"刷新令牌必须以摘要写库",
		)
	}

	if bytes.Equal(
		params.CSRFTokenHash,
		[]byte(result.CSRFValue),
	) {

		t.Fatal(
			"CSRF 校验值必须以摘要写库",
		)
	}

	if bytes.Equal(
		params.RefreshTokenHash,
		params.CSRFTokenHash,
	) {

		t.Fatal(
			"两枚凭据必须各自独立生成",
		)
	}
}

// assertNoSensitiveText 断言错误文本不含内部依赖细节。
func assertNoSensitiveText(
	t *testing.T,
	err error,
) {

	t.Helper()

	if strings.Contains(
		err.Error(),
		"postgres://",
	) {

		t.Fatal(
			"错误文本不得包含数据库连接串",
		)
	}

	if strings.Contains(
		err.Error(),
		"secret-password",
	) {

		t.Fatal(
			"错误文本不得包含凭据",
		)
	}

	if strings.Contains(
		err.Error(),
		testLoginPassword,
	) {

		t.Fatal(
			"错误文本不得包含明文密码",
		)
	}
}

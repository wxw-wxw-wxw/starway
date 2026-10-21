package service

import (
	"bytes"           // 填充确定性随机源的字节。
	"context"         // 传递请求上下文。
	"crypto/rand"     // 校验生产默认随机源。
	"crypto/sha256"   // 计算测试令牌与 CSRF 值的摘要。
	"encoding/base64" // 生成格式合法的刷新令牌文本。
	"encoding/json"   // 断言结果结构的序列化形状。
	"errors"          // 断言可区分的业务错误。
	"io"              // 在用例里替换随机源。
	"strings"         // 断言错误文本与序列化结果。
	"testing"         // 测试框架。
	"time"            // 表达并发窗口与数据库时间。

	"github.com/wxw-wxw-wxw/starway/internal/config"     // 取准入默认配置构造真实组件。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造会话与令牌模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 刷新准入接口与判决错误。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用仓储结构与错误哨兵。
)

const (
	testRefreshUserID = "11111111-1111-4111-8111-111111111111"

	testRefreshSessionID = "22222222-2222-4222-8222-222222222222"

	testRefreshTokenID = "33333333-3333-4333-8333-333333333333"
)

// testRefreshPreviousTokenID 是被轮换掉的上代令牌编号，需要取地址，因此声明为变量。
var testRefreshPreviousTokenID = "44444444-4444-4444-8444-444444444444"

var (
	testRefreshIssuedAt = time.Date(
		2026,
		time.September,
		18,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	// testRefreshExpiresAt 故意取一个人为的时间点：任何“现在加七天”的重算都不会
	// 得到这个值，服务必须原样返回数据库给出的绝对到期时间。
	testRefreshExpiresAt = time.Date(
		2026,
		time.September,
		20,
		3,
		4,
		5,
		0,
		time.UTC,
	)
)

// 假依赖被调用的步骤名，用来断言调用顺序。
const (
	stepLookup = "查询刷新令牌"

	stepRandom = "生成随机字节"

	stepSign = "签发访问令牌"

	stepRotate = "轮换刷新令牌"

	stepRevoke = "撤销会话"
)

// refreshStepLog 记录假依赖被调用的顺序。
//
// 用它证明随机生成与签发都发生在不可逆的轮换之前：一旦轮换失败，这些已经准备好的
// 凭据一律不会返回。零值可用，nil 接收者上也安全，方便不关心顺序的用例忽略它。
type refreshStepLog struct {
	steps []string
}

// record 追加一步。
func (l *refreshStepLog) record(
	step string,
) {

	if l == nil {
		return
	}

	l.steps = append(
		l.steps,
		step,
	)
}

// requireSteps 断言实际步骤序列与预期完全一致。
func (l *refreshStepLog) requireSteps(
	t *testing.T,
	expected []string,
) {

	t.Helper()

	if len(l.steps) != len(expected) {
		t.Fatalf(
			"步骤数量不符：期望 %v，实际 %v",
			expected,
			l.steps,
		)
	}

	for index := range expected {

		if l.steps[index] != expected[index] {
			t.Fatalf(
				"步骤顺序不符：期望 %v，实际 %v",
				expected,
				l.steps,
			)
		}
	}
}

// testRefreshTokenText 生成一枚格式合法的刷新令牌文本。
//
// 32 字节固定填充的无填充 Base64URL，长度与本服务签发的令牌一致。值可预测，
// 只用于测试，不能当凭据使用。
func testRefreshTokenText(
	value byte,
) string {

	return base64.RawURLEncoding.EncodeToString(
		bytes.Repeat(
			[]byte{value},
			refreshTokenBytes,
		),
	)
}

// testHash 计算测试用摘要。
func testHash(
	value string,
) []byte {

	sum := sha256.Sum256(
		[]byte(value),
	)

	return sum[:]
}

// testGeneratedRefreshToken 是注入的确定性随机源会生成的那枚令牌。
//
// 必须与 newService 注入的 fixedRandomReader 取值保持一致：仓储回写的新令牌摘要
// 要和它逐字节相同，服务才会交付结果。
func testGeneratedRefreshToken() string {
	return testRefreshTokenText(0x42)
}

// testSensitiveCause 模拟底层依赖把连接串与凭据写进了报错。
//
// 它只允许出现在错误链的内部，不得进入对外错误文本。
var testSensitiveCause = errors.New(
	"postgres://starway:secret-password@db.internal:5432/starway_test?sslmode=disable",
)

// newRevokedSession 构造撤销成功后应返回的会话事实。
func newRevokedSession(
	userID string,
	sessionID string,
) *model.AuthSession {

	revokedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	return &model.AuthSession{
		ID: sessionID,

		UserID: userID,

		CreatedAt: testRefreshIssuedAt,

		ExpiresAt: testRefreshExpiresAt,

		RevokedAt: &revokedAt,
	}
}

// fakeRefreshSessionRepository 是刷新业务的假仓储。
//
// 查询、轮换、撤销各自返回预设结果，并记录调用次数与入参；返回 nil 结果与返回错误
// 可以分别设置，用来覆盖依赖给出不完整结果的情况。
type fakeRefreshSessionRepository struct {
	steps *refreshStepLog

	getRecord *repository.AuthRefreshTokenRecord

	getErr error

	getCalls int

	gotGetTokenHash []byte

	rotateResult *repository.AuthRefreshTokenRotation

	rotateErr error

	rotateCalls int

	gotRotateParams repository.RotateAuthRefreshTokenParams

	revokeResult *model.AuthSession

	revokeErr error

	revokeCalls int

	gotRevokeUserID string

	gotRevokeSessionID string
}

// GetRefreshTokenByHash 模拟按摘要定位刷新令牌与所属会话。
func (f *fakeRefreshSessionRepository) GetRefreshTokenByHash(
	ctx context.Context,
	tokenHash []byte,
) (*repository.AuthRefreshTokenRecord, error) {

	f.getCalls++

	f.gotGetTokenHash = tokenHash

	f.steps.record(stepLookup)

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.getRecord, nil
}

// RotateRefreshToken 模拟原子轮换：被拒绝时同样返回已读到的事实。
func (f *fakeRefreshSessionRepository) RotateRefreshToken(
	ctx context.Context,
	params repository.RotateAuthRefreshTokenParams,
) (*repository.AuthRefreshTokenRotation, error) {

	f.rotateCalls++

	f.gotRotateParams = params

	f.steps.record(stepRotate)

	return f.rotateResult, f.rotateErr
}

// RevokeSession 模拟撤销单条设备会话。
func (f *fakeRefreshSessionRepository) RevokeSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.AuthSession, error) {

	f.revokeCalls++

	f.gotRevokeUserID = userID
	f.gotRevokeSessionID = sessionID

	f.steps.record(stepRevoke)

	if f.revokeErr != nil {
		return nil, f.revokeErr
	}

	return f.revokeResult, nil
}

// fakeSessionTokenSigner 是假签发器。
type fakeSessionTokenSigner struct {
	steps *refreshStepLog

	accessToken string

	err error

	calls int

	gotUserID string

	gotSessionID string
}

// GenerateForSession 模拟按会话签发访问令牌。
func (f *fakeSessionTokenSigner) GenerateForSession(
	userID string,
	sessionID string,
) (string, error) {

	f.calls++

	f.gotUserID = userID
	f.gotSessionID = sessionID

	f.steps.record(stepSign)

	if f.err != nil {
		return "", f.err
	}

	return f.accessToken, nil
}

// fixedRandomReader 提供确定性的随机字节，让测试能算出新令牌的摘要。
type fixedRandomReader struct {
	steps *refreshStepLog

	value byte
}

// Read 用固定值填满缓冲区。
func (r fixedRandomReader) Read(
	target []byte,
) (int, error) {

	r.steps.record(stepRandom)

	for index := range target {
		target[index] = r.value
	}

	return len(target), nil
}

// failingRandomReader 模拟随机源不可用。
type failingRandomReader struct{}

// Read 始终失败。
func (failingRandomReader) Read(
	target []byte,
) (int, error) {

	return 0, errors.New("测试用随机源不可用")
}

// sensitiveFailingRandomReader 模拟随机源把连接串一类的敏感内容写进了报错。
type sensitiveFailingRandomReader struct{}

// Read 返回带敏感内容的错误。
func (sensitiveFailingRandomReader) Read(
	target []byte,
) (int, error) {

	return 0, testSensitiveCause
}

// newRefreshRecord 构造一条查询结果：令牌摘要与 CSRF 摘要都与传入原文匹配。
func newRefreshRecord(
	rawToken string,
	csrfToken string,
) *repository.AuthRefreshTokenRecord {

	return &repository.AuthRefreshTokenRecord{
		Token: model.AuthRefreshToken{
			ID: testRefreshTokenID,

			SessionID: testRefreshSessionID,

			TokenHash: testHash(rawToken),

			IssuedAt: testRefreshIssuedAt,
		},

		Session: model.AuthSession{
			ID: testRefreshSessionID,

			UserID: testRefreshUserID,

			CSRFTokenHash: testHash(csrfToken),

			CreatedAt: testRefreshIssuedAt,

			ExpiresAt: testRefreshExpiresAt,
		},
	}
}

// newSuccessfulRotation 构造一次成功的轮换结果。
func newSuccessfulRotation() *repository.AuthRefreshTokenRotation {

	usedAt := testRefreshIssuedAt.Add(
		time.Minute,
	)

	return &repository.AuthRefreshTokenRotation{
		PreviousToken: model.AuthRefreshToken{
			ID: testRefreshTokenID,

			SessionID: testRefreshSessionID,

			TokenHash: testHash(
				testRefreshTokenText(0x01),
			),

			UsedAt: &usedAt,
		},

		NextToken: &model.AuthRefreshToken{
			ID: testRefreshPreviousTokenID,

			SessionID: testRefreshSessionID,

			// 落库摘要必须就是本次生成的那枚令牌的摘要。
			TokenHash: testHash(
				testGeneratedRefreshToken(),
			),
		},

		Session: model.AuthSession{
			ID: testRefreshSessionID,

			UserID: testRefreshUserID,

			CreatedAt: testRefreshIssuedAt,

			ExpiresAt: testRefreshExpiresAt,
		},

		ObservedAt: usedAt,
	}
}

// newReuseRotation 构造一次“旧令牌已被使用”的轮换结果。
//
// 两个时间都由调用方给出，以便精确覆盖宽限窗口的边界；旧令牌仍指向所属会话，
// 上层无需二次查询就能判断宽限或重放。
func newReuseRotation(
	usedAt time.Time,
	observedAt time.Time,
) *repository.AuthRefreshTokenRotation {

	return &repository.AuthRefreshTokenRotation{
		PreviousToken: model.AuthRefreshToken{
			ID: testRefreshTokenID,

			SessionID: testRefreshSessionID,

			// 被轮换掉的旧令牌都可以是任意更早一代，不只上一枚。
			RotatedFromTokenID: &testRefreshPreviousTokenID,

			UsedAt: &usedAt,
		},

		Session: model.AuthSession{
			ID: testRefreshSessionID,

			UserID: testRefreshUserID,

			CreatedAt: testRefreshIssuedAt,

			ExpiresAt: testRefreshExpiresAt,
		},

		ObservedAt: observedAt,
	}
}

// refreshDependencies 汇总一次刷新所需的假依赖，默认都落在成功路径上。
type refreshDependencies struct {
	steps *refreshStepLog

	sessionRepository *fakeRefreshSessionRepository

	tokenSigner *fakeSessionTokenSigner

	admission *fakeRefreshAdmission
}

// newRefreshDependencies 构造默认成功的假依赖。
func newRefreshDependencies(
	rawToken string,
	csrfToken string,
) *refreshDependencies {

	steps := &refreshStepLog{}

	return &refreshDependencies{
		steps: steps,

		sessionRepository: &fakeRefreshSessionRepository{
			steps: steps,

			getRecord: newRefreshRecord(
				rawToken,
				csrfToken,
			),

			rotateResult: newSuccessfulRotation(),

			// 撤销默认返回确实已撤销的那条会话：只有拿到它才会报告重放已处置。
			revokeResult: newRevokedSession(
				testRefreshUserID,
				testRefreshSessionID,
			),
		},

		tokenSigner: &fakeSessionTokenSigner{
			steps: steps,

			accessToken: "test-access-token",
		},

		admission: &fakeRefreshAdmission{
			steps: steps,
		},
	}
}

// newService 用给定窗口创建服务，并注入确定性随机源。
func (d *refreshDependencies) newService(
	t *testing.T,
	window time.Duration,
) *RefreshService {

	t.Helper()

	admission := d.admission

	if admission == nil {

		admission = &fakeRefreshAdmission{
			steps: d.steps,
		}
	}

	refreshService, err := NewRefreshService(
		d.sessionRepository,
		d.tokenSigner,
		admission,
		window,
	)

	if err != nil {
		t.Fatal(err)
	}

	refreshService.randomReader = fixedRandomReader{
		steps: d.steps,

		value: 0x42,
	}

	return refreshService
}

// requireFailureBeforeRotation 断言失败发生在不可逆轮换之前：不轮换、不撤销、
// 不返回任何凭据。
func requireFailureBeforeRotation(
	t *testing.T,
	result *RefreshResult,
	err error,
	expected error,
	sessionRepository *fakeRefreshSessionRepository,
) {

	t.Helper()

	if !errors.Is(err, expected) {
		t.Fatalf(
			"期望 %v，实际 %v",
			expected,
			err,
		)
	}

	if result != nil {
		t.Fatal("失败不得返回任何新凭据")
	}

	if sessionRepository.rotateCalls != 0 {
		t.Fatal("轮换之前失败时旧令牌不得被消费")
	}

	if sessionRepository.revokeCalls != 0 {
		t.Fatal("轮换之前失败时不得撤销会话")
	}
}

// requireFailureAfterRotation 断言失败发生在轮换复核之后：轮换被拒绝、没有撤销、
// 也不返回任何已经准备好的凭据。
func requireFailureAfterRotation(
	t *testing.T,
	result *RefreshResult,
	err error,
	expected error,
	sessionRepository *fakeRefreshSessionRepository,
) {

	t.Helper()

	if !errors.Is(err, expected) {
		t.Fatalf(
			"期望 %v，实际 %v",
			expected,
			err,
		)
	}

	if result != nil {
		t.Fatal("失败不得返回任何新凭据")
	}

	if sessionRepository.rotateCalls != 1 {
		t.Fatalf(
			"应尝试轮换一次，实际 %d 次",
			sessionRepository.rotateCalls,
		)
	}

	if sessionRepository.revokeCalls != 0 {
		t.Fatal("该失败不得撤销会话")
	}
}

// TestRefreshService_RefreshSuccess 验证正常刷新返回新凭据并只传摘要。
func TestRefreshService_RefreshSuccess(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	if err != nil {
		t.Fatal(err)
	}

	if result == nil {
		t.Fatal("成功刷新必须返回结果")
	}

	// 新令牌来自注入的确定性随机源，且必须与旧令牌不同。
	expectedRefreshToken := testGeneratedRefreshToken()

	if result.RefreshToken != expectedRefreshToken {
		t.Fatal("返回的刷新令牌与随机源不符")
	}

	if result.RefreshToken == rawToken {
		t.Fatal("刷新必须轮换出新令牌")
	}

	if result.AccessToken != "test-access-token" {
		t.Fatal("返回的访问令牌与签发器不符")
	}

	if result.UserID != testRefreshUserID ||
		result.SessionID != testRefreshSessionID {

		t.Fatal("返回结果必须带上会话归属")
	}

	if !result.SessionExpiresAt.Equal(
		testRefreshExpiresAt,
	) {
		t.Fatal("返回的到期时间必须是数据库给出的绝对值")
	}

	// 仓储只拿到摘要：查询用旧令牌摘要，轮换用新令牌摘要。
	if !bytes.Equal(
		dependencies.sessionRepository.gotGetTokenHash,
		testHash(rawToken),
	) {

		t.Fatal("查询必须使用旧令牌的摘要")
	}

	rotateParams := dependencies.sessionRepository.gotRotateParams

	if !bytes.Equal(
		rotateParams.CurrentTokenHash,
		testHash(rawToken),
	) {
		t.Fatal("轮换必须使用旧令牌的摘要")
	}

	if !bytes.Equal(
		rotateParams.NextTokenHash,
		testHash(expectedRefreshToken),
	) {
		t.Fatal("轮换必须使用新令牌的摘要")
	}

	if len(rotateParams.CurrentTokenHash) != sha256.Size ||
		len(rotateParams.NextTokenHash) != sha256.Size {

		t.Fatal("传入仓储的必须是固定长度的摘要")
	}

	if dependencies.sessionRepository.getCalls != 1 ||
		dependencies.sessionRepository.rotateCalls != 1 ||
		dependencies.sessionRepository.revokeCalls != 0 {

		t.Fatal("成功路径只应查询与轮换各一次，且不撤销")
	}

	// 签发用的是数据库查回的会话归属，不是令牌里的旧值。
	if dependencies.tokenSigner.gotUserID != testRefreshUserID ||
		dependencies.tokenSigner.gotSessionID != testRefreshSessionID {

		t.Fatal("签发器必须收到会话归属的编号")
	}

	// 随机生成与签发都在不可逆的轮换之前完成。
	dependencies.steps.requireSteps(
		t,
		[]string{
			stepLookup,
			stepAdmitRefresh,
			stepRandom,
			stepSign,
			stepRotate,
		},
	)
}

// TestRefreshService_RefreshResultHidesRefreshTokenFromJSON 验证原始刷新令牌不会
// 因为处理器序列化整个结果而进入响应体。
func TestRefreshService_RefreshResultHidesRefreshTokenFromJSON(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.Marshal(result)

	if err != nil {
		t.Fatalf(
			"结果结构必须可序列化：%v",
			err,
		)
	}

	payload := string(encoded)

	// 失败信息里只说明结论，不回显令牌原文与序列化内容。
	if strings.Contains(
		payload,
		result.RefreshToken,
	) {
		t.Fatal("序列化结果不得包含原始刷新令牌")
	}

	if strings.Contains(
		payload,
		"RefreshToken",
	) {
		t.Fatal("刷新令牌字段不得出现在 JSON 中")
	}

	if !strings.Contains(
		payload,
		result.AccessToken,
	) {
		t.Fatal("访问令牌仍应正常序列化")
	}

	// 任务 5 设置 Cookie 需要的信息要能正常序列化。
	if !strings.Contains(
		payload,
		"SessionExpiresAt",
	) ||
		!strings.Contains(
			payload,
			"SessionID",
		) {

		t.Fatal("任务 5 需要的会话信息必须可序列化")
	}
}

// TestRefreshService_RefreshRejectsInvalidInput 验证本地校验在查库之前拦下异常入参。
func TestRefreshService_RefreshRejectsInvalidInput(
	t *testing.T,
) {

	validToken := testRefreshTokenText(0x01)

	validCSRF := "csrf-value"

	// 43 字符但末位字符带非零填充位：不是规范的无填充 Base64URL。
	nonCanonicalToken := validToken[:len(validToken)-1] + "B"

	cases := []struct {
		name string

		rawRefreshToken string

		csrfToken string

		expected error
	}{
		{
			name: "空刷新令牌",

			rawRefreshToken: "",

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "刷新令牌过短",

			rawRefreshToken: validToken[:len(validToken)-1],

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "刷新令牌过长",

			rawRefreshToken: validToken + "A",

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "刷新令牌带填充",

			rawRefreshToken: validToken[:len(validToken)-1] + "=",

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "刷新令牌含非法字符",

			rawRefreshToken: validToken[:len(validToken)-1] + "!",

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "刷新令牌非规范编码",

			rawRefreshToken: nonCanonicalToken,

			csrfToken: validCSRF,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "空 CSRF 值",

			rawRefreshToken: validToken,

			csrfToken: "",

			expected: ErrRefreshCSRFMismatch,
		},
		{
			name: "CSRF 值过长",

			rawRefreshToken: validToken,

			csrfToken: strings.Repeat(
				"c",
				maxCSRFTokenBytes+1,
			),

			expected: ErrRefreshCSRFMismatch,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					validToken,
					validCSRF,
				)

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					testCase.rawRefreshToken,
					testCase.csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					testCase.expected,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						testCase.expected,
						err,
					)
				}

				if result != nil {
					t.Fatal("入参非法时不得返回凭据")
				}

				// 本地校验失败不得伪装成数据库不可用。
				if errors.Is(
					err,
					ErrRefreshUnavailable,
				) {
					t.Fatalf(
						"本地校验失败不等于依赖不可用：%v",
						err,
					)
				}

				// 异常入参一个字节都不进数据库：不查询、不轮换、不撤销。
				if dependencies.sessionRepository.getCalls != 0 ||
					dependencies.sessionRepository.rotateCalls != 0 ||
					dependencies.sessionRepository.revokeCalls != 0 {

					t.Fatal("入参非法时不得访问仓储")
				}

				if dependencies.tokenSigner.calls != 0 {
					t.Fatal("入参非法时不得签发令牌")
				}

				// 错误文本只说明结论，不回显入参。
				if testCase.rawRefreshToken != "" &&
					strings.Contains(
						err.Error(),
						testCase.rawRefreshToken,
					) {

					t.Fatalf(
						"错误文本不得包含令牌原文：%v",
						err,
					)
				}
			},
		)
	}
}

// TestRefreshService_RefreshLookupErrorsAreDistinguishable 验证未知摘要与数据库
// 故障可区分，且不完整结果不会 panic 或误撤销。
func TestRefreshService_RefreshLookupErrorsAreDistinguishable(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	cases := []struct {
		name string

		getRecord *repository.AuthRefreshTokenRecord

		getErr error

		expected error

		unavailable bool
	}{
		{
			name: "未知摘要",

			getErr: repository.ErrAuthRefreshTokenNotFound,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "查询返回空记录",

			expected: ErrRefreshUnavailable,

			unavailable: true,
		},
		{
			name: "查询依赖故障",

			getErr: errors.New("测试用连接故障"),

			expected: ErrRefreshUnavailable,

			unavailable: true,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				steps := &refreshStepLog{}

				sessionRepository := &fakeRefreshSessionRepository{
					steps: steps,

					getRecord: testCase.getRecord,

					getErr: testCase.getErr,
				}

				tokenSigner := &fakeSessionTokenSigner{
					steps: steps,

					accessToken: "test-access-token",
				}

				refreshService, err := NewRefreshService(
					sessionRepository,
					tokenSigner,
					&fakeRefreshAdmission{},
					DefaultRefreshConcurrencyWindow,
				)

				if err != nil {
					t.Fatal(err)
				}

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					testCase.expected,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						testCase.expected,
						err,
					)
				}

				if errors.Is(
					err,
					ErrRefreshUnavailable,
				) != testCase.unavailable {

					t.Fatalf(
						"不可用判定与预期不符：%v",
						err,
					)
				}

				if result != nil {
					t.Fatal("失败不得返回凭据")
				}

				if sessionRepository.rotateCalls != 0 ||
					sessionRepository.revokeCalls != 0 {

					t.Fatal("定位失败不得轮换或撤销会话")
				}

				if tokenSigner.calls != 0 {
					t.Fatal("定位失败不得签发令牌")
				}
			},
		)
	}
}

// TestRefreshService_RefreshCSRFMismatch 验证 CSRF 不匹配时不签发、不轮换、不撤销。
func TestRefreshService_RefreshCSRFMismatch(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	storedCSRF := "csrf-value"

	cases := []struct {
		name string

		csrfHash []byte
	}{
		{
			name: "摘要不符",

			csrfHash: testHash("another-value"),
		},
		{
			name: "摘要长度异常",

			csrfHash: []byte("short"),
		},
		{
			name: "会话缺少摘要",

			csrfHash: nil,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					storedCSRF,
				)

				dependencies.sessionRepository.getRecord.Session.CSRFTokenHash = testCase.csrfHash

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					storedCSRF,
					testRefreshClientAddress,
				)

				requireFailureBeforeRotation(
					t,
					result,
					err,
					ErrRefreshCSRFMismatch,
					dependencies.sessionRepository,
				)

				// 校验发生在签发之前：任何凭据都没有被准备出来。
				if dependencies.tokenSigner.calls != 0 {
					t.Fatal("CSRF 不匹配时不得签发令牌")
				}

				dependencies.steps.requireSteps(
					t,
					[]string{stepLookup, stepAdmitRefresh},
				)
			},
		)
	}
}

// TestRefreshService_RefreshPreparationFailuresPrecedeRotation 验证本地易失败的
// 准备工作都发生在不可逆轮换之前。
func TestRefreshService_RefreshPreparationFailuresPrecedeRotation(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	t.Run(
		"随机源失败",
		func(t *testing.T) {

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			refreshService.randomReader = failingRandomReader{}

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			requireFailureBeforeRotation(
				t,
				result,
				err,
				ErrRefreshUnavailable,
				dependencies.sessionRepository,
			)

			if dependencies.tokenSigner.calls != 0 {
				t.Fatal("随机生成失败时不得签发令牌")
			}

			// 只查到会话，旧令牌没有被消费。
			dependencies.steps.requireSteps(
				t,
				[]string{stepLookup, stepAdmitRefresh},
			)
		},
	)

	t.Run(
		"签发失败",
		func(t *testing.T) {

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			dependencies.tokenSigner.err = errors.New(
				"测试用签发故障",
			)

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			requireFailureBeforeRotation(
				t,
				result,
				err,
				ErrRefreshUnavailable,
				dependencies.sessionRepository,
			)

			// 随机生成与签发都在轮换之前，且轮换没有发生。
			dependencies.steps.requireSteps(
				t,
				[]string{
					stepLookup,
					stepAdmitRefresh,
					stepRandom,
					stepSign,
				},
			)
		},
	)
}

// TestRefreshService_RefreshRotationErrorMapping 验证仓储的拒绝理由映射成可区分的
// 业务错误，且都不被误当成重放。
func TestRefreshService_RefreshRotationErrorMapping(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	cases := []struct {
		name string

		rotateErr error

		expected error
	}{
		{
			name: "会话已撤销",

			rotateErr: repository.ErrAuthSessionRevoked,

			expected: ErrRefreshSessionInvalid,
		},
		{
			name: "会话已到期",

			rotateErr: repository.ErrAuthSessionExpired,

			expected: ErrRefreshSessionInvalid,
		},
		{
			name: "用户已禁用",

			rotateErr: repository.ErrAuthSessionUserDisabled,

			expected: ErrRefreshUserDisabled,
		},
		{
			name: "记录消失",

			rotateErr: repository.ErrAuthRefreshTokenNotFound,

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "新摘要冲突",

			rotateErr: repository.ErrAuthRefreshTokenAlreadyExists,

			expected: ErrRefreshUnavailable,
		},
		{
			name: "数据库故障",

			rotateErr: errors.New("测试用数据库故障"),

			expected: ErrRefreshUnavailable,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateErr = testCase.rotateErr

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					testCase.expected,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						testCase.expected,
						err,
					)
				}

				if result != nil {
					t.Fatal("轮换失败不得返回任何准备中的凭据")
				}

				if errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					t.Fatalf(
						"该失败不是重放：%v",
						err,
					)
				}

				if dependencies.sessionRepository.revokeCalls != 0 {
					t.Fatal("非重放失败不得撤销会话")
				}

				// 用户禁用与依赖不可用必须能分别映射 403 与 503。
				if testCase.name == "用户已禁用" &&
					errors.Is(
						err,
						ErrRefreshUnavailable,
					) {

					t.Fatalf(
						"用户禁用不得混同为依赖不可用：%v",
						err,
					)
				}
			},
		)
	}
}

// TestRefreshService_RefreshConcurrentReuseIsRecoverableConflict 验证窗口内重复使用
// 同一枚旧令牌是可恢复冲突，不撤销会话。
func TestRefreshService_RefreshConcurrentReuseIsRecoverableConflict(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	cases := []struct {
		name string

		elapsed time.Duration
	}{
		{
			name: "同时到达",

			elapsed: 0,
		},
		{
			name: "窗口内 4.999 秒",

			elapsed: DefaultRefreshConcurrencyWindow - time.Millisecond,
		},
		{
			name: "恰好 5 秒",

			elapsed: DefaultRefreshConcurrencyWindow,
		},
		{
			name: "窗口内最后一个纳秒",

			elapsed: DefaultRefreshConcurrencyWindow - time.Nanosecond,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(testCase.elapsed),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				requireFailureAfterRotation(
					t,
					result,
					err,
					ErrRefreshConflict,
					dependencies.sessionRepository,
				)

				if errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					t.Fatalf(
						"窗口内重复使用不是重放：%v",
						err,
					)
				}

				if errors.Is(
					err,
					ErrRefreshUnavailable,
				) {
					t.Fatalf(
						"可恢复冲突不等于依赖不可用：%v",
						err,
					)
				}

				// 判定重放与否之前，本地准备工作已经全部完成：任务 5 保留 Cookie
				// 让用户在下一次请求里正常刷新。
				dependencies.steps.requireSteps(
					t,
					[]string{
						stepLookup,
						stepAdmitRefresh,
						stepRandom,
						stepSign,
						stepRotate,
					},
				)
			},
		)
	}
}

// TestRefreshService_RefreshReplayBeyondWindowRevokesOnlyThatSession 验证超窗重放
// 只撤销所属设备会话。
func TestRefreshService_RefreshReplayBeyondWindowRevokesOnlyThatSession(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	cases := []struct {
		name string

		elapsed time.Duration
	}{
		{
			name: "超过窗口 5.001 秒",

			elapsed: DefaultRefreshConcurrencyWindow + time.Millisecond,
		},
		{
			name: "超过窗口一分钟",

			elapsed: time.Minute,
		},
		{
			name: "更早一代的旧令牌",

			elapsed: 24 * time.Hour,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(testCase.elapsed),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						ErrRefreshReplayDetected,
						err,
					)
				}

				if result != nil {
					t.Fatal("重放不得返回凭据")
				}

				if errors.Is(
					err,
					ErrRefreshConflict,
				) {
					t.Fatalf(
						"超窗重放必须区别于并发冲突：%v",
						err,
					)
				}

				sessionRepository := dependencies.sessionRepository

				// 只撤销这一条设备会话，不碰其他会话。
				if sessionRepository.revokeCalls != 1 {
					t.Fatalf(
						"应恰好撤销一次，实际 %d 次",
						sessionRepository.revokeCalls,
					)
				}

				if sessionRepository.gotRevokeUserID != testRefreshUserID ||
					sessionRepository.gotRevokeSessionID != testRefreshSessionID {

					t.Fatal("撤销的必须是本次令牌所属会话")
				}

				// 撤销发生在轮换复核之后。
				dependencies.steps.requireSteps(
					t,
					[]string{
						stepLookup,
						stepAdmitRefresh,
						stepRandom,
						stepSign,
						stepRotate,
						stepRevoke,
					},
				)
			},
		)
	}
}

// TestRefreshService_RefreshNegativeElapsedIsConflict 验证数据库时间差为负时保守
// 按冲突处理，不撤销会话。
func TestRefreshService_RefreshNegativeElapsedIsConflict(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	cases := []struct {
		name string

		elapsed time.Duration
	}{
		{
			name: "负一微秒",

			elapsed: -time.Microsecond,
		},
		{
			name: "负一小时",

			elapsed: -time.Hour,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(testCase.elapsed),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				requireFailureAfterRotation(
					t,
					result,
					err,
					ErrRefreshConflict,
					dependencies.sessionRepository,
				)

				if errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					t.Fatalf(
						"时钟异常不得错杀会话：%v",
						err,
					)
				}
			},
		)
	}
}

// TestRefreshService_RefreshIncompleteDependencyResultsAreUnavailable 验证依赖给出
// 不完整结果时安全返回不可用错误：不 panic、不放行、也不误撤销。
func TestRefreshService_RefreshIncompleteDependencyResultsAreUnavailable(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	// 超窗重放的完整结果，供各用例按需破坏其中一部分。
	newReplayRotation := func() *repository.AuthRefreshTokenRotation {

		return newReuseRotation(
			usedAt,
			usedAt.Add(time.Hour),
		)
	}

	cases := []struct {
		name string

		prepare func(*refreshDependencies)

		expectSignerCalls int
	}{
		{
			name: "查询返回空记录",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.getRecord = nil
			},
		},
		{
			name: "重复使用但轮换结果为空",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.rotateResult = nil

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed
			},

			expectSignerCalls: 1,
		},
		{
			name: "重复使用但缺少使用时间",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newReplayRotation()

				rotation.PreviousToken.UsedAt = nil

				dependencies.sessionRepository.rotateResult = rotation

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换成功但结果为空",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.rotateResult = nil
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换结果缺少新令牌",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newSuccessfulRotation()

				rotation.NextToken = nil

				dependencies.sessionRepository.rotateResult = rotation
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换结果的新令牌摘要不符",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newSuccessfulRotation()

				rotation.NextToken.TokenHash = testHash(
					"another-token",
				)

				dependencies.sessionRepository.rotateResult = rotation
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换结果缺少会话到期时间",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newSuccessfulRotation()

				rotation.Session.ExpiresAt = time.Time{}

				dependencies.sessionRepository.rotateResult = rotation
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换结果缺少会话编号",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newSuccessfulRotation()

				rotation.Session.ID = ""

				dependencies.sessionRepository.rotateResult = rotation
			},

			expectSignerCalls: 1,
		},
		{
			name: "轮换结果缺少用户编号",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newSuccessfulRotation()

				rotation.Session.UserID = ""

				dependencies.sessionRepository.rotateResult = rotation
			},

			expectSignerCalls: 1,
		},
		{
			name: "超窗重放但缺少会话编号",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newReplayRotation()

				rotation.Session.ID = ""

				dependencies.sessionRepository.rotateResult = rotation

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed
			},

			expectSignerCalls: 1,
		},
		{
			name: "超窗重放但缺少用户编号",

			prepare: func(dependencies *refreshDependencies) {

				rotation := newReplayRotation()

				rotation.Session.UserID = ""

				dependencies.sessionRepository.rotateResult = rotation

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed
			},

			expectSignerCalls: 1,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				testCase.prepare(dependencies)

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					ErrRefreshUnavailable,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						ErrRefreshUnavailable,
						err,
					)
				}

				// 结果不完整不得被当成冲突或重放。
				if errors.Is(
					err,
					ErrRefreshConflict,
				) ||
					errors.Is(
						err,
						ErrRefreshReplayDetected,
					) {

					t.Fatalf(
						"不完整结果不得判定为冲突或重放：%v",
						err,
					)
				}

				// 已经准备好的新凭据一律不返回。
				if result != nil {
					t.Fatal("不完整结果不得返回凭据")
				}

				if dependencies.tokenSigner.calls != testCase.expectSignerCalls {
					t.Fatalf(
						"签发次数不符：期望 %d",
						testCase.expectSignerCalls,
					)
				}

				// 判定依据不足时绝不撤销任何会话。
				if dependencies.sessionRepository.revokeCalls != 0 {
					t.Fatal("判定依据不足时不得撤销会话")
				}
			},
		)
	}
}

// TestRefreshService_RefreshReplayRequiresConfirmedRevocation 验证只有拿到确实已
// 撤销的那条会话，才报告重放已处置。
func TestRefreshService_RefreshReplayRequiresConfirmedRevocation(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	cases := []struct {
		name string

		revokeResult *model.AuthSession
	}{
		{
			name: "撤销返回空值",

			revokeResult: nil,
		},
		{
			name: "撤销返回未撤销的会话",

			revokeResult: &model.AuthSession{
				ID: testRefreshSessionID,

				UserID: testRefreshUserID,

				CreatedAt: testRefreshIssuedAt,

				ExpiresAt: testRefreshExpiresAt,
			},
		},
		{
			name: "撤销返回别的会话",

			revokeResult: newRevokedSession(
				testRefreshUserID,
				"55555555-5555-4555-8555-555555555555",
			),
		},
		{
			name: "撤销返回别的用户的会话",

			revokeResult: newRevokedSession(
				"66666666-6666-4666-8666-666666666666",
				testRefreshSessionID,
			),
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(time.Hour),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				dependencies.sessionRepository.revokeResult = testCase.revokeResult

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					ErrRefreshUnavailable,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						ErrRefreshUnavailable,
						err,
					)
				}

				if errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					t.Fatalf(
						"撤销未确认不得报告重放已处置：%v",
						err,
					)
				}

				if result != nil {
					t.Fatal("失败不得返回凭据")
				}

				if dependencies.sessionRepository.revokeCalls != 1 {
					t.Fatalf(
						"应尝试撤销一次，实际 %d 次",
						dependencies.sessionRepository.revokeCalls,
					)
				}
			},
		)
	}
}

// TestRefreshService_RefreshUnavailableHidesDependencyError 验证不可用错误的对外
// 文本固定，不携带底层依赖的报错内容。
func TestRefreshService_RefreshUnavailableHidesDependencyError(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	cases := []struct {
		name string

		prepare func(*refreshDependencies)

		randomReader io.Reader
	}{
		{
			name: "查询失败带的敏感内容",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.getErr = testSensitiveCause
			},
		},
		{
			name: "轮换失败带的敏感内容",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.rotateErr = testSensitiveCause
			},
		},
		{
			name: "撤销失败带的敏感内容",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(time.Hour),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				dependencies.sessionRepository.revokeErr = testSensitiveCause
			},
		},
		{
			name: "签发失败带的敏感内容",

			prepare: func(dependencies *refreshDependencies) {

				dependencies.tokenSigner.err = testSensitiveCause
			},
		},
		{
			name: "随机源失败带的敏感内容",

			prepare: func(dependencies *refreshDependencies) {},

			randomReader: sensitiveFailingRandomReader{},
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				testCase.prepare(dependencies)

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				if testCase.randomReader != nil {
					refreshService.randomReader = testCase.randomReader
				}

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					ErrRefreshUnavailable,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						ErrRefreshUnavailable,
						err,
					)
				}

				if result != nil {
					t.Fatal("失败不得返回凭据")
				}

				// 对外文本必须固定：失败信息里也不回显它。
				if err.Error() != ErrRefreshUnavailable.Error() {
					t.Fatal("对外错误文本必须固定为哨兵文本")
				}

				if strings.Contains(
					err.Error(),
					testSensitiveCause.Error(),
				) {
					t.Fatal("对外错误文本不得包含底层报错内容")
				}

				// 内部原因仍在错误链里，排查时可以用 errors.Unwrap 取回。
				if !errors.Is(
					err,
					testSensitiveCause,
				) {
					t.Fatal("内部原因应仍可从错误链取回")
				}
			},
		)
	}
}

// TestRefreshService_RefreshRevocationFailureIsNotClaimed 验证撤销写入失败时返回
// 不可用错误，不声称会话已撤销。
func TestRefreshService_RefreshRevocationFailureIsNotClaimed(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	dependencies.sessionRepository.rotateResult = newReuseRotation(
		usedAt,
		usedAt.Add(time.Hour),
	)

	dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

	dependencies.sessionRepository.revokeErr = errors.New(
		"测试用撤销写入故障",
	)

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	if !errors.Is(
		err,
		ErrRefreshUnavailable,
	) {
		t.Fatalf(
			"期望 %v，实际 %v",
			ErrRefreshUnavailable,
			err,
		)
	}

	if errors.Is(
		err,
		ErrRefreshReplayDetected,
	) {
		t.Fatalf(
			"撤销未成功不得声称已撤销：%v",
			err,
		)
	}

	if result != nil {
		t.Fatal("失败不得返回凭据")
	}

	if dependencies.sessionRepository.revokeCalls != 1 {
		t.Fatalf(
			"应尝试撤销一次，实际 %d 次",
			dependencies.sessionRepository.revokeCalls,
		)
	}
}

// TestRefreshService_RefreshKeepsDatabaseSessionExpiry 验证刷新不续期。
func TestRefreshService_RefreshKeepsDatabaseSessionExpiry(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	// 数据库给出的到期时间与“现在加七天”无关：服务只能原样返回它。
	databaseExpiry := testRefreshExpiresAt

	rotation := newSuccessfulRotation()

	rotation.Session.ExpiresAt = databaseExpiry

	dependencies.sessionRepository.rotateResult = rotation

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !result.SessionExpiresAt.Equal(
		databaseExpiry,
	) {
		t.Fatal("必须原样返回数据库的会话到期时间")
	}

	if result.SessionExpiresAt.After(
		testRefreshIssuedAt.Add(
			7 * 24 * time.Hour,
		),
	) {
		t.Fatal("刷新不得把会话延长到七天上限之外")
	}
}

// TestRefreshService_RefreshDecidesFromRotationResultNotFirstLookup 验证宽限与撤销
// 的判定只来自轮换复核结果，不凭首次只读查询。
func TestRefreshService_RefreshDecidesFromRotationResultNotFirstLookup(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	t.Run(
		"首次查询看不出会话已撤销",
		func(t *testing.T) {

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			// 只读结果里会话既没撤销也没到期，轮换复核才发现撤销。
			if dependencies.sessionRepository.getRecord.Session.RevokedAt != nil {
				t.Fatal("夹具前提：首次查询看不出撤销")
			}

			dependencies.sessionRepository.rotateErr = repository.ErrAuthSessionRevoked

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			if !errors.Is(
				err,
				ErrRefreshSessionInvalid,
			) {
				t.Fatalf(
					"期望 %v，实际 %v",
					ErrRefreshSessionInvalid,
					err,
				)
			}

			if result != nil {
				t.Fatal("失败不得返回凭据")
			}

			// 已经是撤销状态的会话不必再撤销，更不能当成重放。
			if dependencies.sessionRepository.revokeCalls != 0 {
				t.Fatal("不得对已撤销会话再次撤销")
			}

			if errors.Is(
				err,
				ErrRefreshReplayDetected,
			) {
				t.Fatalf(
					"撤销状态不得判定为重放：%v",
					err,
				)
			}
		},
	)

	t.Run(
		"首次查询看不出旧令牌已使用",
		func(t *testing.T) {

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			// 只读结果里的旧令牌看似未使用，轮换复核才发现早已用过且超窗。
			if dependencies.sessionRepository.getRecord.Token.UsedAt != nil {
				t.Fatal("夹具前提：首次查询看不出已使用")
			}

			dependencies.sessionRepository.rotateResult = newReuseRotation(
				usedAt,
				usedAt.Add(time.Hour),
			)

			dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			if !errors.Is(
				err,
				ErrRefreshReplayDetected,
			) {
				t.Fatalf(
					"期望 %v，实际 %v",
					ErrRefreshReplayDetected,
					err,
				)
			}

			if result != nil {
				t.Fatal("重放不得返回凭据")
			}

			if dependencies.sessionRepository.revokeCalls != 1 {
				t.Fatalf(
					"应撤销该设备会话一次，实际 %d 次",
					dependencies.sessionRepository.revokeCalls,
				)
			}
		},
	)
}

// TestRefreshService_NewRefreshService_RejectsNonPositiveWindow 验证窗口必须为正，
// 且生产随机源默认为 crypto/rand.Reader。
func TestRefreshService_NewRefreshService_RejectsNonPositiveWindow(
	t *testing.T,
) {

	steps := &refreshStepLog{}

	sessionRepository := &fakeRefreshSessionRepository{
		steps: steps,
	}

	tokenSigner := &fakeSessionTokenSigner{
		steps: steps,
	}

	cases := []struct {
		name string

		window time.Duration
	}{
		{
			name:   "零窗口",
			window: 0,
		},
		{
			name:   "负窗口",
			window: -time.Second,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				refreshService, err := NewRefreshService(
					sessionRepository,
					tokenSigner,
					&fakeRefreshAdmission{},
					testCase.window,
				)

				if !errors.Is(
					err,
					ErrRefreshInvalidWindow,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						ErrRefreshInvalidWindow,
						err,
					)
				}

				if refreshService != nil {
					t.Fatal("窗口非法时不得返回服务")
				}
			},
		)
	}

	refreshService, err := NewRefreshService(
		sessionRepository,
		tokenSigner,
		&fakeRefreshAdmission{},
		DefaultRefreshConcurrencyWindow,
	)

	if err != nil {
		t.Fatal(err)
	}

	if refreshService.randomReader != rand.Reader {
		t.Fatal("生产随机源必须是 crypto/rand.Reader")
	}

	if refreshService.concurrencyWindow != DefaultRefreshConcurrencyWindow {
		t.Fatal("未使用注入的并发窗口")
	}
}

// TestRefreshService_RefreshHonorsInjectedWindow 验证注入的窗口真正决定宽限判定。
func TestRefreshService_RefreshHonorsInjectedWindow(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	usedAt := testRefreshIssuedAt.Add(
		time.Hour,
	)

	window := 250 * time.Millisecond

	cases := []struct {
		name string

		elapsed time.Duration

		expected error
	}{
		{
			name: "短窗口内",

			elapsed: window - time.Millisecond,

			expected: ErrRefreshConflict,
		},
		{
			name: "恰好等于短窗口",

			elapsed: window,

			expected: ErrRefreshConflict,
		},
		{
			name: "超出短窗口",

			elapsed: window + time.Millisecond,

			expected: ErrRefreshReplayDetected,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.sessionRepository.rotateResult = newReuseRotation(
					usedAt,
					usedAt.Add(testCase.elapsed),
				)

				dependencies.sessionRepository.rotateErr = repository.ErrAuthRefreshTokenUsed

				refreshService := dependencies.newService(
					t,
					window,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(
					err,
					testCase.expected,
				) {
					t.Fatalf(
						"期望 %v，实际 %v",
						testCase.expected,
						err,
					)
				}

				if result != nil {
					t.Fatal("失败不得返回凭据")
				}

				expectedRevokes := 0

				if errors.Is(
					err,
					ErrRefreshReplayDetected,
				) {
					expectedRevokes = 1
				}

				if dependencies.sessionRepository.revokeCalls != expectedRevokes {
					t.Fatalf(
						"撤销次数不符：期望 %d，实际 %d",
						expectedRevokes,
						dependencies.sessionRepository.revokeCalls,
					)
				}
			},
		)
	}
}

// testRefreshClientAddress 是刷新准入测试使用的规范客户端地址。
const testRefreshClientAddress = "203.0.113.7"

// stepAdmitRefresh 是刷新准入被判定的步骤名。
const stepAdmitRefresh = "刷新准入"

// testRefreshAdmissionSubjectKey 是真实准入组件在测试中使用的 HMAC 密钥。
//
// 长度满足准入组件的最小要求，只用于本包测试，不是任何环境的密钥。
const testRefreshAdmissionSubjectKey = "starway-refresh-admission-test-key-0001"

// fakeRefreshAdmission 记录刷新入口的准入调用，并按需返回判决错误。
//
// steps 可以为 nil：只关心调用次数与入参的用例不需要顺序记录。
type fakeRefreshAdmission struct {
	steps *refreshStepLog

	ipCalls []string

	sessionCalls []fakeRefreshAdmissionSessionCall

	ipErr error

	sessionErr error
}

// fakeRefreshAdmissionSessionCall 记录一次"IP 桶＋会话桶"原子准入的入参。
type fakeRefreshAdmissionSessionCall struct {
	ClientAddress string

	SessionID string
}

// AllowLogin 实现准入接口；刷新业务不调用登录入口。
func (f *fakeRefreshAdmission) AllowLogin(
	ctx context.Context,
	clientAddress string,
	username string,
) error {

	return nil
}

// AllowRegister 实现准入接口；刷新业务不调用注册入口。
func (f *fakeRefreshAdmission) AllowRegister(
	ctx context.Context,
	clientAddress string,
) error {

	return nil
}

// AllowRefreshIP 记录只使用刷新 IP 桶的准入判定。
func (f *fakeRefreshAdmission) AllowRefreshIP(
	ctx context.Context,
	clientAddress string,
) error {

	f.steps.record(stepAdmitRefresh)

	f.ipCalls = append(
		f.ipCalls,
		clientAddress,
	)

	return f.ipErr
}

// AllowRefreshSession 记录 IP 桶＋会话桶的一次原子准入。
func (f *fakeRefreshAdmission) AllowRefreshSession(
	ctx context.Context,
	clientAddress string,
	sessionID string,
) error {

	f.steps.record(stepAdmitRefresh)

	f.sessionCalls = append(
		f.sessionCalls,
		fakeRefreshAdmissionSessionCall{
			ClientAddress: clientAddress,

			SessionID: sessionID,
		},
	)

	return f.sessionErr
}

// AllowAI 实现准入接口；刷新业务不调用 AI 入口。
func (f *fakeRefreshAdmission) AllowAI(
	ctx context.Context,
	userID string,
) error {

	return nil
}

var _ ratelimit.Admission = (*fakeRefreshAdmission)(nil)

// newUnavailableRefreshAdmission 构造一个真实的"没有共享 Redis"的准入组件。
//
// 只带严格本地回退：刷新 IP 总桶没有降级策略，因此 IP-only 判定必须报不可用，
// 既不默认放行，也不伪造一个本地 IP 总桶。
func newUnavailableRefreshAdmission(
	t *testing.T,
) ratelimit.Admission {

	t.Helper()

	rateLimitConfig, err := (&config.Config{}).ValidatedRateLimit()

	if err != nil {
		t.Fatal(err)
	}

	localLimiter, err := ratelimit.NewLocalLimiter(
		rateLimitConfig.LocalMaxEntries,
	)

	if err != nil {
		t.Fatal(err)
	}

	admission, err := ratelimit.NewAdmissionService(
		rateLimitConfig,
		[]byte(testRefreshAdmissionSubjectKey),
		ratelimit.NewFallbackLimiter(
			nil,
			localLimiter,
		),
	)

	if err != nil {
		t.Fatal(err)
	}

	return admission
}

// requireSingleIPAdmission 断言只消耗了一次刷新 IP 桶准入，且没有触碰会话桶。
func requireSingleIPAdmission(
	t *testing.T,
	admission *fakeRefreshAdmission,
) {

	t.Helper()

	if len(admission.ipCalls) != 1 {
		t.Fatalf(
			"刷新 IP 桶准入次数 = %d，期望 1",
			len(admission.ipCalls),
		)
	}

	if admission.ipCalls[0] != testRefreshClientAddress {
		t.Fatalf(
			"刷新 IP 桶收到的地址 = %q，期望 %q",
			admission.ipCalls[0],
			testRefreshClientAddress,
		)
	}

	if len(admission.sessionCalls) != 0 {
		t.Fatal("该分支不得消耗会话桶")
	}
}

// TestRefreshService_RateLimitAdmissionRequired 固定缺少准入组件时拒绝构造。
func TestRefreshService_RateLimitAdmissionRequired(
	t *testing.T,
) {

	sessionRepository := &fakeRefreshSessionRepository{
		steps: &refreshStepLog{},
	}

	tokenSigner := &fakeSessionTokenSigner{
		steps: &refreshStepLog{},
	}

	refreshService, err := NewRefreshService(
		sessionRepository,
		tokenSigner,
		nil,
		DefaultRefreshConcurrencyWindow,
	)

	if !errors.Is(
		err,
		ErrRefreshAdmissionRequired,
	) {
		t.Fatalf(
			"期望 %v，实际 %v",
			ErrRefreshAdmissionRequired,
			err,
		)
	}

	if refreshService != nil {
		t.Fatal("缺少准入组件时不得返回服务")
	}
}

// TestRefreshService_RateLimitFormatErrorsUseIPOnly 固定本地格式无效的两条分支只
// 执行刷新 IP 桶准入：不查询数据库、不准备凭据，然后返回原有错误。
func TestRefreshService_RateLimitFormatErrorsUseIPOnly(
	t *testing.T,
) {

	cases := []struct {
		name string

		rawToken string

		csrfToken string

		expected error
	}{
		{
			name: "刷新令牌格式无效",

			rawToken: "",

			csrfToken: "csrf-value",

			expected: ErrRefreshInvalidCredentials,
		},
		{
			name: "CSRF 取值格式无效",

			rawToken: testRefreshTokenText(0x01),

			csrfToken: "",

			expected: ErrRefreshCSRFMismatch,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				dependencies := newRefreshDependencies(
					testCase.rawToken,
					testCase.csrfToken,
				)

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					testCase.rawToken,
					testCase.csrfToken,
					testRefreshClientAddress,
				)

				requireFailureBeforeRotation(
					t,
					result,
					err,
					testCase.expected,
					dependencies.sessionRepository,
				)

				requireSingleIPAdmission(
					t,
					dependencies.admission,
				)

				// 格式判定在查询之前：准入是这一步唯一的动作。
				dependencies.steps.requireSteps(
					t,
					[]string{stepAdmitRefresh},
				)

				if dependencies.sessionRepository.getCalls != 0 {
					t.Fatal("格式无效时不得查询刷新令牌")
				}

				if dependencies.tokenSigner.calls != 0 {
					t.Fatal("格式无效时不得签发令牌")
				}
			},
		)
	}
}

// TestRefreshService_RateLimitUnknownTokenUsesIPOnly 固定未知令牌只执行刷新 IP 桶
// 准入，然后返回原有无效凭据错误。
func TestRefreshService_RateLimitUnknownTokenUsesIPOnly(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	dependencies.sessionRepository.getErr = repository.ErrAuthRefreshTokenNotFound

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	requireFailureBeforeRotation(
		t,
		result,
		err,
		ErrRefreshInvalidCredentials,
		dependencies.sessionRepository,
	)

	requireSingleIPAdmission(
		t,
		dependencies.admission,
	)

	dependencies.steps.requireSteps(
		t,
		[]string{stepLookup, stepAdmitRefresh},
	)
}

// TestRefreshService_RateLimitCSRFMismatchUsesIPOnly 固定摘要不匹配只用 IP 桶：
// 不能消耗受害者的会话桶，也不能准备任何凭据。
func TestRefreshService_RateLimitCSRFMismatchUsesIPOnly(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	// 库里存的是另一枚 CSRF 值的摘要：双提交校验必然失败。
	dependencies.sessionRepository.getRecord.Session.CSRFTokenHash = testHash(
		"another-csrf-value",
	)

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	requireFailureBeforeRotation(
		t,
		result,
		err,
		ErrRefreshCSRFMismatch,
		dependencies.sessionRepository,
	)

	requireSingleIPAdmission(
		t,
		dependencies.admission,
	)

	dependencies.steps.requireSteps(
		t,
		[]string{stepLookup, stepAdmitRefresh},
	)

	if dependencies.tokenSigner.calls != 0 {
		t.Fatal("摘要不匹配时不得签发令牌")
	}
}

// TestRefreshService_RateLimitSessionAdmissionPrecedesCredentials 固定已确认会话
// 的刷新用 IP 桶＋会话桶一次原子准入，且只在准入成功后生成、签名与轮换。
func TestRefreshService_RateLimitSessionAdmissionPrecedesCredentials(
	t *testing.T,
) {

	rawToken := testRefreshTokenText(0x01)

	csrfToken := "csrf-value"

	dependencies := newRefreshDependencies(
		rawToken,
		csrfToken,
	)

	refreshService := dependencies.newService(
		t,
		DefaultRefreshConcurrencyWindow,
	)

	result, err := refreshService.Refresh(
		context.Background(),
		rawToken,
		csrfToken,
		testRefreshClientAddress,
	)

	if err != nil {
		t.Fatal(err)
	}

	if result == nil {
		t.Fatal("准入放行后必须返回新凭据")
	}

	if len(dependencies.admission.sessionCalls) != 1 {
		t.Fatalf(
			"IP＋会话原子准入次数 = %d，期望 1",
			len(dependencies.admission.sessionCalls),
		)
	}

	sessionCall := dependencies.admission.sessionCalls[0]

	if sessionCall.ClientAddress != testRefreshClientAddress {
		t.Fatalf(
			"原子准入收到的地址 = %q，期望 %q",
			sessionCall.ClientAddress,
			testRefreshClientAddress,
		)
	}

	if sessionCall.SessionID != testRefreshSessionID {
		t.Fatalf(
			"原子准入收到的会话编号 = %q，期望 %q",
			sessionCall.SessionID,
			testRefreshSessionID,
		)
	}

	if len(dependencies.admission.ipCalls) != 0 {
		t.Fatal("成功路径不得再单独执行一次 IP 桶准入")
	}

	// 顺序证明：查询 → 原子准入 → 生成 → 签发 → 轮换。
	dependencies.steps.requireSteps(
		t,
		[]string{
			stepLookup,
			stepAdmitRefresh,
			stepRandom,
			stepSign,
			stepRotate,
		},
	)
}

// TestRefreshService_RateLimitSessionAdmissionRejectionStopsRotation 固定原子准入
// 被拒绝时生成器、签发器与轮换仓储的调用次数都是 0。
func TestRefreshService_RateLimitSessionAdmissionRejectionStopsRotation(
	t *testing.T,
) {

	cases := []struct {
		name string

		admissionErr error
	}{
		{
			name: "额度耗尽",

			admissionErr: ratelimit.NewRateLimitedError(20),
		},
		{
			name: "限流不可用",

			admissionErr: ratelimit.ErrRateLimitUnavailable,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				rawToken := testRefreshTokenText(0x01)

				csrfToken := "csrf-value"

				dependencies := newRefreshDependencies(
					rawToken,
					csrfToken,
				)

				dependencies.admission.sessionErr = testCase.admissionErr

				refreshService := dependencies.newService(
					t,
					DefaultRefreshConcurrencyWindow,
				)

				result, err := refreshService.Refresh(
					context.Background(),
					rawToken,
					csrfToken,
					testRefreshClientAddress,
				)

				if !errors.Is(err, testCase.admissionErr) {
					t.Fatalf(
						"期望 %v，实际 %v",
						testCase.admissionErr,
						err,
					)
				}

				if result != nil {
					t.Fatal("准入拒绝时不得返回任何新凭据")
				}

				if len(dependencies.admission.sessionCalls) != 1 {
					t.Fatalf(
						"IP＋会话原子准入次数 = %d，期望 1",
						len(dependencies.admission.sessionCalls),
					)
				}

				// 准入之后没有任何一步被执行：连随机字节都没有生成。
				dependencies.steps.requireSteps(
					t,
					[]string{stepLookup, stepAdmitRefresh},
				)

				if dependencies.sessionRepository.rotateCalls != 0 {
					t.Fatal("准入拒绝时不得轮换刷新令牌")
				}

				if dependencies.tokenSigner.calls != 0 {
					t.Fatal("准入拒绝时不得签发令牌")
				}
			},
		)
	}
}

// TestRefreshService_RateLimitIPOnlyUnavailableWithoutRedis 固定卡片要求的边界：
// IP-only 刷新在共享 Redis 不可用时按不可用处理，既不默认放行，也不伪造本地 IP
// 总桶；同一条件下已确认会话的刷新仍由严格本地会话额度把关。
func TestRefreshService_RateLimitIPOnlyUnavailableWithoutRedis(
	t *testing.T,
) {

	t.Run(
		"IP-only 刷新报不可用",
		func(t *testing.T) {

			// 格式无效的令牌会走到只使用 IP 桶的分支。
			rawToken := ""

			csrfToken := "csrf-value"

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			refreshService.admission = newUnavailableRefreshAdmission(t)

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			if !errors.Is(
				err,
				ratelimit.ErrRateLimitUnavailable,
			) {
				t.Fatalf(
					"期望 %v，实际 %v",
					ratelimit.ErrRateLimitUnavailable,
					err,
				)
			}

			if result != nil {
				t.Fatal("限流不可用时不得返回凭据")
			}

			if dependencies.sessionRepository.getCalls != 0 {
				t.Fatal("限流不可用时不得继续查询数据库")
			}
		},
	)

	t.Run(
		"已确认会话走严格本地会话额度",
		func(t *testing.T) {

			rawToken := testRefreshTokenText(0x01)

			csrfToken := "csrf-value"

			dependencies := newRefreshDependencies(
				rawToken,
				csrfToken,
			)

			refreshService := dependencies.newService(
				t,
				DefaultRefreshConcurrencyWindow,
			)

			refreshService.admission = newUnavailableRefreshAdmission(t)

			result, err := refreshService.Refresh(
				context.Background(),
				rawToken,
				csrfToken,
				testRefreshClientAddress,
			)

			if err != nil {
				t.Fatal(err)
			}

			if result == nil {
				t.Fatal("降级会话额度未耗尽时必须返回新凭据")
			}

			// 这里用的是真实准入组件，它不写假依赖的步骤记录：能放行本身就说
			// 明本次判定由严格本地会话额度完成，而 IP 总桶没有被本地伪造。
			dependencies.steps.requireSteps(
				t,
				[]string{
					stepLookup,
					stepRandom,
					stepSign,
					stepRotate,
				},
			)
		},
	)
}

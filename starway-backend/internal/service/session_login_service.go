package service

import (
	"context"         // 把请求上下文传给凭据校验与仓储，并为清理派生独立超时。
	"crypto/rand"     // 生成不可预测的刷新令牌与 CSRF 校验值。
	"crypto/sha256"   // 只有摘要进入数据库。
	"encoding/base64" // URL 安全、无填充的凭据编码。
	"errors"          // 定义可区分的业务错误。
	"fmt"             // 标注内部原因（不进入对外文本）。
	"io"              // 读取注入的随机源。
	"time"            // 表达会话固定有效期与清理超时。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户与会话模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用任务 2 的建会话原语与参数。
)

const (
	// sessionLoginTTLSeconds 是首次登录起七天绝对有效的秒数：轮换不续期。
	sessionLoginTTLSeconds = 7 * 24 * 3600

	// csrfValueBytes 是 CSRF 校验值的随机熵长度。
	csrfValueBytes = 32

	// sessionLoginRevokeTimeout 是签发失败后清理新会话的短超时。
	//
	// 清理不跟随请求上下文：请求已经取消时仍然值得尝试一次撤销，避免留下一条
	// 客户端永远拿不到凭据的会话；但也不能让清理无限期挂住登录响应。
	sessionLoginRevokeTimeout = 3 * time.Second
)

// ErrSessionLoginUnavailable 表示登录依赖不可用：随机源、会话写入或签发失败。
//
// 对外文本固定为下面这一句，不携带底层依赖的报错内容与任何内部标识。任何失败都
// 不得发送凭据；已经建好会话但签发失败的，只能尽力撤销，撤销失败也不得声称清理成功。
var ErrSessionLoginUnavailable = errors.New("session login unavailable")

// CredentialVerifier 定义登录前的凭据与用户状态校验能力。
//
// 直接复用既有 AuthService.Login 的实现：用户名/密码错误与用户禁用分别返回
// ErrInvalidCredentials 与 ErrUserDisabled，本层原样向上传递，不改动既有语义。
type CredentialVerifier interface {
	Login(
		ctx context.Context,
		username string,
		password string,
	) (*model.User, error)
}

// SessionLoginRepository 定义登录建立设备会话所需的数据访问能力。
type SessionLoginRepository interface {
	CreateSession(
		ctx context.Context,
		params repository.CreateAuthSessionParams,
	) (*model.AuthSession, *model.AuthRefreshToken, error)

	RevokeSession(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*model.AuthSession, error)
}

// SessionLoginResult 是一次成功登录的凭据，只在服务内部交给任务 5 的 HTTP 层。
//
// RefreshToken 与 CSRFValue 标记为不参与 JSON 序列化：两枚明文凭据只能由处理器
// 写进各自的 Cookie，绝不能因为处理器顺手序列化整个结果而进入响应体。
type SessionLoginResult struct {
	AccessToken string

	RefreshToken string `json:"-"`

	CSRFValue string `json:"-"`

	// SessionExpiresAt 是数据库返回的会话绝对到期时间，处理器用它设置两枚 Cookie
	// 的过期时间；不重新计算七天。
	SessionExpiresAt time.Time

	SessionID string

	UserID string
}

// SessionLoginService 负责登录校验之后的会话建立与凭据签发。
type SessionLoginService struct {
	verifier CredentialVerifier

	repository SessionLoginRepository

	signer SessionTokenSigner

	// randomReader 是凭据随机源。生产固定为 crypto/rand.Reader；
	// 测试在同包内替换，以覆盖随机源失败的分支。
	randomReader io.Reader
}

// NewSessionLoginService 创建登录会话业务服务。
func NewSessionLoginService(
	verifier CredentialVerifier,
	repository SessionLoginRepository,
	signer SessionTokenSigner,
) *SessionLoginService {

	return &SessionLoginService{
		verifier: verifier,

		repository: repository,

		signer: signer,

		randomReader: rand.Reader,
	}
}

// LoginWithSession 校验凭据、建立设备会话并签发新访问令牌。
//
// 顺序固定为：校验凭据与启用状态 → 生成明文刷新令牌与 CSRF 值 → 只把二者摘要写库
// （同时定下七天绝对到期）→ 签发带会话编号的访问令牌。明文凭据只存在于本次返回值，
// 不落库、不写日志。签发失败发生在建会话之后时尽力撤销这条新会话；撤销是否成功
// 都不发送任何凭据，也不对外声称已经清理。
func (s *SessionLoginService) LoginWithSession(
	ctx context.Context,
	username string,
	password string,
) (*SessionLoginResult, error) {

	user, err := s.verifier.Login(
		ctx,
		username,
		password,
	)

	if err != nil {

		// 凭据错误与用户禁用沿用既有语义，不在这里改写。
		return nil, err
	}

	if user == nil ||
		user.ID == "" {

		return nil, sessionLoginUnavailable(
			errors.New("credential verification returned no user"),
		)
	}

	refreshToken, err := s.generateCredential(
		refreshTokenBytes,
	)

	if err != nil {
		return nil, sessionLoginUnavailable(err)
	}

	csrfValue, err := s.generateCredential(
		csrfValueBytes,
	)

	if err != nil {
		return nil, sessionLoginUnavailable(err)
	}

	csrfTokenHash := sha256.Sum256(
		[]byte(csrfValue),
	)

	refreshTokenHash := sha256.Sum256(
		[]byte(refreshToken),
	)

	session, _, err := s.repository.CreateSession(
		ctx,
		repository.CreateAuthSessionParams{
			UserID: user.ID,

			CSRFTokenHash: csrfTokenHash[:],

			RefreshTokenHash: refreshTokenHash[:],

			TTLSeconds: sessionLoginTTLSeconds,
		},
	)

	if err != nil {
		return nil, sessionLoginUnavailable(err)
	}

	if !isCreatedSessionComplete(
		session,
		user.ID,
	) {

		return nil, sessionLoginUnavailable(
			errors.New("session creation returned incomplete result"),
		)
	}

	accessToken, err := s.signer.GenerateForSession(
		session.UserID,
		session.ID,
	)

	if err != nil {

		// 会话已经落库但凭据签不出来：这条会话对客户端无用，尽力撤销后再报不可用。
		return nil, s.revokeAfterSigningFailure(
			ctx,
			session,
			err,
		)
	}

	return &SessionLoginResult{
		AccessToken: accessToken,

		RefreshToken: refreshToken,

		CSRFValue: csrfValue,

		SessionExpiresAt: session.ExpiresAt,

		SessionID: session.ID,

		UserID: session.UserID,
	}, nil
}

// revokeAfterSigningFailure 尽力撤销刚建立、却拿不到可用凭据的会话。
//
// 用去掉了取消信号的短超时上下文：请求已经取消时仍然尝试一次清理，但不会无限期等待。
// 撤销失败只改变内部原因，对外一律是同一个固定文案的不可用错误，绝不声称为清理成功。
func (s *SessionLoginService) revokeAfterSigningFailure(
	ctx context.Context,
	session *model.AuthSession,
	cause error,
) error {

	cleanupContext, cancelCleanup := context.WithTimeout(
		context.WithoutCancel(ctx),
		sessionLoginRevokeTimeout,
	)

	defer cancelCleanup()

	if _, err := s.repository.RevokeSession(
		cleanupContext,
		session.UserID,
		session.ID,
	); err != nil {

		return sessionLoginUnavailable(
			fmt.Errorf(
				"revoke unusable session after signing failure: %w: %w",
				err,
				cause,
			),
		)
	}

	return sessionLoginUnavailable(cause)
}

// isCreatedSessionComplete 确认建会话返回的是可以交付的完整事实。
//
// 会话编号、归属与绝对到期时间缺任何一项，处理器都写不出正确 Cookie，因此一律按
// 不可用处理，绝不返回半成品凭据。
func isCreatedSessionComplete(
	session *model.AuthSession,
	userID string,
) bool {

	return session != nil &&
		session.ID != "" &&
		session.UserID == userID &&
		!session.ExpiresAt.IsZero()
}

// generateCredential 生成一枚指定熵长度的明文凭据。
//
// 以 URL 安全、无填充的 Base64 表示；只有摘要会进入数据库。刷新令牌必须使用任务 4
// 校验中固定的那个熵长度，否则刷新接口会拒收本服务签发的令牌。随机源不可用时返回
// 错误，不退回任何可预测的来源。
func (s *SessionLoginService) generateCredential(
	size int,
) (string, error) {

	entropy := make(
		[]byte,
		size,
	)

	if _, err := io.ReadFull(
		s.randomReader,
		entropy,
	); err != nil {

		return "",
			fmt.Errorf(
				"generate session credential: %w",
				err,
			)
	}

	return base64.RawURLEncoding.EncodeToString(
		entropy,
	), nil
}

// sessionLoginUnavailable 把依赖失败包装成不可用错误，并保留内部原因。
//
// 对外文本固定为哨兵错误的内容：底层依赖的报错不拼进文本，上层即使把错误文本写进
// 响应，也不会带出数据库细节、连接串或凭据。内部原因仍可用 errors.Unwrap 取出。
func sessionLoginUnavailable(
	err error,
) error {

	return sessionLoginUnavailableError{
		cause: err,
	}
}

// sessionLoginUnavailableError 是登录会话服务的不可用错误。
type sessionLoginUnavailableError struct {
	cause error
}

// Error 返回固定的对外文本。
func (e sessionLoginUnavailableError) Error() string {
	return ErrSessionLoginUnavailable.Error()
}

// Unwrap 暴露哨兵与内部原因，供 errors.Is 与 errors.As 使用。
func (e sessionLoginUnavailableError) Unwrap() []error {
	return []error{
		ErrSessionLoginUnavailable,
		e.cause,
	}
}

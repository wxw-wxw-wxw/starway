package service

import (
	"bytes"           // 比较轮换结果里的新令牌摘要。
	"context"         // 把请求上下文传给仓储查询。
	"crypto/rand"     // 生成不可预测的刷新令牌随机熵。
	"crypto/sha256"   // 计算刷新令牌与 CSRF 校验值的摘要。
	"crypto/subtle"   // 常量时间比较 CSRF 摘要。
	"encoding/base64" // URL 安全、无填充的令牌编码。
	"errors"          // 定义可区分的业务错误。
	"fmt"             // 标注随机源失败的内部原因（不进对外文本）。
	"io"              // 读取注入的随机源。
	"time"            // 表达并发窗口与会话绝对到期时间。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用会话模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 刷新入口的集中准入判定。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用任务 2 的轮换原语与错误。
)

// DefaultRefreshConcurrencyWindow 是判定并发重复使用同一枚旧令牌的默认窗口。
const DefaultRefreshConcurrencyWindow = 5 * time.Second

const (
	// refreshTokenBytes 是刷新令牌的随机熵长度；数据库只保存它的摘要。
	refreshTokenBytes = 32

	// maxCSRFTokenBytes 是 CSRF 校验值的长度上限，只用来挡住异常输入。
	// 会话内 CSRF 值的具体格式由任务 5 的登录流程决定，本层不做形状约束。
	maxCSRFTokenBytes = 128
)

// refreshTokenTextLength 是刷新令牌的固定文本长度：32 字节无填充 Base64URL。
var refreshTokenTextLength = base64.RawURLEncoding.EncodedLen(
	refreshTokenBytes,
)

// ErrRefreshInvalidCredentials 表示刷新令牌无法识别或不符合格式。
//
// 任务 5 映射 401：未知令牌只报无效凭据，绝不撤销任何会话，也不能伪装成数据库
// 故障。
var ErrRefreshInvalidCredentials = errors.New("invalid refresh credentials")

// ErrRefreshCSRFMismatch 表示 CSRF 校验值与会话中的摘要不符。
//
// 任务 5 映射 403：不签发、不轮换、不撤销。
var ErrRefreshCSRFMismatch = errors.New("refresh csrf mismatch")

// ErrRefreshUserDisabled 表示用户已被禁用。任务 5 映射 403。
var ErrRefreshUserDisabled = errors.New("refresh user disabled")

// ErrRefreshConflict 表示并发重复使用同一枚旧令牌，属于可恢复冲突。
//
// 任务 5 映射 409 并保留 Cookie：不签发新凭据、不撤销会话，也不自动重试。
var ErrRefreshConflict = errors.New("refresh token used concurrently")

// ErrRefreshReplayDetected 表示超窗重放已轮换的旧令牌，所属设备会话已撤销。
var ErrRefreshReplayDetected = errors.New("refresh token replay detected")

// ErrRefreshSessionInvalid 表示会话已撤销或已到期。任务 5 映射 401。
var ErrRefreshSessionInvalid = errors.New("refresh session invalid")

// ErrRefreshUnavailable 表示依赖不可用：随机源、签发器、数据库或撤销写入失败。
//
// 任务 5 映射 503。对外文本固定为下面这一句，不携带底层依赖的报错内容与任何内部
// 标识；任何内部失败都不能退化成“仅凭令牌放行”，也不能声称会话已经撤销。
var ErrRefreshUnavailable = errors.New("refresh unavailable")

// ErrRefreshInvalidWindow 表示并发窗口配置不是正数。
var ErrRefreshInvalidWindow = errors.New("refresh concurrency window must be positive")

// ErrRefreshAdmissionRequired 表示创建服务时缺少准入组件。
//
// 刷新是公开入口，没有准入就没有额度保护，因此在构造阶段拒绝，而不是让服务
// 带着一个空依赖启动。
var ErrRefreshAdmissionRequired = errors.New("refresh admission is required")

// RefreshSessionRepository 定义刷新业务需要的会话数据访问能力。
type RefreshSessionRepository interface {
	GetRefreshTokenByHash(
		ctx context.Context,
		tokenHash []byte,
	) (*repository.AuthRefreshTokenRecord, error)

	RotateRefreshToken(
		ctx context.Context,
		params repository.RotateAuthRefreshTokenParams,
	) (*repository.AuthRefreshTokenRotation, error)

	RevokeSession(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*model.AuthSession, error)
}

// SessionTokenSigner 定义按会话签发访问令牌的能力。
type SessionTokenSigner interface {
	GenerateForSession(
		userID string,
		sessionID string,
	) (string, error)
}

// RefreshResult 是一次成功刷新的结果，只在服务内部交给任务 5 的 HTTP 层。
//
// RefreshToken 标记为不参与 JSON 序列化：原始刷新令牌只能由任务 5 写进 HttpOnly
// Cookie，绝不能因为处理器顺手序列化整个结果而进入响应体。
type RefreshResult struct {
	AccessToken string

	RefreshToken string `json:"-"`

	// SessionExpiresAt 是数据库返回的会话绝对到期时间，任务 5 用它设置 Cookie
	// 过期时间；不重新计算七天，也不延长会话。
	SessionExpiresAt time.Time

	SessionID string

	UserID string
}

// RefreshService 负责刷新令牌的校验、轮换与重放判定。
type RefreshService struct {
	repository RefreshSessionRepository

	signer SessionTokenSigner

	// admission 是刷新入口的准入判定：会话未确认的分支只用 IP 桶，确认之后
	// 用 IP 桶＋会话桶一次原子判定。
	admission ratelimit.Admission

	concurrencyWindow time.Duration

	// randomReader 是刷新令牌的随机源。生产固定为 crypto/rand.Reader；
	// 测试在同包内替换，以覆盖随机源失败的分支。
	randomReader io.Reader
}

// NewRefreshService 创建刷新业务服务。
//
// admission 是必需依赖：刷新入口的额度保护由它完成。concurrencyWindow 是并发
// 重复的判定窗口，必须为正；调用方通常传入 DefaultRefreshConcurrencyWindow。
func NewRefreshService(
	repository RefreshSessionRepository,
	signer SessionTokenSigner,
	admission ratelimit.Admission,
	concurrencyWindow time.Duration,
) (*RefreshService, error) {

	if admission == nil {
		return nil, ErrRefreshAdmissionRequired
	}

	if concurrencyWindow <= 0 {
		return nil, ErrRefreshInvalidWindow
	}

	return &RefreshService{
		repository: repository,

		signer: signer,

		admission: admission,

		concurrencyWindow: concurrencyWindow,

		randomReader: rand.Reader,
	}, nil
}

// Refresh 用原始刷新令牌换取新的访问令牌与刷新令牌。
//
// csrfToken 是任务 5 从请求头取得的明文校验值，本方法负责与会话中的摘要做常量
// 时间比较。clientAddress 是处理按受信代理规则解析出的可信客户端地址，本方法按
// 固定顺序准入：会话尚未确认的三条分支（本地格式无效、未知令牌、摘要不匹配）只
// 消耗刷新 IP 桶；确认会话之后用 IP 桶＋会话桶一次原子判定。可能的本地失败（随机
// 生成、摘要、签名）都在不可逆轮换之前完成：轮换一旦失败，已准备好的凭据一律不
// 返回。
func (s *RefreshService) Refresh(
	ctx context.Context,
	rawRefreshToken string,
	csrfToken string,
	clientAddress string,
) (*RefreshResult, error) {

	if !isRefreshTokenFormatValid(rawRefreshToken) {
		return nil, s.admitIPOnly(
			ctx,
			clientAddress,
			ErrRefreshInvalidCredentials,
		)
	}

	if !isCSRFTokenFormatValid(csrfToken) {
		return nil, s.admitIPOnly(
			ctx,
			clientAddress,
			ErrRefreshCSRFMismatch,
		)
	}

	currentTokenHash := sha256.Sum256(
		[]byte(rawRefreshToken),
	)

	// 先只读定位会话：未知摘要只报无效凭据，不撤销任何会话。
	record, err := s.repository.GetRefreshTokenByHash(
		ctx,
		currentTokenHash[:],
	)

	if errors.Is(err, repository.ErrAuthRefreshTokenNotFound) {
		return nil, s.admitIPOnly(
			ctx,
			clientAddress,
			ErrRefreshInvalidCredentials,
		)
	}

	if err != nil {
		return nil, refreshUnavailable(err)
	}

	if record == nil {
		return nil, refreshUnavailable(
			errors.New("refresh lookup returned no record"),
		)
	}

	if !csrfMatches(record.Session.CSRFTokenHash, csrfToken) {
		// 已定位令牌但摘要不匹配：攻击者可能正拿被盗令牌试探，不能消耗受害者
		// 的会话额度，因此只按来源 IP 计数。
		return nil, s.admitIPOnly(
			ctx,
			clientAddress,
			ErrRefreshCSRFMismatch,
		)
	}

	// 会话已确认：IP 桶与会话桶在一次 Allow 中原子判定。只有这次判定通过，才
	// 能生成新刷新令牌、签发访问令牌并轮换。
	if err := s.admission.AllowRefreshSession(
		ctx,
		clientAddress,
		record.Session.ID,
	); err != nil {
		return nil, err
	}

	nextToken, err := s.generateRefreshToken()

	if err != nil {
		return nil, refreshUnavailable(err)
	}

	nextTokenHash := sha256.Sum256(
		[]byte(nextToken),
	)

	accessToken, err := s.signer.GenerateForSession(
		record.Session.UserID,
		record.Session.ID,
	)

	if err != nil {
		return nil, refreshUnavailable(err)
	}

	// 仓储在取得行锁之后复核撤销、到期与用户状态；宽限窗口只能由它的结果判定，
	// 不能凭上面那次只读查询就放行。
	rotation, err := s.repository.RotateRefreshToken(
		ctx,
		repository.RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentTokenHash[:],

			NextTokenHash: nextTokenHash[:],
		},
	)

	if err != nil {

		if errors.Is(err, repository.ErrAuthRefreshTokenUsed) {
			return nil, s.classifyReuse(
				ctx,
				rotation,
			)
		}

		return nil, refreshRotationError(err)
	}

	if !isRotatedResultComplete(
		rotation,
		nextTokenHash,
	) {
		return nil, refreshUnavailable(
			errors.New("rotation returned incomplete result"),
		)
	}

	// 到期时间取自数据库：刷新不续期，七天上限不变。
	return &RefreshResult{
		AccessToken: accessToken,

		RefreshToken: nextToken,

		SessionExpiresAt: rotation.Session.ExpiresAt,

		SessionID: rotation.Session.ID,

		UserID: rotation.Session.UserID,
	}, nil
}

// admitIPOnly 在"会话尚未确认"的分支只消耗刷新 IP 桶，然后返回原有业务错误。
//
// 准入本身失败时以准入错误为准：既不默认放行，也不把限流失败伪装成凭据错误，
// 处理器据此映射 429 或 503。
func (s *RefreshService) admitIPOnly(
	ctx context.Context,
	clientAddress string,
	businessErr error,
) error {

	if err := s.admission.AllowRefreshIP(
		ctx,
		clientAddress,
	); err != nil {
		return err
	}

	return businessErr
}

// classifyReuse 判定同一枚旧令牌被重复使用属于并发重复还是超窗重放。
//
// 只使用仓储给出的两个数据库时间（旧令牌使用时间与取得行锁之后的观察时间），
// 不使用本机时钟。判断依据不完整时返回不可用错误：既不放行，也不凭猜测撤销会话。
func (s *RefreshService) classifyReuse(
	ctx context.Context,
	rotation *repository.AuthRefreshTokenRotation,
) error {

	if rotation == nil ||
		rotation.PreviousToken.UsedAt == nil {

		return refreshUnavailable(
			errors.New("rotation result without token usage time"),
		)
	}

	elapsed := rotation.ObservedAt.Sub(
		*rotation.PreviousToken.UsedAt,
	)

	// 时间差为负属于时钟异常或边界数据：保守按可恢复冲突处理，避免错杀会话。
	// 落在窗口内（含恰好等于窗口）的重复使用同样是可恢复冲突。
	if elapsed < 0 ||
		elapsed <= s.concurrencyWindow {

		return ErrRefreshConflict
	}

	// 超窗重放：撤销该设备会话。会话身份不完整时不能撤销任何会话。
	if rotation.Session.ID == "" ||
		rotation.Session.UserID == "" {

		return refreshUnavailable(
			errors.New("rotation result without session identity"),
		)
	}

	revoked, err := s.repository.RevokeSession(
		ctx,
		rotation.Session.UserID,
		rotation.Session.ID,
	)

	if err != nil {

		// 撤销写入失败不能声称会话已经撤销。
		return refreshUnavailable(err)
	}

	if !isRevokedSession(
		revoked,
		rotation.Session.UserID,
		rotation.Session.ID,
	) {

		// 只有确实拿到那条已撤销的会话，才能对外报告重放已处置。
		return refreshUnavailable(
			errors.New("revocation returned no revoked session"),
		)
	}

	return ErrRefreshReplayDetected
}

// isRevokedSession 确认撤销返回的就是刚请求的那条会话，且确实处于已撤销状态。
//
// 返回空值、别的会话、或撤销时间仍为空，都不能当作撤销成功。
func isRevokedSession(
	session *model.AuthSession,
	userID string,
	sessionID string,
) bool {

	return session != nil &&
		session.RevokedAt != nil &&
		session.UserID == userID &&
		session.ID == sessionID
}

// isRotatedResultComplete 确认轮换结果是可以交付的完整事实。
//
// 新令牌必须存在，且它落库的摘要就是本次生成的那一枚；会话身份与绝对到期时间也要
// 齐全。缺任何一项都会让任务 5 写出无法使用的凭据或无意义的 Cookie 过期时间，
// 因此一律按不可用处理，绝不返回半成品。
func isRotatedResultComplete(
	rotation *repository.AuthRefreshTokenRotation,
	nextTokenHash [sha256.Size]byte,
) bool {

	if rotation == nil ||
		rotation.NextToken == nil {

		return false
	}

	return bytes.Equal(
		rotation.NextToken.TokenHash,
		nextTokenHash[:],
	) &&
		rotation.Session.ID != "" &&
		rotation.Session.UserID != "" &&
		!rotation.Session.ExpiresAt.IsZero()
}

// refreshRotationError 把仓储的轮换错误映射成业务错误。
func refreshRotationError(
	err error,
) error {

	switch {
	case errors.Is(err, repository.ErrAuthSessionRevoked),
		errors.Is(err, repository.ErrAuthSessionExpired):

		return ErrRefreshSessionInvalid

	case errors.Is(err, repository.ErrAuthSessionUserDisabled):
		return ErrRefreshUserDisabled

	case errors.Is(err, repository.ErrAuthRefreshTokenNotFound):

		// 只读查询之后记录消失：按不可识别处理，不撤销任何会话。
		return ErrRefreshInvalidCredentials

	default:

		// 新摘要冲突（事务已回滚，旧令牌未消费）与数据库故障都归为不可用，
		// 不自动重试，也不返回任何预生成的凭据。
		return refreshUnavailable(err)
	}
}

// refreshUnavailable 把依赖失败包装成不可用错误，并保留内部原因。
//
// 对外文本固定为哨兵错误的内容：底层依赖的报错不拼进文本，上层即使把错误文本写进
// 响应，也不会带出数据库细节、连接串或凭据。内部原因仍可用 errors.Unwrap 取出，
// 供本层排查与测试断言。
func refreshUnavailable(
	err error,
) error {

	return refreshUnavailableError{
		cause: err,
	}
}

// refreshUnavailableError 是刷新服务的不可用错误。
//
// Error 只返回固定文本；错误链里同时挂着哨兵与内部原因，errors.Is 仍能判定
// ErrRefreshUnavailable，errors.Unwrap 能拿到底层原因。
type refreshUnavailableError struct {
	cause error
}

// Error 返回固定的对外文本。
func (e refreshUnavailableError) Error() string {
	return ErrRefreshUnavailable.Error()
}

// Unwrap 暴露哨兵与内部原因，供 errors.Is 与 errors.As 使用。
func (e refreshUnavailableError) Unwrap() []error {
	return []error{
		ErrRefreshUnavailable,
		e.cause,
	}
}

// isRefreshTokenFormatValid 判断原始刷新令牌是否为本服务签发的固定形式。
//
// 只接受无填充 Base64URL、解码后恰好 32 字节的文本：本服务只生成这一种长度，
// 校验因此也按固定长度，未来调整熵长度时同步修改这里。先校验再算摘要，异常输入
// 不进入数据库。
func isRefreshTokenFormatValid(
	refreshToken string,
) bool {

	if len(refreshToken) != refreshTokenTextLength {
		return false
	}

	decoded, err := base64.RawURLEncoding.Strict().DecodeString(
		refreshToken,
	)

	return err == nil &&
		len(decoded) == refreshTokenBytes
}

// isCSRFTokenFormatValid 判断 CSRF 校验值是否可用于比较。
//
// 只挡住空值与异常长的输入，真正的判定交给与库中摘要的常量时间比较。
func isCSRFTokenFormatValid(
	csrfToken string,
) bool {

	return csrfToken != "" &&
		len(csrfToken) <= maxCSRFTokenBytes
}

// csrfMatches 以常量时间比较校验值的摘要与会话中保存的摘要。
func csrfMatches(
	storedHash []byte,
	csrfToken string,
) bool {

	if len(storedHash) != sha256.Size {
		// 会话里没有可用的 CSRF 材料：一律视为不匹配，不能因此放行。
		return false
	}

	computedHash := sha256.Sum256(
		[]byte(csrfToken),
	)

	return subtle.ConstantTimeCompare(
		storedHash,
		computedHash[:],
	) == 1
}

// generateRefreshToken 生成新的原始刷新令牌。
//
// 32 字节 crypto/rand 熵，以 URL 安全、无填充的 Base64 表示；只有摘要会进入数据库。
// 随机源不可用时返回错误，不退回任何可预测的来源。
func (s *RefreshService) generateRefreshToken() (string, error) {

	entropy := make(
		[]byte,
		refreshTokenBytes,
	)

	if _, err := io.ReadFull(
		s.randomReader,
		entropy,
	); err != nil {

		return "",
			fmt.Errorf(
				"generate refresh token: %w",
				err,
			)
	}

	return base64.RawURLEncoding.EncodeToString(
		entropy,
	), nil
}

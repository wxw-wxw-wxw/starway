package service

import (
	"context"      // 把请求上下文传给用户读取、会话撤销与改密事务。
	"errors"       // 定义可区分的业务错误。
	"fmt"          // 标注内部原因（不进入对外文本）。
	"unicode/utf8" // 按 Unicode 字符数校验新密码长度。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户模型与启用状态常量。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用任务 2 的撤销与改密原语。
)

const (
	// passwordChangeMinRunes 是新密码的最短长度，与注册接口保持一致。
	passwordChangeMinRunes = 15

	// passwordChangeMaxRunes 是新密码的最长长度。
	passwordChangeMaxRunes = 128
)

// 账号安全服务的业务错误。
//
// 全部是可被 errors.Is 判断、对外文本固定的错误：底层依赖的报错只作为内部原因保留，
// 不拼进错误文本，因此上层即使把错误文本写进响应也不会带出数据库细节或密码材料。
var (
	// ErrCurrentPasswordIncorrect 表示当前密码校验失败。
	//
	// 它刻意不映射成 401：前端会把 401 当作访问令牌失效并强制登出，而这里只是用户
	// 输错了旧密码，会话本身完全有效。
	ErrCurrentPasswordIncorrect = errors.New("current password incorrect")

	// ErrInvalidPasswordChange 表示新密码不合规则或与旧密码相同。
	ErrInvalidPasswordChange = errors.New("invalid password change")

	// ErrAccountPasswordConflict 表示密码已被并发修改，本次事务外的校验结果已经过期。
	//
	// 它不是凭据错误：用户输入是正确的，只是状态在并发期间变了，因此必须是独立错误。
	ErrAccountPasswordConflict = errors.New("password changed concurrently")

	// ErrAccountSessionInvalid 表示目标会话已消失或不属于当前用户。
	ErrAccountSessionInvalid = errors.New("account session invalid")

	// ErrAccountSecurityUnavailable 表示依赖不可用：用户读取、会话撤销、改密事务或
	// 密码哈希失败。这是唯一允许携带内部原因的错误，对外文本固定。
	ErrAccountSecurityUnavailable = errors.New("account security unavailable")
)

// AccountSecurityUserRepository 定义账号安全所需的用户读取能力。
type AccountSecurityUserRepository interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// AccountSecuritySessionRepository 定义退出与改密所需的数据访问能力。
//
// 三个方法都是任务 2 已有的仓储语义：撤销以“用户＋会话”双限定，全部撤销只影响本人，
// 而改密与撤销全部会话由单个事务原语一次完成。
type AccountSecuritySessionRepository interface {
	RevokeSession(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*model.AuthSession, error)

	RevokeAllSessions(
		ctx context.Context,
		userID string,
	) (int64, error)

	ChangePasswordAndRevokeAllSessions(
		ctx context.Context,
		params repository.ChangePasswordParams,
	) (int64, error)
}

// AccountSecurityService 负责当前设备退出、全部设备退出与改密码。
type AccountSecurityService struct {
	userRepository AccountSecurityUserRepository

	sessionRepository AccountSecuritySessionRepository

	passwordHasher PasswordHasher
}

// NewAccountSecurityService 创建账号安全业务服务。
func NewAccountSecurityService(
	userRepository AccountSecurityUserRepository,
	sessionRepository AccountSecuritySessionRepository,
	passwordHasher PasswordHasher,
) *AccountSecurityService {

	return &AccountSecurityService{
		userRepository: userRepository,

		sessionRepository: sessionRepository,

		passwordHasher: passwordHasher,
	}
}

// Logout 撤销当前访问令牌所指向的那一条设备会话。
//
// 仓储按“用户 ID＋会话 ID”双限定，因此别人的会话与不存在的会话都只得到“会话失效”；
// 返回行必须是本次的目标会话、归属一致且确实带撤销时间，否则一律按依赖不可用处理——
// 宁可让客户端重试，也不能声称一次并未发生的退出。重复撤销本身在仓储层是幂等的，但
// HTTP 路径上第一次成功后旧令牌已会被中间件拒绝，客户端通常不会再走到这里。
func (s *AccountSecurityService) Logout(
	ctx context.Context,
	userID string,
	sessionID string,
) error {

	session, err := s.sessionRepository.RevokeSession(
		ctx,
		userID,
		sessionID,
	)

	if errors.Is(err, repository.ErrAuthSessionNotFound) {
		return ErrAccountSessionInvalid
	}

	if err != nil {
		return accountSecurityUnavailable(
			fmt.Errorf("revoke session: %w", err),
		)
	}

	if session == nil ||
		session.ID != sessionID ||
		session.UserID != userID ||
		session.RevokedAt == nil {

		return accountSecurityUnavailable(
			errors.New("revoke session returned unexpected rows"),
		)
	}

	return nil
}

// LogoutAll 撤销该用户全部设备会话，包含当前设备。
//
// 本次新撤销数量为 0 也视为成功：并发的另一次全部退出已经把目标状态达成，重复操作
// 不该被当成失败。其他用户的会话不受影响。
func (s *AccountSecurityService) LogoutAll(
	ctx context.Context,
	userID string,
) error {

	if _, err := s.sessionRepository.RevokeAllSessions(
		ctx,
		userID,
	); err != nil {

		return accountSecurityUnavailable(
			fmt.Errorf("revoke all sessions: %w", err),
		)
	}

	return nil
}

// ChangePassword 校验旧密码，并在同一笔事务里更新密码与撤销全部设备会话。
//
// 顺序固定为：读取最新用户 → 已禁用立即返回（不验密、不生成哈希）→ 校验旧密码 →
// 防御性重查新密码规则 → 生成 Argon2id 新哈希 → 调单事务仓储。传给仓储的是“刚读到的
// 旧哈希”和“新哈希”，它在本事务内用行锁核对旧哈希，因此两个并发改密请求里后到者
// 会得到并发冲突，而不是用过期校验结果覆盖新密码。
//
// 明文密码只在本方法内出现：不落库、不写日志、不进入错误文本。成功后不签发任何凭据，
// 当前设备也必须用新密码重新登录。
func (s *AccountSecurityService) ChangePassword(
	ctx context.Context,
	userID string,
	currentPassword string,
	newPassword string,
) error {

	user, err := s.userRepository.GetByID(
		ctx,
		userID,
	)

	if errors.Is(err, repository.ErrUserNotFound) {
		return ErrAccountSessionInvalid
	}

	if err != nil {
		return accountSecurityUnavailable(
			fmt.Errorf("read user: %w", err),
		)
	}

	if user == nil ||
		user.ID != userID ||
		user.PasswordHash == "" {

		return accountSecurityUnavailable(
			errors.New("read user returned unexpected rows"),
		)
	}

	// 已经被禁用的用户不再继续：既不验证旧密码，也不生成新哈希。
	if user.Status != model.UserStatusActive {
		return ErrUserDisabled
	}

	passwordMatched, err := s.passwordHasher.Verify(
		currentPassword,
		user.PasswordHash,
	)

	if err != nil {
		return accountSecurityUnavailable(
			fmt.Errorf("verify current password: %w", err),
		)
	}

	if !passwordMatched {
		return ErrCurrentPasswordIncorrect
	}

	if !isPasswordChangeCandidate(
		currentPassword,
		newPassword,
	) {
		return ErrInvalidPasswordChange
	}

	newPasswordHash, err := s.passwordHasher.Hash(
		newPassword,
	)

	if err != nil {
		return accountSecurityUnavailable(
			fmt.Errorf("hash new password: %w", err),
		)
	}

	_, err = s.sessionRepository.ChangePasswordAndRevokeAllSessions(
		ctx,
		repository.ChangePasswordParams{
			UserID:               userID,
			ExpectedPasswordHash: user.PasswordHash,
			NewPasswordHash:      newPasswordHash,
		},
	)

	if errors.Is(err, repository.ErrAuthSessionPasswordConflict) {
		return ErrAccountPasswordConflict
	}

	// 事务内重新读到的用户已不是启用状态：整个事务已回滚。
	if errors.Is(err, repository.ErrAuthSessionUserDisabled) {
		return ErrUserDisabled
	}

	// 用户在本方法读取之后被删除：会话同样不再成立。
	if errors.Is(err, repository.ErrUserNotFound) {
		return ErrAccountSessionInvalid
	}

	if err != nil {
		return accountSecurityUnavailable(
			fmt.Errorf("change password: %w", err),
		)
	}

	return nil
}

// isPasswordChangeCandidate 防御性重查新密码规则。
//
// HTTP 层已经检查过同样的规则，这里再查一遍是因为业务层不假设调用方一定来自处理器。
// 规则只看长度与是否与旧密码相同，不做 TrimSpace：空格是密码内容的一部分。
// 该检查不含旧密码是否非空——那属于请求格式，由 HTTP 层拦下；走到本方法时旧密码
// 已经过 Verify，空值只会得到“当前密码不正确”。
func isPasswordChangeCandidate(
	currentPassword string,
	newPassword string,
) bool {

	newPasswordLength := utf8.RuneCountInString(
		newPassword,
	)

	if newPasswordLength < passwordChangeMinRunes ||
		newPasswordLength > passwordChangeMaxRunes {

		return false
	}

	return newPassword != currentPassword
}

// accountSecurityUnavailable 把依赖失败包装成不可用错误，并保留内部原因。
//
// 对外文本固定为哨兵错误的内容：底层依赖的报错不拼进文本，上层即使把错误文本写进
// 响应，也不会带出数据库细节、连接串或密码材料。内部原因仍可用 errors.Unwrap 取出。
func accountSecurityUnavailable(
	err error,
) error {

	return accountSecurityUnavailableError{
		cause: err,
	}
}

// accountSecurityUnavailableError 是账号安全服务的不可用错误。
type accountSecurityUnavailableError struct {
	cause error
}

// Error 返回固定的对外文本。
func (e accountSecurityUnavailableError) Error() string {
	return ErrAccountSecurityUnavailable.Error()
}

// Unwrap 暴露哨兵与内部原因，供 errors.Is 与 errors.As 使用。
func (e accountSecurityUnavailableError) Unwrap() []error {
	return []error{
		ErrAccountSecurityUnavailable,
		e.cause,
	}
}

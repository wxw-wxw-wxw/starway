package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// 认证会话仓储的哨兵错误。
//
// 数据库故障、连接失败、上下文取消一律原样返回，不映射成“未找到”：
// 调用方必须能区分“令牌确实不存在”与“数据库此刻不可用”，否则一次连接抖动
// 会被上层当作随机令牌处理，进而错误地撤销或放行会话。
var (
	ErrAuthSessionNotFound = errors.New("auth session not found")

	ErrAuthSessionInvalidHash = errors.New("auth session hash must be 32 bytes")

	ErrAuthSessionInvalidTTL = errors.New("auth session ttl must be positive")

	ErrAuthRefreshTokenNotFound = errors.New("auth refresh token not found")

	ErrAuthRefreshTokenUsed = errors.New("auth refresh token already used")

	ErrAuthRefreshTokenAlreadyExists = errors.New("auth refresh token hash already exists")

	ErrAuthSessionRevoked = errors.New("auth session revoked")

	ErrAuthSessionExpired = errors.New("auth session expired")

	ErrAuthSessionUserDisabled = errors.New("auth session user is not active")

	// ErrAuthSessionPasswordConflict 表示事务内读到的密码哈希与业务层传入的预期旧哈希
	// 不一致：密码已被并发修改。它不是“旧密码错误”——用户输入本身是正确的，只是状态
	// 在并发期间变了，因此必须是独立错误，上层不得把它伪装成凭据错误。
	ErrAuthSessionPasswordConflict = errors.New("auth session password changed concurrently")
)

// authSessionHashBytes 是 CSRF 校验值与刷新令牌摘要的固定长度。
const authSessionHashBytes = 32

// AuthSessionRepository 负责 auth_sessions 与 auth_refresh_tokens 的数据访问。
//
// 仓储只返回事实与原子轮换结果：五秒并发宽限、超窗重放撤销会话、访问令牌
// 签发都属于上层业务，不在本层实现。改密码与“撤销全部会话”必须落在同一笔事务里，
// 由 ChangePasswordAndRevokeAllSessions（任务 6）提供；单独调用 RevokeAllSessions
// 不具备那个原子性。
type AuthSessionRepository struct {
	db *pgxpool.Pool
}

// NewAuthSessionRepository 创建设备会话数据访问对象。
func NewAuthSessionRepository(
	db *pgxpool.Pool,
) *AuthSessionRepository {

	return &AuthSessionRepository{
		db: db,
	}
}

// CreateAuthSessionParams 描述一次登录建立会话所需的输入。
//
// 只传摘要：明文 CSRF 校验值与刷新令牌由上层生成、只发给客户端，不进入本层。
type CreateAuthSessionParams struct {
	UserID string

	CSRFTokenHash []byte

	RefreshTokenHash []byte

	// TTLSeconds 是距离创建的绝对有效秒数，必须为正。
	TTLSeconds int
}

// AuthSessionPrincipal 是认证查询返回的会话与用户最新状态。
//
// 角色与状态来自本次查询的 users 行，不使用缓存，也不使用登录时的旧值。
// ObservedAt 是同一条 SQL 读出的数据库时间：上层用它判断会话是否到期，避免
// 多个实例的本机时钟偏差影响绝对到期判断。
type AuthSessionPrincipal struct {
	Session model.AuthSession

	Role string

	Status string

	ObservedAt time.Time
}

// AuthRefreshTokenRecord 是一枚刷新令牌及其所属会话的事实。
//
// 当前令牌与历史令牌都可能被查出来，调用方据 UsedAt 与 Session 判断用途。
type AuthRefreshTokenRecord struct {
	Token model.AuthRefreshToken

	Session model.AuthSession
}

// RotateAuthRefreshTokenParams 描述一次轮换的输入摘要。
type RotateAuthRefreshTokenParams struct {
	CurrentTokenHash []byte

	NextTokenHash []byte
}

// AuthRefreshTokenRotation 是一次原子轮换的结果。
//
// ObservedAt 是取得会话行锁之后读到的数据库时间，PreviousToken.UsedAt 与
// NextToken.IssuedAt 都取自这同一个时间点，供上层判断并发宽限窗口。
//
// 被拒绝时（旧令牌已使用、会话撤销、到期、用户禁用）返回的 NextToken 为空，
// 但 PreviousToken、Session 与 ObservedAt 仍然有值，让上层无需二次查询即可
// 判断“是否落在宽限窗口内”。完全没读到事实的情况（哈希未知、参数非法）返回空结果；
// 新令牌摘要与已有记录冲突时整笔事务回滚，同样返回空结果——事务里刚写下的
// used_at 并不存在，返回尚未提交的快照会误导上层。
type AuthRefreshTokenRotation struct {
	PreviousToken model.AuthRefreshToken

	NextToken *model.AuthRefreshToken

	Session model.AuthSession

	ObservedAt time.Time
}

// CreateSession 在一个事务里写入一条会话与它的首枚刷新令牌。
//
// 会话的创建时间、绝对到期时间与首枚令牌的签发时间都取自同一事务内的 now()，
// 因此三者是同一个数据库时间点，到期时间恰好等于传入时长。第二步失败会连同
// 会话一起回滚，不会留下半条会话。同一用户可以同时持有多条会话。
func (r *AuthSessionRepository) CreateSession(
	ctx context.Context,
	params CreateAuthSessionParams,
) (*model.AuthSession, *model.AuthRefreshToken, error) {

	if len(params.CSRFTokenHash) != authSessionHashBytes ||
		len(params.RefreshTokenHash) != authSessionHashBytes {

		return nil, nil, ErrAuthSessionInvalidHash
	}

	if params.TTLSeconds <= 0 {
		return nil, nil, ErrAuthSessionInvalidTTL
	}

	tx, err := r.db.Begin(ctx)

	if err != nil {
		return nil, nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const insertSession = `
		INSERT INTO auth_sessions (
			user_id,
			csrf_token_hash,
			created_at,
			expires_at
		)
		VALUES ($1, $2, now(), now() + make_interval(secs => $3))
		RETURNING
			id::text,
			user_id::text,
			csrf_token_hash,
			created_at,
			expires_at,
			revoked_at
	`

	var session model.AuthSession

	err = tx.QueryRow(
		ctx,
		insertSession,
		params.UserID,
		params.CSRFTokenHash,
		float64(params.TTLSeconds),
	).Scan(
		&session.ID,
		&session.UserID,
		&session.CSRFTokenHash,
		&session.CreatedAt,
		&session.ExpiresAt,
		&session.RevokedAt,
	)

	if err != nil {
		// 用户不存在与用户编号格式非法都确定性地对应“没有这个用户”。
		if isAuthSessionUserMissing(err) ||
			isAuthSessionMalformedIdentifier(err) {

			return nil, nil, ErrUserNotFound
		}

		return nil, nil, err
	}

	const insertToken = `
		INSERT INTO auth_refresh_tokens (
			session_id,
			token_hash,
			issued_at
		)
		VALUES ($1, $2, now())
		RETURNING
			id::text,
			session_id::text,
			token_hash,
			rotated_from_token_id::text,
			issued_at,
			used_at
	`

	var token model.AuthRefreshToken

	err = tx.QueryRow(
		ctx,
		insertToken,
		session.ID,
		params.RefreshTokenHash,
	).Scan(
		&token.ID,
		&token.SessionID,
		&token.TokenHash,
		&token.RotatedFromTokenID,
		&token.IssuedAt,
		&token.UsedAt,
	)

	if err != nil {
		if isAuthRefreshTokenHashConflict(err) {
			return nil, nil, ErrAuthRefreshTokenAlreadyExists
		}

		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}

	return &session, &token, nil
}

// GetSessionForAuth 按“用户 ID＋会话 ID”查询会话，并读取用户的最新角色与状态。
//
// 只按用户与会话同时限定，因此别人的会话与不存在的会话都返回
// ErrAuthSessionNotFound，不泄露他人会话是否存在。返回的是事实：会话是否被
// 撤销、是否已过期、用户是否被禁用，由上层判定。
func (r *AuthSessionRepository) GetSessionForAuth(
	ctx context.Context,
	userID string,
	sessionID string,
) (*AuthSessionPrincipal, error) {

	const query = `
		SELECT
			s.id::text,
			s.user_id::text,
			s.csrf_token_hash,
			s.created_at,
			s.expires_at,
			s.revoked_at,
			u.role,
			u.status,
			clock_timestamp()
		FROM auth_sessions AS s
		JOIN users AS u ON u.id = s.user_id
		WHERE s.user_id = $1
		  AND s.id = $2
	`

	var principal AuthSessionPrincipal

	err := r.db.QueryRow(
		ctx,
		query,
		userID,
		sessionID,
	).Scan(
		&principal.Session.ID,
		&principal.Session.UserID,
		&principal.Session.CSRFTokenHash,
		&principal.Session.CreatedAt,
		&principal.Session.ExpiresAt,
		&principal.Session.RevokedAt,
		&principal.Role,
		&principal.Status,
		&principal.ObservedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) ||
		isAuthSessionMalformedIdentifier(err) {

		return nil, ErrAuthSessionNotFound
	}

	if err != nil {
		return nil, err
	}

	return &principal, nil
}

// GetRefreshTokenByHash 按摘要查询一枚轮换记录及其所属会话。
//
// 当前令牌与任意历史令牌都能定位到所属会话，因此更早的旧令牌不会被误当成
// 随机未知令牌。只按摘要查询，摘要本身不写日志、不出现在错误信息里。
func (r *AuthSessionRepository) GetRefreshTokenByHash(
	ctx context.Context,
	tokenHash []byte,
) (*AuthRefreshTokenRecord, error) {

	const query = `
		SELECT
			t.id::text,
			t.session_id::text,
			t.token_hash,
			t.rotated_from_token_id::text,
			t.issued_at,
			t.used_at,
			s.id::text,
			s.user_id::text,
			s.csrf_token_hash,
			s.created_at,
			s.expires_at,
			s.revoked_at
		FROM auth_refresh_tokens AS t
		JOIN auth_sessions AS s ON s.id = t.session_id
		WHERE t.token_hash = $1
	`

	var record AuthRefreshTokenRecord

	err := r.db.QueryRow(
		ctx,
		query,
		tokenHash,
	).Scan(
		&record.Token.ID,
		&record.Token.SessionID,
		&record.Token.TokenHash,
		&record.Token.RotatedFromTokenID,
		&record.Token.IssuedAt,
		&record.Token.UsedAt,
		&record.Session.ID,
		&record.Session.UserID,
		&record.Session.CSRFTokenHash,
		&record.Session.CreatedAt,
		&record.Session.ExpiresAt,
		&record.Session.RevokedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAuthRefreshTokenNotFound
	}

	if err != nil {
		return nil, err
	}

	return &record, nil
}

// RotateRefreshToken 原子地消费旧令牌并登记下一枚令牌。
//
// 加锁顺序固定为“先会话行、后令牌行”：
//
//  1. 先按摘要定位旧令牌所属会话；
//  2. 取得会话行锁，并在同一语句里读一个握锁之后的数据库时间；
//  3. 再复核并锁定该会话内的令牌行；
//  4. 依次判定会话未撤销、未到期、用户仍启用、旧令牌未使用；
//  5. 用同一个时间点标记旧令牌 used_at 并插入新令牌，会话绝对到期时间不变。
//
// 并发使用同一枚旧令牌时，后到者阻塞在会话行锁上，醒来后看到 used_at 已写入，
// 得到 ErrAuthRefreshTokenUsed；库里始终最多一枚未使用令牌。
func (r *AuthSessionRepository) RotateRefreshToken(
	ctx context.Context,
	params RotateAuthRefreshTokenParams,
) (*AuthRefreshTokenRotation, error) {

	if len(params.CurrentTokenHash) != authSessionHashBytes ||
		len(params.NextTokenHash) != authSessionHashBytes {

		return nil, ErrAuthSessionInvalidHash
	}

	tx, err := r.db.Begin(ctx)

	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const findSession = `
		SELECT session_id::text
		FROM auth_refresh_tokens
		WHERE token_hash = $1
	`

	var sessionID string

	err = tx.QueryRow(
		ctx,
		findSession,
		params.CurrentTokenHash,
	).Scan(
		&sessionID,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAuthRefreshTokenNotFound
	}

	if err != nil {
		return nil, err
	}

	// FOR UPDATE OF s 只锁会话行：同一会话的轮换被串行化，而 users 行不被
	// 锁住，用户级事务不会被轮换挡住。clock_timestamp() 在这里取的是取得行锁
	// 之后的真实时间；now() 固定为事务开始时间，等待过锁之后可能已经过旧。
	const lockSession = `
		SELECT
			s.id::text,
			s.user_id::text,
			s.csrf_token_hash,
			s.created_at,
			s.expires_at,
			s.revoked_at,
			u.status,
			clock_timestamp()
		FROM auth_sessions AS s
		JOIN users AS u ON u.id = s.user_id
		WHERE s.id = $1
		FOR UPDATE OF s
	`

	rotation := AuthRefreshTokenRotation{}
	var userStatus string

	err = tx.QueryRow(
		ctx,
		lockSession,
		sessionID,
	).Scan(
		&rotation.Session.ID,
		&rotation.Session.UserID,
		&rotation.Session.CSRFTokenHash,
		&rotation.Session.CreatedAt,
		&rotation.Session.ExpiresAt,
		&rotation.Session.RevokedAt,
		&userStatus,
		&rotation.ObservedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAuthRefreshTokenNotFound
	}

	if err != nil {
		return nil, err
	}

	const lockToken = `
		SELECT
			id::text,
			session_id::text,
			token_hash,
			rotated_from_token_id::text,
			issued_at,
			used_at
		FROM auth_refresh_tokens
		WHERE token_hash = $1
		  AND session_id = $2
		FOR UPDATE
	`

	err = tx.QueryRow(
		ctx,
		lockToken,
		params.CurrentTokenHash,
		sessionID,
	).Scan(
		&rotation.PreviousToken.ID,
		&rotation.PreviousToken.SessionID,
		&rotation.PreviousToken.TokenHash,
		&rotation.PreviousToken.RotatedFromTokenID,
		&rotation.PreviousToken.IssuedAt,
		&rotation.PreviousToken.UsedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAuthRefreshTokenNotFound
	}

	if err != nil {
		return nil, err
	}

	if rotation.Session.RevokedAt != nil {
		return &rotation, ErrAuthSessionRevoked
	}

	if !rotation.Session.ExpiresAt.After(rotation.ObservedAt) {
		return &rotation, ErrAuthSessionExpired
	}

	if userStatus != model.UserStatusActive {
		return &rotation, ErrAuthSessionUserDisabled
	}

	if rotation.PreviousToken.UsedAt != nil {
		return &rotation, ErrAuthRefreshTokenUsed
	}

	const useToken = `
		UPDATE auth_refresh_tokens
		SET used_at = $2
		WHERE id = $1
		  AND used_at IS NULL
		RETURNING
			id::text,
			session_id::text,
			token_hash,
			rotated_from_token_id::text,
			issued_at,
			used_at
	`

	var previous model.AuthRefreshToken

	err = tx.QueryRow(
		ctx,
		useToken,
		rotation.PreviousToken.ID,
		rotation.ObservedAt,
	).Scan(
		&previous.ID,
		&previous.SessionID,
		&previous.TokenHash,
		&previous.RotatedFromTokenID,
		&previous.IssuedAt,
		&previous.UsedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return &rotation, ErrAuthRefreshTokenUsed
	}

	if err != nil {
		return nil, err
	}

	rotation.PreviousToken = previous

	const insertToken = `
		INSERT INTO auth_refresh_tokens (
			session_id,
			token_hash,
			rotated_from_token_id,
			issued_at
		)
		VALUES ($1, $2, $3, $4)
		RETURNING
			id::text,
			session_id::text,
			token_hash,
			rotated_from_token_id::text,
			issued_at,
			used_at
	`

	var next model.AuthRefreshToken

	err = tx.QueryRow(
		ctx,
		insertToken,
		rotation.Session.ID,
		params.NextTokenHash,
		previous.ID,
		rotation.ObservedAt,
	).Scan(
		&next.ID,
		&next.SessionID,
		&next.TokenHash,
		&next.RotatedFromTokenID,
		&next.IssuedAt,
		&next.UsedAt,
	)

	if err != nil {
		// 摘要冲突会让整笔事务回滚：此时 used_at 与将来的新令牌都不存在，
		// 因此不能返回尚未提交的轮换快照。
		if isAuthRefreshTokenHashConflict(err) {
			return nil, ErrAuthRefreshTokenAlreadyExists
		}

		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	rotation.NextToken = &next

	return &rotation, nil
}

// RevokeSession 撤销当前用户的指定会话。
//
// 以“用户 ID＋会话 ID”双限定所有权：别人的会话与不存在的会话都返回
// ErrAuthSessionNotFound。撤销时间取数据库时间；重复撤销不报错、返回库里
// 已经撤销的那一行，且不改变原撤销时间，因此不会把会话重新激活。
//
// 注意这里是仓储语义：上层退出接口若经过认证中间件，第二次请求可能在进入本
// 方法之前就因旧令牌失效被拒，那属于接口行为，不代表本方法的幂等性有问题。
func (r *AuthSessionRepository) RevokeSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.AuthSession, error) {

	const revoke = `
		UPDATE auth_sessions
		SET revoked_at = now()
		WHERE id = $2
		  AND user_id = $1
		  AND revoked_at IS NULL
		RETURNING
			id::text,
			user_id::text,
			csrf_token_hash,
			created_at,
			expires_at,
			revoked_at
	`

	var session model.AuthSession

	err := r.db.QueryRow(
		ctx,
		revoke,
		userID,
		sessionID,
	).Scan(
		&session.ID,
		&session.UserID,
		&session.CSRFTokenHash,
		&session.CreatedAt,
		&session.ExpiresAt,
		&session.RevokedAt,
	)

	if err == nil {
		return &session, nil
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		if isAuthSessionMalformedIdentifier(err) {
			return nil, ErrAuthSessionNotFound
		}

		return nil, err
	}

	// 没有更新到行：要么会话已经撤销，要么不存在或不属于本人。这里仍然按
	// 用户与会话双限定读取，别人的会话不会被读出来。
	const readSession = `
		SELECT
			id::text,
			user_id::text,
			csrf_token_hash,
			created_at,
			expires_at,
			revoked_at
		FROM auth_sessions
		WHERE id = $2
		  AND user_id = $1
	`

	err = r.db.QueryRow(
		ctx,
		readSession,
		userID,
		sessionID,
	).Scan(
		&session.ID,
		&session.UserID,
		&session.CSRFTokenHash,
		&session.CreatedAt,
		&session.ExpiresAt,
		&session.RevokedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) ||
		isAuthSessionMalformedIdentifier(err) {

		return nil, ErrAuthSessionNotFound
	}

	if err != nil {
		return nil, err
	}

	return &session, nil
}

// RevokeAllSessions 撤销一位用户的全部未撤销会话，返回本次新撤销的条数。
//
// 已经撤销的会话不被改写，原撤销时间保持不变；其他用户的会话不受影响。
// 重复调用返回 0 且不报错——幂等要求的是重复操作不再改变目标状态，不要求
// 每次返回同样的条数。
//
// 改密码与撤销全部会话必须在同一笔事务里完成（任务 6），本方法单独调用不提供
// 那个原子性。
func (r *AuthSessionRepository) RevokeAllSessions(
	ctx context.Context,
	userID string,
) (int64, error) {

	const revokeAll = `
		UPDATE auth_sessions
		SET revoked_at = now()
		WHERE user_id = $1
		  AND revoked_at IS NULL
	`

	tag, err := r.db.Exec(
		ctx,
		revokeAll,
		userID,
	)

	if err != nil {
		// 用户编号不是合法 UUID 时该用户名下没有会话，撤销 0 条即为成功。
		if isAuthSessionMalformedIdentifier(err) {
			return 0, nil
		}

		return 0, err
	}

	return tag.RowsAffected(), nil
}

// ChangePasswordParams 描述一次“改密码并撤销全部会话”事务的输入。
//
// 只传哈希：明文密码由上层校验并生成新哈希，永远不进入本层。
// ExpectedPasswordHash 是业务层在事务外读到的旧哈希，在这里充当乐观并发令牌。
type ChangePasswordParams struct {
	UserID string

	ExpectedPasswordHash string

	NewPasswordHash string
}

// ChangePasswordAndRevokeAllSessions 在一笔事务里更新密码哈希并撤销该用户全部会话。
//
// 为什么必须同处一笔事务：先更新密码、再单独调用 RevokeAllSessions 的两次独立提交之间
// 存在缺口——第二步失败就留下“密码已经换掉、旧会话仍然有效”的状态，窃取者手里的旧刷新
// 令牌照样能换出新访问令牌。这里任一步失败都回滚，要么两件事都生效，要么都不生效。
//
// 行锁加预期旧哈希共同解决并发改密：两个请求可能都在事务外凭各自读到的旧哈希通过了旧
// 密码校验，先到者提交后哈希已变，后到者取得锁时会看到与传入的预期旧哈希不一致，得到
// ErrAuthSessionPasswordConflict，不会用过期验证结果覆盖新密码。
//
// 返回本次新撤销的会话数量。已经撤销的会话不被改写、撤销时间保持不变；其他用户的密码
// 与会话都不受影响。
func (r *AuthSessionRepository) ChangePasswordAndRevokeAllSessions(
	ctx context.Context,
	params ChangePasswordParams,
) (int64, error) {

	tx, err := r.db.Begin(ctx)

	if err != nil {
		return 0, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const lockUser = `
		SELECT
			password_hash,
			status
		FROM users
		WHERE id = $1
		FOR UPDATE
	`

	var (
		currentPasswordHash string

		userStatus string
	)

	err = tx.QueryRow(
		ctx,
		lockUser,
		params.UserID,
	).Scan(
		&currentPasswordHash,
		&userStatus,
	)

	if err != nil {
		// 用户不存在与用户编号格式非法都确定性地对应“没有这个用户”。
		if errors.Is(err, pgx.ErrNoRows) ||
			isAuthSessionMalformedIdentifier(err) {

			return 0, ErrUserNotFound
		}

		return 0, err
	}

	// 用户在处理期间被禁用：既不更新密码，也不撤销会话。
	if userStatus != model.UserStatusActive {
		return 0, ErrAuthSessionUserDisabled
	}

	// 预期旧哈希对不上说明密码已被并发修改，不能用这次过期的校验结果覆盖新密码。
	if currentPasswordHash != params.ExpectedPasswordHash {
		return 0, ErrAuthSessionPasswordConflict
	}

	const updatePassword = `
		UPDATE users
		SET password_hash = $2,
			updated_at = now()
		WHERE id = $1
	`

	if _, err := tx.Exec(
		ctx,
		updatePassword,
		params.UserID,
		params.NewPasswordHash,
	); err != nil {

		return 0, err
	}

	const revokeAll = `
		UPDATE auth_sessions
		SET revoked_at = now()
		WHERE user_id = $1
		  AND revoked_at IS NULL
	`

	tag, err := tx.Exec(
		ctx,
		revokeAll,
		params.UserID,
	)

	if err != nil {
		return 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}

	return tag.RowsAffected(), nil
}

// isAuthSessionUserMissing 判断错误是否来自 users 外键：用户不存在。
func isAuthSessionUserMissing(
	err error,
) bool {

	var pgErr *pgconn.PgError

	return errors.As(
		err,
		&pgErr,
	) &&
		pgErr.Code == "23503" &&
		pgErr.ConstraintName == "auth_sessions_user_id_fkey"
}

// isAuthRefreshTokenHashConflict 判断错误是否来自令牌摘要唯一约束。
func isAuthRefreshTokenHashConflict(
	err error,
) bool {

	var pgErr *pgconn.PgError

	return errors.As(
		err,
		&pgErr,
	) &&
		pgErr.Code == "23505" &&
		pgErr.ConstraintName == "auth_refresh_tokens_token_hash_key"
}

// isAuthSessionMalformedIdentifier 判断错误是否为“编号不是合法 UUID”。
//
// 这种输入确定性地对应“不存在这个会话或用户”，因此按未找到处理，让格式错误的
// 客户端输入不会变成数据库故障。连接失败、权限错误等都不是这个错误码。
func isAuthSessionMalformedIdentifier(
	err error,
) bool {

	var pgErr *pgconn.PgError

	return errors.As(
		err,
		&pgErr,
	) &&
		pgErr.Code == "22P02"
}

package repository

import (
	"bytes"       // 比较摘要与仓储返回的哈希。
	"context"     // 提供数据库操作需要的上下文。
	"errors"      // 判断哨兵错误。
	"fmt"         // 生成唯一的测试用户名与轮换摘要种子。
	"sync"        // 在并发用例里汇合两个请求。
	"sync/atomic" // 生成不重复的用户名序号。
	"testing"     // 提供 Go 单元测试能力。
	"time"        // 构造有效期与比较时间字段。

	"github.com/jackc/pgx/v5/pgxpool" // 复用测试连接池执行仓储集成测试。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用认证会话模型与用户状态常量。
)

// authSessionRepositoryUserSequence 保证同一进程内测试用户名不重复。
var authSessionRepositoryUserSequence atomic.Int64

// setupAuthSessionRepository 准备连接池与认证会话仓储。
func setupAuthSessionRepository(
	t *testing.T,
) (*pgxpool.Pool, *AuthSessionRepository) {

	t.Helper()

	pool := setupTestDB(t)

	return pool, NewAuthSessionRepository(pool)
}

// createAuthSessionRepositoryUser 创建一位可用的测试用户并登记级联清理。
func createAuthSessionRepositoryUser(
	t *testing.T,
	pool *pgxpool.Pool,
) string {

	t.Helper()

	username := fmt.Sprintf(
		"g8sr_%d_%d",
		time.Now().UnixNano()%1_000_000_000,
		authSessionRepositoryUserSequence.Add(1),
	)

	user, err := NewUserRepository(pool).Create(
		context.Background(),
		username,
		"g8_session_repository_hash",
	)

	if err != nil {
		t.Fatalf("创建测试用户失败：%v", err)
	}

	if user.Status != model.UserStatusActive {
		t.Fatalf("新建用户应为启用状态，实际为 %q", user.Status)
	}

	t.Cleanup(
		func() {
			cleanupUser(
				t,
				pool,
				username,
			)
		},
	)

	return user.ID
}

// createAuthSessionForRepository 通过仓储建立一条会话并返回首枚令牌摘要。
func createAuthSessionForRepository(
	t *testing.T,
	repo *AuthSessionRepository,
	userID string,
	seed string,
	ttlSeconds int,
) (*model.AuthSession, *model.AuthRefreshToken, []byte) {

	t.Helper()

	refreshHash := authSessionHash(seed)

	session, token, err := repo.CreateSession(
		context.Background(),
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    authSessionHash(seed + "-csrf"),
			RefreshTokenHash: refreshHash,
			TTLSeconds:       ttlSeconds,
		},
	)

	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}

	return session, token, refreshHash
}

// expireAuthSession 把创建与到期时间一起前移，制造一条已到期会话。
//
// 两列同时前移，绝对值不变，因此仍然满足 expires_at > created_at。
func expireAuthSession(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE auth_sessions
		SET created_at = created_at - interval '2 days',
			expires_at = expires_at - interval '2 days'
		WHERE id = $1
		`,
		sessionID,
	)

	if err != nil {
		t.Fatalf("制造已到期会话失败：%v", err)
	}
}

// setAuthSessionUserStatus 修改用户状态，用于验证禁用用户不能被轮换。
func setAuthSessionUserStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	status string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE users
		SET status = $2,
			updated_at = now()
		WHERE id = $1
		`,
		userID,
		status,
	)

	if err != nil {
		t.Fatalf("更新用户状态失败：%v", err)
	}
}

// setAuthSessionUserRole 修改用户角色，用于验证认证查询取的是最新数据库状态。
func setAuthSessionUserRole(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	role string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE users
		SET role = $2,
			updated_at = now()
		WHERE id = $1
		`,
		userID,
		role,
	)

	if err != nil {
		t.Fatalf("更新用户角色失败：%v", err)
	}
}

// countAuthSessionRows 执行一次计数查询。
func countAuthSessionRows(
	t *testing.T,
	pool *pgxpool.Pool,
	query string,
	arguments ...any,
) int {

	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		query,
		arguments...,
	).Scan(
		&count,
	)

	if err != nil {
		t.Fatalf("计数查询失败：%v", err)
	}

	return count
}

// countAuthSessionUnusedTokens 统计一条会话里未使用的令牌数量。
func countAuthSessionUnusedTokens(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) int {

	t.Helper()

	return countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_refresh_tokens
		WHERE session_id = $1
		  AND used_at IS NULL
		`,
		sessionID,
	)
}

// countAuthSessionUsableTokens 统计“会话未撤销且令牌未使用”的可用令牌数量。
func countAuthSessionUsableTokens(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) int {

	t.Helper()

	return countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_refresh_tokens AS t
		JOIN auth_sessions AS s ON s.id = t.session_id
		WHERE s.id = $1
		  AND t.used_at IS NULL
		  AND s.revoked_at IS NULL
		`,
		sessionID,
	)
}

// readAuthSessionExpiresAt 直接读取库里的绝对到期时间。
func readAuthSessionExpiresAt(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) time.Time {

	t.Helper()

	var expiresAt time.Time

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT expires_at
		FROM auth_sessions
		WHERE id = $1
		`,
		sessionID,
	).Scan(
		&expiresAt,
	)

	if err != nil {
		t.Fatalf("读取会话到期时间失败：%v", err)
	}

	return expiresAt
}

// readAuthSessionRevokedAt 直接读取库里的撤销时间，未撤销返回空。
func readAuthSessionRevokedAt(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) *time.Time {

	t.Helper()

	var revokedAt *time.Time

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT revoked_at
		FROM auth_sessions
		WHERE id = $1
		`,
		sessionID,
	).Scan(
		&revokedAt,
	)

	if err != nil {
		t.Fatalf("读取会话撤销时间失败：%v", err)
	}

	return revokedAt
}

// readAuthSessionDatabaseTime 读取数据库当前时间，用于夹住一次查询的时间窗口。
func readAuthSessionDatabaseTime(
	t *testing.T,
	pool *pgxpool.Pool,
) time.Time {

	t.Helper()

	var databaseTime time.Time

	err := pool.QueryRow(
		context.Background(),
		`SELECT clock_timestamp()`,
	).Scan(
		&databaseTime,
	)

	if err != nil {
		t.Fatalf("读取数据库当前时间失败：%v", err)
	}

	return databaseTime
}

// requireAuthSessionRepositoryError 断言得到指定的哨兵错误。
func requireAuthSessionRepositoryError(
	t *testing.T,
	err error,
	expected error,
) {

	t.Helper()

	if !errors.Is(err, expected) {
		t.Fatalf("预期错误 %v，实际为 %v", expected, err)
	}
}

// requireAuthSessionRepositoryRawError 断言错误既存在又不是任何哨兵错误。
//
// 数据库故障必须原样暴露：一旦被映射成“未找到”，上层会把连接抖动当成随机
// 令牌，从而错误地放行或撤销会话。
func requireAuthSessionRepositoryRawError(
	t *testing.T,
	err error,
) {

	t.Helper()

	if err == nil {
		t.Fatal("预期数据库故障，实际返回成功")
	}

	sentinels := []error{
		ErrAuthSessionNotFound,
		ErrAuthSessionInvalidHash,
		ErrAuthSessionInvalidTTL,
		ErrAuthRefreshTokenNotFound,
		ErrAuthRefreshTokenUsed,
		ErrAuthRefreshTokenAlreadyExists,
		ErrAuthSessionRevoked,
		ErrAuthSessionExpired,
		ErrAuthSessionUserDisabled,
		ErrUserNotFound,
	}

	for _, sentinel := range sentinels {
		if errors.Is(err, sentinel) {
			t.Fatalf("数据库故障被伪装成哨兵错误 %v：%v", sentinel, err)
		}
	}
}

// requireAuthSessionTimeEqual 断言两个数据库时间点完全相同。
func requireAuthSessionTimeEqual(
	t *testing.T,
	label string,
	got time.Time,
	want time.Time,
) {

	t.Helper()

	if !got.Equal(want) || got.UnixMicro() != want.UnixMicro() {
		t.Fatalf(
			"%s 时间不一致：预期 %s（%d 微秒），实际 %s（%d 微秒）",
			label,
			want,
			want.UnixMicro(),
			got,
			got.UnixMicro(),
		)
	}
}

// requireAuthRefreshTokenUnchanged 断言被拒绝的轮换没有改动会话与令牌。
func requireAuthRefreshTokenUnchanged(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
	expectedTokenCount int,
	expectedRevokedAt *time.Time,
	expectedExpiresAt time.Time,
) {

	t.Helper()

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		sessionID,
	); count != expectedTokenCount {
		t.Fatalf("被拒绝的轮换不应新增令牌：预期 %d 枚，实际 %d 枚", expectedTokenCount, count)
	}

	requireAuthSessionTimeEqual(
		t,
		"会话绝对到期时间",
		readAuthSessionExpiresAt(t, pool, sessionID),
		expectedExpiresAt,
	)

	revokedAt := readAuthSessionRevokedAt(t, pool, sessionID)

	switch {
	case expectedRevokedAt == nil && revokedAt != nil:
		t.Fatalf("被拒绝的轮换不应撤销会话，实际撤销时间为 %s", revokedAt)

	case expectedRevokedAt != nil && revokedAt == nil:
		t.Fatal("被拒绝的轮换不应清除已有撤销时间")

	case expectedRevokedAt != nil:
		requireAuthSessionTimeEqual(t, "会话撤销时间", *revokedAt, *expectedRevokedAt)
	}
}

// waitForAuthSessionLockWaiters 等待指定数量的会话行锁等待者出现。
//
// 这是并发用例的同步点：只有确认两个请求都已经阻塞在锁上，后面释放锁的放行
// 才是真实竞争，而不是靠调度偶然“看起来通过”。
func waitForAuthSessionLockWaiters(
	t *testing.T,
	pool *pgxpool.Pool,
	expected int,
) {

	t.Helper()

	deadline := time.Now().Add(15 * time.Second)
	waiterCount := 0

	for time.Now().Before(deadline) {
		waiterCount = countAuthSessionRows(
			t,
			pool,
			`
			SELECT COUNT(*)
			FROM pg_stat_activity
			WHERE wait_event_type = 'Lock'
			  AND query LIKE '%auth_sessions%'
			  AND pid <> pg_backend_pid()
			`,
		)

		if waiterCount >= expected {
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("等待 %d 个会话行锁等待者超时，当前观察到 %d 个", expected, waiterCount)
}

// countAuthSessionUnrevokedForUser 统计一位用户尚未撤销的会话数量。
func countAuthSessionUnrevokedForUser(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) int {

	t.Helper()

	return countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_sessions
		WHERE user_id = $1
		  AND revoked_at IS NULL
		`,
		userID,
	)
}

// readUserPasswordHash 直接读取库里的密码哈希，用于确认事务是否真的落库。
func readUserPasswordHash(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) string {

	t.Helper()

	var passwordHash string

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT password_hash
		FROM users
		WHERE id = $1
		`,
		userID,
	).Scan(
		&passwordHash,
	)

	if err != nil {
		t.Fatalf("读取用户密码哈希失败：%v", err)
	}

	return passwordHash
}

// readUserUpdatedAt 直接读取用户的更新时间，用于确认改密推进了它。
func readUserUpdatedAt(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) time.Time {

	t.Helper()

	var updatedAt time.Time

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT updated_at
		FROM users
		WHERE id = $1
		`,
		userID,
	).Scan(
		&updatedAt,
	)

	if err != nil {
		t.Fatalf("读取用户更新时间失败：%v", err)
	}

	return updatedAt
}

// waitForAuthSessionUserLockWaiters 等待指定数量的后端停在 users 行锁上。
//
// 与 waitForAuthSessionLockWaiters 分开：改密事务的第一条语句锁的是 users 行，
// 排队中的查询文本里不含 auth_sessions 表名，用那个辅助函数会一直等不到。
func waitForAuthSessionUserLockWaiters(
	t *testing.T,
	pool *pgxpool.Pool,
	expected int,
) {

	t.Helper()

	deadline := time.Now().Add(15 * time.Second)
	waiterCount := 0

	for time.Now().Before(deadline) {
		waiterCount = countAuthSessionRows(
			t,
			pool,
			`
			SELECT COUNT(*)
			FROM pg_stat_activity
			WHERE wait_event_type = 'Lock'
			  AND query LIKE '%FROM users%'
			  AND pid <> pg_backend_pid()
			`,
		)

		if waiterCount >= expected {
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("等待 %d 个用户行锁等待者超时，当前观察到 %d 个", expected, waiterCount)
}

// authSessionRotateOutcome 是一次并发轮换请求的结果。
type authSessionRotateOutcome struct {
	rotation *AuthRefreshTokenRotation
	err      error
	nextHash []byte
}

// authSessionRevokeOutcome 是一次并发撤销请求的结果。
type authSessionRevokeOutcome struct {
	session *model.AuthSession
	err     error
}

// authSessionRotateRejectionCase 描述一次应当被拒绝的轮换场景。
//
// expectedUsableTokens 是“会话未撤销且令牌未使用”的令牌数：被拒绝的轮换既不
// 消耗令牌也不撤销会话，所以只有会话本身已撤销的场景才应该是 0；到期与禁用
// 场景的不可用性来自别处，令牌仍保持未使用，恰好证明轮换没有消耗它。
type authSessionRotateRejectionCase struct {
	name                 string
	userID               string
	sessionID            string
	currentHash          []byte
	expected             error
	expectedRevoked      *time.Time
	expectedExpires      time.Time
	expectedUsableTokens int
}

// TestAuthSessionRepository_CreateSession 验证原子建会话与多设备并存。
func TestAuthSessionRepository_CreateSession(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)

	firstCSRFHash := authSessionHash("repo-create-csrf-first")
	firstRefreshHash := authSessionHash("repo-create-refresh-first")

	firstSession, firstToken, err := repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    firstCSRFHash,
			RefreshTokenHash: firstRefreshHash,
			TTLSeconds:       3600,
		},
	)

	if err != nil {
		t.Fatalf("创建首个会话失败：%v", err)
	}

	if firstSession.ID == "" || firstSession.UserID != userID {
		t.Fatalf("会话归属不正确：%+v", firstSession)
	}

	if !bytes.Equal(firstSession.CSRFTokenHash, firstCSRFHash) {
		t.Fatal("会话保存的 CSRF 摘要与传入不一致")
	}

	if firstSession.RevokedAt != nil {
		t.Fatal("新建会话不应带撤销时间")
	}

	if firstSession.ExpiresAt.Sub(firstSession.CreatedAt) != time.Hour {
		t.Fatalf(
			"到期时间距创建应为 1 小时，实际 %s",
			firstSession.ExpiresAt.Sub(firstSession.CreatedAt),
		)
	}

	if firstToken.ID == "" || firstToken.SessionID != firstSession.ID {
		t.Fatalf("首枚令牌归属不正确：%+v", firstToken)
	}

	if !bytes.Equal(firstToken.TokenHash, firstRefreshHash) {
		t.Fatal("首枚令牌保存的摘要与传入不一致")
	}

	if firstToken.RotatedFromTokenID != nil || firstToken.UsedAt != nil {
		t.Fatal("首枚令牌不应带父令牌编号或使用时间")
	}

	// 会话与首枚令牌的时间来自同一事务内的同一个数据库时间点。
	requireAuthSessionTimeEqual(
		t,
		"首枚令牌签发时间与会话创建时间",
		firstToken.IssuedAt,
		firstSession.CreatedAt,
	)

	secondSession, secondToken, err := repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    authSessionHash("repo-create-csrf-second"),
			RefreshTokenHash: authSessionHash("repo-create-refresh-second"),
			TTLSeconds:       300,
		},
	)

	if err != nil {
		t.Fatalf("同一用户的第二台设备建会话失败：%v", err)
	}

	if secondSession.ID == firstSession.ID {
		t.Fatal("两台设备应各自持有独立会话")
	}

	if secondSession.ExpiresAt.Sub(secondSession.CreatedAt) != 5*time.Minute {
		t.Fatalf(
			"第二台设备到期时间距创建应为 5 分钟，实际 %s",
			secondSession.ExpiresAt.Sub(secondSession.CreatedAt),
		)
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1`,
		userID,
	); count != 2 {
		t.Fatalf("同一用户应持有两条会话，实际 %d 条", count)
	}

	for _, sessionID := range []string{firstSession.ID, secondSession.ID} {
		if count := countAuthSessionUnusedTokens(t, pool, sessionID); count != 1 {
			t.Fatalf("会话 %s 应恰好有一枚未使用令牌，实际 %d 枚", sessionID, count)
		}
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE id = $1`,
		secondToken.ID,
	); count != 1 {
		t.Fatal("第二台设备的首枚令牌未落库")
	}
}

// TestAuthSessionRepository_CreateSessionErrors 验证失败时不留下半条会话。
func TestAuthSessionRepository_CreateSessionErrors(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	sharedRefreshHash := authSessionHash("repo-create-shared")

	_, _, err := repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    authSessionHash("repo-create-shared-csrf-first"),
			RefreshTokenHash: sharedRefreshHash,
			TTLSeconds:       3600,
		},
	)

	if err != nil {
		t.Fatalf("准备首个会话失败：%v", err)
	}

	// 第二步（写首枚令牌）因摘要重复失败：同一条会话必须先回滚。
	_, _, err = repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    authSessionHash("repo-create-shared-csrf-second"),
			RefreshTokenHash: sharedRefreshHash,
			TTLSeconds:       3600,
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthRefreshTokenAlreadyExists)

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1`,
		userID,
	); count != 1 {
		t.Fatalf("令牌写入失败后不应留下孤儿会话，实际 %d 条", count)
	}

	// 用户不存在：外键拒绝，且不留下任何会话。
	_, _, err = repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           authSessionMissingUUID,
			CSRFTokenHash:    authSessionHash("repo-create-missing-user-csrf"),
			RefreshTokenHash: authSessionHash("repo-create-missing-user-refresh"),
			TTLSeconds:       3600,
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrUserNotFound)

	// 用户编号格式非法：同样是“没有这个用户”，不能变成数据库故障。
	_, _, err = repo.CreateSession(
		ctx,
		CreateAuthSessionParams{
			UserID:           "not-a-uuid",
			CSRFTokenHash:    authSessionHash("repo-create-bad-user-csrf"),
			RefreshTokenHash: authSessionHash("repo-create-bad-user-refresh"),
			TTLSeconds:       3600,
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrUserNotFound)

	invalidCases := []struct {
		name             string
		csrfTokenHash    []byte
		refreshTokenHash []byte
		ttlSeconds       int
		expected         error
	}{
		{
			name:             "CSRF 摘要过短",
			csrfTokenHash:    authSessionHash("repo-create-short-csrf")[:31],
			refreshTokenHash: authSessionHash("repo-create-short-csrf-refresh"),
			ttlSeconds:       3600,
			expected:         ErrAuthSessionInvalidHash,
		},
		{
			name:             "CSRF 摘要过长",
			csrfTokenHash:    append(authSessionHash("repo-create-long-csrf"), 0),
			refreshTokenHash: authSessionHash("repo-create-long-csrf-refresh"),
			ttlSeconds:       3600,
			expected:         ErrAuthSessionInvalidHash,
		},
		{
			name:             "刷新令牌摘要过短",
			csrfTokenHash:    authSessionHash("repo-create-short-refresh-csrf"),
			refreshTokenHash: authSessionHash("repo-create-short-refresh")[:31],
			ttlSeconds:       3600,
			expected:         ErrAuthSessionInvalidHash,
		},
		{
			name:             "有效期为 0",
			csrfTokenHash:    authSessionHash("repo-create-zero-ttl-csrf"),
			refreshTokenHash: authSessionHash("repo-create-zero-ttl-refresh"),
			ttlSeconds:       0,
			expected:         ErrAuthSessionInvalidTTL,
		},
		{
			name:             "有效期为负",
			csrfTokenHash:    authSessionHash("repo-create-negative-ttl-csrf"),
			refreshTokenHash: authSessionHash("repo-create-negative-ttl-refresh"),
			ttlSeconds:       -1,
			expected:         ErrAuthSessionInvalidTTL,
		},
	}

	invalidUserID := createAuthSessionRepositoryUser(t, pool)

	for _, test := range invalidCases {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := repo.CreateSession(
				ctx,
				CreateAuthSessionParams{
					UserID:           invalidUserID,
					CSRFTokenHash:    test.csrfTokenHash,
					RefreshTokenHash: test.refreshTokenHash,
					TTLSeconds:       test.ttlSeconds,
				},
			)

			requireAuthSessionRepositoryError(t, err, test.expected)

			if count := countAuthSessionRows(
				t,
				pool,
				`SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1`,
				invalidUserID,
			); count != 0 {
				t.Fatalf("非法参数不应写入会话，实际 %d 条", count)
			}
		})
	}
}

// TestAuthSessionRepository_GetSessionForAuth 验证认证查询返回数据库最新事实。
func TestAuthSessionRepository_GetSessionForAuth(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-auth-owner", 3600)

	principal, err := repo.GetSessionForAuth(ctx, userID, session.ID)

	if err != nil {
		t.Fatalf("查询本人会话失败：%v", err)
	}

	if principal.Session.ID != session.ID ||
		principal.Session.UserID != userID ||
		principal.Role != model.UserRoleStudent ||
		principal.Status != model.UserStatusActive {

		t.Fatalf("认证查询结果不正确：%+v", principal)
	}

	requireAuthSessionTimeEqual(
		t,
		"认证查询返回的会话到期时间",
		principal.Session.ExpiresAt,
		session.ExpiresAt,
	)

	// 角色改了以后必须看到新值：认证判断不能停留在登录时的旧角色。
	setAuthSessionUserRole(t, pool, userID, model.UserRoleTeacher)

	principal, err = repo.GetSessionForAuth(ctx, userID, session.ID)

	if err != nil {
		t.Fatalf("角色变更后查询会话失败：%v", err)
	}

	if principal.Role != model.UserRoleTeacher {
		t.Fatalf("认证查询应返回最新角色，实际为 %q", principal.Role)
	}

	otherUserID := createAuthSessionRepositoryUser(t, pool)

	if _, err := repo.GetSessionForAuth(ctx, otherUserID, session.ID); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("他人会话应返回未找到，实际为 %v", err)
	}

	if _, err := repo.GetSessionForAuth(
		ctx,
		userID,
		"11111111-1111-4111-8111-111111111111",
	); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("不存在的会话应返回未找到，实际为 %v", err)
	}

	if _, err := repo.GetSessionForAuth(ctx, userID, "not-a-uuid"); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("会话编号格式非法应返回未找到，实际为 %v", err)
	}

	// 已撤销：事实必须可见，不能被当成有效会话。
	revokedSession, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-auth-revoked", 3600)

	if _, err := repo.RevokeSession(ctx, userID, revokedSession.ID); err != nil {
		t.Fatalf("撤销测试会话失败：%v", err)
	}

	revokedPrincipal, err := repo.GetSessionForAuth(ctx, userID, revokedSession.ID)

	if err != nil {
		t.Fatalf("查询已撤销会话失败：%v", err)
	}

	if revokedPrincipal.Session.RevokedAt == nil {
		t.Fatal("已撤销会话必须返回撤销时间")
	}

	// 已到期：同样是事实，由上层拒绝。
	expiredSession, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-auth-expired", 3600)
	expireAuthSession(t, pool, expiredSession.ID)

	expiredPrincipal, err := repo.GetSessionForAuth(ctx, userID, expiredSession.ID)

	if err != nil {
		t.Fatalf("查询已到期会话失败：%v", err)
	}

	if expiredPrincipal.Session.ExpiresAt.After(time.Now()) {
		t.Fatal("已到期会话的到期时间不应晚于当前时间")
	}

	// 禁用用户：状态必须如实返回。
	disabledUserID := createAuthSessionRepositoryUser(t, pool)
	disabledSession, _, _ := createAuthSessionForRepository(t, repo, disabledUserID, "repo-auth-disabled", 3600)

	setAuthSessionUserStatus(t, pool, disabledUserID, model.UserStatusDisabled)

	disabledPrincipal, err := repo.GetSessionForAuth(ctx, disabledUserID, disabledSession.ID)

	if err != nil {
		t.Fatalf("查询禁用用户会话失败：%v", err)
	}

	if disabledPrincipal.Status != model.UserStatusDisabled {
		t.Fatalf("禁用用户状态应如实返回，实际为 %q", disabledPrincipal.Status)
	}

	// 用户被删除后会话随外键级联消失：查询结果等同于不存在。
	deletedUserID := createAuthSessionRepositoryUser(t, pool)
	deletedSession, _, _ := createAuthSessionForRepository(t, repo, deletedUserID, "repo-auth-deleted", 3600)

	if _, err := pool.Exec(
		ctx,
		`DELETE FROM users WHERE id = $1`,
		deletedUserID,
	); err != nil {
		t.Fatalf("删除测试用户失败：%v", err)
	}

	if _, err := repo.GetSessionForAuth(ctx, deletedUserID, deletedSession.ID); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("用户删除后的会话应返回未找到，实际为 %v", err)
	}
}

// TestAuthSessionRepository_GetSessionForAuthObservedAt 验证认证查询带回数据库观察时间。
//
// 中间件用这个字段判断会话是否到期，因此它必须是本次查询的数据库时间，而不是
// 调用方的本机时钟。这里用两次数据库读数夹住这一次查询来固定这条事实。
func TestAuthSessionRepository_GetSessionForAuthObservedAt(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-auth-observed-at", 3600)

	before := readAuthSessionDatabaseTime(t, pool)

	principal, err := repo.GetSessionForAuth(ctx, userID, session.ID)

	if err != nil {
		t.Fatalf("查询本人会话失败：%v", err)
	}

	after := readAuthSessionDatabaseTime(t, pool)

	if principal.ObservedAt.IsZero() {
		t.Fatal("认证查询必须返回数据库观察时间")
	}

	if principal.ObservedAt.Before(before) ||
		principal.ObservedAt.After(after) {

		t.Fatalf(
			"观察时间应落在本次查询期间：窗口 [%s, %s]，实际 %s",
			before,
			after,
			principal.ObservedAt,
		)
	}

	// 有效会话：观察时间落在创建与到期之间，中间件据此放行。
	if !principal.ObservedAt.After(principal.Session.CreatedAt) {
		t.Fatalf(
			"观察时间应晚于会话创建时间：创建 %s，观察 %s",
			principal.Session.CreatedAt,
			principal.ObservedAt,
		)
	}

	if !principal.ObservedAt.Before(principal.Session.ExpiresAt) {
		t.Fatalf(
			"有效会话的观察时间应早于到期时间：观察 %s，到期 %s",
			principal.ObservedAt,
			principal.Session.ExpiresAt,
		)
	}

	// 已到期会话：中间件的判断是“到期时间不晚于观察时间”，这里用真实数据
	// 确认它确实会拒绝，而不是依赖本机时钟碰运气。
	expiredSession, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-auth-observed-at-expired", 3600)

	expireAuthSession(t, pool, expiredSession.ID)

	expiredPrincipal, err := repo.GetSessionForAuth(ctx, userID, expiredSession.ID)

	if err != nil {
		t.Fatalf("查询已到期会话失败：%v", err)
	}

	if expiredPrincipal.Session.ExpiresAt.After(expiredPrincipal.ObservedAt) {
		t.Fatalf(
			"已到期会话的观察时间不应早于到期时间：观察 %s，到期 %s",
			expiredPrincipal.ObservedAt,
			expiredPrincipal.Session.ExpiresAt,
		)
	}
}

// TestAuthSessionRepository_RotateRefreshToken 验证轮换原子性与绝对到期不变。
func TestAuthSessionRepository_RotateRefreshToken(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, token, currentHash := createAuthSessionForRepository(t, repo, userID, "repo-rotate", 3600)

	nextHash := authSessionHash("repo-rotate-next")

	rotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    nextHash,
		},
	)

	if err != nil {
		t.Fatalf("轮换失败：%v", err)
	}

	if rotation.ObservedAt.IsZero() {
		t.Fatal("轮换结果必须带握锁后的数据库观察时间")
	}

	if rotation.Session.ID != session.ID || rotation.PreviousToken.ID != token.ID {
		t.Fatalf("轮换结果归属不正确：%+v", rotation)
	}

	// 轮换不续期：绝对到期时间必须与新建时逐微秒相同。
	requireAuthSessionTimeEqual(
		t,
		"轮换后的会话绝对到期时间",
		rotation.Session.ExpiresAt,
		session.ExpiresAt,
	)

	requireAuthSessionTimeEqual(
		t,
		"库里的会话绝对到期时间",
		readAuthSessionExpiresAt(t, pool, session.ID),
		session.ExpiresAt,
	)

	if rotation.PreviousToken.UsedAt == nil {
		t.Fatal("旧令牌必须带上使用时间")
	}

	requireAuthSessionTimeEqual(
		t,
		"旧令牌使用时间与观察时间",
		*rotation.PreviousToken.UsedAt,
		rotation.ObservedAt,
	)

	if rotation.NextToken == nil {
		t.Fatal("成功轮换必须返回新令牌")
	}

	if rotation.NextToken.RotatedFromTokenID == nil ||
		*rotation.NextToken.RotatedFromTokenID != token.ID {

		t.Fatalf("新令牌的父令牌编号不正确：%+v", rotation.NextToken)
	}

	if rotation.NextToken.UsedAt != nil {
		t.Fatal("新令牌不应带使用时间")
	}

	if rotation.NextToken.SessionID != session.ID {
		t.Fatal("新令牌必须属于同一会话")
	}

	requireAuthSessionTimeEqual(
		t,
		"新令牌签发时间与观察时间",
		rotation.NextToken.IssuedAt,
		rotation.ObservedAt,
	)

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	); count != 2 {
		t.Fatalf("轮换后应有两枚令牌记录，实际 %d 枚", count)
	}

	// 库里恰好一枚未使用令牌，且正是新令牌。
	if count := countAuthSessionUnusedTokens(t, pool, session.ID); count != 1 {
		t.Fatalf("轮换后应恰好一枚未使用令牌，实际 %d 枚", count)
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_refresh_tokens
		WHERE session_id = $1
		  AND used_at IS NULL
		  AND id = $2
		`,
		session.ID,
		rotation.NextToken.ID,
	); count != 1 {
		t.Fatal("唯一未使用的令牌必须是轮换产生的新令牌")
	}
}

// TestAuthSessionRepository_GetRefreshTokenByHash 验证按摘要定位历史与当前令牌。
func TestAuthSessionRepository_GetRefreshTokenByHash(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, token, currentHash := createAuthSessionForRepository(t, repo, userID, "repo-lookup", 3600)

	if _, err := repo.GetRefreshTokenByHash(
		ctx,
		authSessionHash("repo-lookup-unknown"),
	); !errors.Is(err, ErrAuthRefreshTokenNotFound) {
		t.Fatalf("未知摘要应返回未找到，实际为 %v", err)
	}

	nextHash := authSessionHash("repo-lookup-next")

	rotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    nextHash,
		},
	)

	if err != nil {
		t.Fatalf("轮换失败：%v", err)
	}

	// 旧令牌仍能定位到所属会话与使用时间。
	previousRecord, err := repo.GetRefreshTokenByHash(ctx, currentHash)

	if err != nil {
		t.Fatalf("按摘要查询旧令牌失败：%v", err)
	}

	if previousRecord.Token.ID != token.ID || previousRecord.Session.ID != session.ID {
		t.Fatalf("旧令牌定位结果不正确：%+v", previousRecord)
	}

	if previousRecord.Token.UsedAt == nil {
		t.Fatal("已轮换的旧令牌必须带使用时间")
	}

	if previousRecord.Session.RevokedAt != nil {
		t.Fatal("未撤销会话的撤销时间应为空")
	}

	requireAuthSessionTimeEqual(
		t,
		"按摘要查询返回的会话到期时间",
		previousRecord.Session.ExpiresAt,
		session.ExpiresAt,
	)

	currentRecord, err := repo.GetRefreshTokenByHash(ctx, nextHash)

	if err != nil {
		t.Fatalf("按摘要查询当前令牌失败：%v", err)
	}

	if currentRecord.Token.ID != rotation.NextToken.ID || currentRecord.Token.UsedAt != nil {
		t.Fatalf("当前令牌记录不正确：%+v", currentRecord.Token)
	}

	if currentRecord.Token.RotatedFromTokenID == nil ||
		*currentRecord.Token.RotatedFromTokenID != token.ID {

		t.Fatal("当前令牌的父令牌编号不正确")
	}

	// 会话撤销后，按摘要查询必须能看到撤销事实。
	if _, err := repo.RevokeSession(ctx, userID, session.ID); err != nil {
		t.Fatalf("撤销会话失败：%v", err)
	}

	revokedRecord, err := repo.GetRefreshTokenByHash(ctx, nextHash)

	if err != nil {
		t.Fatalf("撤销后按摘要查询失败：%v", err)
	}

	if revokedRecord.Session.RevokedAt == nil {
		t.Fatal("撤销后按摘要查询必须返回撤销时间")
	}
}

// TestAuthSessionRepository_RotateRefreshTokenHistorical 验证更早的旧令牌不被当成随机令牌。
func TestAuthSessionRepository_RotateRefreshTokenHistorical(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, _, firstHash := createAuthSessionForRepository(t, repo, userID, "repo-history-first", 3600)

	firstRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: firstHash,
			NextTokenHash:    authSessionHash("repo-history-second"),
		},
	)

	if err != nil {
		t.Fatalf("第一次轮换失败：%v", err)
	}

	secondRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: authSessionHash("repo-history-second"),
			NextTokenHash:    authSessionHash("repo-history-third"),
		},
	)

	if err != nil {
		t.Fatalf("第二次轮换失败：%v", err)
	}

	if firstRotation.PreviousToken.UsedAt == nil {
		t.Fatal("第一次轮换的旧令牌必须带使用时间")
	}

	// 更早的旧令牌仍可定位：所属会话与使用时间都在。
	historicalRecord, err := repo.GetRefreshTokenByHash(ctx, firstHash)

	if err != nil {
		t.Fatalf("按摘要查询更早的旧令牌失败：%v", err)
	}

	if historicalRecord.Token.UsedAt == nil || historicalRecord.Session.ID != session.ID {
		t.Fatalf("更早的旧令牌定位结果不正确：%+v", historicalRecord)
	}

	requireAuthSessionTimeEqual(
		t,
		"更早旧令牌的使用时间",
		*historicalRecord.Token.UsedAt,
		*firstRotation.PreviousToken.UsedAt,
	)

	// 再次使用早期的旧令牌：定位得到事实，但结果是“已使用”，而不是随机未知。
	replayRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: firstHash,
			NextTokenHash:    authSessionHash("repo-history-replay"),
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthRefreshTokenUsed)

	if replayRotation == nil {
		t.Fatal("已使用令牌被拒绝时应返回已读到的事实，供上层判断并发窗口")
	}

	if replayRotation.NextToken != nil {
		t.Fatal("被拒绝的轮换不应返回新令牌")
	}

	if replayRotation.PreviousToken.UsedAt == nil || replayRotation.Session.ID != session.ID {
		t.Fatalf("被拒绝轮换携带的事实不完整：%+v", replayRotation)
	}

	requireAuthSessionTimeEqual(
		t,
		"被拒绝轮换返回的旧令牌使用时间",
		*replayRotation.PreviousToken.UsedAt,
		*firstRotation.PreviousToken.UsedAt,
	)

	requireAuthSessionTimeEqual(
		t,
		"被拒绝轮换返回的会话到期时间",
		replayRotation.Session.ExpiresAt,
		session.ExpiresAt,
	)

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	); count != 3 {
		t.Fatalf("重放旧令牌不应新增记录，实际 %d 枚", count)
	}

	if count := countAuthSessionUnusedTokens(t, pool, session.ID); count != 1 {
		t.Fatalf("重放旧令牌后仍应只有一枚未使用令牌，实际 %d 枚", count)
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_refresh_tokens
		WHERE session_id = $1
		  AND used_at IS NULL
		  AND id = $2
		`,
		session.ID,
		secondRotation.NextToken.ID,
	); count != 1 {
		t.Fatal("当前令牌不应被历史重放影响")
	}
}

// TestAuthSessionRepository_RotateRefreshTokenRejections 验证各类拒绝互不混淆。
func TestAuthSessionRepository_RotateRefreshTokenRejections(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	// 未知摘要：连事实都读不到，返回空结果。
	if rotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: authSessionHash("repo-reject-unknown"),
			NextTokenHash:    authSessionHash("repo-reject-unknown-next"),
		},
	); !errors.Is(err, ErrAuthRefreshTokenNotFound) || rotation != nil {

		t.Fatalf("未知摘要应返回未找到且无结果，实际 rotation=%+v err=%v", rotation, err)
	}

	// 摘要长度非法：不进入数据库。
	if _, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: authSessionHash("repo-reject-short-current")[:31],
			NextTokenHash:    authSessionHash("repo-reject-short-next"),
		},
	); !errors.Is(err, ErrAuthSessionInvalidHash) {
		t.Fatalf("旧令牌摘要长度非法应返回无效摘要，实际为 %v", err)
	}

	if _, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: authSessionHash("repo-reject-long-current"),
			NextTokenHash:    append(authSessionHash("repo-reject-long-next"), 0),
		},
	); !errors.Is(err, ErrAuthSessionInvalidHash) {
		t.Fatalf("新令牌摘要长度非法应返回无效摘要，实际为 %v", err)
	}

	// 已撤销会话。
	revokedUserID := createAuthSessionRepositoryUser(t, pool)
	revokedSession, _, revokedHash := createAuthSessionForRepository(
		t,
		repo,
		revokedUserID,
		"repo-reject-revoked",
		3600,
	)

	revoked, err := repo.RevokeSession(ctx, revokedUserID, revokedSession.ID)

	if err != nil {
		t.Fatalf("撤销测试会话失败：%v", err)
	}

	cases := []authSessionRotateRejectionCase{
		{
			name:                 "会话已撤销",
			userID:               revokedUserID,
			sessionID:            revokedSession.ID,
			currentHash:          revokedHash,
			expected:             ErrAuthSessionRevoked,
			expectedRevoked:      revoked.RevokedAt,
			expectedExpires:      revokedSession.ExpiresAt,
			expectedUsableTokens: 0,
		},
	}

	expiredUserID := createAuthSessionRepositoryUser(t, pool)
	expiredSession, _, expiredHash := createAuthSessionForRepository(
		t,
		repo,
		expiredUserID,
		"repo-reject-expired",
		3600,
	)

	expireAuthSession(t, pool, expiredSession.ID)

	// 到期时间已被夹具前移，期望值必须取前移之后的库内时间。
	cases = append(
		cases,
		authSessionRotateRejectionCase{
			name:                 "会话已到期",
			userID:               expiredUserID,
			sessionID:            expiredSession.ID,
			currentHash:          expiredHash,
			expected:             ErrAuthSessionExpired,
			expectedRevoked:      nil,
			expectedExpires:      readAuthSessionExpiresAt(t, pool, expiredSession.ID),
			expectedUsableTokens: 1,
		},
	)

	disabledUserID := createAuthSessionRepositoryUser(t, pool)
	disabledSession, _, disabledHash := createAuthSessionForRepository(
		t,
		repo,
		disabledUserID,
		"repo-reject-disabled",
		3600,
	)

	setAuthSessionUserStatus(t, pool, disabledUserID, model.UserStatusDisabled)

	cases = append(
		cases,
		authSessionRotateRejectionCase{
			name:                 "用户已禁用",
			userID:               disabledUserID,
			sessionID:            disabledSession.ID,
			currentHash:          disabledHash,
			expected:             ErrAuthSessionUserDisabled,
			expectedRevoked:      nil,
			expectedExpires:      disabledSession.ExpiresAt,
			expectedUsableTokens: 1,
		},
	)

	for index, test := range cases {
		rotation, err := repo.RotateRefreshToken(
			ctx,
			RotateAuthRefreshTokenParams{
				CurrentTokenHash: test.currentHash,
				NextTokenHash:    authSessionHash(fmt.Sprintf("repo-reject-next-%d", index)),
			},
		)

		requireAuthSessionRepositoryError(t, err, test.expected)

		if rotation == nil {
			t.Fatalf("%s：被拒绝时应返回已读到的事实", test.name)
		}

		if rotation.NextToken != nil {
			t.Fatalf("%s：被拒绝的轮换不应返回新令牌", test.name)
		}

		if rotation.Session.ID != test.sessionID {
			t.Fatalf("%s：返回的会话编号不正确", test.name)
		}

		requireAuthRefreshTokenUnchanged(
			t,
			pool,
			test.sessionID,
			1,
			test.expectedRevoked,
			test.expectedExpires,
		)

		if count := countAuthSessionUsableTokens(t, pool, test.sessionID); count != test.expectedUsableTokens {
			t.Fatalf(
				"%s：未被撤销且未使用的令牌数应为 %d，实际 %d",
				test.name,
				test.expectedUsableTokens,
				count,
			)
		}
	}

	// 已使用：撤销之后不能复活会话，未撤销会话里的已使用令牌同样被拒。
	usedUserID := createAuthSessionRepositoryUser(t, pool)
	usedSession, _, usedHash := createAuthSessionForRepository(t, repo, usedUserID, "repo-reject-used", 3600)

	if _, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: usedHash,
			NextTokenHash:    authSessionHash("repo-reject-used-next"),
		},
	); err != nil {
		t.Fatalf("准备已使用令牌失败：%v", err)
	}

	usedRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: usedHash,
			NextTokenHash:    authSessionHash("repo-reject-used-replay"),
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthRefreshTokenUsed)

	if usedRotation == nil || usedRotation.NextToken != nil {
		t.Fatal("已使用令牌被拒绝时应返回事实且不带新令牌")
	}

	requireAuthRefreshTokenUnchanged(
		t,
		pool,
		usedSession.ID,
		2,
		nil,
		usedSession.ExpiresAt,
	)

	if principal, err := repo.GetSessionForAuth(ctx, usedUserID, usedSession.ID); err != nil {
		t.Fatalf("查询仍未撤销的会话失败：%v", err)
	} else if principal.Session.RevokedAt != nil {
		t.Fatal("已使用令牌的重放不应在仓储层撤销会话")
	}
}

// TestAuthSessionRepository_RotateRefreshTokenHashConflict 验证新令牌摘要冲突时整笔回滚。
//
// 冲突发生在事务的最后一步：旧令牌的 used_at 已经写下、新令牌尚未插入。此时
// 必须整笔回滚，且不能把尚未提交的轮换快照返回给上层。
func TestAuthSessionRepository_RotateRefreshTokenHashConflict(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, token, currentHash := createAuthSessionForRepository(
		t,
		repo,
		userID,
		"repo-conflict-current",
		3600,
	)

	// 另一条会话已经占用了这枚摘要：轮换的新令牌摘要会与它相撞。
	otherSession, _, occupiedHash := createAuthSessionForRepository(
		t,
		repo,
		userID,
		"repo-conflict-occupied",
		3600,
	)

	rotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    occupiedHash,
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthRefreshTokenAlreadyExists)

	if rotation != nil {
		t.Fatalf("摘要冲突时应返回空结果，实际为 %+v", rotation)
	}

	// 旧令牌必须仍未使用：事务里写下的 used_at 已经随回滚消失。
	previousRecord, err := repo.GetRefreshTokenByHash(ctx, currentHash)

	if err != nil {
		t.Fatalf("冲突回滚后按摘要查询旧令牌失败：%v", err)
	}

	if previousRecord.Token.UsedAt != nil {
		t.Fatal("冲突回滚后旧令牌必须仍未使用")
	}

	if count := countAuthSessionUnusedTokens(t, pool, session.ID); count != 1 {
		t.Fatalf("冲突回滚后会话应仍只有一枚未使用令牌，实际 %d 枚", count)
	}

	// 没有新后继，也没有多出任何记录。
	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE rotated_from_token_id = $1`,
		token.ID,
	); count != 0 {
		t.Fatalf("冲突回滚后不应存在后继令牌，实际 %d 枚", count)
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	); count != 1 {
		t.Fatalf("冲突回滚后原会话应仍只有一枚令牌，实际 %d 枚", count)
	}

	// 被占用的那条会话完全不受影响。
	if count := countAuthSessionUnusedTokens(t, pool, otherSession.ID); count != 1 {
		t.Fatalf("摘要被占用方不应受影响，未使用令牌实际 %d 枚", count)
	}

	requireAuthSessionTimeEqual(
		t,
		"冲突回滚后的会话绝对到期时间",
		readAuthSessionExpiresAt(t, pool, session.ID),
		session.ExpiresAt,
	)

	// 换一枚未被占用的摘要：轮换必须成功，旧令牌此时才被标记已使用。
	nextHash := authSessionHash("repo-conflict-next")

	successRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    nextHash,
		},
	)

	if err != nil {
		t.Fatalf("换用未被占用的摘要后轮换失败：%v", err)
	}

	if successRotation == nil || successRotation.NextToken == nil {
		t.Fatal("成功轮换必须返回新令牌")
	}

	if successRotation.NextToken.RotatedFromTokenID == nil ||
		*successRotation.NextToken.RotatedFromTokenID != token.ID {

		t.Fatal("新令牌的父令牌编号不正确")
	}

	if !bytes.Equal(successRotation.NextToken.TokenHash, nextHash) {
		t.Fatal("新令牌摘要与传入不一致")
	}

	if successRotation.PreviousToken.UsedAt == nil {
		t.Fatal("成功轮换后旧令牌必须带使用时间")
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	); count != 2 {
		t.Fatalf("成功轮换后应有两枚令牌记录，实际 %d 枚", count)
	}

	if count := countAuthSessionUnusedTokens(t, pool, session.ID); count != 1 {
		t.Fatalf("成功轮换后应恰好一枚未使用令牌，实际 %d 枚", count)
	}

	if count := countAuthSessionUnusedTokens(t, pool, otherSession.ID); count != 1 {
		t.Fatalf("另一条会话仍应只有一枚未使用令牌，实际 %d 枚", count)
	}
}

// TestAuthSessionRepository_DatabaseFailureNotDisguised 验证故障不伪装成未找到。
func TestAuthSessionRepository_DatabaseFailureNotDisguised(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	session, _, currentHash := createAuthSessionForRepository(t, repo, userID, "repo-failure", 3600)

	canceledContext, cancel := context.WithCancel(ctx)
	cancel()

	if _, _, err := repo.CreateSession(
		canceledContext,
		CreateAuthSessionParams{
			UserID:           userID,
			CSRFTokenHash:    authSessionHash("repo-failure-csrf"),
			RefreshTokenHash: authSessionHash("repo-failure-refresh"),
			TTLSeconds:       3600,
		},
	); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应建会话成功")
	}

	if _, err := repo.GetSessionForAuth(canceledContext, userID, session.ID); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应查询成功")
	}

	if _, err := repo.GetRefreshTokenByHash(canceledContext, currentHash); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应按摘要查询成功")
	}

	if _, err := repo.RotateRefreshToken(
		canceledContext,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    authSessionHash("repo-failure-next"),
		},
	); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应轮换成功")
	}

	if _, err := repo.RevokeSession(canceledContext, userID, session.ID); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应撤销成功")
	}

	if _, err := repo.RevokeAllSessions(canceledContext, userID); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("上下文已取消时不应全部撤销成功")
	}

	// 连接池已关闭：连接失败同样不能被伪装成“令牌不存在”。
	closedPool := setupTestDB(t)
	closedRepo := NewAuthSessionRepository(closedPool)
	closedPool.Close()

	if _, err := closedRepo.GetRefreshTokenByHash(ctx, currentHash); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("连接池已关闭时不应查询成功")
	}

	if _, err := closedRepo.GetSessionForAuth(ctx, userID, session.ID); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("连接池已关闭时不应查询成功")
	}

	if _, err := closedRepo.RevokeAllSessions(ctx, userID); err != nil {
		requireAuthSessionRepositoryRawError(t, err)
	} else {
		t.Fatal("连接池已关闭时不应撤销成功")
	}
}

// TestAuthSessionRepository_RevokeSession 验证按所有权撤销与重复撤销的幂等。
func TestAuthSessionRepository_RevokeSession(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)
	currentSession, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-revoke-current", 3600)
	otherSession, _, _ := createAuthSessionForRepository(t, repo, userID, "repo-revoke-other", 3600)

	otherUserID := createAuthSessionRepositoryUser(t, pool)
	foreignSession, _, _ := createAuthSessionForRepository(t, repo, otherUserID, "repo-revoke-foreign", 3600)

	revoked, err := repo.RevokeSession(ctx, userID, currentSession.ID)

	if err != nil {
		t.Fatalf("撤销当前设备失败：%v", err)
	}

	if revoked.ID != currentSession.ID || revoked.RevokedAt == nil {
		t.Fatalf("撤销结果不正确：%+v", revoked)
	}

	if revoked.RevokedAt.Before(revoked.CreatedAt) {
		t.Fatal("撤销时间不能早于会话创建时间")
	}

	// 其他设备仍然有效。
	otherPrincipal, err := repo.GetSessionForAuth(ctx, userID, otherSession.ID)

	if err != nil {
		t.Fatalf("查询另一台设备失败：%v", err)
	}

	if otherPrincipal.Session.RevokedAt != nil {
		t.Fatal("撤销当前设备不应影响同一用户的其他设备")
	}

	// 重复撤销：返回已经撤销的那一行，原撤销时间不变。
	repeated, err := repo.RevokeSession(ctx, userID, currentSession.ID)

	if err != nil {
		t.Fatalf("重复撤销不应报错：%v", err)
	}

	if repeated.RevokedAt == nil {
		t.Fatal("重复撤销必须返回已撤销的那一行")
	}

	requireAuthSessionTimeEqual(
		t,
		"重复撤销的撤销时间",
		*repeated.RevokedAt,
		*revoked.RevokedAt,
	)

	// 跨用户撤销：未找到，且目标行不被修改。
	if _, err := repo.RevokeSession(ctx, otherUserID, currentSession.ID); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("跨用户撤销应返回未找到，实际为 %v", err)
	}

	requireAuthSessionTimeEqual(
		t,
		"跨用户撤销后的撤销时间",
		*readAuthSessionRevokedAt(t, pool, currentSession.ID),
		*revoked.RevokedAt,
	)

	if _, err := repo.RevokeSession(ctx, userID, foreignSession.ID); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("撤销他人会话应返回未找到，实际为 %v", err)
	}

	if readAuthSessionRevokedAt(t, pool, foreignSession.ID) != nil {
		t.Fatal("撤销他人会话的请求不应修改目标行")
	}

	if _, err := repo.RevokeSession(
		ctx,
		userID,
		"11111111-1111-4111-8111-111111111111",
	); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("撤销不存在的会话应返回未找到，实际为 %v", err)
	}

	if _, err := repo.RevokeSession(ctx, userID, "not-a-uuid"); !errors.Is(err, ErrAuthSessionNotFound) {
		t.Fatalf("会话编号格式非法应返回未找到，实际为 %v", err)
	}
}

// TestAuthSessionRepository_RevokeAllSessions 验证全部撤销的范围与幂等。
func TestAuthSessionRepository_RevokeAllSessions(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)

	sessionIDs := make([]string, 0, 3)

	for index := 0; index < 3; index++ {
		session, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			fmt.Sprintf("repo-revoke-all-%d", index),
			3600,
		)

		sessionIDs = append(sessionIDs, session.ID)
	}

	otherUserID := createAuthSessionRepositoryUser(t, pool)
	foreignSession, _, _ := createAuthSessionForRepository(t, repo, otherUserID, "repo-revoke-all-foreign", 3600)

	revokedCount, err := repo.RevokeAllSessions(ctx, userID)

	if err != nil {
		t.Fatalf("全部撤销失败：%v", err)
	}

	if revokedCount != 3 {
		t.Fatalf("全部撤销应影响 3 条会话，实际 %d 条", revokedCount)
	}

	firstRevokedAt := make(map[string]time.Time, len(sessionIDs))

	for _, sessionID := range sessionIDs {
		revokedAt := readAuthSessionRevokedAt(t, pool, sessionID)

		if revokedAt == nil {
			t.Fatalf("会话 %s 应已被撤销", sessionID)
		}

		firstRevokedAt[sessionID] = *revokedAt
	}

	if readAuthSessionRevokedAt(t, pool, foreignSession.ID) != nil {
		t.Fatal("全部撤销不应影响其他用户的会话")
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM auth_sessions
		WHERE user_id = $1
		  AND revoked_at IS NULL
		`,
		userID,
	); count != 0 {
		t.Fatalf("全部撤销后不应残留未撤销会话，实际 %d 条", count)
	}

	// 重复执行：影响 0 行也算成功，且原撤销时间不变。
	repeatedCount, err := repo.RevokeAllSessions(ctx, userID)

	if err != nil {
		t.Fatalf("重复全部撤销不应报错：%v", err)
	}

	if repeatedCount != 0 {
		t.Fatalf("重复全部撤销应影响 0 条，实际 %d 条", repeatedCount)
	}

	for _, sessionID := range sessionIDs {
		requireAuthSessionTimeEqual(
			t,
			"重复全部撤销后的撤销时间",
			*readAuthSessionRevokedAt(t, pool, sessionID),
			firstRevokedAt[sessionID],
		)
	}

	// 其他用户不受影响，仍可被单独全部撤销。
	foreignCount, err := repo.RevokeAllSessions(ctx, otherUserID)

	if err != nil {
		t.Fatalf("撤销其他用户会话失败：%v", err)
	}

	if foreignCount != 1 {
		t.Fatalf("其他用户应撤销 1 条会话，实际 %d 条", foreignCount)
	}

	// 非法用户编号：名下没有会话，撤销 0 条即为成功。
	malformedCount, err := repo.RevokeAllSessions(ctx, "not-a-uuid")

	if err != nil {
		t.Fatalf("非法用户编号不应报错：%v", err)
	}

	if malformedCount != 0 {
		t.Fatalf("非法用户编号应影响 0 条，实际 %d 条", malformedCount)
	}

	// 没有任何会话的用户同样成功。
	emptyUserID := createAuthSessionRepositoryUser(t, pool)

	emptyCount, err := repo.RevokeAllSessions(ctx, emptyUserID)

	if err != nil {
		t.Fatalf("无会话用户不应报错：%v", err)
	}

	if emptyCount != 0 {
		t.Fatalf("无会话用户应影响 0 条，实际 %d 条", emptyCount)
	}
}

// TestAuthSessionRepository_RotateRefreshTokenConcurrent 验证同一旧令牌只有一个赢家。
func TestAuthSessionRepository_RotateRefreshTokenConcurrent(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	for round := 1; round <= 3; round++ {
		userID := createAuthSessionRepositoryUser(t, pool)
		session, token, currentHash := createAuthSessionForRepository(
			t,
			repo,
			userID,
			fmt.Sprintf("repo-concurrent-%d", round),
			3600,
		)

		// 测试自己先握住会话行锁，保证两个请求都会停在锁等待上。
		lockTx, err := pool.Begin(ctx)

		if err != nil {
			t.Fatalf("第 %d 轮开启锁事务失败：%v", round, err)
		}

		var lockedSessionID string

		err = lockTx.QueryRow(
			ctx,
			`SELECT id::text FROM auth_sessions WHERE id = $1 FOR UPDATE`,
			session.ID,
		).Scan(
			&lockedSessionID,
		)

		if err != nil {
			t.Fatalf("第 %d 轮锁定会话行失败：%v", round, err)
		}

		nextHashes := [][]byte{
			authSessionHash(fmt.Sprintf("repo-concurrent-next-a-%d", round)),
			authSessionHash(fmt.Sprintf("repo-concurrent-next-b-%d", round)),
		}

		outcomes := make(chan authSessionRotateOutcome, len(nextHashes))
		release := make(chan struct{})
		var waitGroup sync.WaitGroup

		for _, nextHash := range nextHashes {
			waitGroup.Add(1)

			go func(nextHash []byte) {
				defer waitGroup.Done()

				<-release

				rotation, err := repo.RotateRefreshToken(
					ctx,
					RotateAuthRefreshTokenParams{
						CurrentTokenHash: currentHash,
						NextTokenHash:    nextHash,
					},
				)

				outcomes <- authSessionRotateOutcome{
					rotation: rotation,
					err:      err,
					nextHash: nextHash,
				}
			}(nextHash)
		}

		close(release)

		waitForAuthSessionLockWaiters(t, pool, 2)

		if err := lockTx.Rollback(ctx); err != nil {
			t.Fatalf("第 %d 轮释放会话行锁失败：%v", round, err)
		}

		waitGroup.Wait()
		close(outcomes)

		var winner *authSessionRotateOutcome
		loserCount := 0

		for outcome := range outcomes {
			switch {
			case outcome.err == nil && winner == nil:
				copied := outcome
				winner = &copied

			case errors.Is(outcome.err, ErrAuthRefreshTokenUsed):
				loserCount++

				if outcome.rotation == nil || outcome.rotation.NextToken != nil {
					t.Fatalf("第 %d 轮：失败方应带事实且不带新令牌，实际 %+v", round, outcome.rotation)
				}

				if outcome.rotation.PreviousToken.UsedAt == nil {
					t.Fatalf("第 %d 轮：失败方应看到旧令牌的使用时间", round)
				}

				if outcome.rotation.Session.ID != session.ID {
					t.Fatalf("第 %d 轮：失败方返回的会话编号不正确", round)
				}

			default:
				t.Fatalf("第 %d 轮：出现预期外的结果 err=%v", round, outcome.err)
			}
		}

		if winner == nil || loserCount != 1 {
			t.Fatalf("第 %d 轮：应恰好一个成功、一个得到已使用，实际 winner=%v loser=%d", round, winner != nil, loserCount)
		}

		if count := countAuthSessionUnusedTokens(t, pool, session.ID); count != 1 {
			t.Fatalf("第 %d 轮：库里应只有一枚未使用令牌，实际 %d 枚", round, count)
		}

		if count := countAuthSessionRows(
			t,
			pool,
			`
			SELECT COUNT(*)
			FROM auth_refresh_tokens
			WHERE session_id = $1
			  AND used_at IS NULL
			  AND token_hash = $2
			`,
			session.ID,
			winner.nextHash,
		); count != 1 {
			t.Fatalf("第 %d 轮：唯一的未使用令牌必须是赢家的新令牌", round)
		}

		requireAuthSessionTimeEqual(
			t,
			"并发轮换后的会话绝对到期时间",
			readAuthSessionExpiresAt(t, pool, session.ID),
			session.ExpiresAt,
		)

		if count := countAuthSessionRows(
			t,
			pool,
			`SELECT COUNT(*) FROM auth_refresh_tokens WHERE id = $1`,
			token.ID,
		); count != 1 {
			t.Fatalf("第 %d 轮：旧令牌记录不应被删除", round)
		}
	}
}

// TestAuthSessionRepository_RotateRefreshTokenRevokeRace 验证轮换与撤销的并发安全。
func TestAuthSessionRepository_RotateRefreshTokenRevokeRace(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	// 先撤销、后轮换：撤销提交后不可能再签出新令牌。
	revokedUserID := createAuthSessionRepositoryUser(t, pool)
	revokedSession, _, revokedHash := createAuthSessionForRepository(
		t,
		repo,
		revokedUserID,
		"repo-race-revoked",
		3600,
	)

	if _, err := repo.RevokeSession(ctx, revokedUserID, revokedSession.ID); err != nil {
		t.Fatalf("撤销测试会话失败：%v", err)
	}

	afterRevoke, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: revokedHash,
			NextTokenHash:    authSessionHash("repo-race-revoked-next"),
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthSessionRevoked)

	if afterRevoke == nil || afterRevoke.NextToken != nil {
		t.Fatal("撤销后轮换必须失败且不返回新令牌")
	}

	if count := countAuthSessionUnusedTokens(t, pool, revokedSession.ID); count != 1 {
		t.Fatalf("撤销后的会话不应多出令牌，实际未使用 %d 枚", count)
	}

	if count := countAuthSessionUsableTokens(t, pool, revokedSession.ID); count != 0 {
		t.Fatal("撤销后的会话不应留下可用令牌")
	}

	// 轮换与撤销同时到达：以会话行锁串行化，任一方先拿到锁都必须安全。
	userID := createAuthSessionRepositoryUser(t, pool)
	session, _, currentHash := createAuthSessionForRepository(t, repo, userID, "repo-race-live", 3600)

	lockTx, err := pool.Begin(ctx)

	if err != nil {
		t.Fatalf("开启锁事务失败：%v", err)
	}

	var lockedSessionID string

	err = lockTx.QueryRow(
		ctx,
		`SELECT id::text FROM auth_sessions WHERE id = $1 FOR UPDATE`,
		session.ID,
	).Scan(
		&lockedSessionID,
	)

	if err != nil {
		t.Fatalf("锁定会话行失败：%v", err)
	}

	nextHash := authSessionHash("repo-race-live-next")
	rotateOutcomes := make(chan authSessionRotateOutcome, 1)
	revokeOutcomes := make(chan authSessionRevokeOutcome, 1)
	release := make(chan struct{})
	var waitGroup sync.WaitGroup

	waitGroup.Add(1)

	go func() {
		defer waitGroup.Done()

		<-release

		rotation, err := repo.RotateRefreshToken(
			ctx,
			RotateAuthRefreshTokenParams{
				CurrentTokenHash: currentHash,
				NextTokenHash:    nextHash,
			},
		)

		rotateOutcomes <- authSessionRotateOutcome{
			rotation: rotation,
			err:      err,
			nextHash: nextHash,
		}
	}()

	waitGroup.Add(1)

	go func() {
		defer waitGroup.Done()

		<-release

		revoked, err := repo.RevokeSession(ctx, userID, session.ID)

		revokeOutcomes <- authSessionRevokeOutcome{
			session: revoked,
			err:     err,
		}
	}()

	close(release)

	waitForAuthSessionLockWaiters(t, pool, 2)

	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("释放会话行锁失败：%v", err)
	}

	waitGroup.Wait()
	close(rotateOutcomes)
	close(revokeOutcomes)

	rotationOutcome := <-rotateOutcomes
	revokeOutcome := <-revokeOutcomes

	if revokeOutcome.err != nil {
		t.Fatalf("并发撤销失败：%v", revokeOutcome.err)
	}

	if revokeOutcome.session == nil || revokeOutcome.session.RevokedAt == nil {
		t.Fatal("并发撤销必须最终撤销会话")
	}

	switch {
	case rotationOutcome.err == nil:
		// 轮换先拿到锁：新令牌属于随后被撤销的会话，因此不可用。
		if rotationOutcome.rotation == nil || rotationOutcome.rotation.NextToken == nil {
			t.Fatal("成功的并发轮换应返回新令牌")
		}

	case errors.Is(rotationOutcome.err, ErrAuthSessionRevoked):
		if rotationOutcome.rotation != nil && rotationOutcome.rotation.NextToken != nil {
			t.Fatal("被撤销拒绝的轮换不应返回新令牌")
		}

	default:
		t.Fatalf("并发轮换出现预期外的结果：%v", rotationOutcome.err)
	}

	// 不论谁先拿到锁，最终都不能留下可用的会话。
	if count := countAuthSessionUsableTokens(t, pool, session.ID); count != 0 {
		t.Fatalf("并发撤销提交后不应留下可用令牌，实际 %d 枚", count)
	}

	if readAuthSessionRevokedAt(t, pool, session.ID) == nil {
		t.Fatal("并发撤销提交后会话必须处于撤销状态")
	}

	requireAuthSessionTimeEqual(
		t,
		"并发撤销后的会话绝对到期时间",
		readAuthSessionExpiresAt(t, pool, session.ID),
		session.ExpiresAt,
	)

	// 撤销后再用当前令牌轮换，必须被拒绝且不产生新令牌。
	afterRaceCount := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	)

	postRaceRotation, err := repo.RotateRefreshToken(
		ctx,
		RotateAuthRefreshTokenParams{
			CurrentTokenHash: currentHash,
			NextTokenHash:    authSessionHash("repo-race-live-post"),
		},
	)

	requireAuthSessionRepositoryError(t, err, ErrAuthSessionRevoked)

	if postRaceRotation != nil && postRaceRotation.NextToken != nil {
		t.Fatal("撤销后的轮换不应返回新令牌")
	}

	if count := countAuthSessionRows(
		t,
		pool,
		`SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1`,
		session.ID,
	); count != afterRaceCount {
		t.Fatalf("撤销后的轮换不应新增令牌：预期 %d 枚，实际 %d 枚", afterRaceCount, count)
	}
}

// TestAuthSessionRepository_ChangePassword 验证改密与撤销全部会话落在同一笔事务里。
func TestAuthSessionRepository_ChangePassword(
	t *testing.T,
) {

	t.Run("成功改密会更新哈希、推进更新时间并撤销该用户全部会话", func(t *testing.T) {
		pool, repo := setupAuthSessionRepository(t)
		ctx := context.Background()

		userID := createAuthSessionRepositoryUser(t, pool)

		firstSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-first",
			3600,
		)

		secondSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-second",
			3600,
		)

		expectedHash := readUserPasswordHash(t, pool, userID)
		updatedAtBefore := readUserUpdatedAt(t, pool, userID)

		const newPasswordHash = "g8_changed_password_hash"

		revoked, err := repo.ChangePasswordAndRevokeAllSessions(
			ctx,
			ChangePasswordParams{
				UserID:               userID,
				ExpectedPasswordHash: expectedHash,
				NewPasswordHash:      newPasswordHash,
			},
		)

		if err != nil {
			t.Fatalf("改密事务失败：%v", err)
		}

		if revoked != 2 {
			t.Fatalf("应撤销两条会话，实际 %d 条", revoked)
		}

		if got := readUserPasswordHash(t, pool, userID); got != newPasswordHash {
			t.Fatalf("密码哈希未更新：预期 %q，实际 %q", newPasswordHash, got)
		}

		updatedAtAfter := readUserUpdatedAt(t, pool, userID)

		if !updatedAtAfter.After(updatedAtBefore) {
			t.Fatalf("更新时间未推进：改密前 %v，改密后 %v", updatedAtBefore, updatedAtAfter)
		}

		for _, session := range []*model.AuthSession{firstSession, secondSession} {
			if revokedAt := readAuthSessionRevokedAt(t, pool, session.ID); revokedAt == nil {
				t.Fatalf("会话 %s 应带撤销时间", session.ID)
			}
		}

		if count := countAuthSessionUnrevokedForUser(t, pool, userID); count != 0 {
			t.Fatalf("改密后不应留下未撤销会话，实际 %d 条", count)
		}
	})

	t.Run("已撤销会话的时间不被改写且其他用户不受影响", func(t *testing.T) {
		pool, repo := setupAuthSessionRepository(t)
		ctx := context.Background()

		userID := createAuthSessionRepositoryUser(t, pool)
		otherUserID := createAuthSessionRepositoryUser(t, pool)

		revokedSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-already-revoked",
			3600,
		)

		liveSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-live",
			3600,
		)

		otherSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			otherUserID,
			"repo-change-other-user",
			3600,
		)

		if _, err := repo.RevokeSession(ctx, userID, revokedSession.ID); err != nil {
			t.Fatalf("预先撤销会话失败：%v", err)
		}

		alreadyRevokedAt := readAuthSessionRevokedAt(t, pool, revokedSession.ID)

		if alreadyRevokedAt == nil {
			t.Fatal("预先撤销的会话应带撤销时间")
		}

		otherHashBefore := readUserPasswordHash(t, pool, otherUserID)

		revoked, err := repo.ChangePasswordAndRevokeAllSessions(
			ctx,
			ChangePasswordParams{
				UserID:               userID,
				ExpectedPasswordHash: readUserPasswordHash(t, pool, userID),
				NewPasswordHash:      "g8_other_case_password_hash",
			},
		)

		if err != nil {
			t.Fatalf("改密事务失败：%v", err)
		}

		if revoked != 1 {
			t.Fatalf("本次应只新撤销一条会话，实际 %d 条", revoked)
		}

		revokedAtAfter := readAuthSessionRevokedAt(t, pool, revokedSession.ID)

		if revokedAtAfter == nil ||
			!revokedAtAfter.Equal(*alreadyRevokedAt) {

			t.Fatalf("已撤销会话的撤销时间被改写：原为 %v，现为 %v", alreadyRevokedAt, revokedAtAfter)
		}

		if got := readAuthSessionRevokedAt(t, pool, liveSession.ID); got == nil {
			t.Fatal("该用户仍然有效的会话应被撤销")
		}

		if got := readUserPasswordHash(t, pool, otherUserID); got != otherHashBefore {
			t.Fatal("其他用户的密码哈希不应变化")
		}

		if got := readAuthSessionRevokedAt(t, pool, otherSession.ID); got != nil {
			t.Fatal("其他用户的会话不应被撤销")
		}
	})

	t.Run("用户不存在或编号非法返回未找到且不影响其他用户", func(t *testing.T) {
		pool, repo := setupAuthSessionRepository(t)
		ctx := context.Background()

		userID := createAuthSessionRepositoryUser(t, pool)

		session, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-missing-user",
			3600,
		)

		hashBefore := readUserPasswordHash(t, pool, userID)

		cases := []struct {
			name   string
			userID string
		}{
			{
				name:   "编号合法但用户不存在",
				userID: "00000000-0000-0000-0000-000000000000",
			},
			{
				name:   "编号不是合法 UUID",
				userID: "not-a-uuid",
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				revoked, err := repo.ChangePasswordAndRevokeAllSessions(
					ctx,
					ChangePasswordParams{
						UserID:               testCase.userID,
						ExpectedPasswordHash: hashBefore,
						NewPasswordHash:      "g8_missing_user_password_hash",
					},
				)

				requireAuthSessionRepositoryError(t, err, ErrUserNotFound)

				if revoked != 0 {
					t.Fatalf("未找到用户时不应撤销任何会话，实际 %d 条", revoked)
				}
			})
		}

		if got := readUserPasswordHash(t, pool, userID); got != hashBefore {
			t.Fatal("其他用户的密码哈希不应变化")
		}

		if got := readAuthSessionRevokedAt(t, pool, session.ID); got != nil {
			t.Fatal("其他用户的会话不应被撤销")
		}
	})

	t.Run("用户被禁用不更新密码也不撤销会话", func(t *testing.T) {
		pool, repo := setupAuthSessionRepository(t)
		ctx := context.Background()

		userID := createAuthSessionRepositoryUser(t, pool)

		session, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-disabled-user",
			3600,
		)

		setAuthSessionUserStatus(
			t,
			pool,
			userID,
			model.UserStatusDisabled,
		)

		hashBefore := readUserPasswordHash(t, pool, userID)

		revoked, err := repo.ChangePasswordAndRevokeAllSessions(
			ctx,
			ChangePasswordParams{
				UserID:               userID,
				ExpectedPasswordHash: hashBefore,
				NewPasswordHash:      "g8_disabled_user_password_hash",
			},
		)

		requireAuthSessionRepositoryError(
			t,
			err,
			ErrAuthSessionUserDisabled,
		)

		if revoked != 0 {
			t.Fatalf("禁用用户不应撤销任何会话，实际 %d 条", revoked)
		}

		if got := readUserPasswordHash(t, pool, userID); got != hashBefore {
			t.Fatal("禁用用户的密码哈希不应变化")
		}

		if got := readAuthSessionRevokedAt(t, pool, session.ID); got != nil {
			t.Fatal("禁用用户的会话不应被撤销")
		}
	})

	t.Run("预期旧哈希不匹配返回并发冲突且不落库", func(t *testing.T) {
		pool, repo := setupAuthSessionRepository(t)
		ctx := context.Background()

		userID := createAuthSessionRepositoryUser(t, pool)

		firstSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-stale-first",
			3600,
		)

		secondSession, _, _ := createAuthSessionForRepository(
			t,
			repo,
			userID,
			"repo-change-stale-second",
			3600,
		)

		hashBefore := readUserPasswordHash(t, pool, userID)
		updatedAtBefore := readUserUpdatedAt(t, pool, userID)

		revoked, err := repo.ChangePasswordAndRevokeAllSessions(
			ctx,
			ChangePasswordParams{
				UserID:               userID,
				ExpectedPasswordHash: "g8_stale_expected_password_hash",
				NewPasswordHash:      "g8_stale_case_new_password_hash",
			},
		)

		requireAuthSessionRepositoryError(
			t,
			err,
			ErrAuthSessionPasswordConflict,
		)

		if revoked != 0 {
			t.Fatalf("并发冲突不应撤销任何会话，实际 %d 条", revoked)
		}

		if got := readUserPasswordHash(t, pool, userID); got != hashBefore {
			t.Fatal("并发冲突不应改动密码哈希")
		}

		if got := readUserUpdatedAt(t, pool, userID); !got.Equal(updatedAtBefore) {
			t.Fatalf("并发冲突不应改动更新时间：原为 %v，现为 %v", updatedAtBefore, got)
		}

		for _, session := range []*model.AuthSession{firstSession, secondSession} {
			if revokedAt := readAuthSessionRevokedAt(t, pool, session.ID); revokedAt != nil {
				t.Fatalf("并发冲突不应撤销会话 %s", session.ID)
			}
		}
	})
}

// TestAuthSessionRepository_ConcurrentPasswordChange 验证两个并发改密请求恰好一个提交。
//
// 预期旧哈希就是并发控制的乐观令牌：测试先握住 users 行锁，让两个请求都停在锁等待上，
// 再释放。先取得锁的那笔事务提交后哈希已变，后到者必须得到并发冲突，而不是用事务外
// 那次已经过期的校验结果覆盖新密码。
func TestAuthSessionRepository_ConcurrentPasswordChange(
	t *testing.T,
) {

	pool, repo := setupAuthSessionRepository(t)
	ctx := context.Background()

	userID := createAuthSessionRepositoryUser(t, pool)

	firstSession, _, _ := createAuthSessionForRepository(
		t,
		repo,
		userID,
		"repo-concurrent-change-first",
		3600,
	)

	secondSession, _, _ := createAuthSessionForRepository(
		t,
		repo,
		userID,
		"repo-concurrent-change-second",
		3600,
	)

	expectedHash := readUserPasswordHash(t, pool, userID)

	newHashes := []string{
		"g8_concurrent_new_password_hash_a",
		"g8_concurrent_new_password_hash_b",
	}

	lockTx, err := pool.Begin(ctx)

	if err != nil {
		t.Fatalf("开启锁事务失败：%v", err)
	}

	var lockedUserID string

	err = lockTx.QueryRow(
		ctx,
		`SELECT id::text FROM users WHERE id = $1 FOR UPDATE`,
		userID,
	).Scan(
		&lockedUserID,
	)

	if err != nil {
		t.Fatalf("锁定用户行失败：%v", err)
	}

	if lockedUserID != userID {
		t.Fatalf("锁定的用户不是目标用户：预期 %s，实际 %s", userID, lockedUserID)
	}

	type authSessionPasswordChangeOutcome struct {
		newHash string
		revoked int64
		err     error
	}

	outcomes := make(
		chan authSessionPasswordChangeOutcome,
		len(newHashes),
	)

	release := make(chan struct{})

	var waitGroup sync.WaitGroup

	for _, newHash := range newHashes {
		waitGroup.Add(1)

		go func(newHash string) {
			defer waitGroup.Done()

			<-release

			revoked, err := repo.ChangePasswordAndRevokeAllSessions(
				ctx,
				ChangePasswordParams{
					UserID:               userID,
					ExpectedPasswordHash: expectedHash,
					NewPasswordHash:      newHash,
				},
			)

			outcomes <- authSessionPasswordChangeOutcome{
				newHash: newHash,
				revoked: revoked,
				err:     err,
			}
		}(newHash)
	}

	close(release)

	waitForAuthSessionUserLockWaiters(t, pool, 2)

	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("释放用户行锁失败：%v", err)
	}

	waitGroup.Wait()
	close(outcomes)

	var winner *authSessionPasswordChangeOutcome

	conflictCount := 0

	for outcome := range outcomes {
		switch {
		case outcome.err == nil && winner == nil:
			copied := outcome
			winner = &copied

		case errors.Is(outcome.err, ErrAuthSessionPasswordConflict):
			conflictCount++

			if outcome.revoked != 0 {
				t.Fatalf("冲突方不应撤销会话，实际 %d 条", outcome.revoked)
			}

		default:
			t.Fatalf(
				"意料之外的改密结果：错误 %v，撤销 %d 条",
				outcome.err,
				outcome.revoked,
			)
		}
	}

	if winner == nil {
		t.Fatal("两个并发改密请求应恰好有一个成功")
	}

	if conflictCount != 1 {
		t.Fatalf("应恰好有一个请求得到并发冲突，实际 %d 个", conflictCount)
	}

	if winner.revoked != 2 {
		t.Fatalf("成功方应撤销两条会话，实际 %d 条", winner.revoked)
	}

	if got := readUserPasswordHash(t, pool, userID); got != winner.newHash {
		t.Fatalf("最终密码哈希应来自成功方 %q，实际 %q", winner.newHash, got)
	}

	for _, session := range []*model.AuthSession{firstSession, secondSession} {
		if revokedAt := readAuthSessionRevokedAt(t, pool, session.ID); revokedAt == nil {
			t.Fatalf("会话 %s 应带撤销时间", session.ID)
		}
	}
}

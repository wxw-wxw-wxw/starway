package repository

import (
	"bytes"         // 比较轮换后仍保存在库里的旧令牌哈希。
	"context"       // 提供数据库操作需要的上下文。
	"crypto/sha256" // 生成 32 字节的摘要，模拟 CSRF 与刷新令牌哈希。
	"errors"        // 判断约束冲突对应的错误类型。
	"fmt"           // 生成唯一的测试用户名。
	"os"            // 读取迁移文件验证 Up/Down 语句。
	"reflect"       // 检查模型字段与列一一对应。
	"slices"        // 比较表结构列名集合。
	"strings"       // 定位 goose 标记。
	"testing"       // 提供 Go 单元测试能力。
	"time"          // 构造时间字段与轮换记录测试数据。

	"github.com/jackc/pgx/v5"        // 使用 PostgreSQL 事务并执行迁移语句。
	"github.com/jackc/pgx/v5/pgconn" // 检查 PostgreSQL 返回的约束错误码和名称。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的认证会话结构。
)

const (
	authSessionMigrationPath = "../../migrations/20260917010000_create_auth_sessions.sql"

	// authSessionSchemaCheckSchema 是验证迁移与约束时使用的独立 schema。
	authSessionSchemaCheckSchema = "auth_session_schema_check"

	// 同会话“最多一枚未使用令牌”的部分唯一索引名。
	authSessionCurrentTokenIndex = "idx_auth_refresh_tokens_session_current_unique"

	// 一枚旧令牌“最多一个后继”的部分唯一索引名。
	authSessionRotatedFromIndex = "idx_auth_refresh_tokens_rotated_from_unique"

	// 约束父子令牌属于同一会话的复合外键名。
	authSessionRotatedFromForeignKey = "auth_refresh_tokens_rotated_from_fkey"

	// 约束外键使用的空 UUID，用来触发“引用的行不存在”。
	authSessionMissingUUID = "00000000-0000-0000-0000-000000000000"
)

// TestAuthSessionSchema_MigrationUpDownUp 验证迁移可以反复升降级，
// 且升降级只作用于本次新建的对象。
func TestAuthSessionSchema_MigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	up, down := readAuthSessionMigrationStatements(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	identifier := pgx.Identifier{authSessionSchemaCheckSchema}.Sanitize()

	if _, err := tx.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(
		ctx,
		"SET LOCAL search_path TO "+identifier+", public",
	); err != nil {
		t.Fatal(err)
	}

	// 公共 schema 里的同名表在升降级前后必须保持原样：Down 只删除本次新建对象。
	publicBefore := authSessionPublicTableState(t, ctx, tx)

	apply := func(step string, statements string) {
		t.Helper()

		// 迁移文件包含多条语句，必须使用简单查询协议。
		if _, err := tx.Exec(
			ctx,
			statements,
			pgx.QueryExecModeSimpleProtocol,
		); err != nil {
			t.Fatalf("%s 执行失败：%v", step, err)
		}
	}

	apply("首次 Up", up)
	assertAuthSessionTableExists(t, ctx, tx, "auth_sessions", true)
	assertAuthSessionTableExists(t, ctx, tx, "auth_refresh_tokens", true)

	apply("Down", down)
	assertAuthSessionTableExists(t, ctx, tx, "auth_sessions", false)
	assertAuthSessionTableExists(t, ctx, tx, "auth_refresh_tokens", false)

	apply("再次 Up", up)
	assertAuthSessionTableExists(t, ctx, tx, "auth_sessions", true)
	assertAuthSessionTableExists(t, ctx, tx, "auth_refresh_tokens", true)

	// 第二次 Up 建出的表必须可写，且默认值与可空列仍然生效。
	userID := insertAuthSessionSchemaUser(t, ctx, tx)

	now := time.Now().UTC()

	var (
		sessionID string
		csrfHash  []byte
		createdAt time.Time
		revokedAt *time.Time
	)

	err = tx.QueryRow(
		ctx,
		`
		INSERT INTO auth_sessions (
			user_id,
			csrf_token_hash,
			expires_at
		)
		VALUES ($1, $2, $3)
		RETURNING id::text, csrf_token_hash, created_at, revoked_at
		`,
		userID,
		authSessionHash("csrf"),
		now.Add(7*24*time.Hour),
	).Scan(
		&sessionID,
		&csrfHash,
		&createdAt,
		&revokedAt,
	)
	if err != nil {
		t.Fatalf("再次 Up 之后写入认证会话失败：%v", err)
	}

	if sessionID == "" {
		t.Fatal("再次 Up 之后会话编号没有生成")
	}

	if len(csrfHash) != 32 {
		t.Fatalf("CSRF 摘要长度应为 32 字节，实际 %d", len(csrfHash))
	}

	if createdAt.IsZero() {
		t.Fatal("created_at 默认值没有生效")
	}

	if revokedAt != nil {
		t.Fatal("新会话不应带有撤销时间")
	}

	if publicAfter := authSessionPublicTableState(t, ctx, tx); publicAfter != publicBefore {
		t.Fatalf(
			"公共 schema 在升降级中发生变化：%q -> %q",
			publicBefore,
			publicAfter,
		)
	}
}

// TestAuthSessionSchema_Constraints 验证多设备会话、轮换历史与各条检查约束。
func TestAuthSessionSchema_Constraints(t *testing.T) {
	ctx, tx, userID := openAuthSessionSchema(t)

	now := time.Now().UTC()

	// 多设备并行登录：同一用户的两条会话都必须成功。
	firstSessionID := insertAuthSession(
		t,
		ctx,
		tx,
		authSessionSchemaRow(now, userID),
	)
	secondSessionID := insertAuthSession(
		t,
		ctx,
		tx,
		authSessionSchemaRow(now, userID),
	)
	if firstSessionID == secondSessionID {
		t.Fatal("同一用户的两条会话编号不应相同")
	}

	// 轮换：首枚令牌父为空，旧令牌标记已使用，后继指向旧令牌。
	parentTokenID := insertAuthRefreshToken(
		t,
		ctx,
		tx,
		authRefreshTokenSchemaRow(now, firstSessionID, "token-a"),
	)
	insertAuthRefreshTokenSuccessor(
		t,
		ctx,
		tx,
		firstSessionID,
		parentTokenID,
		now,
		"token-b",
	)

	// 旧令牌记录不被覆盖：哈希与使用时间仍然可以查询。
	var (
		storedHash []byte
		usedAt     *time.Time
	)

	err := tx.QueryRow(
		ctx,
		`
		SELECT token_hash, used_at
		FROM auth_refresh_tokens
		WHERE id = $1
		`,
		parentTokenID,
	).Scan(&storedHash, &usedAt)
	if err != nil {
		t.Fatalf("读取轮换后的旧令牌失败：%v", err)
	}

	if !bytes.Equal(storedHash, authSessionHash("token-a")) {
		t.Fatal("旧令牌哈希在轮换后被改写")
	}

	if usedAt == nil {
		t.Fatal("旧令牌应在轮换后标记已使用")
	}

	// 同会话第二枚未使用令牌被拒绝。
	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(
			t,
			ctx,
			tx,
			authRefreshTokenSchemaRow(now, firstSessionID, "token-c"),
		),
		authSessionCurrentTokenIndex,
	)

	// 同一父令牌产生两个后继被拒绝。
	//
	// 第二次分叉写成已使用的令牌：否则同一会话“最多一枚未使用令牌”的索引
	// 也会命中，命中原因就不唯一了。
	forkParentID := insertAuthRefreshToken(
		t,
		ctx,
		tx,
		authRefreshTokenSchemaRow(now, secondSessionID, "token-g"),
	)
	insertAuthRefreshTokenSuccessor(
		t,
		ctx,
		tx,
		secondSessionID,
		forkParentID,
		now,
		"token-h",
	)

	duplicateSuccessor := authRefreshTokenSchemaRow(
		now,
		secondSessionID,
		"token-i",
	)
	duplicateSuccessor.rotatedFromTokenID = forkParentID
	duplicateSuccessor.usedAt = now

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, duplicateSuccessor),
		authSessionRotatedFromIndex,
	)

	// CSRF 摘要不是 32 字节被拒绝。
	shortCSRF := authSessionSchemaRow(now, userID)
	shortCSRF.csrfHash = authSessionHash("csrf")[:31]

	requireAuthSessionViolation(
		t,
		insertAuthSessionError(t, ctx, tx, shortCSRF),
		"auth_sessions_csrf_token_hash_check",
	)

	// 过期时间不晚于创建时间被拒绝。
	notLater := authSessionSchemaRow(now, userID)
	notLater.expiresAt = now

	requireAuthSessionViolation(
		t,
		insertAuthSessionError(t, ctx, tx, notLater),
		"auth_sessions_expires_at_check",
	)

	// 撤销时间早于创建时间被拒绝。
	earlyRevoke := authSessionSchemaRow(now, userID)
	earlyRevoke.revokedAt = now.Add(-time.Second)

	requireAuthSessionViolation(
		t,
		insertAuthSessionError(t, ctx, tx, earlyRevoke),
		"auth_sessions_revoked_at_check",
	)

	// 重复令牌哈希被拒绝：写入第二会话的已使用令牌，避免同时触发当前令牌索引。
	duplicateHash := authRefreshTokenSchemaRow(now, secondSessionID, "token-a")
	duplicateHash.issuedAt = now.Add(-time.Hour)
	duplicateHash.usedAt = now.Add(-time.Minute)

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, duplicateHash),
		"auth_refresh_tokens_token_hash_key",
	)

	// 令牌哈希不是 32 字节被拒绝：同样写成已使用令牌，让命中原因只剩长度检查。
	shortToken := authRefreshTokenSchemaRow(now, secondSessionID, "token-e")
	shortToken.tokenHash = authSessionHash("token-e")[:16]
	shortToken.usedAt = now

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, shortToken),
		"auth_refresh_tokens_token_hash_check",
	)

	// 使用时间早于签发时间被拒绝。
	earlyUse := authRefreshTokenSchemaRow(now, secondSessionID, "token-f")
	earlyUse.usedAt = now.Add(-time.Second)

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, earlyUse),
		"auth_refresh_tokens_used_at_check",
	)
}

// TestAuthSessionSchema_ForeignKeys 验证外键拒绝与级联删除。
func TestAuthSessionSchema_ForeignKeys(t *testing.T) {
	ctx, tx, userID := openAuthSessionSchema(t)

	now := time.Now().UTC()

	// 不存在的用户被外键拒绝。
	missingUser := authSessionSchemaRow(now, authSessionMissingUUID)

	requireAuthSessionViolation(
		t,
		insertAuthSessionError(t, ctx, tx, missingUser),
		"auth_sessions_user_id_fkey",
	)

	// 不存在的会话被外键拒绝。
	missingSession := authRefreshTokenSchemaRow(
		now,
		authSessionMissingUUID,
		"token-a",
	)

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, missingSession),
		"auth_refresh_tokens_session_id_fkey",
	)

	firstSessionID := insertAuthSession(
		t,
		ctx,
		tx,
		authSessionSchemaRow(now, userID),
	)
	secondSessionID := insertAuthSession(
		t,
		ctx,
		tx,
		authSessionSchemaRow(now, userID),
	)

	// 跨会话的轮换父记录被复合外键拒绝。
	parentTokenID := insertAuthRefreshToken(
		t,
		ctx,
		tx,
		authRefreshTokenSchemaRow(now, firstSessionID, "token-b"),
	)

	crossSession := authRefreshTokenSchemaRow(now, secondSessionID, "token-c")
	crossSession.rotatedFromTokenID = parentTokenID

	requireAuthSessionViolation(
		t,
		insertAuthRefreshTokenError(t, ctx, tx, crossSession),
		authSessionRotatedFromForeignKey,
	)

	// 删除会话级联清除轮换历史，自引用外键不会误拦。
	insertAuthRefreshTokenSuccessor(
		t,
		ctx,
		tx,
		firstSessionID,
		parentTokenID,
		now,
		"token-d",
	)

	if _, err := tx.Exec(
		ctx,
		"DELETE FROM auth_sessions WHERE id = $1",
		firstSessionID,
	); err != nil {
		t.Fatalf("删除会话失败：%v", err)
	}

	requireAuthSessionCount(
		t,
		ctx,
		tx,
		"SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1",
		firstSessionID,
		0,
	)

	// 删除用户级联清除会话与令牌。
	insertAuthRefreshToken(
		t,
		ctx,
		tx,
		authRefreshTokenSchemaRow(now, secondSessionID, "token-e"),
	)

	if _, err := tx.Exec(
		ctx,
		"DELETE FROM users WHERE id = $1",
		userID,
	); err != nil {
		t.Fatalf("删除用户失败：%v", err)
	}

	requireAuthSessionCount(
		t,
		ctx,
		tx,
		"SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1",
		userID,
		0,
	)

	requireAuthSessionCount(
		t,
		ctx,
		tx,
		"SELECT COUNT(*) FROM auth_refresh_tokens WHERE session_id = $1",
		secondSessionID,
		0,
	)
}

// TestAuthSessionSchema_NoPlaintextToken 验证数据库结构与 Go 模型中
// 都不存在原始令牌字段。
func TestAuthSessionSchema_NoPlaintextToken(t *testing.T) {
	ctx, tx, _ := openAuthSessionSchema(t)

	expectedColumns := map[string][]string{
		"auth_sessions": {
			"created_at",
			"csrf_token_hash",
			"expires_at",
			"id",
			"revoked_at",
			"user_id",
		},
		"auth_refresh_tokens": {
			"id",
			"issued_at",
			"rotated_from_token_id",
			"session_id",
			"token_hash",
			"used_at",
		},
	}

	for table, expected := range expectedColumns {
		var stored []string

		err := tx.QueryRow(
			ctx,
			`
			SELECT array_agg(column_name ORDER BY column_name)
			FROM information_schema.columns
			WHERE table_schema = $1
				AND table_name = $2
			`,
			authSessionSchemaCheckSchema,
			table,
		).Scan(&stored)
		if err != nil {
			t.Fatalf("读取 %s 列名失败：%v", table, err)
		}

		if !slices.Equal(stored, expected) {
			t.Fatalf(
				"%s 列名与设计不一致：实际 %v，期望 %v",
				table,
				stored,
				expected,
			)
		}
	}

	// Go 模型字段必须与列一一对应，多出的字段可能承载原始令牌。
	requireAuthSessionModelFields(
		t,
		reflect.TypeOf(model.AuthSession{}),
		map[string]string{
			"ID":            "string",
			"UserID":        "string",
			"CSRFTokenHash": "[]uint8",
			"CreatedAt":     "time.Time",
			"ExpiresAt":     "time.Time",
			"RevokedAt":     "*time.Time",
		},
	)

	requireAuthSessionModelFields(
		t,
		reflect.TypeOf(model.AuthRefreshToken{}),
		map[string]string{
			"ID":                 "string",
			"SessionID":          "string",
			"TokenHash":          "[]uint8",
			"RotatedFromTokenID": "*string",
			"IssuedAt":           "time.Time",
			"UsedAt":             "*time.Time",
		},
	)
}

// authSessionRow 描述一次直接写入 auth_sessions 的参数。
//
// 字段类型为 any：nil 表示写入 NULL，其余列由调用方显式给出，
// 测试可以只覆盖自己要验证的那一列。
type authSessionRow struct {
	userID    any
	csrfHash  any
	createdAt any
	expiresAt any
	revokedAt any
}

// authSessionSchemaRow 返回一条满足全部约束的会话写入参数。
func authSessionSchemaRow(now time.Time, userID string) authSessionRow {
	return authSessionRow{
		userID:    userID,
		csrfHash:  authSessionHash("csrf"),
		createdAt: now,
		expiresAt: now.Add(7 * 24 * time.Hour),
	}
}

// authRefreshTokenRow 描述一次直接写入 auth_refresh_tokens 的参数。
type authRefreshTokenRow struct {
	sessionID          any
	tokenHash          any
	rotatedFromTokenID any
	issuedAt           any
	usedAt             any
}

// authRefreshTokenSchemaRow 返回一枚未使用令牌的写入参数。
func authRefreshTokenSchemaRow(
	now time.Time,
	sessionID string,
	seed string,
) authRefreshTokenRow {
	return authRefreshTokenRow{
		sessionID: sessionID,
		tokenHash: authSessionHash(seed),
		issuedAt:  now,
	}
}

// authSessionHash 返回种子文本的 SHA-256 摘要，长度固定 32 字节。
func authSessionHash(seed string) []byte {
	sum := sha256.Sum256([]byte(seed))

	return sum[:]
}

// openAuthSessionSchema 在独立 schema 的未提交事务里应用迁移并创建一条测试用户。
//
// 所有写入都留在事务里，测试结束时随回滚一起消失，公共表既不残留数据也不被清空。
func openAuthSessionSchema(
	t *testing.T,
) (context.Context, pgx.Tx, string) {
	t.Helper()

	pool := setupTestDB(t)

	up, _ := readAuthSessionMigrationStatements(t)

	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tx.Rollback(ctx)
	})

	identifier := pgx.Identifier{authSessionSchemaCheckSchema}.Sanitize()

	if _, err := tx.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(
		ctx,
		"SET LOCAL search_path TO "+identifier+", public",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(
		ctx,
		up,
		pgx.QueryExecModeSimpleProtocol,
	); err != nil {
		t.Fatalf("应用认证会话迁移失败：%v", err)
	}

	return ctx, tx, insertAuthSessionSchemaUser(t, ctx, tx)
}

// insertAuthSessionSchemaUser 在当前事务里插入一条测试用户。
func insertAuthSessionSchemaUser(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
) string {
	t.Helper()

	var userID string

	err := tx.QueryRow(
		ctx,
		`
		INSERT INTO users (
			username,
			password_hash,
			role
		)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		fmt.Sprintf("g8_%x", time.Now().UnixNano()),
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&userID)
	if err != nil {
		t.Fatalf("插入测试用户失败：%v", err)
	}

	return userID
}

// insertAuthSession 直接写入一条会话并返回编号。
func insertAuthSession(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authSessionRow,
) string {
	t.Helper()

	sessionID, err := insertAuthSessionValue(t, ctx, tx, row)
	if err != nil {
		t.Fatalf("写入认证会话失败：%v", err)
	}

	return sessionID
}

// insertAuthSessionError 写入一条会话并返回数据库错误，用于断言约束冲突。
func insertAuthSessionError(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authSessionRow,
) error {
	t.Helper()

	return withAuthSessionSavepoint(
		t,
		ctx,
		tx,
		func(inner pgx.Tx) error {
			_, err := insertAuthSessionValue(t, ctx, inner, row)

			return err
		},
	)
}

// insertAuthSessionValue 执行一次会话写入。
func insertAuthSessionValue(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authSessionRow,
) (string, error) {
	t.Helper()

	var sessionID string

	err := tx.QueryRow(
		ctx,
		`
		INSERT INTO auth_sessions (
			user_id,
			csrf_token_hash,
			created_at,
			expires_at,
			revoked_at
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text
		`,
		row.userID,
		row.csrfHash,
		row.createdAt,
		row.expiresAt,
		row.revokedAt,
	).Scan(&sessionID)
	if err != nil {
		return "", err
	}

	return sessionID, nil
}

// insertAuthRefreshToken 直接写入一枚令牌并返回编号。
func insertAuthRefreshToken(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authRefreshTokenRow,
) string {
	t.Helper()

	tokenID, err := insertAuthRefreshTokenValue(t, ctx, tx, row)
	if err != nil {
		t.Fatalf("写入刷新令牌失败：%v", err)
	}

	return tokenID
}

// insertAuthRefreshTokenError 写入一枚令牌并返回数据库错误。
func insertAuthRefreshTokenError(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authRefreshTokenRow,
) error {
	t.Helper()

	return withAuthSessionSavepoint(
		t,
		ctx,
		tx,
		func(inner pgx.Tx) error {
			_, err := insertAuthRefreshTokenValue(t, ctx, inner, row)

			return err
		},
	)
}

// withAuthSessionSavepoint 在 SAVEPOINT 子事务里执行写入并返回数据库错误。
//
// PostgreSQL 中任何失败的语句都会把当前事务置为中止状态，后续语句只能报
// 25P02。断言约束冲突的写入必须各自放进子事务，失败后回滚到保存点，
// 同一个测试里后面的断言才能继续执行。
func withAuthSessionSavepoint(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	run func(inner pgx.Tx) error,
) error {
	t.Helper()

	inner, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("开启保存点失败：%v", err)
	}

	runError := run(inner)

	if err := inner.Rollback(ctx); err != nil {
		t.Fatalf("回滚保存点失败：%v", err)
	}

	return runError
}

// insertAuthRefreshTokenValue 执行一次令牌写入。
func insertAuthRefreshTokenValue(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	row authRefreshTokenRow,
) (string, error) {
	t.Helper()

	var tokenID string

	err := tx.QueryRow(
		ctx,
		`
		INSERT INTO auth_refresh_tokens (
			session_id,
			token_hash,
			rotated_from_token_id,
			issued_at,
			used_at
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text
		`,
		row.sessionID,
		row.tokenHash,
		row.rotatedFromTokenID,
		row.issuedAt,
		row.usedAt,
	).Scan(&tokenID)
	if err != nil {
		return "", err
	}

	return tokenID, nil
}

// insertAuthRefreshTokenSuccessor 把旧令牌标记已使用，再写入指向它的后继令牌。
func insertAuthRefreshTokenSuccessor(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	sessionID string,
	previousTokenID string,
	now time.Time,
	seed string,
) string {
	t.Helper()

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE auth_refresh_tokens
		SET used_at = $2
		WHERE id = $1
		`,
		previousTokenID,
		now,
	); err != nil {
		t.Fatalf("标记旧令牌已使用失败：%v", err)
	}

	row := authRefreshTokenSchemaRow(now, sessionID, seed)
	row.rotatedFromTokenID = previousTokenID

	return insertAuthRefreshToken(t, ctx, tx, row)
}

// requireAuthSessionViolation 断言写入被指定的约束或唯一索引拒绝。
func requireAuthSessionViolation(
	t *testing.T,
	err error,
	constraint string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("期望违反 %s，但写入成功", constraint)
	}

	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("期望 PostgreSQL 约束错误，实际为 %v", err)
	}

	switch postgresError.Code {
	case "23503", "23505", "23514":
	default:
		t.Fatalf(
			"期望约束冲突，实际错误码 %s：%v",
			postgresError.Code,
			err,
		)
	}

	if postgresError.ConstraintName != constraint {
		t.Fatalf(
			"期望违反 %s，实际违反 %s（错误码 %s）",
			constraint,
			postgresError.ConstraintName,
			postgresError.Code,
		)
	}
}

// requireAuthSessionCount 断言查询结果的行数。
func requireAuthSessionCount(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	query string,
	argument any,
	expected int,
) {
	t.Helper()

	var count int

	if err := tx.QueryRow(ctx, query, argument).Scan(&count); err != nil {
		t.Fatalf("统计行数失败：%v", err)
	}

	if count != expected {
		t.Fatalf("期望 %d 行，实际 %d 行（%s）", expected, count, query)
	}
}

// requireAuthSessionModelFields 断言模型字段与列一一对应且没有多余字段。
func requireAuthSessionModelFields(
	t *testing.T,
	modelType reflect.Type,
	expected map[string]string,
) {
	t.Helper()

	if modelType.NumField() != len(expected) {
		t.Fatalf(
			"%s 字段数量为 %d，期望 %d",
			modelType.Name(),
			modelType.NumField(),
			len(expected),
		)
	}

	for index := 0; index < modelType.NumField(); index++ {
		field := modelType.Field(index)

		expectedType, ok := expected[field.Name]
		if !ok {
			t.Fatalf(
				"%s 出现设计之外的字段 %s，可能是原始令牌",
				modelType.Name(),
				field.Name,
			)
		}

		if field.Type.String() != expectedType {
			t.Fatalf(
				"%s.%s 的类型为 %s，期望 %s",
				modelType.Name(),
				field.Name,
				field.Type.String(),
				expectedType,
			)
		}
	}
}

// authSessionPublicTableState 记录 public schema 中两张表的存在状态，
// 用来确认迁移只在独立 schema 内生效。
func authSessionPublicTableState(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
) string {
	t.Helper()

	var state string

	err := tx.QueryRow(
		ctx,
		`
		SELECT COALESCE(string_agg(table_name, ',' ORDER BY table_name), '')
		FROM information_schema.tables
		WHERE table_schema = 'public'
			AND table_name IN ('auth_sessions', 'auth_refresh_tokens')
		`,
	).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}

	return state
}

// assertAuthSessionTableExists 断言某张表在独立 schema 中的存在状态。
func assertAuthSessionTableExists(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	table string,
	expected bool,
) {
	t.Helper()

	var count int

	err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = $1
			AND table_name = $2
		`,
		authSessionSchemaCheckSchema,
		table,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatalf("Up 之后 %s 不存在", table)
	}

	if !expected && count != 0 {
		t.Fatalf("Down 之后 %s 仍然存在", table)
	}
}

// readAuthSessionMigrationStatements 从迁移文件中读出 Up 和 Down 语句。
func readAuthSessionMigrationStatements(t *testing.T) (string, string) {
	t.Helper()

	migration, err := os.ReadFile(authSessionMigrationPath)
	if err != nil {
		t.Fatalf("读取认证会话迁移失败：%v", err)
	}

	const (
		upMarker   = "-- +goose Up"
		downMarker = "-- +goose Down"
	)

	source := string(migration)
	upIndex := strings.Index(source, upMarker)
	downIndex := strings.Index(source, downMarker)

	if upIndex < 0 || downIndex <= upIndex {
		t.Fatal("认证会话迁移缺少 goose Up/Down 标记")
	}

	up := strings.TrimSpace(source[upIndex+len(upMarker) : downIndex])
	down := strings.TrimSpace(source[downIndex+len(downMarker):])

	if up == "" || down == "" {
		t.Fatal("认证会话迁移的 Up 或 Down 语句为空")
	}

	return up, down
}

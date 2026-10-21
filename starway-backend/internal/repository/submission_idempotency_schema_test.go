package repository

import (
	"bytes"   // 构造边界长度的请求指纹字节。
	"context" // 创建测试数据库请求上下文。
	"errors"  // 判断 PostgreSQL 约束错误类型。
	"strings" // 核对列默认值和错误文本。
	"testing" // 编写和运行 Go 自动化测试。

	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 错误码和约束名。
	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。
)

const (
	// 以下请求编号只用于测试，必须都是合法 UUID。
	submissionIdempotencyRequestA = "0a000000-0000-4000-8000-000000000001"

	submissionIdempotencyRequestB = "0b000000-0000-4000-8000-000000000002"

	submissionIdempotencyRequestC = "0c000000-0000-4000-8000-000000000003"

	submissionIdempotencyRequestD = "0d000000-0000-4000-8000-000000000004"

	// 不存在的提交尝试编号，用于外键校验。
	submissionIdempotencyMissingAttempt = "0e000000-0000-4000-8000-000000000005"
)

// TestSubmissionIdempotencySchema_TableAndConstraints 校验幂等记录表的结构与命名约束。
func TestSubmissionIdempotencySchema_TableAndConstraints(
	t *testing.T,
) {
	pool := setupTestDB(t)

	var tableName *string
	err := pool.QueryRow(
		context.Background(),
		"SELECT to_regclass('public.assignment_submission_requests')::text",
	).Scan(&tableName)
	if err != nil {
		t.Fatalf("查询幂等记录表失败：%v", err)
	}
	if tableName == nil {
		t.Fatal("缺少 assignment_submission_requests 表")
	}

	requireSubmissionIdempotencyColumns(t, pool)
	requireSubmissionIdempotencyConstraints(t, pool)
}

// TestSubmissionIdempotencySchema_DuplicateRequestID 校验重复请求编号被主键拒绝。
func TestSubmissionIdempotencySchema_DuplicateRequestID(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_dup_request",
	)

	second := createSubmissionIdempotencyAttempt(
		t,
		pool,
		fixture,
		created.Submission.Version,
		"幂等模式第二次提交",
	)

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestA,
		submissionIdempotencyFingerprint(0x2a),
		created.Attempt.ID,
	); err != nil {
		t.Fatalf("插入合法幂等记录失败：%v", err)
	}

	assertSubmissionIdempotencySchemaError(
		t,
		insertSubmissionIdempotencyRequest(
			pool,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x2a),
			second.Attempt.ID,
		),
		"23505",
		"assignment_submission_requests_pkey",
	)
}

// TestSubmissionIdempotencySchema_AttemptReferencedOnce 校验一次提交尝试只能被一个请求引用。
func TestSubmissionIdempotencySchema_AttemptReferencedOnce(
	t *testing.T,
) {
	pool := setupTestDB(t)
	_, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_dup_attempt",
	)

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestA,
		submissionIdempotencyFingerprint(0x2a),
		created.Attempt.ID,
	); err != nil {
		t.Fatalf("插入合法幂等记录失败：%v", err)
	}

	assertSubmissionIdempotencySchemaError(
		t,
		insertSubmissionIdempotencyRequest(
			pool,
			submissionIdempotencyRequestB,
			submissionIdempotencyFingerprint(0x2a),
			created.Attempt.ID,
		),
		"23505",
		"assignment_submission_requests_attempt_id_key",
	)
}

// TestSubmissionIdempotencySchema_FingerprintLength 校验指纹长度必须恰好 32 字节。
func TestSubmissionIdempotencySchema_FingerprintLength(
	t *testing.T,
) {
	pool := setupTestDB(t)
	_, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_fingerprint",
	)

	for _, length := range []int{31, 33} {
		assertSubmissionIdempotencySchemaError(
			t,
			insertSubmissionIdempotencyRequest(
				pool,
				submissionIdempotencyRequestA,
				bytes.Repeat([]byte{0x01}, length),
				created.Attempt.ID,
			),
			"23514",
			"assignment_submission_requests_fingerprint_check",
		)
	}

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestA,
		submissionIdempotencyFingerprint(0x2a),
		created.Attempt.ID,
	); err != nil {
		t.Fatalf("32 字节指纹应写入成功：%v", err)
	}

	var stored []byte
	err := pool.QueryRow(
		context.Background(),
		`
		SELECT request_fingerprint
		FROM assignment_submission_requests
		WHERE request_id = $1
		`,
		submissionIdempotencyRequestA,
	).Scan(&stored)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, submissionIdempotencyFingerprint(0x2a)) {
		t.Fatal("存储的请求指纹与写入内容不一致")
	}
}

// TestSubmissionIdempotencySchema_MissingAttempt 校验提交尝试不存在时写入被外键拒绝。
func TestSubmissionIdempotencySchema_MissingAttempt(
	t *testing.T,
) {
	pool := setupTestDB(t)
	setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_missing_attempt",
	)

	assertSubmissionIdempotencySchemaError(
		t,
		insertSubmissionIdempotencyRequest(
			pool,
			submissionIdempotencyRequestA,
			submissionIdempotencyFingerprint(0x2a),
			submissionIdempotencyMissingAttempt,
		),
		"23503",
		"assignment_submission_requests_attempt_id_fkey",
	)
}

// TestSubmissionIdempotencySchema_AttemptDeleteRestricted 校验被引用的提交尝试不能删除。
func TestSubmissionIdempotencySchema_AttemptDeleteRestricted(
	t *testing.T,
) {
	pool := setupTestDB(t)
	_, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_restrict",
	)

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestA,
		submissionIdempotencyFingerprint(0x2a),
		created.Attempt.ID,
	); err != nil {
		t.Fatalf("插入合法幂等记录失败：%v", err)
	}

	_, err := pool.Exec(
		context.Background(),
		"DELETE FROM assignment_submission_attempts WHERE id = $1",
		created.Attempt.ID,
	)

	// ON DELETE RESTRICT 与外键插入失败的错误码不同：
	// 插入引用不存在的行是 23503，删除被 RESTRICT 保护的行是 23001。
	assertSubmissionIdempotencySchemaError(
		t,
		err,
		"23001",
		"assignment_submission_requests_attempt_id_fkey",
	)
}

// TestSubmissionIdempotencySchema_FingerprintNotUnique 校验相同指纹可以配不同请求和提交。
func TestSubmissionIdempotencySchema_FingerprintNotUnique(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_fp_reuse",
	)

	second := createSubmissionIdempotencyAttempt(
		t,
		pool,
		fixture,
		created.Submission.Version,
		"相同内容的第二次提交",
	)

	fingerprint := submissionIdempotencyFingerprint(0x2a)

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestA,
		fingerprint,
		created.Attempt.ID,
	); err != nil {
		t.Fatalf("插入第一条幂等记录失败：%v", err)
	}

	if err := insertSubmissionIdempotencyRequest(
		pool,
		submissionIdempotencyRequestB,
		fingerprint,
		second.Attempt.ID,
	); err != nil {
		t.Fatalf("相同指纹配新请求编号应写入成功：%v", err)
	}

	var count int
	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM assignment_submission_requests
		WHERE request_fingerprint = $1
		`,
		fingerprint,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("预期同一指纹两条幂等记录，实际 %d 条", count)
	}
}

// TestSubmissionIdempotencySchema_HistoricalAttemptWithoutRequest 校验历史提交允许没有幂等记录。
func TestSubmissionIdempotencySchema_HistoricalAttemptWithoutRequest(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture, created := setupSubmissionIdempotencyFixture(
		t,
		pool,
		"sub_idem_historical",
	)

	second := createSubmissionIdempotencyAttempt(
		t,
		pool,
		fixture,
		created.Submission.Version,
		"没有请求编号的历史提交",
	)

	var requestCount int
	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM assignment_submission_requests
		WHERE attempt_id = $1
		`,
		second.Attempt.ID,
	).Scan(&requestCount)
	if err != nil {
		t.Fatal(err)
	}
	if requestCount != 0 {
		t.Fatalf("历史提交不应有幂等记录，实际 %d 条", requestCount)
	}

	var attemptCount int
	err = pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM assignment_submission_attempts
		WHERE id = $1
		`,
		second.Attempt.ID,
	).Scan(&attemptCount)
	if err != nil {
		t.Fatal(err)
	}
	if attemptCount != 1 {
		t.Fatal("没有幂等记录的提交尝试应当保留")
	}
}

// setupSubmissionIdempotencyFixture 建立一套可提交作业，并先创建一次真实提交尝试。
func setupSubmissionIdempotencyFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
) (submissionRepositoryFixture, *CreatedSubmissionAttempt) {
	t.Helper()

	fixture := setupSubmissionRepositoryFixture(t, pool, name)
	created := createSubmissionIdempotencyAttempt(
		t,
		pool,
		fixture,
		0,
		"幂等模式首次提交",
	)

	return fixture, created
}

// createSubmissionIdempotencyAttempt 用普通创建入口写入一次提交尝试。
// 该入口不写幂等记录，正好覆盖“历史提交没有请求编号”的情形。
func createSubmissionIdempotencyAttempt(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture submissionRepositoryFixture,
	expectedVersion int,
	content string,
) *CreatedSubmissionAttempt {
	t.Helper()

	created, err := NewSubmissionRepository(pool).CreateAttempt(
		context.Background(),
		CreateSubmissionAttemptInput{
			AssignmentID:              fixture.assignmentID,
			StudentID:                 fixture.studentID,
			ExpectedSubmissionVersion: expectedVersion,
			Content:                   &content,
			SubmittedAt:               fixture.submittedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	return created
}

// submissionIdempotencyFingerprint 生成填充字节固定的 32 字节测试指纹。
func submissionIdempotencyFingerprint(fill byte) []byte {
	return bytes.Repeat([]byte{fill}, submissionRequestFingerprintLength)
}

// insertSubmissionIdempotencyRequest 直接写入一条幂等记录，用于校验表级约束。
func insertSubmissionIdempotencyRequest(
	pool *pgxpool.Pool,
	requestID string,
	fingerprint []byte,
	attemptID string,
) error {
	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO assignment_submission_requests (
			request_id,
			request_fingerprint,
			attempt_id
		)
		VALUES ($1, $2, $3)
		`,
		requestID,
		fingerprint,
		attemptID,
	)

	return err
}

// requireSubmissionIdempotencyColumns 校验表结构与四个列的类型、可空性和默认值。
func requireSubmissionIdempotencyColumns(
	t *testing.T,
	pool *pgxpool.Pool,
) {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		`
		SELECT column_name, data_type, is_nullable
		FROM information_schema.columns
		WHERE table_schema = 'public'
			AND table_name = 'assignment_submission_requests'
		`,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	types := make(map[string]string)
	nullables := make(map[string]string)

	for rows.Next() {
		var name string
		var dataType string
		var nullable string

		if err := rows.Scan(&name, &dataType, &nullable); err != nil {
			t.Fatal(err)
		}

		types[name] = dataType
		nullables[name] = nullable
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"request_id":          "uuid",
		"request_fingerprint": "bytea",
		"attempt_id":          "uuid",
		"created_at":          "timestamp with time zone",
	}

	if len(types) != len(want) {
		t.Fatalf(
			"预期幂等记录表恰好 %d 个列，实际 %d 个",
			len(want),
			len(types),
		)
	}

	for name, dataType := range want {
		if types[name] != dataType {
			t.Fatalf(
				"列 %s 类型不正确：预期 %s，实际 %s",
				name,
				dataType,
				types[name],
			)
		}
		if nullables[name] != "NO" {
			t.Fatalf("列 %s 必须为 NOT NULL", name)
		}
	}

	var defaultValue *string
	err = pool.QueryRow(
		context.Background(),
		`
		SELECT column_default
		FROM information_schema.columns
		WHERE table_schema = 'public'
			AND table_name = 'assignment_submission_requests'
			AND column_name = 'created_at'
		`,
	).Scan(&defaultValue)
	if err != nil {
		t.Fatal(err)
	}
	if defaultValue == nil ||
		!strings.Contains(*defaultValue, "now()") {
		t.Fatal("created_at 缺少 NOW() 默认值")
	}
}

// requireSubmissionIdempotencyConstraints 校验四个命名约束都存在。
func requireSubmissionIdempotencyConstraints(
	t *testing.T,
	pool *pgxpool.Pool,
) {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		`
		SELECT conname, contype::text
		FROM pg_constraint
		WHERE conrelid = 'public.assignment_submission_requests'::regclass
		`,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	types := make(map[string]string)

	for rows.Next() {
		var name string
		var constraintType string

		if err := rows.Scan(&name, &constraintType); err != nil {
			t.Fatal(err)
		}

		types[name] = constraintType
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"assignment_submission_requests_pkey":              "p",
		"assignment_submission_requests_attempt_id_key":    "u",
		"assignment_submission_requests_attempt_id_fkey":   "f",
		"assignment_submission_requests_fingerprint_check": "c",
	}

	for name, constraintType := range want {
		if types[name] != constraintType {
			t.Fatalf(
				"约束 %s 缺失或类型不正确：预期 %s，实际 %q",
				name,
				constraintType,
				types[name],
			)
		}
	}
}

// assertSubmissionIdempotencySchemaError 校验数据库返回的错误码与约束名。
func assertSubmissionIdempotencySchemaError(
	t *testing.T,
	err error,
	code string,
	constraint string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("预期错误码 %s、约束 %s，但写入成功", code, constraint)
	}

	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("预期 PostgreSQL 约束错误，实际为：%v", err)
	}
	if postgresError.Code != code ||
		(constraint != "" && postgresError.ConstraintName != constraint) {
		t.Fatalf(
			"预期错误码 %s、约束 %s，实际为 %s、%s：%v",
			code,
			constraint,
			postgresError.Code,
			postgresError.ConstraintName,
			err,
		)
	}
}

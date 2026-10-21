package repository

import (
	"context"       // 执行测试数据库查询。
	"crypto/sha256" // 冻结旧迁移的字节指纹。
	"encoding/hex"  // 把迁移字节指纹编码成可读十六进制。
	"errors"        // 判断 PostgreSQL 约束错误类型。
	"fmt"           // 拼接只含 SQLSTATE 与约束名的安全描述。
	"os"            // 读取迁移文件核对 Down 顺序。
	"reflect"       // 反向检查 Go 模型字段名。
	"strings"       // 核对索引定义、列名黑名单与迁移文本。
	"testing"       // 编写和运行 Go 自动化测试。
	"time"          // 构造时间边界数据。

	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 错误码和约束名。
	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 用领域常量构造插入值并反射模型。
)

const (
	// aiImageSchemaMigrationFile 是本任务新增的迁移文件。
	aiImageSchemaMigrationFile = "../../migrations/20260926000000_create_ai_images.sql"

	// aiImageSchemaRepairedMigrationFile 是任务 11 新增的 repaired 迁移文件。
	aiImageSchemaRepairedMigrationFile = "../../migrations/20260928000000_add_message_vision_analysis_repaired.sql"

	// aiImageSchemaCreateMigrationSHA256 是 20260926000000 的字节指纹。
	//
	// 任务 11 只允许新增迁移；这条冻结值证明已执行的旧迁移逐字节未改，
	// repaired 只可能来自新迁移。
	aiImageSchemaCreateMigrationSHA256 = "d0f73c576270b3fe78dbe08b3132938a902ead9c59b70a35d3d17be3a682a91e"

	// 本文件断言的全部约束失败类型。
	aiImageSchemaUniqueViolation     = "23505" // 唯一约束或唯一索引冲突。
	aiImageSchemaCheckViolation      = "23514" // 检查约束失败。
	aiImageSchemaForeignKeyViolation = "23503" // 插入引用了不存在的行。
	aiImageSchemaRestrictViolation   = "23001" // RESTRICT 保护的行被删除。
	aiImageSchemaStringTooLong       = "22001" // 超过列类型长度上限，先于检查约束触发。
)

// describeAIImageSchemaError 只返回 SQLSTATE 与约束名。
//
// 数据库原始错误文本可能带上键值、对象键甚至连接串，测试输出里不出现它们。
func describeAIImageSchemaError(err error) string {
	if err == nil {
		return "无错误"
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Sprintf("SQLSTATE=%s 约束=%s", pgErr.Code, pgErr.ConstraintName)
	}

	return "非 PostgreSQL 约束错误"
}

// requireAIImageSchemaError 断言错误正是期望的约束失败。
func requireAIImageSchemaError(
	t *testing.T,
	err error,
	code string,
	constraint string,
) {
	t.Helper()

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf(
			"期望 SQLSTATE=%s 约束=%s 的约束失败，实际：%s",
			code,
			constraint,
			describeAIImageSchemaError(err),
		)
	}

	if pgErr.Code != code || pgErr.ConstraintName != constraint {
		t.Fatalf(
			"期望 SQLSTATE=%s 约束=%s，实际：%s",
			code,
			constraint,
			describeAIImageSchemaError(err),
		)
	}
}

// requireAIImageSchemaErrorNameIn 断言错误是指定 SQLSTATE 的约束失败，且约束名在候选集合内。
//
// 同一个元组同时违反“取值枚举”与“状态组合”两条检查约束时，服务器报哪一条
// 取决于约束求值顺序，这不属于对外契约；候选集合覆盖两种可能，枚举本身由
// TestAIImageSchema_ConstraintDefinitions 直接核对定义文本。
func requireAIImageSchemaErrorNameIn(
	t *testing.T,
	err error,
	code string,
	names ...string,
) {
	t.Helper()

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf(
			"期望 SQLSTATE=%s 的约束失败，实际：%s",
			code,
			describeAIImageSchemaError(err),
		)
	}

	for _, name := range names {
		if pgErr.ConstraintName == name {
			return
		}
	}

	t.Fatalf(
		"期望约束名为 %v 之一，实际：%s",
		names,
		describeAIImageSchemaError(err),
	)
}

// aiImageSchemaMatchesTable 判断 regclass 文本是否指向期望的表。
func aiImageSchemaMatchesTable(actual string, expected string) bool {
	return actual == expected || strings.HasSuffix(actual, "."+expected)
}

// aiImageSchemaSHA256 生成固定长度的测试摘要。
func aiImageSchemaSHA256(fill byte) []byte {
	digest := make([]byte, 32)
	for index := range digest {
		digest[index] = fill
	}

	return digest
}

// aiImageSchemaStringPtr 返回字符串指针，便于构造可空字段。
func aiImageSchemaStringPtr(value string) *string {
	return &value
}

// aiImageSchemaTimePtr 返回时间指针，便于构造可空字段。
func aiImageSchemaTimePtr(value time.Time) *time.Time {
	return &value
}

// aiImageSchemaNullableString 把可空字符串转成驱动层参数。
func aiImageSchemaNullableString(value *string) any {
	if value == nil {
		return nil
	}

	return *value
}

// aiImageSchemaNullableTime 把可空时间转成驱动层参数。
func aiImageSchemaNullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}

	return *value
}

// aiImageSchemaCount 返回一句统计查询的结果。
func aiImageSchemaCount(
	t *testing.T,
	pool *pgxpool.Pool,
	query string,
	args ...any,
) int {
	t.Helper()

	var count int
	err := pool.QueryRow(context.Background(), query, args...).Scan(&count)
	if err != nil {
		t.Fatalf("统计行数失败：%s", describeAIImageSchemaError(err))
	}

	return count
}

// aiImageSchemaFixture 复用既有 AI 会话夹具，并在用户被删除前清理图片行。
type aiImageSchemaFixture struct {
	userID         string
	conversationID string
}

// createAIImageSchemaFixture 创建测试用户与会话。
//
// 清理顺序很关键：ai_images.user_id 是 RESTRICT，而被消息引用的图片行又受
// message_images.image_id 的 RESTRICT 保护，所以必须先删除会话（级联消息与
// 引用关系），再删除该用户的图片行。本清理注册在既有夹具清理之后，按后进先出
// 先执行，既有夹具的会话与用户清理随后成为幂等空操作。
func createAIImageSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) aiImageSchemaFixture {
	t.Helper()

	base := createAIConversationSchemaFixture(t, pool)

	t.Cleanup(func() {
		ctx := context.Background()

		_, err := pool.Exec(
			ctx,
			"DELETE FROM conversations WHERE id = $1",
			base.conversationID,
		)
		if err != nil {
			t.Errorf("清理 AI 图片测试会话失败：%s", describeAIImageSchemaError(err))
		}

		_, err = pool.Exec(
			ctx,
			"DELETE FROM ai_images WHERE user_id = $1",
			base.userID,
		)
		if err != nil {
			t.Errorf("清理 AI 图片测试数据失败：%s", describeAIImageSchemaError(err))
		}
	})

	return aiImageSchemaFixture{
		userID:         base.userID,
		conversationID: base.conversationID,
	}
}

// createAIImageSchemaUserMessage 创建一条用户角色的已完成消息。
func createAIImageSchemaUserMessage(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	sequenceNumber int64,
) string {
	t.Helper()

	return createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		sequenceNumber,
		model.MessageRoleUser,
		"图片问题",
		model.MessageStatusCompleted,
	)
}

// insertAIImageSchemaRun 写入一条已完成的运行并返回编号。
//
// completed 状态满足既有 agent_runs 的状态约束，同时避开只覆盖 pending/running
// 的 idx_agent_runs_conversation_mode_active_unique。
func insertAIImageSchemaRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	requestID string,
	now time.Time,
) string {
	t.Helper()

	var runID string
	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			status,
			started_at,
			finished_at,
			created_at,
			updated_at
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $4, $5)
		RETURNING id::text
		`,
		conversationID,
		requestID,
		model.AgentRunStatusCompleted,
		now,
		now.Add(time.Second),
	).Scan(&runID)
	if err != nil {
		t.Fatalf("创建 AI 图片测试运行失败：%s", describeAIImageSchemaError(err))
	}

	return runID
}

// aiImageSchemaRow 描述一条直接写入 ai_images 的参数。
//
// 指针为空表示 SQL NULL，便于覆盖各种状态组合。
type aiImageSchemaRow struct {
	userID string

	uploadRequestID string

	objectKey *string

	originalFilename string

	mimeType string

	sizeBytes int64

	width int

	height int

	sha256 []byte

	status string

	lastBoundAt *time.Time

	expiresAt time.Time

	deleteAfter *time.Time

	deleteReason *string

	cleanupAttempts int

	cleanupLease *time.Time

	nextCleanupAt *time.Time

	createdAt time.Time

	updatedAt time.Time

	deletedAt *time.Time

	version int
}

// aiImageSchemaReadyRow 返回一条字段齐全的 ready 行。
func aiImageSchemaReadyRow(
	userID string,
	uploadRequestID string,
	objectKey string,
	now time.Time,
) aiImageSchemaRow {
	return aiImageSchemaRow{
		userID:           userID,
		uploadRequestID:  uploadRequestID,
		objectKey:        aiImageSchemaStringPtr(objectKey),
		originalFilename: "题目截图.png",
		mimeType:         "image/png",
		sizeBytes:        204800,
		width:            1280,
		height:           720,
		sha256:           aiImageSchemaSHA256(0x2a),
		status:           model.AIImageStatusReady,
		expiresAt:        now.Add(24 * time.Hour),
		cleanupAttempts:  0,
		createdAt:        now,
		updatedAt:        now,
		version:          1,
	}
}

// insertAIImageSchemaRow 写入一行 ai_images，返回行编号与原始错误。
func insertAIImageSchemaRow(
	t *testing.T,
	pool *pgxpool.Pool,
	row aiImageSchemaRow,
) (string, error) {
	t.Helper()

	var id string
	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO ai_images (
			user_id,
			upload_request_id,
			object_key,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			status,
			last_effective_bound_at,
			expires_at,
			delete_after,
			delete_reason,
			cleanup_attempt_count,
			cleanup_lease_until,
			next_cleanup_at,
			created_at,
			updated_at,
			deleted_at,
			version
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			$4,
			$5,
			$6,
			$7,
			$8,
			$9,
			$10,
			$11,
			$12,
			$13,
			$14,
			$15,
			$16,
			$17,
			$18,
			$19,
			$20,
			$21
		)
		RETURNING id::text
		`,
		row.userID,
		row.uploadRequestID,
		aiImageSchemaNullableString(row.objectKey),
		row.originalFilename,
		row.mimeType,
		row.sizeBytes,
		row.width,
		row.height,
		row.sha256,
		row.status,
		aiImageSchemaNullableTime(row.lastBoundAt),
		row.expiresAt,
		aiImageSchemaNullableTime(row.deleteAfter),
		aiImageSchemaNullableString(row.deleteReason),
		row.cleanupAttempts,
		aiImageSchemaNullableTime(row.cleanupLease),
		aiImageSchemaNullableTime(row.nextCleanupAt),
		row.createdAt,
		row.updatedAt,
		aiImageSchemaNullableTime(row.deletedAt),
		row.version,
	).Scan(&id)

	return id, err
}

// insertAIImageSchemaLink 写入一条消息与图片的引用关系。
func insertAIImageSchemaLink(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	imageID string,
	ordinal int,
) error {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO message_images (message_id, image_id, ordinal)
		VALUES ($1::uuid, $2::uuid, $3)
		`,
		messageID,
		imageID,
		ordinal,
	)

	return err
}

// aiImageSchemaAnalysisRow 描述一条直接写入 message_vision_analyses 的参数。
type aiImageSchemaAnalysisRow struct {
	messageID string

	agentRunID *string

	sourceFingerprint []byte

	status string

	modelName string

	promptVersion string

	schemaVersion string

	// repaired 用指针表达“这一行是否显式提供了 repaired 列”：nil 表示按
	// 升级前的旧列集合插入（不给这一列），非 nil 表示显式写入取值。
	repaired *bool

	analysisJSON string

	compactProjection string

	createdAt time.Time

	updatedAt time.Time

	version int
}

// aiImageSchemaAnalysisRowBase 返回一条字段齐全的分析行。
func aiImageSchemaAnalysisRowBase(
	messageID string,
	agentRunID string,
	fingerprintFill byte,
	now time.Time,
) aiImageSchemaAnalysisRow {
	return aiImageSchemaAnalysisRow{
		messageID:         messageID,
		agentRunID:        aiImageSchemaStringPtr(agentRunID),
		sourceFingerprint: aiImageSchemaSHA256(fingerprintFill),
		status:            model.VisionAnalysisStatusSufficient,
		modelName:         "vision-model",
		promptVersion:     "prompt-v1",
		schemaVersion:     "schema-v1",
		repaired:          aiImageSchemaBoolPtr(false),
		analysisJSON:      `{"summary": "题目包含两个小问"}`,
		compactProjection: "题目包含两个小问",
		createdAt:         now,
		updatedAt:         now,
		version:           1,
	}
}

// insertAIImageSchemaAnalysis 写入一行分析结果，返回行编号与原始错误。
//
// row.repaired 为 nil 时走升级前的旧列集合（不含 repaired），用来证明旧式插入
// 在新结构下仍然可用并落到默认值；非 nil 时显式提供真实来源事实。
func insertAIImageSchemaAnalysis(
	t *testing.T,
	pool *pgxpool.Pool,
	row aiImageSchemaAnalysisRow,
) (string, error) {
	t.Helper()

	if row.repaired == nil {
		var id string
		err := pool.QueryRow(
			context.Background(),
			`
			INSERT INTO message_vision_analyses (
				message_id,
				agent_run_id,
				source_fingerprint,
				status,
				model_name,
				prompt_version,
				schema_version,
				analysis_json,
				compact_projection,
				created_at,
				updated_at,
				version
			)
			VALUES (
				$1::uuid,
				$2::uuid,
				$3,
				$4,
				$5,
				$6,
				$7,
				$8::jsonb,
				$9,
				$10,
				$11,
				$12
			)
			RETURNING id::text
			`,
			row.messageID,
			aiImageSchemaNullableString(row.agentRunID),
			row.sourceFingerprint,
			row.status,
			row.modelName,
			row.promptVersion,
			row.schemaVersion,
			row.analysisJSON,
			row.compactProjection,
			row.createdAt,
			row.updatedAt,
			row.version,
		).Scan(&id)

		return id, err
	}

	var id string
	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO message_vision_analyses (
			message_id,
			agent_run_id,
			source_fingerprint,
			status,
			model_name,
			prompt_version,
			schema_version,
			repaired,
			analysis_json,
			compact_projection,
			created_at,
			updated_at,
			version
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			$3,
			$4,
			$5,
			$6,
			$7,
			$8,
			$9::jsonb,
			$10,
			$11,
			$12,
			$13
		)
		RETURNING id::text
		`,
		row.messageID,
		aiImageSchemaNullableString(row.agentRunID),
		row.sourceFingerprint,
		row.status,
		row.modelName,
		row.promptVersion,
		row.schemaVersion,
		*row.repaired,
		row.analysisJSON,
		row.compactProjection,
		row.createdAt,
		row.updatedAt,
		row.version,
	).Scan(&id)

	return id, err
}

// aiImageSchemaBoolPtr 返回布尔字面量的地址，用于表达“显式提供”与“不提供”。
func aiImageSchemaBoolPtr(value bool) *bool {
	return &value
}

// aiImageSchemaClarificationRow 描述一条直接写入 image_clarifications 的参数。
type aiImageSchemaClarificationRow struct {
	conversationID string

	sourceMessageID string

	sourceRunID *string

	questionContent string

	answerContent *string

	status string

	answerRequestID *string

	continuationRequestID *string

	resolvedAt *time.Time

	createdAt time.Time

	updatedAt time.Time

	version int
}

// aiImageSchemaClarificationRowBase 返回一条字段齐全的 pending 澄清行。
func aiImageSchemaClarificationRowBase(
	conversationID string,
	sourceMessageID string,
	now time.Time,
) aiImageSchemaClarificationRow {
	return aiImageSchemaClarificationRow{
		conversationID:  conversationID,
		sourceMessageID: sourceMessageID,
		questionContent: "第 3 题看不清，请重新拍一下",
		status:          model.ImageClarificationStatusPending,
		createdAt:       now,
		updatedAt:       now,
		version:         1,
	}
}

// insertAIImageSchemaClarification 写入一行澄清记录，返回行编号与原始错误。
func insertAIImageSchemaClarification(
	t *testing.T,
	pool *pgxpool.Pool,
	row aiImageSchemaClarificationRow,
) (string, error) {
	t.Helper()

	var id string
	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO image_clarifications (
			conversation_id,
			source_message_id,
			source_run_id,
			question_content,
			answer_content,
			status,
			answer_request_id,
			continuation_request_id,
			resolved_at,
			created_at,
			updated_at,
			version
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			$3::uuid,
			$4,
			$5,
			$6,
			$7,
			$8,
			$9,
			$10,
			$11,
			$12
		)
		RETURNING id::text
		`,
		row.conversationID,
		row.sourceMessageID,
		aiImageSchemaNullableString(row.sourceRunID),
		row.questionContent,
		aiImageSchemaNullableString(row.answerContent),
		row.status,
		aiImageSchemaNullableString(row.answerRequestID),
		aiImageSchemaNullableString(row.continuationRequestID),
		aiImageSchemaNullableTime(row.resolvedAt),
		row.createdAt,
		row.updatedAt,
		row.version,
	).Scan(&id)

	return id, err
}

// TestAIImageSchema_TablesAndColumns 校验四张表与逐列类型、可空和默认值。
func TestAIImageSchema_TablesAndColumns(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	for _, table := range []string{
		"ai_images",
		"message_images",
		"message_vision_analyses",
		"image_clarifications",
	} {
		var resolved *string
		err := pool.QueryRow(
			ctx,
			"SELECT to_regclass('public.' || $1)::text",
			table,
		).Scan(&resolved)
		if err != nil {
			t.Fatalf("查询表 %s 失败：%s", table, describeAIImageSchemaError(err))
		}
		if resolved == nil {
			t.Fatalf("表 %s 不存在", table)
		}
	}

	columns := []struct {
		table    string
		column   string
		dataType string
		nullable bool
		defaults []string
	}{
		{"ai_images", "id", "uuid", false, []string{"gen_random_uuid()"}},
		{"ai_images", "user_id", "uuid", false, nil},
		{"ai_images", "upload_request_id", "character varying", false, nil},
		{"ai_images", "object_key", "character varying", true, nil},
		{"ai_images", "original_filename", "character varying", false, nil},
		{"ai_images", "mime_type", "character varying", false, nil},
		{"ai_images", "size_bytes", "bigint", false, nil},
		{"ai_images", "width", "integer", false, nil},
		{"ai_images", "height", "integer", false, nil},
		{"ai_images", "sha256", "bytea", false, nil},
		{"ai_images", "status", "text", false, []string{"'ready'"}},
		{
			"ai_images",
			"last_effective_bound_at",
			"timestamp with time zone",
			true,
			nil,
		},
		{"ai_images", "expires_at", "timestamp with time zone", false, nil},
		{"ai_images", "delete_after", "timestamp with time zone", true, nil},
		{"ai_images", "delete_reason", "character varying", true, nil},
		{"ai_images", "cleanup_attempt_count", "integer", false, []string{"0"}},
		{
			"ai_images",
			"cleanup_lease_until",
			"timestamp with time zone",
			true,
			nil,
		},
		{"ai_images", "next_cleanup_at", "timestamp with time zone", true, nil},
		{
			"ai_images",
			"created_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{
			"ai_images",
			"updated_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{"ai_images", "deleted_at", "timestamp with time zone", true, nil},
		{"ai_images", "version", "integer", false, []string{"1"}},
		{"message_images", "message_id", "uuid", false, nil},
		{"message_images", "image_id", "uuid", false, nil},
		{"message_images", "ordinal", "integer", false, nil},
		{
			"message_images",
			"created_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{
			"message_vision_analyses",
			"id",
			"uuid",
			false,
			[]string{"gen_random_uuid()"},
		},
		{"message_vision_analyses", "message_id", "uuid", false, nil},
		{"message_vision_analyses", "agent_run_id", "uuid", true, nil},
		{"message_vision_analyses", "source_fingerprint", "bytea", false, nil},
		{"message_vision_analyses", "status", "text", false, nil},
		{"message_vision_analyses", "model_name", "character varying", false, nil},
		{
			"message_vision_analyses",
			"prompt_version",
			"character varying",
			false,
			nil,
		},
		{
			"message_vision_analyses",
			"schema_version",
			"character varying",
			false,
			nil,
		},
		{
			"message_vision_analyses",
			"repaired",
			"boolean",
			false,
			[]string{"false"},
		},
		{"message_vision_analyses", "analysis_json", "jsonb", false, nil},
		{
			"message_vision_analyses",
			"compact_projection",
			"character varying",
			false,
			nil,
		},
		{
			"message_vision_analyses",
			"created_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{
			"message_vision_analyses",
			"updated_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{"message_vision_analyses", "version", "integer", false, []string{"1"}},
		{
			"image_clarifications",
			"id",
			"uuid",
			false,
			[]string{"gen_random_uuid()"},
		},
		{"image_clarifications", "conversation_id", "uuid", false, nil},
		{"image_clarifications", "source_message_id", "uuid", false, nil},
		{"image_clarifications", "source_run_id", "uuid", true, nil},
		{
			"image_clarifications",
			"question_content",
			"character varying",
			false,
			nil,
		},
		{
			"image_clarifications",
			"answer_content",
			"character varying",
			true,
			nil,
		},
		{"image_clarifications", "status", "text", false, []string{"'pending'"}},
		{
			"image_clarifications",
			"answer_request_id",
			"character varying",
			true,
			nil,
		},
		{
			"image_clarifications",
			"continuation_request_id",
			"character varying",
			true,
			nil,
		},
		{"image_clarifications", "resolved_at", "timestamp with time zone", true, nil},
		{
			"image_clarifications",
			"created_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{
			"image_clarifications",
			"updated_at",
			"timestamp with time zone",
			false,
			[]string{"now()"},
		},
		{"image_clarifications", "version", "integer", false, []string{"1"}},
	}

	for _, column := range columns {
		t.Run(column.table+"."+column.column, func(t *testing.T) {
			var dataType, isNullable string
			var defaultValue *string

			err := pool.QueryRow(
				ctx,
				`
				SELECT data_type, is_nullable, column_default
				FROM information_schema.columns
				WHERE table_schema = 'public'
					AND table_name = $1
					AND column_name = $2
				`,
				column.table,
				column.column,
			).Scan(&dataType, &isNullable, &defaultValue)
			if err != nil {
				t.Fatalf(
					"读取 %s.%s 列定义失败：%s",
					column.table,
					column.column,
					describeAIImageSchemaError(err),
				)
			}

			if dataType != column.dataType {
				t.Fatalf(
					"%s.%s 类型为 %s，期望 %s",
					column.table,
					column.column,
					dataType,
					column.dataType,
				)
			}

			if (isNullable == "YES") != column.nullable {
				t.Fatalf(
					"%s.%s 可空为 %s，与期望不符",
					column.table,
					column.column,
					isNullable,
				)
			}

			if len(column.defaults) == 0 {
				if defaultValue != nil {
					t.Fatalf("%s.%s 不应有默认值", column.table, column.column)
				}

				return
			}

			if defaultValue == nil {
				t.Fatalf("%s.%s 缺少默认值", column.table, column.column)
			}

			for _, fragment := range column.defaults {
				if !strings.Contains(*defaultValue, fragment) {
					t.Fatalf(
						"%s.%s 默认值不含 %s",
						column.table,
						column.column,
						fragment,
					)
				}
			}
		})
	}
}

// TestAIImageSchema_ForeignKeys 校验八个外键的引用目标与删除动作。
func TestAIImageSchema_ForeignKeys(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	foreignKeys := []struct {
		name     string
		table    string
		refTable string
		action   string
	}{
		{"ai_images_user_id_fkey", "ai_images", "users", "r"},
		{"message_images_message_id_fkey", "message_images", "messages", "c"},
		{"message_images_image_id_fkey", "message_images", "ai_images", "r"},
		{
			"message_vision_analyses_message_id_fkey",
			"message_vision_analyses",
			"messages",
			"c",
		},
		{
			"message_vision_analyses_agent_run_id_fkey",
			"message_vision_analyses",
			"agent_runs",
			"n",
		},
		{
			"image_clarifications_conversation_id_fkey",
			"image_clarifications",
			"conversations",
			"c",
		},
		{
			"image_clarifications_source_message_id_fkey",
			"image_clarifications",
			"messages",
			"c",
		},
		{
			"image_clarifications_source_run_id_fkey",
			"image_clarifications",
			"agent_runs",
			"n",
		},
	}

	for _, foreignKey := range foreignKeys {
		t.Run(foreignKey.name, func(t *testing.T) {
			var action, table, refTable string

			err := pool.QueryRow(
				ctx,
				`
				SELECT
					confdeltype::text,
					conrelid::regclass::text,
					confrelid::regclass::text
				FROM pg_constraint
				WHERE contype = 'f'
					AND conname = $1
				`,
				foreignKey.name,
			).Scan(&action, &table, &refTable)
			if err != nil {
				t.Fatalf("读取外键失败：%s", describeAIImageSchemaError(err))
			}

			if !aiImageSchemaMatchesTable(table, foreignKey.table) {
				t.Fatalf("外键所在表为 %s，期望 %s", table, foreignKey.table)
			}

			if !aiImageSchemaMatchesTable(refTable, foreignKey.refTable) {
				t.Fatalf(
					"外键引用表为 %s，期望 %s",
					refTable,
					foreignKey.refTable,
				)
			}

			if action != foreignKey.action {
				t.Fatalf(
					"删除动作为 %s，期望 %s",
					action,
					foreignKey.action,
				)
			}
		})
	}
}

// TestAIImageSchema_Indexes 校验索引名称、字段顺序与部分索引条件。
func TestAIImageSchema_Indexes(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	indexes := []struct {
		name       string
		table      string
		definition string
		unique     bool
		predicate  string
	}{
		{
			"idx_ai_images_user_created",
			"ai_images",
			"(user_id, created_at DESC, id DESC)",
			false,
			"",
		},
		{
			"idx_ai_images_ready_expires",
			"ai_images",
			"(expires_at, id)",
			false,
			"(status = 'ready'::text)",
		},
		{
			"idx_ai_images_delete_pending_due",
			"ai_images",
			"(next_cleanup_at, id)",
			false,
			"(status = 'delete_pending'::text)",
		},
		{
			"idx_ai_images_deleting_lease_expired",
			"ai_images",
			"(cleanup_lease_until, id)",
			false,
			"(status = 'deleting'::text)",
		},
		{
			"idx_ai_images_object_key_unique",
			"ai_images",
			"(object_key)",
			true,
			"(object_key IS NOT NULL)",
		},
		{
			"idx_message_images_image_id",
			"message_images",
			"(image_id, message_id)",
			false,
			"",
		},
		{
			"idx_message_vision_analyses_agent_run_unique",
			"message_vision_analyses",
			"(agent_run_id)",
			true,
			"(agent_run_id IS NOT NULL)",
		},
		{
			"idx_image_clarifications_pending_conversation",
			"image_clarifications",
			"(conversation_id)",
			true,
			"(status = 'pending'::text)",
		},
		{
			"idx_image_clarifications_answer_request_id_unique",
			"image_clarifications",
			"(answer_request_id)",
			true,
			"(answer_request_id IS NOT NULL)",
		},
		{
			"idx_image_clarifications_continuation_request_id_unique",
			"image_clarifications",
			"(continuation_request_id)",
			true,
			"(continuation_request_id IS NOT NULL)",
		},
	}

	for _, index := range indexes {
		t.Run(index.name, func(t *testing.T) {
			var definition string

			err := pool.QueryRow(
				ctx,
				`
				SELECT indexdef
				FROM pg_indexes
				WHERE schemaname = 'public'
					AND tablename = $1
					AND indexname = $2
				`,
				index.table,
				index.name,
			).Scan(&definition)
			if err != nil {
				t.Fatalf("读取索引定义失败：%s", describeAIImageSchemaError(err))
			}

			if !strings.Contains(definition, index.definition) {
				t.Fatalf(
					"索引 %s 定义不含 %s",
					index.name,
					index.definition,
				)
			}

			var unique bool

			err = pool.QueryRow(
				ctx,
				`
				SELECT i.indisunique
				FROM pg_index i
				JOIN pg_class c ON c.oid = i.indexrelid
				WHERE c.relname = $1
				`,
				index.name,
			).Scan(&unique)
			if err != nil {
				t.Fatalf("读取索引唯一性失败：%s", describeAIImageSchemaError(err))
			}

			if unique != index.unique {
				t.Fatalf("索引 %s 唯一性为 %t，期望 %t", index.name, unique, index.unique)
			}

			predicate := ""

			if position := strings.Index(definition, " WHERE "); position >= 0 {
				predicate = strings.TrimSpace(
					definition[position+len(" WHERE "):],
				)
			}

			if predicate != index.predicate {
				t.Fatalf(
					"索引 %s 条件为 %q，期望 %q",
					index.name,
					predicate,
					index.predicate,
				)
			}
		})
	}
}

// TestAIImageSchema_ConstraintDefinitions 直接核对检查约束的定义文本。
//
// 有些元组同时违反取值枚举与状态组合，也有的字段长度由列类型先行拦截，
// 只断言错误码无法证明枚举与上限被冻结，因此这里读取 pg_get_constraintdef。
func TestAIImageSchema_ConstraintDefinitions(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	checks := []struct {
		name     string
		contains []string
	}{
		{
			"ai_images_status_check",
			[]string{"'ready'", "'delete_pending'", "'deleting'", "'deleted'"},
		},
		{
			"ai_images_state_check",
			[]string{
				"'ready'",
				"'delete_pending'",
				"'deleting'",
				"'deleted'",
				"object_key IS NOT NULL",
				"next_cleanup_at IS NULL",
				"cleanup_lease_until IS NOT NULL",
				"deleted_at IS NOT NULL",
			},
		},
		{
			"message_vision_analyses_status_check",
			[]string{
				"'sufficient'",
				"'needs_clarification'",
				"'needs_reupload'",
			},
		},
		{
			"message_vision_analyses_analysis_json_check",
			[]string{
				"jsonb_typeof(analysis_json) = 'object'::text",
				"octet_length((analysis_json)::text) <= 65536",
			},
		},
		{
			"message_vision_analyses_compact_projection_check",
			[]string{
				"char_length(btrim((compact_projection)::text)) >= 1",
				"char_length(btrim((compact_projection)::text)) <= 4000",
			},
		},
		{
			"image_clarifications_status_check",
			[]string{"'pending'", "'resolved'", "'abandoned'"},
		},
		{
			"image_clarifications_state_check",
			[]string{
				"answer_content IS NOT NULL",
				"answer_request_id IS NOT NULL",
				"continuation_request_id IS NULL",
				"resolved_at IS NOT NULL",
			},
		},
		{
			"ai_images_last_effective_bound_at_check",
			[]string{
				"last_effective_bound_at >= created_at",
				"last_effective_bound_at <= updated_at",
				"last_effective_bound_at < expires_at",
			},
		},
		{
			"ai_images_deleted_at_check",
			[]string{"deleted_at >= COALESCE(delete_after, created_at)"},
		},
	}

	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			var definition string

			err := pool.QueryRow(
				ctx,
				`
				SELECT pg_get_constraintdef(oid)
				FROM pg_constraint
				WHERE conname = $1
				`,
				check.name,
			).Scan(&definition)
			if err != nil {
				t.Fatalf("读取约束定义失败：%s", describeAIImageSchemaError(err))
			}

			for _, fragment := range check.contains {
				if !strings.Contains(definition, fragment) {
					t.Fatalf(
						"约束 %s 定义不含 %s",
						check.name,
						fragment,
					)
				}
			}
		})
	}
}

// TestAIImageSchema_MigrationDownOrder 校验 Down 的删表顺序。
func TestAIImageSchema_MigrationDownOrder(t *testing.T) {
	content, err := os.ReadFile(aiImageSchemaMigrationFile)
	if err != nil {
		t.Fatalf("读取迁移文件失败：%v", err)
	}

	text := string(content)

	upPosition := strings.Index(text, "-- +goose Up")
	downPosition := strings.Index(text, "-- +goose Down")
	if upPosition < 0 || downPosition < 0 || downPosition <= upPosition {
		t.Fatal("迁移文件缺少 Up 或 Down 段")
	}

	upSection := text[upPosition:downPosition]
	downSection := text[downPosition:]

	for _, table := range []string{
		"ai_images",
		"message_images",
		"message_vision_analyses",
		"image_clarifications",
	} {
		if !strings.Contains(upSection, "CREATE TABLE "+table+" ") {
			t.Fatalf("Up 段缺少建表 %s", table)
		}
	}

	var drops []string

	for _, line := range strings.Split(downSection, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "DROP TABLE ") {
			continue
		}

		drops = append(
			drops,
			strings.TrimSuffix(
				strings.TrimPrefix(trimmed, "DROP TABLE "),
				";",
			),
		)
	}

	expected := []string{
		"image_clarifications",
		"message_vision_analyses",
		"message_images",
		"ai_images",
	}

	if !reflect.DeepEqual(drops, expected) {
		t.Fatalf("Down 删表顺序为 %v，期望 %v", drops, expected)
	}
}

// readAIImageSchemaAnalysisRepaired 读回一行分析的 repaired 来源事实。
func readAIImageSchemaAnalysisRepaired(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	fingerprintFill byte,
) bool {
	t.Helper()

	var repaired bool
	err := pool.QueryRow(
		context.Background(),
		`
		SELECT repaired
		FROM message_vision_analyses
		WHERE message_id = $1::uuid
			AND source_fingerprint = $2
		`,
		messageID,
		aiImageSchemaSHA256(fingerprintFill),
	).Scan(&repaired)
	if err != nil {
		t.Fatalf("读回 repaired 失败：%s", describeAIImageSchemaError(err))
	}

	return repaired
}

// TestAIImageSchema_VisionAnalysesRepaired 校验 repaired 列的结构与语义。
//
// repaired 是视觉结果的来源事实，只由任务 11 的新迁移引入：
// 旧迁移必须逐字节不变，旧式插入必须落到 DEFAULT FALSE，
// 显式 true / false 都必须原样写回。
func TestAIImageSchema_VisionAnalysesRepaired(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("列定义为 boolean 非空且默认为 false", func(t *testing.T) {
		var dataType, isNullable string
		var defaultValue *string

		err := pool.QueryRow(
			context.Background(),
			`
			SELECT data_type, is_nullable, column_default
			FROM information_schema.columns
			WHERE table_schema = 'public'
				AND table_name = 'message_vision_analyses'
				AND column_name = 'repaired'
			`,
		).Scan(&dataType, &isNullable, &defaultValue)
		if err != nil {
			t.Fatalf("读取 repaired 列定义失败：%s", describeAIImageSchemaError(err))
		}

		if dataType != "boolean" || isNullable != "NO" {
			t.Fatalf(
				"repaired 定义为 %s/%s，期望 boolean/NO",
				dataType,
				isNullable,
			)
		}
		if defaultValue == nil || *defaultValue != "false" {
			t.Fatalf("repaired 默认值不是 false")
		}
	})

	t.Run("旧式插入不提供 repaired 时得到 false", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			11,
		)

		row := aiImageSchemaAnalysisRowBase(
			messageID,
			"",
			0x31,
			now,
		)
		row.agentRunID = nil
		// nil 表示按升级前的旧列集合插入：完全不给 repaired 这一列。
		row.repaired = nil

		if _, err := insertAIImageSchemaAnalysis(t, pool, row); err != nil {
			t.Fatalf("旧式插入失败：%s", describeAIImageSchemaError(err))
		}

		if readAIImageSchemaAnalysisRepaired(t, pool, messageID, 0x31) {
			t.Fatal("旧式插入的 repaired 不是 false")
		}
	})

	t.Run("显式 true 与 false 都能写入并读回", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			12,
		)

		for _, testCase := range []struct {
			name     string
			value    bool
			fill     byte
			expected bool
		}{
			{name: "显式 true", value: true, fill: 0x32, expected: true},
			{name: "显式 false", value: false, fill: 0x33, expected: false},
		} {
			row := aiImageSchemaAnalysisRowBase(
				messageID,
				"",
				testCase.fill,
				now,
			)
			row.agentRunID = nil
			row.repaired = aiImageSchemaBoolPtr(testCase.value)

			if _, err := insertAIImageSchemaAnalysis(t, pool, row); err != nil {
				t.Fatalf("%s 插入失败：%s", testCase.name, describeAIImageSchemaError(err))
			}

			if got := readAIImageSchemaAnalysisRepaired(
				t,
				pool,
				messageID,
				testCase.fill,
			); got != testCase.expected {
				t.Fatalf(
					"%s 读回为 %v，期望 %v",
					testCase.name,
					got,
					testCase.expected,
				)
			}
		}
	})

	t.Run("新迁移只增删 repaired 列", func(t *testing.T) {
		content, err := os.ReadFile(aiImageSchemaRepairedMigrationFile)
		if err != nil {
			t.Fatalf("读取 repaired 迁移失败：%v", err)
		}

		text := string(content)

		upPosition := strings.Index(text, "-- +goose Up")
		downPosition := strings.Index(text, "-- +goose Down")
		if upPosition < 0 || downPosition <= upPosition {
			t.Fatal("repaired 迁移缺少 Up 或 Down 段")
		}

		upSection := text[upPosition:downPosition]
		downSection := text[downPosition:]

		if !strings.Contains(
			upSection,
			"ADD COLUMN repaired BOOLEAN NOT NULL DEFAULT FALSE",
		) {
			t.Fatal("Up 段缺少 repaired 加列定义")
		}
		if !strings.Contains(downSection, "DROP COLUMN repaired") {
			t.Fatal("Down 段缺少 repaired 删列定义")
		}
		if strings.Contains(upSection, "UPDATE ") ||
			strings.Contains(upSection, "INSERT ") ||
			strings.Contains(upSection, "DELETE ") {
			t.Fatal("Up 段不得改写既有数据或结构之外的内容")
		}
	})

	t.Run("旧迁移字节未改", func(t *testing.T) {
		content, err := os.ReadFile(aiImageSchemaMigrationFile)
		if err != nil {
			t.Fatalf("读取旧迁移失败：%v", err)
		}

		digest := sha256.Sum256(content)
		if hex.EncodeToString(digest[:]) != aiImageSchemaCreateMigrationSHA256 {
			t.Fatal("20260926000000 迁移字节已改变")
		}
	})
}

// TestAIImageSchema_AIImageReadyInsert 校验合法 ready 行与上传幂等键。
func TestAIImageSchema_AIImageReadyInsert(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("合法 ready 行可插入", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		id, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-1",
				"images/"+fixture.userID+"/1.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("合法 ready 行插入失败：%s", describeAIImageSchemaError(err))
		}

		if id == "" {
			t.Fatal("合法 ready 行未返回编号")
		}
	})

	t.Run("同用户相同上传请求编号被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		requestID := "upload-" + fixture.userID + "-shared"

		_, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				requestID,
				"images/"+fixture.userID+"/a.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("首个上传请求插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				requestID,
				"images/"+fixture.userID+"/b.png",
				now,
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"ai_images_user_id_upload_request_id_key",
		)
	})

	t.Run("不同用户可以使用相同上传请求编号", func(t *testing.T) {
		first := createAIImageSchemaFixture(t, pool)
		second := createAIImageSchemaFixture(t, pool)
		requestID := "upload-shared-request"

		_, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				first.userID,
				requestID,
				"images/"+first.userID+"/shared.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("首个用户插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				second.userID,
				requestID,
				"images/"+second.userID+"/shared.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("第二个用户插入失败：%s", describeAIImageSchemaError(err))
		}
	})
}

// TestAIImageSchema_AIImageObjectKey 校验对象键唯一性与墓碑清空。
func TestAIImageSchema_AIImageObjectKey(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("非空对象键全局唯一", func(t *testing.T) {
		first := createAIImageSchemaFixture(t, pool)
		second := createAIImageSchemaFixture(t, pool)
		objectKey := "images/shared-object-key.png"

		_, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				first.userID,
				"upload-"+first.userID+"-1",
				objectKey,
				now,
			),
		)
		if err != nil {
			t.Fatalf("首个对象键插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				second.userID,
				"upload-"+second.userID+"-1",
				objectKey,
				now,
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"idx_ai_images_object_key_unique",
		)
	})

	t.Run("墓碑清空对象键后该键可再次使用", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		objectKey := "images/" + fixture.userID + "/reusable.png"

		tombstone := aiImageSchemaReadyRow(
			fixture.userID,
			"upload-"+fixture.userID+"-tombstone",
			objectKey,
			now,
		)
		tombstone.status = model.AIImageStatusDeleted
		tombstone.objectKey = nil
		tombstone.deleteReason = aiImageSchemaStringPtr("expired")
		tombstone.deleteAfter = aiImageSchemaTimePtr(now.Add(time.Hour))
		tombstone.deletedAt = aiImageSchemaTimePtr(now.Add(time.Hour))
		tombstone.updatedAt = now.Add(time.Hour)

		_, err := insertAIImageSchemaRow(t, pool, tombstone)
		if err != nil {
			t.Fatalf("墓碑插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-reuse",
				objectKey,
				now,
			),
		)
		if err != nil {
			t.Fatalf("清空对象键后新行插入失败：%s", describeAIImageSchemaError(err))
		}

		second := aiImageSchemaReadyRow(
			fixture.userID,
			"upload-"+fixture.userID+"-tombstone-2",
			"images/"+fixture.userID+"/tombstone-2.png",
			now,
		)
		second.status = model.AIImageStatusDeleted
		second.objectKey = nil
		second.deleteReason = aiImageSchemaStringPtr("expired")
		second.deleteAfter = aiImageSchemaTimePtr(now.Add(time.Hour))
		second.deletedAt = aiImageSchemaTimePtr(now.Add(time.Hour))
		second.updatedAt = now.Add(time.Hour)

		_, err = insertAIImageSchemaRow(t, pool, second)
		if err != nil {
			t.Fatalf("第二个空对象键墓碑插入失败：%s", describeAIImageSchemaError(err))
		}
	})
}

// TestAIImageSchema_AIImageFieldBounds 校验字段边界与检查约束。
func TestAIImageSchema_AIImageFieldBounds(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	tests := []struct {
		name       string
		mutate     func(*aiImageSchemaRow)
		constraint string
	}{
		{
			"摘要 31 字节被拒绝",
			func(row *aiImageSchemaRow) {
				row.sha256 = aiImageSchemaSHA256(0x11)[:31]
			},
			"ai_images_sha256_check",
		},
		{
			"摘要 33 字节被拒绝",
			func(row *aiImageSchemaRow) {
				row.sha256 = append(aiImageSchemaSHA256(0x12), 0x00)
			},
			"ai_images_sha256_check",
		},
		{
			"文件大小为 0 被拒绝",
			func(row *aiImageSchemaRow) {
				row.sizeBytes = 0
			},
			"ai_images_size_bytes_check",
		},
		{
			"文件超过 10 MiB 被拒绝",
			func(row *aiImageSchemaRow) {
				row.sizeBytes = 10485761
			},
			"ai_images_size_bytes_check",
		},
		{
			"宽度为 0 被拒绝",
			func(row *aiImageSchemaRow) {
				row.width = 0
			},
			"ai_images_width_check",
		},
		{
			"宽度超过 4096 被拒绝",
			func(row *aiImageSchemaRow) {
				row.width = 4097
			},
			"ai_images_width_check",
		},
		{
			"高度为 0 被拒绝",
			func(row *aiImageSchemaRow) {
				row.height = 0
			},
			"ai_images_height_check",
		},
		{
			"高度超过 4096 被拒绝",
			func(row *aiImageSchemaRow) {
				row.height = 4097
			},
			"ai_images_height_check",
		},
		{
			"总像素超过 1600 万被拒绝",
			func(row *aiImageSchemaRow) {
				row.width = 4096
				row.height = 4096
			},
			"ai_images_pixel_count_check",
		},
		{
			"总像素仅超过上限 4000 被拒绝",
			func(row *aiImageSchemaRow) {
				row.width = 4001
				row.height = 4000
			},
			"ai_images_pixel_count_check",
		},
		{
			"非法 MIME 被拒绝",
			func(row *aiImageSchemaRow) {
				row.mimeType = "image/gif"
			},
			"ai_images_mime_type_check",
		},
		{
			"负清理次数被拒绝",
			func(row *aiImageSchemaRow) {
				row.cleanupAttempts = -1
			},
			"ai_images_cleanup_attempt_count_check",
		},
		{
			"版本小于 1 被拒绝",
			func(row *aiImageSchemaRow) {
				row.version = 0
			},
			"ai_images_version_check",
		},
		{
			"空上传请求编号被拒绝",
			func(row *aiImageSchemaRow) {
				row.uploadRequestID = ""
			},
			"ai_images_upload_request_id_check",
		},
		{
			"空对象键被拒绝",
			func(row *aiImageSchemaRow) {
				row.objectKey = aiImageSchemaStringPtr("")
			},
			"ai_images_object_key_check",
		},
		{
			"空原始文件名被拒绝",
			func(row *aiImageSchemaRow) {
				row.originalFilename = "   "
			},
			"ai_images_original_filename_check",
		},
		{
			"到期时间等于创建时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.expiresAt = row.createdAt
			},
			"ai_images_expires_at_check",
		},
		{
			"更新早于创建被拒绝",
			func(row *aiImageSchemaRow) {
				row.updatedAt = row.createdAt.Add(-time.Second)
			},
			"ai_images_updated_at_check",
		},
		{
			"空删除原因被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr(" ")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
			"ai_images_delete_reason_check",
		},
		{
			"删除计划早于创建被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(-time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
			"ai_images_delete_after_check",
		},
		{
			"清理租约早于创建被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(-time.Hour))
			},
			"ai_images_cleanup_lease_until_check",
		},
		{
			"下一次清理时间早于创建被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(-time.Hour))
			},
			"ai_images_next_cleanup_at_check",
		},
	}

	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := createAIImageSchemaFixture(t, pool)

			row := aiImageSchemaReadyRow(
				fixture.userID,
				fmt.Sprintf("upload-%s-%d", fixture.userID, index),
				fmt.Sprintf("images/%s/%d.png", fixture.userID, index),
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaRow(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				test.constraint,
			)
		})
	}

	t.Run("恰好到达上限的字段合法", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		tests := []struct {
			name   string
			mutate func(*aiImageSchemaRow)
		}{
			{
				"文件大小恰好 10 MiB",
				func(row *aiImageSchemaRow) {
					row.sizeBytes = 10485760
				},
			},
			{
				"宽高恰好 4096 与 3906",
				func(row *aiImageSchemaRow) {
					row.width = 4096
					row.height = 3906
				},
			},
			{
				"总像素恰好 1600 万",
				func(row *aiImageSchemaRow) {
					row.width = 4000
					row.height = 4000
				},
			},
		}

		for index, test := range tests {
			row := aiImageSchemaReadyRow(
				fixture.userID,
				fmt.Sprintf("upload-limit-%s-%d", fixture.userID, index),
				fmt.Sprintf("images/%s/limit-%d.png", fixture.userID, index),
				now,
			)
			test.mutate(&row)

			if _, err := insertAIImageSchemaRow(t, pool, row); err != nil {
				t.Fatalf(
					"上限合法行插入失败：%s",
					describeAIImageSchemaError(err),
				)
			}
		}
	})

	t.Run("非法状态被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		row := aiImageSchemaReadyRow(
			fixture.userID,
			"upload-"+fixture.userID+"-bad-status",
			"images/"+fixture.userID+"/bad-status.png",
			now,
		)
		row.status = "archived"

		// 非法取值同时违反取值枚举与状态组合，服务器报哪一条取决于约束求值
		// 顺序，因此这里只要求二者之一；枚举本身由约束定义测试直接核对。
		_, err := insertAIImageSchemaRow(t, pool, row)
		requireAIImageSchemaErrorNameIn(
			t,
			err,
			aiImageSchemaCheckViolation,
			"ai_images_status_check",
			"ai_images_state_check",
		)
	})
}

// TestAIImageSchema_AIImageStateAndTimeChecks 校验状态组合与时间边界。
func TestAIImageSchema_AIImageStateAndTimeChecks(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	legal := []struct {
		name   string
		mutate func(*aiImageSchemaRow)
	}{
		{
			"ready 合法组合",
			func(row *aiImageSchemaRow) {},
		},
		{
			"delete_pending 合法组合",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(24 * time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(
					row.createdAt.Add(24 * time.Hour),
				)
			},
		},
		{
			"deleting 合法组合",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(24 * time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(
					row.createdAt.Add(25 * time.Hour),
				)
			},
		},
		{
			"deleted 合法组合保留对象键",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
		{
			"deleted 合法组合清空对象键",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.objectKey = nil
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
	}

	for index, test := range legal {
		t.Run(test.name, func(t *testing.T) {
			fixture := createAIImageSchemaFixture(t, pool)

			row := aiImageSchemaReadyRow(
				fixture.userID,
				fmt.Sprintf("upload-legal-%s-%d", fixture.userID, index),
				fmt.Sprintf("images/%s/legal-%d.png", fixture.userID, index),
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaRow(t, pool, row)
			if err != nil {
				t.Fatalf("合法状态组合插入失败：%s", describeAIImageSchemaError(err))
			}
		})
	}

	illegal := []struct {
		name   string
		mutate func(*aiImageSchemaRow)
	}{
		{
			"ready 带删除时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt)
			},
		},
		{
			"ready 带删除原因被拒绝",
			func(row *aiImageSchemaRow) {
				row.deleteReason = aiImageSchemaStringPtr("expired")
			},
		},
		{
			"ready 带删除计划被拒绝",
			func(row *aiImageSchemaRow) {
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt)
			},
		},
		{
			"ready 带下一次清理时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt)
			},
		},
		{
			"ready 带清理租约被拒绝",
			func(row *aiImageSchemaRow) {
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt)
			},
		},
		{
			"ready 缺对象键被拒绝",
			func(row *aiImageSchemaRow) {
				row.objectKey = nil
			},
		},
		{
			"delete_pending 带删除时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"delete_pending 缺删除原因被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"delete_pending 缺删除计划被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"delete_pending 缺下一次清理时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"delete_pending 带清理租约被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"delete_pending 缺对象键被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeletePending
				row.objectKey = nil
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 带删除时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 缺删除原因被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 缺删除计划被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 缺清理租约被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 带下一次清理时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleting 缺对象键被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleting
				row.objectKey = nil
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleted 缺删除时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
			},
		},
		{
			"deleted 缺删除原因被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
		{
			"deleted 缺删除计划被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
		{
			"deleted 带清理租约被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.cleanupLease = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
		{
			"deleted 带下一次清理时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.nextCleanupAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
		},
	}

	for index, test := range illegal {
		t.Run(test.name, func(t *testing.T) {
			fixture := createAIImageSchemaFixture(t, pool)

			row := aiImageSchemaReadyRow(
				fixture.userID,
				fmt.Sprintf("upload-illegal-%s-%d", fixture.userID, index),
				fmt.Sprintf("images/%s/illegal-%d.png", fixture.userID, index),
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaRow(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				"ai_images_state_check",
			)
		})
	}

	boundaries := []struct {
		name       string
		mutate     func(*aiImageSchemaRow)
		wantLegal  bool
		constraint string
	}{
		{
			"有效绑定时间等于创建时间合法",
			func(row *aiImageSchemaRow) {
				row.lastBoundAt = aiImageSchemaTimePtr(row.createdAt)
			},
			true,
			"",
		},
		{
			"有效绑定时间早于创建时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.lastBoundAt = aiImageSchemaTimePtr(
					row.createdAt.Add(-time.Second),
				)
			},
			false,
			"ai_images_last_effective_bound_at_check",
		},
		{
			"有效绑定时间早于到期时间合法",
			func(row *aiImageSchemaRow) {
				row.lastBoundAt = aiImageSchemaTimePtr(
					row.createdAt.Add(time.Second),
				)
				row.updatedAt = row.createdAt.Add(2 * time.Second)
			},
			true,
			"",
		},
		{
			"有效绑定时间等于到期时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.lastBoundAt = aiImageSchemaTimePtr(row.expiresAt)
				row.updatedAt = row.expiresAt
			},
			false,
			"ai_images_last_effective_bound_at_check",
		},
		{
			"删除时间等于计划删除时间合法",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
			true,
			"",
		},
		{
			"删除时间早于计划删除时间被拒绝",
			func(row *aiImageSchemaRow) {
				row.status = model.AIImageStatusDeleted
				row.deleteReason = aiImageSchemaStringPtr("expired")
				row.deleteAfter = aiImageSchemaTimePtr(row.createdAt.Add(time.Hour))
				row.deletedAt = aiImageSchemaTimePtr(
					row.createdAt.Add(time.Hour - time.Second),
				)
				row.updatedAt = row.createdAt.Add(time.Hour)
			},
			false,
			"ai_images_deleted_at_check",
		},
	}

	for index, test := range boundaries {
		t.Run(test.name, func(t *testing.T) {
			fixture := createAIImageSchemaFixture(t, pool)

			row := aiImageSchemaReadyRow(
				fixture.userID,
				fmt.Sprintf("upload-boundary-%s-%d", fixture.userID, index),
				fmt.Sprintf("images/%s/boundary-%d.png", fixture.userID, index),
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaRow(t, pool, row)

			if test.wantLegal {
				if err != nil {
					t.Fatalf(
						"边界合法行插入失败：%s",
						describeAIImageSchemaError(err),
					)
				}

				return
			}

			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				test.constraint,
			)
		})
	}
}

// TestAIImageSchema_MessageImagesConstraints 校验序号与引用唯一性。
func TestAIImageSchema_MessageImagesConstraints(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("序号 1、2、3 合法", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		for ordinal := 1; ordinal <= 3; ordinal++ {
			imageID, err := insertAIImageSchemaRow(
				t,
				pool,
				aiImageSchemaReadyRow(
					fixture.userID,
					fmt.Sprintf("upload-%s-%d", fixture.userID, ordinal),
					fmt.Sprintf("images/%s/%d.png", fixture.userID, ordinal),
					now,
				),
			)
			if err != nil {
				t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
			}

			if err := insertAIImageSchemaLink(
				t,
				pool,
				messageID,
				imageID,
				ordinal,
			); err != nil {
				t.Fatalf("引用插入失败：%s", describeAIImageSchemaError(err))
			}
		}
	})

	t.Run("序号 0 与 4 被拒绝", func(t *testing.T) {
		for _, ordinal := range []int{0, 4} {
			fixture := createAIImageSchemaFixture(t, pool)
			messageID := createAIImageSchemaUserMessage(
				t,
				pool,
				fixture.conversationID,
				1,
			)

			imageID, err := insertAIImageSchemaRow(
				t,
				pool,
				aiImageSchemaReadyRow(
					fixture.userID,
					"upload-"+fixture.userID,
					"images/"+fixture.userID+"/ordinal.png",
					now,
				),
			)
			if err != nil {
				t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
			}

			err = insertAIImageSchemaLink(t, pool, messageID, imageID, ordinal)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				"message_images_ordinal_check",
			)
		}
	})

	t.Run("同消息重复序号被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		var imageIDs []string

		for index := 1; index <= 2; index++ {
			imageID, err := insertAIImageSchemaRow(
				t,
				pool,
				aiImageSchemaReadyRow(
					fixture.userID,
					fmt.Sprintf("upload-%s-dup-%d", fixture.userID, index),
					fmt.Sprintf("images/%s/dup-%d.png", fixture.userID, index),
					now,
				),
			)
			if err != nil {
				t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
			}

			imageIDs = append(imageIDs, imageID)
		}

		if err := insertAIImageSchemaLink(
			t,
			pool,
			messageID,
			imageIDs[0],
			1,
		); err != nil {
			t.Fatalf("首个引用插入失败：%s", describeAIImageSchemaError(err))
		}

		err := insertAIImageSchemaLink(t, pool, messageID, imageIDs[1], 1)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"message_images_pkey",
		)
	})

	t.Run("同消息重复图片被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		imageID, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-repeat",
				"images/"+fixture.userID+"/repeat.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
		}

		if err := insertAIImageSchemaLink(
			t,
			pool,
			messageID,
			imageID,
			1,
		); err != nil {
			t.Fatalf("首个引用插入失败：%s", describeAIImageSchemaError(err))
		}

		err = insertAIImageSchemaLink(t, pool, messageID, imageID, 2)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"message_images_message_id_image_id_key",
		)
	})

	t.Run("不存在的消息或图片被外键拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		imageID, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-missing",
				"images/"+fixture.userID+"/missing.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
		}

		missingMessageID := "00000000-0000-4000-8000-000000000001"

		err = insertAIImageSchemaLink(t, pool, missingMessageID, imageID, 1)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaForeignKeyViolation,
			"message_images_message_id_fkey",
		)

		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		missingImageID := "00000000-0000-4000-8000-000000000002"

		err = insertAIImageSchemaLink(t, pool, messageID, missingImageID, 1)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaForeignKeyViolation,
			"message_images_image_id_fkey",
		)
	})
}

// TestAIImageSchema_MessageImagesReverseLookup 校验按图片反查消息引用。
func TestAIImageSchema_MessageImagesReverseLookup(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Millisecond)
	fixture := createAIImageSchemaFixture(t, pool)

	imageID, err := insertAIImageSchemaRow(
		t,
		pool,
		aiImageSchemaReadyRow(
			fixture.userID,
			"upload-"+fixture.userID+"-reverse",
			"images/"+fixture.userID+"/reverse.png",
			now,
		),
	)
	if err != nil {
		t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
	}

	firstMessageID := createAIImageSchemaUserMessage(
		t,
		pool,
		fixture.conversationID,
		1,
	)
	secondMessageID := createAIImageSchemaUserMessage(
		t,
		pool,
		fixture.conversationID,
		2,
	)

	if err := insertAIImageSchemaLink(
		t,
		pool,
		firstMessageID,
		imageID,
		1,
	); err != nil {
		t.Fatalf("首个引用插入失败：%s", describeAIImageSchemaError(err))
	}

	if err := insertAIImageSchemaLink(
		t,
		pool,
		secondMessageID,
		imageID,
		2,
	); err != nil {
		t.Fatalf("第二个引用插入失败：%s", describeAIImageSchemaError(err))
	}

	rows, err := pool.Query(
		ctx,
		`
		SELECT message_id::text, ordinal
		FROM message_images
		WHERE image_id = $1::uuid
		ORDER BY ordinal, message_id
		`,
		imageID,
	)
	if err != nil {
		t.Fatalf("反查引用失败：%s", describeAIImageSchemaError(err))
	}
	defer rows.Close()

	type reference struct {
		messageID string
		ordinal   int
	}

	var references []reference

	for rows.Next() {
		var item reference
		if err := rows.Scan(&item.messageID, &item.ordinal); err != nil {
			t.Fatalf("读取引用失败：%s", describeAIImageSchemaError(err))
		}

		references = append(references, item)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("遍历引用失败：%s", describeAIImageSchemaError(err))
	}

	expected := []reference{
		{firstMessageID, 1},
		{secondMessageID, 2},
	}

	if !reflect.DeepEqual(references, expected) {
		t.Fatalf("反查结果为 %v，期望 %v", references, expected)
	}
}

// TestAIImageSchema_MessageImagesDeleteBehavior 校验删除行为。
func TestAIImageSchema_MessageImagesDeleteBehavior(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("删除消息只解除引用", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		imageID, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-cascade",
				"images/"+fixture.userID+"/cascade.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
		}

		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		if err := insertAIImageSchemaLink(
			t,
			pool,
			messageID,
			imageID,
			1,
		); err != nil {
			t.Fatalf("引用插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM messages WHERE id = $1::uuid",
			messageID,
		); err != nil {
			t.Fatalf("删除消息失败：%s", describeAIImageSchemaError(err))
		}

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM message_images WHERE message_id = $1::uuid",
			messageID,
		); count != 0 {
			t.Fatalf("消息删除后仍剩 %d 条引用", count)
		}

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM ai_images WHERE id = $1::uuid",
			imageID,
		); count != 1 {
			t.Fatalf("图片行数量为 %d，期望 1", count)
		}
	})

	t.Run("被引用的图片不能被物理删除", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		imageID, err := insertAIImageSchemaRow(
			t,
			pool,
			aiImageSchemaReadyRow(
				fixture.userID,
				"upload-"+fixture.userID+"-restrict",
				"images/"+fixture.userID+"/restrict.png",
				now,
			),
		)
		if err != nil {
			t.Fatalf("图片插入失败：%s", describeAIImageSchemaError(err))
		}

		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		if err := insertAIImageSchemaLink(
			t,
			pool,
			messageID,
			imageID,
			1,
		); err != nil {
			t.Fatalf("引用插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = pool.Exec(
			ctx,
			"DELETE FROM ai_images WHERE id = $1::uuid",
			imageID,
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaRestrictViolation,
			"message_images_image_id_fkey",
		)

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM ai_images WHERE id = $1::uuid",
			imageID,
		); count != 1 {
			t.Fatalf("被引用图片行数量为 %d，期望 1", count)
		}
	})
}

// TestAIImageSchema_VisionAnalysesConstraints 校验分析状态、指纹与唯一性。
func TestAIImageSchema_VisionAnalysesConstraints(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("三种状态均可插入", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		statuses := []string{
			model.VisionAnalysisStatusSufficient,
			model.VisionAnalysisStatusNeedsClarification,
			model.VisionAnalysisStatusNeedsReupload,
		}

		for index, status := range statuses {
			messageID := createAIImageSchemaUserMessage(
				t,
				pool,
				fixture.conversationID,
				int64(index+1),
			)
			runID := insertAIImageSchemaRun(
				t,
				pool,
				fixture.conversationID,
				fmt.Sprintf("run-%s-%d", fixture.conversationID, index),
				now,
			)

			row := aiImageSchemaAnalysisRowBase(
				messageID,
				runID,
				byte(index+1),
				now,
			)
			row.status = status

			if _, err := insertAIImageSchemaAnalysis(t, pool, row); err != nil {
				t.Fatalf("合法分析插入失败：%s", describeAIImageSchemaError(err))
			}
		}
	})

	t.Run("非法状态被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-status",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x21, now)
		row.status = "unknown"

		_, err := insertAIImageSchemaAnalysis(t, pool, row)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaCheckViolation,
			"message_vision_analyses_status_check",
		)
	})

	t.Run("摘要长度错误被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-fingerprint",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x22, now)
		row.sourceFingerprint = aiImageSchemaSHA256(0x22)[:31]

		_, err := insertAIImageSchemaAnalysis(t, pool, row)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaCheckViolation,
			"message_vision_analyses_source_fingerprint_check",
		)
	})

	t.Run("非对象 JSON 被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		for index, value := range []string{"[]", "null"} {
			messageID := createAIImageSchemaUserMessage(
				t,
				pool,
				fixture.conversationID,
				int64(index+1),
			)
			runID := insertAIImageSchemaRun(
				t,
				pool,
				fixture.conversationID,
				fmt.Sprintf("run-%s-json-%d", fixture.conversationID, index),
				now,
			)

			row := aiImageSchemaAnalysisRowBase(
				messageID,
				runID,
				byte(0x30+index),
				now,
			)
			row.analysisJSON = value

			_, err := insertAIImageSchemaAnalysis(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				"message_vision_analyses_analysis_json_check",
			)
		}
	})

	t.Run("空版本字段被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		tests := []struct {
			name       string
			mutate     func(*aiImageSchemaAnalysisRow)
			constraint string
		}{
			{
				"空模型名",
				func(row *aiImageSchemaAnalysisRow) {
					row.modelName = " "
				},
				"message_vision_analyses_model_name_check",
			},
			{
				"空提示词版本",
				func(row *aiImageSchemaAnalysisRow) {
					row.promptVersion = ""
				},
				"message_vision_analyses_prompt_version_check",
			},
			{
				"空结构版本",
				func(row *aiImageSchemaAnalysisRow) {
					row.schemaVersion = ""
				},
				"message_vision_analyses_schema_version_check",
			},
			{
				"空精简投影",
				func(row *aiImageSchemaAnalysisRow) {
					row.compactProjection = ""
				},
				"message_vision_analyses_compact_projection_check",
			},
		}

		for index, test := range tests {
			messageID := createAIImageSchemaUserMessage(
				t,
				pool,
				fixture.conversationID,
				int64(index+10),
			)
			runID := insertAIImageSchemaRun(
				t,
				pool,
				fixture.conversationID,
				fmt.Sprintf("run-%s-empty-%d", fixture.conversationID, index),
				now,
			)

			row := aiImageSchemaAnalysisRowBase(
				messageID,
				runID,
				byte(0x40+index),
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaAnalysis(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				test.constraint,
			)
		}
	})

	t.Run("同消息同源指纹重复被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		firstRunID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-fingerprint-1",
			now,
		)
		secondRunID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-fingerprint-2",
			now,
		)

		first := aiImageSchemaAnalysisRowBase(
			messageID,
			firstRunID,
			0x50,
			now,
		)
		if _, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			first,
		); err != nil {
			t.Fatalf("首个分析插入失败：%s", describeAIImageSchemaError(err))
		}

		second := aiImageSchemaAnalysisRowBase(
			messageID,
			secondRunID,
			0x50,
			now,
		)
		_, err := insertAIImageSchemaAnalysis(t, pool, second)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"message_vision_analyses_message_id_source_fingerprint_key",
		)
	})

	t.Run("相同源指纹用于不同消息被允许", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		firstMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		secondMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)

		firstRunID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-share-1",
			now,
		)
		secondRunID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-share-2",
			now,
		)

		if _, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(
				firstMessageID,
				firstRunID,
				0x60,
				now,
			),
		); err != nil {
			t.Fatalf("首个分析插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(
				secondMessageID,
				secondRunID,
				0x60,
				now,
			),
		); err != nil {
			t.Fatalf("第二条消息分析插入失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("同一运行重复分析被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		firstMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		secondMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)

		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-single",
			now,
		)

		if _, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(
				firstMessageID,
				runID,
				0x70,
				now,
			),
		); err != nil {
			t.Fatalf("首个分析插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(
				secondMessageID,
				runID,
				0x71,
				now,
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"idx_message_vision_analyses_agent_run_unique",
		)
	})
}

// TestAIImageSchema_VisionAnalysesBoundaries 校验 JSON 与投影的长度边界。
func TestAIImageSchema_VisionAnalysesBoundaries(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Millisecond)

	// 先测量 jsonb 的规范化文本长度，再据此构造恰好落在边界的值；
	// 不允许只按推算的 repeat 长度认定数据正好位于边界。
	var baseLength int
	if err := pool.QueryRow(
		ctx,
		"SELECT octet_length(jsonb_build_object('k', '')::text)",
	).Scan(&baseLength); err != nil {
		t.Fatalf("测量 JSON 基准长度失败：%s", describeAIImageSchemaError(err))
	}

	buildJSON := func(t *testing.T, filler int) string {
		t.Helper()

		var value string
		if err := pool.QueryRow(
			ctx,
			"SELECT jsonb_build_object('k', repeat('x', $1::int))::text",
			filler,
		).Scan(&value); err != nil {
			t.Fatalf("构造边界 JSON 失败：%s", describeAIImageSchemaError(err))
		}

		var length int
		if err := pool.QueryRow(
			ctx,
			"SELECT octet_length($1::jsonb::text)",
			value,
		).Scan(&length); err != nil {
			t.Fatalf("复测边界 JSON 长度失败：%s", describeAIImageSchemaError(err))
		}

		if length != filler+baseLength {
			t.Fatalf(
				"边界 JSON 实际长度 %d，期望 %d，测试前提不成立",
				length,
				filler+baseLength,
			)
		}

		return value
	}

	legalJSON := buildJSON(t, 65536-baseLength)

	var legalLength int
	if err := pool.QueryRow(
		ctx,
		"SELECT octet_length($1::jsonb::text)",
		legalJSON,
	).Scan(&legalLength); err != nil {
		t.Fatalf("测量合法 JSON 长度失败：%s", describeAIImageSchemaError(err))
	}

	if legalLength != 65536 {
		t.Fatalf("合法 JSON 长度为 %d，期望恰好 65536", legalLength)
	}

	overlongJSON := buildJSON(t, 65536-baseLength+1)

	var overlongLength int
	if err := pool.QueryRow(
		ctx,
		"SELECT octet_length($1::jsonb::text)",
		overlongJSON,
	).Scan(&overlongLength); err != nil {
		t.Fatalf("测量超限 JSON 长度失败：%s", describeAIImageSchemaError(err))
	}

	if overlongLength != 65537 {
		t.Fatalf("超限 JSON 长度为 %d，期望恰好 65537", overlongLength)
	}

	t.Run("恰好 65536 字节的分析合法", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-json-legal",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x80, now)
		row.analysisJSON = legalJSON

		if _, err := insertAIImageSchemaAnalysis(t, pool, row); err != nil {
			t.Fatalf("边界合法分析插入失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("65537 字节的分析被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-json-overlong",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x81, now)
		row.analysisJSON = overlongJSON

		_, err := insertAIImageSchemaAnalysis(t, pool, row)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaCheckViolation,
			"message_vision_analyses_analysis_json_check",
		)
	})

	legalProjection := strings.Repeat("x", 4000)

	var legalProjectionLength int
	if err := pool.QueryRow(
		ctx,
		"SELECT char_length($1)",
		legalProjection,
	).Scan(&legalProjectionLength); err != nil {
		t.Fatalf("测量精简投影长度失败：%s", describeAIImageSchemaError(err))
	}

	if legalProjectionLength != 4000 {
		t.Fatalf(
			"精简投影长度为 %d，期望恰好 4000",
			legalProjectionLength,
		)
	}

	overlongProjection := strings.Repeat("x", 4001)

	var overlongProjectionLength int
	if err := pool.QueryRow(
		ctx,
		"SELECT char_length($1)",
		overlongProjection,
	).Scan(&overlongProjectionLength); err != nil {
		t.Fatalf("测量超限精简投影长度失败：%s", describeAIImageSchemaError(err))
	}

	if overlongProjectionLength != 4001 {
		t.Fatalf(
			"超限精简投影长度为 %d，期望恰好 4001",
			overlongProjectionLength,
		)
	}

	t.Run("恰好 4000 字符的精简投影合法", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-projection-legal",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x82, now)
		row.compactProjection = legalProjection

		if _, err := insertAIImageSchemaAnalysis(t, pool, row); err != nil {
			t.Fatalf("边界合法精简投影插入失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("4001 字符的精简投影被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-projection-overlong",
			now,
		)

		row := aiImageSchemaAnalysisRowBase(messageID, runID, 0x83, now)
		row.compactProjection = overlongProjection

		// 超长值先被列类型 VARCHAR(4000) 拦下，报 22001 而不是检查约束；
		// 上限语义由约束定义测试直接核对。
		_, err := insertAIImageSchemaAnalysis(t, pool, row)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaStringTooLong,
			"",
		)
	})
}

// TestAIImageSchema_VisionAnalysesDeleteBehavior 校验分析的外键删除行为。
func TestAIImageSchema_VisionAnalysesDeleteBehavior(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("删除消息级联删除分析", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-cascade",
			now,
		)

		analysisID, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(messageID, runID, 0x90, now),
		)
		if err != nil {
			t.Fatalf("分析插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM messages WHERE id = $1::uuid",
			messageID,
		); err != nil {
			t.Fatalf("删除消息失败：%s", describeAIImageSchemaError(err))
		}

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM message_vision_analyses WHERE id = $1::uuid",
			analysisID,
		); count != 0 {
			t.Fatalf("消息删除后仍剩 %d 条分析", count)
		}
	})

	t.Run("删除运行只置空来源指针", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-set-null",
			now,
		)

		analysisID, err := insertAIImageSchemaAnalysis(
			t,
			pool,
			aiImageSchemaAnalysisRowBase(messageID, runID, 0x91, now),
		)
		if err != nil {
			t.Fatalf("分析插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM agent_runs WHERE id = $1::uuid",
			runID,
		); err != nil {
			t.Fatalf("删除运行失败：%s", describeAIImageSchemaError(err))
		}

		var agentRunID *string

		err = pool.QueryRow(
			ctx,
			`
			SELECT agent_run_id::text
			FROM message_vision_analyses
			WHERE id = $1::uuid
			`,
			analysisID,
		).Scan(&agentRunID)
		if err != nil {
			t.Fatalf("读取分析失败：%s", describeAIImageSchemaError(err))
		}

		if agentRunID != nil {
			t.Fatal("运行删除后来源指针未置空")
		}
	})
}

// TestAIImageSchema_ClarificationsStateAndUniqueness 校验澄清状态与唯一性。
func TestAIImageSchema_ClarificationsStateAndUniqueness(t *testing.T) {
	pool := setupTestDB(t)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("三种状态合法组合均可插入", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		pendingMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		resolvedMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)
		abandonedMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			3,
		)

		pending := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			pendingMessageID,
			now,
		)
		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			pending,
		); err != nil {
			t.Fatalf("pending 插入失败：%s", describeAIImageSchemaError(err))
		}

		resolved := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			resolvedMessageID,
			now,
		)
		resolved.status = model.ImageClarificationStatusResolved
		resolved.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
		resolved.answerRequestID = aiImageSchemaStringPtr(
			"answer-" + fixture.conversationID,
		)
		resolved.continuationRequestID = aiImageSchemaStringPtr(
			"continue-" + fixture.conversationID,
		)
		resolved.resolvedAt = aiImageSchemaTimePtr(now.Add(time.Minute))

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			resolved,
		); err != nil {
			t.Fatalf("resolved 插入失败：%s", describeAIImageSchemaError(err))
		}

		abandoned := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			abandonedMessageID,
			now,
		)
		abandoned.status = model.ImageClarificationStatusAbandoned
		abandoned.resolvedAt = aiImageSchemaTimePtr(now.Add(time.Minute))

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			abandoned,
		); err != nil {
			t.Fatalf("abandoned 插入失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("非法字段组合被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		tests := []struct {
			name       string
			mutate     func(*aiImageSchemaClarificationRow)
			constraint string
		}{
			{
				"pending 带回答",
				func(row *aiImageSchemaClarificationRow) {
					row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
				},
				"image_clarifications_state_check",
			},
			{
				"pending 带回答请求编号",
				func(row *aiImageSchemaClarificationRow) {
					row.answerRequestID = aiImageSchemaStringPtr("answer-pending")
				},
				"image_clarifications_state_check",
			},
			{
				"pending 带继续运行请求编号",
				func(row *aiImageSchemaClarificationRow) {
					row.continuationRequestID = aiImageSchemaStringPtr("continue-pending")
				},
				"image_clarifications_state_check",
			},
			{
				"pending 带终止时间",
				func(row *aiImageSchemaClarificationRow) {
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_state_check",
			},
			{
				"resolved 缺回答",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerRequestID = aiImageSchemaStringPtr("answer-missing")
					row.continuationRequestID = aiImageSchemaStringPtr(
						"continue-missing",
					)
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_state_check",
			},
			{
				"resolved 缺回答请求编号",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
					row.continuationRequestID = aiImageSchemaStringPtr(
						"continue-missing-answer",
					)
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_state_check",
			},
			{
				"resolved 缺继续运行请求编号",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
					row.answerRequestID = aiImageSchemaStringPtr(
						"answer-missing-continue",
					)
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_state_check",
			},
			{
				"resolved 缺终止时间",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
					row.answerRequestID = aiImageSchemaStringPtr(
						"answer-missing-resolved",
					)
					row.continuationRequestID = aiImageSchemaStringPtr(
						"continue-missing-resolved",
					)
				},
				"image_clarifications_state_check",
			},
			{
				"abandoned 缺终止时间",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusAbandoned
				},
				"image_clarifications_state_check",
			},
			{
				"abandoned 带继续运行请求编号",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusAbandoned
					row.continuationRequestID = aiImageSchemaStringPtr(
						"continue-abandoned",
					)
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_state_check",
			},
			{
				"空澄清问题",
				func(row *aiImageSchemaClarificationRow) {
					row.questionContent = " "
				},
				"image_clarifications_question_content_check",
			},
			{
				"空回答",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerContent = aiImageSchemaStringPtr("  ")
					row.answerRequestID = aiImageSchemaStringPtr("answer-blank")
					row.continuationRequestID = aiImageSchemaStringPtr(
						"continue-blank",
					)
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_answer_content_check",
			},
			{
				"继续运行请求编号为空串",
				func(row *aiImageSchemaClarificationRow) {
					row.status = model.ImageClarificationStatusResolved
					row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
					row.answerRequestID = aiImageSchemaStringPtr(
						"answer-empty-continue",
					)
					row.continuationRequestID = aiImageSchemaStringPtr("")
					row.resolvedAt = aiImageSchemaTimePtr(row.createdAt)
				},
				"image_clarifications_continuation_request_id_check",
			},
		}

		for index, test := range tests {
			messageID := createAIImageSchemaUserMessage(
				t,
				pool,
				fixture.conversationID,
				int64(index+10),
			)

			row := aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaClarification(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaCheckViolation,
				test.constraint,
			)
		}
	})

	t.Run("非法状态被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		row := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			messageID,
			now,
		)
		row.status = "closed"

		// 非法取值同时违反取值枚举与状态组合，服务器报哪一条取决于约束求值
		// 顺序，因此这里只要求二者之一；枚举本身由约束定义测试直接核对。
		_, err := insertAIImageSchemaClarification(t, pool, row)
		requireAIImageSchemaErrorNameIn(
			t,
			err,
			aiImageSchemaCheckViolation,
			"image_clarifications_status_check",
			"image_clarifications_state_check",
		)
	})

	t.Run("回答请求编号超长被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		overlongRequestID := strings.Repeat("a", 101)

		var requestIDLength int
		if err := pool.QueryRow(
			context.Background(),
			"SELECT char_length($1)",
			overlongRequestID,
		).Scan(&requestIDLength); err != nil {
			t.Fatalf("测量请求编号长度失败：%s", describeAIImageSchemaError(err))
		}

		if requestIDLength != 101 {
			t.Fatalf(
				"请求编号长度为 %d，期望恰好 101",
				requestIDLength,
			)
		}

		row := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			messageID,
			now,
		)
		row.status = model.ImageClarificationStatusResolved
		row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
		row.answerRequestID = aiImageSchemaStringPtr(overlongRequestID)
		row.continuationRequestID = aiImageSchemaStringPtr(
			"continue-too-long",
		)
		row.resolvedAt = aiImageSchemaTimePtr(now.Add(time.Minute))

		// 超长值先被列类型 VARCHAR(100) 拦下，报 22001 而不是检查约束；
		// 上限语义由约束定义测试直接核对。
		_, err := insertAIImageSchemaClarification(t, pool, row)
		requireAIImageSchemaError(t, err, aiImageSchemaStringTooLong, "")
	})

	t.Run("同一会话第二条待处理被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		firstMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		secondMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				firstMessageID,
				now,
			),
		); err != nil {
			t.Fatalf("首个 pending 插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				secondMessageID,
				now,
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"idx_image_clarifications_pending_conversation",
		)
	})

	t.Run("首条终态后允许其他来源的待处理", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		firstMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		secondMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)

		firstID, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				firstMessageID,
				now,
			),
		)
		if err != nil {
			t.Fatalf("首个 pending 插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = pool.Exec(
			context.Background(),
			`
			UPDATE image_clarifications
			SET
				status = $2,
				answer_content = $3,
				answer_request_id = $4,
				continuation_request_id = $5,
				resolved_at = $6,
				updated_at = $6
			WHERE id = $1::uuid
			`,
			firstID,
			model.ImageClarificationStatusResolved,
			"第 3 题是求导",
			"answer-"+fixture.conversationID+"-first",
			"continue-"+fixture.conversationID+"-first",
			now.Add(time.Minute),
		)
		if err != nil {
			t.Fatalf("更新首条澄清失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				secondMessageID,
				now,
			),
		); err != nil {
			t.Fatalf("终态后新 pending 插入失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("同一来源消息第二条澄清被拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			),
		); err != nil {
			t.Fatalf("首条澄清插入失败：%s", describeAIImageSchemaError(err))
		}

		second := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			messageID,
			now,
		)
		second.status = model.ImageClarificationStatusAbandoned
		second.resolvedAt = aiImageSchemaTimePtr(now.Add(time.Minute))

		_, err := insertAIImageSchemaClarification(t, pool, second)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"image_clarifications_source_message_id_key",
		)
	})

	t.Run("两类请求编号分别唯一", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)

		firstMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		secondMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			2,
		)
		thirdMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			3,
		)
		fourthMessageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			4,
		)

		resolvedRow := func(
			messageID string,
			answerRequestID string,
			continuationRequestID string,
		) aiImageSchemaClarificationRow {
			row := aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			)
			row.status = model.ImageClarificationStatusResolved
			row.answerContent = aiImageSchemaStringPtr("第 3 题是求导")
			row.answerRequestID = aiImageSchemaStringPtr(answerRequestID)
			row.continuationRequestID = aiImageSchemaStringPtr(
				continuationRequestID,
			)
			row.resolvedAt = aiImageSchemaTimePtr(now.Add(time.Minute))

			return row
		}

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			resolvedRow(
				firstMessageID,
				"answer-shared-request",
				"continue-first",
			),
		); err != nil {
			t.Fatalf("首条 resolved 插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err := insertAIImageSchemaClarification(
			t,
			pool,
			resolvedRow(
				secondMessageID,
				"answer-shared-request",
				"continue-second",
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"idx_image_clarifications_answer_request_id_unique",
		)

		if _, err := insertAIImageSchemaClarification(
			t,
			pool,
			resolvedRow(
				thirdMessageID,
				"answer-third",
				"continue-shared-request",
			),
		); err != nil {
			t.Fatalf("第三条 resolved 插入失败：%s", describeAIImageSchemaError(err))
		}

		_, err = insertAIImageSchemaClarification(
			t,
			pool,
			resolvedRow(
				fourthMessageID,
				"answer-fourth",
				"continue-shared-request",
			),
		)
		requireAIImageSchemaError(
			t,
			err,
			aiImageSchemaUniqueViolation,
			"idx_image_clarifications_continuation_request_id_unique",
		)
	})
}

// TestAIImageSchema_ClarificationsDeleteBehavior 校验澄清的外键删除行为。
func TestAIImageSchema_ClarificationsDeleteBehavior(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("删除会话级联删除澄清", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		clarificationID, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			),
		)
		if err != nil {
			t.Fatalf("澄清插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM conversations WHERE id = $1::uuid",
			fixture.conversationID,
		); err != nil {
			t.Fatalf("删除会话失败：%s", describeAIImageSchemaError(err))
		}

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM image_clarifications WHERE id = $1::uuid",
			clarificationID,
		); count != 0 {
			t.Fatalf("会话删除后仍剩 %d 条澄清", count)
		}
	})

	t.Run("删除来源消息级联删除澄清", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		clarificationID, err := insertAIImageSchemaClarification(
			t,
			pool,
			aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			),
		)
		if err != nil {
			t.Fatalf("澄清插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM messages WHERE id = $1::uuid",
			messageID,
		); err != nil {
			t.Fatalf("删除消息失败：%s", describeAIImageSchemaError(err))
		}

		if count := aiImageSchemaCount(
			t,
			pool,
			"SELECT COUNT(*) FROM image_clarifications WHERE id = $1::uuid",
			clarificationID,
		); count != 0 {
			t.Fatalf("消息删除后仍剩 %d 条澄清", count)
		}
	})

	t.Run("删除来源运行只置空指针", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)
		runID := insertAIImageSchemaRun(
			t,
			pool,
			fixture.conversationID,
			"run-"+fixture.conversationID+"-clarification",
			now,
		)

		row := aiImageSchemaClarificationRowBase(
			fixture.conversationID,
			messageID,
			now,
		)
		row.sourceRunID = aiImageSchemaStringPtr(runID)

		clarificationID, err := insertAIImageSchemaClarification(t, pool, row)
		if err != nil {
			t.Fatalf("澄清插入失败：%s", describeAIImageSchemaError(err))
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM agent_runs WHERE id = $1::uuid",
			runID,
		); err != nil {
			t.Fatalf("删除运行失败：%s", describeAIImageSchemaError(err))
		}

		var sourceRunID *string

		err = pool.QueryRow(
			ctx,
			`
			SELECT source_run_id::text
			FROM image_clarifications
			WHERE id = $1::uuid
			`,
			clarificationID,
		).Scan(&sourceRunID)
		if err != nil {
			t.Fatalf("读取澄清失败：%s", describeAIImageSchemaError(err))
		}

		if sourceRunID != nil {
			t.Fatal("运行删除后来源指针未置空")
		}
	})

	t.Run("不存在的会话、消息或运行被外键拒绝", func(t *testing.T) {
		fixture := createAIImageSchemaFixture(t, pool)
		messageID := createAIImageSchemaUserMessage(
			t,
			pool,
			fixture.conversationID,
			1,
		)

		missingID := "00000000-0000-4000-8000-000000000003"

		tests := []struct {
			name       string
			mutate     func(*aiImageSchemaClarificationRow)
			constraint string
		}{
			{
				"不存在的会话",
				func(row *aiImageSchemaClarificationRow) {
					row.conversationID = missingID
				},
				"image_clarifications_conversation_id_fkey",
			},
			{
				"不存在的来源消息",
				func(row *aiImageSchemaClarificationRow) {
					row.sourceMessageID = missingID
				},
				"image_clarifications_source_message_id_fkey",
			},
			{
				"不存在的来源运行",
				func(row *aiImageSchemaClarificationRow) {
					row.sourceRunID = aiImageSchemaStringPtr(missingID)
				},
				"image_clarifications_source_run_id_fkey",
			},
		}

		for _, test := range tests {
			row := aiImageSchemaClarificationRowBase(
				fixture.conversationID,
				messageID,
				now,
			)
			test.mutate(&row)

			_, err := insertAIImageSchemaClarification(t, pool, row)
			requireAIImageSchemaError(
				t,
				err,
				aiImageSchemaForeignKeyViolation,
				test.constraint,
			)
		}
	})
}

// TestAIImageSchema_SecurityFieldsAbsent 反向检查安全字段不存在。
func TestAIImageSchema_SecurityFieldsAbsent(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	forbidden := []string{
		"signed_url",
		"preview_url",
		"base64",
		"raw_model_response",
		"reasoning_content",
	}

	t.Run("数据库目录不含安全字段", func(t *testing.T) {
		rows, err := pool.Query(
			ctx,
			`
			SELECT table_name, column_name
			FROM information_schema.columns
			WHERE table_schema = 'public'
				AND table_name IN (
					'ai_images',
					'message_images',
					'message_vision_analyses',
					'image_clarifications'
				)
			`,
		)
		if err != nil {
			t.Fatalf("读取列目录失败：%s", describeAIImageSchemaError(err))
		}
		defer rows.Close()

		for rows.Next() {
			var table, column string
			if err := rows.Scan(&table, &column); err != nil {
				t.Fatalf("读取列名失败：%s", describeAIImageSchemaError(err))
			}

			lowered := strings.ToLower(column)
			for _, token := range forbidden {
				if strings.Contains(lowered, token) {
					t.Fatalf("表 %s 的列 %s 命中安全字段黑名单", table, column)
				}
			}
		}

		if err := rows.Err(); err != nil {
			t.Fatalf("遍历列目录失败：%s", describeAIImageSchemaError(err))
		}
	})

	t.Run("Go 模型不含安全字段", func(t *testing.T) {
		models := []any{
			model.AIImage{},
			model.MessageImage{},
			model.MessageVisionAnalysis{},
			model.ImageClarification{},
		}

		for _, value := range models {
			valueType := reflect.TypeOf(value)
			for index := 0; index < valueType.NumField(); index++ {
				fieldName := strings.ToLower(
					valueType.Field(index).Name,
				)
				for _, token := range forbidden {
					if strings.Contains(fieldName, token) {
						t.Fatalf(
							"模型 %s 的字段 %s 命中安全字段黑名单",
							valueType.Name(),
							valueType.Field(index).Name,
						)
					}
				}
			}
		}
	})
}

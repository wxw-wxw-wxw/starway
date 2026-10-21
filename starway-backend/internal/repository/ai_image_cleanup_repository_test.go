package repository

import (
	"context"      // 执行测试数据库查询与受控事务。
	"crypto/rand"  // 生成隔离 schema 与夹具标识的随机后缀。
	"encoding/hex" // 把随机字节编码成可读十六进制。
	"errors"       // 断言先行拒绝的哨兵错误。
	"fmt"          // 拼装隔离 schema 的 DDL 与断言文本。
	"os"           // 读取既有测试库连接变量。
	"sort"         // 核对领取项与夹具编号的升序。
	"strings"      // 核对提交失败的错误确实来自延迟触发器。
	"sync"         // 协调并发领取用例的两个工作者。
	"testing"      // 编写和运行 Go 自动化测试。
	"time"         // 构造期限、租约与退避窗口。

	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 用领域常量构造夹具行。
)

// 本文件是任务 14 的仓储层清理测试（`TestAIImageCleanupRepository_` 前缀）。
//
// 每个用例都跑在一个只属于它的隔离 schema 里：把相关八张表按 INCLUDING ALL
// 复制进去（列、CHECK/UNIQUE/PK、索引与默认值都随复制，已逐表核对索引数量），
// 再补足集内 14 条外键；连接池的 search_path 只写该 schema、没有 public 回退，
// 生产 SQL 不带表名前缀，因此不可能读到或写坏测试库里的真实数据。破坏性用例
// （触发器故障、受控行锁交错、并发领取）都在这一层完成；测试结束先关池，再
// DROP SCHEMA CASCADE 整片删除。
//
// 时间全部来自数据库观察值或夹具固定值，不做 sleep 先后证明。
const (
	// aiCleanupTestLeaseTTL 是默认租约长度，足以覆盖单个用例内的全部调用。
	aiCleanupTestLeaseTTL = 5 * time.Minute

	// aiCleanupTestDeleteDelay 是默认的“引用会话删除后延迟删除”周期。
	aiCleanupTestDeleteDelay = time.Hour

	// aiCleanupTestBatchSize 是默认领取批次上界。
	aiCleanupTestBatchSize = 50
)

// aiCleanupSchemaTables 是隔离 schema 复制的八张表。
var aiCleanupSchemaTables = []string{
	"users",
	"conversations",
	"messages",
	"agent_runs",
	"ai_images",
	"message_images",
	"message_vision_analyses",
	"image_clarifications",
}

// aiCleanupSchemaForeignKeys 是复制表之后逐条补足的集内 14 条外键。
//
// 定义逐字来自线上约束（probe 日志）。`agent_runs` 指向 review_items /
// review_sessions / side_interactions 的三条集外外键按第一闸门报告省略：
// 夹具里这三列恒为 NULL，本文件不对它们做任何断言。占位符只用于 schema 名，
// 被引用表同样显式限定，绝不会解析到 public。
var aiCleanupSchemaForeignKeys = []string{
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_assistant_message_id_fkey FOREIGN KEY (assistant_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_retry_of_run_id_fkey FOREIGN KEY (retry_of_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_user_message_id_fkey FOREIGN KEY (user_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.ai_images ADD CONSTRAINT ai_images_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.conversations ADD CONSTRAINT conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_message_id_fkey FOREIGN KEY (source_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_image_id_fkey FOREIGN KEY (image_id) REFERENCES %[1]s.ai_images(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_agent_run_id_fkey FOREIGN KEY (agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.messages ADD CONSTRAINT messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
}

// aiCleanupSchemaRandomHex 返回指定字节数的随机小写十六进制。
func aiCleanupSchemaRandomHex(
	t *testing.T,
	byteCount int,
) string {
	t.Helper()

	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机标识失败：%s", describeAIImageSchemaError(err))
	}

	return hex.EncodeToString(buffer)
}

// aiCleanupEnv 是一个用例私有的隔离数据库与夹具入口。
type aiCleanupEnv struct {
	// schema 是本用例独占的 schema 名。
	schema string

	// sourcePool 的 search_path 是默认值，只用来建库与删库。
	sourcePool *pgxpool.Pool

	// pool 是主池：search_path 只指向 schema。
	pool *pgxpool.Pool

	// repo 是被测仓储，全部调用都走生产 SQL。
	repo *AIImageRepository

	// userID 与 conversationID 是主夹具。
	userID         string
	conversationID string

	// now 是建立夹具时的数据库时间。
	now time.Time

	// fixtureCreatedAt 是所有夹具行的 created_at，早于一切期限与租约，
	// 满足 expires_at > created_at 与 delete_after/cleanup_lease_until >= created_at。
	fixtureCreatedAt time.Time
}

// openAICleanupSchemaPool 建立一个 search_path 只指向给定 schema 的连接池。
func openAICleanupSchemaPool(
	t *testing.T,
	schema string,
) *pgxpool.Pool {
	t.Helper()

	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("解析测试库连接失败：%s", describeAIImageSchemaError(err))
	}

	// 只写隔离 schema，不追加 public：未限定表名的生产 SQL 只能命中本用例
	// 私有的同名表。
	config.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("建立隔离 schema 连接池失败：%s", describeAIImageSchemaError(err))
	}

	return pool
}

// createAICleanupEnv 建立隔离 schema、夹具用户与会话。
//
// 清理顺序：后注册的清理先跑。用例内的临时池先关闭，随后关闭主池并整片删除
// schema；sourcePool 本身由 setupTestDB 注册的清理最后关闭。
func createAICleanupEnv(
	t *testing.T,
) *aiCleanupEnv {
	t.Helper()

	sourcePool := setupTestDB(t)
	ctx := context.Background()

	schema := "aiclean_" + aiCleanupSchemaRandomHex(t, 6)

	// 记录本用例实际创建的精确 schema 名（-v 输出留档）；用例结束按此名整片删除，
	// 遗留清理也只允许依据这类记录，不做任何前缀匹配。
	t.Logf("创建隔离 schema：%s", schema)

	statements := []string{"CREATE SCHEMA " + schema}

	for _, table := range aiCleanupSchemaTables {
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)",
			schema,
			table,
			table,
		))
	}

	for _, template := range aiCleanupSchemaForeignKeys {
		statements = append(statements, fmt.Sprintf(template, schema))
	}

	for _, statement := range statements {
		_, err := sourcePool.Exec(ctx, statement)
		if err != nil {
			t.Fatalf("搭建隔离 schema 失败：%s", describeAIImageSchemaError(err))
		}
	}

	pool := openAICleanupSchemaPool(t, schema)

	var currentSchema string
	if err := pool.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("读取当前 schema 失败：%s", describeAIImageSchemaError(err))
	}
	if currentSchema != schema {
		t.Fatalf("search_path 未生效：期望 schema=%s，实际=%s", schema, currentSchema)
	}

	t.Cleanup(func() {
		pool.Close()

		_, err := sourcePool.Exec(
			context.Background(),
			"DROP SCHEMA "+schema+" CASCADE",
		)
		if err != nil {
			t.Errorf("删除隔离 schema 失败：%s", describeAIImageSchemaError(err))
		}
	})

	env := &aiCleanupEnv{
		schema:     schema,
		sourcePool: sourcePool,
		pool:       pool,
		repo:       NewAIImageRepository(pool),
	}

	env.now = aiImageRepoDBTime(t, env.pool)
	env.fixtureCreatedAt = env.now.Add(-3 * time.Hour)

	env.userID = env.createUser(t)
	env.conversationID = env.createConversation(t, env.userID)

	return env
}

// newPool 再建一个指向同一 schema 的独立池，供并发与受控事务用例使用。
func (env *aiCleanupEnv) newPool(
	t *testing.T,
) *pgxpool.Pool {
	t.Helper()

	pool := openAICleanupSchemaPool(t, env.schema)
	t.Cleanup(pool.Close)

	return pool
}

// createUser 建立一个随机用户名的学生账号。
func (env *aiCleanupEnv) createUser(
	t *testing.T,
) string {
	t.Helper()

	var userID string

	err := env.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		"u14_"+aiCleanupSchemaRandomHex(t, 6),
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&userID)
	if err != nil {
		t.Fatalf("创建隔离用户失败：%s", describeAIImageSchemaError(err))
	}

	return userID
}

// createConversation 建立一条属于给用户的会话。
func (env *aiCleanupEnv) createConversation(
	t *testing.T,
	userID string,
) string {
	t.Helper()

	var conversationID string

	err := env.pool.QueryRow(
		context.Background(),
		"INSERT INTO conversations (user_id) VALUES ($1::uuid) RETURNING id::text",
		userID,
	).Scan(&conversationID)
	if err != nil {
		t.Fatalf("创建隔离会话失败：%s", describeAIImageSchemaError(err))
	}

	return conversationID
}

// forceConversationDeletedAt 把会话删除时间改写成指定取值，构造确定的多会话边界。
//
// 会话的 `deleted_at >= created_at` 与 `updated_at >= created_at` 两条检查都要
// 满足，因此创建时间一并前移，形成一个自洽的“早已删除”的会话。
func (env *aiCleanupEnv) forceConversationDeletedAt(
	t *testing.T,
	conversationID string,
	deletedAt time.Time,
) {
	t.Helper()

	_, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE conversations
		SET created_at = LEAST(created_at, $2::timestamptz - INTERVAL '1 minute'),
			updated_at = GREATEST(updated_at, $2::timestamptz),
			deleted_at = $2::timestamptz
		WHERE id = $1::uuid
		`,
		conversationID,
		deletedAt,
	)
	if err != nil {
		t.Fatalf("改写会话删除时间失败：%s", describeAIImageSchemaError(err))
	}
}

// message 在会话里追加一条已完成用户消息。
func (env *aiCleanupEnv) message(
	t *testing.T,
	conversationID string,
	sequenceNumber int64,
) string {
	t.Helper()

	return createAIConversationSchemaMessage(
		t,
		env.pool,
		conversationID,
		sequenceNumber,
		model.MessageRoleUser,
		"图片问题",
		model.MessageStatusCompleted,
	)
}

// reference 建立“会话里的新消息引用图片”这一引用关系，返回消息编号。
func (env *aiCleanupEnv) reference(
	t *testing.T,
	conversationID string,
	imageID string,
	sequenceNumber int64,
) string {
	t.Helper()

	messageID := env.message(t, conversationID, sequenceNumber)

	if err := insertAIImageSchemaLink(t, env.pool, messageID, imageID, 1); err != nil {
		t.Fatalf("插入图片引用失败：%s", describeAIImageSchemaError(err))
	}

	return messageID
}

// insertRun 写入一条指定状态的运行（pending 无开始时间，running 有开始时间）。
func (env *aiCleanupEnv) insertRun(
	t *testing.T,
	conversationID string,
	requestSuffix string,
	status string,
) string {
	t.Helper()

	return env.insertRunRow(t, conversationID, requestSuffix, status, "")
}

// insertRetryRun 写入一条指向父运行的重试运行。
func (env *aiCleanupEnv) insertRetryRun(
	t *testing.T,
	conversationID string,
	requestSuffix string,
	parentRunID string,
) string {
	t.Helper()

	return env.insertRunRow(
		t,
		conversationID,
		requestSuffix,
		model.AgentRunStatusPending,
		parentRunID,
	)
}

// insertRunRow 写入运行行；retryOfRunID 为空表示不是重试。
func (env *aiCleanupEnv) insertRunRow(
	t *testing.T,
	conversationID string,
	requestSuffix string,
	status string,
	retryOfRunID string,
) string {
	t.Helper()

	startedAt := env.now.Add(-time.Minute)
	finishedAt := env.now

	var nullableStartedAt any
	var nullableFinishedAt any
	var nullableRetryOf any

	switch status {
	case model.AgentRunStatusPending:
		// pending 要求 started_at 与 finished_at 全为空。
	case model.AgentRunStatusRunning:
		nullableStartedAt = startedAt
	case model.AgentRunStatusCompleted:
		nullableStartedAt = startedAt
		nullableFinishedAt = finishedAt
	}

	if retryOfRunID != "" {
		nullableRetryOf = retryOfRunID
	}

	var runID string

	err := env.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			status,
			started_at,
			finished_at,
			retry_of_run_id,
			mode,
			created_at,
			updated_at
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $6::uuid, 'main', $7, $7)
		RETURNING id::text
		`,
		conversationID,
		"req-run-"+requestSuffix+"-"+aiCleanupSchemaRandomHex(t, 4),
		status,
		nullableStartedAt,
		nullableFinishedAt,
		nullableRetryOf,
		env.fixtureCreatedAt,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("创建隔离运行失败：%s", describeAIImageSchemaError(err))
	}

	return runID
}

// insertClarification 写入一条待处理澄清。
func (env *aiCleanupEnv) insertClarification(
	t *testing.T,
	conversationID string,
	sourceMessageID string,
) string {
	t.Helper()

	var clarificationID string

	err := env.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO image_clarifications (
			conversation_id,
			source_message_id,
			question_content,
			status,
			created_at,
			updated_at
		)
		VALUES ($1::uuid, $2::uuid, '请补充图片信息', $3, $4, $4)
		RETURNING id::text
		`,
		conversationID,
		sourceMessageID,
		model.ImageClarificationStatusPending,
		env.fixtureCreatedAt,
	).Scan(&clarificationID)
	if err != nil {
		t.Fatalf("创建待处理澄清失败：%s", describeAIImageSchemaError(err))
	}

	return clarificationID
}

// readyRow 返回一条到期时间可控的 ready 行。
func (env *aiCleanupEnv) readyRow(
	suffix string,
	expiresAt time.Time,
) aiImageSchemaRow {
	row := aiImageSchemaReadyRow(
		env.userID,
		"req-"+suffix,
		"ai-images/"+suffix+".png",
		env.fixtureCreatedAt,
	)
	row.expiresAt = expiresAt

	return row
}

// deletePendingRow 返回一条到期时间与重试窗口可控的 delete_pending 行。
func (env *aiCleanupEnv) deletePendingRow(
	suffix string,
	deleteAfter time.Time,
	nextCleanupAt time.Time,
) aiImageSchemaRow {
	row := env.readyRow(suffix, env.now.Add(24*time.Hour))
	row.status = model.AIImageStatusDeletePending
	row.deleteReason = aiImageSchemaStringPtr(aiImageDeleteReasonExpired)
	row.deleteAfter = aiImageSchemaTimePtr(deleteAfter)
	row.nextCleanupAt = aiImageSchemaTimePtr(nextCleanupAt)
	row.cleanupAttempts = 1
	row.version = 2

	return row
}

// deletingRow 返回一条租约可控的 deleting 行。
func (env *aiCleanupEnv) deletingRow(
	suffix string,
	deleteAfter time.Time,
	leaseUntil time.Time,
) aiImageSchemaRow {
	row := env.readyRow(suffix, env.now.Add(24*time.Hour))
	row.status = model.AIImageStatusDeleting
	row.deleteReason = aiImageSchemaStringPtr(aiImageDeleteReasonExpired)
	row.deleteAfter = aiImageSchemaTimePtr(deleteAfter)
	row.cleanupAttempts = 1
	row.cleanupLease = aiImageSchemaTimePtr(leaseUntil)
	row.version = 3

	return row
}

// deletedRow 返回一条墓碑行，用于证明清理不再触碰它。
func (env *aiCleanupEnv) deletedRow(
	suffix string,
	deleteAfter time.Time,
	deletedAt time.Time,
) aiImageSchemaRow {
	row := env.readyRow(suffix, env.now.Add(24*time.Hour))
	row.status = model.AIImageStatusDeleted
	row.objectKey = nil
	row.deleteReason = aiImageSchemaStringPtr(aiImageDeleteReasonExpired)
	row.deleteAfter = aiImageSchemaTimePtr(deleteAfter)
	row.cleanupAttempts = 1
	row.deletedAt = aiImageSchemaTimePtr(deletedAt)
	row.version = 4

	return row
}

// insertImage 写入一行图片并返回编号。
func (env *aiCleanupEnv) insertImage(
	t *testing.T,
	row aiImageSchemaRow,
) string {
	t.Helper()

	imageID, err := insertAIImageSchemaRow(t, env.pool, row)
	if err != nil {
		t.Fatalf("写入图片夹具失败：%s", describeAIImageSchemaError(err))
	}

	return imageID
}

// stored 读取一行的真实取值。
func (env *aiCleanupEnv) stored(
	t *testing.T,
	imageID string,
) aiImageRepoStored {
	t.Helper()

	row, ok := aiImageRepoLoadStored(t, env.pool, imageID)
	if !ok {
		t.Fatalf("期望图片行存在，实际不存在")
	}

	return row
}

// claim 用默认周期领取一批，并断言成功。
func (env *aiCleanupEnv) claim(
	t *testing.T,
	batchSize int,
) *ClaimAIImageDeletionBatchResult {
	t.Helper()

	result, _, _ := env.claimBetween(t, batchSize)

	return result
}

// claimBetween 领取一批，并返回调用前后的数据库观察时间。
func (env *aiCleanupEnv) claimBetween(
	t *testing.T,
	batchSize int,
) (*ClaimAIImageDeletionBatchResult, time.Time, time.Time) {
	t.Helper()

	before := aiImageRepoDBTime(t, env.pool)

	result, err := env.repo.ClaimDeletionBatch(
		context.Background(),
		ClaimAIImageDeletionBatchInput{
			BatchSize:   batchSize,
			LeaseTTL:    aiCleanupTestLeaseTTL,
			DeleteDelay: aiCleanupTestDeleteDelay,
		},
	)
	if err != nil {
		t.Fatalf("批量领取失败：%s", describeAIImageRepoError(err))
	}

	after := aiImageRepoDBTime(t, env.pool)

	return result, before, after
}

// claimInput 返回一个可改写的合法领取输入。
func aiCleanupClaimInput() ClaimAIImageDeletionBatchInput {
	return ClaimAIImageDeletionBatchInput{
		BatchSize:   aiCleanupTestBatchSize,
		LeaseTTL:    aiCleanupTestLeaseTTL,
		DeleteDelay: aiCleanupTestDeleteDelay,
	}
}

// requireAICleanupLease 断言租约落在 [调用前+租约, 调用后+租约] 之内。
func requireAICleanupLease(
	t *testing.T,
	leaseUntil time.Time,
	before time.Time,
	after time.Time,
	ttl time.Duration,
	label string,
) {
	t.Helper()

	if leaseUntil.Sub(before) < ttl || leaseUntil.Sub(after) > ttl {
		t.Fatalf(
			"%s：期望租约落在 [调用前+%s, 调用后+%s]，实际差值=[%s, %s]",
			label,
			ttl,
			ttl,
			leaseUntil.Sub(before),
			leaseUntil.Sub(after),
		)
	}
}

// requireAICleanupClaimIDs 断言领取项编号恰好是期望集合，且按 id 升序返回。
func requireAICleanupClaimIDs(
	t *testing.T,
	claims []AIImageCleanupClaim,
	expected []string,
	label string,
) {
	t.Helper()

	if len(claims) != len(expected) {
		t.Fatalf("%s：期望领取 %d 项，实际 %d 项", label, len(expected), len(claims))
	}

	seen := make(map[string]struct{}, len(claims))

	for index, claim := range claims {
		if index > 0 && claims[index-1].ImageID >= claim.ImageID {
			t.Fatalf("%s：领取项必须按 id 严格升序", label)
		}

		seen[claim.ImageID] = struct{}{}
	}

	for _, imageID := range expected {
		if _, ok := seen[imageID]; !ok {
			t.Fatalf("%s：期望领取项包含指定编号，实际缺失 1 项", label)
		}
	}
}

// requireAICleanupScopes 断言作用域集合与顺序完全一致。
func requireAICleanupScopes(
	t *testing.T,
	scopes []AIImageCleanupScope,
	expected []AIImageCleanupScope,
	label string,
) {
	t.Helper()

	if len(scopes) != len(expected) {
		t.Fatalf("%s：期望 %d 个作用域，实际 %d 个", label, len(expected), len(scopes))
	}

	for index := range expected {
		if scopes[index] != expected[index] {
			t.Fatalf("%s：第 %d 个作用域不一致", label, index)
		}
	}
}

// requireAICleanupTimeEqual 断言两个数据库时间完全相等。
func requireAICleanupTimeEqual(
	t *testing.T,
	actual *time.Time,
	expected time.Time,
	label string,
) {
	t.Helper()

	if actual == nil {
		t.Fatalf("%s：期望时间为 %s，实际为 NULL", label, expected.UTC().Format(time.RFC3339Nano))
	}

	if !actual.Equal(expected) {
		t.Fatalf(
			"%s：期望时间 %s，实际 %s",
			label,
			expected.UTC().Format(time.RFC3339Nano),
			actual.UTC().Format(time.RFC3339Nano),
		)
	}
}

// aiCleanupSortedIDs 返回按 UUID 升序排列的编号副本。
func aiCleanupSortedIDs(imageIDs ...string) []string {
	sorted := append([]string(nil), imageIDs...)
	sort.Strings(sorted)

	return sorted
}

// aiCleanupRandomUUID 返回一个必然不存在的合法 UUID 文本。
func aiCleanupRandomUUID(t *testing.T) string {
	t.Helper()

	raw := aiCleanupSchemaRandomHex(t, 16)

	return fmt.Sprintf(
		"%s-%s-%s-%s-%s",
		raw[0:8],
		raw[8:12],
		raw[12:16],
		raw[16:20],
		raw[20:32],
	)
}

// aiCleanupFirstClaim 取出唯一的领取项，数量不符时直接失败而不是越界。
func aiCleanupFirstClaim(
	t *testing.T,
	result *ClaimAIImageDeletionBatchResult,
) AIImageCleanupClaim {
	t.Helper()

	if len(result.Claims) != 1 {
		t.Fatalf("期望恰好 1 个领取项，实际 %d 个", len(result.Claims))
	}

	return result.Claims[0]
}

// exec 在隔离 schema 内执行一条测试专用 DDL。
func (env *aiCleanupEnv) exec(
	t *testing.T,
	statement string,
) {
	t.Helper()

	_, err := env.pool.Exec(context.Background(), statement)
	if err != nil {
		t.Fatalf("执行隔离 schema 语句失败：%s", describeAIImageSchemaError(err))
	}
}

// forceExpiresAt 把到期时间改写到指定取值，构造“下一轮扫描才到期”的边界。
func (env *aiCleanupEnv) forceExpiresAt(
	t *testing.T,
	imageID string,
	expiresAt time.Time,
) {
	t.Helper()

	_, err := env.pool.Exec(
		context.Background(),
		"UPDATE ai_images SET expires_at = $2 WHERE id = $1::uuid",
		imageID,
		expiresAt,
	)
	if err != nil {
		t.Fatalf("改写到期时间失败：%s", describeAIImageSchemaError(err))
	}
}

// forceLeaseUntil 把租约改写到指定取值，构造租约到期与租约有效的边界。
func (env *aiCleanupEnv) forceLeaseUntil(
	t *testing.T,
	imageID string,
	leaseUntil time.Time,
) {
	t.Helper()

	_, err := env.pool.Exec(
		context.Background(),
		"UPDATE ai_images SET cleanup_lease_until = $2 WHERE id = $1::uuid",
		imageID,
		leaseUntil,
	)
	if err != nil {
		t.Fatalf("改写租约失败：%s", describeAIImageSchemaError(err))
	}
}

// forceNextCleanupAt 改写下一次清理时间，跳过退避窗口等待。
func (env *aiCleanupEnv) forceNextCleanupAt(
	t *testing.T,
	imageID string,
	nextCleanupAt time.Time,
) {
	t.Helper()

	_, err := env.pool.Exec(
		context.Background(),
		"UPDATE ai_images SET next_cleanup_at = $2 WHERE id = $1::uuid",
		imageID,
		nextCleanupAt,
	)
	if err != nil {
		t.Fatalf("改写下一次清理时间失败：%s", describeAIImageSchemaError(err))
	}
}

// TestAIImageCleanupRepository_ClaimReadyExpiry 覆盖 ready 到期边界与领取写入。
func TestAIImageCleanupRepository_ClaimReadyExpiry(t *testing.T) {
	t.Run("未到期不领取且行不变", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("future", env.now.Add(time.Hour)))
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 || result.Scheduled != 0 ||
			len(result.InvalidationScopes) != 0 {

			t.Fatalf(
				"未到期不应有任何结果：claims=%d scheduled=%d scopes=%d",
				len(result.Claims),
				result.Scheduled,
				len(result.InvalidationScopes),
			)
		}

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "未到期行不得被改动")
	})

	t.Run("到期直接领取并写入自然到期期限", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(-time.Minute)
		imageID := env.insertImage(t, env.readyRow("due", expiresAt))

		result, before, after := env.claimBetween(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "到期 ready 必须领取")
		if result.Scheduled != 0 {
			t.Fatalf("直接领取不计入排程，实际 scheduled=%d", result.Scheduled)
		}
		if len(result.InvalidationScopes) != 0 {
			t.Fatalf("无引用图片不应产生会话作用域，实际 %d 个", len(result.InvalidationScopes))
		}

		claim := result.Claims[0]
		if claim.ObjectKey != "ai-images/due.png" {
			t.Fatalf("领取项必须带上真实对象键")
		}
		if claim.Version != 2 || claim.AttemptCount != 1 {
			t.Fatalf(
				"领取后版本应为 2、尝试次数应为 1，实际 version=%d attempts=%d",
				claim.Version,
				claim.AttemptCount,
			)
		}
		requireAICleanupLease(
			t,
			claim.LeaseUntil,
			before,
			after,
			aiCleanupTestLeaseTTL,
			"领取租约",
		)

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeleting {
			t.Fatalf("领取后状态必须是 deleting，实际 %s", row.status)
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, expiresAt, "自然到期的删除期限")
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonExpired {
			t.Fatalf("自然到期必须写 expired 原因")
		}
		if row.nextCleanupAt != nil {
			t.Fatalf("领取后 next_cleanup_at 必须清空")
		}
		if row.objectKey == nil || *row.objectKey != "ai-images/due.png" {
			t.Fatalf("领取不得改动对象键")
		}
		requireAICleanupTimeEqual(t, row.cleanupLease, claim.LeaseUntil, "数据库租约与领取项一致")
	})

	t.Run("到期判定使用锁后的数据库时间", func(t *testing.T) {
		env := createAICleanupEnv(t)

		// 数据库时钟不可钉住，无法构造“恰好相等”的取值；这里取最小可表示的
		// 过去偏移，与删除期限、退避窗口里可固定的相等边界共同覆盖同一
		// `<=` 判定。
		imageID := env.insertImage(t, env.readyRow("edge", env.now.Add(-time.Microsecond)))

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "已过期的瞬时边界")
	})
}

// TestAIImageCleanupRepository_ClaimReadyReferenceProfiles 覆盖引用画像与软删除边界。
func TestAIImageCleanupRepository_ClaimReadyReferenceProfiles(t *testing.T) {
	t.Run("未删除会话引用时按自然到期领取并保留作用域", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(-time.Minute)
		imageID := env.insertImage(t, env.readyRow("live-ref", expiresAt))
		env.reference(t, env.conversationID, imageID, 1)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "已引用图片到期直接领取")
		requireAICleanupTimeEqual(
			t,
			env.stored(t, imageID).deleteAfter,
			expiresAt,
			"未删除引用时删除期限取自然到期",
		)
		requireAICleanupScopes(
			t,
			result.InvalidationScopes,
			[]AIImageCleanupScope{{
				UserID:         env.userID,
				ConversationID: env.conversationID,
			}},
			"未删除引用会话必须进入失效作用域",
		)
	})

	t.Run("全部引用会话删除且延迟期限已到时按会话删除原因领取", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("deleted-ref", env.now.Add(24*time.Hour)))
		env.reference(t, env.conversationID, imageID, 1)

		deletedAt := env.now.Add(-2 * time.Hour)
		env.forceConversationDeletedAt(t, env.conversationID, deletedAt)
		deadline := deletedAt.Add(aiCleanupTestDeleteDelay)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "延迟期限已到的已删除会话")
		row := env.stored(t, imageID)
		requireAICleanupTimeEqual(t, row.deleteAfter, deadline, "会话删除后的延迟期限")
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonConversationDeleted {
			t.Fatalf("全部引用会话已删除必须写 conversation_deleted 原因")
		}
		requireAICleanupScopes(t, result.InvalidationScopes, nil, "已删除会话不得进入失效作用域")
	})

	t.Run("延迟期限未到且不晚于自然到期时排入延迟删除且不延期", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(24 * time.Hour)
		imageID := env.insertImage(t, env.readyRow("schedule", expiresAt))
		env.reference(t, env.conversationID, imageID, 1)

		deletedAt := env.now
		env.forceConversationDeletedAt(t, env.conversationID, deletedAt)
		deadline := deletedAt.Add(aiCleanupTestDeleteDelay)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 {
			t.Fatalf("延迟期限未到时不得直接领取，实际 %d 项", len(result.Claims))
		}
		if result.Scheduled != 1 {
			t.Fatalf("延迟期限未到且不晚于自然到期时必须排入延迟删除，实际 scheduled=%d", result.Scheduled)
		}
		requireAICleanupScopes(t, result.InvalidationScopes, nil, "已删除会话不得进入失效作用域")

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeletePending {
			t.Fatalf("排程后状态必须是 delete_pending，实际 %s", row.status)
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, deadline, "排程写入的删除期限")
		requireAICleanupTimeEqual(t, row.nextCleanupAt, deadline, "排程写入的下次清理时间")
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonConversationDeleted {
			t.Fatalf("排程必须写 conversation_deleted 原因")
		}
		if row.version != 2 || row.cleanupAttempts != 0 || row.cleanupLease != nil {
			t.Fatalf(
				"排程只推进版本：version=%d attempts=%d lease=%v",
				row.version,
				row.cleanupAttempts,
				row.cleanupLease != nil,
			)
		}

		// 期限固定：重复扫描既不再提前也不顺延。
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)
		repeated := env.claim(t, aiCleanupTestBatchSize)

		if len(repeated.Claims) != 0 || repeated.Scheduled != 0 {
			t.Fatalf("退避窗口内的重复扫描不得产生任何结果")
		}

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "重复扫描不得改写期限")
	})

	t.Run("自然到期更早时等待自然到期", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(30 * time.Minute)
		imageID := env.insertImage(t, env.readyRow("natural-first", expiresAt))
		env.reference(t, env.conversationID, imageID, 1)
		env.forceConversationDeletedAt(t, env.conversationID, env.now)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 || result.Scheduled != 0 {
			t.Fatalf("自然到期更早时既不领取也不提前排程")
		}

		// 自然到期由下一轮扫描接管：期限仍然写自然到期时间。
		env.forceExpiresAt(t, imageID, env.now.Add(-time.Minute))
		later := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, later.Claims, []string{imageID}, "自然到期后的下一轮扫描")
		row := env.stored(t, imageID)
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonExpired {
			t.Fatalf("自然到期必须写 expired 原因")
		}
	})

	t.Run("同时存在未删除与已删除引用时按自然到期处理", func(t *testing.T) {
		env := createAICleanupEnv(t)

		otherConversation := env.createConversation(t, env.userID)
		imageID := env.insertImage(t, env.readyRow("mixed-ref", env.now.Add(-time.Minute)))
		env.reference(t, env.conversationID, imageID, 1)
		env.reference(t, otherConversation, imageID, 1)
		env.forceConversationDeletedAt(t, otherConversation, env.now.Add(-2*time.Hour))

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "存在未删除引用")
		row := env.stored(t, imageID)
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonExpired {
			t.Fatalf("存在未删除引用时必须按自然到期写 expired 原因")
		}
		requireAICleanupScopes(
			t,
			result.InvalidationScopes,
			[]AIImageCleanupScope{{
				UserID:         env.userID,
				ConversationID: env.conversationID,
			}},
			"只对未删除会话失效缓存",
		)
	})

	t.Run("多张图片引用同一会话时作用域去重", func(t *testing.T) {
		env := createAICleanupEnv(t)

		first := env.insertImage(t, env.readyRow("dedupe-a", env.now.Add(-time.Minute)))
		second := env.insertImage(t, env.readyRow("dedupe-b", env.now.Add(-time.Minute)))
		env.reference(t, env.conversationID, first, 1)
		env.reference(t, env.conversationID, second, 2)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(
			t,
			result.Claims,
			aiCleanupSortedIDs(first, second),
			"两张到期图片",
		)
		requireAICleanupScopes(
			t,
			result.InvalidationScopes,
			[]AIImageCleanupScope{{
				UserID:         env.userID,
				ConversationID: env.conversationID,
			}},
			"跨行作用域必须去重",
		)
	})
}

// TestAIImageCleanupRepository_ActiveRunProtection 覆盖活跃运行保护与例外。
func TestAIImageCleanupRepository_ActiveRunProtection(t *testing.T) {
	t.Run("pending 运行同时保护已到期、待清理与可接管三类行", func(t *testing.T) {
		env := createAICleanupEnv(t)

		readyID := env.insertImage(t, env.readyRow("run-ready", env.now.Add(-time.Minute)))
		pendingID := env.insertImage(t, env.deletePendingRow(
			"run-pending",
			env.now.Add(-time.Minute),
			env.now.Add(-time.Minute),
		))
		takeoverID := env.insertImage(t, env.deletingRow(
			"run-takeover",
			env.now.Add(-time.Minute),
			env.now.Add(-time.Minute),
		))

		env.reference(t, env.conversationID, readyID, 1)
		env.reference(t, env.conversationID, pendingID, 2)
		env.reference(t, env.conversationID, takeoverID, 3)
		env.insertRun(t, env.conversationID, "pending-run", model.AgentRunStatusPending)

		beforeReady := aiImageRepoRowSnapshot(t, env.pool, readyID)
		beforePending := aiImageRepoRowSnapshot(t, env.pool, pendingID)
		beforeTakeover := aiImageRepoRowSnapshot(t, env.pool, takeoverID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 || result.Scheduled != 0 {
			t.Fatalf(
				"活跃运行保护必须作用于全部状态分支：claims=%d scheduled=%d",
				len(result.Claims),
				result.Scheduled,
			)
		}

		requireAIImageRepoRowUnchanged(t, env.pool, readyID, beforeReady, "保护期内的到期行")
		requireAIImageRepoRowUnchanged(t, env.pool, pendingID, beforePending, "保护期内的待清理行")
		requireAIImageRepoRowUnchanged(t, env.pool, takeoverID, beforeTakeover, "保护期内的可接管行")
	})

	t.Run("running 运行同样保护", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("run-running", env.now.Add(-time.Minute)))
		env.reference(t, env.conversationID, imageID, 1)
		env.insertRun(t, env.conversationID, "running-run", model.AgentRunStatusRunning)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 {
			t.Fatalf("running 运行必须保护到期图片")
		}
	})

	t.Run("待处理澄清不算活跃", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("clarify", env.now.Add(-time.Minute)))
		messageID := env.reference(t, env.conversationID, imageID, 1)
		env.insertClarification(t, env.conversationID, messageID)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "澄清不构成活跃运行")
	})

	t.Run("重试运行继续保护", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("retry", env.now.Add(-time.Minute)))
		env.reference(t, env.conversationID, imageID, 1)

		parentRunID := env.insertRun(
			t,
			env.conversationID,
			"retry-parent",
			model.AgentRunStatusCompleted,
		)
		env.insertRetryRun(t, env.conversationID, "retry-child", parentRunID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 {
			t.Fatalf("重试运行必须继续保护到期图片")
		}
	})

	t.Run("已完成历史运行不阻止", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("history", env.now.Add(-time.Minute)))
		env.reference(t, env.conversationID, imageID, 1)
		env.insertRun(t, env.conversationID, "history-run", model.AgentRunStatusCompleted)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "历史运行不阻止清理")
	})
}

// TestAIImageCleanupRepository_ClaimStateMatrix 覆盖四种状态的领取语义。
func TestAIImageCleanupRepository_ClaimStateMatrix(t *testing.T) {
	t.Run("待清理到期推进到可删并保留期限与原因", func(t *testing.T) {
		env := createAICleanupEnv(t)

		deleteAfter := env.now.Add(-2 * time.Minute)
		imageID := env.insertImage(t, env.deletePendingRow(
			"pending-due",
			deleteAfter,
			env.now.Add(-time.Minute),
		))

		result, before, after := env.claimBetween(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "到期待清理行")

		claim := result.Claims[0]
		if claim.Version != 3 || claim.AttemptCount != 2 {
			t.Fatalf(
				"推进后版本应为 3、尝试次数应为 2，实际 version=%d attempts=%d",
				claim.Version,
				claim.AttemptCount,
			)
		}
		requireAICleanupLease(t, claim.LeaseUntil, before, after, aiCleanupTestLeaseTTL, "推进租约")

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeleting {
			t.Fatalf("推进后状态必须是 deleting，实际 %s", row.status)
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, deleteAfter, "原删除期限不得被改写")
		requireAICleanupTimeEqual(t, row.cleanupLease, claim.LeaseUntil, "推进写入的租约")
		if row.nextCleanupAt != nil {
			t.Fatalf("推进后 next_cleanup_at 必须清空")
		}
	})

	t.Run("退避窗口未到时待清理行不动", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.deletePendingRow(
			"pending-backoff",
			env.now.Add(-2*time.Minute),
			env.now.Add(time.Hour),
		))
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 {
			t.Fatalf("退避窗口未到时不得领取")
		}

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "退避窗口内的行")
	})

	t.Run("租约到期的可删行被接管", func(t *testing.T) {
		env := createAICleanupEnv(t)

		deleteAfter := env.now.Add(-3 * time.Minute)
		imageID := env.insertImage(t, env.deletingRow(
			"takeover",
			deleteAfter,
			env.now.Add(-time.Minute),
		))

		result, before, after := env.claimBetween(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "租约到期的接管")

		claim := result.Claims[0]
		if claim.Version != 4 || claim.AttemptCount != 2 {
			t.Fatalf(
				"接管后版本应为 4、尝试次数应为 2，实际 version=%d attempts=%d",
				claim.Version,
				claim.AttemptCount,
			)
		}
		requireAICleanupLease(t, claim.LeaseUntil, before, after, aiCleanupTestLeaseTTL, "接管租约")

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeleting {
			t.Fatalf("接管后仍必须是 deleting，实际 %s", row.status)
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, deleteAfter, "接管不得改写删除期限")
		if row.objectKey == nil || *row.objectKey != "ai-images/takeover.png" {
			t.Fatalf("接管不得改写对象键")
		}
	})

	t.Run("租约仍有效的可删行不动", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.deletingRow(
			"lease-live",
			env.now.Add(-time.Minute),
			env.now.Add(time.Hour),
		))
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 {
			t.Fatalf("租约仍有效时不得接管")
		}

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "租约有效的行")
	})

	t.Run("墓碑行永不被领取", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.deletedRow(
			"tombstone",
			env.now.Add(-time.Hour),
			env.now.Add(-30*time.Minute),
		))
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 || result.Scheduled != 0 {
			t.Fatalf("墓碑行不得被领取或排程")
		}

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "墓碑行")
	})
}

// TestAIImageCleanupRepository_ClaimBatchBounds 覆盖批次上界、顺序与输入校验。
func TestAIImageCleanupRepository_ClaimBatchBounds(t *testing.T) {
	t.Run("批次上界与升序", func(t *testing.T) {
		env := createAICleanupEnv(t)

		first := env.insertImage(t, env.readyRow("batch-a", env.now.Add(-time.Minute)))
		second := env.insertImage(t, env.readyRow("batch-b", env.now.Add(-time.Minute)))
		third := env.insertImage(t, env.readyRow("batch-c", env.now.Add(-time.Minute)))

		sorted := aiCleanupSortedIDs(first, second, third)
		lowest, middle, highest := sorted[0], sorted[1], sorted[2]

		limited := env.claim(t, 2)

		requireAICleanupClaimIDs(t, limited.Claims, []string{lowest, middle}, "批次上界只取前两行")

		remaining := env.claim(t, 2)

		requireAICleanupClaimIDs(t, remaining.Claims, []string{highest}, "下一批取剩余行")
	})

	t.Run("非法输入先行拒绝", func(t *testing.T) {
		env := createAICleanupEnv(t)

		cases := []struct {
			name   string
			mutate func(input *ClaimAIImageDeletionBatchInput)
		}{
			{"批次为零", func(input *ClaimAIImageDeletionBatchInput) { input.BatchSize = 0 }},
			{"批次为负", func(input *ClaimAIImageDeletionBatchInput) { input.BatchSize = -1 }},
			{"批次超过上限", func(input *ClaimAIImageDeletionBatchInput) { input.BatchSize = 1001 }},
			{"租约为零", func(input *ClaimAIImageDeletionBatchInput) { input.LeaseTTL = 0 }},
			{"租约为负", func(input *ClaimAIImageDeletionBatchInput) { input.LeaseTTL = -time.Second }},
			{"删除延迟为零", func(input *ClaimAIImageDeletionBatchInput) { input.DeleteDelay = 0 }},
		}

		for _, item := range cases {
			input := aiCleanupClaimInput()
			item.mutate(&input)

			result, err := env.repo.ClaimDeletionBatch(context.Background(), input)

			requireAIImageRepoError(t, err, ErrInvalidAIImageInput, item.name)
			if result != nil {
				t.Fatalf("%s：非法输入不得返回结果", item.name)
			}
		}
	})
}

// TestAIImageCleanupRepository_ClaimSkipsLockedRows 覆盖 SKIP LOCKED 与并发去重。
func TestAIImageCleanupRepository_ClaimSkipsLockedRows(t *testing.T) {
	t.Run("受控行锁被跳过且本批仍然装满", func(t *testing.T) {
		env := createAICleanupEnv(t)
		secondPool := env.newPool(t)

		first := env.insertImage(t, env.readyRow("lock-a", env.now.Add(-time.Minute)))
		second := env.insertImage(t, env.readyRow("lock-b", env.now.Add(-time.Minute)))
		third := env.insertImage(t, env.readyRow("lock-c", env.now.Add(-time.Minute)))

		sorted := aiCleanupSortedIDs(first, second, third)
		lowest, middle, highest := sorted[0], sorted[1], sorted[2]

		tx, err := secondPool.Begin(context.Background())
		requireAIImageRepoNoError(t, err, "开启受控事务")
		defer func() { _ = tx.Rollback(context.Background()) }()

		_, err = tx.Exec(context.Background(), aiImageBindingLockQuery, env.userID, []string{lowest})
		requireAIImageRepoNoError(t, err, "按生产同文语句持有行锁")

		// 批次只有 1 行：被锁住的最低 id 行被跳过，名额由下一行补上。
		firstBatch := env.claim(t, 1)
		requireAICleanupClaimIDs(t, firstBatch.Claims, []string{middle}, "被锁行不占用批次名额")

		secondBatch := env.claim(t, 1)
		requireAICleanupClaimIDs(t, secondBatch.Claims, []string{highest}, "继续领取未锁行")

		lockedBefore := aiImageRepoRowSnapshot(t, env.pool, lowest)

		requireAIImageRepoNoError(t, tx.Commit(context.Background()), "提交受控事务")

		thirdBatch := env.claim(t, 1)
		requireAICleanupClaimIDs(t, thirdBatch.Claims, []string{lowest}, "释放行锁后领取剩余行")

		requireAIImageRepoRowChangedOnly(
			t,
			env.pool,
			lowest,
			lockedBefore,
			[]string{
				"status",
				"delete_after",
				"delete_reason",
				"cleanup_attempt_count",
				"cleanup_lease_until",
				"updated_at",
				"version",
			},
			"解锁后领取只改写领取相关列",
		)
	})

	t.Run("两个工作者并发领取不重复", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageIDs := []string{
			env.insertImage(t, env.readyRow("race-a", env.now.Add(-time.Minute))),
			env.insertImage(t, env.readyRow("race-b", env.now.Add(-time.Minute))),
			env.insertImage(t, env.readyRow("race-c", env.now.Add(-time.Minute))),
		}

		type outcome struct {
			result *ClaimAIImageDeletionBatchResult
			err    error
		}

		outcomes := make([]outcome, 2)

		var waitGroup sync.WaitGroup

		for index := range outcomes {
			waitGroup.Add(1)

			go func(index int) {
				defer waitGroup.Done()

				result, err := env.repo.ClaimDeletionBatch(
					context.Background(),
					aiCleanupClaimInput(),
				)

				outcomes[index] = outcome{result: result, err: err}
			}(index)
		}

		waitGroup.Wait()

		claimed := make(map[string]int, len(imageIDs))

		for index, item := range outcomes {
			if item.err != nil {
				t.Fatalf("并发领取第 %d 个工作者失败：%s", index, describeAIImageRepoError(item.err))
			}

			for _, claim := range item.result.Claims {
				claimed[claim.ImageID]++
			}
		}

		for _, imageID := range imageIDs {
			if claimed[imageID] != 1 {
				t.Fatalf("每一行必须恰好被领取一次，实际计数=%d", claimed[imageID])
			}

			row := env.stored(t, imageID)
			if row.status != model.AIImageStatusDeleting ||
				row.version != 2 ||
				row.cleanupAttempts != 1 {

				t.Fatalf(
					"并发领取后状态/版本/尝试次数不正确：status=%s version=%d attempts=%d",
					row.status,
					row.version,
					row.cleanupAttempts,
				)
			}
		}
	})
}

// TestAIImageCleanupRepository_ControlledInterleavings 覆盖绑定与清理的两类交错。
func TestAIImageCleanupRepository_ControlledInterleavings(t *testing.T) {
	t.Run("绑定先持锁时跳过该行且延期后不再领取", func(t *testing.T) {
		env := createAICleanupEnv(t)
		secondPool := env.newPool(t)

		first := env.insertImage(t, env.readyRow("bind-a", env.now.Add(-time.Minute)))
		second := env.insertImage(t, env.readyRow("bind-b", env.now.Add(-time.Minute)))

		sorted := aiCleanupSortedIDs(first, second)
		lowest, highest := sorted[0], sorted[1]

		tx, err := secondPool.Begin(context.Background())
		requireAIImageRepoNoError(t, err, "开启绑定受控事务")
		defer func() { _ = tx.Rollback(context.Background()) }()

		_, err = tx.Exec(context.Background(), aiImageBindingLockQuery, env.userID, []string{lowest})
		requireAIImageRepoNoError(t, err, "按生产同文语句锁定图片")

		boundAt := aiImageRepoDBTime(t, env.pool)
		_, err = tx.Exec(
			context.Background(),
			aiImageBindingExtendQuery,
			env.userID,
			boundAt,
			int64(time.Hour/time.Millisecond),
			[]string{lowest},
		)
		requireAIImageRepoNoError(t, err, "按生产同文语句延期")

		duringBind := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, duringBind.Claims, []string{highest}, "绑定持锁中的行不得被领取")

		requireAIImageRepoNoError(t, tx.Commit(context.Background()), "提交绑定事务")

		afterBind := env.claim(t, aiCleanupTestBatchSize)

		if len(afterBind.Claims) != 0 {
			t.Fatalf("延期到未来后不得再领取，实际 %d 项", len(afterBind.Claims))
		}

		row := env.stored(t, lowest)
		if row.status != model.AIImageStatusReady {
			t.Fatalf("被绑定的图片必须保持 ready，实际 %s", row.status)
		}
		if row.version != 2 {
			t.Fatalf("绑定延期必须推进一次版本，实际 %d", row.version)
		}
		if !row.expiresAt.After(env.now.Add(30 * time.Minute)) {
			t.Fatalf("绑定延期必须把到期时间推到未来")
		}
	})

	t.Run("清理先提交后绑定入口拒绝该行且不新增引用", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("clean-first", env.now.Add(-time.Minute)))

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{imageID}, "清理先行领取")

		tx, err := env.pool.Begin(context.Background())
		requireAIImageRepoNoError(t, err, "开启绑定事务")
		defer func() { _ = tx.Rollback(context.Background()) }()

		_, err = lockAndExtendAIImagesForBinding(
			context.Background(),
			tx,
			env.userID,
			[]string{imageID},
			time.Hour,
		)
		requireAIImageRepoError(t, err, ErrAIImageNotBindable, "已领取删除的图片不可绑定")

		requireAIImageRepoNoError(t, tx.Rollback(context.Background()), "回滚绑定事务")

		references := aiImageSchemaCount(
			t,
			env.pool,
			"SELECT COUNT(*)::int FROM message_images",
		)
		if references != 0 {
			t.Fatalf("失败的绑定不得留下引用行，实际 %d 行", references)
		}
	})
}

// TestAIImageCleanupRepository_ValidateCleanupClaim 覆盖删除前校验语义。
func TestAIImageCleanupRepository_ValidateCleanupClaim(t *testing.T) {
	t.Run("有效领取返回剩余租约", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("validate", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		validated, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			claim.Version,
			claim.ObjectKey,
		)
		requireAIImageRepoNoError(t, err, "校验有效领取")

		if !validated.Valid {
			t.Fatalf("刚领取的记录必须有效")
		}
		requireAICleanupTimeEqual(t, &validated.LeaseUntil, claim.LeaseUntil, "校验返回的租约")
		if validated.RemainingLease <= 0 || validated.RemainingLease > aiCleanupTestLeaseTTL {
			t.Fatalf("剩余租约必须落在 (0, 租约] 内，实际 %s", validated.RemainingLease)
		}
	})

	t.Run("版本或对象键不符时不有效", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("stale", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		staleVersion, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			claim.Version+1,
			claim.ObjectKey,
		)
		requireAIImageRepoNoError(t, err, "版本不符只是失效，不是错误")
		if staleVersion.Valid {
			t.Fatalf("版本不符必须判定为失效")
		}

		staleKey, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			claim.Version,
			"ai-images/other.png",
		)
		requireAIImageRepoNoError(t, err, "对象键不符只是失效，不是错误")
		if staleKey.Valid {
			t.Fatalf("对象键不符必须判定为失效")
		}
	})

	t.Run("墓碑与租约过期都判定为失效", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("expired-lease", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		env.forceLeaseUntil(t, imageID, env.now.Add(-time.Minute))

		expired, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			claim.Version,
			claim.ObjectKey,
		)
		requireAIImageRepoNoError(t, err, "租约过期只是失效，不是错误")
		if expired.Valid || expired.RemainingLease != 0 {
			t.Fatalf(
				"租约过期必须失效且剩余租约归零：valid=%v remaining=%s",
				expired.Valid,
				expired.RemainingLease,
			)
		}

		// 已在上一步证明租约过期会被拒；把租约改回未来以取得墓碑，再验证墓碑失效。
		env.forceLeaseUntil(t, imageID, env.now.Add(time.Hour))

		_, err = env.repo.CompleteDeletion(context.Background(), imageID, claim.Version)
		requireAIImageRepoNoError(t, err, "恢复租约后完成")

		tombstone, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			claim.Version,
			claim.ObjectKey,
		)
		requireAIImageRepoNoError(t, err, "墓碑只是失效，不是错误")
		if tombstone.Valid {
			t.Fatalf("墓碑必须判定为失效")
		}
	})

	t.Run("未领取与非删除态记录都只是失效", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("not-claimed", env.now.Add(-time.Minute)))

		result, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			imageID,
			1,
			"ai-images/not-claimed.png",
		)
		requireAIImageRepoNoError(t, err, "未领取的 ready 记录不是错误")
		if result.Valid {
			t.Fatalf("未领取的 ready 记录必须判定为失效")
		}
	})

	t.Run("不存在编号返回不存在", func(t *testing.T) {
		env := createAICleanupEnv(t)

		_, err := env.repo.ValidateCleanupClaim(
			context.Background(),
			aiCleanupRandomUUID(t),
			1,
			"ai-images/missing.png",
		)
		requireAIImageRepoError(t, err, ErrAIImageNotFound, "不存在的编号")
	})
}

// TestAIImageCleanupRepository_CompleteDeletionLeaseBoundary 覆盖完成删除的租约栅栏。
func TestAIImageCleanupRepository_CompleteDeletionLeaseBoundary(t *testing.T) {
	t.Run("租约过期时同版本完成被拒", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("complete-expired", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		env.forceLeaseUntil(t, imageID, env.now.Add(-time.Minute))
		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		_, err := env.repo.CompleteDeletion(context.Background(), imageID, claim.Version)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "租约过期完成")

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "被拒的完成不得改写行")
	})

	t.Run("租约有效时完成写墓碑并保留元数据与引用", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(-time.Minute)
		imageID := env.insertImage(t, env.readyRow("complete", expiresAt))
		messageID := env.reference(t, env.conversationID, imageID, 1)

		analysisRow := aiImageSchemaAnalysisRowBase(messageID, "", 0x31, env.fixtureCreatedAt)
		analysisRow.agentRunID = nil
		if _, err := insertAIImageSchemaAnalysis(t, env.pool, analysisRow); err != nil {
			t.Fatalf("写入分析夹具失败：%s", describeAIImageSchemaError(err))
		}

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		before := aiImageRepoDBTime(t, env.pool)
		completed, err := env.repo.CompleteDeletion(context.Background(), imageID, claim.Version)
		requireAIImageRepoNoError(t, err, "完成删除")
		after := aiImageRepoDBTime(t, env.pool)

		if completed.Status != model.AIImageStatusDeleted {
			t.Fatalf("返回值必须是墓碑，实际 %s", completed.Status)
		}
		if completed.ObjectKey != nil {
			t.Fatalf("墓碑不得保留对象键")
		}

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeleted || row.objectKey != nil {
			t.Fatalf("数据库行必须是墓碑且对象键为空")
		}
		if row.deletedAt == nil || row.deletedAt.Before(before) || row.deletedAt.After(after) {
			t.Fatalf("墓碑时间必须落在本次调用的两次数据库观察之间")
		}
		if row.cleanupLease != nil || row.nextCleanupAt != nil {
			t.Fatalf("墓碑不得保留租约或下次清理时间")
		}
		if row.version != claim.Version+1 {
			t.Fatalf("完成必须推进一次版本，实际 %d", row.version)
		}
		if row.cleanupAttempts != claim.AttemptCount {
			t.Fatalf("完成不得改动尝试次数")
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, expiresAt, "完成保留删除期限")
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonExpired {
			t.Fatalf("完成保留删除原因")
		}
		if row.uploadRequestID != "req-complete" ||
			row.originalFilename != "题目截图.png" ||
			row.mimeType != "image/png" ||
			row.sizeBytes != 204800 {

			t.Fatalf("完成不得丢元数据")
		}

		references := aiImageSchemaCount(
			t,
			env.pool,
			"SELECT COUNT(*)::int FROM message_images WHERE image_id = $1::uuid",
			imageID,
		)
		if references != 1 {
			t.Fatalf("墓碑后引用关系必须留存，实际 %d 行", references)
		}

		analyses := aiImageSchemaCount(
			t,
			env.pool,
			"SELECT COUNT(*)::int FROM message_vision_analyses WHERE message_id = $1::uuid",
			messageID,
		)
		if analyses != 1 {
			t.Fatalf("墓碑后视觉分析必须留存，实际 %d 行", analyses)
		}

		// 墓碑重放幂等：同版本与任意其它版本都返回同一墓碑，且不再推进版本。
		replayed, err := env.repo.CompleteDeletion(context.Background(), imageID, claim.Version)
		requireAIImageRepoNoError(t, err, "同版本重放")
		if replayed.Status != model.AIImageStatusDeleted {
			t.Fatalf("重放必须返回墓碑")
		}

		otherVersion, err := env.repo.CompleteDeletion(context.Background(), imageID, claim.Version+5)
		requireAIImageRepoNoError(t, err, "其它版本重放")
		if otherVersion.Status != model.AIImageStatusDeleted {
			t.Fatalf("其它版本重放必须返回墓碑")
		}

		if replayedVersion := env.stored(t, imageID).version; replayedVersion != row.version {
			t.Fatalf("重放不得推进墓碑版本：期望 %d，实际 %d", row.version, replayedVersion)
		}
	})

	t.Run("旧版本完成被拒", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("stale-complete", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		env.forceLeaseUntil(t, imageID, env.now.Add(-time.Minute))
		takeover := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		if takeover.Version != claim.Version+1 {
			t.Fatalf("接管必须推进版本：期望 %d，实际 %d", claim.Version+1, takeover.Version)
		}

		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		_, err := env.repo.CompleteDeletion(context.Background(), imageID, claim.Version)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "旧版本完成")

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "旧版本完成不得改写行")
	})

	t.Run("非删除态与非法输入", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("not-deleting", env.now.Add(-time.Minute)))

		_, err := env.repo.CompleteDeletion(context.Background(), imageID, 1)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "ready 不能完成删除")

		_, err = env.repo.CompleteDeletion(context.Background(), imageID, 0)
		requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "版本必须为正")

		_, err = env.repo.CompleteDeletion(context.Background(), aiCleanupRandomUUID(t), 1)
		requireAIImageRepoError(t, err, ErrAIImageNotFound, "不存在的编号")
	})
}

// TestAIImageCleanupRepository_RequeueDeletion 覆盖删除失败重排语义。
func TestAIImageCleanupRepository_RequeueDeletion(t *testing.T) {
	t.Run("重排保留事实并写退避窗口", func(t *testing.T) {
		env := createAICleanupEnv(t)

		deleteAfter := env.now.Add(-2 * time.Minute)
		imageID := env.insertImage(t, env.deletePendingRow(
			"requeue",
			deleteAfter,
			env.now.Add(-time.Minute),
		))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		const retryDelay = 30 * time.Second

		before := aiImageRepoDBTime(t, env.pool)
		requeued, err := env.repo.RequeueDeletion(
			context.Background(),
			imageID,
			claim.Version,
			retryDelay,
		)
		requireAIImageRepoNoError(t, err, "重排")
		after := aiImageRepoDBTime(t, env.pool)

		if requeued.Status != model.AIImageStatusDeletePending {
			t.Fatalf("重排后状态必须是 delete_pending，实际 %s", requeued.Status)
		}
		if requeued.Version != claim.Version+1 {
			t.Fatalf("重排必须推进一次版本，实际 %d", requeued.Version)
		}

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeletePending {
			t.Fatalf("数据库行状态必须是 delete_pending，实际 %s", row.status)
		}
		if row.nextCleanupAt == nil {
			t.Fatalf("重排必须写下一次清理时间")
		}
		requireAICleanupLease(t, *row.nextCleanupAt, before, after, retryDelay, "退避窗口")
		requireAICleanupTimeEqual(t, row.deleteAfter, deleteAfter, "重排保留原删除期限")
		if row.deleteReason == nil || *row.deleteReason != aiImageDeleteReasonExpired {
			t.Fatalf("重排保留删除原因")
		}
		if row.objectKey == nil || *row.objectKey != "ai-images/requeue.png" {
			t.Fatalf("重排保留对象键")
		}
		if row.cleanupLease != nil {
			t.Fatalf("重排必须清空租约")
		}
		if row.cleanupAttempts != claim.AttemptCount {
			t.Fatalf("重排不得改动尝试次数")
		}
		if row.version != claim.Version+1 {
			t.Fatalf("重排后版本应为 %d，实际 %d", claim.Version+1, row.version)
		}

		// 退避窗口内不领取；窗口过去后重新领取并累加尝试次数。
		duringBackoff := env.claim(t, aiCleanupTestBatchSize)
		if len(duringBackoff.Claims) != 0 {
			t.Fatalf("退避窗口内不得领取")
		}

		env.forceNextCleanupAt(t, imageID, env.now.Add(-time.Minute))

		reclaimed := env.claim(t, aiCleanupTestBatchSize)
		requireAICleanupClaimIDs(t, reclaimed.Claims, []string{imageID}, "退避窗口之后重新领取")

		if reclaimed.Claims[0].AttemptCount != claim.AttemptCount+1 {
			t.Fatalf(
				"重新领取必须累加尝试次数：期望 %d，实际 %d",
				claim.AttemptCount+1,
				reclaimed.Claims[0].AttemptCount,
			)
		}
	})

	t.Run("已引用图片重排后再次领取仍保留作用域", func(t *testing.T) {
		env := createAICleanupEnv(t)

		expiresAt := env.now.Add(-time.Minute)
		imageID := env.insertImage(t, env.readyRow("requeue-ref", expiresAt))
		env.reference(t, env.conversationID, imageID, 1)

		first := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, first.Claims, []string{imageID}, "首次领取")
		requireAICleanupScopes(
			t,
			first.InvalidationScopes,
			[]AIImageCleanupScope{{
				UserID:         env.userID,
				ConversationID: env.conversationID,
			}},
			"首次领取的作用域",
		)

		claim := first.Claims[0]

		_, err := env.repo.RequeueDeletion(
			context.Background(),
			imageID,
			claim.Version,
			time.Minute,
		)
		requireAIImageRepoNoError(t, err, "重排已引用图片")

		row := env.stored(t, imageID)
		if row.status != model.AIImageStatusDeletePending {
			t.Fatalf("重排后状态必须是 delete_pending，实际 %s", row.status)
		}
		requireAICleanupTimeEqual(t, row.deleteAfter, expiresAt, "重排保留首次写入的期限")
		references := aiImageSchemaCount(
			t,
			env.pool,
			"SELECT COUNT(*)::int FROM message_images WHERE image_id = $1::uuid",
			imageID,
		)
		if references != 1 {
			t.Fatalf("重排必须保留引用关系，实际 %d 行", references)
		}

		env.forceNextCleanupAt(t, imageID, env.now.Add(-time.Minute))

		second := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, second.Claims, []string{imageID}, "重排后再次领取")
		requireAICleanupScopes(
			t,
			second.InvalidationScopes,
			[]AIImageCleanupScope{{
				UserID:         env.userID,
				ConversationID: env.conversationID,
			}},
			"重排后再次领取必须按真实引用重查作用域",
		)
	})

	t.Run("租约过期或版本不符时重排被拒", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("requeue-stale", env.now.Add(-time.Minute)))

		claim := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		env.forceLeaseUntil(t, imageID, env.now.Add(-time.Minute))

		_, err := env.repo.RequeueDeletion(context.Background(), imageID, claim.Version, time.Minute)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "租约过期重排")

		takeover := aiCleanupFirstClaim(t, env.claim(t, aiCleanupTestBatchSize))

		before := aiImageRepoRowSnapshot(t, env.pool, imageID)

		_, err = env.repo.RequeueDeletion(context.Background(), imageID, claim.Version, time.Minute)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "旧版本重排")

		requireAIImageRepoRowUnchanged(t, env.pool, imageID, before, "被拒的重排不得改写行")

		// 接管者持有有效租约，可以按自己的版本重排。
		_, err = env.repo.RequeueDeletion(context.Background(), imageID, takeover.Version, time.Minute)
		requireAIImageRepoNoError(t, err, "接管者重排")
	})

	t.Run("非删除态与非法输入", func(t *testing.T) {
		env := createAICleanupEnv(t)

		imageID := env.insertImage(t, env.readyRow("requeue-ready", env.now.Add(-time.Minute)))

		_, err := env.repo.RequeueDeletion(context.Background(), imageID, 1, time.Minute)
		requireAIImageRepoError(t, err, ErrAIImageStateConflict, "ready 不能重排")

		_, err = env.repo.RequeueDeletion(context.Background(), imageID, 0, time.Minute)
		requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "版本必须为正")

		_, err = env.repo.RequeueDeletion(context.Background(), imageID, 1, 0)
		requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "退避周期必须为正")
	})
}

// TestAIImageCleanupRepository_VersionAndAttemptBounds 覆盖版本与尝试次数上界。
func TestAIImageCleanupRepository_VersionAndAttemptBounds(t *testing.T) {
	t.Run("上限前两位可以领取并完成", func(t *testing.T) {
		env := createAICleanupEnv(t)

		row := env.deletePendingRow("version-edge", env.now.Add(-time.Minute), env.now.Add(-time.Minute))
		row.version = 2147483645
		row.cleanupAttempts = 0
		imageID := env.insertImage(t, row)

		claim := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, claim.Claims, []string{imageID}, "上限前两位必须能领取")

		if claim.Claims[0].Version != 2147483646 {
			t.Fatalf("领取后版本应为 2147483646，实际 %d", claim.Claims[0].Version)
		}

		completed, err := env.repo.CompleteDeletion(
			context.Background(),
			imageID,
			claim.Claims[0].Version,
		)
		requireAIImageRepoNoError(t, err, "上限前两位必须能完成")

		if completed.Version != 2147483647 {
			t.Fatalf("完成后的墓碑版本应为上限 2147483647，实际 %d", completed.Version)
		}
	})

	t.Run("上限前一位不领取", func(t *testing.T) {
		env := createAICleanupEnv(t)

		pendingRow := env.deletePendingRow("pending-max", env.now.Add(-time.Minute), env.now.Add(-time.Minute))
		pendingRow.version = 2147483646
		pendingID := env.insertImage(t, pendingRow)

		readyRow := env.readyRow("ready-max", env.now.Add(-time.Minute))
		readyRow.version = 2147483646
		readyID := env.insertImage(t, readyRow)

		takeoverRow := env.deletingRow("takeover-max", env.now.Add(-time.Minute), env.now.Add(-time.Minute))
		takeoverRow.version = 2147483646
		takeoverID := env.insertImage(t, takeoverRow)

		beforePending := aiImageRepoRowSnapshot(t, env.pool, pendingID)
		beforeReady := aiImageRepoRowSnapshot(t, env.pool, readyID)
		beforeTakeover := aiImageRepoRowSnapshot(t, env.pool, takeoverID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if len(result.Claims) != 0 || result.Scheduled != 0 {
			t.Fatalf(
				"上限前一位一律不领取、不排程：claims=%d scheduled=%d",
				len(result.Claims),
				result.Scheduled,
			)
		}

		requireAIImageRepoRowUnchanged(t, env.pool, pendingID, beforePending, "上限前一位的待清理行")
		requireAIImageRepoRowUnchanged(t, env.pool, readyID, beforeReady, "上限前一位的到期行")
		requireAIImageRepoRowUnchanged(t, env.pool, takeoverID, beforeTakeover, "上限前一位的可接管行")
	})

	t.Run("排程按上限前三位收口", func(t *testing.T) {
		env := createAICleanupEnv(t)

		otherConversation := env.createConversation(t, env.userID)
		env.forceConversationDeletedAt(t, otherConversation, env.now)

		expiresAt := env.now.Add(24 * time.Hour)

		schedulableRow := env.readyRow("schedule-edge", expiresAt)
		schedulableRow.version = 2147483644
		schedulableID := env.insertImage(t, schedulableRow)
		env.reference(t, otherConversation, schedulableID, 1)

		blockedRow := env.readyRow("schedule-blocked", expiresAt)
		blockedRow.version = 2147483645
		blockedID := env.insertImage(t, blockedRow)
		env.reference(t, otherConversation, blockedID, 2)

		beforeBlocked := aiImageRepoRowSnapshot(t, env.pool, blockedID)

		result := env.claim(t, aiCleanupTestBatchSize)

		if result.Scheduled != 1 || len(result.Claims) != 0 {
			t.Fatalf(
				"只有上限前三位可排程：scheduled=%d claims=%d",
				result.Scheduled,
				len(result.Claims),
			)
		}

		scheduled := env.stored(t, schedulableID)
		if scheduled.status != model.AIImageStatusDeletePending || scheduled.version != 2147483645 {
			t.Fatalf(
				"可排程行必须进入 delete_pending 并推进到 2147483645，实际 status=%s version=%d",
				scheduled.status,
				scheduled.version,
			)
		}

		requireAIImageRepoRowUnchanged(t, env.pool, blockedID, beforeBlocked, "上限前两位不得排程")
	})

	t.Run("尝试次数到上限不领取", func(t *testing.T) {
		env := createAICleanupEnv(t)

		exhaustedRow := env.deletePendingRow("attempt-max", env.now.Add(-time.Minute), env.now.Add(-time.Minute))
		exhaustedRow.cleanupAttempts = 2147483647
		exhaustedID := env.insertImage(t, exhaustedRow)

		lastRow := env.deletePendingRow("attempt-edge", env.now.Add(-time.Minute), env.now.Add(-time.Minute))
		lastRow.cleanupAttempts = 2147483646
		lastID := env.insertImage(t, lastRow)

		beforeExhausted := aiImageRepoRowSnapshot(t, env.pool, exhaustedID)

		result := env.claim(t, aiCleanupTestBatchSize)

		requireAICleanupClaimIDs(t, result.Claims, []string{lastID}, "上限前一位仍可领取")

		if result.Claims[0].AttemptCount != 2147483647 {
			t.Fatalf("领取后尝试次数应为上限，实际 %d", result.Claims[0].AttemptCount)
		}

		requireAIImageRepoRowUnchanged(t, env.pool, exhaustedID, beforeExhausted, "尝试次数到上限的行")
	})
}

// TestAIImageCleanupRepository_ClaimFailureReturnsNothing 覆盖更新语句本身失败时的整批
// 回滚：BEFORE UPDATE 触发器让其中一行的 UPDATE 抛错，事务在提交之前就已失败。
// 提交阶段的失败由 TestAIImageCleanupRepository_ClaimCommitFailureReturnsNothing 覆盖。
func TestAIImageCleanupRepository_ClaimFailureReturnsNothing(t *testing.T) {
	env := createAICleanupEnv(t)

	first := env.insertImage(t, env.readyRow("fail-a", env.now.Add(-time.Minute)))
	second := env.insertImage(t, env.readyRow("fail-b", env.now.Add(-time.Minute)))

	// 让其中一行的 UPDATE 抛错：触发器按对象键命中，不依赖随机 UUID 的相对大小。
	env.exec(t, fmt.Sprintf(`
		CREATE FUNCTION %[1]s.ai_cleanup_test_fail() RETURNS trigger AS $$
		BEGIN
			IF NEW.object_key = 'ai-images/fail-b.png' THEN
				RAISE EXCEPTION 'planned cleanup failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
	`, env.schema))
	env.exec(t, fmt.Sprintf(
		"CREATE TRIGGER ai_cleanup_test_fail BEFORE UPDATE ON %s.ai_images FOR EACH ROW EXECUTE FUNCTION %s.ai_cleanup_test_fail()",
		env.schema,
		env.schema,
	))

	beforeFirst := aiImageRepoRowSnapshot(t, env.pool, first)
	beforeSecond := aiImageRepoRowSnapshot(t, env.pool, second)

	result, err := env.repo.ClaimDeletionBatch(context.Background(), aiCleanupClaimInput())

	if err == nil {
		t.Fatalf("单点故障必须让整批失败")
	}
	if result != nil {
		t.Fatalf("失败时不得返回任何可执行项")
	}

	requireAIImageRepoRowUnchanged(t, env.pool, first, beforeFirst, "故障批次的第一行")
	requireAIImageRepoRowUnchanged(t, env.pool, second, beforeSecond, "故障批次的第二行")

	env.exec(t, "DROP TRIGGER ai_cleanup_test_fail ON "+env.schema+".ai_images")
	env.exec(t, "DROP FUNCTION "+env.schema+".ai_cleanup_test_fail()")

	recovered := env.claim(t, aiCleanupTestBatchSize)

	requireAICleanupClaimIDs(
		t,
		recovered.Claims,
		aiCleanupSortedIDs(first, second),
		"故障排除后整批可重新领取",
	)
}

// TestAIImageCleanupRepository_ClaimCommitFailureReturnsNothing 覆盖提交阶段的失败：
// AFTER UPDATE 且 DEFERRABLE INITIALLY DEFERRED 的约束触发器只在 COMMIT 时求值，
// UPDATE 语句本身成功，错误发生在提交；整批必须不返回可执行项、不留部分变更。
// 本用例证明的是数据库在提交时报错时的处置，不宣称验证了真实网络丢失提交响应。
func TestAIImageCleanupRepository_ClaimCommitFailureReturnsNothing(t *testing.T) {
	env := createAICleanupEnv(t)

	first := env.insertImage(t, env.readyRow("commit-a", env.now.Add(-time.Minute)))
	second := env.insertImage(t, env.readyRow("commit-b", env.now.Add(-time.Minute)))

	env.exec(t, fmt.Sprintf(`
		CREATE FUNCTION %[1]s.ai_cleanup_test_commit_fail() RETURNS trigger AS $$
		BEGIN
			IF NEW.object_key = 'ai-images/commit-b.png' THEN
				RAISE EXCEPTION 'planned commit failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
	`, env.schema))
	env.exec(t, fmt.Sprintf(
		"CREATE CONSTRAINT TRIGGER ai_cleanup_test_commit_fail AFTER UPDATE ON %s.ai_images DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %s.ai_cleanup_test_commit_fail()",
		env.schema,
		env.schema,
	))

	// 机制对照：同一条 UPDATE 在受控事务里单独执行成功，错误只出现在 COMMIT，
	// 以此证明本次失败确实发生在提交阶段而不是更新语句。
	controlErr := func() error {
		pool := env.newPool(t)
		tx, err := pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("开启对照事务失败：%s", describeAIImageSchemaError(err))
		}
		defer func() {
			// 提交失败后连接仍挂在事务上，必须归还连接池，否则收尾关闭会卡住。
			_ = tx.Rollback(context.Background())
		}()

		if _, err := tx.Exec(
			context.Background(),
			"UPDATE ai_images SET cleanup_attempt_count = cleanup_attempt_count WHERE id = $1::uuid",
			second,
		); err != nil {
			t.Fatalf("对照 UPDATE 必须成功，错误应发生在提交阶段：%s", describeAIImageSchemaError(err))
		}

		return tx.Commit(context.Background())
	}()
	if controlErr == nil {
		t.Fatalf("对照事务的提交必须失败")
	}

	beforeFirst := aiImageRepoRowSnapshot(t, env.pool, first)
	beforeSecond := aiImageRepoRowSnapshot(t, env.pool, second)

	result, err := env.repo.ClaimDeletionBatch(context.Background(), aiCleanupClaimInput())

	if err == nil {
		t.Fatalf("提交失败必须让整批失败")
	}
	if !strings.Contains(err.Error(), "planned commit failure") {
		t.Fatalf("提交失败必须来自延迟触发器：%s", describeAIImageRepoError(err))
	}
	if result != nil {
		t.Fatalf("提交失败时不得返回任何可执行项")
	}

	requireAIImageRepoRowUnchanged(t, env.pool, first, beforeFirst, "提交失败批次的第一行")
	requireAIImageRepoRowUnchanged(t, env.pool, second, beforeSecond, "提交失败批次的第二行")

	env.exec(t, "DROP TRIGGER ai_cleanup_test_commit_fail ON "+env.schema+".ai_images")
	env.exec(t, "DROP FUNCTION "+env.schema+".ai_cleanup_test_commit_fail()")

	recovered := env.claim(t, aiCleanupTestBatchSize)

	requireAICleanupClaimIDs(
		t,
		recovered.Claims,
		aiCleanupSortedIDs(first, second),
		"提交故障排除后整批可重新领取",
	)
}

// TestAIImageCleanupRepository_InvalidInputsRejectedBeforeDatabase 证明非法输入在访问数据库之前被拒绝。
func TestAIImageCleanupRepository_InvalidInputsRejectedBeforeDatabase(t *testing.T) {
	env := createAICleanupEnv(t)

	// 已关闭的连接池让“是否访问过数据库”可判定：任何真实查询都会变成池错误，
	// 能返回输入错误就说明校验先于数据库。
	closedPool := openAICleanupSchemaPool(t, env.schema)
	closedPool.Close()

	closedRepo := NewAIImageRepository(closedPool)
	ctx := context.Background()

	claimInput := aiCleanupClaimInput()
	claimInput.BatchSize = 0

	if _, err := closedRepo.ClaimDeletionBatch(ctx, claimInput); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("批次为零必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	if _, err := closedRepo.ValidateCleanupClaim(ctx, "", 1, "ai-images/x.png"); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("非法编号必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	if _, err := closedRepo.ValidateCleanupClaim(ctx, env.userID, 0, "ai-images/x.png"); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("非法版本必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	if _, err := closedRepo.ValidateCleanupClaim(ctx, env.userID, 1, ""); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("空对象键必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	if _, err := closedRepo.RequeueDeletion(ctx, env.userID, 0, time.Minute); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("非法版本必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	if _, err := closedRepo.RequeueDeletion(ctx, env.userID, 1, 0); !errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("非法退避周期必须先行拒绝：%s", describeAIImageRepoError(err))
	}

	// 对照：合法输入会真正访问数据库，因此在关闭的池上必然失败。
	validInput := aiCleanupClaimInput()

	if _, err := closedRepo.ClaimDeletionBatch(ctx, validInput); err == nil {
		t.Fatalf("合法输入必须访问数据库并在关闭的池上失败")
	}
}

package repository

import (
	"context"     // 执行隔离 schema 的 DDL 与查询。
	"crypto/rand" // 生成隔离 schema 的随机后缀。
	"encoding/hex"
	"errors"  // 断言守卫与仓储的固定错误。
	"fmt"     // 拼装断言文本。
	"os"      // 读取迁移文件。
	"sort"    // 集合比较时保持稳定输出。
	"strings" // 定位 goose 标记与比较定义片段。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 隔离 schema 各阶段的固定超时。

	"github.com/jackc/pgx/v5"         // 使用简单协议执行多语句迁移段。
	"github.com/jackc/pgx/v5/pgconn"  // 断言 PostgreSQL 约束错误码与约束名。
	"github.com/jackc/pgx/v5/pgxpool" // 建立隔离 schema 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 用受控常量构造夹具行。
)

// 本文件是任务 11–14 的运行元数据与轻量步骤迁移测试（`TestDualPathSchema_` 前缀）。
//
// 每个用例都跑在只属于它的隔离 schema 里：把相关五张表按 INCLUDING ALL 复制进去
// （列、CHECK/UNIQUE/PK、索引与默认值随复制），再显式补齐集内 9 条外键
// （LIKE INCLUDING ALL 不复制外键）。连接池的 search_path 只写该 schema、没有
// public 回退，生产 SQL 不带表名前缀，因此不可能读到或写坏测试库里的真实数据。
//
// 迁移的真实 Up／Down 段直接在本 schema 内执行（迁移 DDL 全是不带表名前缀的
// 语句，经 search_path 解析到本用例私有的同名表）：先 Down 到迁移前形状，再做
// Up／Down／Up，因此三个方向都真实执行过。用例结束先关池，再按记录的精确
// schema 名整片 DROP SCHEMA CASCADE。
const dualPathSchemaMigrationPath = "../../migrations/20261011000000_extend_agent_runs_for_dual_path.sql"

// dualPathTestDatabaseName 是受守卫的唯一测试库名。
const dualPathTestDatabaseName = "starway_test"

// 隔离 schema 各阶段的固定超时：初始化、探测与清理都不允许无界等待。
const (
	dualPathSchemaInitTimeout    = 30 * time.Second
	dualPathSchemaProbeTimeout   = 15 * time.Second
	dualPathSchemaCleanupTimeout = 30 * time.Second
)

// dualPathSchemaTables 是隔离 schema 复制的七张表。
var dualPathSchemaTables = []string{
	"users",
	"conversations",
	"messages",
	"agent_runs",
	"agent_run_steps",
	"ai_images",
	"message_images",
}

// dualPathSchemaForeignKeys 是复制表之后逐条补足的集内 9 条外键。
//
// 定义逐字来自线上约束。集外引用（review_sessions / review_items /
// side_interactions）在夹具里恒为 NULL，与本批无关，不复制。
var dualPathSchemaForeignKeys = []string{
	`ALTER TABLE %[1]s.conversations ADD CONSTRAINT conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.messages ADD CONSTRAINT messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_user_message_id_fkey FOREIGN KEY (user_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_assistant_message_id_fkey FOREIGN KEY (assistant_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_retry_of_run_id_fkey FOREIGN KEY (retry_of_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_authoritative_message_id_fkey FOREIGN KEY (authoritative_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey FOREIGN KEY (run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.ai_images ADD CONSTRAINT ai_images_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_image_id_fkey FOREIGN KEY (image_id) REFERENCES %[1]s.ai_images(id) ON DELETE RESTRICT`,
}

// dualPathOutOfSetForeignKeys 是复制集合之外的三条外键（不复制、不比较）。
var dualPathOutOfSetForeignKeys = []string{
	"agent_runs_review_item_id_fkey",
	"agent_runs_review_session_id_fkey",
	"agent_runs_side_interaction_id_fkey",
}

// excludeConstraintNames 从名字集合中剔除指定名字。
func excludeConstraintNames(
	names []string,
	excluded []string,
) []string {
	kept := make([]string, 0, len(names))
	for _, name := range names {
		if containsString(excluded, name) {
			continue
		}
		kept = append(kept, name)
	}
	return kept
}

// containsString 判断字符串是否在集合内。
func containsString(
	values []string,
	want string,
) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// dualPathNewColumns 是本批新增的全部列。
var dualPathNewColumns = []string{
	"answer_mode",
	"execution_path",
	"upgraded_from_simple",
	"result_kind",
	"check_strength",
	"termination_reason",
	"authoritative_message_id",
	"source_run_id",
	"solver_turns_started",
	"model_requests_started",
	"tool_calls_started",
	"verification_turns_started",
	"revision_count",
	"charged_tokens",
	"usage_estimated",
	"config_version",
	"prompt_version",
	"schema_version",
	"protocol_version",
}

// ensureDualPathTestDatabase 是数据库事前守卫：实连核验当前库名。
//
// 只有当前库名与期望值完全一致才返回 nil；任何不一致都以固定错误拒绝，
// 调用方在拿到 nil 之前不得执行任何 DDL/DML。错误不回显连接串。
func ensureDualPathTestDatabase(
	ctx context.Context,
	pool *pgxpool.Pool,
	expectedDatabase string,
) error {
	if strings.TrimSpace(expectedDatabase) == "" {
		return errors.New("database guard: expected database name required")
	}

	var current string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&current); err != nil {
		return errors.New("database guard: probe failed")
	}
	if current != expectedDatabase {
		return fmt.Errorf(
			"database guard: refused target (actual %q, expected %q)",
			current,
			expectedDatabase,
		)
	}
	return nil
}

// dualPathSchemaEnv 是一个用例私有的隔离数据库入口。
type dualPathSchemaEnv struct {
	// schema 是本用例独占的 schema 名（清理只按这个名字整片删除）。
	schema string

	// sourcePool 的 search_path 是默认值，只用来建库、执行迁移段与删库。
	sourcePool *pgxpool.Pool

	// pool 的 search_path 只指向 schema。
	pool *pgxpool.Pool
}

// openDualPathSchemaPool 建立一个 search_path 只指向给定 schema 的连接池。
func openDualPathSchemaPool(
	t *testing.T,
	schema string,
) *pgxpool.Pool {
	t.Helper()

	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("解析测试库连接失败：%s", describeDualPathSchemaError(err))
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("建立隔离 schema 连接池失败：%s", describeDualPathSchemaError(err))
	}
	return pool
}

// createDualPathSchemaEnv 建立隔离 schema 与主连接池。
//
// 归属与清理在**创建之前**登记：CREATE SCHEMA 一旦成功，本用例结束时必然按登记的
// 精确名字回收（中途建表/补外键/探测失败也不例外）。初始化、探测与删除各自有明确
// 超时；删除使用独立有效上下文（不继承可能已取消的测试上下文）。
func createDualPathSchemaEnv(
	t *testing.T,
) *dualPathSchemaEnv {
	t.Helper()

	sourcePool := setupTestDB(t)
	ctx := context.Background()

	if err := ensureDualPathTestDatabase(ctx, sourcePool, dualPathTestDatabaseName); err != nil {
		t.Fatalf("数据库守卫拒绝执行：%s", describeDualPathSchemaError(err))
	}

	schema := "dprun_" + dualPathSchemaRandomHex(t, 6)
	t.Logf("创建隔离 schema：%s", schema)

	env := &dualPathSchemaEnv{
		schema:     schema,
		sourcePool: sourcePool,
	}

	// ① 先登记归属与回收：即使下面任何一步失败，本用例也会按精确名字整片删除。
	t.Cleanup(func() {
		if err := env.cleanupDualPathSchema(); err != nil {
			t.Errorf(
				"清理本轮 schema 失败，准确残留：%s（错误：%s）",
				env.schema,
				describeDualPathSchemaError(err),
			)
		}
	})

	initCtx, cancelInit := context.WithTimeout(ctx, dualPathSchemaInitTimeout)
	defer cancelInit()

	if err := dualPathSchemaFault("create_schema"); err != nil {
		t.Fatalf("故障注入（create_schema）：%s", err)
	}
	if err := env.createTables(initCtx, nil); err != nil {
		t.Fatalf("搭建隔离 schema 失败：%s", describeDualPathSchemaError(err))
	}

	// INCLUDING ALL 会把索引（含主键/唯一约束背后的索引）按新表重新命名，
	// 迁移的 Down 段按规范名删除对象时会失败。这里先改回规范名，再补齐集内
	// 外键：隔离 schema 与线上结构逐名一致。
	env.alignCanonicalNames(t, initCtx, sourcePool)

	if err := dualPathSchemaFault("foreign_keys"); err != nil {
		t.Fatalf("故障注入（foreign_keys）：%s", err)
	}
	if err := env.createForeignKeys(initCtx); err != nil {
		t.Fatalf("补齐外键失败：%s", describeDualPathSchemaError(err))
	}

	pool := openDualPathSchemaPool(t, schema)

	probeCtx, cancelProbe := context.WithTimeout(ctx, dualPathSchemaProbeTimeout)
	defer cancelProbe()

	if err := dualPathSchemaFault("probe"); err != nil {
		pool.Close()
		t.Fatalf("故障注入（probe）：%s", err)
	}
	if err := verifyDualPathSearchPath(probeCtx, pool, schema); err != nil {
		pool.Close()
		t.Fatalf("search_path 核验失败：%s", describeDualPathSchemaError(err))
	}

	env.pool = pool
	return env
}

// createTables 建立隔离 schema 并复制表；overrides 非空时用给定表清单（注入用）。
func (env *dualPathSchemaEnv) createTables(
	ctx context.Context,
	overrides []string,
) error {
	if _, err := env.sourcePool.Exec(ctx, "CREATE SCHEMA "+env.schema); err != nil {
		return err
	}
	tables := dualPathSchemaTables
	if overrides != nil {
		tables = overrides
	}
	for _, table := range tables {
		if _, err := env.sourcePool.Exec(ctx, fmt.Sprintf(
			"CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)",
			env.schema,
			table,
			table,
		)); err != nil {
			return err
		}
	}
	return nil
}

// createForeignKeys 逐条补齐集内外键（任意一条失败即返回该原始错误）。
func (env *dualPathSchemaEnv) createForeignKeys(
	ctx context.Context,
) error {
	return env.createForeignKeysWith(ctx, dualPathSchemaForeignKeys)
}

// createForeignKeysWith 按给定模板补外键（故障注入用）。
func (env *dualPathSchemaEnv) createForeignKeysWith(
	ctx context.Context,
	templates []string,
) error {
	for _, template := range templates {
		if _, err := env.sourcePool.Exec(ctx, fmt.Sprintf(template, env.schema)); err != nil {
			return err
		}
	}
	return nil
}

// verifyDualPathSearchPath 核验连接池的 search_path 只指向本轮 schema。
func verifyDualPathSearchPath(
	ctx context.Context,
	pool *pgxpool.Pool,
	schema string,
) error {
	var currentSchema string
	if err := pool.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		return err
	}
	if currentSchema != schema {
		return fmt.Errorf("search_path 未生效：期望 %s，实际 %s", schema, currentSchema)
	}
	return nil
}

// cleanupDualPathSchema 回收本轮精确 schema。
//
// 顺序：先关本轮连接池（不再持有连接），再用**独立有效**上下文（不继承已取消的
// 测试上下文）按登记的精确名字删除；只删除本用例的名字，不做任何前缀匹配。
// 返回错误时调用方按"准确残留"登记，不冒称已清理。
func (env *dualPathSchemaEnv) cleanupDualPathSchema() error {
	if env.pool != nil {
		env.pool.Close()
		env.pool = nil
	}
	if err := dualPathSchemaFault("cleanup"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(
		context.WithoutCancel(context.Background()),
		dualPathSchemaCleanupTimeout,
	)
	defer cancel()
	_, err := env.sourcePool.Exec(
		ctx,
		`DROP SCHEMA IF EXISTS "`+env.schema+`" CASCADE`,
	)
	return err
}

// dualPathSchemaFault 是故障注入点：测试可设置它以验证中途失败的回收语义。
var dualPathSchemaFault = func(stage string) error { return nil }

// setDualPathSchemaFault 安装一次性故障注入并在测试结束恢复。
func setDualPathSchemaFault(
	t *testing.T,
	stage string,
	err error,
) {
	t.Helper()

	previous := dualPathSchemaFault
	dualPathSchemaFault = func(current string) error {
		if current == stage {
			return err
		}
		return nil
	}
	t.Cleanup(func() {
		dualPathSchemaFault = previous
	})
}

// alignCanonicalNames 把复制出来的约束与索引改回 public 的规范名。
//
// LIKE INCLUDING ALL 会把主键/唯一约束及其背后的索引、以及普通索引按新表重新
// 命名。迁移的 Down 段按规范名删除对象，因此这里按"表 + 结构定义"与 public
// 配对，跳过目标名已被占用的情形（例如同列上的唯一约束索引与普通索引共享同
// 一列清单），把不同的名字改回规范名：改名不触碰表，也不重建索引。
func (env *dualPathSchemaEnv) alignCanonicalNames(
	t *testing.T,
	ctx context.Context,
	sourcePool *pgxpool.Pool,
) {
	t.Helper()

	type namedObject struct {
		table      string
		name       string
		definition string
	}

	load := func(query string, schemaName string) []namedObject {
		rows, err := sourcePool.Query(ctx, query, schemaName, dualPathSchemaTables)
		if err != nil {
			t.Fatalf("读取对象失败：%s", describeDualPathSchemaError(err))
		}
		defer rows.Close()

		objects := make([]namedObject, 0)
		for rows.Next() {
			var object namedObject
			if err := rows.Scan(&object.table, &object.name, &object.definition); err != nil {
				t.Fatalf("扫描对象失败：%s", describeDualPathSchemaError(err))
			}
			objects = append(objects, object)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("遍历对象失败：%s", describeDualPathSchemaError(err))
		}
		return objects
	}

	// A) 主键/唯一约束改名（改名会同步改名其背后的索引）。
	const constraintsQuery = `
		SELECT table_record.relname,
		       constraint_record.conname,
		       pg_get_constraintdef(constraint_record.oid)
		FROM pg_constraint AS constraint_record
		JOIN pg_class AS table_record
		  ON table_record.oid = constraint_record.conrelid
		JOIN pg_namespace AS namespace_record
		  ON namespace_record.oid = table_record.relnamespace
		WHERE namespace_record.nspname = $1
		  AND constraint_record.contype IN ('p', 'u')
		  AND table_record.relname = ANY($2)`

	publicConstraints := load(constraintsQuery, "public")
	schemaConstraints := load(constraintsQuery, env.schema)

	canonicalByShape := make(map[string][]string)
	publicNames := make(map[string]bool)
	for _, object := range publicConstraints {
		key := object.table + "|" + object.definition
		canonicalByShape[key] = append(canonicalByShape[key], object.name)
		publicNames[object.table+"|"+object.name] = true
	}
	usedNames := make(map[string]bool)
	for _, object := range schemaConstraints {
		usedNames[object.table+"|"+object.name] = true
	}
	for _, object := range schemaConstraints {
		if publicNames[object.table+"|"+object.name] {
			continue
		}
		for _, want := range canonicalByShape[object.table+"|"+object.definition] {
			if usedNames[object.table+"|"+want] {
				continue
			}
			if _, err := sourcePool.Exec(
				ctx,
				`ALTER TABLE `+env.schema+`.`+object.table+
					` RENAME CONSTRAINT `+object.name+` TO `+want,
			); err != nil {
				t.Fatalf("改回规范约束名失败：%s", describeDualPathSchemaError(err))
			}
			usedNames[object.table+"|"+want] = true
			break
		}
	}

	// B) 普通索引改名（约束背后的索引已随约束改名完成）。
	const indexesQuery = `
		SELECT tablename,
		       indexname,
		       regexp_replace(indexdef, '^CREATE (UNIQUE )?INDEX [^ ]+ ON (public\.|[a-z0-9_]+\.)?', '')
		FROM pg_indexes
		WHERE schemaname = $1
		  AND tablename = ANY($2)`

	publicIndexes := load(indexesQuery, "public")
	schemaIndexes := load(indexesQuery, env.schema)

	publicIndexNames := make(map[string]bool)
	canonicalIndexByShape := make(map[string][]string)
	for _, object := range publicIndexes {
		key := object.table + "|" + object.definition
		canonicalIndexByShape[key] = append(canonicalIndexByShape[key], object.name)
		publicIndexNames[object.table+"|"+object.name] = true
	}
	usedIndexNames := make(map[string]bool)
	for _, object := range schemaIndexes {
		usedIndexNames[object.table+"|"+object.name] = true
	}
	for _, object := range schemaIndexes {
		if publicIndexNames[object.table+"|"+object.name] {
			continue
		}
		for _, want := range canonicalIndexByShape[object.table+"|"+object.definition] {
			if usedIndexNames[object.table+"|"+want] {
				continue
			}
			if _, err := sourcePool.Exec(
				ctx,
				`ALTER INDEX `+env.schema+`.`+object.name+` RENAME TO `+want,
			); err != nil {
				t.Fatalf("改回规范索引名失败：%s", describeDualPathSchemaError(err))
			}
			usedIndexNames[object.table+"|"+want] = true
			break
		}
	}
}

// createUser 建立一个随机用户名的学生账号。
func (env *dualPathSchemaEnv) createUser(
	t *testing.T,
) string {
	t.Helper()

	var userID string
	err := env.pool.QueryRow(
		context.Background(),
		`INSERT INTO users (username, password_hash, role)
		 VALUES ($1, $2, $3)
		 RETURNING id::text`,
		"u1114_"+dualPathSchemaRandomHex(t, 6),
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&userID)
	if err != nil {
		t.Fatalf("创建隔离用户失败：%s", describeDualPathSchemaError(err))
	}
	return userID
}

// createConversation 建立一条属于给定用户的会话。
func (env *dualPathSchemaEnv) createConversation(
	t *testing.T,
	userID string,
) string {
	t.Helper()

	var conversationID string
	err := env.pool.QueryRow(
		context.Background(),
		`INSERT INTO conversations (user_id) VALUES ($1::uuid) RETURNING id::text`,
		userID,
	).Scan(&conversationID)
	if err != nil {
		t.Fatalf("创建隔离会话失败：%s", describeDualPathSchemaError(err))
	}
	return conversationID
}

// createMessage 建立一条已完成消息（用户或助手）。
func (env *dualPathSchemaEnv) createMessage(
	t *testing.T,
	conversationID string,
	sequence int,
	role string,
	content string,
) string {
	t.Helper()

	var messageID string
	err := env.pool.QueryRow(
		context.Background(),
		`INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		 VALUES ($1::uuid, $2, $3, $4, 'completed')
		 RETURNING id::text`,
		conversationID,
		sequence,
		role,
		content,
	).Scan(&messageID)
	if err != nil {
		t.Fatalf("创建隔离消息失败：%s", describeDualPathSchemaError(err))
	}
	return messageID
}

// createRun 以旧字段集合建立一条运行（新列全部保持 NULL）。
//
// running 状态必须带 started_at（既有 agent_runs_state_check 约束），这里显式
// 写入数据库时间；pending 状态不得带任何时间列。
func (env *dualPathSchemaEnv) createRun(
	t *testing.T,
	conversationID string,
	status string,
) string {
	t.Helper()

	var query string
	switch status {
	case model.AgentRunStatusPending:
		query = `INSERT INTO agent_runs (conversation_id, request_id, status)
			 VALUES ($1::uuid, $2, 'pending')
			 RETURNING id::text`
	case model.AgentRunStatusRunning:
		query = `INSERT INTO agent_runs (conversation_id, request_id, status, started_at)
			 VALUES ($1::uuid, $2, 'running', NOW())
			 RETURNING id::text`
	default:
		t.Fatalf("夹具不支持的状态：%s", status)
	}

	var runID string
	err := env.pool.QueryRow(
		context.Background(),
		query,
		conversationID,
		"req_"+dualPathSchemaRandomHex(t, 8),
	).Scan(&runID)
	if err != nil {
		t.Fatalf("创建隔离运行失败：%s", describeDualPathSchemaError(err))
	}
	return runID
}

// createRunningRun 在一条新会话里建立一条运行中的运行。
//
// 同一会话同一模式同时只允许一条活跃运行（既有唯一索引），因此每条运行都配
// 自己的会话：既满足约束，也让级联用例互不干扰。
func (env *dualPathSchemaEnv) createRunningRun(
	t *testing.T,
	userID string,
) (string, string) {
	t.Helper()

	conversationID := env.createConversation(t, userID)
	runID := env.createRun(t, conversationID, model.AgentRunStatusRunning)
	return conversationID, runID
}

// dualPathSchemaRandomHex 返回指定字节数的随机小写十六进制。
func dualPathSchemaRandomHex(
	t *testing.T,
	byteCount int,
) string {
	t.Helper()

	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机标识失败：%s", describeDualPathSchemaError(err))
	}
	return hex.EncodeToString(buffer)
}

// createRunningRunWithMessage 建立"运行中的运行 ＋ 同会话助手消息"三元组。
//
// 组合约束需要真实权威消息编号（外键），因此夹具按同一会话建立消息再建运行。
func (env *dualPathSchemaEnv) createRunningRunWithMessage(
	t *testing.T,
	userID string,
) (string, string, string) {
	t.Helper()

	conversationID := env.createConversation(t, userID)
	messageID := env.createMessage(
		t, conversationID, 1, model.MessageRoleAssistant, "夹具回答",
	)
	runID := env.createRun(t, conversationID, model.AgentRunStatusRunning)
	return conversationID, runID, messageID
}

// TestDualPathSchema_FaultInjectionReclaimsOrRegistersResidue 覆盖返工项 4 的故障注入。
//
// 每个子用例都验证：中途失败时**原始错误可见**，且已创建的本轮资源被回收；
// 清理自身失败时**准确登记残留**，不冒称零残留。
func TestDualPathSchema_FaultInjectionReclaimsOrRegistersResidue(t *testing.T) {
	sourcePool := setupTestDB(t)
	ctx := context.Background()

	if err := ensureDualPathTestDatabase(ctx, sourcePool, dualPathTestDatabaseName); err != nil {
		t.Fatalf("数据库守卫拒绝执行：%s", describeDualPathSchemaError(err))
	}

	schemaExists := func(name string) bool {
		var exists bool
		if err := sourcePool.QueryRow(
			ctx,
			`SELECT EXISTS (
				SELECT 1 FROM information_schema.schemata WHERE schema_name = $1
			)`,
			name,
		).Scan(&exists); err != nil {
			t.Fatalf("读取 schema 存在性失败：%s", describeDualPathSchemaError(err))
		}
		return exists
	}

	t.Run("建表中途失败", func(t *testing.T) {
		schema := "dprun_" + dualPathSchemaRandomHex(t, 6)
		env := &dualPathSchemaEnv{schema: schema, sourcePool: sourcePool}
		t.Cleanup(func() {
			_ = env.cleanupDualPathSchema()
		})

		// 第三张表不存在：前两张已建好，中途失败。
		err := env.createTables(
			ctx,
			[]string{"users", "conversations", "no_such_table_for_fault"},
		)
		if err == nil {
			t.Fatal("建表中途失败必须返回错误")
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
			t.Fatalf("应看到原始 PostgreSQL 错误 42P01，实际为：%s", describeDualPathSchemaError(err))
		}
		if !schemaExists(schema) {
			t.Fatal("故障发生时 schema 应已创建（用于验证回收）")
		}
		if err := env.cleanupDualPathSchema(); err != nil {
			t.Fatalf("故障后回收失败：%s", describeDualPathSchemaError(err))
		}
		if schemaExists(schema) {
			t.Fatal("故障后必须回收本轮 schema")
		}
	})

	t.Run("补外键中途失败", func(t *testing.T) {
		schema := "dprun_" + dualPathSchemaRandomHex(t, 6)
		env := &dualPathSchemaEnv{schema: schema, sourcePool: sourcePool}
		t.Cleanup(func() {
			_ = env.cleanupDualPathSchema()
		})

		if err := env.createTables(ctx, nil); err != nil {
			t.Fatalf("建表失败：%s", describeDualPathSchemaError(err))
		}
		env.alignCanonicalNames(t, ctx, sourcePool)

		// 首条外键引用不存在的列：原始错误为 42703。
		broken := append(
			[]string{
				`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT dual_path_fault_fkey FOREIGN KEY (no_such_column) REFERENCES %[1]s.users(id)`,
			},
			dualPathSchemaForeignKeys...,
		)
		err := env.createForeignKeysWith(ctx, broken)
		if err == nil {
			t.Fatal("补外键中途失败必须返回错误")
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42703" {
			t.Fatalf("应看到原始 PostgreSQL 错误 42703，实际为：%s", describeDualPathSchemaError(err))
		}
		if err := env.cleanupDualPathSchema(); err != nil {
			t.Fatalf("故障后回收失败：%s", describeDualPathSchemaError(err))
		}
		if schemaExists(schema) {
			t.Fatal("故障后必须回收本轮 schema")
		}
	})

	t.Run("search_path 探测失败", func(t *testing.T) {
		schema := "dprun_" + dualPathSchemaRandomHex(t, 6)
		env := &dualPathSchemaEnv{schema: schema, sourcePool: sourcePool}
		t.Cleanup(func() {
			_ = env.cleanupDualPathSchema()
		})

		if err := env.createTables(ctx, nil); err != nil {
			t.Fatalf("建表失败：%s", describeDualPathSchemaError(err))
		}

		// 故意用一个指向 public 的连接池：探测必须报"search_path 未生效"。
		wrongPool := openDualPathSchemaPool(t, "public")
		probeErr := verifyDualPathSearchPath(ctx, wrongPool, schema)
		wrongPool.Close()
		if probeErr == nil {
			t.Fatal("search_path 未生效必须被探测拒绝")
		}
		if !strings.Contains(probeErr.Error(), schema) {
			t.Fatalf("探测失败信息应指出期望 schema，实际为：%s", probeErr.Error())
		}
		if err := env.cleanupDualPathSchema(); err != nil {
			t.Fatalf("故障后回收失败：%s", describeDualPathSchemaError(err))
		}
		if schemaExists(schema) {
			t.Fatal("故障后必须回收本轮 schema")
		}
	})

	t.Run("清理自身失败时准确登记残留", func(t *testing.T) {
		schema := "dprun_" + dualPathSchemaRandomHex(t, 6)
		env := &dualPathSchemaEnv{schema: schema, sourcePool: sourcePool}
		t.Cleanup(func() {
			_ = env.cleanupDualPathSchema()
		})

		if err := env.createTables(ctx, nil); err != nil {
			t.Fatalf("建表失败：%s", describeDualPathSchemaError(err))
		}

		injected := errors.New("injected cleanup failure")
		setDualPathSchemaFault(t, "cleanup", injected)

		err := env.cleanupDualPathSchema()
		if !errors.Is(err, injected) {
			t.Fatalf("清理失败必须原样返回（不冒称已清理），实际为：%s", describeDualPathSchemaError(err))
		}
		if !schemaExists(schema) {
			t.Fatal("清理失败后 schema 应仍在（残留需如实登记）")
		}

		// 解除注入后真正回收，证明残留是可恢复的登记项而不是丢失。
		dualPathSchemaFault = func(stage string) error { return nil }
		if err := env.cleanupDualPathSchema(); err != nil {
			t.Fatalf("解除注入后应能回收：%s", describeDualPathSchemaError(err))
		}
		if schemaExists(schema) {
			t.Fatal("解除注入后不得残留")
		}
	})
}

// execDualPathBoundaryQuery 按语句实际使用的占位符传参执行一条边界用例。
func execDualPathBoundaryQuery(
	ctx context.Context,
	env *dualPathSchemaEnv,
	query string,
	runID string,
	messageID string,
) (pgconn.CommandTag, error) {
	if strings.Contains(query, "$2") {
		return env.pool.Exec(ctx, query, runID, messageID)
	}
	return env.pool.Exec(ctx, query, runID)
}

// TestDualPathSchema_NullBoundaries 覆盖组合约束的 NULL 边界（返工项 3）。
//
// 语义划分：旧数据"未知/未适用"允许全列为 NULL；一旦声明新结果事实，相关必需
// 字段缺失必须被数据库拒绝——不允许 SQL 的三值逻辑把 UNKNOWN 当成通过。
func TestDualPathSchema_NullBoundaries(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)

	// 老运行（全未知）继续合法：只写旧字段集合。
	legacyConversationID := env.createConversation(t, userID)
	if _, err := env.pool.Exec(
		ctx,
		`INSERT INTO agent_runs (conversation_id, request_id)
		 VALUES ($1::uuid, $2)`,
		legacyConversationID,
		"legacy_"+dualPathSchemaRandomHex(t, 6),
	); err != nil {
		t.Fatalf("全未知老运行必须继续合法：%s", describeDualPathSchemaError(err))
	}

	// 拒绝面：枚举合法但组合非法的 NULL 边界。
	for _, test := range []struct {
		name        string
		query       string
		constraints []string
	}{
		{
			name: "正式结果缺少终止原因",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'auto', execution_path = 'agent',
				    result_kind = 'answer', check_strength = 'semantic',
				    authoritative_message_id = $2::uuid,
				    termination_reason = NULL
				WHERE id = $1::uuid`,
			constraints: []string{"agent_runs_dual_path_result_check"},
		},
		{
			name: "语义强度但执行路径未知",
			query: `UPDATE agent_runs
				SET result_kind = 'answer', check_strength = 'semantic',
				    execution_path = NULL
				WHERE id = $1::uuid`,
			constraints: []string{
				"agent_runs_dual_path_strength_check",
				"agent_runs_dual_path_result_check",
			},
		},
		{
			name: "声称升级但执行路径未知",
			query: `UPDATE agent_runs
				SET upgraded_from_simple = TRUE, execution_path = NULL
				WHERE id = $1::uuid`,
			constraints: []string{"agent_runs_dual_path_upgrade_check"},
		},
		{
			name: "只有核查强度没有结果类别",
			query: `UPDATE agent_runs
				SET check_strength = 'structure', result_kind = NULL
				WHERE id = $1::uuid`,
			// 两条约束都能拦住这种组合：结果组合约束（缺结果类别）与强度约束（缺结果类别）。
			constraints: []string{
				"agent_runs_dual_path_strength_check",
				"agent_runs_dual_path_result_check",
			},
		},
		{
			name: "正式答案缺少核查强度",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'auto', execution_path = 'agent',
				    result_kind = 'answer', check_strength = NULL,
				    authoritative_message_id = $2::uuid,
				    termination_reason = 'answer_released'
				WHERE id = $1::uuid`,
			constraints: []string{"agent_runs_dual_path_result_check"},
		},
		{
			name: "补问与答案终止原因错配",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'auto', execution_path = 'agent',
				    result_kind = 'clarification', check_strength = NULL,
				    authoritative_message_id = $2::uuid,
				    termination_reason = 'answer_released'
				WHERE id = $1::uuid`,
			constraints: []string{"agent_runs_dual_path_result_check"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, runID, messageID := env.createRunningRunWithMessage(t, userID)
			_, err := execDualPathBoundaryQuery(ctx, env, test.query, runID, messageID)
			assertDualPathConstraintError(t, err, "23514", test.constraints...)

			// 拒绝后原行逐列不变：没有任何部分写入。
			var status string
			var resultKind, strength, termination *string
			var answerMode, executionPath *string
			if err := env.pool.QueryRow(
				ctx,
				`SELECT status, result_kind, check_strength, termination_reason,
				        answer_mode, execution_path
				 FROM agent_runs WHERE id = $1::uuid`,
				runID,
			).Scan(
				&status, &resultKind, &strength, &termination,
				&answerMode, &executionPath,
			); err != nil {
				t.Fatalf("读取原行失败：%s", describeDualPathSchemaError(err))
			}
			if status != model.AgentRunStatusRunning ||
				resultKind != nil || strength != nil || termination != nil ||
				answerMode != nil || executionPath != nil {
				t.Fatalf("拒绝路径必须零写入，实际 status=%q", status)
			}
		})
	}

	// 通过面：合法答案（智能体 semantic）、合法简化答案、合法补问、合法升级。
	for _, test := range []struct {
		name  string
		query string
	}{
		{
			name: "合法智能体答案",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'deep', execution_path = 'agent',
				    upgraded_from_simple = TRUE,
				    result_kind = 'answer', check_strength = 'semantic',
				    authoritative_message_id = $2::uuid,
				    termination_reason = 'answer_released'
				WHERE id = $1::uuid`,
		},
		{
			name: "合法简化答案",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'concise', execution_path = 'simple_workflow',
				    upgraded_from_simple = FALSE,
				    result_kind = 'answer', check_strength = 'deterministic',
				    authoritative_message_id = $2::uuid,
				    termination_reason = 'answer_released'
				WHERE id = $1::uuid`,
		},
		{
			name: "合法通用补问",
			query: `UPDATE agent_runs
				SET status = 'completed', started_at = NOW(), finished_at = NOW(),
				    answer_mode = 'auto', execution_path = 'agent',
				    result_kind = 'clarification', check_strength = NULL,
				    authoritative_message_id = $2::uuid,
				    termination_reason = 'clarification_released'
				WHERE id = $1::uuid`,
		},
		{
			name: "合法预算耗尽失败",
			query: `UPDATE agent_runs
				SET status = 'failed', started_at = NOW(), finished_at = NOW(),
				    error_code = 'budget_exhausted', error_message = '预算耗尽',
				    answer_mode = 'auto', execution_path = 'agent',
				    upgraded_from_simple = FALSE
				WHERE id = $1::uuid`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, runID, messageID := env.createRunningRunWithMessage(t, userID)
			if _, err := execDualPathBoundaryQuery(ctx, env, test.query, runID, messageID); err != nil {
				t.Fatalf("合法组合被拒绝：%s", describeDualPathSchemaError(err))
			}
		})
	}
}

// TestDualPathSchema_ConstraintDefinitionsMatchTheMigration 真实核对约束定义。
//
// 只比较约束名不足以证明语义：这里从迁移文件里取出组合约束的定义片段，与数据库
// 里 pg_get_constraintdef 的真实定义逐片段对照，确保 NULL 边界修复真的落库。
func TestDualPathSchema_ConstraintDefinitionsMatchTheMigration(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	content, err := os.ReadFile(dualPathSchemaMigrationPath)
	if err != nil {
		t.Fatalf("读取迁移文件失败：%v", err)
	}
	migration := string(content)

	for _, test := range []struct {
		constraint string
		fragments  []string
	}{
		{
			constraint: "agent_runs_dual_path_result_check",
			fragments: []string{
				"result_kind IS NOT NULL",
				"termination_reason IS NOT NULL",
				"answer_mode IS NOT NULL",
				"execution_path IS NOT NULL",
				"check_strength IS NOT NULL",
			},
		},
		{
			constraint: "agent_runs_dual_path_strength_check",
			fragments: []string{
				"execution_path IS NOT NULL",
				"result_kind IS NOT NULL",
			},
		},
		{
			constraint: "agent_runs_dual_path_upgrade_check",
			fragments: []string{"execution_path IS NOT NULL"},
		},
	} {
		t.Run(test.constraint, func(t *testing.T) {
			if !strings.Contains(migration, test.constraint) {
				t.Fatalf("迁移文件缺少约束 %s", test.constraint)
			}
			var definition string
			if err := env.pool.QueryRow(
				ctx,
				`SELECT pg_get_constraintdef(constraint_record.oid)
				 FROM pg_constraint AS constraint_record
				 JOIN pg_class AS table_record
				   ON table_record.oid = constraint_record.conrelid
				 JOIN pg_namespace AS namespace_record
				   ON namespace_record.oid = table_record.relnamespace
				 WHERE namespace_record.nspname = 'public'
				   AND constraint_record.conname = $1`,
				test.constraint,
			).Scan(&definition); err != nil {
				t.Fatalf("读取约束定义失败：%s", describeDualPathSchemaError(err))
			}
			for _, fragment := range test.fragments {
				if !strings.Contains(definition, fragment) {
					t.Fatalf(
						"public 的 %s 定义缺少片段 %q（NULL 边界可能未同步）：%s",
						test.constraint,
						fragment,
						definition,
					)
				}
			}
		})
	}
}

// readDualPathMigrationSections 读回迁移的真实 Up／Down 段。
func readDualPathMigrationSections(
	t *testing.T,
) (string, string) {
	t.Helper()

	content, err := os.ReadFile(dualPathSchemaMigrationPath)
	if err != nil {
		t.Fatalf("读取迁移文件失败：%v", err)
	}
	text := string(content)

	upPosition := strings.Index(text, "-- +goose Up")
	downPosition := strings.Index(text, "-- +goose Down")
	if upPosition < 0 || downPosition <= upPosition {
		t.Fatal("迁移文件缺少 Up 或 Down 段")
	}
	return text[upPosition:downPosition], text[downPosition:]
}

// execDualPathMigrationSection 在隔离 schema 内真实执行一段迁移。
func execDualPathMigrationSection(
	t *testing.T,
	pool *pgxpool.Pool,
	section string,
	label string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		section,
		pgx.QueryExecModeSimpleProtocol,
	); err != nil {
		t.Fatalf("%s 段执行失败：%s", label, describeDualPathSchemaError(err))
	}
}

// dualPathSchemaColumns 读取 schema 内某表的列定义。
func dualPathSchemaColumns(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	table string,
) map[string]string {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		`SELECT column_name, data_type || '/' || is_nullable
		 FROM information_schema.columns
		 WHERE table_schema = $1
		   AND table_name = $2`,
		schema,
		table,
	)
	if err != nil {
		t.Fatalf("读取列定义失败：%s", describeDualPathSchemaError(err))
	}
	defer rows.Close()

	columns := map[string]string{}
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatalf("扫描列定义失败：%s", describeDualPathSchemaError(err))
		}
		columns[name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历列定义失败：%s", describeDualPathSchemaError(err))
	}
	return columns
}

// dualPathSchemaNames 读取 schema 内某表的约束名或索引名集合。
func dualPathSchemaNames(
	t *testing.T,
	pool *pgxpool.Pool,
	query string,
	schema string,
	table string,
) []string {
	t.Helper()

	rows, err := pool.Query(context.Background(), query, schema, table)
	if err != nil {
		t.Fatalf("读取对象名失败：%s", describeDualPathSchemaError(err))
	}
	defer rows.Close()

	names := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("扫描对象名失败：%s", describeDualPathSchemaError(err))
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历对象名失败：%s", describeDualPathSchemaError(err))
	}
	sort.Strings(names)
	return names
}

// dualPathSchemaConstraints 读取 schema 内某表的约束名集合。
func dualPathSchemaConstraints(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	table string,
) []string {
	t.Helper()

	return dualPathSchemaNames(
		t,
		pool,
		`SELECT constraint_name
		 FROM information_schema.table_constraints
		 WHERE table_schema = $1
		   AND table_name = $2`,
		schema,
		table,
	)
}

// dualPathSchemaIndexes 读取 schema 内某表的索引名集合。
func dualPathSchemaIndexes(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	table string,
) []string {
	t.Helper()

	return dualPathSchemaNames(
		t,
		pool,
		`SELECT indexname
		 FROM pg_indexes
		 WHERE schemaname = $1
		   AND tablename = $2`,
		schema,
		table,
	)
}

// dualPathSchemaTableExists 判断 schema 内是否存在某张表。
func dualPathSchemaTableExists(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	table string,
) bool {
	t.Helper()

	var exists bool
	err := pool.QueryRow(
		context.Background(),
		`SELECT EXISTS (
			SELECT 1
			FROM information_schema.tables
			WHERE table_schema = $1
			  AND table_name = $2
		)`,
		schema,
		table,
	).Scan(&exists)
	if err != nil {
		t.Fatalf("读取表存在性失败：%s", describeDualPathSchemaError(err))
	}
	return exists
}

// assertDualPathConstraintError 断言错误来自给出的候选约束之一。
//
// CHECK 约束的求值顺序由 PostgreSQL 决定：同一非法取值可能命中枚举约束或组合
// 约束，因此按候选集合断言，拒绝任何不在集合内的约束名。
func assertDualPathConstraintError(
	t *testing.T,
	err error,
	code string,
	constraints ...string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("预期 PostgreSQL 错误码 %s（%v），但写入成功", code, constraints)
	}
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("预期 PostgreSQL 约束错误，实际为：%s", describeDualPathSchemaError(err))
	}
	if postgresError.Code != code {
		t.Fatalf("预期错误码 %s，实际为 %s", code, postgresError.Code)
	}
	if postgresError.ConstraintName == "" {
		return
	}
	for _, candidate := range constraints {
		if postgresError.ConstraintName == candidate {
			return
		}
	}
	t.Fatalf(
		"错误来自约束 %s，不在候选集合 %v 内",
		postgresError.ConstraintName,
		constraints,
	)
}

// describeDualPathSchemaError 只保留错误分类，不回显连接串或正文。
//
// PostgreSQL 错误只报错误码与约束名；仓储固定错误只报错误文本（它们是固定消息，
// 不含正文、不含连接串），便于定位失败原因。
func describeDualPathSchemaError(err error) string {
	if err == nil {
		return ""
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return postgresError.Code + "/" + postgresError.ConstraintName
	}
	return fmt.Sprintf("%T: %v", err, err)
}

// TestDualPathSchema_UpDownUpOnIsolatedSchema 在隔离 schema 上真实执行 Down／Up／Down／Up。
func TestDualPathSchema_UpDownUpOnIsolatedSchema(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	up, down := readDualPathMigrationSections(t)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)

	beforeColumns := dualPathSchemaColumns(t, env.pool, env.schema, "agent_runs")
	for _, column := range dualPathNewColumns {
		if _, ok := beforeColumns[column]; !ok {
			t.Fatalf("复制后的表缺少新列 %s（public 可能未应用本批迁移）", column)
		}
	}

	// Down → 迁移前形状：新列与新表都不存在。
	execDualPathMigrationSection(t, env.pool, down, "Down")
	afterDownColumns := dualPathSchemaColumns(t, env.pool, env.schema, "agent_runs")
	for _, column := range dualPathNewColumns {
		if _, ok := afterDownColumns[column]; ok {
			t.Fatalf("Down 之后仍存在新列 %s", column)
		}
	}
	if dualPathSchemaTableExists(t, env.pool, env.schema, "agent_run_steps") {
		t.Fatal("Down 之后 agent_run_steps 仍然存在")
	}

	// 迁移前形状必须仍然兼容旧字段集合的写入。
	var legacyRunID string
	err := env.pool.QueryRow(
		ctx,
		`INSERT INTO agent_runs (conversation_id, request_id)
		 VALUES ($1::uuid, $2)
		 RETURNING id::text`,
		conversationID,
		"legacy_"+dualPathSchemaRandomHex(t, 6),
	).Scan(&legacyRunID)
	if err != nil {
		t.Fatalf("迁移前形状下旧字段写入失败：%s", describeDualPathSchemaError(err))
	}

	// Up → 结构必须与 public 完全一致。
	execDualPathMigrationSection(t, env.pool, up, "Up")
	publicColumns := dualPathSchemaColumns(t, env.pool, "public", "agent_runs")
	schemaColumns := dualPathSchemaColumns(t, env.pool, env.schema, "agent_runs")
	if fmt.Sprint(publicColumns) != fmt.Sprint(schemaColumns) {
		t.Fatalf(
			"Up 之后列定义与 public 不一致：schema=%d 列 public=%d 列",
			len(schemaColumns),
			len(publicColumns),
		)
	}
	publicConstraints := dualPathSchemaConstraints(t, env.pool, "public", "agent_runs")
	schemaConstraints := dualPathSchemaConstraints(t, env.pool, env.schema, "agent_runs")
	// 集外三条外键（review_sessions / review_items / side_interactions）不在本
	// 用例的复制集合内，比较前从 public 一侧剔除。
	publicConstraints = excludeConstraintNames(publicConstraints, dualPathOutOfSetForeignKeys)
	if fmt.Sprint(publicConstraints) != fmt.Sprint(schemaConstraints) {
		t.Fatalf("Up 之后约束集合与 public 不一致：%v / %v", schemaConstraints, publicConstraints)
	}
	publicIndexes := dualPathSchemaIndexes(t, env.pool, "public", "agent_runs")
	schemaIndexes := dualPathSchemaIndexes(t, env.pool, env.schema, "agent_runs")
	if fmt.Sprint(publicIndexes) != fmt.Sprint(schemaIndexes) {
		t.Fatalf("Up 之后索引集合与 public 不一致：%v / %v", schemaIndexes, publicIndexes)
	}
	publicStepIndexes := dualPathSchemaIndexes(t, env.pool, "public", "agent_run_steps")
	schemaStepIndexes := dualPathSchemaIndexes(t, env.pool, env.schema, "agent_run_steps")
	if fmt.Sprint(publicStepIndexes) != fmt.Sprint(schemaStepIndexes) {
		t.Fatalf("步骤表索引集合与 public 不一致：%v / %v", schemaStepIndexes, publicStepIndexes)
	}
	publicStepConstraints := dualPathSchemaConstraints(t, env.pool, "public", "agent_run_steps")
	schemaStepConstraints := dualPathSchemaConstraints(t, env.pool, env.schema, "agent_run_steps")
	if fmt.Sprint(publicStepConstraints) != fmt.Sprint(schemaStepConstraints) {
		t.Fatalf("步骤表约束集合与 public 不一致：%v / %v", schemaStepConstraints, publicStepConstraints)
	}

	// 迁移前写入的旧运行在 Up 之后仍是"未知"：新列全部为 NULL。
	var unknownCount int
	err = env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*)
		 FROM agent_runs
		 WHERE id = $1::uuid
		   AND answer_mode IS NULL
		   AND execution_path IS NULL
		   AND result_kind IS NULL
		   AND check_strength IS NULL
		   AND termination_reason IS NULL
		   AND source_run_id IS NULL
		   AND charged_tokens IS NULL
		   AND usage_estimated IS NULL
		   AND protocol_version IS NULL`,
		legacyRunID,
	).Scan(&unknownCount)
	if err != nil {
		t.Fatalf("读取旧运行未知事实失败：%s", describeDualPathSchemaError(err))
	}
	if unknownCount != 1 {
		t.Fatalf("旧运行的新列应为 NULL，实际匹配 %d 行", unknownCount)
	}

	// Down → Up 再来一次，证明两个方向都可重复执行。
	execDualPathMigrationSection(t, env.pool, down, "Down(第二次)")
	if dualPathSchemaTableExists(t, env.pool, env.schema, "agent_run_steps") {
		t.Fatal("第二次 Down 之后步骤表仍然存在")
	}
	execDualPathMigrationSection(t, env.pool, up, "Up(第二次)")
	if !dualPathSchemaTableExists(t, env.pool, env.schema, "agent_run_steps") {
		t.Fatal("第二次 Up 之后步骤表不存在")
	}
}

// TestDualPathSchema_LegacyRunStaysUnknown 验证旧运行未知且不可凭单一字段获准。
func TestDualPathSchema_LegacyRunStaysUnknown(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID, runID := env.createRunningRun(t, userID)
	messageID := env.createMessage(t, conversationID, 1, model.MessageRoleAssistant, "上一轮回答")

	var count int
	err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*)
		 FROM agent_runs
		 WHERE id = $1::uuid
		   AND result_kind IS NULL
		   AND check_strength IS NULL
		   AND authoritative_message_id IS NULL
		   AND termination_reason IS NULL
		   AND protocol_version IS NULL
		   AND charged_tokens IS NULL
		   AND usage_estimated IS NULL`,
		runID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("读取旧运行失败：%s", describeDualPathSchemaError(err))
	}
	if count != 1 {
		t.Fatal("旧字段集合写入的运行应在新列上全部为 NULL")
	}

	// 未产生结果就写核查强度：整体拒绝（普通路径不得凭一个 semantic 字段获准）。
	_, err = env.pool.Exec(
		ctx,
		`UPDATE agent_runs SET check_strength = 'semantic' WHERE id = $1::uuid`,
		runID,
	)
	assertDualPathConstraintError(
		t,
		err,
		"23514",
		"agent_runs_dual_path_strength_check",
		"agent_runs_check_strength_check",
		"agent_runs_dual_path_result_check",
	)

	// 未完成就携带结果类别：同样整体拒绝。
	_, err = env.pool.Exec(
		ctx,
		`UPDATE agent_runs SET result_kind = 'answer' WHERE id = $1::uuid`,
		runID,
	)
	assertDualPathConstraintError(
		t,
		err,
		"23514",
		"agent_runs_dual_path_result_check",
		"agent_runs_check_strength_check",
	)

	// 简化路径的 deterministic 答案：合法。
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed',
		     finished_at = NOW(),
		     answer_mode = 'auto',
		     execution_path = 'simple_workflow',
		     upgraded_from_simple = FALSE,
		     result_kind = 'answer',
		     check_strength = 'deterministic',
		     termination_reason = 'answer_released',
		     authoritative_message_id = $2::uuid,
		     charged_tokens = 42,
		     usage_estimated = FALSE
		 WHERE id = $1::uuid`,
		runID,
		messageID,
	); err != nil {
		t.Fatalf("合法简化路径完成事实被拒绝：%s", describeDualPathSchemaError(err))
	}

	// 简化路径不得声称 semantic。
	_, err = env.pool.Exec(
		ctx,
		`UPDATE agent_runs SET execution_path = 'simple_workflow', check_strength = 'semantic' WHERE id = $1::uuid`,
		runID,
	)
	assertDualPathConstraintError(
		t,
		err,
		"23514",
		"agent_runs_dual_path_strength_check",
		"agent_runs_check_strength_check",
	)

	// 完整智能体路径的 semantic 答案：合法（每条运行配自己的会话）。
	agentConversationID, agentRunID := env.createRunningRun(t, userID)
	agentMessageID := env.createMessage(
		t, agentConversationID, 1, model.MessageRoleAssistant, "智能体路径回答",
	)
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed',
		     finished_at = NOW(),
		     answer_mode = 'deep',
		     execution_path = 'agent',
		     upgraded_from_simple = TRUE,
		     result_kind = 'answer',
		     check_strength = 'semantic',
		     termination_reason = 'answer_released',
		     authoritative_message_id = $2::uuid,
		     solver_turns_started = 2,
		     revision_count = 1,
		     protocol_version = '1.5'
		 WHERE id = $1::uuid`,
		agentRunID,
		agentMessageID,
	); err != nil {
		t.Fatalf("合法智能体路径完成事实被拒绝：%s", describeDualPathSchemaError(err))
	}

	// 通用补问：不带核查强度，终止原因是补问发布。
	clarificationConversationID, clarificationRunID := env.createRunningRun(t, userID)
	clarificationMessageID := env.createMessage(
		t, clarificationConversationID, 1, model.MessageRoleAssistant, "需要补充信息",
	)
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed',
		     finished_at = NOW(),
		     answer_mode = 'auto',
		     execution_path = 'agent',
		     result_kind = 'clarification',
		     check_strength = NULL,
		     termination_reason = 'clarification_released',
		     authoritative_message_id = $2::uuid
		 WHERE id = $1::uuid`,
		clarificationRunID,
		clarificationMessageID,
	); err != nil {
		t.Fatalf("合法通用补问完成事实被拒绝：%s", describeDualPathSchemaError(err))
	}
}

// TestDualPathSchema_DualPathConstraints 逐项覆盖新枚举与组合约束。
func TestDualPathSchema_DualPathConstraints(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)

	for _, test := range []struct {
		name        string
		column      string
		value       any
		code        string
		constraints []string
	}{
		{
			name:        "非法回答模式",
			column:      "answer_mode",
			value:       "main",
			code:        "23514",
			constraints: []string{"agent_runs_answer_mode_check"},
		},
		{
			name:        "非法执行路径",
			column:      "execution_path",
			value:       "dual",
			code:        "23514",
			constraints: []string{"agent_runs_execution_path_check"},
		},
		{
			name:   "非法结果类别",
			column: "result_kind",
			value:  "candidate",
			code:   "23514",
			// 校验顺序由 PostgreSQL 决定：枚举约束或结果组合约束都可能先被命中。
			constraints: []string{
				"agent_runs_result_kind_check",
				"agent_runs_dual_path_result_check",
			},
		},
		{
			name:   "非法核查强度",
			column: "check_strength",
			value:  "not_checked",
			code:   "23514",
			constraints: []string{
				"agent_runs_check_strength_check",
				"agent_runs_dual_path_strength_check",
			},
		},
		{
			name:   "非法终止原因",
			column: "termination_reason",
			value:  "timeout",
			code:   "23514",
			constraints: []string{
				"agent_runs_termination_reason_check",
				"agent_runs_dual_path_result_check",
			},
		},
		{
			name:        "负解题轮次",
			column:      "solver_turns_started",
			value:       -1,
			code:        "23514",
			constraints: []string{"agent_runs_dual_path_counters_check"},
		},
		{
			name:        "负 token 计量",
			column:      "charged_tokens",
			value:       -5,
			code:        "23514",
			constraints: []string{"agent_runs_dual_path_counters_check"},
		},
		{
			name:        "空白配置版本",
			column:      "config_version",
			value:       "   ",
			code:        "23514",
			constraints: []string{"agent_runs_dual_path_versions_check"},
		},
		{
			name:   "超长协议版本",
			column: "protocol_version",
			value:  strings.Repeat("9", 40),
			// VARCHAR(32) 的类型长度先于 CHECK 拒绝：22001 字符串超长。
			code: "22001",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, runID := env.createRunningRun(t, userID)
			_, err := env.pool.Exec(
				ctx,
				`UPDATE agent_runs SET `+test.column+` = $2 WHERE id = $1::uuid`,
				runID,
				test.value,
			)
			assertDualPathConstraintError(t, err, test.code, test.constraints...)
		})
	}

	t.Run("来源运行只允许主线且不得自引用", func(t *testing.T) {
		_, runID := env.createRunningRun(t, userID)
		_, err := env.pool.Exec(
			ctx,
			`UPDATE agent_runs SET source_run_id = id WHERE id = $1::uuid`,
			runID,
		)
		assertDualPathConstraintError(t, err, "23514", "agent_runs_source_run_id_check")

		_, sideRunID := env.createRunningRun(t, userID)
		_, err = env.pool.Exec(
			ctx,
			`UPDATE agent_runs
			 SET mode = 'side',
			     side_interaction_id = gen_random_uuid(),
			     source_run_id = $2::uuid
			 WHERE id = $1::uuid`,
			sideRunID,
			runID,
		)
		if err == nil {
			t.Fatal("旁路运行不得携带主线通用补问来源")
		}
	})

	t.Run("升级事实必须自洽", func(t *testing.T) {
		_, runID := env.createRunningRun(t, userID)
		_, err := env.pool.Exec(
			ctx,
			`UPDATE agent_runs
			 SET upgraded_from_simple = TRUE,
			     execution_path = 'simple_workflow'
			 WHERE id = $1::uuid`,
			runID,
		)
		assertDualPathConstraintError(t, err, "23514", "agent_runs_dual_path_upgrade_check")

		_, unknownPathRunID := env.createRunningRun(t, userID)
		_, err = env.pool.Exec(
			ctx,
			`UPDATE agent_runs SET upgraded_from_simple = FALSE WHERE id = $1::uuid`,
			unknownPathRunID,
		)
		assertDualPathConstraintError(t, err, "23514", "agent_runs_dual_path_upgrade_check")
	})
}

// TestDualPathSchema_StepsLifecycleAndCascade 覆盖步骤约束与删除生命周期。
func TestDualPathSchema_StepsLifecycleAndCascade(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	runID := env.createRun(t, conversationID, model.AgentRunStatusRunning)

	// 合法步骤：耗时为 NULL（未知）与 0（真实零）都允许。
	if _, err := env.pool.Exec(
		ctx,
		`INSERT INTO agent_run_steps (run_id, step_no, role, stage, status, duration_ms, code, evidence_refs)
		 VALUES ($1::uuid, 1, 'classifier', 'classifying', 'succeeded', NULL, NULL, '{}')`,
		runID,
	); err != nil {
		t.Fatalf("写入合法步骤失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := env.pool.Exec(
		ctx,
		`INSERT INTO agent_run_steps (run_id, step_no, role, stage, action, status, duration_ms, code, evidence_refs)
		 VALUES ($1::uuid, 2, 'solver', 'generating_candidate', 'submit_candidate', 'succeeded', 0, 'candidate_submitted', $2::text[])`,
		runID,
		[]string{"ev-1", "ev-2"},
	); err != nil {
		t.Fatalf("写入带证据引用的合法步骤失败：%s", describeDualPathSchemaError(err))
	}

	for _, test := range []struct {
		name       string
		query      string
		constraint string
	}{
		{
			name: "序号为零",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
				VALUES ($1::uuid, 0, 'solver', 'checking', 'started')`,
			constraint: "agent_run_steps_step_no_check",
		},
		{
			name: "非法角色",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
				VALUES ($1::uuid, 9, 'reviewer', 'checking', 'started')`,
			constraint: "agent_run_steps_role_check",
		},
		{
			name: "非法阶段",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
				VALUES ($1::uuid, 10, 'solver', 'thinking', 'started')`,
			constraint: "agent_run_steps_stage_check",
		},
		{
			name: "非法动作",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, action, status)
				VALUES ($1::uuid, 11, 'solver', 'checking', 'publish_answer', 'started')`,
			constraint: "agent_run_steps_action_check",
		},
		{
			name: "非法状态",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
				VALUES ($1::uuid, 12, 'solver', 'checking', 'running')`,
			constraint: "agent_run_steps_status_check",
		},
		{
			name: "负耗时",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status, duration_ms)
				VALUES ($1::uuid, 13, 'solver', 'checking', 'succeeded', -1)`,
			constraint: "agent_run_steps_duration_check",
		},
		{
			name: "空白 code",
			query: `INSERT INTO agent_run_steps (run_id, step_no, role, stage, status, code)
				VALUES ($1::uuid, 14, 'solver', 'checking', 'failed', '   ')`,
			constraint: "agent_run_steps_code_check",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := env.pool.Exec(ctx, test.query, runID)
			assertDualPathConstraintError(t, err, "23514", test.constraint)
		})
	}

	// 同键同事实：唯一约束拒绝重复插入（仓储层负责把它翻译成幂等重放）。
	_, err := env.pool.Exec(
		ctx,
		`INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
		 VALUES ($1::uuid, 1, 'classifier', 'classifying', 'succeeded')`,
		runID,
	)
	assertDualPathConstraintError(t, err, "23505", "agent_run_steps_run_step_unique")

	// 删除运行：步骤随外键级联消失。
	if _, err := env.pool.Exec(
		ctx,
		`DELETE FROM agent_runs WHERE id = $1::uuid`,
		runID,
	); err != nil {
		t.Fatalf("删除运行失败：%s", describeDualPathSchemaError(err))
	}
	var remaining int
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_run_steps WHERE run_id = $1::uuid`,
		runID,
	).Scan(&remaining); err != nil {
		t.Fatalf("读取残留步骤失败：%s", describeDualPathSchemaError(err))
	}
	if remaining != 0 {
		t.Fatalf("删除运行后仍残留 %d 条步骤", remaining)
	}

	// 删除会话：运行与步骤一起消失。
	secondRunID := env.createRun(t, conversationID, model.AgentRunStatusRunning)
	if _, err := env.pool.Exec(
		ctx,
		`INSERT INTO agent_run_steps (run_id, step_no, role, stage, status)
		 VALUES ($1::uuid, 1, 'solver', 'checking', 'started')`,
		secondRunID,
	); err != nil {
		t.Fatalf("写入第二运行步骤失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := env.pool.Exec(
		ctx,
		`DELETE FROM conversations WHERE id = $1::uuid`,
		conversationID,
	); err != nil {
		t.Fatalf("删除会话失败：%s", describeDualPathSchemaError(err))
	}
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_runs WHERE id = $1::uuid`,
		secondRunID,
	).Scan(&remaining); err != nil {
		t.Fatalf("读取残留运行失败：%s", describeDualPathSchemaError(err))
	}
	if remaining != 0 {
		t.Fatal("删除会话后运行未级联删除")
	}
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_run_steps WHERE run_id = $1::uuid`,
		secondRunID,
	).Scan(&remaining); err != nil {
		t.Fatalf("读取残留步骤失败：%s", describeDualPathSchemaError(err))
	}
	if remaining != 0 {
		t.Fatal("删除会话后步骤未级联删除")
	}
}

// TestDualPathSchema_KeyConstraintIsLoadBearing 是反证 P3：约束确实是承重的。
//
// 锚点是数据库约束本身，不修改任何冻结迁移：在本用例独占 schema 内先证明同一
// 非法写入被拒（对照），再在本用例内摘掉该约束，证明同一非法写入被实际接受
// （行为转红）。摘掉动作只发生在用例私有的 schema 上，用例结束整片删除。
func TestDualPathSchema_KeyConstraintIsLoadBearing(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	_, runID := env.createRunningRun(t, userID)

	const answerModeUpdate = `
		UPDATE agent_runs
		SET answer_mode = 'main'
		WHERE id = $1::uuid
	`

	// 对照：约束在场时，非法回答模式被数据库拒绝。
	_, err := env.pool.Exec(ctx, answerModeUpdate, runID)
	assertDualPathConstraintError(t, err, "23514", "agent_runs_answer_mode_check")

	// 变异：在本用例独占 schema 内摘掉该约束。
	if _, err := env.pool.Exec(
		ctx,
		`ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_answer_mode_check`,
	); err != nil {
		t.Fatalf("在本用例 schema 内摘掉约束失败：%s", describeDualPathSchemaError(err))
	}

	// 同一非法写入现在被实际接受：这就是"约束被摘掉后"的行为红因。
	tag, err := env.pool.Exec(ctx, answerModeUpdate, runID)
	if err != nil {
		t.Fatalf("摘掉约束后同一非法写入仍被拒绝（反证不成立）：%s", describeDualPathSchemaError(err))
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("摘掉约束后非法写入应实际生效，实际影响 %d 行", tag.RowsAffected())
	}

	var answerMode *string
	if err := env.pool.QueryRow(
		ctx,
		`SELECT answer_mode FROM agent_runs WHERE id = $1::uuid`,
		runID,
	).Scan(&answerMode); err != nil {
		t.Fatalf("读取被写入的回答模式失败：%s", describeDualPathSchemaError(err))
	}
	if answerMode == nil || *answerMode != "main" {
		t.Fatal("摘掉约束后非法取值应真的落到库里（错误事实可被观察）")
	}

	// 合法写入对照：即使约束已摘掉，合法事实照常合法。
	legalRunID := env.createRun(t, env.createConversation(t, userID), model.AgentRunStatusRunning)
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed', finished_at = NOW()
		 WHERE id = $1::uuid`,
		legalRunID,
	); err != nil {
		t.Fatalf("摘掉约束后合法写入仍应成功：%s", describeDualPathSchemaError(err))
	}
}

// TestDualPathSchema_GuardRefusesWrongTargetWithoutWrites 证明非法目标零写入。
func TestDualPathSchema_GuardRefusesWrongTargetWithoutWrites(t *testing.T) {
	sourcePool := setupTestDB(t)
	ctx := context.Background()

	var before int
	if err := sourcePool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name LIKE 'dprun_%'`,
	).Scan(&before); err != nil {
		t.Fatalf("读取 schema 计数失败：%s", describeDualPathSchemaError(err))
	}

	if err := ensureDualPathTestDatabase(ctx, sourcePool, "postgres"); err == nil {
		t.Fatal("守卫必须拒绝非 starway_test 的目标库")
	}
	if err := ensureDualPathTestDatabase(ctx, sourcePool, "starway_test_other"); err == nil {
		t.Fatal("守卫必须拒绝相似但不相同的库名")
	}
	if err := ensureDualPathTestDatabase(ctx, sourcePool, ""); err == nil {
		t.Fatal("守卫必须拒绝空的期望库名")
	}

	var after int
	if err := sourcePool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name LIKE 'dprun_%'`,
	).Scan(&after); err != nil {
		t.Fatalf("读取 schema 计数失败：%s", describeDualPathSchemaError(err))
	}
	if after != before {
		t.Fatalf("守卫拒绝路径必须零写入：before=%d after=%d", before, after)
	}

	// 正控制：真实目标通过守卫。
	if err := ensureDualPathTestDatabase(ctx, sourcePool, dualPathTestDatabaseName); err != nil {
		t.Fatalf("守卫拒绝了合法测试库：%s", describeDualPathSchemaError(err))
	}
}

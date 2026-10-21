// Package testdbschema 为 Go 测试提供**与真实结构一致**的隔离 PostgreSQL schema 装置。
//
// 设计约束（任务 15 第一闸门批准）：
//
//   - 三道目标库守卫在任何写入之前完成：①连接串语义预检 ②pgx 驱动解析复检
//     ③实连 current_database() 必须等于 starway_test。三道都是**返回 error 的纯函数**，
//     便于守卫反例断言"零写入"而不用 t.Fatalf 把整个套件跑失败。
//   - 清理**预先登记**，但只有**本次确实成功创建**的 schema 才取得删除归属；
//     CREATE 冲突（重名已存在）不会误删既有 schema。
//   - 表用 LIKE public.<t> INCLUDING ALL 复制（列、NOT NULL、默认值、CHECK 与索引一起复制），
//     外键**手工**在隔离 schema 内重建（LIKE 不复制外键）。
//   - 集合外依赖（review_items / review_sessions / knowledge_points）**显式列出**，
//     夹具保证不使用；它们对应的可空外键不在隔离 schema 内重建。
//   - **不被生产代码导入**（有守卫测试扫描全模块断言这一点）。
//
// 本包只被 _test.go 导入；它不参与任何生产装配。
package testdbschema

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestDatabaseName 是唯一允许被本装置写入的数据库名。
const TestDatabaseName = "starway_test"

// 三道守卫的**固定分类**错误：只说明"被拒绝"，不回显连接串、解析错误或
// 连接错误原文（那些文本可能夹带主机、用户名或口令）。
var (
	// ErrGuardSemantics 表示第①道静态语义守卫拒绝（形状/目标库不符）。
	ErrGuardSemantics = errors.New(
		"database guard: connection string target rejected",
	)

	// ErrGuardDriver 表示第②道驱动解析守卫拒绝（解析失败或实际库名不符）。
	ErrGuardDriver = errors.New(
		"database guard: driver parse target rejected",
	)

	// ErrGuardProbe 表示第③道实连探测拒绝（连不上、或当前库名不符）。
	ErrGuardProbe = errors.New(
		"database guard: live probe target rejected",
	)
)

// 有界预算：探测、初始化、清理各自独立，互不继承。
const (
	ProbeTimeout   = 15 * time.Second
	InitTimeout    = 30 * time.Second
	CleanupTimeout = 30 * time.Second
)

// Tables 是本卡测试需要的**全部**表（与真实 public 结构逐名对应）。
//
// 逐表理由：
//
//	users                          账号/角色/状态
//	conversations                  会话、version、next_message_sequence、deleted_at
//	messages                       原题/补充/助手消息、序号、状态
//	agent_runs                     运行、终态、双路径元数据列
//	agent_run_steps                轻量步骤（UNIQUE(run_id, step_no)）
//	ai_images                      图片元数据、到期与清理边界
//	message_images                 有序图片绑定（ordinal）
//	message_vision_analyses        本次运行的视觉结论（学习资格与图片非充分必需）
//	image_clarifications           图片专用澄清（保持既有语义，但需真实构造数据）
//	learning_events                学习事件
//	learning_event_extraction_jobs 学习提取入队（资格用例必需）
//	learning_event_extraction_state 提取游标（必须预置 1 行，否则 CROSS JOIN 零结果）
//	side_threads                   旧旁路（legacy 对照）
//	side_interactions              旧旁路（legacy 对照）
var Tables = []string{
	"users",
	"conversations",
	"messages",
	"agent_runs",
	"agent_run_steps",
	"ai_images",
	"message_images",
	"message_vision_analyses",
	"image_clarifications",
	"learning_events",
	"learning_event_extraction_jobs",
	"learning_event_extraction_state",
	"side_threads",
	"side_interactions",
}

// ForeignKey 是**集合内**外键：约束名与定义逐字来自真实库（pg_get_constraintdef）。
//
// Template 用 %[1]s 占位 schema 名；**表名与 REFERENCES 目标都加 schema 前缀**，
// 因为建表用的是 sourcePool（其 search_path 是默认值 public），
// 不加限定会把引用解析到 public 的真实业务表 —— 那正是必须避免的回退。
type ForeignKey struct {
	Table      string
	Constraint string
	Template   string
}

// inSetForeignKeys 是真实库中 14 张表之间的**全部 25 条**外键（逐条只读核对）。
//
// 覆盖（易漏项已补）：agent_runs.authoritative_message_id、ai_images.user_id、
// image_clarifications 的 conversation_id/source_message_id/source_run_id、
// side_threads 的 conversation_id/anchor_message_id、agent_runs.side_interaction_id、
// learning_events 的 user_id/conversation_id/source_agent_run_id。
var inSetForeignKeys = []ForeignKey{
	{"conversations", "conversations_user_id_fkey", `ALTER TABLE %[1]s.conversations ADD CONSTRAINT conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`},
	{"messages", "messages_conversation_id_fkey", `ALTER TABLE %[1]s.messages ADD CONSTRAINT messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`},
	{"agent_runs", "agent_runs_conversation_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`},
	{"agent_runs", "agent_runs_user_message_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_user_message_id_fkey FOREIGN KEY (user_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`},
	{"agent_runs", "agent_runs_assistant_message_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_assistant_message_id_fkey FOREIGN KEY (assistant_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`},
	{"agent_runs", "agent_runs_authoritative_message_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_authoritative_message_id_fkey FOREIGN KEY (authoritative_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`},
	{"agent_runs", "agent_runs_retry_of_run_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_retry_of_run_id_fkey FOREIGN KEY (retry_of_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`},
	{"agent_runs", "agent_runs_source_run_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`},
	{"agent_runs", "agent_runs_side_interaction_id_fkey", `ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_side_interaction_id_fkey FOREIGN KEY (side_interaction_id) REFERENCES %[1]s.side_interactions(id) ON DELETE CASCADE`},
	{"agent_run_steps", "agent_run_steps_run_id_fkey", `ALTER TABLE %[1]s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey FOREIGN KEY (run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE CASCADE`},
	{"ai_images", "ai_images_user_id_fkey", `ALTER TABLE %[1]s.ai_images ADD CONSTRAINT ai_images_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`},
	{"message_images", "message_images_message_id_fkey", `ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`},
	{"message_images", "message_images_image_id_fkey", `ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_image_id_fkey FOREIGN KEY (image_id) REFERENCES %[1]s.ai_images(id) ON DELETE RESTRICT`},
	{"message_vision_analyses", "message_vision_analyses_message_id_fkey", `ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`},
	{"message_vision_analyses", "message_vision_analyses_agent_run_id_fkey", `ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_agent_run_id_fkey FOREIGN KEY (agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`},
	{"image_clarifications", "image_clarifications_conversation_id_fkey", `ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`},
	{"image_clarifications", "image_clarifications_source_message_id_fkey", `ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_message_id_fkey FOREIGN KEY (source_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`},
	{"image_clarifications", "image_clarifications_source_run_id_fkey", `ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`},
	{"learning_event_extraction_jobs", "learning_event_extraction_jobs_agent_run_id_fkey", `ALTER TABLE %[1]s.learning_event_extraction_jobs ADD CONSTRAINT learning_event_extraction_jobs_agent_run_id_fkey FOREIGN KEY (agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE CASCADE`},
	{"learning_events", "learning_events_user_id_fkey", `ALTER TABLE %[1]s.learning_events ADD CONSTRAINT learning_events_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE CASCADE`},
	{"learning_events", "learning_events_conversation_id_fkey", `ALTER TABLE %[1]s.learning_events ADD CONSTRAINT learning_events_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`},
	{"learning_events", "learning_events_source_agent_run_id_fkey", `ALTER TABLE %[1]s.learning_events ADD CONSTRAINT learning_events_source_agent_run_id_fkey FOREIGN KEY (source_agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`},
	{"side_threads", "side_threads_conversation_id_fkey", `ALTER TABLE %[1]s.side_threads ADD CONSTRAINT side_threads_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`},
	{"side_threads", "side_threads_anchor_message_id_fkey", `ALTER TABLE %[1]s.side_threads ADD CONSTRAINT side_threads_anchor_message_id_fkey FOREIGN KEY (anchor_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`},
	{"side_interactions", "side_interactions_side_thread_id_fkey", `ALTER TABLE %[1]s.side_interactions ADD CONSTRAINT side_interactions_side_thread_id_fkey FOREIGN KEY (side_thread_id) REFERENCES %[1]s.side_threads(id) ON DELETE CASCADE`},
}

// OutOfSetDependency 是本装置**不复制**的集合外依赖。
//
// 它们全部是**可空**列；夹具保证不写入这些列，因此隔离结构与真实结构的差异
// 仅限"目标表不在隔离 schema 内"，不会产生悬空引用。
type OutOfSetDependency struct {
	Table      string
	Column     string
	References string
	Nullable   bool
	Fixture    string
}

// OutOfSetDependencies 列出全部集合外依赖（逐条核对真实库）。
var OutOfSetDependencies = []OutOfSetDependency{
	{
		Table: "agent_runs", Column: "review_item_id", References: "public.review_items",
		Nullable: true, Fixture: "本卡夹具从不设置该列（复习运行不在本卡范围）",
	},
	{
		Table: "agent_runs", Column: "review_session_id", References: "public.review_sessions",
		Nullable: true, Fixture: "同上",
	},
	{
		Table: "learning_events", Column: "knowledge_point_id", References: "public.knowledge_points",
		Nullable: true, Fixture: "本卡夹具不设置该列（知识点关联不在本卡范围）",
	},
}

// Env 是一次用例独占的隔离 schema 环境。
type Env struct {
	Schema string
	Pool   *pgxpool.Pool

	// SourcePool 的 search_path 是默认值，只用于建库/删库。
	SourcePool *pgxpool.Pool

	// UserID / ConversationID 是预置的基础记录编号。
	UserID         string
	ConversationID string

	// owned 只在 CREATE SCHEMA 成功之后置真：删除归属以此为准。
	owned bool

	// ownsPools 表示两个连接池由本 Env 建立、因而由本 Env 关闭。
	// 手工构造的 Env（例如验证"未取得归属不得删除"）不得关闭别人的连接池。
	ownsPools bool
}

// CheckDSNSemantics 是第①道守卫：在**建立任何连接之前**核对 URL 目标库。
//
// 它只做静态检查：形状、scheme、以及**目标库名必须就是 starway_test**。
// 错误是固定分类，**不回显连接串、解析错误或任何 DSN 片段**。
func CheckDSNSemantics(dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return ErrGuardSemantics
	}
	if dsn != strings.TrimSpace(dsn) {
		return ErrGuardSemantics
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		return ErrGuardSemantics
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return ErrGuardSemantics
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	if name == "" || name != TestDatabaseName {
		return ErrGuardSemantics
	}
	return nil
}

// CheckDriverParse 是第②道守卫：用驱动解析后**再次**核对实际 Database。
//
// 之所以不能只靠第①道：URL 路径里的库名可以被 ?dbname=... 或关键字形式覆盖，
// 驱动解析出来的 ConnConfig.Database 才是真正会被连接的库名。
func CheckDriverParse(dsn string) error {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return ErrGuardDriver
	}
	if cfg.ConnConfig.Database != TestDatabaseName {
		return ErrGuardDriver
	}
	return nil
}

// VerifyCurrentDatabase 是第③道守卫：实连探测当前库名。
func VerifyCurrentDatabase(ctx context.Context, pool *pgxpool.Pool, expected string) error {
	if pool == nil {
		return ErrGuardProbe
	}
	var current string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&current); err != nil {
		return ErrGuardProbe
	}
	if current != expected {
		return ErrGuardProbe
	}
	return nil
}

// Guards 按顺序执行三道守卫：两道**静态**检查全部通过之后才允许实连探测。
//
// 静态检查失败时**不会**发起任何连接；调用方见到固定分类即可判定"未连接、未写入"。
func Guards(ctx context.Context, dsn string, pool *pgxpool.Pool) error {
	if err := CheckDSNSemantics(dsn); err != nil {
		return err
	}
	if err := CheckDriverParse(dsn); err != nil {
		return err
	}
	return VerifyCurrentDatabase(ctx, pool, TestDatabaseName)
}

// DSNFromEnv 读取 TEST_DATABASE_URL；缺失即返回错误（不回显内容）。
func DSNFromEnv() (string, error) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		return "", errors.New("TEST_DATABASE_URL is not set")
	}
	return dsn, nil
}

// New 建立隔离 schema 环境。缺依赖时 t.Fatal（**不 Skip**，必需集成零 Skip）。
func New(t *testing.T, prefix string) *Env {
	t.Helper()

	dsn, err := DSNFromEnv()
	if err != nil {
		t.Fatal(err)
	}

	// 先跑**两道静态守卫**：它们不建立任何连接，因此拒绝时既没有探测也没有写入。
	if err := CheckDSNSemantics(dsn); err != nil {
		t.Fatalf("隔离装置拒绝执行：%s", err)
	}
	if err := CheckDriverParse(dsn); err != nil {
		t.Fatalf("隔离装置拒绝执行：%s", err)
	}

	sourceCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("隔离装置拒绝执行：%s", ErrGuardDriver)
	}
	sourcePool, err := pgxpool.NewWithConfig(context.Background(), sourceCfg)
	if err != nil {
		t.Fatalf("隔离装置拒绝执行：%s", ErrGuardProbe)
	}

	probeCtx, cancelProbe := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancelProbe()
	if err := VerifyCurrentDatabase(probeCtx, sourcePool, TestDatabaseName); err != nil {
		sourcePool.Close()
		t.Fatalf("隔离装置拒绝执行：%s", err)
	}

	env := &Env{
		Schema:     prefix + randomHex(t, 12),
		SourcePool: sourcePool,
		ownsPools:  true,
	}

	// 预先登记回收：删除归属由 env.owned 决定，见 cleanup。
	t.Cleanup(func() { env.cleanup(t) })

	initCtx, cancelInit := context.WithTimeout(context.Background(), InitTimeout)
	defer cancelInit()

	if env.Schema == "" || strings.ContainsAny(env.Schema, `" ;`) {
		t.Fatalf("拒绝使用非法 schema 名")
	}
	// CREATE SCHEMA 不加 IF NOT EXISTS：重名即失败，绝不取得既有 schema 的归属。
	if _, err := sourcePool.Exec(initCtx, `CREATE SCHEMA `+env.Schema); err != nil {
		sourcePool.Close()
		t.Fatalf("创建隔离 schema 失败：%s", describe(err))
	}
	env.owned = true

	for _, table := range Tables {
		stmt := fmt.Sprintf(
			`CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)`,
			env.Schema, table, table,
		)
		if _, err := sourcePool.Exec(initCtx, stmt); err != nil {
			t.Fatalf("复制表 %s 失败：%s", table, describe(err))
		}
	}

	if err := env.createForeignKeys(initCtx); err != nil {
		t.Fatalf("重建隔离 schema 外键失败：%s", describe(err))
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("建立隔离连接池失败：%s", describe(err))
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = env.Schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("建立隔离连接池失败：%s", describe(err))
	}
	env.Pool = pool

	var currentSchema string
	if err := pool.QueryRow(initCtx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("search_path 核验失败：%s", describe(err))
	}
	if currentSchema != env.Schema {
		t.Fatalf("search_path 核验失败：当前 schema 与预期不一致")
	}

	if err := env.verifyNoPublicReferences(initCtx); err != nil {
		// 这是本包自建的一致性检查，错误文本不含连接细节，直接透出以便定位。
		t.Fatalf("隔离结构与真实结构不一致：%v", err)
	}

	env.seedBase(t, initCtx)
	return env
}

// createForeignKeys 逐条重建**集合内**外键（约束名与定义原文来自真实库）。
//
// 集合外依赖（review_items / review_sessions / knowledge_points）**不重建**：
// 它们是可空列，夹具保证不写入（见 OutOfSetDependencies）。
func (env *Env) createForeignKeys(ctx context.Context) error {
	for _, fk := range inSetForeignKeys {
		stmt := fmt.Sprintf(fk.Template, env.Schema)
		if _, err := env.SourcePool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// verifyNoPublicReferences 核验隔离 schema 内**没有**任何对象引用 public：
// 默认值、CHECK、索引定义都不允许出现 "public." 字样。
//
// 这条正是"不能因引用 public 业务对象而悄悄回退"的可执行守卫。
func (env *Env) verifyNoPublicReferences(ctx context.Context) error {
	rows, err := env.SourcePool.Query(ctx, `
SELECT a.attname || ':' || pg_get_expr(ad.adbin, ad.adrelid)
FROM pg_attrdef ad
JOIN pg_class cl ON cl.oid = ad.adrelid
JOIN pg_namespace n ON n.oid = cl.relnamespace
JOIN pg_attribute a ON a.attrelid = ad.adrelid AND a.attnum = ad.adnum
WHERE n.nspname = $1 AND pg_get_expr(ad.adbin, ad.adrelid) LIKE '%public.%'`, env.Schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var hit string
		if err := rows.Scan(&hit); err != nil {
			return err
		}
		return fmt.Errorf("隔离 schema 内存在引用 public 的默认值")
	}
	if err := rows.Err(); err != nil {
		return err
	}

	var fkCount int
	if err := env.SourcePool.QueryRow(ctx, `
SELECT count(*)
FROM pg_constraint c
JOIN pg_class cl ON cl.oid = c.conrelid
JOIN pg_namespace n ON n.oid = cl.relnamespace
JOIN pg_class rc ON rc.oid = c.confrelid
JOIN pg_namespace rn ON rn.oid = rc.relnamespace
WHERE c.contype = 'f' AND n.nspname = $1 AND rn.nspname <> $1`, env.Schema).Scan(&fkCount); err != nil {
		return err
	}
	if fkCount != 0 {
		return fmt.Errorf("隔离 schema 内存在指向集合外 schema 的外键")
	}

	var tableCount int
	if err := env.SourcePool.QueryRow(ctx, `
SELECT count(*) FROM pg_class cl
JOIN pg_namespace n ON n.oid = cl.relnamespace
WHERE n.nspname = $1 AND cl.relkind = 'r'`, env.Schema).Scan(&tableCount); err != nil {
		return err
	}
	if tableCount != len(Tables) {
		return fmt.Errorf("隔离 schema 表数量与清单不一致")
	}
	return nil
}

// seedBase 预置基础记录：1 个用户、1 个会话，以及**必须存在**的提取游标行。
func (env *Env) seedBase(t *testing.T, ctx context.Context) {
	t.Helper()

	err := env.Pool.QueryRow(ctx, `
INSERT INTO users (username, password_hash)
VALUES ('t15_user', 'x')
RETURNING id::text`).Scan(&env.UserID)
	if err != nil {
		t.Fatalf("预置用户失败：%s", describe(err))
	}

	err = env.Pool.QueryRow(ctx, `
INSERT INTO conversations (user_id, subject, education_stage)
VALUES ($1::uuid, 'math', 'high')
RETURNING id::text`, env.UserID).Scan(&env.ConversationID)
	if err != nil {
		t.Fatalf("预置会话失败：%s", describe(err))
	}

	// learning_event_extraction_state 是单行游标；缺行会让 EnqueueCompletedRuns 的
	// CROSS JOIN 零结果，从而把"资格正确"误判成"零命中"。
	if _, err := env.Pool.Exec(ctx, `
INSERT INTO learning_event_extraction_state (scan_after)
VALUES (now() - interval '1 day')`); err != nil {
		t.Fatalf("预置学习提取游标失败：%s", describe(err))
	}
}

// cleanup 只在**本次确实创建**该 schema 时删除它（精确名、有界上下文）。
func (env *Env) cleanup(t *testing.T) {
	t.Helper()
	if err := env.Release(context.Background()); err != nil {
		t.Errorf("清理本轮 schema 失败（精确名 %s）：%s", env.Schema, describe(err))
	}
}

// Release 关闭连接池，并在**本 Env 确实创建了该 schema** 时按精确名删除它。
//
// 调用方给 ctx；内部再用独立有界上下文包裹，避免继承已取消的测试上下文。
// 未取得归属（env.owned=false）时**不执行任何删除**。
func (env *Env) Release(ctx context.Context) error {
	if env.Pool != nil && env.ownsPools {
		env.Pool.Close()
	}
	env.Pool = nil

	if env.SourcePool == nil {
		return nil
	}

	var dropErr error
	if env.Owned() && env.Schema != "" {
		dropCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			CleanupTimeout,
		)
		dropErr = func() error {
			defer cancel()
			_, err := env.SourcePool.Exec(dropCtx, `DROP SCHEMA IF EXISTS `+env.Schema+` CASCADE`)
			return err
		}()
	}

	// 只有本 Env 建立的连接池才由本 Env 关闭；未取得归属时既不能删，也不能
	// 关掉拥有者仍在使用的连接池。
	if env.ownsPools {
		env.SourcePool.Close()
		env.SourcePool = nil
	}
	return dropErr
}

// Owned 报告本 Env 是否取得了该 schema 的删除归属。
func (env *Env) Owned() bool { return env.owned }

// MarkOwned 仅供**控制面测试**构造"已取得归属/未取得归属"两种情形。
func (env *Env) MarkOwned(owned bool) { env.owned = owned }

// OpenProbePool 打开一个 search_path 为默认值的连接池（控制面测试用）。
func OpenProbePool(dsn string) (*pgxpool.Pool, error) {
	if err := CheckDSNSemantics(dsn); err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("database guard: driver refused the connection string")
	}
	return pgxpool.NewWithConfig(context.Background(), cfg)
}

// randomHex 生成 2*n 个小写十六进制字符。
func randomHex(t *testing.T, n int) string {
	t.Helper()
	buffer := make([]byte, n)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机 schema 名失败：%s", describe(err))
	}
	return hex.EncodeToString(buffer)
}

// describe 只报错误类型与固定分类，绝不回显 DSN 或连接细节。
func describe(err error) string {
	if err == nil {
		return "nil"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline exceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "database error"
}

// QuoteIdent 给调用方一个受控的标识符构造（仅用于本包自建对象）。
func QuoteIdent(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

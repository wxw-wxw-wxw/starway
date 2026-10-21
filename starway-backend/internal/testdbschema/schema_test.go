package testdbschema

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// probePool 建立一个 search_path 为默认值的连接池，并返回 (dsn, pool)。
// 缺依赖时 Fatal（必需集成零 Skip）。
func probePool(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	dsn, err := DSNFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDSNSemantics(dsn); err != nil {
		t.Fatalf("拒绝执行：%s", err)
	}
	if err := CheckDriverParse(dsn); err != nil {
		t.Fatalf("拒绝执行：%s", err)
	}
	pool, err := OpenProbePool(dsn)
	if err != nil {
		t.Fatalf("建立探测连接池失败：%s", err)
	}
	t.Cleanup(pool.Close)
	return dsn, pool
}

func countInt(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()
	var n int
	if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("计数查询失败：%s", describe(err))
	}
	return n
}

func schemaExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	return countInt(
		t, pool,
		`SELECT count(*) FROM pg_namespace WHERE nspname = $1`,
		name,
	) == 1
}

// TestGuards_StaticChecksRejectBeforeAnyConnection 断言两道**静态**守卫在任何
// 连接之前完成，且拒绝分类是固定的。
//
// 零探测的行为证明：这些用例的 DSN 指向**不可达主机**。如果实现真的发起连接，
// 得到的必然是连接/超时类错误；实际得到的是静态哨兵，即证明**没有发起任何连接**，
// 也就没有探测、没有写入。结构上这两道守卫的签名里根本没有连接池参数。
//
// 这里用普通断言表达"预期失败"，即使守卫退化，失败也只落在本用例。
func TestGuards_StaticChecksRejectBeforeAnyConnection(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
		want error
	}{
		{
			name: "路径里的库名不是目标库",
			dsn:  "postgres://example.invalid:5432/other_db",
			want: ErrGuardSemantics,
		},
		{
			name: "缺失库名",
			dsn:  "postgres://example.invalid:5432/",
			want: ErrGuardSemantics,
		},
		{
			name: "不是 postgres URL",
			dsn:  "host=example.invalid dbname=starway_test",
			want: ErrGuardSemantics,
		},
		{
			name: "空连接串",
			dsn:  "",
			want: ErrGuardSemantics,
		},
		{
			name: "首尾空白",
			dsn:  " postgres://example.invalid/starway_test ",
			want: ErrGuardSemantics,
		},
		{
			name: "查询参数覆盖库名",
			dsn:  "postgres://example.invalid/starway_test?dbname=other_db",
			want: ErrGuardDriver,
		},
		{
			name: "关键字形式改库名",
			dsn:  "postgres://example.invalid/starway_test?database=other_db",
			want: ErrGuardDriver,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := Guards(
				context.Background(),
				testCase.dsn,
				nil, // 静态阶段绝不触碰连接池
			)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("拒绝分类 = %v，期望 %v", err, testCase.want)
			}
			// 固定分类错误不得回显连接串里的主机名或库名。
			if strings.Contains(err.Error(), "example.invalid") ||
				strings.Contains(err.Error(), "other_db") {
				t.Fatal("守卫错误文本不得回显连接串片段")
			}
		})
	}
}

// TestGuards_LegalTargetPassesStaticChecks 断言合法目标通过两道静态检查。
func TestGuards_LegalTargetPassesStaticChecks(t *testing.T) {
	dsn, err := DSNFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDSNSemantics(dsn); err != nil {
		t.Fatalf("合法目标不应被第①道守卫拒绝：%s", err)
	}
	if err := CheckDriverParse(dsn); err != nil {
		t.Fatalf("合法目标不应被第②道守卫拒绝：%s", err)
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("合法目标应可被驱动解析：%s", ErrGuardDriver)
	}
	if cfg.ConnConfig.Database != TestDatabaseName {
		t.Fatalf("测试环境的目标库名称应为 %s", TestDatabaseName)
	}
}

// TestGuards_LiveProbeRejectsWrongCurrentDatabase 断言第③道守卫在实连之后核对库名。
func TestGuards_LiveProbeRejectsWrongCurrentDatabase(t *testing.T) {
	_, pool := probePool(t)
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()

	if err := VerifyCurrentDatabase(ctx, pool, TestDatabaseName); err != nil {
		t.Fatalf("正确目标应通过第③道守卫：%s", err)
	}
	if err := VerifyCurrentDatabase(ctx, pool, "definitely_not_"+TestDatabaseName); !errors.Is(err, ErrGuardProbe) {
		t.Fatalf("库名不符必须返回固定分类，实际 %v", err)
	}
}

// TestEnv_OnlyTheOwnerMayDropTheSchema 断言删除归属：只有**本轮确实创建**该 schema
// 的 Env 才能删除它，且删除错误必须被检查、删除后必须确认不存在。
func TestEnv_OnlyTheOwnerMayDropTheSchema(t *testing.T) {
	env := New(t, "t15owner_")
	name := env.Schema

	if !env.Owned() {
		t.Fatal("成功创建之后必须取得删除归属")
	}
	if !schemaExists(t, env.SourcePool, name) {
		t.Fatal("新创建的隔离 schema 应存在")
	}

	// 未取得归属的 Env：既不得删除该 schema，也不得关闭拥有者的连接池。
	notOwned := &Env{Schema: name, SourcePool: env.SourcePool}
	if err := notOwned.Release(context.Background()); err != nil {
		t.Fatalf("未取得归属的释放不应报错：%s", describe(err))
	}
	if !schemaExists(t, env.SourcePool, name) {
		t.Fatal("未取得归属的 Env 不得删除既有 schema")
	}

	// 拥有者执行精确清理，并核对错误与删除后的不存在。
	if err := env.Release(context.Background()); err != nil {
		t.Fatalf("拥有者清理失败：%s", describe(err))
	}
	_, pool2 := probePool(t)
	if schemaExists(t, pool2, name) {
		t.Fatalf("拥有者清理后该 schema 必须不存在：%s", name)
	}
}

// TestEnv_ExposesExpectedStructure 断言隔离结构与清单一致，且关键唯一索引与游标行就位。
func TestEnv_ExposesExpectedStructure(t *testing.T) {
	env := New(t, "t15struct_")

	if got := countInt(t, env.Pool, `
SELECT count(*) FROM pg_class cl
JOIN pg_namespace n ON n.oid = cl.relnamespace
WHERE n.nspname = $1 AND cl.relkind = 'r'`, env.Schema); got != len(Tables) {
		t.Fatalf("隔离 schema 表数 %d，期望 %d", got, len(Tables))
	}
	if got := countInt(t, env.Pool, `
SELECT count(*) FROM pg_constraint c
JOIN pg_class cl ON cl.oid = c.conrelid
JOIN pg_namespace n ON n.oid = cl.relnamespace
WHERE c.contype = 'f' AND n.nspname = $1`, env.Schema); got != len(inSetForeignKeys) {
		t.Fatalf("隔离 schema 外键数 %d，期望 %d", got, len(inSetForeignKeys))
	}
	if got := countInt(t, env.Pool, `SELECT count(*) FROM learning_event_extraction_state`); got != 1 {
		t.Fatalf("提取游标必须恰好 1 行，实际 %d", got)
	}
	if env.UserID == "" || env.ConversationID == "" {
		t.Fatal("预置用户与会话编号必须非空")
	}

	if !uniqueIndexCovers(t, env, "agent_runs", "request_id") {
		t.Fatal("隔离 schema 的 agent_runs(request_id) 唯一索引必须存在")
	}
	if !uniqueIndexCovers(t, env, "message_vision_analyses", "agent_run_id") {
		t.Fatal("隔离 schema 的 message_vision_analyses(agent_run_id) 唯一索引必须存在")
	}
}

// TestEnv_UniqueIndexCheckIsSchemaScoped 是上一条的**行为对照**：
// 删掉隔离表上的唯一索引之后，同一个检查函数必须返回 false。
//
// 这条同时证明检查没有落到 public 的同名索引上——public 的索引仍然存在，
// 若检查写成了"整个数据库里存在同名索引"，这里就会假绿。
func TestEnv_UniqueIndexCheckIsSchemaScoped(t *testing.T) {
	env := New(t, "t15idx_")
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()

	if !uniqueIndexCovers(t, env, "agent_runs", "request_id") {
		t.Fatal("前置：隔离表上应存在该唯一索引")
	}

	// 只删隔离 schema 内这一张表上的唯一索引（按约束名精确定位）。
	var indexName string
	if err := env.Pool.QueryRow(ctx, `
SELECT i.relname
FROM pg_index ix
JOIN pg_class t ON t.oid = ix.indrelid
JOIN pg_class i ON i.oid = ix.indexrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(ix.indkey)
WHERE n.nspname = $1 AND t.relname = 'agent_runs'
  AND a.attname = 'request_id' AND ix.indisunique`, env.Schema).Scan(&indexName); err != nil {
		t.Fatalf("定位隔离索引失败：%s", describe(err))
	}
	// 唯一索引可能以"唯一约束背书"的形式存在：先尝试按约束删除，再退回按索引删除。
	if _, err := env.Pool.Exec(ctx, `ALTER TABLE `+QuoteIdent(env.Schema)+`.agent_runs DROP CONSTRAINT IF EXISTS `+QuoteIdent(indexName)); err != nil {
		t.Fatalf("按约束删除隔离唯一索引失败：%v", err)
	}
	if _, err := env.Pool.Exec(ctx, `DROP INDEX IF EXISTS `+QuoteIdent(env.Schema)+`.`+QuoteIdent(indexName)); err != nil {
		t.Fatalf("按索引删除隔离唯一索引失败：%v", err)
	}

	if uniqueIndexCovers(t, env, "agent_runs", "request_id") {
		t.Fatal("隔离索引已被删除，检查必须返回 false（不得被 public 的同名索引掩盖）")
	}
}

// TestPackage_NotImportedByProduction 断言除 _test.go 外没有文件导入本包。
func TestPackage_NotImportedByProduction(t *testing.T) {
	const importPath = "github.com/wxw-wxw-wxw/starway/internal/testdbschema"
	root := filepath.Join("..", "..")

	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := filepath.Base(path)
			if base == ".git" || base == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(content), importPath) {
			offenders = append(offenders, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描模块失败：%s", err)
	}
	if len(offenders) != 0 {
		t.Fatalf("本包只能被 _test.go 导入，违规文件：%v", offenders)
	}
}

// uniqueIndexCovers 判断**隔离 schema 内**某表的某列是否被唯一索引覆盖。
//
// 查询按 schema 名与表 OID 双向限定：不能只看 relname，否则会被 public 的同名
// 表/索引掩盖（TestEnv_UniqueIndexCheckIsSchemaScoped 就是这条的行为对照）。
func uniqueIndexCovers(t *testing.T, env *Env, table string, column string) bool {
	t.Helper()
	return countInt(t, env.Pool, `
SELECT count(*)
FROM pg_index ix
JOIN pg_class t ON t.oid = ix.indrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(ix.indkey)
WHERE n.nspname = $1 AND t.relname = $2 AND a.attname = $3 AND ix.indisunique`,
		env.Schema, table, column) > 0
}

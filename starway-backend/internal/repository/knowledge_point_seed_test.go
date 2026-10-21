package repository

import (
	"context" // 提供数据库操作需要的上下文。
	"os"      // 读取种子迁移文件验证可回滚性。
	"strings" // 复现目录规定的别名规范化顺序。
	"testing" // 提供 Go 单元测试和子测试能力。
	"unicode" // 判定汉字范围，贯彻规范化保留集。

	"github.com/google/uuid"          // 复算稳定标识，确认种子身份可复现。
	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。
	"golang.org/x/text/unicode/norm"  // 执行 Unicode NFKC 兼容规范化。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的知识点常量。
)

const (
	knowledgePointSeedMigrationPath = "../../migrations/20260914010000_seed_math_physics_knowledge_points.sql"

	// knowledgePointSeedNamespace 是种子计算稳定标识使用的固定命名空间。
	// 改动它会让所有知识点更换编号，因此测试把它当作契约固定下来。
	knowledgePointSeedNamespace = "6f1d2a3b-4c5e-4f60-8a71-9b2c3d4e5f60"

	knowledgePointSeedPointCount = 373
	knowledgePointSeedAliasCount = 1327

	// knowledgePointSeedSchema 是验证种子升降级时使用的独立 schema。
	knowledgePointSeedSchema = "knowledge_point_seed_updownup_check"
)

var knowledgePointSeedGroups = []struct {
	subject string
	stage   string
	count   int
}{
	{model.KnowledgePointSubjectMath, model.KnowledgePointEducationStagePrimary, 64},
	{model.KnowledgePointSubjectMath, model.KnowledgePointEducationStageMiddle, 62},
	{model.KnowledgePointSubjectMath, model.KnowledgePointEducationStageHigh, 86},
	{model.KnowledgePointSubjectPhysics, model.KnowledgePointEducationStagePrimary, 21},
	{model.KnowledgePointSubjectPhysics, model.KnowledgePointEducationStageMiddle, 60},
	{model.KnowledgePointSubjectPhysics, model.KnowledgePointEducationStageHigh, 80},
}

// TestKnowledgePointSeed_Counts 验证目录总数、分组数和别名数量。
func TestKnowledgePointSeed_Counts(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	var pointCount int

	err := pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_points
		WHERE origin = 'catalog'
			AND status = 'canonical'
		`,
	).Scan(&pointCount)
	if err != nil {
		t.Fatal(err)
	}

	if pointCount != knowledgePointSeedPointCount {
		t.Fatalf(
			"目录知识点总数应为 %d，实际为 %d",
			knowledgePointSeedPointCount,
			pointCount,
		)
	}

	// 目录来源的知识点必须全部是 canonical 状态，检查范围限定在 origin='catalog'，
	// 不受运行时临时知识点影响。
	var catalogCount int

	err = pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_points
		WHERE origin = 'catalog'
		`,
	).Scan(&catalogCount)
	if err != nil {
		t.Fatal(err)
	}

	if catalogCount != knowledgePointSeedPointCount {
		t.Fatalf(
			"目录来源知识点应全部为 canonical，origin='catalog' 实际有 %d 条",
			catalogCount,
		)
	}

	for _, group := range knowledgePointSeedGroups {
		var count int

		err := pool.QueryRow(
			ctx,
			`
			SELECT COUNT(*)
			FROM knowledge_points
			WHERE origin = 'catalog'
				AND subject = $1
				AND education_stage = $2
			`,
			group.subject,
			group.stage,
		).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}

		if count != group.count {
			t.Fatalf(
				"%s/%s 目录知识点应为 %d 个，实际为 %d 个",
				group.subject,
				group.stage,
				group.count,
				count,
			)
		}
	}

	var aliasCount int

	err = pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases AS alias
		JOIN knowledge_points AS point
			ON point.id = alias.knowledge_point_id
		WHERE point.origin = 'catalog'
		`,
	).Scan(&aliasCount)
	if err != nil {
		t.Fatal(err)
	}

	if aliasCount != knowledgePointSeedAliasCount {
		t.Fatalf(
			"目录别名总数应为 %d，实际为 %d",
			knowledgePointSeedAliasCount,
			aliasCount,
		)
	}
}

// TestKnowledgePointSeed_ReproducibleIdentity 验证稳定标识可由 canonical_key 复算。
func TestKnowledgePointSeed_ReproducibleIdentity(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	rows, err := pool.Query(
		ctx,
		`
		SELECT id::text, canonical_key
		FROM knowledge_points
		WHERE origin = 'catalog'
		ORDER BY canonical_key
		`,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer rows.Close()

	namespace := uuid.MustParse(knowledgePointSeedNamespace)

	checked := 0

	for rows.Next() {
		var (
			id  string
			key string
		)

		if err := rows.Scan(&id, &key); err != nil {
			t.Fatal(err)
		}

		stored, err := uuid.Parse(id)
		if err != nil {
			t.Fatalf("知识点 %s 的编号不是合法 UUID：%v", key, err)
		}

		if stored.Version() != 5 {
			t.Fatalf(
				"知识点 %s 的编号应为 UUIDv5，实际版本为 %d",
				key,
				stored.Version(),
			)
		}

		expected := uuid.NewSHA1(namespace, []byte(key))
		if stored != expected {
			t.Fatalf(
				"知识点 %s 的编号不可复现：存储 %s，复算 %s",
				key,
				stored,
				expected,
			)
		}

		checked++
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if checked != knowledgePointSeedPointCount {
		t.Fatalf(
			"复算编号的知识点应为 %d 个，实际为 %d 个",
			knowledgePointSeedPointCount,
			checked,
		)
	}

	// 迁移文件里不允许出现随机身份生成。
	source, err := os.ReadFile(knowledgePointSeedMigrationPath)
	if err != nil {
		t.Fatalf("读取种子迁移失败：%v", err)
	}

	if strings.Contains(string(source), "gen_random_uuid") {
		t.Fatal("种子迁移不能使用 gen_random_uuid 生成身份")
	}
}

// TestKnowledgePointSeed_CanonicalKeyShape 验证稳定键格式与作用域前缀。
func TestKnowledgePointSeed_CanonicalKeyShape(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	rows, err := pool.Query(
		ctx,
		`
		SELECT subject, education_stage, canonical_key, display_name
		FROM knowledge_points
		WHERE origin = 'catalog'
		ORDER BY canonical_key
		`,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			subject     string
			stage       string
			key         string
			displayName string
		)

		if err := rows.Scan(
			&subject,
			&stage,
			&key,
			&displayName,
		); err != nil {
			t.Fatal(err)
		}

		prefix := subject + "." + stage + "."

		if !strings.HasPrefix(key, prefix) {
			t.Fatalf(
				"稳定键 %s 的前缀应为 %s",
				key,
				prefix,
			)
		}

		if segments := strings.Split(key, "."); len(segments) != 4 {
			t.Fatalf(
				"稳定键 %s 应为 subject.stage.domain.slug 四段，实际为 %d 段",
				key,
				len(segments),
			)
		}

		for _, segment := range strings.Split(key, ".") {
			if segment == "" {
				t.Fatalf("稳定键 %s 存在空段", key)
			}
		}

		if strings.TrimSpace(displayName) == "" {
			t.Fatalf("稳定键 %s 的正式名称为空", key)
		}

		if strings.TrimSpace(displayName) != displayName {
			t.Fatalf("稳定键 %s 的正式名称带有首尾空白", key)
		}
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// TestKnowledgePointSeed_NormalizationReproduced 用目录规定的规范化顺序复算全部别名。
func TestKnowledgePointSeed_NormalizationReproduced(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	rows, err := pool.Query(
		ctx,
		`
		SELECT
			alias.subject,
			alias.education_stage,
			alias.display_alias,
			alias.normalized_alias,
			point.canonical_key
		FROM knowledge_point_aliases AS alias
		JOIN knowledge_points AS point
			ON point.id = alias.knowledge_point_id
		WHERE point.origin = 'catalog'
		ORDER BY point.canonical_key, alias.normalized_alias
		`,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer rows.Close()

	checked := 0

	for rows.Next() {
		var (
			subject    string
			stage      string
			display    string
			normalized string
			key        string
		)

		if err := rows.Scan(
			&subject,
			&stage,
			&display,
			&normalized,
			&key,
		); err != nil {
			t.Fatal(err)
		}

		if strings.TrimSpace(display) == "" {
			t.Fatalf("知识点 %s 存在空的别名原文", key)
		}

		if subject == "" || stage == "" {
			t.Fatalf("知识点 %s 的别名记录缺少作用域", key)
		}

		expected := knowledgePointSeedNormalize(display)

		if expected == "" {
			t.Fatalf(
				"知识点 %s 的别名 %q 规范化后为空",
				key,
				display,
			)
		}

		if normalized != expected {
			t.Fatalf(
				"知识点 %s 的别名 %q 规范化结果不一致：存储 %q，复算 %q",
				key,
				display,
				normalized,
				expected,
			)
		}

		if normalized != strings.TrimSpace(normalized) {
			t.Fatalf(
				"知识点 %s 的规范化别名 %q 带有首尾空白",
				key,
				normalized,
			)
		}

		checked++
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if checked != knowledgePointSeedAliasCount {
		t.Fatalf(
			"复算规范化的别名应为 %d 条，实际为 %d 条",
			knowledgePointSeedAliasCount,
			checked,
		)
	}
}

// TestKnowledgePointSeed_AliasScopeConflictFree 验证同一学科、同一学段内别名不冲突。
//
// 数据库的 (subject, education_stage, normalized_alias) 唯一约束已经禁止存储层
// 冲突；这里改为从别名原文重新规范化后再分组，因此存储值被写错时仍然会暴露。
func TestKnowledgePointSeed_AliasScopeConflictFree(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	rows, err := pool.Query(
		ctx,
		`
		SELECT
			alias.subject,
			alias.education_stage,
			alias.display_alias,
			point.id::text,
			point.canonical_key
		FROM knowledge_point_aliases AS alias
		JOIN knowledge_points AS point
			ON point.id = alias.knowledge_point_id
		WHERE point.origin = 'catalog'
		ORDER BY point.canonical_key
		`,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer rows.Close()

	type aliasScope struct {
		subject string
		stage   string
		value   string
	}

	owners := make(map[aliasScope]map[string]string)
	conflicts := make([]string, 0)

	for rows.Next() {
		var (
			subject string
			stage   string
			display string
			pointID string
			key     string
		)

		if err := rows.Scan(
			&subject,
			&stage,
			&display,
			&pointID,
			&key,
		); err != nil {
			t.Fatal(err)
		}

		scope := aliasScope{
			subject: subject,
			stage:   stage,
			value:   knowledgePointSeedNormalize(display),
		}

		if owners[scope] == nil {
			owners[scope] = make(map[string]string)
		}

		owners[scope][key] = pointID
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	for scope, byKnowledgePoint := range owners {
		if len(byKnowledgePoint) <= 1 {
			continue
		}

		keys := make([]string, 0, len(byKnowledgePoint))

		for key := range byKnowledgePoint {
			keys = append(keys, key)
		}

		conflicts = append(
			conflicts,
			strings.Join(
				[]string{
					scope.subject,
					scope.stage,
					scope.value,
					strings.Join(keys, " ↔ "),
				},
				" ",
			),
		)
	}

	if len(conflicts) != 0 {
		t.Fatalf(
			"同一学科、同一学段存在跨知识点别名冲突 %d 处：%s",
			len(conflicts),
			strings.Join(conflicts, "；"),
		)
	}
}

// TestKnowledgePointSeed_EveryPointKeepsDisplayNameAlias 验证正式名称自动落为别名。
func TestKnowledgePointSeed_EveryPointKeepsDisplayNameAlias(t *testing.T) {
	pool := setupTestDB(t)

	var missing int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM knowledge_points AS point
		WHERE point.origin = 'catalog'
			AND NOT EXISTS (
				SELECT 1
				FROM knowledge_point_aliases AS alias
				WHERE alias.knowledge_point_id = point.id
					AND alias.display_alias = point.display_name
			)
		`,
	).Scan(&missing)
	if err != nil {
		t.Fatal(err)
	}

	if missing != 0 {
		t.Fatalf(
			"有 %d 个知识点没有把正式名称落为别名",
			missing,
		)
	}
}

// TestKnowledgePointSeed_SpotChecks 抽查每个学科与学段的正式名称和常用别名。
func TestKnowledgePointSeed_SpotChecks(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	spots := []struct {
		key         string
		displayName string
		aliases     []string
	}{
		// 小学数学。
		{
			key:         "math.primary.number.natural_number_reading",
			displayName: "自然数的认识与读写",
			aliases:     []string{"整数读写", "数的读法"},
		},
		{
			key:         "math.primary.number.place_value",
			displayName: "数位与位值",
			aliases:     []string{"数位顺序表", "计数单位"},
		},
		{
			key:         "math.primary.fraction.addition_subtraction",
			displayName: "分数加减法",
			aliases:     []string{"同分母加减", "异分母加减"},
		},
		{
			key:         "math.primary.geometry.line_ray_segment",
			displayName: "直线、射线与线段",
			aliases:     []string{"线段长度", "两点确定直线"},
		},
		{
			key:         "math.primary.statistics.average",
			displayName: "平均数",
			aliases:     []string{"算术平均数", "移多补少"},
		},
		// 初中数学。
		{
			key:         "math.middle.number.absolute_value",
			displayName: "相反数与绝对值",
			aliases:     []string{"绝对值", "相反数"},
		},
		{
			key:         "math.middle.algebra.factorization",
			displayName: "因式分解",
			aliases:     []string{"提公因式法", "分组分解"},
		},
		{
			key:         "math.middle.equation.vieta_formula",
			displayName: "一元二次方程根与系数关系",
			aliases:     []string{"韦达定理", "根的和与积"},
		},
		{
			key:         "math.middle.geometry.triangle_congruence",
			displayName: "全等三角形",
			aliases:     []string{"SSS", "SAS", "HL"},
		},
		{
			key:         "math.middle.geometry.pythagorean_theorem",
			displayName: "勾股定理",
			aliases:     []string{"勾股定理逆定理", "弦图"},
		},
		// 高中数学。
		{
			key:         "math.high.set.set_operation",
			displayName: "集合的基本运算",
			aliases:     []string{"交集", "并集", "补集"},
		},
		{
			// 正式名称里的空格必须在规范化时删除，因此这里把正式名称也列为抽查别名。
			key:         "math.high.sequence.arithmetic_sum",
			displayName: "等差数列前 n 项和",
			aliases:     []string{"等差数列前 n 项和", "等差数列求和"},
		},
		{
			key:         "math.high.vector.dot_product",
			displayName: "平面向量数量积",
			aliases:     []string{"点积", "向量夹角"},
		},
		{
			key:         "math.high.conic.ellipse",
			displayName: "椭圆",
			aliases:     []string{"椭圆定义", "椭圆离心率"},
		},
		{
			key:         "math.high.derivative.monotonicity_extrema",
			displayName: "利用导数研究单调性与极值",
			aliases:     []string{"导数符号", "极值点"},
		},
		// 小学物理基础。
		{
			key:         "physics.primary.force.gravity",
			displayName: "重力现象",
			aliases:     []string{"地球引力", "物体下落"},
		},
		{
			key:         "physics.primary.machine.lever",
			displayName: "杠杆与平衡",
			aliases:     []string{"支点", "动力", "阻力"},
		},
		{
			key:         "physics.primary.light.light_propagation",
			displayName: "光的传播与影子",
			aliases:     []string{"小孔成像", "影子"},
		},
		{
			key:         "physics.primary.electric.simple_circuit",
			displayName: "简单电路",
			aliases:     []string{"电池", "导线", "通路断路"},
		},
		{
			key:         "physics.primary.magnetic.magnet",
			displayName: "磁铁与磁极",
			aliases:     []string{"南北极", "同名相斥", "异名相吸"},
		},
		// 初中物理。
		{
			key:         "physics.middle.motion.speed",
			displayName: "速度",
			aliases:     []string{"路程时间公式", "平均速度"},
		},
		{
			key:         "physics.middle.light.plane_mirror",
			displayName: "平面镜成像",
			aliases:     []string{"虚像", "像物等大"},
		},
		{
			key:         "physics.middle.electric.ohms_law",
			displayName: "欧姆定律",
			aliases:     []string{"电流电压电阻关系", "伏安法测电阻"},
		},
		{
			key:         "physics.middle.buoyancy.archimedes_principle",
			displayName: "阿基米德原理",
			aliases:     []string{"浮力公式", "排开液体重力"},
		},
		{
			key:         "physics.middle.magnetic.induction_generator",
			displayName: "电磁感应与发电机",
			aliases:     []string{"感应电流", "发电机原理"},
		},
		// 高中物理。
		{
			key:         "physics.high.mechanics.newtons_second_law",
			displayName: "牛顿第二定律",
			aliases:     []string{"F=ma", "合力与加速度"},
		},
		{
			key:         "physics.high.motion.motion_graph",
			displayName: "运动图象",
			aliases:     []string{"x-t图", "v-t图"},
		},
		{
			key:         "physics.high.momentum.conservation",
			displayName: "动量守恒定律",
			aliases:     []string{"反冲", "爆炸"},
		},
		{
			key:         "physics.high.thermal.ideal_gas",
			displayName: "理想气体状态方程",
			aliases:     []string{"pV=nRT", "气体状态变化"},
		},
		{
			key:         "physics.high.modern.photoelectric_effect",
			displayName: "光电效应",
			aliases:     []string{"光子", "逸出功", "遏止电压"},
		},
	}

	for _, spot := range spots {
		t.Run(spot.key, func(t *testing.T) {
			var pointID string
			var displayName string

			err := pool.QueryRow(
				ctx,
				`
				SELECT id::text, display_name
				FROM knowledge_points
				WHERE canonical_key = $1
					AND origin = 'catalog'
				`,
				spot.key,
			).Scan(&pointID, &displayName)
			if err != nil {
				t.Fatalf("目录中缺少知识点 %s：%v", spot.key, err)
			}

			if displayName != spot.displayName {
				t.Fatalf(
					"知识点 %s 的正式名称应为 %q，实际为 %q",
					spot.key,
					spot.displayName,
					displayName,
				)
			}

			// 正式名称必须自身也作为别名可匹配。
			assertKnowledgePointAliasExists(
				t,
				pool,
				pointID,
				displayName,
			)

			if len(spot.aliases) < 2 {
				t.Fatalf(
					"知识点 %s 的抽查别名少于两个，覆盖不足",
					spot.key,
				)
			}

			for _, alias := range spot.aliases {
				assertKnowledgePointAliasExists(
					t,
					pool,
					pointID,
					alias,
				)
			}

			// 抽查别名必须能通过目录的规范化顺序命中。
			for _, alias := range spot.aliases {
				normalized := knowledgePointSeedNormalize(alias)

				var matched int

				err := pool.QueryRow(
					ctx,
					`
					SELECT COUNT(*)
					FROM knowledge_point_aliases
					WHERE knowledge_point_id = $1
						AND normalized_alias = $2
					`,
					pointID,
					normalized,
				).Scan(&matched)
				if err != nil {
					t.Fatal(err)
				}

				if matched != 1 {
					t.Fatalf(
						"别名 %q 规范化后 %q 未能唯一命中知识点 %s",
						alias,
						normalized,
						spot.key,
					)
				}
			}
		})
	}
}

// TestKnowledgePointSeed_MigrationUpDownUp 验证种子可回滚、可重复且不改动临时知识点。
func TestKnowledgePointSeed_MigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	schemaUp, schemaDown := readKnowledgePointMigrationStatements(t)
	seedUp, seedDown := readKnowledgePointSeedStatements(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	identifier := pgx.Identifier{knowledgePointSeedSchema}.Sanitize()

	if _, err := tx.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(
		ctx,
		"SET LOCAL search_path TO "+identifier+", public",
	); err != nil {
		t.Fatal(err)
	}

	apply := func(step string, statements string) {
		t.Helper()

		if _, err := tx.Exec(
			ctx,
			statements,
			pgx.QueryExecModeSimpleProtocol,
		); err != nil {
			t.Fatalf("%s 执行失败：%v", step, err)
		}
	}

	apply("知识点目录 Up", schemaUp)
	apply("目录种子 Up", seedUp)

	assertSeedScopeCounts(
		t,
		ctx,
		tx,
		knowledgePointSeedPointCount,
		knowledgePointSeedAliasCount,
	)

	fingerprintBefore := readSeedIdentityFingerprint(t, ctx, tx)

	// 模拟运行时创建的临时知识点，它不属于目录种子。
	if _, err := tx.Exec(
		ctx,
		`
		INSERT INTO knowledge_points (
			subject,
			education_stage,
			canonical_key,
			display_name,
			origin,
			status
		)
		VALUES (
			'math',
			'high',
			'runtime_provisional_check',
			'运行期临时知识点',
			'provisional',
			'provisional'
		)
		`,
	); err != nil {
		t.Fatalf("写入临时知识点失败：%v", err)
	}

	if _, err := tx.Exec(
		ctx,
		`
		INSERT INTO knowledge_point_aliases (
			knowledge_point_id,
			subject,
			education_stage,
			normalized_alias,
			display_alias
		)
		SELECT
			id,
			subject,
			education_stage,
			'运行期临时别名',
			'运行期临时别名'
		FROM knowledge_points
		WHERE canonical_key = 'runtime_provisional_check'
		`,
	); err != nil {
		t.Fatalf("写入临时别名失败：%v", err)
	}

	apply("目录种子 Down", seedDown)

	assertSeedScopeCounts(t, ctx, tx, 0, 0)

	var provisionalPoints int

	if err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_points
		WHERE origin = 'provisional'
		`,
	).Scan(&provisionalPoints); err != nil {
		t.Fatal(err)
	}

	if provisionalPoints != 1 {
		t.Fatalf(
			"种子 Down 之后临时知识点应保留 1 条，实际为 %d 条",
			provisionalPoints,
		)
	}

	var provisionalAliases int

	if err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases AS alias
		JOIN knowledge_points AS point
			ON point.id = alias.knowledge_point_id
		WHERE point.origin = 'provisional'
		`,
	).Scan(&provisionalAliases); err != nil {
		t.Fatal(err)
	}

	if provisionalAliases != 1 {
		t.Fatalf(
			"种子 Down 之后临时别名应保留 1 条，实际为 %d 条",
			provisionalAliases,
		)
	}

	apply("目录种子再次 Up", seedUp)

	assertSeedScopeCounts(
		t,
		ctx,
		tx,
		knowledgePointSeedPointCount,
		knowledgePointSeedAliasCount,
	)

	fingerprintAfter := readSeedIdentityFingerprint(t, ctx, tx)

	if fingerprintAfter != fingerprintBefore {
		t.Fatal("目录种子重复执行后知识点身份发生变化")
	}

	if err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_points
		WHERE origin = 'provisional'
		`,
	).Scan(&provisionalPoints); err != nil {
		t.Fatal(err)
	}

	if provisionalPoints != 1 {
		t.Fatal("目录种子再次 Up 之后临时知识点被改动")
	}

	// 独立 schema 整体回滚，真实表不受影响。
	apply("知识点目录 Down", schemaDown)
}

// assertSeedScopeCounts 断言当前 schema 中目录知识点和别名的数量。
func assertSeedScopeCounts(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	points int,
	aliases int,
) {
	t.Helper()

	var actualPoints int

	if err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_points
		WHERE origin = 'catalog'
		`,
	).Scan(&actualPoints); err != nil {
		t.Fatal(err)
	}

	if actualPoints != points {
		t.Fatalf(
			"目录知识点应为 %d 个，实际为 %d 个",
			points,
			actualPoints,
		)
	}

	var actualAliases int

	if err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases AS alias
		JOIN knowledge_points AS point
			ON point.id = alias.knowledge_point_id
		WHERE point.origin = 'catalog'
		`,
	).Scan(&actualAliases); err != nil {
		t.Fatal(err)
	}

	if actualAliases != aliases {
		t.Fatalf(
			"目录别名应为 %d 条，实际为 %d 条",
			aliases,
			actualAliases,
		)
	}
}

// readSeedIdentityFingerprint 汇总全部目录身份，用于比较两次 Up 是否一致。
func readSeedIdentityFingerprint(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
) string {
	t.Helper()

	var fingerprint string

	if err := tx.QueryRow(
		ctx,
		`
		SELECT STRING_AGG(
			canonical_key || '=' || id::text,
			'|'
			ORDER BY canonical_key
		)
		FROM knowledge_points
		WHERE origin = 'catalog'
		`,
	).Scan(&fingerprint); err != nil {
		t.Fatal(err)
	}

	return fingerprint
}

// assertKnowledgePointAliasExists 断言知识点下存在给定原文的别名。
func assertKnowledgePointAliasExists(
	t *testing.T,
	pool *pgxpool.Pool,
	pointID string,
	displayAlias string,
) {
	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases
		WHERE knowledge_point_id = $1
			AND display_alias = $2
		`,
		pointID,
		displayAlias,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if count != 1 {
		t.Fatalf(
			"知识点 %s 缺少别名 %q，命中 %d 条",
			pointID,
			displayAlias,
			count,
		)
	}
}

// knowledgePointSeedNormalize 复现冻结目录 §2 规定的别名规范化顺序：
// NFKC 规范化、删除首尾空白、拉丁字母转小写、删除空格与常见标点，
// 保留中文、数字、拉丁字母和必要数学符号。
func knowledgePointSeedNormalize(value string) string {
	folded := norm.NFKC.String(value)

	var builder strings.Builder

	for _, symbol := range folded {
		switch {
		case symbol >= '0' && symbol <= '9':
			builder.WriteRune(symbol)
		case symbol >= 'a' && symbol <= 'z':
			builder.WriteRune(symbol)
		case symbol >= 'A' && symbol <= 'Z':
			builder.WriteRune(symbol + ('a' - 'A'))
		case unicode.Is(unicode.Han, symbol):
			builder.WriteRune(symbol)
		case symbol == '-' || symbol == '=':
			builder.WriteRune(symbol)
		}
	}

	return builder.String()
}

// readKnowledgePointSeedStatements 从种子迁移文件中读出 Up 和 Down 语句。
func readKnowledgePointSeedStatements(
	t *testing.T,
) (string, string) {
	t.Helper()

	migration, err := os.ReadFile(knowledgePointSeedMigrationPath)
	if err != nil {
		t.Fatalf("读取目录种子迁移失败：%v", err)
	}

	const (
		upMarker   = "-- +goose Up"
		downMarker = "-- +goose Down"
	)

	source := string(migration)
	upIndex := strings.Index(source, upMarker)
	downIndex := strings.Index(source, downMarker)

	if upIndex < 0 || downIndex <= upIndex {
		t.Fatal("目录种子迁移缺少 goose Up/Down 标记")
	}

	up := strings.TrimSpace(source[upIndex+len(upMarker) : downIndex])
	down := strings.TrimSpace(source[downIndex+len(downMarker):])

	if up == "" || down == "" {
		t.Fatal("目录种子迁移的 Up 或 Down 语句为空")
	}

	return up, down
}

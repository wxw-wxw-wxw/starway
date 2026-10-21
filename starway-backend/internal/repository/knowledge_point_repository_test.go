package repository

import (
	"context" // 提供数据库操作需要的上下文。
	"errors"  // 判断仓储返回的哨兵错误。
	"strings" // 构造超长名称和带空白的并发变体。
	"sync"    // 并发解析同一未知词。
	"testing" // 提供 Go 单元测试和子测试能力。
	"time"    // 等待解析真的被唯一索引挡住。

	"github.com/jackc/pgx/v5"         // 识别 PostgreSQL 的无记录结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的知识点常量。
)

// knowledgePointRepositoryConcurrency 是并发解析同一未知词时使用的协程数。
const knowledgePointRepositoryConcurrency = 8

// knowledgePointRepositoryName 生成一个确定不在冻结目录里的名称。
// 后缀带进程序列，保证同一进程内不同测试之间互不干扰。
func knowledgePointRepositoryName(
	label string,
) string {
	return "仓储测试知识点" + knowledgePointTestKey(label)
}

// registerKnowledgePointRepositoryCleanup 在测试结束时删除本次创建的临时知识点。
//
// 只删除 origin = 'provisional' 且稳定键等于归一化名称的记录；目录数据
// （origin = 'catalog'）永远不在删除范围内，因此清理不会破坏种子迁移的结果。
func registerKnowledgePointRepositoryCleanup(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
	name string,
) {
	t.Helper()

	t.Cleanup(
		func() {
			_, err := pool.Exec(
				context.Background(),
				`DELETE FROM knowledge_points
				 WHERE subject = $1
				   AND education_stage = $2
				   AND canonical_key = $3
				   AND origin = $4`,
				subject,
				educationStage,
				NormalizeKnowledgePointAlias(name),
				model.KnowledgePointOriginProvisional,
			)
			if err != nil {
				t.Fatalf("清理临时知识点失败：%v", err)
			}
		},
	)
}

// countKnowledgePointRows 统计指定作用域内某个稳定键的知识点数量。
func countKnowledgePointRows(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
	canonicalKey string,
) int {
	t.Helper()

	var count int
	err := pool.QueryRow(
		context.Background(),
		`SELECT count(*)
		 FROM knowledge_points
		 WHERE subject = $1
		   AND education_stage = $2
		   AND canonical_key = $3`,
		subject,
		educationStage,
		canonicalKey,
	).Scan(&count)
	if err != nil {
		t.Fatalf("统计知识点数量失败：%v", err)
	}

	return count
}

// readKnowledgePointAlias 读取指定作用域内某个归一化别名指向的知识点和原始写法。
func readKnowledgePointAlias(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
	normalized string,
) (string, string, bool) {
	t.Helper()

	var pointID string
	var displayAlias string
	err := pool.QueryRow(
		context.Background(),
		`SELECT knowledge_point_id::text, display_alias
		 FROM knowledge_point_aliases
		 WHERE subject = $1
		   AND education_stage = $2
		   AND normalized_alias = $3`,
		subject,
		educationStage,
		normalized,
	).Scan(
		&pointID,
		&displayAlias,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		t.Fatalf("读取知识点别名失败：%v", err)
	}

	return pointID, displayAlias, true
}

// expectedKnowledgePointCatalogCount 返回种子目录在指定作用域内的知识点数量，
// 直接引用种子测试的分组数据，避免在两处各写一份数量。
func expectedKnowledgePointCatalogCount(
	subject string,
	educationStage string,
) int {
	for _, group := range knowledgePointSeedGroups {
		if group.subject == subject && group.stage == educationStage {
			return group.count
		}
	}

	return -1
}

// waitForBlockedKnowledgePointInsert 等待出现一个正在等待指定事务提交的
// 数据库后端，也就是被知识点唯一索引挡住的那条插入语句。等到返回 true。
//
// 唯一索引冲突的等待者会申请先到事务的 transactionid 锁，因此这里查的是
// pg_locks.transactionid 而不是 objid。轮询而不是固定睡眠：等不到就说明
// 本次没有真正制造出唯一冲突，调用方必须判定失败，而不是让回读分支被跳过。
func waitForBlockedKnowledgePointInsert(
	t *testing.T,
	pool *pgxpool.Pool,
	transactionID int64,
) bool {
	t.Helper()

	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)

	for time.Now().Before(deadline) {
		var blocked bool

		err := pool.QueryRow(
			ctx,
			`SELECT EXISTS (
			     SELECT 1
			     FROM pg_locks
			     WHERE locktype = 'transactionid'
			       AND NOT granted
			       AND transactionid::text::bigint = $1
			 )`,
			transactionID,
		).Scan(&blocked)
		if err != nil {
			t.Fatalf("查询等待中的锁失败：%v", err)
		}

		if blocked {
			return true
		}

		time.Sleep(
			10 * time.Millisecond,
		)
	}

	return false
}

// TestKnowledgePointRepository_Normalization 验证目录第 2 节冻结的归一化规则。
func TestKnowledgePointRepository_Normalization(t *testing.T) {
	cases := []struct {
		label    string
		input    string
		expected string
	}{
		{
			label:    "正式名称原样保留",
			input:    "自然数的认识与读写",
			expected: "自然数的认识与读写",
		},
		{
			label:    "中文别名删除顿号",
			input:    "直线、射线与线段",
			expected: "直线射线与线段",
		},
		{
			label:    "英文别名折叠大小写",
			input:    "AAS",
			expected: "aas",
		},
		{
			label:    "混合大小写折叠",
			input:    "pV=nRT",
			expected: "pv=nrt",
		},
		{
			label:    "保留必要数学符号",
			input:    "F=ma",
			expected: "f=ma",
		},
		{
			label:    "删除半角空格",
			input:    "等差数列前 n 项和",
			expected: "等差数列前n项和",
		},
		{
			label:    "折叠连续空白",
			input:    "等差数列前   n   项和",
			expected: "等差数列前n项和",
		},
		{
			label:    "删除全角空格",
			input:    "等差数列前　n　项和",
			expected: "等差数列前n项和",
		},
		{
			label:    "全角字母与全角符号折叠",
			input:    "Ｆ＝ｍａ",
			expected: "f=ma",
		},
		{
			label:    "去掉首尾空白",
			input:    "  最小公倍数  ",
			expected: "最小公倍数",
		},
		{
			label:    "只有标点时归一化为空",
			input:    "、、、",
			expected: "",
		},
	}

	for _, testCase := range cases {
		t.Run(
			testCase.label,
			func(t *testing.T) {
				actual := NormalizeKnowledgePointAlias(
					testCase.input,
				)
				if actual != testCase.expected {
					t.Fatalf(
						"归一化 %q：预期 %q，实际 %q",
						testCase.input,
						testCase.expected,
						actual,
					)
				}
			},
		)
	}
}

// TestKnowledgePointRepository_NormalizationMatchesSeed 逐条复算目录别名：
// 运行时归一化必须能复现种子迁移写入的匹配键，否则目录中已经落库的名称
// 在运行时永远匹配不到，知识点会被错误地另建为临时知识点。
func TestKnowledgePointRepository_NormalizationMatchesSeed(t *testing.T) {
	pool := setupTestDB(t)

	rows, err := pool.Query(
		context.Background(),
		`SELECT alias.normalized_alias, alias.display_alias
		 FROM knowledge_point_aliases AS alias
		 JOIN knowledge_points AS point
		   ON point.id = alias.knowledge_point_id
		 WHERE point.origin = $1
		 ORDER BY alias.subject, alias.education_stage, alias.normalized_alias`,
		model.KnowledgePointOriginCatalog,
	)
	if err != nil {
		t.Fatalf("读取目录别名失败：%v", err)
	}
	defer rows.Close()

	total := 0
	mismatches := 0

	for rows.Next() {
		var normalized string
		var display string

		if err = rows.Scan(
			&normalized,
			&display,
		); err != nil {
			t.Fatalf("读取目录别名失败：%v", err)
		}

		total++

		if actual := NormalizeKnowledgePointAlias(display); actual != normalized {
			mismatches++

			if mismatches <= 5 {
				t.Errorf(
					"别名 %q 归一化为 %q，种子写入的是 %q",
					display,
					actual,
					normalized,
				)
			}
		}
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("读取目录别名失败：%v", err)
	}

	if total != knowledgePointSeedAliasCount {
		t.Fatalf(
			"目录别名数量：预期 %d，实际 %d",
			knowledgePointSeedAliasCount,
			total,
		)
	}

	if mismatches > 0 {
		t.Fatalf(
			"共有 %d 条目录别名无法被运行时归一化复现",
			mismatches,
		)
	}
}

// TestKnowledgePointRepository_LookupCatalogNames 验证正式名称、中文别名、
// 英文别名、全角字符、大小写和重复空白都命中同一条目录项。
func TestKnowledgePointRepository_LookupCatalogNames(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	cases := []struct {
		label   string
		subject string
		stage   string
		name    string
		key     string
		display string
	}{
		{
			label:   "正式名称",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStagePrimary,
			name:    "自然数的认识与读写",
			key:     "math.primary.number.natural_number_reading",
			display: "自然数的认识与读写",
		},
		{
			label:   "中文别名",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStagePrimary,
			name:    "公倍数",
			key:     "math.primary.number.least_common_multiple",
			display: "最小公倍数",
		},
		{
			label:   "英文别名",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageMiddle,
			name:    "AAS",
			key:     "math.middle.geometry.triangle_congruence",
			display: "全等三角形",
		},
		{
			label:   "英文别名大小写折叠",
			subject: model.KnowledgePointSubjectPhysics,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "f=ma",
			key:     "physics.high.mechanics.newtons_second_law",
			display: "牛顿第二定律",
		},
		{
			label:   "全角字母与全角符号",
			subject: model.KnowledgePointSubjectPhysics,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "Ｆ＝ｍａ",
			key:     "physics.high.mechanics.newtons_second_law",
			display: "牛顿第二定律",
		},
		{
			label:   "全角字母别名",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageMiddle,
			name:    "ＡＡＳ",
			key:     "math.middle.geometry.triangle_congruence",
			display: "全等三角形",
		},
		{
			label:   "重复空白",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "等差数列前   n   项和",
			key:     "math.high.sequence.arithmetic_sum",
			display: "等差数列前 n 项和",
		},
		{
			label:   "全角空格",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "等差数列前　n　项和",
			key:     "math.high.sequence.arithmetic_sum",
			display: "等差数列前 n 项和",
		},
		{
			label:   "去掉空格的别名写法",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "等差数列前n项和",
			key:     "math.high.sequence.arithmetic_sum",
			display: "等差数列前 n 项和",
		},
		{
			label:   "顿号写法命中正式名称",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStagePrimary,
			name:    "直线、射线与线段",
			key:     "math.primary.geometry.line_ray_segment",
			display: "直线、射线与线段",
		},
		{
			label:   "去掉顿号命中别名",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStagePrimary,
			name:    "直线射线与线段",
			key:     "math.primary.geometry.line_ray_segment",
			display: "直线、射线与线段",
		},
		{
			label:   "含数学符号的英文别名",
			subject: model.KnowledgePointSubjectPhysics,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "pV=nRT",
			key:     "physics.high.thermal.ideal_gas",
			display: "理想气体状态方程",
		},
	}

	for _, testCase := range cases {
		t.Run(
			testCase.label,
			func(t *testing.T) {
				point, err := repository.Lookup(
					context.Background(),
					testCase.subject,
					testCase.stage,
					testCase.name,
				)
				if err != nil {
					t.Fatalf(
						"解析 %q 失败：%v",
						testCase.name,
						err,
					)
				}

				if point.CanonicalKey != testCase.key {
					t.Fatalf(
						"解析 %q 得到稳定键 %q，预期 %q",
						testCase.name,
						point.CanonicalKey,
						testCase.key,
					)
				}

				if point.DisplayName != testCase.display {
					t.Fatalf(
						"解析 %q 得到正式名称 %q，预期 %q",
						testCase.name,
						point.DisplayName,
						testCase.display,
					)
				}

				if point.Subject != testCase.subject ||
					point.EducationStage != testCase.stage {
					t.Fatalf(
						"解析 %q 得到作用域 %s/%s，预期 %s/%s",
						testCase.name,
						point.Subject,
						point.EducationStage,
						testCase.subject,
						testCase.stage,
					)
				}

				if point.Origin != model.KnowledgePointOriginCatalog ||
					point.Status != model.KnowledgePointStatusCanonical {
					t.Fatalf(
						"解析 %q 命中目录项，来源应为 catalog/canonical，实际为 %s/%s",
						testCase.name,
						point.Origin,
						point.Status,
					)
				}
			},
		)
	}
}

// TestKnowledgePointRepository_LookupMissesAndInvalidInput 验证落空与非法输入，
// 并确认只读查找不会顺手创建临时知识点。
func TestKnowledgePointRepository_LookupMissesAndInvalidInput(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	unknown := knowledgePointRepositoryName(
		"lookup",
	)

	_, err := repository.Lookup(
		ctx,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		unknown,
	)
	if !errors.Is(err, ErrKnowledgePointNotFound) {
		t.Fatalf(
			"目录外名称应返回 ErrKnowledgePointNotFound，实际为 %v",
			err,
		)
	}

	created := countKnowledgePointRows(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		NormalizeKnowledgePointAlias(unknown),
	)
	if created != 0 {
		t.Fatalf(
			"Lookup 不应该创建知识点，实际创建了 %d 条",
			created,
		)
	}

	scopes := []struct {
		label   string
		subject string
		stage   string
	}{
		{
			label:   "未知学科",
			subject: "chemistry",
			stage:   model.KnowledgePointEducationStageHigh,
		},
		{
			label:   "未知学段",
			subject: model.KnowledgePointSubjectMath,
			stage:   "university",
		},
		{
			label:   "学科大小写不匹配",
			subject: "Math",
			stage:   model.KnowledgePointEducationStageHigh,
		},
		{
			label:   "全部为空",
			subject: "",
			stage:   "",
		},
	}

	for _, scope := range scopes {
		t.Run(
			"作用域非法_"+scope.label,
			func(t *testing.T) {
				_, err := repository.Lookup(
					ctx,
					scope.subject,
					scope.stage,
					"自然数的认识与读写",
				)
				if !errors.Is(err, ErrKnowledgePointScopeInvalid) {
					t.Fatalf(
						"作用域 %q/%q 应返回 ErrKnowledgePointScopeInvalid，实际为 %v",
						scope.subject,
						scope.stage,
						err,
					)
				}
			},
		)
	}

	names := []struct {
		label string
		name  string
	}{
		{
			label: "空名称",
			name:  "   ",
		},
		{
			label: "只有标点",
			name:  "、、、",
		},
		{
			label: "超出长度上限",
			name:  strings.Repeat("测", knowledgePointNameMaxLength+1),
		},
	}

	for _, testCase := range names {
		t.Run(
			"名称非法_"+testCase.label,
			func(t *testing.T) {
				_, err := repository.Lookup(
					ctx,
					model.KnowledgePointSubjectMath,
					model.KnowledgePointEducationStageHigh,
					testCase.name,
				)
				if !errors.Is(err, ErrKnowledgePointNameInvalid) {
					t.Fatalf(
						"名称 %q 应返回 ErrKnowledgePointNameInvalid，实际为 %v",
						testCase.name,
						err,
					)
				}

				_, err = repository.Resolve(
					ctx,
					model.KnowledgePointSubjectMath,
					model.KnowledgePointEducationStageHigh,
					testCase.name,
				)
				if !errors.Is(err, ErrKnowledgePointNameInvalid) {
					t.Fatalf(
						"Resolve 名称 %q 应返回 ErrKnowledgePointNameInvalid，实际为 %v",
						testCase.name,
						err,
					)
				}
			},
		)
	}
}

// TestKnowledgePointRepository_ResolveCreatesProvisional 验证目录外名称会创建
// 幂等的临时知识点，并且名称本身写成别名，使后续解析直接命中别名索引。
func TestKnowledgePointRepository_ResolveCreatesProvisional(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	name := knowledgePointRepositoryName(
		"create",
	)

	registerKnowledgePointRepositoryCleanup(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageMiddle,
		name,
	)

	point, err := repository.Resolve(
		ctx,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageMiddle,
		"  "+name+"  ",
	)
	if err != nil {
		t.Fatalf("创建临时知识点失败：%v", err)
	}

	if point.Origin != model.KnowledgePointOriginProvisional ||
		point.Status != model.KnowledgePointStatusProvisional {
		t.Fatalf(
			"临时知识点来源应为 provisional/provisional，实际为 %s/%s",
			point.Origin,
			point.Status,
		)
	}

	if point.Subject != model.KnowledgePointSubjectMath ||
		point.EducationStage != model.KnowledgePointEducationStageMiddle {
		t.Fatalf(
			"临时知识点作用域应为 math/middle，实际为 %s/%s",
			point.Subject,
			point.EducationStage,
		)
	}

	normalized := NormalizeKnowledgePointAlias(
		name,
	)

	if point.CanonicalKey != normalized {
		t.Fatalf(
			"临时知识点稳定键应为归一化名称 %q，实际为 %q",
			normalized,
			point.CanonicalKey,
		)
	}

	if point.DisplayName != name {
		t.Fatalf(
			"临时知识点正式名称应去掉首尾空白后为 %q，实际为 %q",
			name,
			point.DisplayName,
		)
	}

	if point.Version != 1 {
		t.Fatalf(
			"临时知识点初始版本应为 1，实际为 %d",
			point.Version,
		)
	}

	if point.CreatedAt.IsZero() || point.UpdatedAt.IsZero() {
		t.Fatal("临时知识点缺少创建时间或更新时间")
	}

	aliasPointID, displayAlias, found := readKnowledgePointAlias(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageMiddle,
		normalized,
	)
	if !found {
		t.Fatalf(
			"临时知识点缺少别名 %q",
			normalized,
		)
	}
	if aliasPointID != point.ID {
		t.Fatalf(
			"别名 %q 指向 %s，预期 %s",
			normalized,
			aliasPointID,
			point.ID,
		)
	}
	if displayAlias != name {
		t.Fatalf(
			"别名原始写法应为 %q，实际为 %q",
			name,
			displayAlias,
		)
	}

	stored, err := repository.GetByID(
		ctx,
		point.ID,
	)
	if err != nil {
		t.Fatalf("按编号读取临时知识点失败：%v", err)
	}
	if stored.CanonicalKey != normalized {
		t.Fatalf(
			"按编号读回的稳定键为 %q，预期 %q",
			stored.CanonicalKey,
			normalized,
		)
	}
}

// TestKnowledgePointRepository_ResolveIsIdempotent 验证重复解析同一个未知词
// 只得到一个临时知识点，写法变体（空白、全角）也归到同一个规范实体。
func TestKnowledgePointRepository_ResolveIsIdempotent(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	name := knowledgePointRepositoryName(
		"idempotent",
	)

	registerKnowledgePointRepositoryCleanup(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStagePrimary,
		name,
	)

	variants := []string{
		name,
		"  " + name + "  ",
		strings.Replace(name, "仓储测试", "仓储测试、", 1),
	}

	var firstID string

	for index, variant := range variants {
		point, err := repository.Resolve(
			ctx,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStagePrimary,
			variant,
		)
		if err != nil {
			t.Fatalf(
				"第 %d 次解析 %q 失败：%v",
				index+1,
				variant,
				err,
			)
		}

		if index == 0 {
			firstID = point.ID
			continue
		}

		if point.ID != firstID {
			t.Fatalf(
				"第 %d 次解析 %q 得到 %s，预期复用 %s",
				index+1,
				variant,
				point.ID,
				firstID,
			)
		}
	}

	normalized := NormalizeKnowledgePointAlias(
		name,
	)

	if count := countKnowledgePointRows(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStagePrimary,
		normalized,
	); count != 1 {
		t.Fatalf(
			"重复解析后临时知识点数量应为 1，实际为 %d",
			count,
		)
	}

	aliasPointID, _, found := readKnowledgePointAlias(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStagePrimary,
		normalized,
	)
	if !found {
		t.Fatalf(
			"临时知识点缺少别名 %q",
			normalized,
		)
	}
	if aliasPointID != firstID {
		t.Fatalf(
			"别名 %q 指向 %s，预期 %s",
			normalized,
			aliasPointID,
			firstID,
		)
	}
}

// TestKnowledgePointRepository_ResolveSharedAcrossCallers 验证知识点不区分用户：
// 两个互不相干的调用方解析同一个名称时复用同一个规范实体。
func TestKnowledgePointRepository_ResolveSharedAcrossCallers(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	name := knowledgePointRepositoryName(
		"shared",
	)

	registerKnowledgePointRepositoryCleanup(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageMiddle,
		name,
	)

	// 两个独立的数据访问对象代表两个用户各自的请求：知识点表没有用户维度，
	// 因此它们必须拿到同一条记录，而不是各建一条。
	firstCaller := NewKnowledgePointRepository(
		pool,
	)
	secondCaller := NewKnowledgePointRepository(
		pool,
	)

	first, err := firstCaller.Resolve(
		ctx,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageMiddle,
		name,
	)
	if err != nil {
		t.Fatalf("第一个调用方解析失败：%v", err)
	}

	second, err := secondCaller.Resolve(
		ctx,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageMiddle,
		name,
	)
	if err != nil {
		t.Fatalf("第二个调用方解析失败：%v", err)
	}

	if first.ID != second.ID {
		t.Fatalf(
			"两个调用方解析同一名称得到了不同知识点：%s 与 %s",
			first.ID,
			second.ID,
		)
	}

	if count := countKnowledgePointRows(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageMiddle,
		NormalizeKnowledgePointAlias(name),
	); count != 1 {
		t.Fatalf(
			"同一名称的知识点数量应为 1，实际为 %d",
			count,
		)
	}
}

// TestKnowledgePointRepository_ResolveConcurrent 验证并发解析同一未知词只得到
// 一个临时知识点：唯一冲突由回读吸收，不会以错误形式抛给调用方。
func TestKnowledgePointRepository_ResolveConcurrent(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	name := knowledgePointRepositoryName(
		"concurrent",
	)

	registerKnowledgePointRepositoryCleanup(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStagePrimary,
		name,
	)

	// 每个协程用不同写法提交同一个名称，覆盖"先到的事务写入的正式名称
	// 由竞争结果决定"这一点，因此这里只断言编号一致，不断言正式名称。
	variants := []string{
		name,
		"  " + name + "  ",
		strings.Replace(name, "仓储测试", "仓储测试、", 1),
		strings.Replace(name, "知识点", "知 识 点", 1),
	}

	// 先把连接建立出来再同时出发。否则每个协程都要先经历一次建连握手，
	// 它们实际上会依次执行，唯一冲突分支永远走不到。
	connectionCount := int(
		pool.Config().MaxConns,
	)
	if connectionCount > knowledgePointRepositoryConcurrency {
		connectionCount = knowledgePointRepositoryConcurrency
	}

	warmed := make(
		[]*pgxpool.Conn,
		0,
		connectionCount,
	)

	for range connectionCount {
		connection, err := pool.Acquire(
			context.Background(),
		)
		if err != nil {
			t.Fatalf("预建数据库连接失败：%v", err)
		}

		warmed = append(
			warmed,
			connection,
		)
	}

	for _, connection := range warmed {
		connection.Release()
	}

	results := make(
		[]string,
		knowledgePointRepositoryConcurrency,
	)
	failures := make(
		[]error,
		knowledgePointRepositoryConcurrency,
	)

	start := make(
		chan struct{},
	)

	var waitGroup sync.WaitGroup

	for index := range knowledgePointRepositoryConcurrency {
		waitGroup.Add(1)

		go func() {
			defer waitGroup.Done()

			<-start

			point, err := repository.Resolve(
				context.Background(),
				model.KnowledgePointSubjectMath,
				model.KnowledgePointEducationStagePrimary,
				variants[index%len(variants)],
			)
			if err != nil {
				failures[index] = err
				return
			}

			results[index] = point.ID
		}()
	}

	close(start)

	waitGroup.Wait()

	for index, err := range failures {
		if err != nil {
			t.Fatalf(
				"并发解析第 %d 次失败：%v",
				index+1,
				err,
			)
		}
	}

	for index, pointID := range results {
		if pointID != results[0] {
			t.Fatalf(
				"并发解析第 %d 次得到 %s，预期与第一次一致：%s",
				index+1,
				pointID,
				results[0],
			)
		}
	}

	normalized := NormalizeKnowledgePointAlias(
		name,
	)

	if count := countKnowledgePointRows(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStagePrimary,
		normalized,
	); count != 1 {
		t.Fatalf(
			"并发解析后临时知识点数量应为 1，实际为 %d",
			count,
		)
	}

	aliasPointID, _, found := readKnowledgePointAlias(
		t,
		pool,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStagePrimary,
		normalized,
	)
	if !found {
		t.Fatalf(
			"临时知识点缺少别名 %q",
			normalized,
		)
	}
	if aliasPointID != results[0] {
		t.Fatalf(
			"别名 %q 指向 %s，预期 %s",
			normalized,
			aliasPointID,
			results[0],
		)
	}
}

// TestKnowledgePointRepository_ResolveReadsBackAfterConflict 确定性地制造一次
// 唯一冲突：先由另一个未提交的事务占用同一个稳定键，再提交，解析必须回读
// 那一行而不是把冲突当错误抛出。
//
// 并发测试只能"撞"到冲突，这里用显式事务把它固定在必然发生的顺序上。
func TestKnowledgePointRepository_ResolveReadsBackAfterConflict(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	subject := model.KnowledgePointSubjectMath
	stage := model.KnowledgePointEducationStageMiddle

	name := knowledgePointRepositoryName(
		"readback",
	)

	registerKnowledgePointRepositoryCleanup(
		t,
		pool,
		subject,
		stage,
		name,
	)

	normalized := NormalizeKnowledgePointAlias(
		name,
	)

	winner, err := pool.BeginTx(
		ctx,
		pgx.TxOptions{},
	)
	if err != nil {
		t.Fatalf("开启先到事务失败：%v", err)
	}
	defer func() {
		_ = winner.Rollback(ctx)
	}()

	var winnerID string
	var winnerTransactionID int64

	err = winner.QueryRow(
		ctx,
		`INSERT INTO knowledge_points (
		     subject,
		     education_stage,
		     canonical_key,
		     display_name,
		     origin,
		     status
		 )
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id::text, pg_current_xact_id()::text::bigint`,
		subject,
		stage,
		normalized,
		name,
		model.KnowledgePointOriginProvisional,
		model.KnowledgePointStatusProvisional,
	).Scan(
		&winnerID,
		&winnerTransactionID,
	)
	if err != nil {
		t.Fatalf("先到事务写入知识点失败：%v", err)
	}

	type knowledgePointResolveOutcome struct {
		pointID string
		err     error
	}

	outcomes := make(
		chan knowledgePointResolveOutcome,
		1,
	)

	go func() {
		point, err := repository.Resolve(
			ctx,
			subject,
			stage,
			name,
		)
		if err != nil {
			outcomes <- knowledgePointResolveOutcome{err: err}
			return
		}

		outcomes <- knowledgePointResolveOutcome{pointID: point.ID}
	}()

	// 必须等到解析真的被唯一索引挡住再提交：否则先提交后，解析会直接从
	// 匹配步骤读到那一行，回读分支根本没有被执行。
	if !waitForBlockedKnowledgePointInsert(
		t,
		pool,
		winnerTransactionID,
	) {
		// 先解开先到事务并收掉解析协程，再判定失败。否则协程会在测试结束、
		// 清理完成之后才提交，留下无人清理的临时知识点。
		_ = winner.Rollback(ctx)

		select {
		case outcome := <-outcomes:
			t.Fatalf(
				"没有等到等待事务 %d 的锁，无法确定解析走进了唯一冲突分支（解析返回编号 %q，错误 %v）",
				winnerTransactionID,
				outcome.pointID,
				outcome.err,
			)

		case <-time.After(30 * time.Second):
			t.Fatalf(
				"没有等到等待事务 %d 的锁，且解析协程未在超时内结束",
				winnerTransactionID,
			)
		}
	}

	if err = winner.Commit(ctx); err != nil {
		t.Fatalf("提交先到事务失败：%v", err)
	}

	select {
	case resolved := <-outcomes:
		if resolved.err != nil {
			t.Fatalf("唯一冲突后解析应回读而不是报错，实际为 %v", resolved.err)
		}

		if resolved.pointID != winnerID {
			t.Fatalf(
				"唯一冲突后应回读到先提交的知识点 %s，实际得到 %s",
				winnerID,
				resolved.pointID,
			)
		}

	case <-time.After(10 * time.Second):
		t.Fatal("唯一冲突后解析超时")
	}

	if count := countKnowledgePointRows(
		t,
		pool,
		subject,
		stage,
		normalized,
	); count != 1 {
		t.Fatalf(
			"唯一冲突后知识点数量应为 1，实际为 %d",
			count,
		)
	}
}

// TestKnowledgePointRepository_ScopeIsNeverMerged 验证学科或学段不同时不会
// 静默合并：目录项只在自己作用域内可见，同一名称在别的作用域另建临时知识点。
func TestKnowledgePointRepository_ScopeIsNeverMerged(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	// 目录里的 AAS 属于数学初中，它在别的学科或学段都必须落空。
	absent := []struct {
		label   string
		subject string
		stage   string
		name    string
	}{
		{
			label:   "同一学科跨学段",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "AAS",
		},
		{
			label:   "同学段跨学科",
			subject: model.KnowledgePointSubjectPhysics,
			stage:   model.KnowledgePointEducationStageMiddle,
			name:    "AAS",
		},
		{
			label:   "跨学科跨学段",
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
			name:    "F=ma",
		},
	}

	for _, testCase := range absent {
		t.Run(
			"目录项不越界_"+testCase.label,
			func(t *testing.T) {
				_, err := repository.Lookup(
					ctx,
					testCase.subject,
					testCase.stage,
					testCase.name,
				)
				if !errors.Is(err, ErrKnowledgePointNotFound) {
					t.Fatalf(
						"%s/%s 中的 %q 应落空，实际为 %v",
						testCase.subject,
						testCase.stage,
						testCase.name,
						err,
					)
				}
			},
		)
	}

	// 同一个名称在三个不同作用域解析，必须得到三个互不相同的临时知识点。
	name := knowledgePointRepositoryName(
		"scope",
	)

	scopes := []struct {
		subject string
		stage   string
	}{
		{
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStagePrimary,
		},
		{
			subject: model.KnowledgePointSubjectMath,
			stage:   model.KnowledgePointEducationStageHigh,
		},
		{
			subject: model.KnowledgePointSubjectPhysics,
			stage:   model.KnowledgePointEducationStagePrimary,
		},
	}

	seen := make(
		map[string]string,
		0,
	)

	for _, scope := range scopes {
		registerKnowledgePointRepositoryCleanup(
			t,
			pool,
			scope.subject,
			scope.stage,
			name,
		)

		point, err := repository.Resolve(
			ctx,
			scope.subject,
			scope.stage,
			name,
		)
		if err != nil {
			t.Fatalf(
				"在 %s/%s 解析 %q 失败：%v",
				scope.subject,
				scope.stage,
				name,
				err,
			)
		}

		if point.Subject != scope.subject ||
			point.EducationStage != scope.stage {
			t.Fatalf(
				"在 %s/%s 解析得到 %s/%s",
				scope.subject,
				scope.stage,
				point.Subject,
				point.EducationStage,
			)
		}

		if previous, exists := seen[point.ID]; exists {
			t.Fatalf(
				"%s/%s 与 %s 共用了同一个知识点 %s",
				scope.subject,
				scope.stage,
				previous,
				point.ID,
			)
		}

		seen[point.ID] = scope.subject + "/" + scope.stage
	}

	// 目录项在别的学段被解析之后仍然只属于原来的作用域。
	catalogPoint, err := repository.Lookup(
		ctx,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageMiddle,
		"AAS",
	)
	if err != nil {
		t.Fatalf("解析目录别名 AAS 失败：%v", err)
	}
	if catalogPoint.CanonicalKey != "math.middle.geometry.triangle_congruence" {
		t.Fatalf(
			"目录别名 AAS 解析到 %q，预期 math.middle.geometry.triangle_congruence",
			catalogPoint.CanonicalKey,
		)
	}
}

// TestKnowledgePointRepository_Reads 验证按编号、稳定键和学段读取知识点。
func TestKnowledgePointRepository_Reads(t *testing.T) {
	pool := setupTestDB(t)

	repository := NewKnowledgePointRepository(
		pool,
	)

	ctx := context.Background()

	subject := model.KnowledgePointSubjectMath
	stage := model.KnowledgePointEducationStagePrimary

	points, err := repository.ListByScope(
		ctx,
		subject,
		stage,
	)
	if err != nil {
		t.Fatalf("按学段列出知识点失败：%v", err)
	}

	catalogPoints := 0
	previousKey := ""

	for _, point := range points {
		if point.Subject != subject || point.EducationStage != stage {
			t.Fatalf(
				"列出的知识点作用域为 %s/%s，预期 %s/%s",
				point.Subject,
				point.EducationStage,
				subject,
				stage,
			)
		}

		if point.CanonicalKey < previousKey {
			t.Fatalf(
				"列出结果未按稳定键排序：%q 出现在 %q 之后",
				point.CanonicalKey,
				previousKey,
			)
		}
		previousKey = point.CanonicalKey

		if point.Origin == model.KnowledgePointOriginCatalog {
			catalogPoints++
		}
	}

	expected := expectedKnowledgePointCatalogCount(
		subject,
		stage,
	)
	if catalogPoints != expected {
		t.Fatalf(
			"%s/%s 目录项数量：预期 %d，实际 %d",
			subject,
			stage,
			expected,
			catalogPoints,
		)
	}

	if len(points) == 0 {
		t.Fatal("按学段列出知识点返回空结果")
	}

	sample := points[0]

	stored, err := repository.GetByID(
		ctx,
		sample.ID,
	)
	if err != nil {
		t.Fatalf("按编号读取知识点失败：%v", err)
	}
	if stored.CanonicalKey != sample.CanonicalKey {
		t.Fatalf(
			"按编号读回的稳定键为 %q，预期 %q",
			stored.CanonicalKey,
			sample.CanonicalKey,
		)
	}

	byKey, err := repository.GetByCanonicalKey(
		ctx,
		subject,
		stage,
		sample.CanonicalKey,
	)
	if err != nil {
		t.Fatalf("按稳定键读取知识点失败：%v", err)
	}
	if byKey.ID != sample.ID {
		t.Fatalf(
			"按稳定键读回 %s，预期 %s",
			byKey.ID,
			sample.ID,
		)
	}

	// 同一个稳定键在别的学段必须落空，不能被跨学段取到。
	_, err = repository.GetByCanonicalKey(
		ctx,
		subject,
		model.KnowledgePointEducationStageHigh,
		sample.CanonicalKey,
	)
	if !errors.Is(err, ErrKnowledgePointNotFound) {
		t.Fatalf(
			"跨学段按稳定键读取应返回 ErrKnowledgePointNotFound，实际为 %v",
			err,
		)
	}

	_, err = repository.GetByID(
		ctx,
		missingKnowledgePointUUID,
	)
	if !errors.Is(err, ErrKnowledgePointNotFound) {
		t.Fatalf(
			"读取不存在的编号应返回 ErrKnowledgePointNotFound，实际为 %v",
			err,
		)
	}

	_, err = repository.GetByCanonicalKey(
		ctx,
		"chemistry",
		stage,
		sample.CanonicalKey,
	)
	if !errors.Is(err, ErrKnowledgePointScopeInvalid) {
		t.Fatalf(
			"未知学科应返回 ErrKnowledgePointScopeInvalid，实际为 %v",
			err,
		)
	}

	_, err = repository.ListByScope(
		ctx,
		subject,
		"university",
	)
	if !errors.Is(err, ErrKnowledgePointScopeInvalid) {
		t.Fatalf(
			"未知学段应返回 ErrKnowledgePointScopeInvalid，实际为 %v",
			err,
		)
	}
}

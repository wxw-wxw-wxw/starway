package repository

import (
	"context"     // 提供数据库操作需要的上下文。
	"errors"      // 判断数据库错误是否属于 PostgreSQL 错误类型。
	"fmt"         // 生成不会与其他测试冲突的知识点键。
	"os"          // 读取迁移文件验证 Up/Down 语句。
	"strings"     // 构造超过数据库长度限制的测试文本。
	"sync/atomic" // 保证同一进程内生成的测试键互不重复。
	"testing"     // 提供 Go 单元测试和子测试能力。
	"time"        // 构造时间约束测试数据和唯一后缀。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务。
	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 返回的错误码和约束名称。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的知识点常量和结构。
)

const (
	knowledgePointMigrationPath = "../../migrations/20260914000000_create_knowledge_points.sql"

	// knowledgePointUpDownUpSchema 是验证迁移升降级时使用的独立 schema。
	knowledgePointUpDownUpSchema = "knowledge_point_updownup_check"

	// missingKnowledgePointUUID 是不存在于目录中的知识点编号。
	missingKnowledgePointUUID = "00000000-0000-0000-0000-000000000000"
)

// knowledgePointTestSequence 保证同一进程内生成的测试键互不重复。
var knowledgePointTestSequence atomic.Uint64

type knowledgePointSchemaFixture struct {
	pointID string
	key     string
}

// knowledgePointTestKey 生成不会与其他测试冲突的稳定键或别名。
func knowledgePointTestKey(prefix string) string {
	return fmt.Sprintf(
		"%s_%x_%d",
		prefix,
		time.Now().UnixNano(),
		knowledgePointTestSequence.Add(1),
	)
}

// TestKnowledgePointSchema_MigrationUpDownUp 验证迁移可以反复升降级。
func TestKnowledgePointSchema_MigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	up, down := readKnowledgePointMigrationStatements(t)

	// 在独立 schema 中执行迁移语句，并整体回滚，避免影响真实表。
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	identifier := pgx.Identifier{knowledgePointUpDownUpSchema}.Sanitize()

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
	assertKnowledgePointTablesExist(t, ctx, tx, true)

	apply("Down", down)
	assertKnowledgePointTablesExist(t, ctx, tx, false)

	apply("再次 Up", up)
	assertKnowledgePointTablesExist(t, ctx, tx, true)

	// 第二次 Up 建出的表必须可写，且默认值仍然生效。
	var (
		pointID string
		origin  string
		status  string
		version int
	)

	err = tx.QueryRow(
		ctx,
		`
		INSERT INTO knowledge_points (
			subject,
			education_stage,
			canonical_key,
			display_name
		)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text, origin, status, version
		`,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageMiddle,
		"up_down_up_check",
		"升降级验证点",
	).Scan(&pointID, &origin, &status, &version)
	if err != nil {
		t.Fatalf("再次 Up 之后写入知识点失败：%v", err)
	}

	if pointID == "" {
		t.Fatal("再次 Up 之后知识点编号没有生成")
	}

	if origin != model.KnowledgePointOriginCatalog ||
		status != model.KnowledgePointStatusCanonical ||
		version != 1 {
		t.Fatalf(
			"再次 Up 之后知识点默认值不正确：origin=%s status=%s version=%d",
			origin,
			status,
			version,
		)
	}
}

// TestKnowledgePointSchema_PointDefaults 验证知识点默认值并确认模型字段可扫描。
func TestKnowledgePointSchema_PointDefaults(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createKnowledgePointSchemaFixture(t, pool)

	var point model.KnowledgePoint

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			id::text,
			subject,
			education_stage,
			canonical_key,
			display_name,
			origin,
			status,
			version,
			created_at,
			updated_at
		FROM knowledge_points
		WHERE id = $1
		`,
		fixture.pointID,
	).Scan(
		&point.ID,
		&point.Subject,
		&point.EducationStage,
		&point.CanonicalKey,
		&point.DisplayName,
		&point.Origin,
		&point.Status,
		&point.Version,
		&point.CreatedAt,
		&point.UpdatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if point.ID != fixture.pointID {
		t.Fatal("读取到了错误的知识点")
	}

	if point.Subject != model.KnowledgePointSubjectMath {
		t.Fatalf("知识点学科不正确：%s", point.Subject)
	}

	if point.EducationStage != model.KnowledgePointEducationStageHigh {
		t.Fatalf("知识点学段不正确：%s", point.EducationStage)
	}

	if point.CanonicalKey != fixture.key {
		t.Fatalf("知识点稳定键不正确：%s", point.CanonicalKey)
	}

	if point.DisplayName != "目录结构验证点" {
		t.Fatalf("知识点显示名不正确：%s", point.DisplayName)
	}

	if point.Origin != model.KnowledgePointOriginCatalog {
		t.Fatalf("目录知识点来源应为 catalog，实际为 %s", point.Origin)
	}

	if point.Status != model.KnowledgePointStatusCanonical {
		t.Fatalf("目录知识点状态应为 canonical，实际为 %s", point.Status)
	}

	if point.Version != 1 {
		t.Fatalf("知识点初始版本应为 1，实际为 %d", point.Version)
	}

	if point.CreatedAt.IsZero() || point.UpdatedAt.IsZero() {
		t.Fatal("知识点创建时间或更新时间没有生成")
	}

	if point.UpdatedAt.Before(point.CreatedAt) {
		t.Fatal("知识点更新时间不能早于创建时间")
	}
}

// TestKnowledgePointSchema_PointConstraints 验证知识点字段约束和稳定键唯一性。
func TestKnowledgePointSchema_PointConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createKnowledgePointSchemaFixture(t, pool)

	now := time.Now().UTC()

	tests := []struct {
		name       string
		query      string
		args       []any
		code       string
		constraint string
	}{
		{
			name: "学科不在允许范围",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('chemistry', 'high', 'bad_subject', '非法学科')
				`,
			code:       "23514",
			constraint: "knowledge_points_subject_check",
		},
		{
			name: "学段不在允许范围",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('math', 'college', 'bad_stage', '非法学段')
				`,
			code:       "23514",
			constraint: "knowledge_points_education_stage_check",
		},
		{
			name: "稳定键为空白",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('math', 'high', '   ', '空白稳定键')
				`,
			code:       "23514",
			constraint: "knowledge_points_canonical_key_check",
		},
		{
			name: "稳定键超过长度上限",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('math', 'high', $1, '超长稳定键')
				`,
			args: []any{strings.Repeat("k", 201)},
			code: "22001",
		},
		{
			name: "显示名为空白",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('math', 'high', 'bad_display_name', '  ')
				`,
			code:       "23514",
			constraint: "knowledge_points_display_name_check",
		},
		{
			name: "显示名超过长度上限",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name
				)
				VALUES ('math', 'high', 'long_display_name', $1)
				`,
			args: []any{strings.Repeat("名", 201)},
			code: "22001",
		},
		{
			name: "来源不在允许范围",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name, origin
				)
				VALUES ('math', 'high', 'bad_origin', '非法来源', 'imported')
				`,
			code:       "23514",
			constraint: "knowledge_points_origin_status_check",
		},
		{
			name: "状态不在允许范围",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name, status
				)
				VALUES ('math', 'high', 'bad_status', '非法状态', 'draft')
				`,
			code:       "23514",
			constraint: "knowledge_points_origin_status_check",
		},
		{
			name: "目录项伪装成临时知识点",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name,
					origin, status
				)
				VALUES (
					'math', 'high', 'catalog_as_provisional', '伪装点',
					'catalog', 'provisional'
				)
				`,
			code:       "23514",
			constraint: "knowledge_points_origin_status_check",
		},
		{
			name: "临时知识点伪装成目录项",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name,
					origin, status
				)
				VALUES (
					'math', 'high', 'provisional_as_catalog', '伪装点',
					'provisional', 'canonical'
				)
				`,
			code:       "23514",
			constraint: "knowledge_points_origin_status_check",
		},
		{
			name: "已停用的临时知识点",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name,
					origin, status
				)
				VALUES (
					'math', 'high', 'provisional_retired', '伪装点',
					'provisional', 'retired'
				)
				`,
			code:       "23514",
			constraint: "knowledge_points_origin_status_check",
		},
		{
			name: "版本号小于 1",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name, version
				)
				VALUES ('math', 'high', 'bad_version', '非法版本', 0)
				`,
			code:       "23514",
			constraint: "knowledge_points_version_check",
		},
		{
			name: "更新时间早于创建时间",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name,
					created_at, updated_at
				)
				VALUES ('math', 'high', 'bad_updated_at', '时间倒挂', $1, $2)
				`,
			args:       []any{now, now.Add(-time.Hour)},
			code:       "23514",
			constraint: "knowledge_points_updated_at_check",
		},
		{
			name: "同一作用域重复稳定键",
			query: `
				INSERT INTO knowledge_points (
					subject, education_stage, canonical_key, display_name,
					origin, status
				)
				VALUES (
					$1, $2, $3, '重复稳定键',
					'provisional', 'provisional'
				)
				`,
			args: []any{
				model.KnowledgePointSubjectMath,
				model.KnowledgePointEducationStageHigh,
				fixture.key,
			},
			code:       "23505",
			constraint: "knowledge_points_scope_key_key",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := pool.Exec(
				context.Background(),
				test.query,
				test.args...,
			)

			assertKnowledgePointSchemaError(
				t,
				err,
				test.code,
				test.constraint,
			)
		})
	}
}

// TestKnowledgePointSchema_ScopeUniqueness 验证稳定键唯一性按学科和学段限定。
func TestKnowledgePointSchema_ScopeUniqueness(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createKnowledgePointSchemaFixture(t, pool)

	// 同一稳定键换一个学段属于另一个知识点。
	var otherStageID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO knowledge_points (
			subject, education_stage, canonical_key, display_name
		)
		VALUES ($1, $2, $3, '同学科其他学段')
		RETURNING id::text
		`,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageMiddle,
		fixture.key,
	).Scan(&otherStageID)
	if err != nil {
		t.Fatalf("同学科不同学段应允许相同稳定键：%v", err)
	}

	// 同一稳定键换一个学科同样属于另一个知识点。
	var otherSubjectID string

	err = pool.QueryRow(
		context.Background(),
		`
		INSERT INTO knowledge_points (
			subject, education_stage, canonical_key, display_name
		)
		VALUES ($1, $2, $3, '同学段其他学科')
		RETURNING id::text
		`,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
		fixture.key,
	).Scan(&otherSubjectID)
	if err != nil {
		t.Fatalf("同学段不同学科应允许相同稳定键：%v", err)
	}

	t.Cleanup(func() {
		cleanupKnowledgePointSchemaFixture(
			t,
			pool,
			otherStageID,
		)
		cleanupKnowledgePointSchemaFixture(
			t,
			pool,
			otherSubjectID,
		)
	})
}

// TestKnowledgePointSchema_AliasDefaults 验证别名默认值并确认模型字段可扫描。
func TestKnowledgePointSchema_AliasDefaults(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createKnowledgePointSchemaFixture(t, pool)
	alias := createKnowledgePointAliasSchemaFixture(t, pool, fixture.pointID)

	var stored model.KnowledgePointAlias

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			id::text,
			knowledge_point_id::text,
			subject,
			education_stage,
			normalized_alias,
			display_alias,
			created_at
		FROM knowledge_point_aliases
		WHERE id = $1
		`,
		alias,
	).Scan(
		&stored.ID,
		&stored.KnowledgePointID,
		&stored.Subject,
		&stored.EducationStage,
		&stored.NormalizedAlias,
		&stored.DisplayAlias,
		&stored.CreatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if stored.ID != alias {
		t.Fatal("读取到了错误的别名")
	}

	if stored.KnowledgePointID != fixture.pointID {
		t.Fatalf("别名指向的知识点不正确：%s", stored.KnowledgePointID)
	}

	if stored.Subject != model.KnowledgePointSubjectMath {
		t.Fatalf("别名学科不正确：%s", stored.Subject)
	}

	if stored.EducationStage != model.KnowledgePointEducationStageHigh {
		t.Fatalf("别名学段不正确：%s", stored.EducationStage)
	}

	if stored.NormalizedAlias == "" || stored.DisplayAlias == "" {
		t.Fatal("别名的规范化值和显示值不能为空")
	}

	if stored.CreatedAt.IsZero() {
		t.Fatal("别名创建时间没有生成")
	}
}

// TestKnowledgePointSchema_AliasConstraints 验证别名字段约束和外键。
func TestKnowledgePointSchema_AliasConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createKnowledgePointSchemaFixture(t, pool)

	tests := []struct {
		name       string
		pointID    string
		subject    string
		stage      string
		normalized string
		display    string
		code       string
		constraint string
	}{
		{
			name:       "指向不存在的知识点",
			pointID:    missingKnowledgePointUUID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "missing_point",
			display:    "缺失知识点",
			code:       "23503",
			constraint: "knowledge_point_aliases_point_fkey",
		},
		// 别名的学科和学段取值域完全由组合外键保证，作用域不一致和取值
		// 不在允许范围都会命中同一条外键约束。
		{
			name:       "学科与知识点作用域不一致",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectPhysics,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "wrong_subject",
			display:    "学科错配",
			code:       "23503",
			constraint: "knowledge_point_aliases_point_fkey",
		},
		{
			name:       "学段与知识点作用域不一致",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageMiddle,
			normalized: "wrong_stage",
			display:    "学段错配",
			code:       "23503",
			constraint: "knowledge_point_aliases_point_fkey",
		},
		{
			name:       "别名学科不在允许范围",
			pointID:    fixture.pointID,
			subject:    "chemistry",
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "bad_alias_subject",
			display:    "非法别名学科",
			code:       "23503",
			constraint: "knowledge_point_aliases_point_fkey",
		},
		{
			name:       "别名学段不在允许范围",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      "college",
			normalized: "bad_alias_stage",
			display:    "非法别名学段",
			code:       "23503",
			constraint: "knowledge_point_aliases_point_fkey",
		},
		{
			name:       "规范化别名为空白",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "  ",
			display:    "空白规范化别名",
			code:       "23514",
			constraint: "knowledge_point_aliases_normalized_alias_check",
		},
		{
			name:       "规范化别名超过长度上限",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: strings.Repeat("a", 201),
			display:    "超长规范化别名",
			code:       "22001",
		},
		{
			name:       "显示别名为空白",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "blank_display_alias",
			display:    " ",
			code:       "23514",
			constraint: "knowledge_point_aliases_display_alias_check",
		},
		{
			name:       "显示别名超过长度上限",
			pointID:    fixture.pointID,
			subject:    model.KnowledgePointSubjectMath,
			stage:      model.KnowledgePointEducationStageHigh,
			normalized: "long_display_alias",
			display:    strings.Repeat("名", 201),
			code:       "22001",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := insertKnowledgePointAlias(
				pool,
				test.pointID,
				test.subject,
				test.stage,
				test.normalized,
				test.display,
			)

			assertKnowledgePointSchemaError(
				t,
				err,
				test.code,
				test.constraint,
			)
		})
	}
}

// TestKnowledgePointSchema_AliasScopeUniqueness 验证规范化别名唯一性按学科和学段限定。
func TestKnowledgePointSchema_AliasScopeUniqueness(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	fixture := createKnowledgePointSchemaFixture(t, pool)
	normalizedAlias := knowledgePointTestKey("scope_alias")

	createKnowledgePointAliasWithName(
		t,
		pool,
		fixture.pointID,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		normalizedAlias,
		"作用域别名",
	)

	t.Run("同一作用域重复规范化别名被拒绝", func(t *testing.T) {
		err := insertKnowledgePointAlias(
			pool,
			fixture.pointID,
			model.KnowledgePointSubjectMath,
			model.KnowledgePointEducationStageHigh,
			normalizedAlias,
			"重复规范化别名",
		)

		assertKnowledgePointSchemaError(
			t,
			err,
			"23505",
			"knowledge_point_aliases_scope_alias_key",
		)
	})

	t.Run("同一作用域另一个知识点也不能复用别名", func(t *testing.T) {
		otherPointID := createKnowledgePointInScope(
			t,
			pool,
			model.KnowledgePointSubjectMath,
			model.KnowledgePointEducationStageHigh,
		)

		err := insertKnowledgePointAlias(
			pool,
			otherPointID,
			model.KnowledgePointSubjectMath,
			model.KnowledgePointEducationStageHigh,
			normalizedAlias,
			"跨知识点别名",
		)

		assertKnowledgePointSchemaError(
			t,
			err,
			"23505",
			"knowledge_point_aliases_scope_alias_key",
		)
	})

	t.Run("其他学段允许相同规范化别名", func(t *testing.T) {
		otherStageID := createKnowledgePointInScope(
			t,
			pool,
			model.KnowledgePointSubjectMath,
			model.KnowledgePointEducationStageMiddle,
		)

		createKnowledgePointAliasWithName(
			t,
			pool,
			otherStageID,
			model.KnowledgePointSubjectMath,
			model.KnowledgePointEducationStageMiddle,
			normalizedAlias,
			"其他学段别名",
		)

		var count int

		if err := pool.QueryRow(
			ctx,
			`
			SELECT COUNT(*)
			FROM knowledge_point_aliases
			WHERE normalized_alias = $1
			`,
			normalizedAlias,
		).Scan(&count); err != nil {
			t.Fatal(err)
		}

		if count != 2 {
			t.Fatalf(
				"同一规范化别名应在两个学段各存一条，实际为 %d 条",
				count,
			)
		}
	})

	t.Run("其他学科允许相同规范化别名", func(t *testing.T) {
		otherSubjectID := createKnowledgePointInScope(
			t,
			pool,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
		)

		createKnowledgePointAliasWithName(
			t,
			pool,
			otherSubjectID,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
			normalizedAlias,
			"其他学科别名",
		)
	})
}

// TestKnowledgePointSchema_AliasDeletePolicy 验证别名随知识点级联删除且不波及其他知识点。
func TestKnowledgePointSchema_AliasDeletePolicy(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	fixture := createKnowledgePointSchemaFixture(t, pool)
	otherFixture := createKnowledgePointSchemaFixture(t, pool)

	createKnowledgePointAliasWithName(
		t,
		pool,
		fixture.pointID,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		knowledgePointTestKey("cascade"),
		"级联别名",
	)

	otherAlias := createKnowledgePointAliasWithName(
		t,
		pool,
		otherFixture.pointID,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		knowledgePointTestKey("survivor"),
		"存活别名",
	)

	if _, err := pool.Exec(
		ctx,
		`
		DELETE FROM knowledge_points
		WHERE id = $1
		`,
		fixture.pointID,
	); err != nil {
		t.Fatalf("删除知识点失败：%v", err)
	}

	var removedAliasCount int

	if err := pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases
		WHERE knowledge_point_id = $1
		`,
		fixture.pointID,
	).Scan(&removedAliasCount); err != nil {
		t.Fatal(err)
	}

	if removedAliasCount != 0 {
		t.Fatalf(
			"知识点删除后别名应一并删除，实际剩余 %d 条",
			removedAliasCount,
		)
	}

	var survivingAliasCount int

	if err := pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM knowledge_point_aliases
		WHERE id = $1
		`,
		otherAlias,
	).Scan(&survivingAliasCount); err != nil {
		t.Fatal(err)
	}

	if survivingAliasCount != 1 {
		t.Fatal("删除知识点不应影响其他知识点的别名")
	}
}

// assertKnowledgePointTablesExist 断言知识点目录两张表在指定 schema 中的存在状态。
func assertKnowledgePointTablesExist(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	expected bool,
) {
	t.Helper()

	tables := []string{
		"knowledge_points",
		"knowledge_point_aliases",
	}

	for _, table := range tables {
		var count int

		err := tx.QueryRow(
			ctx,
			`
			SELECT COUNT(*)
			FROM information_schema.tables
			WHERE table_schema = $1
				AND table_name = $2
			`,
			knowledgePointUpDownUpSchema,
			table,
		).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}

		if expected && count != 1 {
			t.Fatalf("Up 之后表 %s 不存在", table)
		}

		if !expected && count != 0 {
			t.Fatalf("Down 之后表 %s 仍然存在", table)
		}
	}
}

// readKnowledgePointMigrationStatements 从迁移文件中读出 Up 和 Down 语句。
func readKnowledgePointMigrationStatements(
	t *testing.T,
) (string, string) {
	t.Helper()

	migration, err := os.ReadFile(knowledgePointMigrationPath)
	if err != nil {
		t.Fatalf("读取知识点目录迁移失败：%v", err)
	}

	const (
		upMarker   = "-- +goose Up"
		downMarker = "-- +goose Down"
	)

	source := string(migration)
	upIndex := strings.Index(source, upMarker)
	downIndex := strings.Index(source, downMarker)

	if upIndex < 0 || downIndex <= upIndex {
		t.Fatal("知识点目录迁移缺少 goose Up/Down 标记")
	}

	up := strings.TrimSpace(source[upIndex+len(upMarker) : downIndex])
	down := strings.TrimSpace(source[downIndex+len(downMarker):])

	if up == "" || down == "" {
		t.Fatal("知识点目录迁移的 Up 或 Down 语句为空")
	}

	return up, down
}

func createKnowledgePointSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) knowledgePointSchemaFixture {
	t.Helper()

	ctx := context.Background()
	key := knowledgePointTestKey("g71")

	var pointID string

	err := pool.QueryRow(
		ctx,
		`
		INSERT INTO knowledge_points (
			subject,
			education_stage,
			canonical_key,
			display_name
		)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text
		`,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		key,
		"目录结构验证点",
	).Scan(&pointID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupKnowledgePointSchemaFixture(t, pool, pointID)
	})

	return knowledgePointSchemaFixture{
		pointID: pointID,
		key:     key,
	}
}

func createKnowledgePointInScope(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
) string {
	t.Helper()

	var pointID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO knowledge_points (
			subject,
			education_stage,
			canonical_key,
			display_name
		)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text
		`,
		subject,
		educationStage,
		knowledgePointTestKey("scope"),
		"作用域验证点",
	).Scan(&pointID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupKnowledgePointSchemaFixture(t, pool, pointID)
	})

	return pointID
}

func createKnowledgePointAliasSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	pointID string,
) string {
	t.Helper()

	return createKnowledgePointAliasWithName(
		t,
		pool,
		pointID,
		model.KnowledgePointSubjectMath,
		model.KnowledgePointEducationStageHigh,
		knowledgePointTestKey("g71_alias"),
		"目录结构验证别名",
	)
}

func createKnowledgePointAliasWithName(
	t *testing.T,
	pool *pgxpool.Pool,
	pointID string,
	subject string,
	educationStage string,
	normalizedAlias string,
	displayAlias string,
) string {
	t.Helper()

	var aliasID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO knowledge_point_aliases (
			knowledge_point_id,
			subject,
			education_stage,
			normalized_alias,
			display_alias
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text
		`,
		pointID,
		subject,
		educationStage,
		normalizedAlias,
		displayAlias,
	).Scan(&aliasID)
	if err != nil {
		t.Fatal(err)
	}

	return aliasID
}

func insertKnowledgePointAlias(
	pool *pgxpool.Pool,
	pointID string,
	subject string,
	educationStage string,
	normalizedAlias string,
	displayAlias string,
) error {
	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO knowledge_point_aliases (
			knowledge_point_id,
			subject,
			education_stage,
			normalized_alias,
			display_alias
		)
		VALUES ($1, $2, $3, $4, $5)
		`,
		pointID,
		subject,
		educationStage,
		normalizedAlias,
		displayAlias,
	)

	return err
}

// cleanupKnowledgePointSchemaFixture 按外键逆序清理，不使用 CASCADE 掩盖依赖。
func cleanupKnowledgePointSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	pointID string,
) {
	t.Helper()

	ctx := context.Background()

	if _, err := pool.Exec(
		ctx,
		`
		DELETE FROM knowledge_point_aliases
		WHERE knowledge_point_id = $1
		`,
		pointID,
	); err != nil {
		t.Errorf("清理知识点别名失败：%v", err)
	}

	if _, err := pool.Exec(
		ctx,
		`
		DELETE FROM knowledge_points
		WHERE id = $1
		`,
		pointID,
	); err != nil {
		t.Errorf("清理知识点失败：%v", err)
	}
}

func assertKnowledgePointSchemaError(
	t *testing.T,
	err error,
	code string,
	constraint string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf(
			"预期 PostgreSQL 错误码 %s、约束 %s，但写入成功",
			code,
			constraint,
		)
	}

	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("预期 PostgreSQL 约束错误，实际为：%v", err)
	}

	if postgresError.Code != code {
		t.Fatalf(
			"预期错误码 %s，实际为 %s：%v",
			code,
			postgresError.Code,
			err,
		)
	}

	// 类型层面的长度限制不会携带约束名，此时只校验错误码。
	if constraint != "" &&
		postgresError.ConstraintName != constraint {
		t.Fatalf(
			"预期约束 %s，实际为 %s：%v",
			constraint,
			postgresError.ConstraintName,
			err,
		)
	}
}

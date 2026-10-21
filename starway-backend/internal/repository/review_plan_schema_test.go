package repository

import (
	"context" // 提供数据库操作需要的上下文。
	"os"      // 读取迁移文件验证 Up/Down 语句。
	"strings" // 定位 goose 标记并检查索引定义。
	"testing" // 提供 Go 单元测试和子测试能力。
	"time"    // 构造时间字段与延后、结算时间测试数据。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的复习计划常量和结构。
)

const (
	reviewPlanMigrationPath = "../../migrations/20260914030000_create_review_plans.sql"

	// reviewPlanUpDownUpSchema 是验证迁移升降级时使用的独立 schema。
	reviewPlanUpDownUpSchema = "review_plan_updownup_check"

	// reviewPlanPartialUniqueIndex 是"同一用户与知识点最多一条未软删除计划"
	// 的部分唯一索引名，重复写入时会作为约束名返回。
	reviewPlanPartialUniqueIndex = "review_plans_user_knowledge_point_live_key"
)

type reviewPlanSchemaFixture struct {
	userID  string
	pointID string
}

// TestReviewPlanSchema_MigrationUpDownUp 验证迁移可以反复升降级。
func TestReviewPlanSchema_MigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()

	up, down := readReviewPlanMigrationStatements(t)

	// 在独立 schema 中执行迁移语句，并整体回滚，避免影响真实表。
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	identifier := pgx.Identifier{reviewPlanUpDownUpSchema}.Sanitize()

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
	assertReviewPlanTableExists(t, ctx, tx, true)

	apply("Down", down)
	assertReviewPlanTableExists(t, ctx, tx, false)

	apply("再次 Up", up)
	assertReviewPlanTableExists(t, ctx, tx, true)

	// 第二次 Up 建出的表必须可写，且默认值仍然生效。
	var (
		planID       string
		stage        int
		status       string
		version      int
		snoozedUntil *time.Time
		deletedAt    *time.Time
	)

	err = tx.QueryRow(
		ctx,
		`
		INSERT INTO review_plans (
			user_id,
			knowledge_point_id,
			next_review_at
		)
		VALUES ($1, $2, $3)
		RETURNING id::text, stage, status, version, snoozed_until, deleted_at
		`,
		fixture.userID,
		fixture.pointID,
		time.Now().UTC().Add(24*time.Hour),
	).Scan(
		&planID,
		&stage,
		&status,
		&version,
		&snoozedUntil,
		&deletedAt,
	)
	if err != nil {
		t.Fatalf("再次 Up 之后写入复习计划失败：%v", err)
	}

	if planID == "" {
		t.Fatal("再次 Up 之后复习计划编号没有生成")
	}

	if stage != model.ReviewPlanStageNeedsConsolidation ||
		status != model.ReviewPlanStatusActive ||
		version != 1 {
		t.Fatalf(
			"再次 Up 之后复习计划默认值不正确：stage=%d status=%s version=%d",
			stage,
			status,
			version,
		)
	}

	if snoozedUntil != nil || deletedAt != nil {
		t.Fatal("未延后、未删除的复习计划不应带有延后或软删除时间")
	}
}

// TestReviewPlanSchema_Defaults 验证默认值并确认模型字段可以被完整扫描。
func TestReviewPlanSchema_Defaults(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	// TIMESTAMPTZ 只保留微秒，毫秒对齐的值一定可以精确写入，
	// 因此先按毫秒截断再比较。
	nextReviewAt := time.Now().UTC().Truncate(time.Millisecond).Add(7 * 24 * time.Hour)

	var planID string

	err := pool.QueryRow(
		ctx,
		`
		INSERT INTO review_plans (
			user_id,
			knowledge_point_id,
			next_review_at
		)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		fixture.userID,
		fixture.pointID,
		nextReviewAt,
	).Scan(&planID)
	if err != nil {
		t.Fatalf("写入复习计划失败：%v", err)
	}

	var plan model.ReviewPlan

	err = pool.QueryRow(
		ctx,
		`
		SELECT
			id::text,
			user_id::text,
			knowledge_point_id::text,
			stage,
			status,
			next_review_at,
			snoozed_until,
			last_reviewed_at,
			created_from_learning_event_id::text,
			latest_trigger_learning_event_id::text,
			version,
			created_at,
			updated_at,
			deleted_at
		FROM review_plans
		WHERE id = $1
		`,
		planID,
	).Scan(
		&plan.ID,
		&plan.UserID,
		&plan.KnowledgePointID,
		&plan.Stage,
		&plan.Status,
		&plan.NextReviewAt,
		&plan.SnoozedUntil,
		&plan.LastReviewedAt,
		&plan.CreatedFromLearningEventID,
		&plan.LatestTriggerLearningEventID,
		&plan.Version,
		&plan.CreatedAt,
		&plan.UpdatedAt,
		&plan.DeletedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if plan.ID != planID {
		t.Fatal("读取到了错误的复习计划")
	}

	if plan.UserID != fixture.userID ||
		plan.KnowledgePointID != fixture.pointID {
		t.Fatalf(
			"复习计划的所有者或知识点不正确：user=%s point=%s",
			plan.UserID,
			plan.KnowledgePointID,
		)
	}

	if plan.Stage != model.ReviewPlanStageNeedsConsolidation {
		t.Fatalf("新计划阶段应为 S0，实际为 %d", plan.Stage)
	}

	if plan.Status != model.ReviewPlanStatusActive {
		t.Fatalf("新计划状态应为 active，实际为 %s", plan.Status)
	}

	if !plan.NextReviewAt.Equal(nextReviewAt) {
		t.Fatalf(
			"下一次复习时间不一致：期望 %s，实际 %s",
			nextReviewAt,
			plan.NextReviewAt,
		)
	}

	if plan.SnoozedUntil != nil ||
		plan.LastReviewedAt != nil ||
		plan.CreatedFromLearningEventID != nil ||
		plan.LatestTriggerLearningEventID != nil ||
		plan.DeletedAt != nil {
		t.Fatal("新计划的延后、结算、来源事件和软删除字段都应为空")
	}

	if plan.Version != 1 {
		t.Fatalf("新计划版本应为 1，实际为 %d", plan.Version)
	}

	if plan.CreatedAt.IsZero() || plan.UpdatedAt.IsZero() {
		t.Fatal("复习计划创建时间或更新时间没有生成")
	}

	if plan.UpdatedAt.Before(plan.CreatedAt) {
		t.Fatal("复习计划更新时间不能早于创建时间")
	}
}

// TestReviewPlanSchema_Constraints 验证阶段、状态、版本和时间字段约束。
func TestReviewPlanSchema_Constraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	now := time.Now().UTC()
	longAgo := now.Add(-2 * time.Hour)
	later := now.Add(time.Hour)

	tests := []struct {
		name string

		// userID 与 pointID 为空表示使用夹具数据；显式给出时覆盖写入参数。
		userID  *string
		pointID *string

		prepare func(row *reviewPlanRow)

		code       string
		constraint string
	}{
		{
			name:       "阶段小于 0",
			prepare:    func(row *reviewPlanRow) { row.stage = -1 },
			code:       "23514",
			constraint: "review_plans_stage_check",
		},
		{
			name:       "阶段大于 4",
			prepare:    func(row *reviewPlanRow) { row.stage = 5 },
			code:       "23514",
			constraint: "review_plans_stage_check",
		},
		{
			name:       "阶段为空",
			prepare:    func(row *reviewPlanRow) { row.stage = nil },
			code:       "23502",
			constraint: "",
		},
		{
			name:       "状态不在允许范围",
			prepare:    func(row *reviewPlanRow) { row.status = "archived" },
			code:       "23514",
			constraint: "review_plans_status_check",
		},
		{
			name:       "状态为空",
			prepare:    func(row *reviewPlanRow) { row.status = nil },
			code:       "23502",
			constraint: "",
		},
		{
			name:       "版本号小于 1",
			prepare:    func(row *reviewPlanRow) { row.version = 0 },
			code:       "23514",
			constraint: "review_plans_version_check",
		},
		{
			name:       "缺少下一次复习时间",
			prepare:    func(row *reviewPlanRow) { row.nextReviewAt = nil },
			code:       "23502",
			constraint: "",
		},
		{
			name:       "缺少用户",
			userID:     reviewPlanTestPointer(""),
			code:       "23502",
			constraint: "",
		},
		{
			name:       "缺少知识点",
			pointID:    reviewPlanTestPointer(""),
			code:       "23502",
			constraint: "",
		},
		{
			name:       "更新时间早于创建时间",
			prepare:    func(row *reviewPlanRow) { row.updatedAt = longAgo },
			code:       "23514",
			constraint: "review_plans_updated_at_check",
		},
		{
			name:       "结算时间早于创建时间",
			prepare:    func(row *reviewPlanRow) { row.lastReviewedAt = longAgo },
			code:       "23514",
			constraint: "review_plans_last_reviewed_at_check",
		},
		{
			name:       "结算时间晚于更新时间",
			prepare:    func(row *reviewPlanRow) { row.lastReviewedAt = later },
			code:       "23514",
			constraint: "review_plans_last_reviewed_at_check",
		},
		{
			name:       "延后时间早于创建时间",
			prepare:    func(row *reviewPlanRow) { row.snoozedUntil = longAgo },
			code:       "23514",
			constraint: "review_plans_snoozed_until_check",
		},
		{
			name:       "软删除时间早于创建时间",
			prepare:    func(row *reviewPlanRow) { row.deletedAt = longAgo },
			code:       "23514",
			constraint: "review_plans_deleted_at_check",
		},
		{
			name:       "软删除时间晚于更新时间",
			prepare:    func(row *reviewPlanRow) { row.deletedAt = later },
			code:       "23514",
			constraint: "review_plans_deleted_at_check",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			row := reviewPlanSchemaRow(now)
			if test.prepare != nil {
				test.prepare(&row)
			}

			assertKnowledgePointSchemaError(
				t,
				insertReviewPlanRowError(
					pool,
					reviewPlanTestIdentifier(test.userID, fixture.userID),
					reviewPlanTestIdentifier(test.pointID, fixture.pointID),
					row,
				),
				test.code,
				test.constraint,
			)
		})
	}
}

// TestReviewPlanSchema_ForeignKeys 验证指向不存在的数据时被拒绝。
func TestReviewPlanSchema_ForeignKeys(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	now := time.Now().UTC()
	missingUser := reviewPlanTestPointer(missingKnowledgePointUUID)
	missingPoint := reviewPlanTestPointer(missingKnowledgePointUUID)

	tests := []struct {
		name       string
		userID     *string
		pointID    *string
		prepare    func(row *reviewPlanRow)
		constraint string
	}{
		{
			name:       "用户不存在",
			userID:     missingUser,
			constraint: "review_plans_user_id_fkey",
		},
		{
			name:       "知识点不存在",
			pointID:    missingPoint,
			constraint: "review_plans_knowledge_point_id_fkey",
		},
		{
			name: "创建来源事件不存在",
			prepare: func(row *reviewPlanRow) {
				row.createdFrom = missingKnowledgePointUUID
			},
			constraint: "review_plans_created_from_learning_event_id_fkey",
		},
		{
			name: "最新触发事件不存在",
			prepare: func(row *reviewPlanRow) {
				row.latestTrigger = missingKnowledgePointUUID
			},
			constraint: "review_plans_latest_trigger_learning_event_id_fkey",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			row := reviewPlanSchemaRow(now)
			if test.prepare != nil {
				test.prepare(&row)
			}

			assertKnowledgePointSchemaError(
				t,
				insertReviewPlanRowError(
					pool,
					reviewPlanTestIdentifier(test.userID, fixture.userID),
					reviewPlanTestIdentifier(test.pointID, fixture.pointID),
					row,
				),
				"23503",
				test.constraint,
			)
		})
	}
}

// TestReviewPlanSchema_PartialUniqueIndex 验证一个用户与知识点只有一条未删除计划。
func TestReviewPlanSchema_PartialUniqueIndex(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("索引必须是带软删除条件的部分唯一索引", func(t *testing.T) {
		var definition string

		if err := pool.QueryRow(
			ctx,
			`
			SELECT indexdef
			FROM pg_indexes
			WHERE schemaname = current_schema()
				AND indexname = $1
			`,
			reviewPlanPartialUniqueIndex,
		).Scan(&definition); err != nil {
			t.Fatalf("读取部分唯一索引定义失败：%v", err)
		}

		for _, fragment := range []string{
			"UNIQUE INDEX",
			"deleted_at IS NULL",
			"user_id, knowledge_point_id",
		} {
			if !strings.Contains(definition, fragment) {
				t.Fatalf(
					"部分唯一索引定义缺少 %q：%s",
					fragment,
					definition,
				)
			}
		}
	})

	// 第一条计划故意是暂停状态：暂停只是不再提醒，仍占用唯一位置。
	pausedID := insertReviewPlanRow(t, pool, fixture.userID, fixture.pointID, reviewPlanRow{
		stage:        model.ReviewPlanStageShortTermStable,
		status:       model.ReviewPlanStatusPaused,
		nextReviewAt: now.Add(24 * time.Hour),
		version:      1,
		createdAt:    now,
		updatedAt:    now,
	})

	t.Run("暂停计划仍占用唯一位置", func(t *testing.T) {
		assertKnowledgePointSchemaError(
			t,
			insertReviewPlanRowError(
				pool,
				fixture.userID,
				fixture.pointID,
				reviewPlanSchemaRow(time.Now().UTC()),
			),
			"23505",
			reviewPlanPartialUniqueIndex,
		)
	})

	t.Run("软删除后可以重建并保留旧计划", func(t *testing.T) {
		if _, err := pool.Exec(
			ctx,
			`
			UPDATE review_plans
			SET deleted_at = NOW(),
				updated_at = NOW()
			WHERE id = $1
			`,
			pausedID,
		); err != nil {
			t.Fatalf("软删除复习计划失败：%v", err)
		}

		newPlanID := insertReviewPlanRow(
			t,
			pool,
			fixture.userID,
			fixture.pointID,
			reviewPlanSchemaRow(time.Now().UTC()),
		)

		if newPlanID == pausedID {
			t.Fatal("软删除后重建必须创建新计划，不能复用旧计划")
		}

		var liveCount, deletedCount int

		if err := pool.QueryRow(
			ctx,
			`
			SELECT
				COUNT(*) FILTER (WHERE deleted_at IS NULL),
				COUNT(*) FILTER (WHERE deleted_at IS NOT NULL)
			FROM review_plans
			WHERE user_id = $1
				AND knowledge_point_id = $2
			`,
			fixture.userID,
			fixture.pointID,
		).Scan(&liveCount, &deletedCount); err != nil {
			t.Fatal(err)
		}

		if liveCount != 1 || deletedCount != 1 {
			t.Fatalf(
				"软删除后应保留旧计划并只有一条有效计划：未删除 %d 条，已删除 %d 条",
				liveCount,
				deletedCount,
			)
		}
	})

	t.Run("同一用户其他知识点不受影响", func(t *testing.T) {
		otherPointID := createKnowledgePointInScope(
			t,
			pool,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageMiddle,
		)

		insertReviewPlanRow(
			t,
			pool,
			fixture.userID,
			otherPointID,
			reviewPlanSchemaRow(time.Now().UTC()),
		)
	})

	t.Run("其他用户同一知识点不受影响", func(t *testing.T) {
		otherUserID := createReviewPlanSchemaUser(t, pool)

		insertReviewPlanRow(
			t,
			pool,
			otherUserID,
			fixture.pointID,
			reviewPlanSchemaRow(time.Now().UTC()),
		)
	})
}

// TestReviewPlanSchema_DeletePolicy 验证三种外键的删除策略。
func TestReviewPlanSchema_DeletePolicy(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	t.Run("知识点被引用时不允许物理删除", func(t *testing.T) {
		fixture := createReviewPlanSchemaFixture(t, pool)
		planID := insertReviewPlanRow(
			t,
			pool,
			fixture.userID,
			fixture.pointID,
			reviewPlanSchemaRow(time.Now().UTC()),
		)

		_, err := pool.Exec(
			ctx,
			"DELETE FROM knowledge_points WHERE id = $1",
			fixture.pointID,
		)

		// ON DELETE RESTRICT 立即拒绝，数据库报的是 restrict_violation（23001），
		// 而不是引用不存在数据时的 foreign_key_violation（23503）。
		assertKnowledgePointSchemaError(
			t,
			err,
			"23001",
			"review_plans_knowledge_point_id_fkey",
		)

		requireReviewPlanExists(t, pool, planID, true)
	})

	t.Run("来源事件被删除时计划保留", func(t *testing.T) {
		fixture := createReviewPlanSchemaFixture(t, pool)

		eventID := insertLegacyLearningEvent(
			t,
			pool,
			fixture.userID,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
			"删除策略验证知识点",
			nil,
		)

		row := reviewPlanSchemaRow(time.Now().UTC())
		row.createdFrom = eventID
		row.latestTrigger = eventID

		planID := insertReviewPlanRow(
			t,
			pool,
			fixture.userID,
			fixture.pointID,
			row,
		)

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM learning_events WHERE id = $1",
			eventID,
		); err != nil {
			t.Fatalf("删除学习事件失败：%v", err)
		}

		var createdFrom, latestTrigger *string

		if err := pool.QueryRow(
			ctx,
			`
			SELECT
				created_from_learning_event_id::text,
				latest_trigger_learning_event_id::text
			FROM review_plans
			WHERE id = $1
			`,
			planID,
		).Scan(&createdFrom, &latestTrigger); err != nil {
			t.Fatalf("读取复习计划的来源事件失败：%v", err)
		}

		if createdFrom != nil || latestTrigger != nil {
			t.Fatal("来源事件删除后计划只应失去溯源指针")
		}

		requireReviewPlanExists(t, pool, planID, true)
	})

	t.Run("用户被删除时计划一并清理", func(t *testing.T) {
		fixture := createReviewPlanSchemaFixture(t, pool)
		planID := insertReviewPlanRow(
			t,
			pool,
			fixture.userID,
			fixture.pointID,
			reviewPlanSchemaRow(time.Now().UTC()),
		)

		// 会话同样以 RESTRICT 引用用户，先删会话再删用户。
		if _, err := pool.Exec(
			ctx,
			"DELETE FROM conversations WHERE user_id = $1",
			fixture.userID,
		); err != nil {
			t.Fatalf("删除会话失败：%v", err)
		}

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM users WHERE id = $1",
			fixture.userID,
		); err != nil {
			t.Fatalf("删除用户失败：%v", err)
		}

		requireReviewPlanExists(t, pool, planID, false)
	})
}

// TestReviewPlanSchema_TimeFields 验证时间字段的存储语义。
func TestReviewPlanSchema_TimeFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()

	// 带偏移的时间必须原样保存为同一个绝对时刻；TIMESTAMPTZ 只保留微秒，
	// 毫秒对齐的值一定可以精确写入，因此先按毫秒截断。
	zone := time.FixedZone("UTC+8", 8*60*60)
	now := time.Now().Truncate(time.Millisecond)
	createdAt := now.UTC()
	nextReviewAt := now.In(zone).Add(30 * 24 * time.Hour)
	snoozedUntil := now.UTC().Add(24 * time.Hour)

	row := reviewPlanSchemaRow(createdAt)
	row.nextReviewAt = nextReviewAt
	row.snoozedUntil = snoozedUntil

	planID := insertReviewPlanRow(t, pool, fixture.userID, fixture.pointID, row)

	var (
		stored         time.Time
		storedSnoozed  *time.Time
		storedCreated  time.Time
		storedUpdated  time.Time
		storedNextNull bool
	)

	if err := pool.QueryRow(
		ctx,
		`
		SELECT
			next_review_at,
			snoozed_until,
			created_at,
			updated_at,
			next_review_at IS NULL
		FROM review_plans
		WHERE id = $1
		`,
		planID,
	).Scan(
		&stored,
		&storedSnoozed,
		&storedCreated,
		&storedUpdated,
		&storedNextNull,
	); err != nil {
		t.Fatalf("读取复习计划时间字段失败：%v", err)
	}

	if storedNextNull {
		t.Fatal("下一次复习时间不允许为空")
	}

	if !stored.Equal(nextReviewAt) {
		t.Fatalf(
			"下一次复习时间跨时区读写不一致：期望 %s，实际 %s",
			nextReviewAt,
			stored,
		)
	}

	if !stored.Equal(nextReviewAt.UTC()) {
		t.Fatalf("下一次复习时间应保存为同一个绝对时刻：%s", stored)
	}

	if storedSnoozed == nil || !storedSnoozed.Equal(snoozedUntil) {
		t.Fatalf("延后时间读写不一致：%v", storedSnoozed)
	}

	if !storedCreated.Equal(createdAt) || !storedUpdated.Equal(createdAt) {
		t.Fatalf(
			"创建时间与更新时间应原样保存：created=%s updated=%s",
			storedCreated,
			storedUpdated,
		)
	}

	// 结算时间写入后 updated_at 必须一起推进，否则会被约束挡住。
	if _, err := pool.Exec(
		ctx,
		`
		UPDATE review_plans
		SET last_reviewed_at = NOW(),
			updated_at = NOW(),
			version = version + 1
		WHERE id = $1
		`,
		planID,
	); err != nil {
		t.Fatalf("写入结算时间失败：%v", err)
	}

	var (
		lastReviewedAt time.Time
		updatedAt      time.Time
		version        int
	)

	if err := pool.QueryRow(
		ctx,
		`
		SELECT last_reviewed_at, updated_at, version
		FROM review_plans
		WHERE id = $1
		`,
		planID,
	).Scan(&lastReviewedAt, &updatedAt, &version); err != nil {
		t.Fatal(err)
	}

	if lastReviewedAt.Before(storedCreated) || lastReviewedAt.After(updatedAt) {
		t.Fatalf(
			"结算时间必须落在创建时间与更新时间之间：created=%s reviewed=%s updated=%s",
			storedCreated,
			lastReviewedAt,
			updatedAt,
		)
	}

	if version != 2 {
		t.Fatalf("推进一次之后版本应为 2，实际为 %d", version)
	}
}

// TestReviewPlanSchema_StaticInvariantsOnly 验证数据库不代替业务层实现周期规则。
func TestReviewPlanSchema_StaticInvariantsOnly(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	now := time.Now().UTC()

	// 阶段与下一次复习时间的组合、暂停计划带着过期的下一次复习时间，都属于
	// 业务层判断的范围：数据库不知道 S4 该是 120 天，也不知道暂停久了要不要
	// 自动恢复，因此必须接受这些写入。
	row := reviewPlanSchemaRow(now)
	row.stage = model.ReviewPlanStageLongTermStable
	row.status = model.ReviewPlanStatusPaused
	row.nextReviewAt = now.Add(-365 * 24 * time.Hour)

	insertReviewPlanRow(t, pool, fixture.userID, fixture.pointID, row)

	// 延后时间早于下一次复习时间同样不是数据库该拦的组合：延后永远只写
	// snoozed_until，原始到期时间保持不变。
	snoozedPointID := createKnowledgePointInScope(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStagePrimary,
	)

	snoozed := reviewPlanSchemaRow(now)
	snoozed.nextReviewAt = now.Add(30 * 24 * time.Hour)
	snoozed.snoozedUntil = now.Add(24 * time.Hour)

	insertReviewPlanRow(t, pool, fixture.userID, snoozedPointID, snoozed)
}

// reviewPlanRow 描述一次直接写入 review_plans 的参数。
//
// 字段类型为 any：nil 表示写入 NULL，用来覆盖非空约束；其余列由调用方显式
// 给出，测试可以只覆盖自己要验证的那一列。
type reviewPlanRow struct {
	stage          any
	status         any
	nextReviewAt   any
	snoozedUntil   any
	lastReviewedAt any
	createdFrom    any
	latestTrigger  any
	version        any
	createdAt      any
	updatedAt      any
	deletedAt      any
}

// reviewPlanSchemaRow 返回一条满足全部约束的计划写入参数。
func reviewPlanSchemaRow(now time.Time) reviewPlanRow {
	return reviewPlanRow{
		stage:        model.ReviewPlanStageInitialMastery,
		status:       model.ReviewPlanStatusActive,
		nextReviewAt: now.Add(7 * 24 * time.Hour),
		version:      1,
		createdAt:    now,
		updatedAt:    now,
	}
}

// reviewPlanTestPointer 返回测试覆盖值的指针。
func reviewPlanTestPointer(value string) *string {
	return &value
}

// reviewPlanTestIdentifier 在覆盖值存在时使用覆盖值，否则使用夹具编号。
func reviewPlanTestIdentifier(override *string, fallback string) string {
	if override == nil {
		return fallback
	}

	return *override
}

// insertReviewPlanRow 直接写入一条复习计划并返回编号。
func insertReviewPlanRow(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	pointID string,
	row reviewPlanRow,
) string {
	t.Helper()

	var planID string

	statement, args := reviewPlanInsertStatement(userID, pointID, row)

	if err := pool.QueryRow(
		context.Background(),
		statement+"\nRETURNING id::text",
		args...,
	).Scan(&planID); err != nil {
		t.Fatalf("写入复习计划失败：%v", err)
	}

	t.Cleanup(func() {
		cleanupReviewPlanSchemaPlan(t, pool, planID)
	})

	return planID
}

// insertReviewPlanRowError 直接写入一条复习计划并返回数据库错误。
func insertReviewPlanRowError(
	pool *pgxpool.Pool,
	userID string,
	pointID string,
	row reviewPlanRow,
) error {
	statement, args := reviewPlanInsertStatement(userID, pointID, row)

	_, err := pool.Exec(context.Background(), statement, args...)

	return err
}

// reviewPlanInsertStatement 生成显式列出全部列的插入语句。
func reviewPlanInsertStatement(
	userID string,
	pointID string,
	row reviewPlanRow,
) (string, []any) {
	const statement = `
		INSERT INTO review_plans (
			user_id,
			knowledge_point_id,
			stage,
			status,
			next_review_at,
			snoozed_until,
			last_reviewed_at,
			created_from_learning_event_id,
			latest_trigger_learning_event_id,
			version,
			created_at,
			updated_at,
			deleted_at
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			$3,
			$4,
			$5,
			$6,
			$7,
			$8::uuid,
			$9::uuid,
			$10,
			$11,
			$12,
			$13
		)`

	args := []any{
		reviewPlanUUIDOrNil(userID),
		reviewPlanUUIDOrNil(pointID),
		row.stage,
		row.status,
		row.nextReviewAt,
		row.snoozedUntil,
		row.lastReviewedAt,
		row.createdFrom,
		row.latestTrigger,
		row.version,
		row.createdAt,
		row.updatedAt,
		row.deletedAt,
	}

	return statement, args
}

// reviewPlanUUIDOrNil 把空字符串当作 NULL，方便测试非空约束。
func reviewPlanUUIDOrNil(value string) any {
	if value == "" {
		return nil
	}

	return value
}

// requireReviewPlanExists 断言复习计划是否存在。
func requireReviewPlanExists(
	t *testing.T,
	pool *pgxpool.Pool,
	planID string,
	expected bool,
) {
	t.Helper()

	var count int

	if err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM review_plans WHERE id = $1",
		planID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatal("复习计划应该存在，但已被删除")
	}

	if !expected && count != 0 {
		t.Fatal("复习计划应该已被删除，但仍然存在")
	}
}

// assertReviewPlanTableExists 断言 review_plans 在独立 schema 中的存在状态。
func assertReviewPlanTableExists(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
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
			AND table_name = 'review_plans'
		`,
		reviewPlanUpDownUpSchema,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatal("Up 之后 review_plans 不存在")
	}

	if !expected && count != 0 {
		t.Fatal("Down 之后 review_plans 仍然存在")
	}
}

// readReviewPlanMigrationStatements 从迁移文件中读出 Up 和 Down 语句。
func readReviewPlanMigrationStatements(t *testing.T) (string, string) {
	t.Helper()

	migration, err := os.ReadFile(reviewPlanMigrationPath)
	if err != nil {
		t.Fatalf("读取复习计划迁移失败：%v", err)
	}

	const (
		upMarker   = "-- +goose Up"
		downMarker = "-- +goose Down"
	)

	source := string(migration)
	upIndex := strings.Index(source, upMarker)
	downIndex := strings.Index(source, downMarker)

	if upIndex < 0 || downIndex <= upIndex {
		t.Fatal("复习计划迁移缺少 goose Up/Down 标记")
	}

	up := strings.TrimSpace(source[upIndex+len(upMarker) : downIndex])
	down := strings.TrimSpace(source[downIndex+len(downMarker):])

	if up == "" || down == "" {
		t.Fatal("复习计划迁移的 Up 或 Down 语句为空")
	}

	return up, down
}

// createReviewPlanSchemaFixture 创建一条计划需要的用户和知识点。
//
// 先建知识点、后建用户：t.Cleanup 逆序执行，计划清理先跑，随后才轮到知识点
// 清理。顺序反了会让 RESTRICT 外键在清理阶段报错。
func createReviewPlanSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) reviewPlanSchemaFixture {
	t.Helper()

	pointID := createKnowledgePointInScope(
		t,
		pool,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
	)
	userID := createReviewPlanSchemaUser(t, pool)

	return reviewPlanSchemaFixture{
		userID:  userID,
		pointID: pointID,
	}
}

// createReviewPlanSchemaUser 创建一个测试用户并登记计划清理。
func createReviewPlanSchemaUser(
	t *testing.T,
	pool *pgxpool.Pool,
) string {
	t.Helper()

	conversation := createAIConversationSchemaFixture(t, pool)

	// 用户清理由会话夹具登记，这里补上按用户的计划清理：计划指向知识点的
	// 外键是 RESTRICT，必须先于知识点清理执行。
	t.Cleanup(func() {
		cleanupReviewPlanSchemaUser(t, pool, conversation.userID)
	})

	return conversation.userID
}

// cleanupReviewPlanSchemaUser 删除某个用户的全部测试计划。
func cleanupReviewPlanSchemaUser(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"DELETE FROM review_plans WHERE user_id = $1",
		userID,
	); err != nil {
		t.Errorf("清理用户复习计划失败：%v", err)
	}
}

// cleanupReviewPlanSchemaPlan 删除一条测试计划。
func cleanupReviewPlanSchemaPlan(
	t *testing.T,
	pool *pgxpool.Pool,
	planID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"DELETE FROM review_plans WHERE id = $1",
		planID,
	); err != nil {
		t.Errorf("清理复习计划失败：%v", err)
	}
}

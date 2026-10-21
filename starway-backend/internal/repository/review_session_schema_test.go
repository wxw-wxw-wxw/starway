package repository

import (
	"context"       // 提供数据库操作和并发测试的上下文。
	"encoding/json" // 比较隐藏评分规则的原文。
	"errors"        // 判断数据库返回的约束错误。
	"os"            // 读取迁移文件验证 Up/Down 语句。
	"path/filepath" // 按迁移文件名拼出完整路径。
	"sort"          // 按时间戳顺序排列迁移文件。
	"strings"       // 定位 goose 标记并检查索引定义。
	"sync"          // 并发验证一个学生最多一场未结束复习。
	"testing"       // 提供 Go 单元测试和子测试能力。
	"time"          // 构造时间字段测试数据。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务。
	"github.com/jackc/pgx/v5/pgconn"  // 检查 PostgreSQL 返回的约束名称。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的复习会话和题目模型。
)

const (
	reviewSessionMigrationPath = "../../migrations/20260915000000_create_review_sessions.sql"

	// reviewSessionUserOpenIndex 是"一个学生最多一场未结束复习"的部分唯一
	// 索引名，重复写入时会作为约束名返回。
	reviewSessionUserOpenIndex = "review_sessions_user_open_key"

	// reviewItemOrdinalIndex 是同一场复习内题号唯一的索引名。
	reviewItemOrdinalIndex = "review_items_session_ordinal_key"

	// reviewSessionConversationIndex 是一场复习独占一个会话的索引名。
	reviewSessionConversationIndex = "review_sessions_conversation_key"
)

type reviewSessionSchemaFixture struct {
	userID string

	pointID string

	planID string

	conversationID string
}

// TestReviewSessionSchema_MigrationUpDownUp 验证迁移可以反复升降级。
//
// 与只新建表的复习计划迁移不同，这次迁移会给已有的 conversations 增列，
// 空 schema 放不下这条语句，因此在事务里直接对真实 schema 执行 Down/Up，
// 结束时整体回滚，数据库状态不变。
func TestReviewSessionSchema_MigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	ctx := context.Background()

	migrations := readReviewSessionMigrationStatements(t)

	target := migrations[0]

	// 回滚顺序与 goose 相反：复习会话迁移之后的迁移可能引用复习表（复习运行
	// 的外键就指向 review_sessions 和 review_items），必须先回滚它们。
	laterDowns := make([]string, 0, len(migrations)-1)
	laterUps := make([]string, 0, len(migrations)-1)

	for _, migration := range migrations[1:] {
		laterDowns = append([]string{migration.down}, laterDowns...)
		laterUps = append(laterUps, migration.up)
	}

	rollback := append(append([]string{}, laterDowns...), target.down)
	reapply := append([]string{target.up}, laterUps...)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	apply := func(step string, statements ...string) {
		t.Helper()

		for _, statement := range statements {
			// 迁移文件包含多条语句，必须使用简单查询协议。
			if _, err := tx.Exec(
				ctx,
				statement,
				pgx.QueryExecModeSimpleProtocol,
			); err != nil {
				t.Fatalf("%s 执行失败：%v", step, err)
			}
		}
	}

	apply("Down", rollback...)
	assertReviewSessionTableExists(t, ctx, tx, "review_sessions", false)
	assertReviewSessionTableExists(t, ctx, tx, "review_items", false)
	assertConversationTypeColumnExists(t, ctx, tx, false)

	apply("首次 Up", reapply...)
	assertReviewSessionTableExists(t, ctx, tx, "review_sessions", true)
	assertReviewSessionTableExists(t, ctx, tx, "review_items", true)
	assertConversationTypeColumnExists(t, ctx, tx, true)

	// 重新 Up 建出的表必须可写，且默认值仍然生效。
	var (
		sessionID    string
		status       string
		result       *string
		resultSource *string
		itemCount    int
		finishedAt   *time.Time
		version      int
	)

	err = tx.QueryRow(
		ctx,
		`
		INSERT INTO review_sessions (
			user_id,
			review_plan_id,
			conversation_id,
			start_stage
		)
		VALUES ($1, $2, $3, $4)
		RETURNING
			id::text,
			status,
			result,
			result_source,
			item_count,
			finished_at,
			version
		`,
		fixture.userID,
		fixture.planID,
		fixture.conversationID,
		model.ReviewPlanStageNeedsConsolidation,
	).Scan(
		&sessionID,
		&status,
		&result,
		&resultSource,
		&itemCount,
		&finishedAt,
		&version,
	)
	if err != nil {
		t.Fatalf("再次 Up 之后写入复习会话失败：%v", err)
	}

	if sessionID == "" {
		t.Fatal("再次 Up 之后复习会话编号没有生成")
	}

	if status != model.ReviewSessionStatusPending ||
		version != 1 ||
		itemCount != 0 {
		t.Fatalf(
			"再次 Up 之后复习会话默认值不正确：status=%s version=%d item_count=%d",
			status,
			version,
			itemCount,
		)
	}

	if result != nil || resultSource != nil || finishedAt != nil {
		t.Fatal("未结束的复习会话不应带有结论或结束时间")
	}

	apply("再次 Down", rollback...)
	apply("再次 Up", reapply...)
	assertReviewSessionTableExists(t, ctx, tx, "review_sessions", true)
	assertReviewSessionTableExists(t, ctx, tx, "review_items", true)
	assertConversationTypeColumnExists(t, ctx, tx, true)
}

// TestReviewSessionSchema_Defaults 验证默认值并确认模型字段可以被完整扫描。
func TestReviewSessionSchema_Defaults(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	ctx := context.Background()
	// TIMESTAMPTZ 只保留微秒，毫秒对齐的值一定可以精确写入。
	now := time.Now().UTC().Truncate(time.Millisecond)

	sessionID := insertReviewSessionRow(
		t,
		pool,
		fixture.userID,
		fixture.planID,
		fixture.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageShortTermStable),
	)

	var session model.ReviewSession

	err := pool.QueryRow(
		ctx,
		`
		SELECT
			id::text,
			user_id::text,
			review_plan_id::text,
			conversation_id::text,
			start_stage,
			status,
			result,
			result_source,
			confidence,
			item_count,
			finished_at,
			version,
			created_at,
			updated_at,
			deleted_at
		FROM review_sessions
		WHERE id = $1
		`,
		sessionID,
	).Scan(
		&session.ID,
		&session.UserID,
		&session.ReviewPlanID,
		&session.ConversationID,
		&session.StartStage,
		&session.Status,
		&session.Result,
		&session.ResultSource,
		&session.Confidence,
		&session.ItemCount,
		&session.FinishedAt,
		&session.Version,
		&session.CreatedAt,
		&session.UpdatedAt,
		&session.DeletedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if session.ID != sessionID ||
		session.UserID != fixture.userID ||
		session.ReviewPlanID != fixture.planID ||
		session.ConversationID != fixture.conversationID {
		t.Fatal("复习会话的所有者、计划或会话指针不正确")
	}

	if session.StartStage != model.ReviewPlanStageShortTermStable {
		t.Fatalf("开始阶段应为 S2，实际为 %d", session.StartStage)
	}

	if session.Status != model.ReviewSessionStatusPending {
		t.Fatalf("新会话状态应为 pending，实际为 %s", session.Status)
	}

	if session.Result != nil ||
		session.ResultSource != nil ||
		session.Confidence != nil ||
		session.FinishedAt != nil ||
		session.DeletedAt != nil {
		t.Fatal("新会话的结论、置信度、结束时间和软删除时间都应为空")
	}

	if session.ItemCount != 0 || session.Version != 1 {
		t.Fatalf(
			"新会话题数应为 0、版本应为 1，实际 item_count=%d version=%d",
			session.ItemCount,
			session.Version,
		)
	}

	if !session.CreatedAt.Equal(now) || !session.UpdatedAt.Equal(now) {
		t.Fatalf(
			"复习会话时间应原样保存：created=%s updated=%s",
			session.CreatedAt,
			session.UpdatedAt,
		)
	}

	// 复习会话必须落在 review 类型上，普通主线会话仍然是 main。
	var conversationType string

	if err := pool.QueryRow(
		ctx,
		"SELECT conversation_type FROM conversations WHERE id = $1",
		fixture.conversationID,
	).Scan(&conversationType); err != nil {
		t.Fatalf("读取复习会话类型失败：%v", err)
	}

	if conversationType != model.ConversationTypeReview {
		t.Fatalf("复习会话类型应为 review，实际为 %q", conversationType)
	}

	questionMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"第一题：解释匀变速直线运动的加速度。",
		model.MessageStatusCompleted,
	)
	answerMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleUser,
		"加速度是速度的变化率。",
		model.MessageStatusCompleted,
	)

	itemID := insertReviewItemRow(t, pool, sessionID, reviewItemRow{
		ordinal:           1,
		difficulty:        model.ReviewItemDifficultyMedium,
		status:            model.ReviewItemStatusAwaitingAnswer,
		questionMessageID: questionMessageID,
		answerMessageID:   answerMessageID,
		questionSnapshot:  "第一题：解释匀变速直线运动的加速度。",
		standardAnswer:    "加速度是速度随时间的变化率。",
		gradingRules:      `{"dimensions":["定义","方向"]}`,
		hintCount:         0,
		version:           1,
		createdAt:         now,
		updatedAt:         now,
	})

	var item model.ReviewItem

	err = pool.QueryRow(
		ctx,
		`
		SELECT
			id::text,
			review_session_id::text,
			ordinal,
			difficulty,
			status,
			question_message_id::text,
			answer_message_id::text,
			feedback_message_id::text,
			question_snapshot,
			standard_answer,
			grading_rules,
			evaluation_result,
			evaluation_confidence,
			evaluation_reason,
			self_assessment,
			hint_count,
			version,
			created_at,
			updated_at
		FROM review_items
		WHERE id = $1
		`,
		itemID,
	).Scan(
		&item.ID,
		&item.ReviewSessionID,
		&item.Ordinal,
		&item.Difficulty,
		&item.Status,
		&item.QuestionMessageID,
		&item.AnswerMessageID,
		&item.FeedbackMessageID,
		&item.QuestionSnapshot,
		&item.StandardAnswer,
		&item.GradingRules,
		&item.EvaluationResult,
		&item.EvaluationConfidence,
		&item.EvaluationReason,
		&item.SelfAssessment,
		&item.HintCount,
		&item.Version,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if item.ID != itemID || item.ReviewSessionID != sessionID {
		t.Fatal("复习题目没有关联到正确的复习会话")
	}

	if item.Ordinal != 1 ||
		item.Difficulty != model.ReviewItemDifficultyMedium ||
		item.Status != model.ReviewItemStatusAwaitingAnswer {
		t.Fatalf(
			"复习题目基础字段不正确：ordinal=%d difficulty=%s status=%s",
			item.Ordinal,
			item.Difficulty,
			item.Status,
		)
	}

	if item.QuestionMessageID == nil ||
		*item.QuestionMessageID != questionMessageID ||
		item.AnswerMessageID == nil ||
		*item.AnswerMessageID != answerMessageID {
		t.Fatal("复习题目没有指向正确的题目和答案消息")
	}

	if item.FeedbackMessageID != nil {
		t.Fatal("尚未评价的题目不应带有反馈消息")
	}

	if item.StandardAnswer == nil ||
		*item.StandardAnswer != "加速度是速度随时间的变化率。" {
		t.Fatal("隐藏标准答案没有正确保存")
	}

	if !jsonEqual(item.GradingRules, `{"dimensions":["定义","方向"]}`) {
		t.Fatalf("隐藏评分规则没有原样保存：%s", string(item.GradingRules))
	}

	if item.EvaluationResult != nil ||
		item.EvaluationConfidence != nil ||
		item.EvaluationReason != nil ||
		item.SelfAssessment != nil {
		t.Fatal("未评价的题目不应带有评价结果、理由或自评")
	}

	if item.HintCount != 0 || item.Version != 1 {
		t.Fatalf(
			"新题目提示次数应为 0、版本应为 1，实际 hint_count=%d version=%d",
			item.HintCount,
			item.Version,
		)
	}
}

// TestReviewSessionSchema_SessionConstraints 验证会话状态、结论和时间约束。
func TestReviewSessionSchema_SessionConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	now := time.Now().UTC()
	longAgo := now.Add(-2 * time.Hour)
	later := now.Add(time.Hour)

	tests := []struct {
		name string

		prepare func(row *reviewSessionRow)

		code       string
		constraint string
	}{
		{
			name:       "开始阶段小于 0",
			prepare:    func(row *reviewSessionRow) { row.startStage = -1 },
			code:       "23514",
			constraint: "review_sessions_start_stage_check",
		},
		{
			name:       "开始阶段大于 4",
			prepare:    func(row *reviewSessionRow) { row.startStage = 5 },
			code:       "23514",
			constraint: "review_sessions_start_stage_check",
		},
		{
			name:       "状态不在允许范围",
			prepare:    func(row *reviewSessionRow) { row.status = "running" },
			code:       "23514",
			constraint: "review_sessions_status_check",
		},
		{
			name:       "状态为空",
			prepare:    func(row *reviewSessionRow) { row.status = nil },
			code:       "23502",
			constraint: "",
		},
		{
			name:       "结论不在允许范围",
			prepare:    func(row *reviewSessionRow) { row.result = "excellent" },
			code:       "23514",
			constraint: "review_sessions_result_check",
		},
		{
			name: "结论来源不在允许范围",
			prepare: func(row *reviewSessionRow) {
				row.result = model.ReviewOutcomePassed
				row.resultSource = "teacher"
			},
			code:       "23514",
			constraint: "review_sessions_result_source_check",
		},
		{
			name: "有结论但没有来源",
			prepare: func(row *reviewSessionRow) {
				row.result = model.ReviewOutcomePassed
			},
			code:       "23514",
			constraint: "review_sessions_result_pair_check",
		},
		{
			name: "有来源但没有结论",
			prepare: func(row *reviewSessionRow) {
				row.resultSource = model.ReviewSessionResultSourceModel
			},
			code:       "23514",
			constraint: "review_sessions_result_pair_check",
		},
		{
			name: "置信度低于最小值",
			prepare: func(row *reviewSessionRow) {
				row.confidence = -0.01
			},
			code:       "23514",
			constraint: "review_sessions_confidence_check",
		},
		{
			name: "置信度高于最大值",
			prepare: func(row *reviewSessionRow) {
				row.confidence = 1.01
			},
			code:       "23514",
			constraint: "review_sessions_confidence_check",
		},
		{
			name: "题数超过上限",
			prepare: func(row *reviewSessionRow) {
				row.itemCount = 4
			},
			code:       "23514",
			constraint: "review_sessions_item_count_check",
		},
		{
			name: "题数为负数",
			prepare: func(row *reviewSessionRow) {
				row.itemCount = -1
			},
			code:       "23514",
			constraint: "review_sessions_item_count_check",
		},
		{
			name:       "版本号小于 1",
			prepare:    func(row *reviewSessionRow) { row.version = 0 },
			code:       "23514",
			constraint: "review_sessions_version_check",
		},
		{
			name: "结束时间早于创建时间",
			prepare: func(row *reviewSessionRow) {
				row.finishedAt = longAgo
			},
			code:       "23514",
			constraint: "review_sessions_finished_at_check",
		},
		{
			name: "结束时间晚于更新时间",
			prepare: func(row *reviewSessionRow) {
				row.finishedAt = later
			},
			code:       "23514",
			constraint: "review_sessions_finished_at_check",
		},
		{
			name:       "更新时间早于创建时间",
			prepare:    func(row *reviewSessionRow) { row.updatedAt = longAgo },
			code:       "23514",
			constraint: "review_sessions_updated_at_check",
		},
		{
			name:       "软删除时间早于创建时间",
			prepare:    func(row *reviewSessionRow) { row.deletedAt = longAgo },
			code:       "23514",
			constraint: "review_sessions_deleted_at_check",
		},
		{
			name:       "软删除时间晚于更新时间",
			prepare:    func(row *reviewSessionRow) { row.deletedAt = later },
			code:       "23514",
			constraint: "review_sessions_deleted_at_check",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			row := reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation)

			if test.prepare != nil {
				test.prepare(&row)
			}

			// 每次尝试都用新的空会话，避免"一个学生一场未结束复习"的唯一
			// 索引先于本次要验证的约束报错。
			conversationID := createReviewConversationRecord(
				t,
				pool,
				fixture.userID,
			)

			assertReviewSessionSchemaError(
				t,
				insertReviewSessionError(
					pool,
					fixture.userID,
					fixture.planID,
					conversationID,
					row,
				),
				test.code,
				test.constraint,
			)
		})
	}
}

// TestReviewSessionSchema_ItemConstraints 验证题号、难度、状态和隐藏字段约束。
func TestReviewSessionSchema_ItemConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	now := time.Now().UTC().Truncate(time.Millisecond)
	sessionID := insertReviewSessionRow(
		t,
		pool,
		fixture.userID,
		fixture.planID,
		fixture.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	tests := []struct {
		name string

		prepare func(row *reviewItemRow)

		code       string
		constraint string
	}{
		{
			name:       "题号为 0",
			prepare:    func(row *reviewItemRow) { row.ordinal = 0 },
			code:       "23514",
			constraint: "review_items_ordinal_check",
		},
		{
			name:       "题号超过上限",
			prepare:    func(row *reviewItemRow) { row.ordinal = 4 },
			code:       "23514",
			constraint: "review_items_ordinal_check",
		},
		{
			name:       "难度不在允许范围",
			prepare:    func(row *reviewItemRow) { row.difficulty = "expert" },
			code:       "23514",
			constraint: "review_items_difficulty_check",
		},
		{
			name:       "状态不在允许范围",
			prepare:    func(row *reviewItemRow) { row.status = "grading" },
			code:       "23514",
			constraint: "review_items_status_check",
		},
		{
			name: "状态为空",
			prepare: func(row *reviewItemRow) {
				row.status = nil
			},
			code:       "23502",
			constraint: "",
		},
		{
			name: "空白题目快照",
			prepare: func(row *reviewItemRow) {
				row.questionSnapshot = "   "
			},
			code:       "23514",
			constraint: "review_items_question_snapshot_check",
		},
		{
			name: "空白标准答案",
			prepare: func(row *reviewItemRow) {
				row.standardAnswer = "   "
			},
			code:       "23514",
			constraint: "review_items_standard_answer_check",
		},
		{
			name: "评分规则不是对象",
			prepare: func(row *reviewItemRow) {
				row.gradingRules = `["step"]`
			},
			code:       "23514",
			constraint: "review_items_grading_rules_check",
		},
		{
			name: "评价结果不在允许范围",
			prepare: func(row *reviewItemRow) {
				row.evaluationResult = "excellent"
			},
			code:       "23514",
			constraint: "review_items_evaluation_result_check",
		},
		{
			name: "评价置信度高于最大值",
			prepare: func(row *reviewItemRow) {
				row.evaluationConfidence = 1.01
			},
			code:       "23514",
			constraint: "review_items_evaluation_confidence_check",
		},
		{
			name: "空白评价理由",
			prepare: func(row *reviewItemRow) {
				row.evaluationReason = "  "
			},
			code:       "23514",
			constraint: "review_items_evaluation_reason_check",
		},
		{
			name: "自评不在允许范围",
			prepare: func(row *reviewItemRow) {
				row.selfAssessment = "guessing"
			},
			code:       "23514",
			constraint: "review_items_self_assessment_check",
		},
		{
			name: "提示次数为负数",
			prepare: func(row *reviewItemRow) {
				row.hintCount = -1
			},
			code:       "23514",
			constraint: "review_items_hint_count_check",
		},
		{
			name:       "版本号小于 1",
			prepare:    func(row *reviewItemRow) { row.version = 0 },
			code:       "23514",
			constraint: "review_items_version_check",
		},
		{
			name: "更新时间早于创建时间",
			prepare: func(row *reviewItemRow) {
				row.updatedAt = now.Add(-time.Hour)
			},
			code:       "23514",
			constraint: "review_items_updated_at_check",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			row := reviewItemSchemaRow(now)
			if test.prepare != nil {
				test.prepare(&row)
			}

			assertReviewSessionSchemaError(
				t,
				insertReviewItemError(pool, sessionID, row),
				test.code,
				test.constraint,
			)
		})
	}
}

// TestReviewSessionSchema_ItemOrdinalUnique 验证同一场复习内题号唯一。
func TestReviewSessionSchema_ItemOrdinalUnique(t *testing.T) {
	pool := setupTestDB(t)
	first := createReviewSessionSchemaFixture(t, pool)
	second := createReviewSessionSchemaFixture(t, pool)

	now := time.Now().UTC().Truncate(time.Millisecond)

	firstSessionID := insertReviewSessionRow(
		t,
		pool,
		first.userID,
		first.planID,
		first.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	insertReviewItemRow(t, pool, firstSessionID, reviewItemSchemaRow(now))

	t.Run("同一场复习不能出现两个同号题目", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewItemError(pool, firstSessionID, reviewItemSchemaRow(now)),
			"23505",
			reviewItemOrdinalIndex,
		)
	})

	t.Run("同一场复习可以继续出下一题", func(t *testing.T) {
		next := reviewItemSchemaRow(now)
		next.ordinal = 2

		insertReviewItemRow(t, pool, firstSessionID, next)
	})

	// 另一场复习从 1 开始编号，不受上一场题号影响。
	secondSessionID := insertReviewSessionRow(
		t,
		pool,
		second.userID,
		second.planID,
		second.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	t.Run("不同复习会话的题号互不影响", func(t *testing.T) {
		insertReviewItemRow(t, pool, secondSessionID, reviewItemSchemaRow(now))
	})
}

// TestReviewSessionSchema_OpenSessionUniqueIndex 验证一个学生最多一场未结束复习。
func TestReviewSessionSchema_OpenSessionUniqueIndex(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("索引必须是带终态条件与软删除条件的部分唯一索引", func(t *testing.T) {
		var definition string

		if err := pool.QueryRow(
			ctx,
			`
			SELECT indexdef
			FROM pg_indexes
			WHERE schemaname = current_schema()
				AND indexname = $1
			`,
			reviewSessionUserOpenIndex,
		).Scan(&definition); err != nil {
			t.Fatalf("读取部分唯一索引定义失败：%v", err)
		}

		for _, fragment := range []string{
			"UNIQUE INDEX",
			"deleted_at IS NULL",
			"status",
			"'completed'",
			"'failed'",
			"'cancelled'",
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

	insertReviewSessionRow(
		t,
		pool,
		fixture.userID,
		fixture.planID,
		createReviewConversationRecord(t, pool, fixture.userID),
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	t.Run("已有未结束复习时不能再开一场", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				fixture.userID,
				fixture.planID,
				createReviewConversationRecord(t, pool, fixture.userID),
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23505",
			reviewSessionUserOpenIndex,
		)
	})

	t.Run("可重试失败仍然占用唯一位置", func(t *testing.T) {
		second := createReviewSessionSchemaFixture(t, pool)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			second.userID,
			second.planID,
			second.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		updateReviewSessionStatus(
			t,
			pool,
			sessionID,
			model.ReviewSessionStatusRetryableFailed,
		)

		// 可重试失败是显式重试的入口，不是终态，仍然占着"一场未结束复习"。
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				second.userID,
				second.planID,
				createReviewConversationRecord(t, pool, second.userID),
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23505",
			reviewSessionUserOpenIndex,
		)
	})

	t.Run("终态释放唯一位置", func(t *testing.T) {
		second := createReviewSessionSchemaFixture(t, pool)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			second.userID,
			second.planID,
			second.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		updateReviewSessionStatus(
			t,
			pool,
			sessionID,
			model.ReviewSessionStatusCompleted,
		)

		insertReviewSessionRow(
			t,
			pool,
			second.userID,
			second.planID,
			createReviewConversationRecord(t, pool, second.userID),
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)
	})

	t.Run("软删除释放唯一位置", func(t *testing.T) {
		second := createReviewSessionSchemaFixture(t, pool)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			second.userID,
			second.planID,
			second.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		if _, err := pool.Exec(
			ctx,
			`
			UPDATE review_sessions
			SET
				deleted_at = GREATEST(NOW(), created_at),
				updated_at = GREATEST(
					NOW(),
					updated_at + INTERVAL '1 microsecond'
				)
			WHERE id = $1
			`,
			sessionID,
		); err != nil {
			t.Fatalf("软删除复习会话失败：%v", err)
		}

		insertReviewSessionRow(
			t,
			pool,
			second.userID,
			second.planID,
			createReviewConversationRecord(t, pool, second.userID),
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)
	})

	t.Run("一场复习独占一个会话", func(t *testing.T) {
		owner := createReviewSessionSchemaFixture(t, pool)

		insertReviewSessionRow(
			t,
			pool,
			owner.userID,
			owner.planID,
			owner.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		// 换个学生指向同一条会话记录：只有会话唯一索引可能报错，结果确定。
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				createReviewSessionSchemaUser(t, pool),
				owner.planID,
				owner.conversationID,
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23505",
			reviewSessionConversationIndex,
		)
	})
}

// TestReviewSessionSchema_ConcurrentOpenSession 验证并发开启复习只成功一次。
func TestReviewSessionSchema_ConcurrentOpenSession(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	now := time.Now().UTC().Truncate(time.Millisecond)

	const workerCount = 4

	conversationIDs := make([]string, 0, workerCount)
	for i := 0; i < workerCount; i++ {
		conversationIDs = append(
			conversationIDs,
			createReviewConversationRecord(t, pool, fixture.userID),
		)
	}

	start := make(chan struct{})

	var waitGroup sync.WaitGroup

	results := make(chan error, workerCount)

	for _, conversationID := range conversationIDs {
		waitGroup.Add(1)

		go func(conversationID string) {
			defer waitGroup.Done()

			<-start

			results <- insertReviewSessionError(
				pool,
				fixture.userID,
				fixture.planID,
				conversationID,
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			)
		}(conversationID)
	}

	close(start)
	waitGroup.Wait()
	close(results)

	created := 0

	for err := range results {
		if err == nil {
			created++
			continue
		}

		var postgresError *pgconn.PgError

		if !errors.As(err, &postgresError) ||
			postgresError.Code != "23505" ||
			postgresError.ConstraintName != reviewSessionUserOpenIndex {
			t.Fatalf("并发开启复习出现了非唯一冲突错误：%v", err)
		}
	}

	if created != 1 {
		t.Fatalf("并发开启复习应只成功一次，实际成功 %d 次", created)
	}
}

// TestReviewSessionSchema_ConversationType 验证会话类型约束与默认值。
func TestReviewSessionSchema_ConversationType(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	ctx := context.Background()
	userID := createReviewSessionSchemaUser(t, pool)

	t.Run("普通创建默认写入 main", func(t *testing.T) {
		var conversationType string

		if err := pool.QueryRow(
			ctx,
			`
			INSERT INTO conversations (user_id)
			VALUES ($1)
			RETURNING conversation_type
			`,
			userID,
		).Scan(&conversationType); err != nil {
			t.Fatalf("写入普通会话失败：%v", err)
		}

		if conversationType != model.ConversationTypeMain {
			t.Fatalf("未指定类型时应默认 main，实际为 %q", conversationType)
		}
	})

	t.Run("类型不在允许范围", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewConversationError(pool, userID, "sub"),
			"23514",
			"conversations_conversation_type_check",
		)
	})

	t.Run("复习会话的库内类型是 review", func(t *testing.T) {
		insertReviewSessionRow(
			t,
			pool,
			fixture.userID,
			fixture.planID,
			fixture.conversationID,
			reviewSessionSchemaRow(time.Now().UTC().Truncate(time.Millisecond), model.ReviewPlanStageNeedsConsolidation),
		)

		var conversationType string

		if err := pool.QueryRow(
			ctx,
			"SELECT conversation_type FROM conversations WHERE id = $1",
			fixture.conversationID,
		).Scan(&conversationType); err != nil {
			t.Fatal(err)
		}

		if conversationType != model.ConversationTypeReview {
			t.Fatalf("复习会话类型应为 review，实际为 %q", conversationType)
		}
	})
}

// TestReviewSessionSchema_ForeignKeys 验证指向不存在的数据时被拒绝。
func TestReviewSessionSchema_ForeignKeys(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewSessionSchemaFixture(t, pool)

	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("会话缺少用户", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				missingAISchemaUUID,
				fixture.planID,
				createReviewConversationRecord(t, pool, fixture.userID),
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23503",
			"review_sessions_user_id_fkey",
		)
	})

	t.Run("会话缺少计划", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				fixture.userID,
				missingAISchemaUUID,
				createReviewConversationRecord(t, pool, fixture.userID),
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23503",
			"review_sessions_review_plan_id_fkey",
		)
	})

	t.Run("会话缺少会话记录", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewSessionError(
				pool,
				fixture.userID,
				fixture.planID,
				missingAISchemaUUID,
				reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
			),
			"23503",
			"review_sessions_conversation_id_fkey",
		)
	})

	sessionID := insertReviewSessionRow(
		t,
		pool,
		fixture.userID,
		fixture.planID,
		fixture.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	t.Run("题目缺少复习会话", func(t *testing.T) {
		assertReviewSessionSchemaError(
			t,
			insertReviewItemError(
				pool,
				missingAISchemaUUID,
				reviewItemSchemaRow(now),
			),
			"23503",
			"review_items_review_session_id_fkey",
		)
	})

	t.Run("题目缺少消息", func(t *testing.T) {
		row := reviewItemSchemaRow(now)
		row.questionMessageID = missingAISchemaUUID

		assertReviewSessionSchemaError(
			t,
			insertReviewItemError(pool, sessionID, row),
			"23503",
			"review_items_question_message_id_fkey",
		)
	})
}

// TestReviewSessionSchema_DeletePolicy 验证级联删除与审计保留策略。
func TestReviewSessionSchema_DeletePolicy(t *testing.T) {
	pool := setupTestDB(t)

	ctx := context.Background()

	t.Run("计划被删除时会话一并清理", func(t *testing.T) {
		fixture := createReviewSessionSchemaFixture(t, pool)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			fixture.userID,
			fixture.planID,
			fixture.conversationID,
			reviewSessionSchemaRow(
				time.Now().UTC().Truncate(time.Millisecond),
				model.ReviewPlanStageNeedsConsolidation,
			),
		)

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM review_plans WHERE id = $1",
			fixture.planID,
		); err != nil {
			t.Fatalf("删除复习计划失败：%v", err)
		}

		requireReviewSessionExists(t, pool, sessionID, false)
	})

	t.Run("会话被删除时题目一并清理", func(t *testing.T) {
		fixture := createReviewSessionSchemaFixture(t, pool)

		now := time.Now().UTC().Truncate(time.Millisecond)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			fixture.userID,
			fixture.planID,
			fixture.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		itemID := insertReviewItemRow(
			t,
			pool,
			sessionID,
			reviewItemSchemaRow(now),
		)

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM review_sessions WHERE id = $1",
			sessionID,
		); err != nil {
			t.Fatalf("删除复习会话失败：%v", err)
		}

		var itemCount int

		if err := pool.QueryRow(
			ctx,
			"SELECT COUNT(*) FROM review_items WHERE id = $1",
			itemID,
		).Scan(&itemCount); err != nil {
			t.Fatal(err)
		}

		if itemCount != 0 {
			t.Fatal("复习会话删除后题目不应保留")
		}
	})

	t.Run("消息被删除时题目保留并失去消息指针", func(t *testing.T) {
		fixture := createReviewSessionSchemaFixture(t, pool)

		now := time.Now().UTC().Truncate(time.Millisecond)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			fixture.userID,
			fixture.planID,
			fixture.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		questionMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			1,
			model.MessageRoleAssistant,
			"删除策略验证题目",
			model.MessageStatusCompleted,
		)

		row := reviewItemSchemaRow(now)
		row.questionMessageID = questionMessageID

		itemID := insertReviewItemRow(t, pool, sessionID, row)

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM messages WHERE id = $1",
			questionMessageID,
		); err != nil {
			t.Fatalf("删除题目消息失败：%v", err)
		}

		var storedQuestionMessageID *string

		if err := pool.QueryRow(
			ctx,
			`
			SELECT question_message_id::text
			FROM review_items
			WHERE id = $1
			`,
			itemID,
		).Scan(&storedQuestionMessageID); err != nil {
			t.Fatalf("读取题目消息指针失败：%v", err)
		}

		if storedQuestionMessageID != nil {
			t.Fatal("题目消息删除后只应失去消息指针")
		}
	})

	t.Run("物理删除会话记录时复习会话与题目一并清理", func(t *testing.T) {
		fixture := createReviewSessionSchemaFixture(t, pool)

		now := time.Now().UTC().Truncate(time.Millisecond)

		sessionID := insertReviewSessionRow(
			t,
			pool,
			fixture.userID,
			fixture.planID,
			fixture.conversationID,
			reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
		)

		itemID := insertReviewItemRow(
			t,
			pool,
			sessionID,
			reviewItemSchemaRow(now),
		)

		if _, err := pool.Exec(
			ctx,
			"DELETE FROM conversations WHERE id = $1",
			fixture.conversationID,
		); err != nil {
			t.Fatalf("删除复习会话失败：%v", err)
		}

		requireReviewSessionExists(t, pool, sessionID, false)

		var itemCount int

		if err := pool.QueryRow(
			ctx,
			"SELECT COUNT(*) FROM review_items WHERE id = $1",
			itemID,
		).Scan(&itemCount); err != nil {
			t.Fatal(err)
		}

		if itemCount != 0 {
			t.Fatal("复习会话删除后题目不应保留")
		}
	})
}

// insertReviewSessionRow 直接写入一条复习会话并返回编号。
func insertReviewSessionRow(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	planID string,
	conversationID string,
	row reviewSessionRow,
) string {
	t.Helper()

	var sessionID string

	statement, args := reviewSessionInsertStatement(
		userID,
		planID,
		conversationID,
		row,
	)

	if err := pool.QueryRow(
		context.Background(),
		statement+"\nRETURNING id::text",
		args...,
	).Scan(&sessionID); err != nil {
		t.Fatalf("写入复习会话失败：%v", err)
	}

	t.Cleanup(func() {
		cleanupReviewSessionRecord(t, pool, sessionID)
	})

	return sessionID
}

// updateReviewSessionStatus 直接改写会话状态并推进更新时间。
func updateReviewSessionStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
	status string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		`
		UPDATE review_sessions
		SET
			status = $2,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
		`,
		sessionID,
		status,
	); err != nil {
		t.Fatalf("写入复习会话状态失败：%v", err)
	}
}

// insertReviewSessionError 写入复习会话并返回数据库错误。
func insertReviewSessionError(
	pool *pgxpool.Pool,
	userID string,
	planID string,
	conversationID string,
	row reviewSessionRow,
) error {
	statement, args := reviewSessionInsertStatement(
		userID,
		planID,
		conversationID,
		row,
	)

	_, err := pool.Exec(
		context.Background(),
		statement,
		args...,
	)

	return err
}

// reviewSessionRow 描述一次直接写入 review_sessions 的参数。
//
// 字段类型为 any：nil 表示写入 NULL，用来覆盖非空约束；其余列由调用方显式
// 给出，测试可以只覆盖自己要验证的那一列。
type reviewSessionRow struct {
	startStage   any
	status       any
	result       any
	resultSource any
	confidence   any
	itemCount    any
	finishedAt   any
	version      any
	createdAt    any
	updatedAt    any
	deletedAt    any
}

// reviewSessionSchemaRow 返回一条满足全部约束的会话写入参数。
func reviewSessionSchemaRow(
	now time.Time,
	startStage int,
) reviewSessionRow {
	return reviewSessionRow{
		startStage: startStage,
		status:     model.ReviewSessionStatusPending,
		itemCount:  0,
		version:    1,
		createdAt:  now,
		updatedAt:  now,
	}
}

// reviewSessionInsertStatement 生成显式列出全部列的插入语句。
func reviewSessionInsertStatement(
	userID string,
	planID string,
	conversationID string,
	row reviewSessionRow,
) (string, []any) {
	const statement = `
		INSERT INTO review_sessions (
			user_id,
			review_plan_id,
			conversation_id,
			start_stage,
			status,
			result,
			result_source,
			confidence,
			item_count,
			finished_at,
			version,
			created_at,
			updated_at,
			deleted_at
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
			$12,
			$13,
			$14
		)`

	args := []any{
		reviewPlanUUIDOrNil(userID),
		reviewPlanUUIDOrNil(planID),
		reviewPlanUUIDOrNil(conversationID),
		row.startStage,
		row.status,
		row.result,
		row.resultSource,
		row.confidence,
		row.itemCount,
		row.finishedAt,
		row.version,
		row.createdAt,
		row.updatedAt,
		row.deletedAt,
	}

	return statement, args
}

// insertReviewItemRow 直接写入一道复习题目并返回编号。
func insertReviewItemRow(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
	row reviewItemRow,
) string {
	t.Helper()

	var itemID string

	statement, args := reviewItemInsertStatement(sessionID, row)

	if err := pool.QueryRow(
		context.Background(),
		statement+"\nRETURNING id::text",
		args...,
	).Scan(&itemID); err != nil {
		t.Fatalf("写入复习题目失败：%v", err)
	}

	return itemID
}

// insertReviewItemError 写入一道复习题目并返回数据库错误。
func insertReviewItemError(
	pool *pgxpool.Pool,
	sessionID string,
	row reviewItemRow,
) error {
	statement, args := reviewItemInsertStatement(sessionID, row)

	_, err := pool.Exec(
		context.Background(),
		statement,
		args...,
	)

	return err
}

// reviewItemRow 描述一次直接写入 review_items 的参数。
type reviewItemRow struct {
	ordinal              any
	difficulty           any
	status               any
	questionMessageID    any
	answerMessageID      any
	feedbackMessageID    any
	questionSnapshot     any
	standardAnswer       any
	gradingRules         any
	evaluationResult     any
	evaluationConfidence any
	evaluationReason     any
	selfAssessment       any
	hintCount            any
	version              any
	createdAt            any
	updatedAt            any
}

// reviewItemSchemaRow 返回一条满足全部约束的题目写入参数。
func reviewItemSchemaRow(now time.Time) reviewItemRow {
	return reviewItemRow{
		ordinal:          1,
		difficulty:       model.ReviewItemDifficultyMedium,
		status:           model.ReviewItemStatusPendingGeneration,
		questionSnapshot: "复习题目快照",
		hintCount:        0,
		version:          1,
		createdAt:        now,
		updatedAt:        now,
	}
}

// reviewItemInsertStatement 生成显式列出全部列的插入语句。
func reviewItemInsertStatement(
	sessionID string,
	row reviewItemRow,
) (string, []any) {
	const statement = `
		INSERT INTO review_items (
			review_session_id,
			ordinal,
			difficulty,
			status,
			question_message_id,
			answer_message_id,
			feedback_message_id,
			question_snapshot,
			standard_answer,
			grading_rules,
			evaluation_result,
			evaluation_confidence,
			evaluation_reason,
			self_assessment,
			hint_count,
			version,
			created_at,
			updated_at
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			$4,
			$5::uuid,
			$6::uuid,
			$7::uuid,
			$8,
			$9,
			$10::jsonb,
			$11,
			$12,
			$13,
			$14,
			$15,
			$16,
			$17,
			$18
		)`

	args := []any{
		reviewPlanUUIDOrNil(sessionID),
		row.ordinal,
		row.difficulty,
		row.status,
		row.questionMessageID,
		row.answerMessageID,
		row.feedbackMessageID,
		row.questionSnapshot,
		row.standardAnswer,
		row.gradingRules,
		row.evaluationResult,
		row.evaluationConfidence,
		row.evaluationReason,
		row.selfAssessment,
		row.hintCount,
		row.version,
		row.createdAt,
		row.updatedAt,
	}

	return statement, args
}

// createReviewSessionSchemaFixture 创建一场复习需要的用户、知识点、计划和会话。
//
// 先建知识点、后建用户：t.Cleanup 逆序执行，计划与会话的清理先跑，随后才
// 轮到知识点和用户，避免 RESTRICT 外键在清理阶段报错。
func createReviewSessionSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) reviewSessionSchemaFixture {
	t.Helper()

	plan := createReviewPlanSchemaFixture(t, pool)

	planID := insertReviewPlanRow(
		t,
		pool,
		plan.userID,
		plan.pointID,
		reviewPlanSchemaRow(time.Now().UTC()),
	)

	return reviewSessionSchemaFixture{
		userID:         plan.userID,
		pointID:        plan.pointID,
		planID:         planID,
		conversationID: createReviewConversationRecord(t, pool, plan.userID),
	}
}

// createReviewSessionSchemaUser 创建一个测试用户并登记复习会话清理。
func createReviewSessionSchemaUser(
	t *testing.T,
	pool *pgxpool.Pool,
) string {
	t.Helper()

	userID := createConversationRepositoryUser(t, pool, "g71_review")

	// 用户清理由会话夹具登记，这里补上按用户的复习清理：复习计划与会话都
	// 指向用户，顺序反了会在清理阶段报错。
	t.Cleanup(func() {
		cleanupReviewSessionSchemaUser(t, pool, userID)
	})

	return userID
}

// createReviewConversationRecord 直接写入一条复习会话。
//
// 复习会话只能由复习聚合事务创建，这里直接写库模拟任务 11 的创建路径。
func createReviewConversationRecord(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) string {
	t.Helper()

	var conversationID string

	if err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO conversations (user_id, conversation_type)
		VALUES ($1, 'review')
		RETURNING id::text
		`,
		userID,
	).Scan(&conversationID); err != nil {
		t.Fatalf("创建复习会话失败：%v", err)
	}

	t.Cleanup(func() {
		if _, err := pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE id = $1",
			conversationID,
		); err != nil {
			t.Errorf("清理复习会话失败：%v", err)
		}
	})

	return conversationID
}

// insertReviewConversationError 写入一条指定类型的会话并返回数据库错误。
func insertReviewConversationError(
	pool *pgxpool.Pool,
	userID string,
	conversationType string,
) error {
	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO conversations (user_id, conversation_type)
		VALUES ($1, $2)
		`,
		userID,
		conversationType,
	)

	return err
}

// cleanupReviewSessionSchemaUser 删除某个用户的全部测试复习会话与题目。
func cleanupReviewSessionSchemaUser(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"DELETE FROM review_sessions WHERE user_id = $1",
		userID,
	); err != nil {
		t.Errorf("清理用户复习会话失败：%v", err)
	}
}

// cleanupReviewSessionRecord 删除一条测试复习会话。
func cleanupReviewSessionRecord(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"DELETE FROM review_sessions WHERE id = $1",
		sessionID,
	); err != nil {
		t.Errorf("清理复习会话失败：%v", err)
	}
}

// requireReviewSessionExists 断言复习会话是否存在。
func requireReviewSessionExists(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
	expected bool,
) {
	t.Helper()

	var count int

	if err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM review_sessions WHERE id = $1",
		sessionID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatal("复习会话应该存在，但已被删除")
	}

	if !expected && count != 0 {
		t.Fatal("复习会话应该已被删除，但仍然存在")
	}
}

// assertReviewSessionTableExists 断言表在真实 schema 中的存在状态。
func assertReviewSessionTableExists(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	tableName string,
	expected bool,
) {
	t.Helper()

	var count int

	err := tx.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = current_schema()
			AND table_name = $1
		`,
		tableName,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatalf("Up 之后 %s 不存在", tableName)
	}

	if !expected && count != 0 {
		t.Fatalf("Down 之后 %s 仍然存在", tableName)
	}
}

// assertConversationTypeColumnExists 断言 conversations 的类型列存在状态。
func assertConversationTypeColumnExists(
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
		FROM information_schema.columns
		WHERE table_schema = current_schema()
			AND table_name = 'conversations'
			AND column_name = 'conversation_type'
		`,
	).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}

	if expected && count != 1 {
		t.Fatal("Up 之后 conversations.conversation_type 不存在")
	}

	if !expected && count != 0 {
		t.Fatal("Down 之后 conversations.conversation_type 仍然存在")
	}
}

// migrationStatements 是一条迁移的文件名和它的 Up、Down 语句。
type migrationStatements struct {
	name string

	up string

	down string
}

// readMigrationStatements 读取一条迁移文件的 Up 和 Down 语句。
func readMigrationStatements(
	t *testing.T,
	path string,
) (string, string) {
	t.Helper()

	migration, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取迁移 %s 失败：%v", path, err)
	}

	const (
		upMarker   = "-- +goose Up"
		downMarker = "-- +goose Down"
	)

	source := string(migration)
	upIndex := strings.Index(source, upMarker)
	downIndex := strings.Index(source, downMarker)

	if upIndex < 0 || downIndex <= upIndex {
		t.Fatalf("迁移 %s 缺少 goose Up/Down 标记", path)
	}

	up := strings.TrimSpace(source[upIndex+len(upMarker) : downIndex])
	down := strings.TrimSpace(source[downIndex+len(downMarker):])

	if up == "" || down == "" {
		t.Fatalf("迁移 %s 的 Up 或 Down 语句为空", path)
	}

	return up, down
}

// readReviewSessionMigrationStatements 读出复习会话迁移和它之后的全部迁移。
//
// 返回的切片按迁移文件名升序排列：复习会话迁移排在第一，它之后的迁移依次
// 跟在后面。调用方需要倒序执行 Down、正序执行 Up。
func readReviewSessionMigrationStatements(
	t *testing.T,
) []migrationStatements {
	t.Helper()

	directory, name := filepath.Split(reviewSessionMigrationPath)

	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("读取迁移目录失败：%v", err)
	}

	names := make([]string, 0, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}

		names = append(names, entry.Name())
	}

	sort.Strings(names)

	statements := make([]migrationStatements, 0, len(names))
	found := false

	for _, candidate := range names {
		if candidate == name {
			found = true
		}

		if !found {
			continue
		}

		up, down := readMigrationStatements(
			t,
			filepath.Join(directory, candidate),
		)

		statements = append(statements, migrationStatements{
			name: candidate,
			up:   up,
			down: down,
		})
	}

	if !found || len(statements) == 0 {
		t.Fatalf("迁移目录里找不到 %s", name)
	}

	return statements
}

// assertReviewSessionSchemaError 同时验证数据库错误码和约束名称。
func assertReviewSessionSchemaError(
	t *testing.T,
	err error,
	code string,
	constraint string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("预期 PostgreSQL 错误码 %s、约束 %s，但写入成功", code, constraint)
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

// jsonEqual 比较两段 JSON 原文是否表示同一个值。
func jsonEqual(left json.RawMessage, right string) bool {
	var leftValue any
	var rightValue any

	if err := json.Unmarshal(left, &leftValue); err != nil {
		return false
	}

	if err := json.Unmarshal([]byte(right), &rightValue); err != nil {
		return false
	}

	return jsonDeepEqual(leftValue, rightValue)
}

// jsonDeepEqual 递归比较两个 JSON 值。
func jsonDeepEqual(left any, right any) bool {
	leftMap, leftIsMap := left.(map[string]any)
	rightMap, rightIsMap := right.(map[string]any)

	if leftIsMap || rightIsMap {
		if !leftIsMap || !rightIsMap || len(leftMap) != len(rightMap) {
			return false
		}

		for key, leftValue := range leftMap {
			rightValue, ok := rightMap[key]
			if !ok || !jsonDeepEqual(leftValue, rightValue) {
				return false
			}
		}

		return true
	}

	leftList, leftIsList := left.([]any)
	rightList, rightIsList := right.([]any)

	if leftIsList || rightIsList {
		if !leftIsList || !rightIsList || len(leftList) != len(rightList) {
			return false
		}

		for index := range leftList {
			if !jsonDeepEqual(leftList[index], rightList[index]) {
				return false
			}
		}

		return true
	}

	return left == right
}

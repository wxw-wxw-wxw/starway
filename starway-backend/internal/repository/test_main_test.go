package repository

import (
	"context" // 提供 PostgreSQL 测试查询所需的上下文。
	"errors"  // 判断测试失败是否来自 PostgreSQL 约束。
	"os"      // 读取测试环境并以测试退出码结束进程。
	"strings" // 构造符合固定维度要求的向量文本。
	"testing" // 定义 Go 测试和子测试。

	"github.com/jackc/pgx/v5/pgconn"  // 检查 PostgreSQL 返回的约束错误码和名称。
	"github.com/jackc/pgx/v5/pgxpool" // 复用测试连接池执行学习事件结构测试。
	"github.com/joho/godotenv"        // 从测试环境文件加载数据库连接配置。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用学习事件来源类型常量。
)

func TestMain(
	m *testing.M,
) {

	_ = godotenv.Load(
		"../../.env.test",
	)

	os.Exit(
		m.Run(),
	)
}

// TestLearningEventSchema_Pgvector 验证扩展和固定 1024 维向量列。
func TestLearningEventSchema_Pgvector(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)

	var extensionVersion string
	var sampleDimensions int
	err := pool.QueryRow(
		context.Background(),
		`SELECT extversion, vector_dims('[1,2,3]'::vector)
		 FROM pg_extension
		 WHERE extname = 'vector'`,
	).Scan(
		&extensionVersion,
		&sampleDimensions,
	)
	if err != nil {
		t.Fatalf("读取 pgvector 扩展信息失败：%v", err)
	}
	if extensionVersion == "" || sampleDimensions != 3 {
		t.Fatalf(
			"pgvector 扩展验证失败：版本 %q，示例维度 %d",
			extensionVersion,
			sampleDimensions,
		)
	}

	var embeddingType string
	err = pool.QueryRow(
		context.Background(),
		`SELECT format_type(atttypid, atttypmod)
		 FROM pg_attribute
		 WHERE attrelid = 'learning_events'::regclass
		   AND attname = 'embedding'
		   AND NOT attisdropped`,
	).Scan(&embeddingType)
	if err != nil {
		t.Fatalf("读取学习事件向量列类型失败：%v", err)
	}
	if embeddingType != "vector(1024)" {
		t.Fatalf("预期向量类型为 vector(1024)，实际为 %q", embeddingType)
	}

	var vectorIndexExists bool
	err = pool.QueryRow(
		context.Background(),
		`SELECT EXISTS (
			SELECT 1
			FROM pg_indexes
			WHERE schemaname = current_schema()
			  AND indexname = 'idx_learning_events_embedding_hnsw'
		)`,
	).Scan(&vectorIndexExists)
	if err != nil {
		t.Fatalf("读取学习事件向量索引失败：%v", err)
	}
	if !vectorIndexExists {
		t.Fatal("学习事件缺少 HNSW 向量索引")
	}

	vector := "[" + strings.Repeat("0,", 1023) + "0]"
	if err := insertLearningEventSchemaRow(
		pool,
		fixture.userID,
		fixture.conversationID,
		nil,
		"11111111-1111-4111-8111-111111111111",
		model.LearningEventSourceMain,
		"main_answer",
		"active",
		"neutral",
		"low",
		0.5,
		vector,
		"text-embedding-v4",
		"1",
	); err != nil {
		t.Fatalf("写入 1024 维向量失败：%v", err)
	}

	err = insertLearningEventSchemaRow(
		pool,
		fixture.userID,
		fixture.conversationID,
		nil,
		"22222222-2222-4222-8222-222222222222",
		model.LearningEventSourceMain,
		"main_answer",
		"active",
		"neutral",
		"low",
		0.5,
		"[1,2,3]",
		"text-embedding-v4",
		"1",
	)
	if err == nil {
		t.Fatal("数据库接受了维度不匹配的向量")
	}
	var vectorError *pgconn.PgError
	if !errors.As(err, &vectorError) || vectorError.Code != "22000" {
		t.Fatalf("预期向量维度错误 SQLSTATE 22000，实际为：%v", err)
	}
}

// TestLearningEventSchema_Constraints 验证来源幂等和事件枚举约束。
func TestLearningEventSchema_Constraints(t *testing.T) {
	pool := setupTestDB(t)
	firstFixture := createAIConversationSchemaFixture(t, pool)
	secondFixture := createAIConversationSchemaFixture(t, pool)
	sourceID := "33333333-3333-4333-8333-333333333333"

	err := insertLearningEventSchemaRow(
		pool,
		firstFixture.userID,
		nil,
		nil,
		sourceID,
		model.LearningEventSourceUserAction,
		"self_assessment",
		"active",
		"positive",
		"medium",
		0.8,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("创建首个学习事件失败：%v", err)
	}

	err = insertLearningEventSchemaRow(
		pool,
		firstFixture.userID,
		nil,
		nil,
		sourceID,
		model.LearningEventSourceUserAction,
		"self_assessment",
		"active",
		"positive",
		"medium",
		0.8,
		nil,
		nil,
		nil,
	)
	assertLearningEventSchemaError(
		t,
		err,
		"23505",
		"learning_events_source_idempotency_key",
	)

	err = insertLearningEventSchemaRow(
		pool,
		secondFixture.userID,
		nil,
		nil,
		sourceID,
		model.LearningEventSourceUserAction,
		"self_assessment",
		"active",
		"positive",
		"medium",
		0.8,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("不同用户使用相同外部来源编号应允许：%v", err)
	}

	for _, test := range []struct {
		name       string
		status     string
		direction  string
		strength   string
		confidence float64
		constraint string
	}{
		{
			name:       "无效状态",
			status:     "unknown",
			direction:  "neutral",
			strength:   "low",
			confidence: 0.5,
			constraint: "learning_events_status_check",
		},
		{
			name:       "无效证据方向",
			status:     "active",
			direction:  "unknown",
			strength:   "low",
			confidence: 0.5,
			constraint: "learning_events_evidence_direction_check",
		},
		{
			name:       "无效证据强度",
			status:     "active",
			direction:  "neutral",
			strength:   "unknown",
			confidence: 0.5,
			constraint: "learning_events_evidence_strength_check",
		},
		{
			name:       "置信度低于最小值",
			status:     "active",
			direction:  "neutral",
			strength:   "low",
			confidence: -0.01,
			constraint: "learning_events_confidence_check",
		},
		{
			name:       "置信度高于最大值",
			status:     "active",
			direction:  "neutral",
			strength:   "low",
			confidence: 1.01,
			constraint: "learning_events_confidence_check",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := insertLearningEventSchemaRow(
				pool,
				firstFixture.userID,
				nil,
				nil,
				sourceID,
				model.LearningEventSourceUserAction,
				"self_assessment",
				test.status,
				test.direction,
				test.strength,
				test.confidence,
				nil,
				nil,
				nil,
			)
			assertLearningEventSchemaError(
				t,
				err,
				"23514",
				test.constraint,
			)
		})
	}

	var firstUserCount int
	err = pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*)
		 FROM learning_events
		 WHERE user_id = $1
		   AND source_id = $2`,
		firstFixture.userID,
		sourceID,
	).Scan(&firstUserCount)
	if err != nil {
		t.Fatal(err)
	}
	if firstUserCount != 1 {
		t.Fatalf("按第一位用户过滤应只返回自己的事件，实际 %d 条", firstUserCount)
	}

	var secondUserCount int
	err = pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*)
		 FROM learning_events
		 WHERE user_id = $1
		   AND source_id = $2`,
		secondFixture.userID,
		sourceID,
	).Scan(&secondUserCount)
	if err != nil {
		t.Fatal(err)
	}
	if secondUserCount != 1 {
		t.Fatalf("按第二位用户过滤应只返回自己的事件，实际 %d 条", secondUserCount)
	}
}

// TestLearningEventSchema_AgentRunMemorySearchMode 验证旧写入路径默认关闭检索。
func TestLearningEventSchema_AgentRunMemorySearchMode(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	requestID := "g7_legacy_" + fixture.conversationID

	var runID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (conversation_id, request_id)
		 VALUES ($1, $2)
		 RETURNING id::text`,
		fixture.conversationID,
		requestID,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("旧字段集合写入 AgentRun 失败：%v", err)
	}

	var memorySearchMode string
	err = pool.QueryRow(
		context.Background(),
		`SELECT memory_search_mode
		 FROM agent_runs
		 WHERE id = $1`,
		runID,
	).Scan(&memorySearchMode)
	if err != nil {
		t.Fatal(err)
	}
	if memorySearchMode != "off" {
		t.Fatalf("旧写入路径应默认 off，实际为 %q", memorySearchMode)
	}

	var historicalRunCount int
	err = pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*)
		 FROM agent_runs
		 WHERE created_at <= (
			SELECT tstamp
			FROM goose_db_version
			WHERE version_id = 20260912010000
			  AND is_applied
		 )
		   AND memory_search_mode <> 'off'`,
	).Scan(&historicalRunCount)
	if err != nil {
		t.Fatalf("检查迁移前运行记录的安全回填失败：%v", err)
	}
	if historicalRunCount != 0 {
		t.Fatalf("迁移前运行记录应回填为 off，发现 %d 条非 off 记录", historicalRunCount)
	}

	for _, mode := range []string{"auto", "force"} {
		_, err := pool.Exec(
			context.Background(),
			`UPDATE agent_runs
			 SET memory_search_mode = $2
			 WHERE id = $1`,
			runID,
			mode,
		)
		if err != nil {
			t.Fatalf("合法 memory_search_mode %q 被拒绝：%v", mode, err)
		}
	}

	_, err = pool.Exec(
		context.Background(),
		`UPDATE agent_runs
		 SET memory_search_mode = 'unknown'
		 WHERE id = $1`,
		runID,
	)
	assertLearningEventSchemaError(
		t,
		err,
		"23514",
		"agent_runs_memory_search_mode_check",
	)
}

// TestContextSummarySchema_Constraints 验证摘要作用域、范围、版本及向量约束。
func TestContextSummarySchema_Constraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	anchorMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"旁路锚点回答",
		model.MessageStatusCompleted,
	)

	var sideThreadID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO side_threads (conversation_id, anchor_message_id)
		 VALUES ($1, $2)
		 RETURNING id::text`,
		fixture.conversationID,
		anchorMessageID,
	).Scan(&sideThreadID)
	if err != nil {
		t.Fatalf("创建旁路线程失败：%v", err)
	}

	if err := insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeMain,
		fixture.conversationID,
		nil,
		model.ContextSummaryTypeOverview,
		1,
		5,
		"主会话总览",
		100,
		50,
		1,
		1,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatalf("插入合法主会话总览失败：%v", err)
	}

	assertContextSummarySchemaError(
		t,
		insertContextSummarySchemaRow(
			pool,
			model.ContextSummaryScopeMain,
			fixture.conversationID,
			nil,
			model.ContextSummaryTypeOverview,
			1,
			6,
			"重复主会话总览",
			100,
			50,
			1,
			1,
			nil,
			nil,
			nil,
		),
		"23505",
		"idx_context_summaries_main_overview",
	)

	if err := insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeSide,
		nil,
		sideThreadID,
		model.ContextSummaryTypeOverview,
		1,
		3,
		"旁路线程总览",
		80,
		40,
		1,
		1,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatalf("插入合法旁路线程总览失败：%v", err)
	}

	assertContextSummarySchemaError(
		t,
		insertContextSummarySchemaRow(
			pool,
			model.ContextSummaryScopeSide,
			nil,
			sideThreadID,
			model.ContextSummaryTypeOverview,
			1,
			4,
			"重复旁路线程总览",
			80,
			40,
			1,
			1,
			nil,
			nil,
			nil,
		),
		"23505",
		"idx_context_summaries_side_overview",
	)

	if err := insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeMain,
		fixture.conversationID,
		nil,
		model.ContextSummaryTypeSegment,
		1,
		5,
		"主会话第一个分段",
		1000,
		400,
		1,
		1,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatalf("插入合法主会话分段失败：%v", err)
	}
	assertContextSummaryRangeQuery(
		t,
		pool,
		model.ContextSummaryScopeMain,
		fixture.conversationID,
		4,
		"主会话第一个分段",
	)

	if err := insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeSide,
		nil,
		sideThreadID,
		model.ContextSummaryTypeSegment,
		2,
		4,
		"旁路线程第一个分段",
		600,
		250,
		1,
		1,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatalf("插入合法旁路线程分段失败：%v", err)
	}
	assertContextSummaryRangeQuery(
		t,
		pool,
		model.ContextSummaryScopeSide,
		sideThreadID,
		3,
		"旁路线程第一个分段",
	)

	assertContextSummarySchemaError(
		t,
		insertContextSummarySchemaRow(
			pool,
			model.ContextSummaryScopeMain,
			fixture.conversationID,
			nil,
			model.ContextSummaryTypeSegment,
			1,
			5,
			"重复主会话分段",
			1000,
			400,
			1,
			1,
			nil,
			nil,
			nil,
		),
		"23505",
		"idx_context_summaries_main_segment_range",
	)

	for _, test := range []struct {
		name          string
		scopeType     string
		conversation  any
		sideThread    any
		summaryType   string
		startPosition int64
		endPosition   int64
		content       string
		sourceTokens  int
		summaryTokens int
		coverage      int64
		version       int
		embedding     any
		embedModel    any
		embedVersion  any
		code          string
		constraint    string
	}{
		{
			name:          "主会话缺少会话引用",
			scopeType:     model.ContextSummaryScopeMain,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 1,
			endPosition:   2,
			content:       "缺少会话引用",
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_scope_reference_check",
		},
		{
			name:          "旁路同时填写会话引用",
			scopeType:     model.ContextSummaryScopeSide,
			conversation:  fixture.conversationID,
			sideThread:    sideThreadID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 1,
			endPosition:   2,
			content:       "作用域引用冲突",
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_scope_reference_check",
		},
		{
			name:          "倒置分段范围",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 4,
			endPosition:   3,
			content:       "倒置范围",
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_position_check",
		},
		{
			name:          "空白摘要内容",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 8,
			endPosition:   9,
			content:       "   ",
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_content_check",
		},
		{
			name:          "负数源token",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 10,
			endPosition:   11,
			content:       "无效token数",
			sourceTokens:  -1,
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_source_token_count_check",
		},
		{
			name:          "无效摘要类型",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   "rolling",
			startPosition: 12,
			endPosition:   13,
			content:       "无效类型",
			coverage:      1,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_summary_type_check",
		},
		{
			name:          "零覆盖版本",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 14,
			endPosition:   15,
			content:       "无效覆盖版本",
			coverage:      0,
			version:       1,
			code:          "23514",
			constraint:    "context_summaries_coverage_version_check",
		},
		{
			name:          "向量元数据不完整",
			scopeType:     model.ContextSummaryScopeMain,
			conversation:  fixture.conversationID,
			summaryType:   model.ContextSummaryTypeSegment,
			startPosition: 16,
			endPosition:   17,
			content:       "不完整的向量元数据",
			coverage:      1,
			version:       1,
			embedModel:    "text-embedding-v4",
			code:          "23514",
			constraint:    "context_summaries_embedding_metadata_check",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := insertContextSummarySchemaRow(
				pool,
				test.scopeType,
				test.conversation,
				test.sideThread,
				test.summaryType,
				test.startPosition,
				test.endPosition,
				test.content,
				test.sourceTokens,
				test.summaryTokens,
				test.coverage,
				test.version,
				test.embedding,
				test.embedModel,
				test.embedVersion,
			)
			assertContextSummarySchemaError(t, err, test.code, test.constraint)
		})
	}

	vector := "[" + strings.Repeat("0,", 1023) + "0]"
	err = insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeMain,
		fixture.conversationID,
		nil,
		model.ContextSummaryTypeSegment,
		18,
		19,
		"1024 维向量摘要",
		100,
		50,
		1,
		1,
		vector,
		"text-embedding-v4",
		"1",
	)
	if err != nil {
		t.Fatalf("插入 1024 维摘要向量失败：%v", err)
	}

	err = insertContextSummarySchemaRow(
		pool,
		model.ContextSummaryScopeMain,
		fixture.conversationID,
		nil,
		model.ContextSummaryTypeSegment,
		20,
		21,
		"维数错误摘要向量",
		100,
		50,
		1,
		1,
		"[1,2,3]",
		"text-embedding-v4",
		"1",
	)
	assertContextSummarySchemaError(t, err, "22000", "")

	var vectorIndexExists bool
	err = pool.QueryRow(
		context.Background(),
		`SELECT EXISTS (
			SELECT 1
			FROM pg_indexes
			WHERE schemaname = current_schema()
			  AND indexname = 'idx_context_summaries_embedding_hnsw'
		)`,
	).Scan(&vectorIndexExists)
	if err != nil {
		t.Fatalf("读取摘要向量索引失败：%v", err)
	}
	if !vectorIndexExists {
		t.Fatal("context_summaries 缺少 HNSW 向量索引")
	}
}

// TestContextSummarySchema_LegacySideSummaryBackfill 验证旧字段可回填且重复执行幂等。
func TestContextSummarySchema_LegacySideSummaryBackfill(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	anchorMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"旁路锚点回答",
		model.MessageStatusCompleted,
	)

	const legacySummary = "前五轮的旧旁路摘要"
	var sideThreadID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO side_threads (
			conversation_id,
			anchor_message_id,
			next_turn_number,
			summary_content,
			summary_through_turn_number
		)
		VALUES ($1, $2, 6, $3, 5)
		RETURNING id::text`,
		fixture.conversationID,
		anchorMessageID,
		legacySummary,
	).Scan(&sideThreadID)
	if err != nil {
		t.Fatalf("创建带旧摘要的旁路线程失败：%v", err)
	}

	backfillQuery := readContextSummaryBackfillQuery(t)
	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := pool.Exec(context.Background(), backfillQuery); err != nil {
			t.Fatalf("第 %d 次执行旧摘要回填失败：%v", attempt, err)
		}
	}

	var summaryCount int
	var content string
	var startPosition int64
	var endPosition int64
	var sourceTokenCount int
	var summaryTokenCount int
	err = pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*),
			MIN(content),
			MIN(start_position),
			MIN(end_position),
			MIN(source_token_count),
			MIN(summary_token_count)
		 FROM context_summaries
		 WHERE scope_type = 'side'
		   AND side_thread_id = $1
		   AND summary_type = 'overview'`,
		sideThreadID,
	).Scan(
		&summaryCount,
		&content,
		&startPosition,
		&endPosition,
		&sourceTokenCount,
		&summaryTokenCount,
	)
	if err != nil {
		t.Fatalf("读取回填后的旁路总览失败：%v", err)
	}
	if summaryCount != 1 || content != legacySummary || startPosition != 1 || endPosition != 5 {
		t.Fatalf(
			"旧旁路摘要回填不正确：count=%d content=%q range=%d-%d",
			summaryCount,
			content,
			startPosition,
			endPosition,
		)
	}
	if sourceTokenCount != 0 || summaryTokenCount != 0 {
		t.Fatalf("旧摘要未知 Token 数应标记为 0，实际 source=%d summary=%d", sourceTokenCount, summaryTokenCount)
	}

	var preservedLegacySummary string
	err = pool.QueryRow(
		context.Background(),
		`SELECT summary_content
		 FROM side_threads
		 WHERE id = $1`,
		sideThreadID,
	).Scan(&preservedLegacySummary)
	if err != nil {
		t.Fatalf("读取保留的旧旁路摘要失败：%v", err)
	}
	if preservedLegacySummary != legacySummary {
		t.Fatalf("迁移回填不应删除旧旁路摘要，实际为 %q", preservedLegacySummary)
	}
}

// cleanupLearningEventEmbeddingJobs 按外键顺序清理一位用户的向量化任务与学习事件。
//
// 任务对学习事件的外键是 ON DELETE CASCADE，级联本身也能清干净；这里显式先删
// 任务、再删事件，是为了让清理顺序不依赖级联行为：外键一旦改成 RESTRICT，清理
// 仍然按顺序执行。调用方要在建好夹具后立刻登记，让它在用户删除之前执行。
func cleanupLearningEventEmbeddingJobs(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		`DELETE FROM learning_event_embedding_jobs
		 WHERE learning_event_id IN (
			SELECT id
			FROM learning_events
			WHERE user_id = $1::uuid
		 )`,
		userID,
	); err != nil {
		t.Errorf("清理用户向量化任务失败：%v", err)
	}

	if _, err := pool.Exec(
		context.Background(),
		`DELETE FROM learning_events
		 WHERE user_id = $1::uuid`,
		userID,
	); err != nil {
		t.Errorf("清理用户学习事件失败：%v", err)
	}
}

func insertContextSummarySchemaRow(
	pool *pgxpool.Pool,
	scopeType string,
	conversationID any,
	sideThreadID any,
	summaryType string,
	startPosition int64,
	endPosition int64,
	content string,
	sourceTokenCount int,
	summaryTokenCount int,
	coverageVersion int64,
	version int,
	embedding any,
	embeddingModel any,
	embeddingVersion any,
) error {
	_, err := pool.Exec(
		context.Background(),
		`INSERT INTO context_summaries (
			scope_type,
			conversation_id,
			side_thread_id,
			summary_type,
			start_position,
			end_position,
			content,
			source_token_count,
			summary_token_count,
			coverage_version,
			version,
			embedding,
			embedding_model,
			embedding_version
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			$12::vector, $13, $14
		)`,
		scopeType,
		conversationID,
		sideThreadID,
		summaryType,
		startPosition,
		endPosition,
		content,
		sourceTokenCount,
		summaryTokenCount,
		coverageVersion,
		version,
		embedding,
		embeddingModel,
		embeddingVersion,
	)
	return err
}

func assertContextSummaryRangeQuery(
	t *testing.T,
	pool *pgxpool.Pool,
	scopeType string,
	scopeID string,
	position int64,
	expectedContent string,
) {
	t.Helper()

	scopeColumn := "conversation_id"
	if scopeType == model.ContextSummaryScopeSide {
		scopeColumn = "side_thread_id"
	}
	query := `SELECT content
		FROM context_summaries
		WHERE scope_type = $1
		  AND ` + scopeColumn + ` = $2
		  AND summary_type = 'segment'
		  AND start_position <= $3
		  AND end_position >= $3`

	var content string
	err := pool.QueryRow(
		context.Background(),
		query,
		scopeType,
		scopeID,
		position,
	).Scan(&content)
	if err != nil {
		t.Fatalf("按作用域和位置查询摘要分段失败：%v", err)
	}
	if content != expectedContent {
		t.Fatalf("按位置 %d 查询摘要分段结果错误：预期 %q，实际 %q", position, expectedContent, content)
	}
}

func assertContextSummarySchemaError(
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
	if postgresError.Code != code || (constraint != "" && postgresError.ConstraintName != constraint) {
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

func readContextSummaryBackfillQuery(t *testing.T) string {
	t.Helper()

	const (
		begin = "-- G7_COMPAT_BACKFILL_BEGIN"
		end   = "-- G7_COMPAT_BACKFILL_END"
	)

	migration, err := os.ReadFile("../../migrations/20260912020000_create_context_summaries.sql")
	if err != nil {
		t.Fatalf("读取上下文摘要迁移失败：%v", err)
	}
	source := string(migration)
	startIndex := strings.Index(source, begin)
	endIndex := strings.Index(source, end)
	if startIndex < 0 || endIndex <= startIndex {
		t.Fatal("上下文摘要迁移缺少兼容回填 SQL 标记")
	}

	query := strings.TrimSpace(source[startIndex+len(begin) : endIndex])
	if query == "" {
		t.Fatal("上下文摘要迁移的兼容回填 SQL 为空")
	}
	return query
}

func insertLearningEventSchemaRow(
	pool *pgxpool.Pool,
	userID string,
	conversationID any,
	sourceAgentRunID any,
	sourceID string,
	sourceType string,
	eventType string,
	status string,
	direction string,
	strength string,
	confidence float64,
	embedding any,
	embeddingModel any,
	embeddingVersion any,
) error {
	_, err := pool.Exec(
		context.Background(),
		`INSERT INTO learning_events (
			user_id,
			subject,
			education_stage,
			knowledge_point_key,
			knowledge_point_label,
			event_type,
			evidence_direction,
			evidence_strength,
			confidence,
			summary,
			source_type,
			source_id,
			conversation_id,
			source_agent_run_id,
			status,
			embedding,
			embedding_model,
			embedding_version
		)
		VALUES (
			$1, '物理', '高中', 'physics.kinematics.acceleration',
			'匀变速直线运动', $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11, $12::vector, $13, $14
		)`,
		userID,
		eventType,
		direction,
		strength,
		confidence,
		"学习事件测试摘要",
		sourceType,
		sourceID,
		conversationID,
		sourceAgentRunID,
		status,
		embedding,
		embeddingModel,
		embeddingVersion,
	)
	return err
}

func assertLearningEventSchemaError(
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
	if postgresError.Code != code || postgresError.ConstraintName != constraint {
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

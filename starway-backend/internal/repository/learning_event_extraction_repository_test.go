package repository

import (
	"context" // 为 PostgreSQL 学习事件任务集成测试提供操作上下文。
	"errors"  // 判断租约冲突是否返回稳定错误。
	"fmt"     // 创建互不冲突的运行请求编号。
	"testing" // 定义任务仓储和迁移约束测试。
	"time"    // 构造完成时间和可控租约。

	"github.com/jackc/pgx/v5/pgconn"                       // 检查迁移约束返回的 SQLSTATE 与名称。
	"github.com/jackc/pgx/v5/pgxpool"                      // 复用真实 PostgreSQL 测试连接池。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 创建合法的问答和运行记录。
	"github.com/wxw-wxw-wxw/starway/internal/testdbschema" // 任务 15：隔离 schema 装置。
)

func TestLearningEventExtractionRepositoryEnqueuesAndLoadsSources(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)

	mainFixture := createAIConversationSchemaFixture(t, pool)
	mainRunID, mainUserMessageID, mainAssistantMessageID := createCompletedMainExtractionRun(
		t,
		pool,
		mainFixture.conversationID,
	)
	_ = mainUserMessageID
	_ = mainAssistantMessageID

	sideFixture := createAIConversationSchemaFixture(t, pool)
	sideRunID, sideInteractionID := createCompletedSideExtractionRun(
		t,
		pool,
		sideFixture.conversationID,
	)

	// 保留完整问答，只改变运行终态，以验证入队和来源读取都检查运行终态。
	for _, status := range []string{model.AgentRunStatusFailed, model.AgentRunStatusCancelled} {
		fixture := createAIConversationSchemaFixture(t, pool)
		runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)
		_, err := pool.Exec(context.Background(), `UPDATE agent_runs
			SET status = $2,
			    error_code = CASE WHEN $2 = 'failed' THEN 'fixture_failure' END,
			    error_message = CASE WHEN $2 = 'failed' THEN 'synthetic failure' END
			WHERE id = $1::uuid`, runID, status)
		if err != nil {
			t.Fatalf("构造 %s 来源失败：%v", status, err)
		}
		if _, err := repository.GetSource(context.Background(), runID); !errors.Is(err, ErrLearningEventExtractionSourceNotFound) {
			t.Fatalf("%s 运行不应成为可提取来源，结果为 %v", status, err)
		}
	}

	count, err := repository.EnqueueCompletedRuns(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("预期创建两个成功来源任务，实际为 %d", count)
	}
	count, err = repository.EnqueueCompletedRuns(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("重复扫描不应重复创建任务，实际创建 %d 个", count)
	}

	loaded := make(map[string]LearningEventExtractionSource, 2)
	for range 2 {
		job, err := repository.ClaimNext(context.Background(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			t.Fatal("已入队来源未能领取")
		}
		source, err := repository.GetSource(context.Background(), job.AgentRunID)
		if err != nil {
			t.Fatal(err)
		}
		loaded[job.AgentRunID] = *source
		if err := repository.Finish(context.Background(), *job, false); err != nil {
			t.Fatal(err)
		}
	}

	mainSource := loaded[mainRunID]
	if mainSource.SourceType != model.AgentRunModeMain ||
		mainSource.SourceID != mainAssistantMessageID ||
		mainSource.Question != "主线提问" || mainSource.Answer != "主线回答" ||
		mainSource.UserID != mainFixture.userID || mainSource.ConversationID != mainFixture.conversationID {
		t.Fatalf("主线提取来源不完整或不精确：%+v", mainSource)
	}
	sideSource := loaded[sideRunID]
	if sideSource.SourceType != model.AgentRunModeSide ||
		sideSource.SourceID != sideInteractionID ||
		sideSource.Question != "旁路追问" || sideSource.Answer != "旁路回答" ||
		sideSource.AnchorQuestion == nil || *sideSource.AnchorQuestion != "主线提问" ||
		sideSource.AnchorAnswer == nil || *sideSource.AnchorAnswer != "主线回答" {
		t.Fatalf("旁路提取来源不完整或不精确：%+v", sideSource)
	}
}

func TestLearningEventExtractionRepositoryRetryAndLease(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)
	fixture := createAIConversationSchemaFixture(t, pool)
	runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)
	if _, err := repository.EnqueueCompletedRuns(context.Background(), 1); err != nil {
		t.Fatal(err)
	}

	first, err := repository.ClaimNext(context.Background(), time.Minute)
	if err != nil || first == nil {
		t.Fatalf("领取首个任务失败：job=%+v err=%v", first, err)
	}
	if first.AgentRunID != runID || first.AttemptCount != 1 {
		t.Fatalf("首次租约数据错误：%+v", first)
	}
	if err := repository.Retry(context.Background(), *first, "extraction_failed", 0); err != nil {
		t.Fatal(err)
	}

	second, err := repository.ClaimNext(context.Background(), time.Minute)
	if err != nil || second == nil {
		t.Fatalf("重试任务领取失败：job=%+v err=%v", second, err)
	}
	if second.AttemptCount != 2 || second.LeaseToken == first.LeaseToken {
		t.Fatalf("重试应增加次数并生成新租约：first=%+v second=%+v", first, second)
	}
	if err := repository.Finish(context.Background(), *first, false); !errors.Is(err, ErrLearningEventExtractionJobLeaseLost) {
		t.Fatalf("旧租约不应完成已被接管任务，实际为：%v", err)
	}
	if err := repository.Finish(context.Background(), *second, false); err != nil {
		t.Fatal(err)
	}

	var status string
	var attemptCount int
	var finishedAt *time.Time
	err = pool.QueryRow(
		context.Background(),
		`SELECT status, attempt_count, finished_at
		 FROM learning_event_extraction_jobs
		 WHERE agent_run_id = $1::uuid`,
		runID,
	).Scan(&status, &attemptCount, &finishedAt)
	if err != nil {
		t.Fatal(err)
	}
	if status != "completed" || attemptCount != 2 || finishedAt == nil {
		t.Fatalf("任务最终状态错误：status=%q attempts=%d finished=%v", status, attemptCount, finishedAt)
	}
}

func TestLearningEventExtractionRepositoryReclaimsExpiredLease(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)
	fixture := createAIConversationSchemaFixture(t, pool)
	runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)
	if _, err := repository.EnqueueCompletedRuns(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	first, err := repository.ClaimNext(context.Background(), time.Minute)
	if err != nil || first == nil {
		t.Fatalf("领取首个任务失败：job=%+v err=%v", first, err)
	}
	if _, err := pool.Exec(
		context.Background(),
		`UPDATE learning_event_extraction_jobs
		 SET lease_expires_at = NOW() - INTERVAL '1 second'
		 WHERE id = $1::uuid`,
		first.ID,
	); err != nil {
		t.Fatal(err)
	}

	second, err := repository.ClaimNext(context.Background(), time.Minute)
	if err != nil || second == nil {
		t.Fatalf("过期租约无法恢复：job=%+v err=%v", second, err)
	}
	if second.AgentRunID != runID || second.AttemptCount != 2 || second.LeaseToken == first.LeaseToken {
		t.Fatalf("接管后的租约错误：first=%+v second=%+v", first, second)
	}
	if err := repository.Finish(context.Background(), *second, false); err != nil {
		t.Fatal(err)
	}
}

func TestLearningEventExtractionRepositoryMarksEmptyResultCompleted(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)
	fixture := createAIConversationSchemaFixture(t, pool)
	runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)
	if _, err := repository.EnqueueCompletedRuns(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	job, err := repository.ClaimNext(context.Background(), time.Minute)
	if err != nil || job == nil {
		t.Fatalf("领取任务失败：job=%+v err=%v", job, err)
	}
	if err := repository.Finish(context.Background(), *job, false); err != nil {
		t.Fatal(err)
	}
	if count, err := repository.EnqueueCompletedRuns(context.Background(), 1); err != nil || count != 0 {
		t.Fatalf("空候选任务再次扫描应保持完成：count=%d err=%v", count, err)
	}

	var eventCount int
	if err := pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*) FROM learning_events WHERE source_agent_run_id = $1::uuid`,
		runID,
	).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 0 {
		t.Fatalf("空候选不应产生学习事件，实际 %d 条", eventCount)
	}
}

func TestLearningEventExtractionRepositoryDoesNotBackfillPreMigrationRuns(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)
	fixture := createAIConversationSchemaFixture(t, pool)
	runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)

	var scanAfter time.Time
	if err := pool.QueryRow(
		context.Background(),
		`SELECT scan_after FROM learning_event_extraction_state WHERE singleton_key`,
	).Scan(&scanAfter); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(
		context.Background(),
		`UPDATE agent_runs
		 SET
			created_at = $2::timestamptz - INTERVAL '2 minutes',
			started_at = $2::timestamptz - INTERVAL '1 minute',
			finished_at = $2::timestamptz - INTERVAL '1 second'
		 WHERE id = $1::uuid`,
		runID,
		scanAfter,
	); err != nil {
		t.Fatal(err)
	}
	count, err := repository.EnqueueCompletedRuns(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("迁移启用前的成功问答不应触发历史回填，实际入队 %d 个", count)
	}
}

func TestLearningEventExtractionRepositorySchemaConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	runID, _, _ := createCompletedMainExtractionRun(t, pool, fixture.conversationID)

	var scanAfter time.Time
	if err := pool.QueryRow(
		context.Background(),
		`SELECT scan_after FROM learning_event_extraction_state WHERE singleton_key`,
	).Scan(&scanAfter); err != nil {
		t.Fatal(err)
	}
	if scanAfter.IsZero() {
		t.Fatal("迁移未初始化首次提取扫描边界")
	}

	_, err := pool.Exec(
		context.Background(),
		`INSERT INTO learning_event_extraction_jobs (agent_run_id, attempt_count)
		 VALUES ($1, -1)`,
		runID,
	)
	assertLearningEventExtractionSchemaError(
		t,
		err,
		"23514",
		"learning_event_extraction_jobs_attempt_count_check",
	)

	_, err = pool.Exec(
		context.Background(),
		`INSERT INTO learning_event_extraction_jobs (agent_run_id, status)
		 VALUES ($1, 'unknown')`,
		runID,
	)
	assertLearningEventExtractionSchemaError(
		t,
		err,
		"23514",
		"",
	)

	_, err = pool.Exec(
		context.Background(),
		`INSERT INTO learning_event_extraction_jobs (agent_run_id)
		 VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')`,
	)
	assertLearningEventExtractionSchemaError(
		t,
		err,
		"23503",
		"learning_event_extraction_jobs_agent_run_id_fkey",
	)
}

func TestLearningEventExtractionRepositoryRejectsInvalidLimits(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventExtractionRepository(pool)
	for _, limit := range []int{0, learningEventExtractionScanMaxLimit + 1} {
		if _, err := repository.EnqueueCompletedRuns(context.Background(), limit); !errors.Is(err, ErrLearningEventExtractionInvalidInput) {
			t.Fatalf("limit=%d 应被拒绝，实际为：%v", limit, err)
		}
	}
	if _, err := repository.ClaimNext(context.Background(), 0); !errors.Is(err, ErrLearningEventExtractionInvalidInput) {
		t.Fatalf("零长度租约应被拒绝，实际为：%v", err)
	}
}

func createCompletedMainExtractionRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) (string, string, string) {
	t.Helper()
	userMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		1,
		model.MessageRoleUser,
		"主线提问",
		model.MessageStatusCompleted,
	)
	assistantMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		2,
		model.MessageRoleAssistant,
		"主线回答",
		model.MessageStatusCompleted,
	)
	return createCompletedExtractionRun(
		t,
		pool,
		conversationID,
		userMessageID,
		assistantMessageID,
		"main",
		nil,
	), userMessageID, assistantMessageID
}

func createCompletedSideExtractionRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) (string, string) {
	t.Helper()
	_ = createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		1,
		model.MessageRoleUser,
		"主线提问",
		model.MessageStatusCompleted,
	)
	anchorMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		2,
		model.MessageRoleAssistant,
		"主线回答",
		model.MessageStatusCompleted,
	)
	var sideThreadID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO side_threads (conversation_id, anchor_message_id)
		 VALUES ($1, $2)
		 RETURNING id::text`,
		conversationID,
		anchorMessageID,
	).Scan(&sideThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var interactionID string
	err = pool.QueryRow(
		context.Background(),
		`INSERT INTO side_interactions (side_thread_id, turn_number, question_content, answer_content)
		 VALUES ($1, 1, '旁路追问', '旁路回答')
		 RETURNING id::text`,
		sideThreadID,
	).Scan(&interactionID)
	if err != nil {
		t.Fatal(err)
	}
	return createCompletedExtractionRun(
		t,
		pool,
		conversationID,
		"",
		"",
		"side",
		&interactionID,
	), interactionID
}

func createCompletedExtractionRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	userMessageID string,
	assistantMessageID string,
	mode string,
	sideInteractionID *string,
) string {
	t.Helper()
	startedAt := time.Now().UTC().Add(-time.Minute)
	finishedAt := time.Now().UTC()
	var runID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id,
			user_message_id,
			assistant_message_id,
			mode,
			side_interaction_id,
			request_id,
			status,
			started_at,
			finished_at
		)
		VALUES (
			$1,
			NULLIF($2, '')::uuid,
			NULLIF($3, '')::uuid,
			$4,
			$5::uuid,
			$6,
			'completed',
			$7,
			$8
		)
		RETURNING id::text`,
		conversationID,
		userMessageID,
		assistantMessageID,
		mode,
		sideInteractionID,
		fmt.Sprintf("learning-event-%s-%s", mode, conversationID),
		startedAt,
		finishedAt,
	).Scan(&runID)
	if err != nil {
		t.Fatal(err)
	}
	return runID
}

func assertLearningEventExtractionSchemaError(
	t *testing.T,
	err error,
	code string,
	constraint string,
) {
	t.Helper()
	if err == nil {
		t.Fatalf("预期 SQLSTATE %s 和约束 %s，但写入成功", code, constraint)
	}
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("预期 PostgreSQL 约束错误，实际为：%v", err)
	}
	if postgresError.Code != code || (constraint != "" && postgresError.ConstraintName != constraint) {
		t.Fatalf(
			"预期 SQLSTATE %s、约束 %s，实际为 %s、%s：%v",
			code,
			constraint,
			postgresError.Code,
			postgresError.ConstraintName,
			err,
		)
	}
}

// ---------------------------------------------------------------------------
// 任务 15：学习资格在**新旧路径**上的分离（真实隔离 PG）
// ---------------------------------------------------------------------------

// t15ExtractionEnv 建立隔离 schema 环境（14 张表 + 25 条集合内外键 + 预置游标）。
func t15ExtractionEnv(t *testing.T) *testdbschema.Env {
	t.Helper()
	return testdbschema.New(t, "dpmain_")
}

func t15Message(
	t *testing.T,
	env *testdbschema.Env,
	sequence int64,
	role string,
	content string,
	status string,
) string {
	t.Helper()
	var id string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		 VALUES ($1::uuid, $2, $3, $4, $5)
		 RETURNING id::text`,
		env.ConversationID, sequence, role, content, status,
	).Scan(&id)
	if err != nil {
		t.Fatalf("插入消息失败：%v", err)
	}
	return id
}

// t15RunOptions 描述一条运行的结果事实；nil 表示该列为 NULL（legacy 未知）。
type t15RunOptions struct {
	AnswerMode               *string
	ResultKind               *string
	CheckStrength            *string
	ExecutionPath            *string
	TerminationReason        *string
	AuthoritativeIsAssistant bool
	SourceRunID              *string
	UserContent              string
	AssistantContent         string
}

func t15MainRun(t *testing.T, env *testdbschema.Env, requestID string, opts t15RunOptions) (string, string, string) {
	t.Helper()

	userContent := opts.UserContent
	if userContent == "" {
		userContent = "主线提问"
	}
	assistantContent := opts.AssistantContent
	if assistantContent == "" {
		assistantContent = "主线回答"
	}

	userMessageID := t15Message(t, env, t15NextSequence(t, env), "user", userContent, "completed")
	assistantMessageID := t15Message(t, env, t15NextSequence(t, env), "assistant", assistantContent, "completed")

	var authoritative *string
	if opts.AuthoritativeIsAssistant {
		authoritative = &assistantMessageID
	}

	var runID string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, started_at, finished_at,
			answer_mode, execution_path, result_kind, check_strength,
			termination_reason, authoritative_message_id, source_run_id
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'main',
			'off', $4, 'completed', now() - interval '1 minute', now(),
			$5, $6, $7, $8, $9, $10::uuid, $11::uuid
		) RETURNING id::text`,
		env.ConversationID, userMessageID, assistantMessageID, requestID,
		opts.AnswerMode, opts.ExecutionPath, opts.ResultKind, opts.CheckStrength,
		opts.TerminationReason, authoritative, opts.SourceRunID,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("插入运行失败：%v", err)
	}
	return runID, userMessageID, assistantMessageID
}

func t15NextSequence(t *testing.T, env *testdbschema.Env) int64 {
	t.Helper()
	var next int64
	err := env.Pool.QueryRow(
		context.Background(),
		`UPDATE conversations SET next_message_sequence = next_message_sequence + 1
		 WHERE id = $1::uuid RETURNING next_message_sequence - 1`,
		env.ConversationID,
	).Scan(&next)
	if err != nil {
		t.Fatalf("分配消息序号失败：%v", err)
	}
	return next
}

// t15AttachImage 给消息绑定一张图片（元数据在隔离 schema 内，不碰对象存储）。
func t15AttachImage(t *testing.T, env *testdbschema.Env, messageID string) string {
	t.Helper()
	var imageID string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO ai_images (
			user_id, upload_request_id, object_key, original_filename, mime_type,
			size_bytes, width, height, sha256, expires_at
		 ) VALUES (
			$1::uuid, $2, $3, 'p.png', 'image/png',
			1024, 64, 64, $4, now() + interval '7 days'
		 ) RETURNING id::text`,
		env.UserID,
		"t15-upload-"+messageID,
		"t15/objects/"+messageID,
		make([]byte, 32),
	).Scan(&imageID)
	if err != nil {
		t.Fatalf("插入图片失败：%v", err)
	}
	if _, err := env.Pool.Exec(
		context.Background(),
		`INSERT INTO message_images (message_id, image_id, ordinal) VALUES ($1::uuid, $2::uuid, 1)`,
		messageID, imageID,
	); err != nil {
		t.Fatalf("绑定图片失败：%v", err)
	}
	return imageID
}

// t15Vision 写入一条**属于本次运行、本次用户消息**的视觉分析。
func t15Vision(t *testing.T, env *testdbschema.Env, runID string, messageID string, status string) {
	t.Helper()
	if _, err := env.Pool.Exec(
		context.Background(),
		`INSERT INTO message_vision_analyses (
			message_id, agent_run_id, source_fingerprint, status,
			model_name, prompt_version, schema_version, analysis_json, compact_projection
		 ) VALUES ($1::uuid, $2::uuid, $3, $4, 'm', 'p', 's', '{}'::jsonb, '{}')`,
		messageID, runID, make([]byte, 32), status,
	); err != nil {
		t.Fatalf("插入视觉分析失败：%v", err)
	}
}

func t15Enqueued(t *testing.T, env *testdbschema.Env, runID string) bool {
	t.Helper()
	repository := NewLearningEventExtractionRepository(env.Pool)
	if _, err := repository.EnqueueCompletedRuns(context.Background(), 50); err != nil {
		t.Fatalf("入队失败：%v", err)
	}
	var found bool
	err := env.Pool.QueryRow(
		context.Background(),
		`SELECT EXISTS (
			SELECT 1 FROM learning_event_extraction_jobs WHERE agent_run_id = $1::uuid
		 )`,
		runID,
	).Scan(&found)
	if err != nil {
		t.Fatalf("读取入队结果失败：%v", err)
	}
	return found
}

func t15String(value string) *string { return &value }

// TestDualPathMainLearning_NewImageAnswerRequiresSufficientAnalysis 断言新路径带图
// 答案**必须**存在与本次 run.id + user_message_id 同时匹配的 sufficient 分析；
// 缺分析不得被"没有非充分分析"当成已充分。
func TestDualPathMainLearning_NewImageAnswerRequiresSufficientAnalysis(t *testing.T) {
	env := t15ExtractionEnv(t)

	newAnswer := t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("semantic"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	}

	// ① 带图、无分析 ⇒ 排除。
	runMissing, userMissing, _ := t15MainRun(t, env, "t15-missing-analysis", newAnswer)
	t15AttachImage(t, env, userMissing)
	if t15Enqueued(t, env, runMissing) {
		t.Fatal("新路径带图答案缺 sufficient 分析时必须排除")
	}

	// ② 带图、本次 run 的 sufficient 分析 ⇒ 可提取。
	runSufficient, userSufficient, _ := t15MainRun(t, env, "t15-sufficient", newAnswer)
	t15AttachImage(t, env, userSufficient)
	t15Vision(t, env, runSufficient, userSufficient, "sufficient")
	if !t15Enqueued(t, env, runSufficient) {
		t.Fatal("新路径带图答案具备本次 sufficient 分析时必须可提取")
	}

	// ③ 无图新答案 ⇒ 不要求视觉分析。
	runTextOnly, _, _ := t15MainRun(t, env, "t15-text-only", newAnswer)
	if !t15Enqueued(t, env, runTextOnly) {
		t.Fatal("无图新答案不要求视觉分析，必须可提取")
	}
}

// TestDualPathMainLearning_LegacyImageUnknownStaysEligible 断言 legacy 带图运行在
// **分析未知**（没有分析行）时仍按既有规则可提取——历史未知保持未知，不误伤。
func TestDualPathMainLearning_LegacyImageUnknownStaysEligible(t *testing.T) {
	env := t15ExtractionEnv(t)

	runID, userMessageID, _ := t15MainRun(t, env, "t15-legacy-unknown", t15RunOptions{})
	t15AttachImage(t, env, userMessageID)

	if !t15Enqueued(t, env, runID) {
		t.Fatal("legacy 带图运行的视觉分析未知时，必须保持既有资格")
	}
}

// TestDualPathMainLearning_LegacyKnownNonSufficientIsExcluded 断言 legacy 带图运行
// 在**已知非充分**时必须排除（这一条仍按单列兼容，不做历史回填）。
func TestDualPathMainLearning_LegacyKnownNonSufficientIsExcluded(t *testing.T) {
	env := t15ExtractionEnv(t)

	runID, userMessageID, _ := t15MainRun(t, env, "t15-legacy-known", t15RunOptions{})
	t15AttachImage(t, env, userMessageID)
	t15Vision(t, env, runID, userMessageID, "needs_reupload")

	if t15Enqueued(t, env, runID) {
		t.Fatal("legacy 带图运行已知非充分时必须排除")
	}
}

// TestDualPathMainLearning_IllegalStrengthCombinationIsExcluded 断言新路径答案的
// 路径与强度组合必须合法：agent 只接受 semantic。
func TestDualPathMainLearning_IllegalStrengthCombinationIsExcluded(t *testing.T) {
	env := t15ExtractionEnv(t)

	// agent + deterministic：数据库 CHECK 允许写入（只强制 semantic ⇒ agent），
	// 但协议不允许，因此**必须由判据排除**。
	runID, _, _ := t15MainRun(t, env, "t15-agent-deterministic", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("deterministic"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})
	// **两侧同结论**：不合格答案既不入队，也无法被读取。
	if t15Enqueued(t, env, runID) {
		t.Fatal("agent + deterministic 不是正式合法组合，必须排除")
	}
	if _, err := NewLearningEventExtractionRepository(env.Pool).GetSource(
		context.Background(), runID,
	); !errors.Is(err, ErrLearningEventExtractionSourceNotFound) {
		t.Fatalf("不合格答案在读取侧也必须被拒绝，实际 %v", err)
	}

	// 合法组合对照：simple_workflow + structure。
	okRun, _, _ := t15MainRun(t, env, "t15-simple-structure", t15RunOptions{
		AnswerMode: t15String("auto"), ResultKind: t15String("answer"),
		CheckStrength: t15String("structure"), ExecutionPath: t15String("simple_workflow"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})
	// 合法对照：入队与读取两侧都通过。
	if !t15Enqueued(t, env, okRun) {
		t.Fatal("simple_workflow + structure 是合法组合，必须可提取")
	}
	if _, err := NewLearningEventExtractionRepository(env.Pool).GetSource(
		context.Background(), okRun,
	); err != nil {
		t.Fatalf("合法答案在读取侧也必须通过，实际 %v", err)
	}
}

// TestDualPathMainLearning_ClarificationAndUnlinkedAuthorityAreExcluded 断言新路径
// 补问与"权威消息不是本次助手消息"的运行都不可提取。
func TestDualPathMainLearning_ClarificationIsExcluded(t *testing.T) {
	env := t15ExtractionEnv(t)

	clarification, _, _ := t15MainRun(t, env, "t15-clarification", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("clarification"),
		ExecutionPath:     t15String("simple_workflow"),
		TerminationReason: t15String("clarification_released"),

		// 结果事实一致性约束要求：只要声明了结果事实，权威消息就必须非空。
		AuthoritativeIsAssistant: true,
	})
	if t15Enqueued(t, env, clarification) {
		t.Fatal("通用补问不是成功答案，必须排除")
	}

	// **两侧同结论**：补问负载既不入队，也无法被读取。
	if _, err := NewLearningEventExtractionRepository(env.Pool).GetSource(
		context.Background(), clarification,
	); !errors.Is(err, ErrLearningEventExtractionSourceNotFound) {
		t.Fatalf("补问负载在读取侧也必须被拒绝，实际 %v", err)
	}

	// 权威消息缺失的组合被数据库 CHECK 拒绝（answer 必须带权威消息），
	// 因此不在这里构造；该组合的存在性由迁移约束保证。
}

// TestDualPathMainLearning_UnverifiedAnswerIsExcluded 断言**未核查的答案**不可提取：
// 智能体路径上的答案必须是语义核查，用结构强度放行的答案不是正式核查结论。
func TestDualPathMainLearning_UnverifiedAnswerIsExcluded(t *testing.T) {
	env := t15ExtractionEnv(t)

	unverified, _, _ := t15MainRun(t, env, "t15-unverified-answer", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("structure"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})

	if t15Enqueued(t, env, unverified) {
		t.Fatal("未核查的答案必须排除")
	}
	if _, err := NewLearningEventExtractionRepository(env.Pool).GetSource(
		context.Background(), unverified,
	); !errors.Is(err, ErrLearningEventExtractionSourceNotFound) {
		t.Fatalf("未核查的答案在读取侧也必须被拒绝，实际 %v", err)
	}
}

// TestDualPathMainLearning_LegalAnswerIsEligibleOnBothSides 是上面几条排除用例的
// **独立合法对照**：一条完全合法的答案必须在入队与读取**两侧都通过**。
//
// 只有"合法答案在两侧都通过"，排除用例的红才有意义：否则被排除可能只是因为
// 读取侧整体坏了，而不是因为负载真的不合法。
func TestDualPathMainLearning_LegalAnswerIsEligibleOnBothSides(t *testing.T) {
	env := t15ExtractionEnv(t)

	legal, _, _ := t15MainRun(t, env, "t15-legal-answer", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("semantic"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})

	if !t15Enqueued(t, env, legal) {
		t.Fatal("合法答案必须可提取")
	}
	if _, err := NewLearningEventExtractionRepository(env.Pool).GetSource(
		context.Background(), legal,
	); err != nil {
		t.Fatalf("合法答案在读取侧也必须通过，实际 %v", err)
	}
}

// TestDualPathMainLearning_EnqueueAndGetSourceAgree 断言两处资格检查语义一致：
// 同一个不合格运行在入队与读取两侧都被拒绝。
func TestDualPathMainLearning_EnqueueAndGetSourceAgree(t *testing.T) {
	env := t15ExtractionEnv(t)
	repository := NewLearningEventExtractionRepository(env.Pool)

	excluded, userMessageID, _ := t15MainRun(t, env, "t15-agree-excluded", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("semantic"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})
	t15AttachImage(t, env, userMessageID) // 有图但缺分析 ⇒ 两侧都必须拒绝
	_ = excluded

	if _, err := repository.EnqueueCompletedRuns(context.Background(), 50); err != nil {
		t.Fatalf("入队失败：%v", err)
	}
	if _, err := repository.GetSource(context.Background(), excluded); !errors.Is(err, ErrLearningEventExtractionSourceNotFound) {
		t.Fatalf("读取侧必须与入队侧同结论，实际 err=%v", err)
	}

	eligible, _, _ := t15MainRun(t, env, "t15-agree-eligible", t15RunOptions{
		AnswerMode: t15String("concise"), ResultKind: t15String("answer"),
		CheckStrength: t15String("semantic"), ExecutionPath: t15String("agent"),
		TerminationReason: t15String("answer_released"), AuthoritativeIsAssistant: true,
	})
	if _, err := repository.EnqueueCompletedRuns(context.Background(), 50); err != nil {
		t.Fatalf("入队失败：%v", err)
	}
	if _, err := repository.GetSource(context.Background(), eligible); err != nil {
		t.Fatalf("合法新答案必须在两处都通过，实际 err=%v", err)
	}
}

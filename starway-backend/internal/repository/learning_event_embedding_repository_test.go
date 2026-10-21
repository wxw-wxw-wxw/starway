package repository

import (
	"context" // 传递测试查询与事务的上下文。
	"errors"  // 断言租约、来源与输入错误。
	"strings" // 构造超长错误码并断言摘要内容。
	"testing" // 定义 Go 测试和子测试。
	"time"    // 构造结算时间、租约与重试退避。

	"github.com/jackc/pgx/v5"         // 开启结算事务与识别无记录结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用测试连接池执行任务查询。
	"github.com/pgvector/pgvector-go" // 解析持久化后的向量文本。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用复习结论与任务状态常量。
)

// learningEventEmbeddingTestMarker 是测试摘要里的可检索标记。
const learningEventEmbeddingTestMarker = "KQZ7m4p2"

// learningEventEmbeddingFixture 是一场已开始复习需要的依赖与向量化仓储。
type learningEventEmbeddingFixture struct {
	review reviewRepoFixture

	pool *pgxpool.Pool

	repository *LearningEventEmbeddingRepository
}

// createLearningEventEmbeddingFixture 创建复习夹具、向量化仓储与清理顺序。
func createLearningEventEmbeddingFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	now time.Time,
) learningEventEmbeddingFixture {
	t.Helper()

	review := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	// 结算写出的学习事件与向量化任务没有别的主人：它们按用户清理，而且必须在
	// 用户删除之前执行，任务行又在事件行之前删掉。
	t.Cleanup(func() {
		cleanupLearningEventEmbeddingJobs(t, pool, review.userID)
	})

	return learningEventEmbeddingFixture{
		review:     review,
		pool:       pool,
		repository: NewLearningEventEmbeddingRepository(pool),
	}
}

// settleLearningEventEmbeddingSession 走完"出题 → 作答 → 评价结算"并返回结果。
//
// finishedAt 既作为结算时间，也作为学习事件的发生时间；返回的状态是结算后的
// 会话状态，用来继续断言计划、事件和向量任务。评价运行编号一并返回：结算之后
// 会话上已经没有活跃运行，想再次提交结算的用例只能靠这个编号。
func settleLearningEventEmbeddingSession(
	t *testing.T,
	fixture learningEventEmbeddingFixture,
	now time.Time,
	result string,
	finishedAt time.Time,
) (*ReviewSessionState, string) {
	t.Helper()

	state := startReviewRepoSession(
		t,
		fixture.review,
		"g71_embedding_"+fixture.review.userID[:8],
		now,
	)
	state = generateReviewRepoQuestion(
		t,
		fixture.review,
		state,
		"求"+learningEventEmbeddingTestMarker+"的导数",
		"标准答案 "+learningEventEmbeddingTestMarker,
		`{"score":5,"steps":["求导"]}`,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture.review,
		state,
		"解答过程 "+learningEventEmbeddingTestMarker,
		"g71_embedding_answer_"+fixture.review.userID[:8],
		now,
	)

	runID := state.ActiveRun.ID
	confidence := 0.9

	settled := evaluateReviewRepoItem(
		t,
		fixture.review,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     result,
			Confidence: &confidence,
			Feedback:   "公开反馈 " + learningEventEmbeddingTestMarker,
			Reason:     "内部理由 " + learningEventEmbeddingTestMarker,
			Completion: &ReviewSessionCompletion{
				Result:       result,
				ResultSource: model.ReviewSessionResultSourceModel,
				Confidence:   &confidence,
				FinishedAt:   finishedAt,
			},
		},
		now,
	)

	return settled, runID
}

// learningEventEmbeddingEventRow 是结算写出的汇总学习事件。
type learningEventEmbeddingEventRow struct {
	id string

	subject *string

	educationStage *string

	knowledgePointKey string

	knowledgePointLabel string

	eventType string

	evidenceDirection string

	evidenceStrength string

	confidence float64

	summary string

	sourceType string

	sourceID string

	eventStatus string

	occurredAt time.Time
}

// readLearningEventEmbeddingEvents 读取一场复习写出的全部学习事件。
func readLearningEventEmbeddingEvents(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) []learningEventEmbeddingEventRow {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		`SELECT
			id::text,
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
			source_id::text,
			status,
			occurred_at
		 FROM learning_events
		 WHERE source_type = 'review'
		   AND source_id = $1::uuid
		 ORDER BY created_at, id`,
		sessionID,
	)
	if err != nil {
		t.Fatalf("读取复习汇总事件失败：%v", err)
	}
	defer rows.Close()

	var events []learningEventEmbeddingEventRow

	for rows.Next() {
		var event learningEventEmbeddingEventRow
		if err := rows.Scan(
			&event.id,
			&event.subject,
			&event.educationStage,
			&event.knowledgePointKey,
			&event.knowledgePointLabel,
			&event.eventType,
			&event.evidenceDirection,
			&event.evidenceStrength,
			&event.confidence,
			&event.summary,
			&event.sourceType,
			&event.sourceID,
			&event.eventStatus,
			&event.occurredAt,
		); err != nil {
			t.Fatalf("扫描复习汇总事件失败：%v", err)
		}

		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历复习汇总事件失败：%v", err)
	}

	return events
}

// requireLearningEventEmbeddingOneEvent 读取并断言一场复习只写出一条汇总事件。
func requireLearningEventEmbeddingOneEvent(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) learningEventEmbeddingEventRow {
	t.Helper()

	events := readLearningEventEmbeddingEvents(t, pool, sessionID)
	if len(events) != 1 {
		t.Fatalf("一场复习应只写出 1 条汇总事件，实际 %d 条", len(events))
	}
	if events[0].eventType != "review_summary" {
		t.Fatalf("汇总事件类型应为 review_summary，实际 %q", events[0].eventType)
	}
	if events[0].sourceType != model.LearningEventSourceReview {
		t.Fatalf("汇总事件来源应为 review，实际 %q", events[0].sourceType)
	}

	return events[0]
}

// readLearningEventEmbeddingJob 读取一条事件上的向量化任务行。
func readLearningEventEmbeddingJob(
	t *testing.T,
	pool *pgxpool.Pool,
	learningEventID string,
) *model.LearningEventEmbeddingJob {
	t.Helper()

	var job model.LearningEventEmbeddingJob
	err := pool.QueryRow(
		context.Background(),
		`SELECT `+learningEventEmbeddingJobColumns+`
		 FROM learning_event_embedding_jobs AS job
		 WHERE job.learning_event_id = $1::uuid`,
		learningEventID,
	).Scan(
		&job.ID,
		&job.LearningEventID,
		&job.Status,
		&job.AttemptCount,
		&job.AvailableAt,
		&job.LeaseToken,
		&job.LeaseExpiresAt,
		&job.LastErrorCode,
		&job.FinishedAt,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("读取向量化任务失败：%v", err)
	}

	return &job
}

// learningEventEmbeddingPlanRow 是结算改写过或保持原样的复习计划行。
type learningEventEmbeddingPlanRow struct {
	stage int

	nextReviewAt time.Time

	lastReviewedAt *time.Time

	latestTriggerEventID *string

	version int
}

// readLearningEventEmbeddingPlan 读取一条复习计划的排期字段。
func readLearningEventEmbeddingPlan(
	t *testing.T,
	pool *pgxpool.Pool,
	planID string,
) learningEventEmbeddingPlanRow {
	t.Helper()

	var row learningEventEmbeddingPlanRow
	if err := pool.QueryRow(
		context.Background(),
		`SELECT
			stage,
			next_review_at,
			last_reviewed_at,
			latest_trigger_learning_event_id::text,
			version
		 FROM review_plans
		 WHERE id = $1::uuid`,
		planID,
	).Scan(
		&row.stage,
		&row.nextReviewAt,
		&row.lastReviewedAt,
		&row.latestTriggerEventID,
		&row.version,
	); err != nil {
		t.Fatalf("读取复习计划失败：%v", err)
	}

	return row
}

// TestLearningEventEmbeddingSettlementWritesOneEventAndJob 验证结算事务。
//
// 冻结文档第 24 节与第 27 节：整场复习成功结算时，会话结论、计划的新阶段与新
// 下次时间、恰好一条来源为 review 的汇总学习事件，以及恰好一条待向量化任务，
// 必须在同一个事务里一起可见。
func TestLearningEventEmbeddingSettlementWritesOneEventAndJob(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)

	if state.Session.Status != model.ReviewSessionStatusCompleted {
		t.Fatalf("会话应以 completed 结束，实际 %q", state.Session.Status)
	}
	if state.Session.Result == nil ||
		*state.Session.Result != model.ReviewOutcomePassed {
		t.Fatalf("会话结论应为 passed，实际 %v", state.Session.Result)
	}
	if state.Session.ResultSource == nil ||
		*state.Session.ResultSource != model.ReviewSessionResultSourceModel {
		t.Fatalf("会话结论来源应为 model，实际 %v", state.Session.ResultSource)
	}

	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	// 汇总事件必须落在计划的知识点上，并且带规范化的知识点键与展示名。
	var canonicalKey string
	var displayName string
	var subject string
	var educationStage string
	if err := pool.QueryRow(
		context.Background(),
		`SELECT canonical_key, display_name, subject, education_stage
		 FROM knowledge_points
		 WHERE id = $1::uuid`,
		fixture.review.pointID,
	).Scan(
		&canonicalKey,
		&displayName,
		&subject,
		&educationStage,
	); err != nil {
		t.Fatalf("读取知识点失败：%v", err)
	}

	if event.knowledgePointKey != canonicalKey {
		t.Fatalf(
			"汇总事件应带规范知识点键 %q，实际 %q",
			canonicalKey,
			event.knowledgePointKey,
		)
	}
	if event.knowledgePointLabel != displayName {
		t.Fatalf(
			"汇总事件应带知识点展示名 %q，实际 %q",
			displayName,
			event.knowledgePointLabel,
		)
	}
	if event.subject == nil || *event.subject != subject {
		t.Fatalf("汇总事件学科应为 %q，实际 %v", subject, event.subject)
	}
	if event.educationStage == nil || *event.educationStage != educationStage {
		t.Fatalf("汇总事件学段应为 %q，实际 %v", educationStage, event.educationStage)
	}
	if event.evidenceDirection != model.LearningEventEvidenceDirectionPositive {
		t.Fatalf("通过应写正向证据，实际 %q", event.evidenceDirection)
	}
	if event.eventStatus != model.LearningEventStatusActive {
		t.Fatalf("汇总事件应为 active，实际 %q", event.eventStatus)
	}
	if !event.occurredAt.Equal(now) {
		t.Fatalf("发生时间应为结算时间，实际 %v", event.occurredAt)
	}

	// 隐藏内容只留在题目行与内部读取里：汇总事件是给学生看的摘要。
	for _, hidden := range []string{
		learningEventEmbeddingTestMarker + "的导数",
		"标准答案 " + learningEventEmbeddingTestMarker,
		`"score":5`,
		"内部理由 " + learningEventEmbeddingTestMarker,
		"解答过程 " + learningEventEmbeddingTestMarker,
	} {
		if strings.Contains(event.summary, hidden) {
			t.Fatalf("汇总事件泄漏了隐藏内容 %q：%s", hidden, event.summary)
		}
	}
	if !strings.Contains(event.summary, displayName) {
		t.Fatalf("汇总事件应说明复习的知识点：%s", event.summary)
	}

	job := readLearningEventEmbeddingJob(t, pool, event.id)
	if job == nil {
		t.Fatal("结算应在同一事务里入队一条向量化任务")
	}
	if job.Status != model.LearningEventEmbeddingJobStatusPending {
		t.Fatalf("新任务应为 pending，实际 %q", job.Status)
	}
	if job.AttemptCount != 0 {
		t.Fatalf("新任务不应有领取次数，实际 %d", job.AttemptCount)
	}
	if job.LeaseToken != nil || job.LeaseExpiresAt != nil {
		t.Fatalf("新任务不应带租约：%v / %v", job.LeaseToken, job.LeaseExpiresAt)
	}
	if job.FinishedAt != nil {
		t.Fatalf("新任务不应有结束时间：%v", job.FinishedAt)
	}
	if job.AvailableAt.After(time.Now().UTC()) {
		t.Fatalf("新任务应立即可领取，实际可用时间 %v", job.AvailableAt)
	}

	// 夹具计划默认停在 S1，通过结算按第 11 节的矩阵推进到 S2 并安排 21 天后复习。
	plan := readLearningEventEmbeddingPlan(t, pool, fixture.review.planID)
	if plan.stage != model.ReviewPlanStageShortTermStable {
		t.Fatalf("计划阶段应推进到 S2，实际 %d", plan.stage)
	}
	if expected := now.Add(21 * 24 * time.Hour); !plan.nextReviewAt.Equal(expected) {
		t.Fatalf("下次复习时间应为 21 天后（%v），实际 %v", expected, plan.nextReviewAt)
	}
	if plan.lastReviewedAt == nil || !plan.lastReviewedAt.Equal(now) {
		t.Fatalf("最近复习时间应为结算时间，实际 %v", plan.lastReviewedAt)
	}
	if plan.latestTriggerEventID == nil || *plan.latestTriggerEventID != event.id {
		t.Fatalf("计划应记录触发事件 %q，实际 %v", event.id, plan.latestTriggerEventID)
	}

	// 一条事件只允许一条任务。
	var jobCount int64
	if err := pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*)
		 FROM learning_event_embedding_jobs
		 WHERE learning_event_id = $1::uuid`,
		event.id,
	).Scan(&jobCount); err != nil {
		t.Fatalf("统计向量化任务失败：%v", err)
	}
	if jobCount != 1 {
		t.Fatalf("一条事件应只有 1 条任务，实际 %d 条", jobCount)
	}
}

// TestLearningEventEmbeddingSettlementTwiceKeepsOneEventAndJob 验证重复结算幂等。
//
// 第二次结算必须被拒绝，而且计划、事件和任务都要保持第一次的结果：重复提交
// 不能把学生推进两个阶段，也不能产生第二条任务。
func TestLearningEventEmbeddingSettlementTwiceKeepsOneEventAndJob(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, runID := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)

	first := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)
	planAfterFirst := readLearningEventEmbeddingPlan(t, pool, fixture.review.planID)

	confidence := 0.9
	_, err := fixture.review.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID: fixture.review.userID,
			RunID:  runID,
			Evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewOutcomePassed,
				Confidence: &confidence,
				Feedback:   "重复提交的反馈",
				Completion: &ReviewSessionCompletion{
					Result:       model.ReviewOutcomePassed,
					ResultSource: model.ReviewSessionResultSourceModel,
					Confidence:   &confidence,
					FinishedAt:   now.Add(time.Minute),
				},
				CompletedAt: now.Add(time.Minute),
			},
		},
	)
	if err == nil {
		t.Fatal("重复结算必须被拒绝")
	}
	// 拒绝要来自稳定错误：已经收尾的评价运行不可再写，结算不会退化成数据库错误。
	if !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("重复结算应返回 %v，实际 %v", ErrReviewSessionRunConflict, err)
	}

	second := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)
	if second.id != first.id {
		t.Fatalf("重复结算不应写出第二条事件：%q / %q", first.id, second.id)
	}

	job := readLearningEventEmbeddingJob(t, pool, first.id)
	if job == nil {
		t.Fatal("重复结算不应删除已有任务")
	}

	planAfterSecond := readLearningEventEmbeddingPlan(t, pool, fixture.review.planID)
	if planAfterSecond.stage != planAfterFirst.stage {
		t.Fatalf(
			"重复结算不应再次推进阶段：%d → %d",
			planAfterFirst.stage,
			planAfterSecond.stage,
		)
	}
	if !planAfterSecond.nextReviewAt.Equal(planAfterFirst.nextReviewAt) {
		t.Fatalf(
			"重复结算不应改写下次复习时间：%v → %v",
			planAfterFirst.nextReviewAt,
			planAfterSecond.nextReviewAt,
		)
	}
	if planAfterSecond.version != planAfterFirst.version {
		t.Fatalf(
			"重复结算不应改写计划版本：%d → %d",
			planAfterFirst.version,
			planAfterSecond.version,
		)
	}
}

// TestLearningEventEmbeddingSettlementRollsBackEverything 验证结算原子性。
//
// 让结算的最后几步之一失败：复习计划的最近复习时间不能早于计划创建时间，因此
// 用一个早于计划创建时间的结算时间触发约束错误。已经写进去的汇总事件和向量化
// 任务必须一起回滚，会话也不能被标记为完成——否则会出现"结论已定、事件已写、
// 计划却没推进"的中间状态。
func TestLearningEventEmbeddingSettlementRollsBackEverything(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	early := now.Add(-time.Hour)

	state := startReviewRepoSession(
		t,
		fixture.review,
		"g71_embedding_rollback_"+fixture.review.userID[:8],
		now,
	)
	state = generateReviewRepoQuestion(
		t,
		fixture.review,
		state,
		"回滚验证题",
		"回滚验证答案",
		`{"score":5}`,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture.review,
		state,
		"回滚验证作答",
		"g71_embedding_rollback_answer_"+fixture.review.userID[:8],
		now,
	)

	confidence := 0.9
	_, err := fixture.review.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID: fixture.review.userID,
			RunID:  state.ActiveRun.ID,
			Evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewOutcomePassed,
				Confidence: &confidence,
				Feedback:   "回滚验证反馈",
				Completion: &ReviewSessionCompletion{
					Result:       model.ReviewOutcomePassed,
					ResultSource: model.ReviewSessionResultSourceModel,
					Confidence:   &confidence,
					FinishedAt:   early,
				},
			},
		},
	)
	if err == nil {
		t.Fatal("结算时间早于计划创建时间应被数据库拒绝")
	}

	if events := readLearningEventEmbeddingEvents(
		t,
		pool,
		state.Session.ID,
	); len(events) != 0 {
		t.Fatalf("结算失败后不应留下汇总事件，实际 %d 条", len(events))
	}

	// 任务挂在事件上，所以这里按"这场复习写出的全部任务"来数：结算回滚之后
	// 一条都不应该存在，包括虽然写了事件但没来得及写任务的那种半成品。
	jobCount := countReviewRepoRows(
		t,
		pool,
		`SELECT COUNT(*)
		 FROM learning_event_embedding_jobs AS job
		 JOIN learning_events AS event ON event.id = job.learning_event_id
		 WHERE event.source_type = 'review'
		   AND event.source_id = $1::uuid`,
		state.Session.ID,
	)
	if jobCount != 0 {
		t.Fatalf("结算失败后不应留下向量化任务，实际 %d 条", jobCount)
	}

	var sessionStatus string
	if err := pool.QueryRow(
		context.Background(),
		`SELECT status
		 FROM review_sessions
		 WHERE id = $1::uuid`,
		state.Session.ID,
	).Scan(&sessionStatus); err != nil {
		t.Fatalf("读取会话状态失败：%v", err)
	}
	if sessionStatus == model.ReviewSessionStatusCompleted {
		t.Fatal("结算失败后会话不应被标记为完成")
	}

	plan := readLearningEventEmbeddingPlan(t, pool, fixture.review.planID)
	if plan.stage != model.ReviewPlanStageInitialMastery {
		t.Fatalf("结算失败后计划阶段不应变化，实际 %d", plan.stage)
	}
	if plan.lastReviewedAt != nil {
		t.Fatalf("结算失败后不应记录最近复习时间：%v", plan.lastReviewedAt)
	}
	if plan.latestTriggerEventID != nil {
		t.Fatalf("结算失败后不应记录触发事件：%v", plan.latestTriggerEventID)
	}
}

// TestLearningEventEmbeddingEnqueueIsUniquePerEvent 验证同一事件只入队一次。
func TestLearningEventEmbeddingEnqueueIsUniquePerEvent(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("开启事务失败：%v", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	created, err := enqueueLearningEventEmbeddingJobInTx(ctx, tx, event.id)
	if err != nil {
		t.Fatalf("重复入队不应报错：%v", err)
	}
	if created {
		t.Fatal("重复入队不应新建任务")
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("提交事务失败：%v", err)
	}

	var jobCount int64
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*)
		 FROM learning_event_embedding_jobs
		 WHERE learning_event_id = $1::uuid`,
		event.id,
	).Scan(&jobCount); err != nil {
		t.Fatalf("统计向量化任务失败：%v", err)
	}
	if jobCount != 1 {
		t.Fatalf("重复入队后应仍然只有 1 条任务，实际 %d 条", jobCount)
	}

	// 非法编号要在绑定参数之前就被拒绝，不能靠数据库的 uuid 转换报错。
	invalidTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("开启事务失败：%v", err)
	}
	defer func() {
		_ = invalidTx.Rollback(ctx)
	}()

	if _, err := enqueueLearningEventEmbeddingJobInTx(
		ctx,
		invalidTx,
		"not-a-uuid",
	); !errors.Is(err, ErrLearningEventEmbeddingInvalidInput) {
		t.Fatalf("非法事件编号应返回 %v，实际 %v", ErrLearningEventEmbeddingInvalidInput, err)
	}

	if _, err := enqueueLearningEventEmbeddingJobInTx(
		ctx,
		invalidTx,
		"",
	); !errors.Is(err, ErrLearningEventEmbeddingInvalidInput) {
		t.Fatalf("空事件编号应返回 %v，实际 %v", ErrLearningEventEmbeddingInvalidInput, err)
	}
}

// TestLearningEventEmbeddingJobStateConstraints 验证任务状态与租约的数据库约束。
func TestLearningEventEmbeddingJobStateConstraints(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	// 一条事件只允许一条任务：唯一约束挡住第二条。
	_, err := pool.Exec(
		ctx,
		`INSERT INTO learning_event_embedding_jobs (learning_event_id)
		 VALUES ($1::uuid)`,
		event.id,
	)
	assertLearningEventSchemaError(
		t,
		err,
		"23505",
		"learning_event_embedding_jobs_learning_event_id_key",
	)

	// 完成态必须没有租约并且有结束时间：只改状态是写不进去的。
	_, err = pool.Exec(
		ctx,
		`UPDATE learning_event_embedding_jobs
		 SET status = 'completed',
			lease_token = gen_random_uuid()
		 WHERE learning_event_id = $1::uuid`,
		event.id,
	)
	assertLearningEventSchemaError(
		t,
		err,
		"23514",
		"learning_event_embedding_jobs_state_check",
	)

	// 领取态必须有租约和领取次数。
	_, err = pool.Exec(
		ctx,
		`UPDATE learning_event_embedding_jobs
		 SET status = 'processing'
		 WHERE learning_event_id = $1::uuid`,
		event.id,
	)
	assertLearningEventSchemaError(
		t,
		err,
		"23514",
		"learning_event_embedding_jobs_state_check",
	)
}

// TestLearningEventEmbeddingClaimNext 验证领取、独占与过期租约接管。
func TestLearningEventEmbeddingClaimNext(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	claimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if claimed == nil {
		t.Fatal("结算后的任务应可被领取")
	}
	if claimed.LearningEventID != event.id {
		t.Fatalf("领取到的任务应指向汇总事件 %q，实际 %q", event.id, claimed.LearningEventID)
	}
	if claimed.Status != model.LearningEventEmbeddingJobStatusProcessing {
		t.Fatalf("领取后应为 processing，实际 %q", claimed.Status)
	}
	if claimed.AttemptCount != 1 {
		t.Fatalf("首次领取后领取次数应为 1，实际 %d", claimed.AttemptCount)
	}
	if claimed.LeaseToken == nil || *claimed.LeaseToken == "" {
		t.Fatal("领取后必须持有租约令牌")
	}
	if claimed.LeaseExpiresAt == nil {
		t.Fatal("领取后必须有租约到期时间")
	}

	// 只有一条任务：被租用之后没有别的任务可领。
	second, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("再次领取不应报错：%v", err)
	}
	if second != nil {
		t.Fatalf("没有可领取的任务时应返回空，实际 %+v", second)
	}

	// 模拟工作进程崩溃：租约过期后其他实例可以接管，并留下过期错误码。
	if _, err := pool.Exec(
		ctx,
		`UPDATE learning_event_embedding_jobs
		 SET lease_expires_at = NOW() - INTERVAL '1 second'
		 WHERE id = $1::uuid`,
		claimed.ID,
	); err != nil {
		t.Fatalf("过期租约失败：%v", err)
	}

	takeover, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("接管过期租约失败：%v", err)
	}
	if takeover == nil {
		t.Fatal("租约过期后任务应可被接管")
	}
	if takeover.AttemptCount != 2 {
		t.Fatalf("接管后领取次数应为 2，实际 %d", takeover.AttemptCount)
	}
	if takeover.LeaseToken == nil || *takeover.LeaseToken == *claimed.LeaseToken {
		t.Fatal("接管必须换发新的租约令牌")
	}
	if takeover.LastErrorCode == nil || *takeover.LastErrorCode != "lease_expired" {
		t.Fatalf("接管应记录租约过期，实际 %v", takeover.LastErrorCode)
	}

	// 原持有者的收尾必须失败：租约已经不属于它。
	if err := fixture.repository.Finish(ctx, *claimed, false); !errors.Is(
		err,
		ErrLearningEventEmbeddingJobLeaseLost,
	) {
		t.Fatalf("过期持有者收尾应返回租约丢失，实际 %v", err)
	}
}

// TestLearningEventEmbeddingClaimNextValidatesLease 验证租约时长边界。
func TestLearningEventEmbeddingClaimNextValidatesLease(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createLearningEventEmbeddingFixture(t, pool, time.Now().UTC())

	for _, lease := range []time.Duration{
		0,
		-1,
		learningEventEmbeddingMaxLease + time.Second,
		time.Millisecond,
	} {
		if _, err := fixture.repository.ClaimNext(
			context.Background(),
			lease,
		); !errors.Is(err, ErrLearningEventEmbeddingInvalidInput) {
			t.Fatalf("租约 %v 应被拒绝，实际 %v", lease, err)
		}
	}
}

// TestLearningEventEmbeddingFinishAndRetry 验证完成、重试与终态。
func TestLearningEventEmbeddingFinishAndRetry(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	first, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if first == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	// 外部服务失败：按错误码与退避时间重新排队，租约立刻释放。
	if err := fixture.repository.Retry(
		ctx,
		*first,
		"embedding_unavailable",
		time.Hour,
	); err != nil {
		t.Fatalf("安排重试失败：%v", err)
	}

	retried := readLearningEventEmbeddingJob(t, pool, event.id)
	if retried == nil {
		t.Fatal("重试不应删除任务")
	}
	if retried.Status != model.LearningEventEmbeddingJobStatusPending {
		t.Fatalf("重试后应回到 pending，实际 %q", retried.Status)
	}
	if retried.LeaseToken != nil || retried.LeaseExpiresAt != nil {
		t.Fatal("重试必须释放租约")
	}
	if retried.LastErrorCode == nil ||
		*retried.LastErrorCode != "embedding_unavailable" {
		t.Fatalf("重试应记录安全错误码，实际 %v", retried.LastErrorCode)
	}
	if !retried.AvailableAt.After(time.Now().UTC()) {
		t.Fatalf("退避期间任务不应可用，实际可用时间 %v", retried.AvailableAt)
	}

	// 退避未到：领取不到，任务不会丢掉。
	unavailable, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("退避期间领取不应报错：%v", err)
	}
	if unavailable != nil {
		t.Fatalf("退避期间不应领取到任务：%+v", unavailable)
	}

	// 把可用时间拨到过去，模拟退避结束。
	if _, err := pool.Exec(
		ctx,
		`UPDATE learning_event_embedding_jobs
		 SET available_at = NOW() - INTERVAL '1 second'
		 WHERE id = $1::uuid`,
		first.ID,
	); err != nil {
		t.Fatalf("提前可用时间失败：%v", err)
	}

	second, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("退避结束后领取失败：%v", err)
	}
	if second == nil {
		t.Fatal("退避结束后应能再次领取")
	}
	if second.AttemptCount != 2 {
		t.Fatalf("第二次领取后领取次数应为 2，实际 %d", second.AttemptCount)
	}
	if second.LastErrorCode == nil || *second.LastErrorCode != "embedding_unavailable" {
		t.Fatalf("再次领取应保留上次错误码，实际 %v", second.LastErrorCode)
	}

	if err := fixture.repository.Finish(ctx, *second, false); err != nil {
		t.Fatalf("标记完成失败：%v", err)
	}

	finished := readLearningEventEmbeddingJob(t, pool, event.id)
	if finished == nil {
		t.Fatal("完成后任务行应保留")
	}
	if finished.Status != model.LearningEventEmbeddingJobStatusCompleted {
		t.Fatalf("完成后应为 completed，实际 %q", finished.Status)
	}
	if !model.LearningEventEmbeddingJobStatusTerminal(finished.Status) {
		t.Fatalf("completed 应是终态，实际 %q", finished.Status)
	}
	if finished.LeaseToken != nil || finished.LeaseExpiresAt != nil {
		t.Fatal("完成后必须释放租约")
	}
	if finished.FinishedAt == nil {
		t.Fatal("完成后必须有结束时间")
	}

	// 终态任务不会被再次领取，重复收尾也不会改写结果。
	reclaimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取终态任务不应报错：%v", err)
	}
	if reclaimed != nil {
		t.Fatalf("终态任务不应被再次领取：%+v", reclaimed)
	}

	if err := fixture.repository.Finish(ctx, *second, false); !errors.Is(
		err,
		ErrLearningEventEmbeddingJobLeaseLost,
	) {
		t.Fatalf("重复收尾应返回租约丢失，实际 %v", err)
	}

	reloaded := readLearningEventEmbeddingJob(t, pool, event.id)
	if reloaded == nil || reloaded.FinishedAt == nil ||
		!reloaded.FinishedAt.Equal(*finished.FinishedAt) {
		t.Fatal("重复收尾不应改写结束时间")
	}
}

// TestLearningEventEmbeddingSkipMarksTerminal 验证不需要向量的事件也能收尾。
func TestLearningEventEmbeddingSkipMarksTerminal(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	job, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if job == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	if err := fixture.repository.Finish(ctx, *job, true); err != nil {
		t.Fatalf("跳过任务失败：%v", err)
	}

	skipped := readLearningEventEmbeddingJob(t, pool, event.id)
	if skipped == nil || skipped.Status != model.LearningEventEmbeddingJobStatusSkipped {
		t.Fatalf("跳过应为 skipped 终态，实际 %+v", skipped)
	}
	if !model.LearningEventEmbeddingJobStatusTerminal(skipped.Status) {
		t.Fatalf("skipped 应是终态，实际 %q", skipped.Status)
	}
}

// TestLearningEventEmbeddingRetryValidatesInput 验证重试参数边界。
func TestLearningEventEmbeddingRetryValidatesInput(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createLearningEventEmbeddingFixture(t, pool, time.Now().UTC())

	ctx := context.Background()

	job, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务不应报错：%v", err)
	}
	if job != nil {
		t.Fatalf("没有任务时应返回空，实际 %+v", job)
	}

	for _, test := range []struct {
		name      string
		errorCode string
		delay     time.Duration
	}{
		{name: "空错误码", errorCode: "  ", delay: time.Minute},
		{
			name:      "错误码超长",
			errorCode: strings.Repeat("e", learningEventEmbeddingErrorCodeMax+1),
			delay:     time.Minute,
		},
		{name: "负退避", errorCode: "embedding_error", delay: -time.Second},
		{
			name:      "退避超上限",
			errorCode: "embedding_error",
			delay:     learningEventEmbeddingMaxRetryWait + time.Second,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := fixture.repository.Retry(
				ctx,
				model.LearningEventEmbeddingJob{
					ID:         "11111111-1111-1111-1111-111111111111",
					LeaseToken: reviewPlanTestPointer("22222222-2222-2222-2222-222222222222"),
				},
				test.errorCode,
				test.delay,
			); !errors.Is(err, ErrLearningEventEmbeddingInvalidInput) {
				t.Fatalf("参数不合法应返回 %v，实际 %v", ErrLearningEventEmbeddingInvalidInput, err)
			}
		})
	}

	if err := fixture.repository.Retry(
		ctx,
		model.LearningEventEmbeddingJob{
			ID: "11111111-1111-1111-1111-111111111111",
		},
		"embedding_error",
		time.Minute,
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("没有租约的重试应返回租约丢失，实际 %v", err)
	}
}

// TestLearningEventEmbeddingGetSource 验证向量化输入与事件存在性。
func TestLearningEventEmbeddingGetSource(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	source, err := fixture.repository.GetSource(context.Background(), event.id)
	if err != nil {
		t.Fatalf("读取向量化来源失败：%v", err)
	}
	if source.EventID != event.id {
		t.Fatalf("来源事件编号应为 %q，实际 %q", event.id, source.EventID)
	}
	if source.UserID != fixture.review.userID {
		t.Fatalf("来源用户应为 %q，实际 %q", fixture.review.userID, source.UserID)
	}
	if source.KnowledgePointKey != event.knowledgePointKey {
		t.Fatalf(
			"来源知识点键应为 %q，实际 %q",
			event.knowledgePointKey,
			source.KnowledgePointKey,
		)
	}
	if source.KnowledgePointLabel != event.knowledgePointLabel {
		t.Fatalf(
			"来源知识点名应为 %q，实际 %q",
			event.knowledgePointLabel,
			source.KnowledgePointLabel,
		)
	}
	if source.Summary != event.summary {
		t.Fatalf("来源摘要应为 %q，实际 %q", event.summary, source.Summary)
	}
	if source.EvidenceDirection != event.evidenceDirection {
		t.Fatalf(
			"来源证据方向应为 %q，实际 %q",
			event.evidenceDirection,
			source.EvidenceDirection,
		)
	}
	if source.Subject == nil || *source.Subject != *event.subject {
		t.Fatalf("来源学科应为 %v，实际 %v", event.subject, source.Subject)
	}
	if source.EducationStage == nil ||
		*source.EducationStage != *event.educationStage {
		t.Fatalf("来源学段应为 %v，实际 %v", event.educationStage, source.EducationStage)
	}

	// 向量化输入里不能出现学生原文、隐藏答案或内部理由。
	for _, hidden := range []string{
		learningEventEmbeddingTestMarker + "的导数",
		"标准答案 " + learningEventEmbeddingTestMarker,
		"内部理由 " + learningEventEmbeddingTestMarker,
		"解答过程 " + learningEventEmbeddingTestMarker,
	} {
		if strings.Contains(source.Summary, hidden) {
			t.Fatalf("向量化输入泄漏了隐藏内容 %q：%s", hidden, source.Summary)
		}
	}

	if _, err := fixture.repository.GetSource(
		context.Background(),
		"33333333-3333-3333-3333-333333333333",
	); !errors.Is(err, ErrLearningEventEmbeddingSourceNotFound) {
		t.Fatalf("事件不存在应返回 %v，实际 %v", ErrLearningEventEmbeddingSourceNotFound, err)
	}

	if _, err := fixture.repository.GetSource(
		context.Background(),
		"not-a-uuid",
	); !errors.Is(err, ErrLearningEventEmbeddingInvalidInput) {
		t.Fatalf("非法编号应返回 %v，实际 %v", ErrLearningEventEmbeddingInvalidInput, err)
	}
}

// learningEventEmbeddingStoredVector 是学习事件行上已持久化的向量与模型版本。
type learningEventEmbeddingStoredVector struct {
	values []float32

	model *string

	version *string

	updatedAt time.Time
}

// readLearningEventEmbeddingStoredVector 读取一条学习事件已写入的向量字段。
func readLearningEventEmbeddingStoredVector(
	t *testing.T,
	pool *pgxpool.Pool,
	eventID string,
) learningEventEmbeddingStoredVector {
	t.Helper()

	var (
		embeddingText *string

		stored learningEventEmbeddingStoredVector
	)

	err := pool.QueryRow(
		context.Background(),
		`SELECT
			embedding::text,
			embedding_model,
			embedding_version,
			updated_at
		 FROM learning_events
		 WHERE id = $1::uuid`,
		eventID,
	).Scan(
		&embeddingText,
		&stored.model,
		&stored.version,
		&stored.updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("学习事件 %s 应存在", eventID)
	}
	if err != nil {
		t.Fatalf("读取学习事件向量失败：%v", err)
	}

	if embeddingText != nil {
		var embedding pgvector.Vector
		if err := embedding.Parse(*embeddingText); err != nil {
			t.Fatalf("解析学习事件向量失败：%v", err)
		}
		stored.values = embedding.Slice()
	}

	return stored
}

// requireLearningEventEmbeddingVector 断言持久化的向量与期望逐元素一致。
func requireLearningEventEmbeddingVector(
	t *testing.T,
	actual []float32,
	expected []float32,
) {
	t.Helper()

	if len(actual) != len(expected) {
		t.Fatalf("向量维度应为 %d，实际 %d", len(expected), len(actual))
	}
	for index, value := range expected {
		if actual[index] != value {
			t.Fatalf(
				"向量第 %d 个分量应为 %v，实际 %v",
				index,
				value,
				actual[index],
			)
		}
	}
}

// learningEventEmbeddingRepositoryVector 构造一组分量相同、便于区分的 1024 维向量。
//
// 取值都取二进制可精确表示的分数：向量经 PostgreSQL 往返后必须逐位相等，否则
// "哪一方的结果被写进去了"就无法用相等断言来判定。
func learningEventEmbeddingRepositoryVector(fill float32) []float32 {
	vector := make([]float32, 1024)
	for index := range vector {
		vector[index] = fill
	}

	return vector
}

// expireLearningEventEmbeddingLease 把一条任务的租约拨到过去，模拟持有者卡住。
func expireLearningEventEmbeddingLease(
	t *testing.T,
	pool *pgxpool.Pool,
	jobID string,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		`UPDATE learning_event_embedding_jobs
		 SET lease_expires_at = NOW() - INTERVAL '1 second'
		 WHERE id = $1::uuid`,
		jobID,
	); err != nil {
		t.Fatalf("过期租约失败：%v", err)
	}
}

// TestLearningEventEmbeddingCompleteWithEmbedding 验证带租约的原子写回与完成。
//
// 冻结语义：租约核对、向量写入与任务收尾必须同进同退。租约不属于调用方时既不能
// 写事件也不能完成任务；参数非法时连事务都不该开始。
func TestLearningEventEmbeddingCompleteWithEmbedding(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	claimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if claimed == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	// 向量参数非法：不得开始事务，事件与任务都不变。
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*claimed,
		learningEventEmbeddingRepositoryVector(0.25)[:3],
		"text-embedding-v4",
		"1024-v1",
	); !errors.Is(err, ErrLearningEventInvalidEmbedding) {
		t.Fatalf("非法向量应返回 %v，实际 %v", ErrLearningEventInvalidEmbedding, err)
	}

	invalid := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if invalid.values != nil || invalid.model != nil || invalid.version != nil {
		t.Fatal("非法向量的原子完成不得写入事件")
	}

	heldJob := readLearningEventEmbeddingJob(t, pool, event.id)
	if heldJob == nil ||
		heldJob.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		heldJob.LeaseToken == nil ||
		*heldJob.LeaseToken != *claimed.LeaseToken {
		t.Fatalf("非法向量的原子完成不得改动任务：%+v", heldJob)
	}

	// 调用方快照的事件编号与锁定到的任务行不一致：不得写入。
	mismatched := *claimed
	mismatched.LearningEventID = "55555555-5555-4555-8555-555555555555"

	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		mismatched,
		learningEventEmbeddingRepositoryVector(0.25),
		"text-embedding-v4",
		"1024-v1",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("事件编号不一致应返回租约丢失，实际 %v", err)
	}

	mismatchedEvent := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if mismatchedEvent.values != nil {
		t.Fatal("事件编号不一致时不得写入事件")
	}

	// 非空但格式非法的令牌不可能匹配任何持有者：必须提前转成稳定的租约丢失错误，
	// 而不是把它交给 PostgreSQL 的 ::uuid，让 22P02 泄漏成调用方无法判定的错误。
	for _, token := range []string{
		"lease-token-not-a-uuid",
		"zzzzzzzz-zzzz-zzzz-zzzz-zzzzzzzzzzzz",
	} {
		malformed := *claimed
		malformed.LeaseToken = &token

		if err := fixture.repository.CompleteWithEmbedding(
			ctx,
			malformed,
			learningEventEmbeddingRepositoryVector(0.25),
			"text-embedding-v4",
			"1024-v1",
		); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
			t.Fatalf("非法令牌 %q 应返回租约丢失，实际 %v", token, err)
		}
	}

	// 没有令牌与非法令牌同义：都不构成"当前持有者"。
	missingToken := *claimed
	missingToken.LeaseToken = nil

	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		missingToken,
		learningEventEmbeddingRepositoryVector(0.25),
		"text-embedding-v4",
		"1024-v1",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("缺少令牌应返回租约丢失，实际 %v", err)
	}

	afterTokenChecks := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if afterTokenChecks.values != nil {
		t.Fatal("非法令牌不得写入事件")
	}

	stillHeld := readLearningEventEmbeddingJob(t, pool, event.id)
	if stillHeld == nil ||
		stillHeld.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		stillHeld.LeaseToken == nil ||
		*stillHeld.LeaseToken != *claimed.LeaseToken {
		t.Fatalf("非法令牌不得改动任务：%+v", stillHeld)
	}

	// 当前持有者正常完成：事件获得向量，任务进入 completed 终态并清空租约。
	vector := learningEventEmbeddingRepositoryVector(0.25)
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*claimed,
		vector,
		"text-embedding-v4",
		"1024-v1",
	); err != nil {
		t.Fatalf("原子完成失败：%v", err)
	}

	stored := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, stored.values, vector)

	if stored.model == nil || *stored.model != "text-embedding-v4" ||
		stored.version == nil || *stored.version != "1024-v1" {
		t.Fatalf("模型与版本没有写入：%v %v", stored.model, stored.version)
	}
	if !stored.updatedAt.After(event.occurredAt) {
		t.Fatalf("写完向量应推进事件更新时间，实际 %v", stored.updatedAt)
	}

	finished := readLearningEventEmbeddingJob(t, pool, event.id)
	if finished == nil || finished.Status != model.LearningEventEmbeddingJobStatusCompleted {
		t.Fatalf("原子完成后任务应为 completed：%+v", finished)
	}
	if !model.LearningEventEmbeddingJobStatusTerminal(finished.Status) {
		t.Fatalf("completed 应是终态，实际 %q", finished.Status)
	}
	if finished.LeaseToken != nil || finished.LeaseExpiresAt != nil {
		t.Fatal("原子完成后必须释放租约")
	}
	if finished.FinishedAt == nil {
		t.Fatal("原子完成后必须有结束时间")
	}

	// 重复完成：返回租约丢失，且不改写终态任务与已持久化的向量。
	finishedAt := *finished.FinishedAt

	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*claimed,
		learningEventEmbeddingRepositoryVector(0.5),
		"text-embedding-v4",
		"other-version",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("重复完成应返回租约丢失，实际 %v", err)
	}

	repeated := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, repeated.values, vector)

	if repeated.version == nil || *repeated.version != "1024-v1" {
		t.Fatalf("重复完成不得改写模型版本：%v", repeated.version)
	}

	reloaded := readLearningEventEmbeddingJob(t, pool, event.id)
	if reloaded == nil || reloaded.FinishedAt == nil ||
		!reloaded.FinishedAt.Equal(finishedAt) {
		t.Fatal("重复完成不得改写结束时间")
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingTakeover 验证被接管后旧持有者写不进。
//
// 两名持有者用两组可区分的向量与版本竞争同一个任务：接管换发令牌后，旧令牌既不能
// 写入事件，也不能把任务标成完成；新持有者写入的结果不会被旧结果覆盖。
func TestLearningEventEmbeddingCompleteWithEmbeddingTakeover(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	stalled, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if stalled == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	expireLearningEventEmbeddingLease(t, pool, stalled.ID)

	takeover, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("接管过期租约失败：%v", err)
	}
	if takeover == nil {
		t.Fatal("租约过期后任务应可被接管")
	}
	if takeover.LeaseToken == nil || *takeover.LeaseToken == *stalled.LeaseToken {
		t.Fatal("接管必须换发新的租约令牌")
	}

	// 接管已经完成但还没有写入：旧持有者此刻就不能动事件，也不能收尾任务。
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*stalled,
		learningEventEmbeddingRepositoryVector(0.125),
		"text-embedding-v4",
		"version-a",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("被接管的旧持有者应返回租约丢失，实际 %v", err)
	}

	untouched := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if untouched.values != nil || untouched.model != nil {
		t.Fatal("旧持有者被接管后不得写入事件")
	}

	taken := readLearningEventEmbeddingJob(t, pool, event.id)
	if taken == nil ||
		taken.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		taken.LeaseToken == nil ||
		*taken.LeaseToken != *takeover.LeaseToken {
		t.Fatalf("任务应仍属于接管者：%+v", taken)
	}

	// 接管者正常完成：写入的是它自己的向量与版本。
	winnerVector := learningEventEmbeddingRepositoryVector(0.5)
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*takeover,
		winnerVector,
		"text-embedding-v4",
		"version-b",
	); err != nil {
		t.Fatalf("接管者原子完成失败：%v", err)
	}

	persisted := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, persisted.values, winnerVector)

	if persisted.version == nil || *persisted.version != "version-b" {
		t.Fatalf("应持久化接管者的版本，实际 %v", persisted.version)
	}

	winner := readLearningEventEmbeddingJob(t, pool, event.id)
	if winner == nil || winner.Status != model.LearningEventEmbeddingJobStatusCompleted {
		t.Fatalf("任务应由接管者完成：%+v", winner)
	}
	if winner.FinishedAt == nil {
		t.Fatal("接管者完成后必须有结束时间")
	}

	finishedAt := *winner.FinishedAt

	// 接管者完成之后旧持有者再来一次：仍然写不进、完不成。
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*stalled,
		learningEventEmbeddingRepositoryVector(0.125),
		"text-embedding-v4",
		"version-a",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("终态任务上的旧令牌应返回租约丢失，实际 %v", err)
	}

	afterTakeover := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, afterTakeover.values, winnerVector)

	if afterTakeover.version == nil || *afterTakeover.version != "version-b" {
		t.Fatal("旧持有者不得覆盖新持有者写入的版本")
	}

	reloaded := readLearningEventEmbeddingJob(t, pool, event.id)
	if reloaded == nil || reloaded.FinishedAt == nil ||
		!reloaded.FinishedAt.Equal(finishedAt) {
		t.Fatal("旧持有者不得改写接管者的结束时间")
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingExpiredLease 验证到期未被接管仍可完成。
//
// 冻结语义是"当前令牌所有权"：租约到期只表示别的实例可以接管，不表示当前持有者
// 已经出局。没有竞争者时，它仍然可以完成合法的状态转换。
func TestLearningEventEmbeddingCompleteWithEmbeddingExpiredLease(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	expired, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if expired == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	expireLearningEventEmbeddingLease(t, pool, expired.ID)

	vector := learningEventEmbeddingRepositoryVector(0.75)
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*expired,
		vector,
		"text-embedding-v4",
		"1024-v1",
	); err != nil {
		t.Fatalf("到期但未被接管的持有者应能完成：%v", err)
	}

	stored := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, stored.values, vector)

	finished := readLearningEventEmbeddingJob(t, pool, event.id)
	if finished == nil || finished.Status != model.LearningEventEmbeddingJobStatusCompleted {
		t.Fatalf("到期持有者完成后任务应为 completed：%+v", finished)
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingDeletedEvent 验证事件消失后不留下终态任务。
//
// 事件表与任务表之间是 ON DELETE CASCADE：事件被删除时任务行一起消失，因此
// "任务还在、事件不在"在本 schema 下不可构造。调用方看到的是租约丢失，且库里
// 不会留下任何"任务已完成但没有向量"的痕迹。
func TestLearningEventEmbeddingCompleteWithEmbeddingDeletedEvent(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	claimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if claimed == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	if _, err := pool.Exec(
		ctx,
		`DELETE FROM learning_events WHERE id = $1::uuid`,
		event.id,
	); err != nil {
		t.Fatalf("删除学习事件失败：%v", err)
	}

	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*claimed,
		learningEventEmbeddingRepositoryVector(0.25),
		"text-embedding-v4",
		"1024-v1",
	); !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("事件消失后应返回租约丢失，实际 %v", err)
	}

	if remaining := readLearningEventEmbeddingJob(t, pool, event.id); remaining != nil {
		t.Fatalf("事件消失后不应残留任务行：%+v", remaining)
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingRejectsStaleTokenFirst 验证过期令牌不碰事件行。
//
// 只靠"收尾语句带令牌条件 + 事务回滚"也能挡住旧持有者，但那样它会先拿事件行做一次
// 注定回滚的写入，把事件行锁住一小会儿。这里让另一个连接先锁住事件行：带令牌条件的
// 锁定语句查不到匹配行会立刻返回租约丢失；若锁定语句漏了令牌条件，调用会先卡在
// 事件行锁上直到上下文超时。
func TestLearningEventEmbeddingCompleteWithEmbeddingRejectsStaleTokenFirst(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	stalled, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if stalled == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	expireLearningEventEmbeddingLease(t, pool, stalled.ID)

	takeover, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("接管过期租约失败：%v", err)
	}
	if takeover == nil {
		t.Fatal("租约过期后任务应可被接管")
	}

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("占用测试连接失败：%v", err)
	}
	defer holder.Release()

	blocking, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("开启占锁事务失败：%v", err)
	}
	defer func() {
		_ = blocking.Rollback(ctx)
	}()

	var lockedEventID string
	if err := blocking.QueryRow(
		ctx,
		`SELECT id::text
		 FROM learning_events
		 WHERE id = $1::uuid
		 FOR UPDATE`,
		event.id,
	).Scan(&lockedEventID); err != nil {
		t.Fatalf("锁定事件行失败：%v", err)
	}

	blockedCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	err = fixture.repository.CompleteWithEmbedding(
		blockedCtx,
		*stalled,
		learningEventEmbeddingRepositoryVector(0.125),
		"text-embedding-v4",
		"version-a",
	)
	if !errors.Is(err, ErrLearningEventEmbeddingJobLeaseLost) {
		t.Fatalf("过期令牌应立即返回租约丢失，实际 %v", err)
	}

	untouched := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if untouched.values != nil || untouched.model != nil || untouched.version != nil {
		t.Fatal("过期令牌不得触碰事件行")
	}

	held := readLearningEventEmbeddingJob(t, pool, event.id)
	if held == nil ||
		held.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		held.LeaseToken == nil ||
		*held.LeaseToken != *takeover.LeaseToken {
		t.Fatalf("任务应仍属于接管者：%+v", held)
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingAwaitsJobLock 验证先锁任务行再动事件。
//
// 另一个连接持有任务行锁时，原子完成必须一直等锁，不会越过锁去写事件。若实现把
// 事件写入挪到加锁之前，这条测试会直接失败。
func TestLearningEventEmbeddingCompleteWithEmbeddingAwaitsJobLock(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	claimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if claimed == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("占用测试连接失败：%v", err)
	}
	defer holder.Release()

	blocking, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("开启占锁事务失败：%v", err)
	}
	defer func() {
		_ = blocking.Rollback(ctx)
	}()

	var lockedID string
	if err := blocking.QueryRow(
		ctx,
		`SELECT id::text
		 FROM learning_event_embedding_jobs
		 WHERE id = $1::uuid
		 FOR UPDATE`,
		claimed.ID,
	).Scan(&lockedID); err != nil {
		t.Fatalf("锁定任务行失败：%v", err)
	}

	// 锁一直握在测试手里：原子完成只能等到上下文超时，绝不会先写事件。
	blockedCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	err = fixture.repository.CompleteWithEmbedding(
		blockedCtx,
		*claimed,
		learningEventEmbeddingRepositoryVector(0.25),
		"text-embedding-v4",
		"1024-v1",
	)
	if err == nil {
		t.Fatal("任务行被他人锁住时原子完成不应成功")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待任务行锁应因上下文超时结束，实际 %v", err)
	}

	untouched := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	if untouched.values != nil || untouched.model != nil || untouched.version != nil {
		t.Fatal("没有拿到任务行锁之前不得写入事件")
	}

	held := readLearningEventEmbeddingJob(t, pool, event.id)
	if held == nil ||
		held.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		held.LeaseToken == nil ||
		*held.LeaseToken != *claimed.LeaseToken {
		t.Fatalf("拿不到锁的原子完成不得改动任务：%+v", held)
	}
}

// TestLearningEventEmbeddingCompleteWithEmbeddingRollsBackOnEventWriteFailure 验证事件写入失败时整体回滚。
//
// 另一个连接一直握着重写事件行的锁，原子完成会卡在事件 UPDATE 上直到上下文超时。此时它
// 已经拿到了任务行锁：必须整体回滚，任务原样留在持有者手里，事件保持旧向量，不能出现
// "任务已完成但没有新向量"或"向量写了一半"的残留。释放锁后同一持有者重做即成功，说明
// 那次失败尝试没有留下任何副作用。
func TestLearningEventEmbeddingCompleteWithEmbeddingRollsBackOnEventWriteFailure(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := createLearningEventEmbeddingFixture(t, pool, now)

	state, _ := settleLearningEventEmbeddingSession(
		t,
		fixture,
		now,
		model.ReviewOutcomePassed,
		now,
	)
	event := requireLearningEventEmbeddingOneEvent(t, pool, state.Session.ID)

	ctx := context.Background()

	claimed, err := fixture.repository.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatalf("领取任务失败：%v", err)
	}
	if claimed == nil {
		t.Fatal("结算后的任务应可被领取")
	}

	// 先给事件写一份可区分的旧向量：写入失败后它必须原样保留。
	previous := learningEventEmbeddingRepositoryVector(0.5)
	if _, err := pool.Exec(
		ctx,
		`UPDATE learning_events
		 SET
			embedding = $2::text::vector,
			embedding_model = 'version-before',
			embedding_version = 'version-before'
		 WHERE id = $1::uuid`,
		event.id,
		pgvector.NewVector(previous).String(),
	); err != nil {
		t.Fatalf("预置旧向量失败：%v", err)
	}

	before := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, before.values, previous)
	if before.model == nil || *before.model != "version-before" {
		t.Fatalf("预置旧向量失败：%v", before.model)
	}

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("占用测试连接失败：%v", err)
	}
	defer holder.Release()

	blocking, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("开启占锁事务失败：%v", err)
	}
	defer func() {
		_ = blocking.Rollback(ctx)
	}()

	var lockedEventID string
	if err := blocking.QueryRow(
		ctx,
		`SELECT id::text
		 FROM learning_events
		 WHERE id = $1::uuid
		 FOR UPDATE`,
		event.id,
	).Scan(&lockedEventID); err != nil {
		t.Fatalf("锁定事件行失败：%v", err)
	}

	// 令牌合法、任务行锁能拿到，所以调用一定会推进到事件 UPDATE 并卡在这里。
	blockedCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	err = fixture.repository.CompleteWithEmbedding(
		blockedCtx,
		*claimed,
		learningEventEmbeddingRepositoryVector(0.25),
		"text-embedding-v4",
		"version-after",
	)
	if err == nil {
		t.Fatal("事件行被别人锁住时原子完成不应成功")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待事件行锁应因上下文超时结束，实际 %v", err)
	}

	rolledBack := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, rolledBack.values, previous)
	if rolledBack.model == nil || *rolledBack.model != "version-before" ||
		rolledBack.version == nil || *rolledBack.version != "version-before" {
		t.Fatalf("写入失败后模型版本不得改变：%v %v", rolledBack.model, rolledBack.version)
	}
	if !rolledBack.updatedAt.Equal(before.updatedAt) {
		t.Fatalf("写入失败后事件更新时间不得推进：%v → %v", before.updatedAt, rolledBack.updatedAt)
	}

	stalledJob := readLearningEventEmbeddingJob(t, pool, event.id)
	if stalledJob == nil ||
		stalledJob.Status != model.LearningEventEmbeddingJobStatusProcessing ||
		stalledJob.LeaseToken == nil ||
		*stalledJob.LeaseToken != *claimed.LeaseToken {
		t.Fatalf("写入失败后任务应回到持有者手中：%+v", stalledJob)
	}
	if stalledJob.FinishedAt != nil {
		t.Fatal("写入失败的任务不得有结束时间")
	}

	// 释放锁后同一持有者重做：失败的尝试没有留下副作用。
	if err := blocking.Rollback(ctx); err != nil {
		t.Fatalf("释放占锁事务失败：%v", err)
	}

	next := learningEventEmbeddingRepositoryVector(0.25)
	if err := fixture.repository.CompleteWithEmbedding(
		ctx,
		*claimed,
		next,
		"text-embedding-v4",
		"version-after",
	); err != nil {
		t.Fatalf("解除阻塞后原子完成应成功：%v", err)
	}

	recovered := readLearningEventEmbeddingStoredVector(t, pool, event.id)
	requireLearningEventEmbeddingVector(t, recovered.values, next)
	if recovered.version == nil || *recovered.version != "version-after" {
		t.Fatalf("重做应写入新版本：%v", recovered.version)
	}

	recoveredJob := readLearningEventEmbeddingJob(t, pool, event.id)
	if recoveredJob == nil ||
		recoveredJob.Status != model.LearningEventEmbeddingJobStatusCompleted {
		t.Fatalf("重做后任务应完成：%+v", recoveredJob)
	}
}

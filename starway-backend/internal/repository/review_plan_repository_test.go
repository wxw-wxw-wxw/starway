package repository

import (
	"context" // 提供数据库操作需要的上下文。
	"errors"  // 断言仓储返回的稳定错误。
	"slices"  // 比较到期列表返回的计划编号顺序。
	"strconv" // 复现自评事件类型里的版本后缀。
	"sync"    // 并发调用创建或重激活。
	"testing" // 提供 Go 单元测试和子测试能力。
	"time"    // 构造边界时间和延后时间。

	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的复习计划常量和结构。
)

// TestReviewPlanRepository_Upsert_CreatesAndReactivates 验证创建与重激活语义。
func TestReviewPlanRepository_Upsert_CreatesAndReactivates(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	createdFrom := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
		"创建来源知识点",
		nil,
	)

	created, err := repository.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:                       fixture.userID,
			KnowledgePointID:             fixture.pointID,
			Stage:                        model.ReviewPlanStageNeedsConsolidation,
			Status:                       model.ReviewPlanStatusActive,
			NextReviewAt:                 now.Add(24 * time.Hour),
			CreatedFromLearningEventID:   &createdFrom,
			LatestTriggerLearningEventID: &createdFrom,
		},
	)
	if err != nil {
		t.Fatalf("创建复习计划失败：%v", err)
	}

	if created.Version != 1 {
		t.Fatalf("新建计划版本应为 1，实际为 %d", created.Version)
	}
	if created.Stage != model.ReviewPlanStageNeedsConsolidation ||
		created.Status != model.ReviewPlanStatusActive {
		t.Fatalf("新建计划阶段或状态不正确：%+v", created)
	}
	if created.CreatedFromLearningEventID == nil ||
		*created.CreatedFromLearningEventID != createdFrom {
		t.Fatal("新建计划必须记录创建来源事件")
	}
	if created.SnoozedUntil != nil || created.DeletedAt != nil {
		t.Fatal("新建计划不应带有延后或软删除时间")
	}

	// 重激活：同一用户与知识点仍然只有一条计划，排期被重写，创建来源保留。
	trigger := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
		"重激活触发知识点",
		nil,
	)

	snoozedUntil := now.Add(6 * time.Hour)
	if _, err := repository.Snooze(
		ctx,
		fixture.userID,
		created.ID,
		snoozedUntil,
		created.Version,
	); err != nil {
		t.Fatalf("延后复习计划失败：%v", err)
	}

	reactivated, err := repository.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:                       fixture.userID,
			KnowledgePointID:             fixture.pointID,
			Stage:                        model.ReviewPlanStageMidTermStable,
			NextReviewAt:                 now.Add(60 * 24 * time.Hour),
			LatestTriggerLearningEventID: &trigger,
		},
	)
	if err != nil {
		t.Fatalf("重激活复习计划失败：%v", err)
	}

	if reactivated.ID != created.ID {
		t.Fatal("重激活必须复用同一条计划，不能新建")
	}
	// 版本已被创建与延后各推进一次，重激活是第三次写入。
	if reactivated.Version != 3 {
		t.Fatalf("重激活之后版本应为 3，实际为 %d", reactivated.Version)
	}
	if reactivated.Stage != model.ReviewPlanStageMidTermStable {
		t.Fatalf("重激活必须写入新阶段，实际为 %d", reactivated.Stage)
	}
	if reactivated.Status != model.ReviewPlanStatusActive {
		t.Fatalf("未指定状态时重激活应保持 active，实际为 %s", reactivated.Status)
	}
	if !reactivated.NextReviewAt.Equal(now.Add(60 * 24 * time.Hour)) {
		t.Fatalf("重激活必须写入新的下一次复习时间：%s", reactivated.NextReviewAt)
	}
	if reactivated.SnoozedUntil != nil {
		t.Fatal("重新排期必须清空旧延后，否则新排期会被旧提醒挡住")
	}
	if reactivated.CreatedFromLearningEventID == nil ||
		*reactivated.CreatedFromLearningEventID != createdFrom {
		t.Fatal("重激活不能改写计划的创建来源事件")
	}
	if reactivated.LatestTriggerLearningEventID == nil ||
		*reactivated.LatestTriggerLearningEventID != trigger {
		t.Fatal("重激活应记录最新触发事件")
	}

	// 调用方没有给出新触发事件时保留既有来源，不把溯源信息抹掉。
	reactivatedAgain, err := repository.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			Stage:            model.ReviewPlanStageNeedsConsolidation,
			NextReviewAt:     now.Add(24 * time.Hour),
		},
	)
	if err != nil {
		t.Fatalf("再次重激活复习计划失败：%v", err)
	}
	if reactivatedAgain.LatestTriggerLearningEventID == nil ||
		*reactivatedAgain.LatestTriggerLearningEventID != trigger {
		t.Fatal("没有新触发事件时应保留既有触发来源")
	}
	if reactivatedAgain.Version != 4 {
		t.Fatalf("第四次写入之后版本应为 4，实际为 %d", reactivatedAgain.Version)
	}

	if count := countReviewPlanRows(
		t,
		pool,
		`SELECT COUNT(*) FROM review_plans
		 WHERE user_id = $1 AND knowledge_point_id = $2 AND deleted_at IS NULL`,
		fixture.userID,
		fixture.pointID,
	); count != 1 {
		t.Fatalf("同一用户与知识点只应有一条有效计划，实际 %d 条", count)
	}

	t.Run("软删除之后重新加入创建新计划", func(t *testing.T) {
		if err := repository.SoftDelete(
			ctx,
			fixture.userID,
			reactivatedAgain.ID,
			reactivatedAgain.Version,
		); err != nil {
			t.Fatalf("软删除复习计划失败：%v", err)
		}

		recreated, err := repository.Upsert(
			ctx,
			UpsertReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				Stage:            model.ReviewPlanStageInitialMastery,
				NextReviewAt:     now.Add(7 * 24 * time.Hour),
			},
		)
		if err != nil {
			t.Fatalf("软删除之后重新加入失败：%v", err)
		}
		if recreated.ID == reactivatedAgain.ID {
			t.Fatal("软删除的计划不能被复用，必须插入新行")
		}
		if recreated.Version != 1 {
			t.Fatalf("新计划版本应为 1，实际为 %d", recreated.Version)
		}
	})
}

// TestReviewPlanRepository_Upsert_RejectsInvalidInput 验证创建或重激活的参数校验。
func TestReviewPlanRepository_Upsert_RejectsInvalidInput(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	valid := UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: fixture.pointID,
		Stage:            model.ReviewPlanStageNeedsConsolidation,
		NextReviewAt:     now.Add(24 * time.Hour),
	}

	tests := []struct {
		name     string
		prepare  func(input *UpsertReviewPlanInput)
		expected error
	}{
		{
			name:     "缺少用户",
			prepare:  func(input *UpsertReviewPlanInput) { input.UserID = "" },
			expected: ErrReviewPlanInvalidInput,
		},
		{
			name:     "缺少知识点",
			prepare:  func(input *UpsertReviewPlanInput) { input.KnowledgePointID = " " },
			expected: ErrReviewPlanInvalidInput,
		},
		{
			name:     "阶段小于 0",
			prepare:  func(input *UpsertReviewPlanInput) { input.Stage = -1 },
			expected: ErrReviewPlanInvalidStage,
		},
		{
			name:     "阶段大于 4",
			prepare:  func(input *UpsertReviewPlanInput) { input.Stage = 5 },
			expected: ErrReviewPlanInvalidStage,
		},
		{
			name:     "缺少下一次复习时间",
			prepare:  func(input *UpsertReviewPlanInput) { input.NextReviewAt = time.Time{} },
			expected: ErrReviewPlanInvalidSchedule,
		},
		{
			name:     "状态不在允许范围",
			prepare:  func(input *UpsertReviewPlanInput) { input.Status = "archived" },
			expected: ErrReviewPlanInvalidStatus,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			test.prepare(&input)

			if _, err := repository.Upsert(ctx, input); !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}

	t.Run("知识点不存在", func(t *testing.T) {
		input := valid
		input.KnowledgePointID = missingKnowledgePointUUID

		if _, err := repository.Upsert(ctx, input); !errors.Is(err, ErrKnowledgePointNotFound) {
			t.Fatalf("预期知识点不存在，实际为 %v", err)
		}
	})

	t.Run("用户不存在", func(t *testing.T) {
		input := valid
		input.UserID = missingKnowledgePointUUID

		if _, err := repository.Upsert(ctx, input); !errors.Is(err, ErrUserNotFound) {
			t.Fatalf("预期用户不存在，实际为 %v", err)
		}
	})

	t.Run("来源事件不存在", func(t *testing.T) {
		input := valid
		input.CreatedFromLearningEventID = reviewPlanTestPointer(missingKnowledgePointUUID)

		if _, err := repository.Upsert(ctx, input); !errors.Is(err, ErrLearningEventNotFound) {
			t.Fatalf("预期来源事件不存在，实际为 %v", err)
		}
	})
}

// TestReviewPlanRepository_Upsert_ConcurrentCreatesSinglePlan 验证并发创建收敛到一条计划。
func TestReviewPlanRepository_Upsert_ConcurrentCreatesSinglePlan(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	repository := NewReviewPlanRepository(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	now := time.Now().UTC().Truncate(time.Millisecond)

	const attempts = 8
	start := make(chan struct{})

	type result struct {
		plan *model.ReviewPlan
		err  error
	}

	results := make(chan result, attempts)
	var waitGroup sync.WaitGroup

	for range attempts {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				Stage:            model.ReviewPlanStageNeedsConsolidation,
				NextReviewAt:     now.Add(24 * time.Hour),
			})
			results <- result{plan: plan, err: err}
		}()
	}
	close(start)
	waitGroup.Wait()
	close(results)

	storedID := ""
	version := 0
	for outcome := range results {
		if outcome.err != nil {
			t.Fatalf("并发创建或重激活失败：%v", outcome.err)
		}
		if storedID == "" {
			storedID = outcome.plan.ID
		}
		if outcome.plan.ID != storedID {
			t.Fatal("并发创建或重激活返回了不同的计划编号")
		}
		if outcome.plan.Version > version {
			version = outcome.plan.Version
		}
	}

	if count := countReviewPlanRows(
		t,
		pool,
		`SELECT COUNT(*) FROM review_plans
		 WHERE user_id = $1 AND knowledge_point_id = $2 AND deleted_at IS NULL`,
		fixture.userID,
		fixture.pointID,
	); count != 1 {
		t.Fatalf("并发创建必须只留下一条有效计划，实际 %d 条", count)
	}

	if version < attempts {
		t.Fatalf(
			"并发写入必须逐次推进版本，期望至少 %d，实际 %d",
			attempts,
			version,
		)
	}

	if count := countReviewPlanRows(
		t,
		pool,
		"SELECT COUNT(*) FROM review_plans WHERE user_id = $1",
		fixture.userID,
	); count != 1 {
		t.Fatalf("并发写入不能留下重复计划，实际 %d 条", count)
	}
}

// TestReviewPlanRepository_ListByUser_FiltersAndPagination 验证用户列表的筛选与分页。
func TestReviewPlanRepository_ListByUser_FiltersAndPagination(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	points := make([]string, 0, 5)
	for range 5 {
		points = append(
			points,
			createReviewPlanRepositoryPoint(
				t,
				pool,
				fixture.userID,
				model.KnowledgePointSubjectPhysics,
				model.KnowledgePointEducationStageHigh,
			),
		)
	}

	activeIDs := make([]string, 0, 4)
	for index, pointID := range points[:4] {
		plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: pointID,
			Stage:            model.ReviewPlanStageNeedsConsolidation,
			NextReviewAt:     now.Add(time.Duration(index+1) * time.Hour),
		})
		if err != nil {
			t.Fatalf("写入复习计划失败：%v", err)
		}
		activeIDs = append(activeIDs, plan.ID)
	}

	paused, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: points[4],
		Stage:            model.ReviewPlanStageInitialMastery,
		NextReviewAt:     now.Add(72 * time.Hour),
	})
	if err != nil {
		t.Fatalf("写入暂停计划失败：%v", err)
	}
	if _, err := repository.Pause(ctx, fixture.userID, paused.ID, paused.Version); err != nil {
		t.Fatalf("暂停复习计划失败：%v", err)
	}

	deletedPointID := createReviewPlanRepositoryPoint(
		t,
		pool,
		fixture.userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
	)
	deletedPlan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: deletedPointID,
		Stage:            model.ReviewPlanStageNeedsConsolidation,
		NextReviewAt:     now.Add(30 * time.Hour),
	})
	if err != nil {
		t.Fatalf("写入待删除计划失败：%v", err)
	}
	if err := repository.SoftDelete(
		ctx,
		fixture.userID,
		deletedPlan.ID,
		deletedPlan.Version,
	); err != nil {
		t.Fatalf("软删除复习计划失败：%v", err)
	}

	page, err := repository.ListByUser(
		ctx,
		fixture.userID,
		ReviewPlanListFilter{Limit: 10},
	)
	if err != nil {
		t.Fatalf("读取复习计划列表失败：%v", err)
	}

	if page.Total != 5 {
		t.Fatalf("有效计划总数应为 5，实际为 %d", page.Total)
	}
	if len(page.Items) != 5 || page.HasMore {
		t.Fatalf("列表条目数或 has_more 不正确：%+v", page)
	}
	for index, plan := range page.Items {
		if index > 0 && page.Items[index-1].NextReviewAt.After(plan.NextReviewAt) {
			t.Fatal("复习计划列表必须按下一次复习时间升序返回")
		}
		if plan.ID == deletedPlan.ID {
			t.Fatal("软删除的计划不能出现在列表里")
		}
	}

	t.Run("按状态筛选", func(t *testing.T) {
		status := model.ReviewPlanStatusPaused

		filtered, err := repository.ListByUser(
			ctx,
			fixture.userID,
			ReviewPlanListFilter{Status: &status, Limit: 10},
		)
		if err != nil {
			t.Fatalf("按状态筛选失败：%v", err)
		}
		if filtered.Total != 1 || len(filtered.Items) != 1 ||
			filtered.Items[0].ID != paused.ID {
			t.Fatalf("暂停计划筛选结果不正确：%+v", filtered)
		}

		active := model.ReviewPlanStatusActive

		activeFiltered, err := repository.ListByUser(
			ctx,
			fixture.userID,
			ReviewPlanListFilter{Status: &active, Limit: 10},
		)
		if err != nil {
			t.Fatalf("按 active 筛选失败：%v", err)
		}
		if activeFiltered.Total != 4 {
			t.Fatalf("active 计划总数应为 4，实际为 %d", activeFiltered.Total)
		}
	})

	t.Run("分页总数与筛选条件一致", func(t *testing.T) {
		// 未被软删除的计划共 5 条：4 条 active 加 1 条 paused；paused 排在
		// 最后，所以 offset=4 这一页取到的正是它。
		liveTotal := len(activeIDs) + 1
		seen := make([]string, 0, liveTotal)

		for offset := 0; offset < liveTotal; offset += 2 {
			page, err := repository.ListByUser(
				ctx,
				fixture.userID,
				ReviewPlanListFilter{Limit: 2, Offset: offset},
			)
			if err != nil {
				t.Fatalf("分页读取失败：%v", err)
			}
			if page.Total != int64(liveTotal) {
				t.Fatalf("每页总数都应与筛选条件一致，实际为 %d", page.Total)
			}
			if page.Limit != 2 || page.Offset != offset {
				t.Fatalf("分页元数据不正确：%+v", page)
			}

			expectedHasMore := offset+len(page.Items) < liveTotal
			if page.HasMore != expectedHasMore {
				t.Fatalf("offset=%d 的 has_more 应为 %t", offset, expectedHasMore)
			}
			for _, plan := range page.Items {
				seen = append(seen, plan.ID)
			}
		}

		if len(seen) != liveTotal {
			t.Fatalf("翻页应恰好覆盖全部有效计划，实际 %d 条", len(seen))
		}
		for index := 1; index < len(seen); index++ {
			if seen[index-1] == seen[index] {
				t.Fatal("翻页出现重复条目")
			}
		}
	})

	t.Run("其他用户看不到当前用户的计划", func(t *testing.T) {
		otherUserID := createReviewPlanSchemaUser(t, pool)

		otherPage, err := repository.ListByUser(
			ctx,
			otherUserID,
			ReviewPlanListFilter{Limit: 10},
		)
		if err != nil {
			t.Fatalf("读取其他用户列表失败：%v", err)
		}
		if otherPage.Total != 0 || len(otherPage.Items) != 0 {
			t.Fatalf("其他用户的计划列表应为空：%+v", otherPage)
		}
	})
}

// TestReviewPlanRepository_ListDue_BoundaryAndExclusions 验证到期判断的边界与排除规则。
func TestReviewPlanRepository_ListDue_BoundaryAndExclusions(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	type planFixture struct {
		name         string
		nextReviewAt time.Time
		snoozedUntil *time.Time
		paused       bool
		deleted      bool
	}

	// 计划在被写入之后才查询，所以把查询参考时间放到「未来」：延后只能写
	// 到未来的时间点（snoozed_until >= created_at 是表上的检查约束），要让
	// 一条延后「已经结束」，只能事后把参考时间推过去，不能写一个过去的延后。
	creationAt := now
	now = creationAt.Add(2 * time.Hour)

	snoozeEndedAt := now
	snoozeEndedPlanAt := creationAt.Add(time.Hour)

	fixtures := []planFixture{
		{
			name:         "已经过期",
			nextReviewAt: creationAt.Add(30 * time.Minute),
		},
		{
			name:         "延后正好结束",
			nextReviewAt: snoozeEndedPlanAt,
			snoozedUntil: &snoozeEndedAt,
		},
		{
			name:         "恰好等于参考时间",
			nextReviewAt: now,
		},
		{
			name:         "还没到期",
			nextReviewAt: now.Add(time.Millisecond),
		},
		{
			name:         "延后还没结束",
			nextReviewAt: creationAt.Add(90 * time.Minute),
			snoozedUntil: reviewPlanTestTimePointer(now.Add(time.Millisecond)),
		},
		{
			name:         "未到期但已经延后过",
			nextReviewAt: now.Add(time.Hour),
			snoozedUntil: reviewPlanTestTimePointer(creationAt.Add(time.Hour)),
		},
		{
			name:         "暂停计划",
			nextReviewAt: creationAt.Add(-time.Hour),
			paused:       true,
		},
		{
			name:         "已软删除",
			nextReviewAt: creationAt.Add(-2 * time.Hour),
			deleted:      true,
		},
	}

	expected := make([]string, 0, 3)

	for _, item := range fixtures {
		pointID := createReviewPlanRepositoryPoint(
			t,
			pool,
			fixture.userID,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
		)

		plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: pointID,
			Stage:            model.ReviewPlanStageNeedsConsolidation,
			NextReviewAt:     item.nextReviewAt,
		})
		if err != nil {
			t.Fatalf("写入 %s 计划失败：%v", item.name, err)
		}

		if item.snoozedUntil != nil {
			if _, err := repository.Snooze(
				ctx,
				fixture.userID,
				plan.ID,
				*item.snoozedUntil,
				plan.Version,
			); err != nil {
				t.Fatalf("延后 %s 计划失败：%v", item.name, err)
			}
		}

		if item.paused {
			if _, err := repository.Pause(
				ctx,
				fixture.userID,
				plan.ID,
				plan.Version,
			); err != nil {
				t.Fatalf("暂停 %s 计划失败：%v", item.name, err)
			}
		}

		if item.deleted {
			if err := repository.SoftDelete(
				ctx,
				fixture.userID,
				plan.ID,
				plan.Version,
			); err != nil {
				t.Fatalf("软删除 %s 计划失败：%v", item.name, err)
			}
		}

		switch item.name {
		case "已经过期":
			expected = append(expected, plan.ID)
		case "延后正好结束":
			expected = append(expected, plan.ID)
		case "恰好等于参考时间":
			expected = append(expected, plan.ID)
		}
	}

	// 其他用户的到期计划不能混进当前用户的到期列表。
	otherFixture := createReviewPlanSchemaFixture(t, pool)
	if _, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           otherFixture.userID,
		KnowledgePointID: otherFixture.pointID,
		Stage:            model.ReviewPlanStageNeedsConsolidation,
		NextReviewAt:     now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("写入其他用户计划失败：%v", err)
	}

	page, err := repository.ListDue(
		ctx,
		fixture.userID,
		ReviewPlanDueFilter{Now: now, Limit: 10},
	)
	if err != nil {
		t.Fatalf("读取到期计划失败：%v", err)
	}

	if page.Total != int64(len(expected)) || len(page.Items) != len(expected) {
		t.Fatalf(
			"到期计划数量不正确：期望 %d 条，实际 total=%d items=%d",
			len(expected),
			page.Total,
			len(page.Items),
		)
	}
	if page.HasMore {
		t.Fatal("条目数小于 limit 时 has_more 应为 false")
	}

	actual := make([]string, 0, len(page.Items))
	for _, plan := range page.Items {
		actual = append(actual, plan.ID)
	}
	if !slices.Equal(actual, expected) {
		t.Fatalf("到期计划顺序不正确：期望 %v，实际 %v", expected, actual)
	}

	for _, plan := range page.Items {
		if plan.Status != model.ReviewPlanStatusActive {
			t.Fatalf("到期列表只能包含 active 计划：%s", plan.Status)
		}
	}

	// 延后结束而重新到期的计划，阶段与下一次复习时间必须保持原样。
	if page.Items[1].Stage != model.ReviewPlanStageNeedsConsolidation ||
		!page.Items[1].NextReviewAt.Equal(snoozeEndedPlanAt) {
		t.Fatal("延后只能写 snoozed_until，不能改动阶段或下一次复习时间")
	}
}

// TestReviewPlanRepository_ListDue_StableOrderAndPagination 验证到期列表的稳定排序与分页。
func TestReviewPlanRepository_ListDue_StableOrderAndPagination(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	// 三条时间递增的计划，外加两条时间完全相同、只能靠编号排序的计划。
	schedule := []time.Duration{
		-10 * time.Minute,
		-8 * time.Minute,
		-6 * time.Minute,
		-4 * time.Minute,
		-4 * time.Minute,
	}

	ids := make([]string, 0, len(schedule))
	for _, offset := range schedule {
		pointID := createReviewPlanRepositoryPoint(
			t,
			pool,
			fixture.userID,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
		)

		plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: pointID,
			Stage:            model.ReviewPlanStageNeedsConsolidation,
			NextReviewAt:     now.Add(offset),
		})
		if err != nil {
			t.Fatalf("写入复习计划失败：%v", err)
		}
		ids = append(ids, plan.ID)
	}

	expected := []string{ids[0], ids[1], ids[2]}
	tied := []string{ids[3], ids[4]}
	slices.Sort(tied)
	expected = append(expected, tied...)

	seen := make([]string, 0, len(ids))

	for offset := 0; offset < len(ids); offset += 2 {
		page, err := repository.ListDue(ctx, fixture.userID, ReviewPlanDueFilter{
			Now:    now,
			Limit:  2,
			Offset: offset,
		})
		if err != nil {
			t.Fatalf("分页读取到期计划失败：%v", err)
		}
		if page.Total != int64(len(ids)) {
			t.Fatalf("每页总数都应为 %d，实际为 %d", len(ids), page.Total)
		}

		if expectedHasMore := offset+len(page.Items) < len(ids); page.HasMore != expectedHasMore {
			t.Fatalf("offset=%d 的 has_more 应为 %t", offset, expectedHasMore)
		}

		for _, plan := range page.Items {
			seen = append(seen, plan.ID)
		}
	}

	if !slices.Equal(seen, expected) {
		t.Fatalf("到期计划稳定排序不正确：期望 %v，实际 %v", expected, seen)
	}
}

// TestReviewPlanRepository_OwnershipAndNotFound 验证所有权隔离与不存在语义。
func TestReviewPlanRepository_OwnershipAndNotFound(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: fixture.pointID,
		Stage:            model.ReviewPlanStageInitialMastery,
		NextReviewAt:     now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("写入复习计划失败：%v", err)
	}

	otherUserID := createReviewPlanSchemaUser(t, pool)

	t.Run("其他用户按编号读取被当作不存在", func(t *testing.T) {
		if _, err := repository.GetByID(ctx, otherUserID, plan.ID); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("预期计划不存在，实际为 %v", err)
		}
	})

	t.Run("其他用户按知识点读取被当作不存在", func(t *testing.T) {
		if _, err := repository.GetByKnowledgePoint(
			ctx,
			otherUserID,
			fixture.pointID,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("预期计划不存在，实际为 %v", err)
		}
	})

	t.Run("其他用户不能暂停、恢复、延后或删除", func(t *testing.T) {
		if _, err := repository.Pause(ctx, otherUserID, plan.ID, plan.Version); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("暂停应被当作计划不存在，实际为 %v", err)
		}
		if _, err := repository.Resume(ctx, otherUserID, plan.ID, plan.Version); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("恢复应被当作计划不存在，实际为 %v", err)
		}
		if _, err := repository.Snooze(
			ctx,
			otherUserID,
			plan.ID,
			now.Add(24*time.Hour),
			plan.Version,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("延后应被当作计划不存在，实际为 %v", err)
		}
		if err := repository.SoftDelete(ctx, otherUserID, plan.ID, plan.Version); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("删除应被当作计划不存在，实际为 %v", err)
		}
	})

	t.Run("计划本身的版本没有被其他用户的尝试改动", func(t *testing.T) {
		stored, err := repository.GetByID(ctx, fixture.userID, plan.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Version != plan.Version || stored.Status != model.ReviewPlanStatusActive {
			t.Fatalf("所有权隔离失败，计划已被改动：%+v", stored)
		}
	})

	t.Run("不存在的编号", func(t *testing.T) {
		if _, err := repository.GetByID(
			ctx,
			fixture.userID,
			missingKnowledgePointUUID,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("预期计划不存在，实际为 %v", err)
		}
		if _, err := repository.GetByKnowledgePoint(
			ctx,
			fixture.userID,
			missingKnowledgePointUUID,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("预期计划不存在，实际为 %v", err)
		}
		if _, err := repository.Pause(
			ctx,
			fixture.userID,
			missingKnowledgePointUUID,
			1,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("预期计划不存在，实际为 %v", err)
		}
	})

	t.Run("软删除之后读取和更新都当作不存在", func(t *testing.T) {
		if err := repository.SoftDelete(
			ctx,
			fixture.userID,
			plan.ID,
			plan.Version,
		); err != nil {
			t.Fatalf("软删除失败：%v", err)
		}

		if _, err := repository.GetByID(ctx, fixture.userID, plan.ID); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("软删除之后读取应不存在，实际为 %v", err)
		}
		if _, err := repository.GetByKnowledgePoint(
			ctx,
			fixture.userID,
			fixture.pointID,
		); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("软删除之后按知识点读取应不存在，实际为 %v", err)
		}
		if _, err := repository.Resume(ctx, fixture.userID, plan.ID, plan.Version+1); !errors.Is(err, ErrReviewPlanNotFound) {
			t.Fatalf("软删除之后更新应不存在，实际为 %v", err)
		}

		// 审计与历史证据仍然保留在表里，只是对外不可见。
		var (
			deleted       bool
			version2      int
			snapshotStage int
		)
		if err := pool.QueryRow(
			ctx,
			`SELECT deleted_at IS NOT NULL, version, stage
			 FROM review_plans WHERE id = $1`,
			plan.ID,
		).Scan(&deleted, &version2, &snapshotStage); err != nil {
			t.Fatal(err)
		}
		if !deleted || version2 != plan.Version+1 {
			t.Fatalf("软删除必须保留数据行并推进版本：deleted=%t version=%d", deleted, version2)
		}
		if snapshotStage != plan.Stage {
			t.Fatal("软删除不应改动计划阶段")
		}
	})
}

// TestReviewPlanRepository_VersionConflicts 验证按版本更新的并发保护。
func TestReviewPlanRepository_VersionConflicts(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: fixture.pointID,
		Stage:            model.ReviewPlanStageNeedsConsolidation,
		NextReviewAt:     now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("写入复习计划失败：%v", err)
	}

	t.Run("过期版本被拒绝", func(t *testing.T) {
		if _, err := repository.Pause(
			ctx,
			fixture.userID,
			plan.ID,
			plan.Version+1,
		); !errors.Is(err, ErrReviewPlanVersionConflict) {
			t.Fatalf("预期版本冲突，实际为 %v", err)
		}
	})

	t.Run("非法版本被拒绝", func(t *testing.T) {
		if _, err := repository.Pause(
			ctx,
			fixture.userID,
			plan.ID,
			0,
		); !errors.Is(err, ErrReviewPlanVersionConflict) {
			t.Fatalf("预期版本冲突，实际为 %v", err)
		}
		if err := repository.SoftDelete(
			ctx,
			fixture.userID,
			plan.ID,
			-1,
		); !errors.Is(err, ErrReviewPlanVersionConflict) {
			t.Fatalf("预期版本冲突，实际为 %v", err)
		}
	})

	t.Run("同一版本只能成功一次", func(t *testing.T) {
		paused, err := repository.Pause(
			ctx,
			fixture.userID,
			plan.ID,
			plan.Version,
		)
		if err != nil {
			t.Fatalf("暂停失败：%v", err)
		}
		if paused.Status != model.ReviewPlanStatusPaused {
			t.Fatalf("暂停之后状态应为 paused，实际为 %s", paused.Status)
		}

		if _, err := repository.Snooze(
			ctx,
			fixture.userID,
			plan.ID,
			now.Add(24*time.Hour),
			plan.Version,
		); !errors.Is(err, ErrReviewPlanVersionConflict) {
			t.Fatalf("同一版本重复写入必须冲突，实际为 %v", err)
		}

		resumed, err := repository.Resume(
			ctx,
			fixture.userID,
			plan.ID,
			paused.Version,
		)
		if err != nil {
			t.Fatalf("恢复失败：%v", err)
		}
		if resumed.Status != model.ReviewPlanStatusActive ||
			resumed.Version != paused.Version+1 {
			t.Fatalf("恢复结果不正确：%+v", resumed)
		}
		if !resumed.NextReviewAt.Equal(plan.NextReviewAt) ||
			resumed.Stage != plan.Stage {
			t.Fatal("暂停与恢复都不能改动阶段或下一次复习时间")
		}
	})

	t.Run("延后时间无效", func(t *testing.T) {
		if _, err := repository.Snooze(
			ctx,
			fixture.userID,
			plan.ID,
			time.Time{},
			1,
		); !errors.Is(err, ErrReviewPlanInvalidSchedule) {
			t.Fatalf("预期排期无效，实际为 %v", err)
		}
	})
}

// TestReviewPlanRepository_PauseResumeSnoozeSemantics 验证暂停、恢复和延后的字段语义。
func TestReviewPlanRepository_PauseResumeSnoozeSemantics(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)
	nextReviewAt := now.Add(48 * time.Hour)

	plan, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: fixture.pointID,
		Stage:            model.ReviewPlanStageShortTermStable,
		NextReviewAt:     nextReviewAt,
	})
	if err != nil {
		t.Fatalf("写入复习计划失败：%v", err)
	}

	paused, err := repository.Pause(
		ctx,
		fixture.userID,
		plan.ID,
		plan.Version,
	)
	if err != nil {
		t.Fatalf("暂停失败：%v", err)
	}
	if paused.Stage != model.ReviewPlanStageShortTermStable ||
		!paused.NextReviewAt.Equal(nextReviewAt) {
		t.Fatal("暂停必须保留阶段和下一次复习时间")
	}

	snoozedUntil := now.Add(24 * time.Hour)

	snoozed, err := repository.Snooze(
		ctx,
		fixture.userID,
		plan.ID,
		snoozedUntil,
		paused.Version,
	)
	if err != nil {
		t.Fatalf("延后失败：%v", err)
	}
	if snoozed.SnoozedUntil == nil || !snoozed.SnoozedUntil.Equal(snoozedUntil) {
		t.Fatalf("延后时间没有写入：%+v", snoozed.SnoozedUntil)
	}
	if snoozed.Stage != model.ReviewPlanStageShortTermStable ||
		!snoozed.NextReviewAt.Equal(nextReviewAt) ||
		snoozed.Status != model.ReviewPlanStatusPaused {
		t.Fatal("延后只能写 snoozed_until，不能改动阶段、排期或状态")
	}

	// 暂停中的计划即使已经到点，也不会出现在到期列表里。
	overdued, err := repository.Upsert(ctx, UpsertReviewPlanInput{
		UserID:           fixture.userID,
		KnowledgePointID: fixture.pointID,
		Stage:            model.ReviewPlanStageShortTermStable,
		Status:           model.ReviewPlanStatusPaused,
		NextReviewAt:     now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("写入暂停计划失败：%v", err)
	}
	if overdued.ID != plan.ID {
		t.Fatal("重激活必须复用同一条计划")
	}

	duePage, err := repository.ListDue(
		ctx,
		fixture.userID,
		ReviewPlanDueFilter{Now: now, Limit: 10},
	)
	if err != nil {
		t.Fatalf("读取到期计划失败：%v", err)
	}
	if duePage.Total != 0 {
		t.Fatalf("暂停计划不应出现在到期列表，实际 %d 条", duePage.Total)
	}

	resumed, err := repository.Resume(
		ctx,
		fixture.userID,
		plan.ID,
		overdued.Version,
	)
	if err != nil {
		t.Fatalf("恢复失败：%v", err)
	}
	if resumed.Stage != model.ReviewPlanStageShortTermStable ||
		!resumed.NextReviewAt.Equal(now.Add(-time.Hour)) {
		t.Fatal("恢复必须保留阶段与已经过期的排期")
	}

	// 恢复之后立即到期：暂停只是不再提醒，不会推迟排期。
	dueAfterResume, err := repository.ListDue(
		ctx,
		fixture.userID,
		ReviewPlanDueFilter{Now: now, Limit: 10},
	)
	if err != nil {
		t.Fatalf("恢复后读取到期计划失败：%v", err)
	}
	if dueAfterResume.Total != 1 || dueAfterResume.Items[0].ID != plan.ID {
		t.Fatalf("恢复之后计划应立刻可复习：%+v", dueAfterResume)
	}
}

// TestReviewPlanRepository_RejectsInvalidPaginationAndFilters 验证列表参数校验。
func TestReviewPlanRepository_RejectsInvalidPaginationAndFilters(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createReviewPlanSchemaFixture(t, pool)

	ctx := context.Background()
	repository := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	status := "archived"

	tests := []struct {
		name     string
		call     func() error
		expected error
	}{
		{
			name: "列表 limit 为 0",
			call: func() error {
				_, err := repository.ListByUser(
					ctx,
					fixture.userID,
					ReviewPlanListFilter{Limit: 0},
				)
				return err
			},
			expected: ErrReviewPlanInvalidPagination,
		},
		{
			name: "列表 limit 超过上限",
			call: func() error {
				_, err := repository.ListByUser(
					ctx,
					fixture.userID,
					ReviewPlanListFilter{Limit: ReviewPlanPageMaxLimit + 1},
				)
				return err
			},
			expected: ErrReviewPlanInvalidPagination,
		},
		{
			name: "列表 offset 为负",
			call: func() error {
				_, err := repository.ListByUser(
					ctx,
					fixture.userID,
					ReviewPlanListFilter{Limit: 10, Offset: -1},
				)
				return err
			},
			expected: ErrReviewPlanInvalidPagination,
		},
		{
			name: "列表状态筛选无效",
			call: func() error {
				_, err := repository.ListByUser(
					ctx,
					fixture.userID,
					ReviewPlanListFilter{Status: &status, Limit: 10},
				)
				return err
			},
			expected: ErrReviewPlanInvalidFilter,
		},
		{
			name: "到期查询缺少参考时间",
			call: func() error {
				_, err := repository.ListDue(
					ctx,
					fixture.userID,
					ReviewPlanDueFilter{Limit: 10},
				)
				return err
			},
			expected: ErrReviewPlanInvalidFilter,
		},
		{
			name: "到期查询分页无效",
			call: func() error {
				_, err := repository.ListDue(
					ctx,
					fixture.userID,
					ReviewPlanDueFilter{Now: now, Limit: 0},
				)
				return err
			},
			expected: ErrReviewPlanInvalidPagination,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := test.call(); !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}
}

// createReviewPlanRepositoryPoint 创建一个测试知识点，并紧跟着登记计划清理。
//
// t.Cleanup 逆序执行：计划清理必须先于知识点清理，否则计划指向知识点的
// RESTRICT 外键会让知识点清理失败。
func createReviewPlanRepositoryPoint(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	subject string,
	educationStage string,
) string {
	t.Helper()

	pointID := createKnowledgePointInScope(
		t,
		pool,
		subject,
		educationStage,
	)

	t.Cleanup(func() {
		cleanupReviewPlanSchemaUser(t, pool, userID)
	})

	return pointID
}

// countReviewPlanRows 执行计数查询。
func countReviewPlanRows(
	t *testing.T,
	pool *pgxpool.Pool,
	query string,
	args ...any,
) int {
	t.Helper()

	var count int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("计数查询失败：%v", err)
	}

	return count
}

// reviewPlanTestTimePointer 返回测试时间的指针。
func reviewPlanTestTimePointer(value time.Time) *time.Time {
	return &value
}

// reviewPlanDecisionFixture 是一组自评测试所需的用户、知识点和来源事件。
type reviewPlanDecisionFixture struct {
	userID string

	pointID string

	sourceID string
}

// createReviewPlanDecisionFixture 创建自评测试的用户、知识点和来源事件。
//
// 来源事件已经带有规范编号，覆盖学生看到事件后直接自评的主路径；缺少编号
// 的历史事件由专门的用例构造。
func createReviewPlanDecisionFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) reviewPlanDecisionFixture {
	t.Helper()

	userID := createReviewPlanSchemaUser(t, pool)
	pointID := createReviewPlanRepositoryPoint(
		t,
		pool,
		userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
	)
	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh
	sourceID := insertLegacyLearningEvent(
		t,
		pool,
		userID,
		&subject,
		&educationStage,
		"自评来源知识点",
		pointID,
	)

	return reviewPlanDecisionFixture{
		userID:   userID,
		pointID:  pointID,
		sourceID: sourceID,
	}
}

// createReviewPlanTriggerEvent 写入一条可以当作收紧触发来源的学习事件。
func createReviewPlanTriggerEvent(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) string {
	t.Helper()

	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh

	return insertLegacyLearningEvent(
		t,
		pool,
		userID,
		&subject,
		&educationStage,
		"收紧触发事件",
		nil,
	)
}

// countLearningEventsByType 统计某个用户指定类型的事件条数。
func countLearningEventsByType(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	eventType string,
) int {
	t.Helper()

	return countReviewPlanRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM learning_events
		WHERE user_id = $1::uuid AND event_type = $2
		`,
		userID,
		eventType,
	)
}

// countReviewPlansForUser 统计某个用户的计划条数，包含已软删除的计划。
func countReviewPlansForUser(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) int {
	t.Helper()

	return countReviewPlanRows(
		t,
		pool,
		"SELECT COUNT(*) FROM review_plans WHERE user_id = $1::uuid",
		userID,
	)
}

// reviewDecisionEventTypeName 复现自评事件类型的拼写，用于测试断言。
func reviewDecisionEventTypeName(decision string, sourceVersion int) string {
	return "user_review_decision_" + decision + "_v" +
		strconv.Itoa(sourceVersion)
}

// assertReviewDecisionAssessmentEvent 校验派生自评事件的固定取值。
func assertReviewDecisionAssessmentEvent(
	t *testing.T,
	event *model.LearningEvent,
	fixture reviewPlanDecisionFixture,
	decision string,
	sourceVersion int,
	now time.Time,
) {
	t.Helper()

	if event == nil {
		t.Fatal("自评必须返回派生事件")
	}
	expectedType := reviewDecisionEventTypeName(decision, sourceVersion)
	if event.EventType != expectedType {
		t.Fatalf("自评事件类型应为 %s，实际为 %s", expectedType, event.EventType)
	}
	if event.SourceType != model.LearningEventSourceUserAction ||
		event.SourceID != fixture.sourceID {
		t.Fatalf("自评事件必须挂在来源事件上：%+v", event)
	}
	if event.KnowledgePointID == nil ||
		*event.KnowledgePointID != fixture.pointID {
		t.Fatal("自评事件必须沿用来源事件的规范知识点")
	}
	expectedDirection := model.LearningEventEvidenceDirectionNegative
	if decision == model.ReviewDecisionMastered {
		expectedDirection = model.LearningEventEvidenceDirectionPositive
	}
	if event.EvidenceDirection != expectedDirection ||
		event.EvidenceStrength != model.LearningEventEvidenceStrengthHigh ||
		event.Confidence != 1 {
		t.Fatalf("自评事件的证据取值不正确：%+v", event)
	}
	if event.Status != model.LearningEventStatusActive {
		t.Fatalf("自评事件应处于 active：%+v", event)
	}
	if !event.OccurredAt.Equal(now) {
		t.Fatalf("自评事件的发生时间应取服务端时钟：%s", event.OccurredAt)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_CreatesAndAdvancesCycle 验证
// 首次自评建计划、已经掌握推进阶段、重复判断幂等、需要复习重置阶段。
func TestReviewPlanRepository_ApplyReviewDecision_CreatesAndAdvancesCycle(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	created, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionNeedsReview,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("首次自评失败：%v", err)
	}
	if !created.DecisionRecorded || !created.PlanCreated || !created.PlanUpdated {
		t.Fatalf("首次自评的写入标记不正确：%+v", created)
	}
	if created.KnowledgePointResolved {
		t.Fatal("来源事件已有规范编号时不应重新解析")
	}
	plan := created.Plan
	if plan == nil {
		t.Fatal("首次自评必须返回计划")
	}
	if plan.Stage != model.ReviewPlanStageNeedsConsolidation ||
		plan.Status != model.ReviewPlanStatusActive ||
		plan.Version != 1 {
		t.Fatalf("首次自评应新建 S0 有效计划：%+v", plan)
	}
	if !plan.NextReviewAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("需要复习应在 1 天后补测：%s", plan.NextReviewAt)
	}
	if plan.KnowledgePointID != fixture.pointID {
		t.Fatal("计划必须落在来源事件的知识点上")
	}
	if plan.CreatedFromLearningEventID == nil ||
		*plan.CreatedFromLearningEventID != fixture.sourceID {
		t.Fatal("计划必须记录创建来源事件")
	}
	if plan.LatestTriggerLearningEventID == nil ||
		*plan.LatestTriggerLearningEventID != created.AssessmentEvent.ID {
		t.Fatal("计划的最近触发事件必须是本次自评事件")
	}
	assertReviewDecisionAssessmentEvent(
		t,
		created.AssessmentEvent,
		fixture,
		model.ReviewDecisionNeedsReview,
		1,
		now,
	)

	// 同一个事件版本上的另一次判断是一条独立自评事件，S0 因此可以进入 S1。
	mastered, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("已经掌握自评失败：%v", err)
	}
	if !mastered.DecisionRecorded {
		t.Fatal("新的判断必须写入自评事件")
	}
	if mastered.PlanCreated {
		t.Fatal("已有计划时不应报告新建")
	}
	if mastered.Plan.Stage != model.ReviewPlanStageInitialMastery {
		t.Fatalf("已经掌握应把 S0 推进到 S1，实际为 S%d", mastered.Plan.Stage)
	}
	if !mastered.Plan.NextReviewAt.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("已经掌握应在 7 天后验证：%s", mastered.Plan.NextReviewAt)
	}
	if mastered.Plan.Version != plan.Version+1 {
		t.Fatalf("自评必须推进一次版本，实际为 %d", mastered.Plan.Version)
	}
	if mastered.Plan.CreatedFromLearningEventID == nil ||
		*mastered.Plan.CreatedFromLearningEventID != fixture.sourceID {
		t.Fatal("更新计划必须保留创建来源")
	}

	// 重放同一次判断：只回读，不再写事件、不再推进计划。
	replayed, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("重放自评失败：%v", err)
	}
	if replayed.DecisionRecorded || replayed.PlanCreated || replayed.PlanUpdated {
		t.Fatalf("重放不得产生任何写入：%+v", replayed)
	}
	if replayed.Plan.ID != mastered.Plan.ID ||
		replayed.Plan.Version != mastered.Plan.Version ||
		replayed.Plan.Stage != model.ReviewPlanStageInitialMastery ||
		!replayed.Plan.NextReviewAt.Equal(mastered.Plan.NextReviewAt) {
		t.Fatalf("重放必须原样返回既有计划：%+v", replayed.Plan)
	}
	if replayed.AssessmentEvent == nil ||
		replayed.AssessmentEvent.ID != mastered.AssessmentEvent.ID {
		t.Fatal("重放必须回读已经存在的自评事件")
	}

	// 同一个事件版本上的同一个判断也是一次重放：不能把计划重新拉回 S0。
	if replayed, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionNeedsReview,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	); err != nil {
		t.Fatalf("重放需要复习失败：%v", err)
	} else if replayed.DecisionRecorded || replayed.Plan.Stage !=
		model.ReviewPlanStageInitialMastery {
		t.Fatalf("同一判断重放不得改写计划：%+v", replayed.Plan)
	}

	// 事件被学生处理之后版本前进，此时需要复习才是新的判断，把已经进入
	// S1 的计划重新拉回 S0。
	if _, err := NewLearningEventRepository(pool).TransitionStatus(
		ctx,
		TransitionLearningEventStatusInput{
			UserID:          fixture.userID,
			EventID:         fixture.sourceID,
			ExpectedVersion: 1,
			Status:          model.LearningEventStatusResolvedByUser,
		},
	); err != nil {
		t.Fatalf("推进来源事件版本失败：%v", err)
	}
	reset, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionNeedsReview,
			ExpectedEventVersion: 2,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("重置自评失败：%v", err)
	}
	if !reset.DecisionRecorded {
		t.Fatal("新的事件版本上的判断必须写入")
	}
	if reset.Plan.Stage != model.ReviewPlanStageNeedsConsolidation {
		t.Fatalf("需要复习必须回到 S0，实际为 S%d", reset.Plan.Stage)
	}
	if !reset.Plan.NextReviewAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("需要复习应在 1 天后补测：%s", reset.Plan.NextReviewAt)
	}
	assertReviewDecisionAssessmentEvent(
		t,
		reset.AssessmentEvent,
		fixture,
		model.ReviewDecisionNeedsReview,
		2,
		now,
	)

	// 每种判断各留下一条自评事件，重放不产生第二条；版本前进之后的新判断
	// 是独立的一条，不会覆盖旧判断。
	for _, eventType := range []string{
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 1),
		reviewDecisionEventTypeName(model.ReviewDecisionMastered, 1),
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 2),
	} {
		if count := countLearningEventsByType(
			t,
			pool,
			fixture.userID,
			eventType,
		); count != 1 {
			t.Fatalf("事件类型 %s 应恰好一条，实际 %d 条", eventType, count)
		}
	}

	// 来源事件本身不被改写。
	if link, _, _ := readLearningEventKnowledgePointLink(
		t,
		pool,
		fixture.sourceID,
	); link == nil || *link != fixture.pointID {
		t.Fatal("自评不得改写来源事件的规范编号")
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_KeepsHigherStagesOnMastered
// 验证已经掌握不会把更高阶段直接提升。
func TestReviewPlanRepository_ApplyReviewDecision_KeepsHigherStagesOnMastered(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	seed, err := reviewPlans.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			Stage:            model.ReviewPlanStageMidTermStable,
			NextReviewAt:     now.Add(60 * 24 * time.Hour),
		},
	)
	if err != nil {
		t.Fatalf("预置计划失败：%v", err)
	}

	result, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("自评失败：%v", err)
	}
	if result.PlanCreated || !result.PlanUpdated {
		t.Fatalf("已有计划时应更新而非新建：%+v", result)
	}
	if result.Plan.ID != seed.ID {
		t.Fatal("自评必须复用同一条计划")
	}
	if result.Plan.Stage != model.ReviewPlanStageMidTermStable {
		t.Fatalf("已经掌握不应提高 S3 的阶段，实际为 S%d", result.Plan.Stage)
	}
	if !result.Plan.NextReviewAt.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("已经掌握应在 7 天后验证：%s", result.Plan.NextReviewAt)
	}
	if result.Plan.Version != seed.Version+1 {
		t.Fatalf("自评必须推进一次版本，实际为 %d", result.Plan.Version)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_RecordsJudgementForPausedPlan
// 验证暂停计划只记录判断，不改排期也不自动恢复。
func TestReviewPlanRepository_ApplyReviewDecision_RecordsJudgementForPausedPlan(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	seed, err := reviewPlans.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			Stage:            model.ReviewPlanStageShortTermStable,
			NextReviewAt:     now.Add(30 * 24 * time.Hour),
		},
	)
	if err != nil {
		t.Fatalf("预置计划失败：%v", err)
	}
	paused, err := reviewPlans.Pause(ctx, fixture.userID, seed.ID, seed.Version)
	if err != nil {
		t.Fatalf("暂停计划失败：%v", err)
	}

	result, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionNeedsReview,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("暂停计划上的自评失败：%v", err)
	}
	if !result.DecisionRecorded {
		t.Fatal("暂停计划也必须记录学生的判断")
	}
	if result.PlanCreated || result.PlanUpdated {
		t.Fatalf("暂停计划不得改写排期：%+v", result)
	}
	if result.Plan.Status != model.ReviewPlanStatusPaused ||
		result.Plan.Stage != paused.Stage ||
		!result.Plan.NextReviewAt.Equal(paused.NextReviewAt) ||
		result.Plan.Version != paused.Version {
		t.Fatalf("暂停计划必须原样保留：%+v", result.Plan)
	}
	if count := countLearningEventsByType(
		t,
		pool,
		fixture.userID,
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 1),
	); count != 1 {
		t.Fatalf("暂停计划也要留下自评事件，实际 %d 条", count)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_StartsFreshAfterSoftDelete 验证
// 软删除的计划按不存在处理，重新自评会创建新计划。
func TestReviewPlanRepository_ApplyReviewDecision_StartsFreshAfterSoftDelete(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	seed, err := reviewPlans.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			Stage:            model.ReviewPlanStageLongTermStable,
			NextReviewAt:     now.Add(120 * 24 * time.Hour),
		},
	)
	if err != nil {
		t.Fatalf("预置计划失败：%v", err)
	}
	if err := reviewPlans.SoftDelete(
		ctx,
		fixture.userID,
		seed.ID,
		seed.Version,
	); err != nil {
		t.Fatalf("软删除计划失败：%v", err)
	}

	result, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("自评失败：%v", err)
	}
	if !result.PlanCreated || !result.PlanUpdated {
		t.Fatalf("软删除之后必须新建计划：%+v", result)
	}
	if result.Plan.ID == seed.ID {
		t.Fatal("软删除的计划不能复用")
	}
	if result.Plan.Stage != model.ReviewPlanStageInitialMastery ||
		result.Plan.Version != 1 {
		t.Fatalf("新计划应从 S1 重新起算：%+v", result.Plan)
	}
	if !result.Plan.NextReviewAt.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("已经掌握应在 7 天后验证：%s", result.Plan.NextReviewAt)
	}
	if count := countReviewPlansForUser(t, pool, fixture.userID); count != 2 {
		t.Fatalf("软删除计划应保留，实际共 %d 条", count)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_RejectsStaleVersionAndForeignEvents
// 验证其他用户的事件、过期的事件版本和非法输入都不产生任何写入。
func TestReviewPlanRepository_ApplyReviewDecision_RejectsStaleVersionAndForeignEvents(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)
	other := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("其他用户的事件", func(t *testing.T) {
		_, err := reviewPlans.ApplyReviewDecision(
			ctx,
			ReviewDecisionInput{
				UserID:               fixture.userID,
				SourceEventID:        other.sourceID,
				Decision:             model.ReviewDecisionNeedsReview,
				ExpectedEventVersion: 1,
				Now:                  now,
			},
		)
		if !errors.Is(err, ErrLearningEventNotFound) {
			t.Fatalf("预期 ErrLearningEventNotFound，实际为 %v", err)
		}
	})

	t.Run("过期的事件版本", func(t *testing.T) {
		_, err := reviewPlans.ApplyReviewDecision(
			ctx,
			ReviewDecisionInput{
				UserID:               fixture.userID,
				SourceEventID:        fixture.sourceID,
				Decision:             model.ReviewDecisionNeedsReview,
				ExpectedEventVersion: 2,
				Now:                  now,
			},
		)
		if !errors.Is(err, ErrLearningEventVersionConflict) {
			t.Fatalf("预期 ErrLearningEventVersionConflict，实际为 %v", err)
		}
	})

	t.Run("非法输入", func(t *testing.T) {
		tests := []struct {
			name     string
			input    ReviewDecisionInput
			expected error
		}{
			{
				name: "缺少用户",
				input: ReviewDecisionInput{
					SourceEventID:        fixture.sourceID,
					Decision:             model.ReviewDecisionNeedsReview,
					ExpectedEventVersion: 1,
					Now:                  now,
				},
				expected: ErrReviewDecisionInvalidInput,
			},
			{
				name: "缺少来源事件",
				input: ReviewDecisionInput{
					UserID:               fixture.userID,
					Decision:             model.ReviewDecisionNeedsReview,
					ExpectedEventVersion: 1,
					Now:                  now,
				},
				expected: ErrReviewDecisionInvalidInput,
			},
			{
				name: "缺少事件版本",
				input: ReviewDecisionInput{
					UserID:        fixture.userID,
					SourceEventID: fixture.sourceID,
					Decision:      model.ReviewDecisionNeedsReview,
					Now:           now,
				},
				expected: ErrReviewDecisionInvalidInput,
			},
			{
				name: "缺少服务端时间",
				input: ReviewDecisionInput{
					UserID:               fixture.userID,
					SourceEventID:        fixture.sourceID,
					Decision:             model.ReviewDecisionNeedsReview,
					ExpectedEventVersion: 1,
				},
				expected: ErrReviewDecisionInvalidInput,
			},
			{
				name: "自评取值未知",
				input: ReviewDecisionInput{
					UserID:               fixture.userID,
					SourceEventID:        fixture.sourceID,
					Decision:             "maybe",
					ExpectedEventVersion: 1,
					Now:                  now,
				},
				expected: ErrReviewDecisionInvalidDecision,
			},
		}

		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				if _, err := reviewPlans.ApplyReviewDecision(
					ctx,
					test.input,
				); !errors.Is(err, test.expected) {
					t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
				}
			})
		}
	})

	// 被拒绝的请求不得留下自评事件或计划。
	for _, eventType := range []string{
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 1),
		reviewDecisionEventTypeName(model.ReviewDecisionMastered, 1),
	} {
		if count := countLearningEventsByType(
			t,
			pool,
			fixture.userID,
			eventType,
		); count != 0 {
			t.Fatalf("被拒绝的自评不得留下事件，实际 %d 条", count)
		}
	}
	if count := countReviewPlansForUser(t, pool, fixture.userID); count != 0 {
		t.Fatalf("被拒绝的自评不得留下计划，实际 %d 条", count)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_ResolvesLegacyKnowledgePoint
// 验证缺少规范编号的历史事件在事务内补解析，且不改写来源事件。
func TestReviewPlanRepository_ApplyReviewDecision_ResolvesLegacyKnowledgePoint(
	t *testing.T,
) {
	pool := setupTestDB(t)

	userID := createReviewPlanSchemaUser(t, pool)
	pointID := createReviewPlanRepositoryPoint(
		t,
		pool,
		userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
	)

	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh
	legacyID := insertLegacyLearningEvent(
		t,
		pool,
		userID,
		&subject,
		&educationStage,
		"作用域验证点",
		nil,
	)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	result, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               userID,
			SourceEventID:        legacyID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err != nil {
		t.Fatalf("历史事件自评失败：%v", err)
	}
	if !result.KnowledgePointResolved {
		t.Fatal("缺少规范编号的历史事件必须在事务内补解析")
	}
	if result.Plan == nil || result.Plan.KnowledgePointID != pointID {
		t.Fatalf("计划必须落在解析出的知识点上：%+v", result.Plan)
	}
	if result.AssessmentEvent == nil ||
		result.AssessmentEvent.KnowledgePointID == nil ||
		*result.AssessmentEvent.KnowledgePointID != pointID {
		t.Fatal("自评事件必须带上解析出的规范知识点")
	}

	// 补解析只用于本次写入：历史事件本身保持空值，等待统一回填流程。
	if link, _, _ := readLearningEventKnowledgePointLink(
		t,
		pool,
		legacyID,
	); link != nil {
		t.Fatalf("补解析不得改写来源事件，实际写入 %s", *link)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_RejectsUnresolvableLegacyEvent
// 验证无法确定规范知识点的历史事件不会写出任何数据。
func TestReviewPlanRepository_ApplyReviewDecision_RejectsUnresolvableLegacyEvent(
	t *testing.T,
) {
	pool := setupTestDB(t)

	userID := createReviewPlanSchemaUser(t, pool)
	legacyID := insertLegacyLearningEvent(
		t,
		pool,
		userID,
		nil,
		nil,
		"缺少作用域的历史知识点",
		nil,
	)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	_, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               userID,
			SourceEventID:        legacyID,
			Decision:             model.ReviewDecisionMastered,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if !errors.Is(err, ErrReviewDecisionKnowledgePointMissing) {
		t.Fatalf("预期 ErrReviewDecisionKnowledgePointMissing，实际为 %v", err)
	}
	if count := countLearningEventsByType(
		t,
		pool,
		userID,
		reviewDecisionEventTypeName(model.ReviewDecisionMastered, 1),
	); count != 0 {
		t.Fatalf("解析失败不得留下自评事件，实际 %d 条", count)
	}
	if count := countReviewPlansForUser(t, pool, userID); count != 0 {
		t.Fatalf("解析失败不得留下计划，实际 %d 条", count)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_ConcurrentDecisionsShareSinglePlan
// 验证同一事件的并发自评只会写入一条自评事件和一条计划。
func TestReviewPlanRepository_ApplyReviewDecision_ConcurrentDecisionsShareSinglePlan(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	const workers = 8
	results := make([]*ReviewDecisionResult, workers)
	decisionErrors := make([]error, workers)

	var group sync.WaitGroup
	for index := 0; index < workers; index++ {
		group.Add(1)
		go func(slot int) {
			defer group.Done()

			results[slot], decisionErrors[slot] =
				reviewPlans.ApplyReviewDecision(
					ctx,
					ReviewDecisionInput{
						UserID:               fixture.userID,
						SourceEventID:        fixture.sourceID,
						Decision:             model.ReviewDecisionNeedsReview,
						ExpectedEventVersion: 1,
						Now:                  now,
					},
				)
		}(index)
	}
	group.Wait()

	recorded := 0
	for index := 0; index < workers; index++ {
		if decisionErrors[index] != nil {
			t.Fatalf("第 %d 个并发自评失败：%v", index, decisionErrors[index])
		}
		result := results[index]
		if result == nil || result.Plan == nil {
			t.Fatalf("第 %d 个并发自评没有返回计划", index)
		}
		if result.DecisionRecorded {
			recorded++
		}
		if result.Plan.Stage != model.ReviewPlanStageNeedsConsolidation {
			t.Fatalf("并发自评后阶段应保持 S0：%+v", result.Plan)
		}
	}
	if recorded != 1 {
		t.Fatalf("同一事件的并发自评只能写入一次判断，实际 %d 次", recorded)
	}
	if count := countLearningEventsByType(
		t,
		pool,
		fixture.userID,
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 1),
	); count != 1 {
		t.Fatalf("并发自评只能留下一条自评事件，实际 %d 条", count)
	}
	if count := countReviewPlansForUser(t, pool, fixture.userID); count != 1 {
		t.Fatalf("并发自评只能留下一条计划，实际 %d 条", count)
	}
}

// TestReviewPlanRepository_ApplyReviewDecision_RollsBackWhenPlanWriteFails
// 验证自评事件、知识点解析和计划写入同生共死。
func TestReviewPlanRepository_ApplyReviewDecision_RollsBackWhenPlanWriteFails(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	blockReviewPlanWrites(t, pool)

	_, err := reviewPlans.ApplyReviewDecision(
		ctx,
		ReviewDecisionInput{
			UserID:               fixture.userID,
			SourceEventID:        fixture.sourceID,
			Decision:             model.ReviewDecisionNeedsReview,
			ExpectedEventVersion: 1,
			Now:                  now,
		},
	)
	if err == nil {
		t.Fatal("计划写入失败时自评必须整体失败")
	}
	if count := countLearningEventsByType(
		t,
		pool,
		fixture.userID,
		reviewDecisionEventTypeName(model.ReviewDecisionNeedsReview, 1),
	); count != 0 {
		t.Fatalf("自评事件必须随计划写入失败一起回滚，实际残留 %d 条", count)
	}
	if count := countReviewPlansForUser(t, pool, fixture.userID); count != 0 {
		t.Fatalf("计划写入失败后不得残留计划，实际 %d 条", count)
	}
}

// blockReviewPlanWrites 临时挡住 review_plans 的所有写入。
//
// 只有真的让计划写入失败，才能验证"自评事件已经写入、计划写入失败"时两者
// 一起回滚。触发器与函数都登记在 Cleanup 里，测试结束即删除。
func blockReviewPlanWrites(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()

	if _, err := pool.Exec(
		ctx,
		`
		CREATE OR REPLACE FUNCTION review_plan_test_block_writes()
		RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION '测试：阻止复习计划写入';
		END;
		$$ LANGUAGE plpgsql
		`,
	); err != nil {
		t.Fatalf("创建测试触发器函数失败：%v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`
		CREATE TRIGGER review_plan_test_block_writes
		BEFORE INSERT OR UPDATE ON review_plans
		FOR EACH ROW EXECUTE FUNCTION review_plan_test_block_writes()
		`,
	); err != nil {
		t.Fatalf("创建测试触发器失败：%v", err)
	}

	t.Cleanup(func() {
		if _, err := pool.Exec(
			context.Background(),
			"DROP TRIGGER IF EXISTS review_plan_test_block_writes ON review_plans",
		); err != nil {
			t.Errorf("清理测试触发器失败：%v", err)
		}
		if _, err := pool.Exec(
			context.Background(),
			"DROP FUNCTION IF EXISTS review_plan_test_block_writes()",
		); err != nil {
			t.Errorf("清理测试触发器函数失败：%v", err)
		}
	})
}

// TestReviewPlanRepository_TightenForNegativeEvent_ReschedulesAndDeduplicates
// 验证可信负向事件收紧排期、保留更早排期并只收紧一次。
func TestReviewPlanRepository_TightenForNegativeEvent_ReschedulesAndDeduplicates(
	t *testing.T,
) {
	pool := setupTestDB(t)
	fixture := createReviewPlanDecisionFixture(t, pool)

	ctx := context.Background()
	reviewPlans := NewReviewPlanRepository(pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	firstTrigger := fixture.sourceID
	secondTrigger := createReviewPlanTriggerEvent(t, pool, fixture.userID)

	seed, err := reviewPlans.Upsert(
		ctx,
		UpsertReviewPlanInput{
			UserID:                       fixture.userID,
			KnowledgePointID:             fixture.pointID,
			Stage:                        model.ReviewPlanStageMidTermStable,
			NextReviewAt:                 now.Add(10 * 24 * time.Hour),
			LatestTriggerLearningEventID: &firstTrigger,
		},
	)
	if err != nil {
		t.Fatalf("预置计划失败：%v", err)
	}

	// 已经记录过同一个触发事件：重放不重复收紧。
	plan, tightened, err := reviewPlans.TightenForNegativeEvent(
		ctx,
		TightenReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			TriggerEventID:   firstTrigger,
			Now:              now,
		},
	)
	if err != nil {
		t.Fatalf("同一触发事件收紧失败：%v", err)
	}
	if tightened || plan != nil {
		t.Fatalf("同一触发事件不得重复收紧：plan=%+v", plan)
	}

	// 新的负向事件把阶段拉回 S0，并把下一次复习提前到 now+1 天。
	plan, tightened, err = reviewPlans.TightenForNegativeEvent(
		ctx,
		TightenReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			TriggerEventID:   secondTrigger,
			Now:              now,
		},
	)
	if err != nil {
		t.Fatalf("收紧计划失败：%v", err)
	}
	if !tightened || plan == nil {
		t.Fatal("可信负向事件必须收紧计划")
	}
	if plan.Stage != model.ReviewPlanStageNeedsConsolidation {
		t.Fatalf("收紧必须回到 S0，实际为 S%d", plan.Stage)
	}
	if !plan.NextReviewAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("收紧应把下一次复习提前到 1 天后：%s", plan.NextReviewAt)
	}
	if plan.Status != model.ReviewPlanStatusActive {
		t.Fatalf("收紧不得改变计划状态：%s", plan.Status)
	}
	if plan.LatestTriggerLearningEventID == nil ||
		*plan.LatestTriggerLearningEventID != secondTrigger {
		t.Fatal("收紧必须记录新的触发事件")
	}
	if plan.Version != seed.Version+1 {
		t.Fatalf("收紧必须推进一次版本，实际为 %d", plan.Version)
	}

	// 同一个事件再触发一次仍然只收紧一次。
	if repeated, tightened, err := reviewPlans.TightenForNegativeEvent(
		ctx,
		TightenReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			TriggerEventID:   secondTrigger,
			Now:              now,
		},
	); err != nil || tightened || repeated != nil {
		t.Fatalf("重复触发不得再次收紧：plan=%+v", repeated)
	}

	// 排期比 now+1 天更早时保留更早的那个，只记录新的触发事件。
	earlier := now.Add(2 * time.Hour)
	if _, err := pool.Exec(
		ctx,
		"UPDATE review_plans SET next_review_at = $2 WHERE id = $1::uuid",
		plan.ID,
		earlier,
	); err != nil {
		t.Fatalf("调整计划排期失败：%v", err)
	}
	thirdTrigger := createReviewPlanTriggerEvent(t, pool, fixture.userID)
	earlierPlan, tightened, err := reviewPlans.TightenForNegativeEvent(
		ctx,
		TightenReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			TriggerEventID:   thirdTrigger,
			Now:              now,
		},
	)
	if err != nil || !tightened || earlierPlan == nil {
		t.Fatalf("收紧已有更早排期的计划失败：%v", err)
	}
	if !earlierPlan.NextReviewAt.Equal(earlier) {
		t.Fatalf("不得把更早的排期推后：%s", earlierPlan.NextReviewAt)
	}
	if earlierPlan.LatestTriggerLearningEventID == nil ||
		*earlierPlan.LatestTriggerLearningEventID != thirdTrigger {
		t.Fatal("收紧必须记录新的触发事件")
	}

	// 已经到期的计划交给复习流程，不在背后改写。
	overdueTrigger := createReviewPlanTriggerEvent(t, pool, fixture.userID)
	if plan, tightened, err := reviewPlans.TightenForNegativeEvent(
		ctx,
		TightenReviewPlanInput{
			UserID:           fixture.userID,
			KnowledgePointID: fixture.pointID,
			TriggerEventID:   overdueTrigger,
			Now:              now.Add(3 * time.Hour),
		},
	); err != nil || tightened || plan != nil {
		t.Fatalf("已到期的计划不得被收紧：plan=%+v err=%v", plan, err)
	}
}

// TestReviewPlanRepository_TightenForNegativeEvent_SkipsIneligiblePlans 验证
// 没有计划、暂停计划、软删除计划和非法输入都不产生写入。
func TestReviewPlanRepository_TightenForNegativeEvent_SkipsIneligiblePlans(
	t *testing.T,
) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("没有计划", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewPlanDecisionFixture(t, pool)
		reviewPlans := NewReviewPlanRepository(pool)

		plan, tightened, err := reviewPlans.TightenForNegativeEvent(
			ctx,
			TightenReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				TriggerEventID:   fixture.sourceID,
				Now:              now,
			},
		)
		if err != nil {
			t.Fatalf("没有计划时收紧不应报错：%v", err)
		}
		if tightened || plan != nil {
			t.Fatalf("没有计划时不得产生写入：plan=%+v", plan)
		}
		if count := countReviewPlansForUser(t, pool, fixture.userID); count != 0 {
			t.Fatalf("没有计划时不得创建计划，实际 %d 条", count)
		}
	})

	t.Run("暂停计划", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewPlanDecisionFixture(t, pool)
		reviewPlans := NewReviewPlanRepository(pool)

		seed, err := reviewPlans.Upsert(
			ctx,
			UpsertReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				Stage:            model.ReviewPlanStageShortTermStable,
				NextReviewAt:     now.Add(30 * 24 * time.Hour),
			},
		)
		if err != nil {
			t.Fatalf("预置计划失败：%v", err)
		}
		paused, err := reviewPlans.Pause(
			ctx,
			fixture.userID,
			seed.ID,
			seed.Version,
		)
		if err != nil {
			t.Fatalf("暂停计划失败：%v", err)
		}

		plan, tightened, err := reviewPlans.TightenForNegativeEvent(
			ctx,
			TightenReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				TriggerEventID:   fixture.sourceID,
				Now:              now,
			},
		)
		if err != nil {
			t.Fatalf("暂停计划收紧不应报错：%v", err)
		}
		if tightened || plan != nil {
			t.Fatalf("暂停计划不得被自动收紧：plan=%+v", plan)
		}

		current, err := reviewPlans.GetByID(ctx, fixture.userID, seed.ID)
		if err != nil {
			t.Fatalf("读取计划失败：%v", err)
		}
		if current.Stage != paused.Stage ||
			!current.NextReviewAt.Equal(paused.NextReviewAt) ||
			current.Version != paused.Version {
			t.Fatalf("暂停计划必须原样保留：%+v", current)
		}
	})

	t.Run("软删除计划", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewPlanDecisionFixture(t, pool)
		reviewPlans := NewReviewPlanRepository(pool)

		seed, err := reviewPlans.Upsert(
			ctx,
			UpsertReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				Stage:            model.ReviewPlanStageShortTermStable,
				NextReviewAt:     now.Add(30 * 24 * time.Hour),
			},
		)
		if err != nil {
			t.Fatalf("预置计划失败：%v", err)
		}
		if err := reviewPlans.SoftDelete(
			ctx,
			fixture.userID,
			seed.ID,
			seed.Version,
		); err != nil {
			t.Fatalf("软删除计划失败：%v", err)
		}

		plan, tightened, err := reviewPlans.TightenForNegativeEvent(
			ctx,
			TightenReviewPlanInput{
				UserID:           fixture.userID,
				KnowledgePointID: fixture.pointID,
				TriggerEventID:   fixture.sourceID,
				Now:              now,
			},
		)
		if err != nil {
			t.Fatalf("软删除计划收紧不应报错：%v", err)
		}
		if tightened || plan != nil {
			t.Fatalf("软删除计划不得被收紧：plan=%+v", plan)
		}
	})

	t.Run("非法输入", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewPlanDecisionFixture(t, pool)
		reviewPlans := NewReviewPlanRepository(pool)

		tests := []TightenReviewPlanInput{
			{KnowledgePointID: fixture.pointID, TriggerEventID: fixture.sourceID, Now: now},
			{UserID: fixture.userID, TriggerEventID: fixture.sourceID, Now: now},
			{UserID: fixture.userID, KnowledgePointID: fixture.pointID, Now: now},
			{UserID: fixture.userID, KnowledgePointID: fixture.pointID, TriggerEventID: fixture.sourceID},
		}
		for index, input := range tests {
			if _, _, err := reviewPlans.TightenForNegativeEvent(
				ctx,
				input,
			); !errors.Is(err, ErrReviewPlanTightenInvalidInput) {
				t.Fatalf("第 %d 组非法输入应被拒绝，实际为 %v", index, err)
			}
		}
	})
}

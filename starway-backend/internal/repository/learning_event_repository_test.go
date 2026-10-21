package repository

import (
	"context" // 为学习事件仓储集成测试提供数据库操作上下文。
	"errors"  // 判断仓储返回的稳定错误类型。
	"fmt"     // 生成唯一的 AgentRun 请求编号。
	"os"      // 从迁移文件里读取归一化表达式和兼容回填语句。
	"reflect" // 比较 pgvector 往返后的模型字段和向量。
	"strings" // 截取迁移文件的标记段落。
	"sync"    // 并发验证幂等创建和乐观锁状态转换。
	"testing" // 提供 Go 测试和子测试能力。
	"time"    // 构造稳定的分页顺序和并发测试超时。
	"unicode" // 逐字符比对时识别未分配码位。

	"github.com/jackc/pgx/v5"         // 识别 PostgreSQL 的无记录结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 测试连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用学习事件和对话状态常量。
)

func TestLearningEventRepository_Create_PreservesSourceMetadata(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()

	t.Run("主线来源", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		sourceID, runID := createLearningEventMainSource(t, pool, fixture)
		conversationID := fixture.conversationID
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceMain,
			sourceID,
			"main_answer",
			"physics.kinematics.acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID

		created, inserted, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if !inserted {
			t.Fatal("首次创建主线学习事件应报告新建")
		}
		requireLearningEventSource(t, created, event)
		stored, err := repository.GetByID(ctx, fixture.userID, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		requireLearningEventSource(t, stored, event)
	})

	t.Run("旁路来源", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		sourceID, runID := createLearningEventSideSource(t, pool, fixture)
		conversationID := fixture.conversationID
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceSide,
			sourceID,
			"side_question",
			"physics.kinematics.acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID

		created, inserted, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if !inserted {
			t.Fatal("首次创建旁路学习事件应报告新建")
		}
		requireLearningEventSource(t, created, event)
		stored, err := repository.GetByID(ctx, fixture.userID, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		requireLearningEventSource(t, stored, event)
	})

	t.Run("用户自评来源", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		sourceID := createLearningEventUUID(t, pool)
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceUserAction,
			sourceID,
			"self_assessment",
			"physics.kinematics.acceleration",
		)
		event.Status = ""

		created, inserted, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if !inserted {
			t.Fatal("首次创建用户自评事件应报告新建")
		}
		requireLearningEventSource(t, created, event)
		if created.Status != model.LearningEventStatusActive {
			t.Fatal("未指定事件状态时应使用 active 默认状态")
		}
		stored, err := repository.GetByID(ctx, fixture.userID, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		requireLearningEventSource(t, stored, event)
	})
}

func TestLearningEventRepository_Create_Idempotent(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()
	sourceID := createLearningEventUUID(t, pool)
	event := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		sourceID,
		"self_assessment",
		"physics.kinematics.acceleration",
	)

	first, created, err := repository.Create(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("首次创建应返回 created=true")
	}

	changedRetry := event
	changedRetry.Summary = "重复请求不能覆盖原记录"
	duplicate, created, err := repository.Create(ctx, changedRetry)
	if err != nil {
		t.Fatal(err)
	}
	if created || duplicate.ID != first.ID || duplicate.Summary != first.Summary {
		t.Fatal("重复来源必须返回原记录，不应覆盖已保存内容")
	}

	secondFixture := createAIConversationSchemaFixture(t, pool)
	otherUserEvent := newLearningEventRepositoryEvent(
		secondFixture.userID,
		model.LearningEventSourceUserAction,
		sourceID,
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	otherUserRecord, created, err := repository.Create(ctx, otherUserEvent)
	if err != nil {
		t.Fatal(err)
	}
	if !created || otherUserRecord.ID == first.ID {
		t.Fatal("相同外部来源编号在不同用户下必须各自创建")
	}
}

func TestLearningEventRepository_Create_ConcurrentIdempotency(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	event := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)

	const attempts = 8
	start := make(chan struct{})
	type result struct {
		event   *model.LearningEvent
		created bool
		err     error
	}
	results := make(chan result, attempts)
	var waitGroup sync.WaitGroup
	for range attempts {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			createdEvent, created, err := repository.Create(ctx, event)
			results <- result{event: createdEvent, created: created, err: err}
		}()
	}
	close(start)
	waitGroup.Wait()
	close(results)

	createdCount := 0
	storedID := ""
	for result := range results {
		if result.err != nil {
			t.Fatalf("并发幂等创建失败：%v", result.err)
		}
		if result.created {
			createdCount++
		}
		if storedID == "" {
			storedID = result.event.ID
		}
		if result.event.ID != storedID {
			t.Fatal("并发重复来源创建返回了不同事件 ID")
		}
	}
	if createdCount != 1 {
		t.Fatalf("并发重复创建应恰好新建一条，实际新建 %d 条", createdCount)
	}
}

func TestLearningEventRepository_ListByUser_FiltersAndPagination(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	otherFixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()
	now := time.Now().UTC()

	matchingIDs := make([]string, 0, 3)
	for index, offset := range []time.Duration{3, 2, 1} {
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceUserAction,
			createLearningEventUUID(t, pool),
			"self_assessment",
			"physics.kinematics.acceleration",
		)
		event.OccurredAt = now.Add(offset * time.Hour)
		created, _, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if index < 2 {
			matchingIDs = append(matchingIDs, created.ID)
		}
		if index == 2 {
			if _, err := repository.TransitionStatus(
				ctx,
				TransitionLearningEventStatusInput{
					UserID:          fixture.userID,
					EventID:         created.ID,
					ExpectedVersion: created.Version,
					Status:          model.LearningEventStatusDisputed,
				},
			); err != nil {
				t.Fatal(err)
			}
		}
	}

	otherUserEvent := newLearningEventRepositoryEvent(
		otherFixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	if _, _, err := repository.Create(ctx, otherUserEvent); err != nil {
		t.Fatal(err)
	}

	subject := "物理"
	knowledgePointKey := "physics.kinematics.acceleration"
	status := model.LearningEventStatusActive
	firstPage, err := repository.ListByUser(
		ctx,
		fixture.userID,
		LearningEventListFilter{
			Subject:           &subject,
			KnowledgePointKey: &knowledgePointKey,
			Status:            &status,
			Limit:             1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if firstPage.Total != 2 || len(firstPage.Items) != 1 || !firstPage.HasMore {
		t.Fatalf(
			"第一页分页结果错误：total=%d items=%d has_more=%v",
			firstPage.Total,
			len(firstPage.Items),
			firstPage.HasMore,
		)
	}
	if firstPage.Items[0].ID != matchingIDs[0] {
		t.Fatal("列表未按 occurred_at 降序稳定排序")
	}

	secondPage, err := repository.ListByUser(
		ctx,
		fixture.userID,
		LearningEventListFilter{
			Subject:           &subject,
			KnowledgePointKey: &knowledgePointKey,
			Status:            &status,
			Limit:             1,
			Offset:            1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if secondPage.Total != 2 || len(secondPage.Items) != 1 || secondPage.HasMore {
		t.Fatalf(
			"末页分页结果错误：total=%d items=%d has_more=%v",
			secondPage.Total,
			len(secondPage.Items),
			secondPage.HasMore,
		)
	}
	if secondPage.Items[0].ID != matchingIDs[1] {
		t.Fatal("第二页没有返回预期的第二条记录")
	}
}

func TestLearningEventRepository_ListByUser_RejectsInvalidPagination(t *testing.T) {
	repository := NewLearningEventRepository(setupTestDB(t))
	_, err := repository.ListByUser(
		context.Background(),
		missingAISchemaUUID,
		LearningEventListFilter{Limit: LearningEventPageMaxLimit + 1},
	)
	if !errors.Is(err, ErrLearningEventInvalidPagination) {
		t.Fatalf("超限分页应返回稳定错误，实际为：%v", err)
	}

	invalidStatus := "unknown"
	_, err = repository.ListByUser(
		context.Background(),
		missingAISchemaUUID,
		LearningEventListFilter{
			Status: &invalidStatus,
			Limit:  1,
		},
	)
	if !errors.Is(err, ErrLearningEventInvalidFilter) {
		t.Fatalf("无效状态筛选应返回稳定错误，实际为：%v", err)
	}
}

func TestLearningEventRepository_GetByID_AndWritesAreUserScoped(t *testing.T) {
	pool := setupTestDB(t)
	owner := createAIConversationSchemaFixture(t, pool)
	otherUser := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	sourceID, runID := createLearningEventMainSource(t, pool, owner)
	conversationID := owner.conversationID
	event := newLearningEventRepositoryEvent(
		owner.userID,
		model.LearningEventSourceMain,
		sourceID,
		"main_answer",
		"physics.kinematics.acceleration",
	)
	event.ConversationID = &conversationID
	event.SourceAgentRunID = &runID
	created, _, err := repository.Create(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.GetByID(context.Background(), otherUser.userID, created.ID); !errors.Is(err, ErrLearningEventNotFound) {
		t.Fatalf("其他用户读取事件应表现为不存在，实际为：%v", err)
	}
	if _, err := repository.UpdateEmbedding(
		context.Background(),
		otherUser.userID,
		created.ID,
		learningEventRepositoryVector(),
		"text-embedding-v4",
		"1",
	); !errors.Is(err, ErrLearningEventNotFound) {
		t.Fatalf("其他用户更新事件向量应表现为不存在，实际为：%v", err)
	}
	if _, err := repository.TransitionStatus(
		context.Background(),
		TransitionLearningEventStatusInput{
			UserID:          otherUser.userID,
			EventID:         created.ID,
			ExpectedVersion: created.Version,
			Status:          model.LearningEventStatusResolvedByUser,
		},
	); !errors.Is(err, ErrLearningEventNotFound) {
		t.Fatalf("其他用户更新事件状态应表现为不存在，实际为：%v", err)
	}
	if err := repository.DeleteAIEvent(context.Background(), otherUser.userID, created.ID); !errors.Is(err, ErrLearningEventNotFound) {
		t.Fatalf("其他用户删除事件应表现为不存在，实际为：%v", err)
	}

	stored, err := repository.GetByID(context.Background(), owner.userID, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.LearningEventStatusActive || stored.Embedding != nil {
		t.Fatal("越权写入尝试修改了原事件")
	}

	foreignConversation := owner.conversationID
	foreignSourceID := createLearningEventUUID(t, pool)
	foreignEvent := newLearningEventRepositoryEvent(
		otherUser.userID,
		model.LearningEventSourceMain,
		foreignSourceID,
		"main_answer",
		"physics.kinematics.acceleration",
	)
	foreignEvent.ConversationID = &foreignConversation
	foreignEvent.SourceAgentRunID = &runID
	if _, _, err := repository.Create(context.Background(), foreignEvent); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("事件不能关联到其他用户会话，实际为：%v", err)
	}
}

func TestLearningEventRepository_UpdateEmbedding(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	event := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	created, _, err := repository.Create(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}

	vector := learningEventRepositoryVector()
	updated, err := repository.UpdateEmbedding(
		context.Background(),
		fixture.userID,
		created.ID,
		vector,
		"text-embedding-v4",
		"1024-v1",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Embedding) != 1024 ||
		!reflect.DeepEqual(updated.Embedding, vector) ||
		updated.EmbeddingModel == nil || *updated.EmbeddingModel != "text-embedding-v4" ||
		updated.EmbeddingVersion == nil || *updated.EmbeddingVersion != "1024-v1" {
		t.Fatal("向量、模型名称或版本没有正确持久化")
	}
	if updated.Version != created.Version {
		t.Fatal("重新计算向量不应和用户可见状态版本冲突")
	}

	stored, err := repository.GetByID(context.Background(), fixture.userID, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Embedding, vector) {
		t.Fatal("向量从数据库读取后与写入值不一致")
	}

	if _, err := repository.UpdateEmbedding(
		context.Background(),
		fixture.userID,
		created.ID,
		vector[:3],
		"text-embedding-v4",
		"1024-v1",
	); !errors.Is(err, ErrLearningEventInvalidEmbedding) {
		t.Fatalf("错误维度应返回稳定向量错误，实际为：%v", err)
	}
}

func TestLearningEventRepository_UpdateEmbedding_CreateRejectsInvalidVectorMetadata(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	event := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	event.Embedding = []float32{1, 2, 3}
	modelName := "text-embedding-v4"
	version := "1"
	event.EmbeddingModel = &modelName
	event.EmbeddingVersion = &version
	if _, _, err := repository.Create(context.Background(), event); !errors.Is(err, ErrLearningEventInvalidEmbedding) {
		t.Fatalf("错误维度的创建应返回稳定向量错误，实际为：%v", err)
	}
}

func TestLearningEventRepository_TransitionStatus_OptimisticConcurrency(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	event := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	created, _, err := repository.Create(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	type result struct {
		event *model.LearningEvent
		err   error
	}
	results := make(chan result, 2)
	var waitGroup sync.WaitGroup
	for range 2 {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			updated, err := repository.TransitionStatus(
				ctx,
				TransitionLearningEventStatusInput{
					UserID:          fixture.userID,
					EventID:         created.ID,
					ExpectedVersion: created.Version,
					Status:          model.LearningEventStatusResolvedByUser,
				},
			)
			results <- result{event: updated, err: err}
		}()
	}
	close(start)
	waitGroup.Wait()
	close(results)

	successes := 0
	conflicts := 0
	for result := range results {
		switch {
		case result.err == nil:
			successes++
			if result.event.Version != created.Version+1 ||
				result.event.Status != model.LearningEventStatusResolvedByUser ||
				result.event.ResolvedAt == nil {
				t.Fatal("状态更新后的版本、状态或解决时间不正确")
			}
		case errors.Is(result.err, ErrLearningEventVersionConflict):
			conflicts++
		default:
			t.Fatalf("并发状态转换返回意外错误：%v", result.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("并发状态转换预期 1 次成功和 1 次冲突，实际成功 %d、冲突 %d", successes, conflicts)
	}

	if _, err := repository.TransitionStatus(
		ctx,
		TransitionLearningEventStatusInput{
			UserID:          fixture.userID,
			EventID:         created.ID,
			ExpectedVersion: created.Version,
			Status:          model.LearningEventStatusActive,
		},
	); !errors.Is(err, ErrLearningEventVersionConflict) {
		t.Fatalf("旧版本更新应返回乐观锁冲突，实际为：%v", err)
	}
	if _, err := repository.TransitionStatus(
		ctx,
		TransitionLearningEventStatusInput{
			UserID:          fixture.userID,
			EventID:         created.ID,
			ExpectedVersion: created.Version + 1,
			Status:          "unknown",
		},
	); !errors.Is(err, ErrLearningEventInvalidStatus) {
		t.Fatalf("非法目标状态应返回稳定错误，实际为：%v", err)
	}
}

func TestLearningEventRepository_DeleteAIEvent(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)

	mainSourceID, runID := createLearningEventMainSource(t, pool, fixture)
	conversationID := fixture.conversationID
	aiEvent := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceMain,
		mainSourceID,
		"main_answer",
		"physics.kinematics.acceleration",
	)
	aiEvent.ConversationID = &conversationID
	aiEvent.SourceAgentRunID = &runID
	createdAIEvent, _, err := repository.Create(context.Background(), aiEvent)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteAIEvent(context.Background(), fixture.userID, createdAIEvent.ID); err != nil {
		t.Fatalf("主线 AI 派生事件应允许删除：%v", err)
	}
	if _, err := repository.GetByID(context.Background(), fixture.userID, createdAIEvent.ID); !errors.Is(err, ErrLearningEventNotFound) {
		t.Fatalf("删除后事件应不存在，实际为：%v", err)
	}

	userAction := newLearningEventRepositoryEvent(
		fixture.userID,
		model.LearningEventSourceUserAction,
		createLearningEventUUID(t, pool),
		"self_assessment",
		"physics.kinematics.acceleration",
	)
	createdUserAction, _, err := repository.Create(context.Background(), userAction)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteAIEvent(context.Background(), fixture.userID, createdUserAction.ID); !errors.Is(err, ErrLearningEventNotDeletable) {
		t.Fatalf("用户自评不是纯 AI 派生事件，应拒绝删除：%v", err)
	}
}

func TestLearningEventRepository_Create_RejectsForeignSourceRun(t *testing.T) {
	pool := setupTestDB(t)
	owner := createAIConversationSchemaFixture(t, pool)
	otherUser := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningEventRepository(pool)
	sourceID, runID := createLearningEventMainSource(t, pool, owner)
	event := newLearningEventRepositoryEvent(
		otherUser.userID,
		model.LearningEventSourceMain,
		sourceID,
		"main_answer",
		"physics.kinematics.acceleration",
	)
	foreignConversationID := otherUser.conversationID
	event.ConversationID = &foreignConversationID
	event.SourceAgentRunID = &runID
	if _, _, err := repository.Create(context.Background(), event); !errors.Is(err, ErrAgentRunNotFound) {
		t.Fatalf("事件不能关联到其他用户的来源运行，实际为：%v", err)
	}
}

func TestLearningEventRepository_Create_RejectsMismatchedSourceMetadata(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()

	t.Run("主线事件不能关联旁路运行", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		sourceID, runID := createLearningEventSideSource(t, pool, fixture)
		conversationID := fixture.conversationID
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceMain,
			sourceID,
			"main_answer",
			"physics.kinematics.acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID
		if _, _, err := repository.Create(ctx, event); !errors.Is(err, ErrLearningEventInvalidSource) {
			t.Fatalf("主线事件关联旁路运行应被拒绝，实际为：%v", err)
		}
	})

	t.Run("主线来源编号必须属于该运行", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		_, runID := createLearningEventMainSource(t, pool, fixture)
		conversationID := fixture.conversationID
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceMain,
			createLearningEventUUID(t, pool),
			"main_answer",
			"physics.kinematics.acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID
		if _, _, err := repository.Create(ctx, event); !errors.Is(err, ErrLearningEventInvalidSource) {
			t.Fatalf("无关主线来源编号应被拒绝，实际为：%v", err)
		}
	})

	t.Run("旁路来源编号必须属于该运行", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		_, runID := createLearningEventSideSource(t, pool, fixture)
		conversationID := fixture.conversationID
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceSide,
			createLearningEventUUID(t, pool),
			"side_question",
			"physics.kinematics.acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID
		if _, _, err := repository.Create(ctx, event); !errors.Is(err, ErrLearningEventInvalidSource) {
			t.Fatalf("无关旁路来源编号应被拒绝，实际为：%v", err)
		}
	})

	t.Run("AI 来源必须包含会话和运行", func(t *testing.T) {
		fixture := createAIConversationSchemaFixture(t, pool)
		event := newLearningEventRepositoryEvent(
			fixture.userID,
			model.LearningEventSourceMain,
			createLearningEventUUID(t, pool),
			"main_answer",
			"physics.kinematics.acceleration",
		)
		if _, _, err := repository.Create(ctx, event); !errors.Is(err, ErrLearningEventInvalidSource) {
			t.Fatalf("缺少会话和 AgentRun 的 AI 来源应被拒绝，实际为：%v", err)
		}
	})
}

func newLearningEventRepositoryEvent(
	userID string,
	sourceType string,
	sourceID string,
	eventType string,
	knowledgePointKey string,
) model.LearningEvent {
	subject := "物理"
	educationStage := "高中"
	return model.LearningEvent{
		UserID:              userID,
		Subject:             &subject,
		EducationStage:      &educationStage,
		KnowledgePointKey:   knowledgePointKey,
		KnowledgePointLabel: "匀变速直线运动",
		EventType:           eventType,
		EvidenceDirection:   model.LearningEventEvidenceDirectionNeutral,
		EvidenceStrength:    model.LearningEventEvidenceStrengthMedium,
		Confidence:          0.75,
		Summary:             "学习事件仓储测试摘要",
		SourceType:          sourceType,
		SourceID:            sourceID,
		Status:              model.LearningEventStatusActive,
	}
}

func createLearningEventUUID(
	t *testing.T,
	pool *pgxpool.Pool,
) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(
		context.Background(),
		"SELECT gen_random_uuid()::text",
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func createLearningEventMainSource(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture aiConversationSchemaFixture,
) (string, string) {
	t.Helper()
	userMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"请解释匀变速直线运动",
		model.MessageStatusCompleted,
	)
	assistantMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"这里是完整回答",
		model.MessageStatusCompleted,
	)
	now := time.Now().UTC()
	var runID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id,
			user_message_id,
			assistant_message_id,
			request_id,
			status,
			started_at,
			finished_at
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'completed', $5, $5)
		RETURNING id::text`,
		fixture.conversationID,
		userMessageID,
		assistantMessageID,
		fmt.Sprintf("learning-event-main-%d", now.UnixNano()),
		now,
	).Scan(&runID)
	if err != nil {
		t.Fatal(err)
	}
	return assistantMessageID, runID
}

func createLearningEventSideSource(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture aiConversationSchemaFixture,
) (string, string) {
	t.Helper()
	anchorMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"这里是用于开启旁路的完整回答",
		model.MessageStatusCompleted,
	)
	var sideThreadID string
	if err := pool.QueryRow(
		context.Background(),
		`INSERT INTO side_threads (conversation_id, anchor_message_id)
		 VALUES ($1::uuid, $2::uuid)
		 RETURNING id::text`,
		fixture.conversationID,
		anchorMessageID,
	).Scan(&sideThreadID); err != nil {
		t.Fatal(err)
	}
	var sideInteractionID string
	if err := pool.QueryRow(
		context.Background(),
		`INSERT INTO side_interactions (
			side_thread_id,
			turn_number,
			question_content,
			answer_content
		)
		VALUES ($1::uuid, 1, '旁路追问', '旁路回答')
		RETURNING id::text`,
		sideThreadID,
	).Scan(&sideInteractionID); err != nil {
		t.Fatal(err)
	}
	var runID string
	now := time.Now().UTC()
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id,
			request_id,
			mode,
			side_interaction_id,
			status,
			started_at,
			finished_at
		)
		VALUES ($1::uuid, $2, $3, $4::uuid, 'completed', $5, $5)
		RETURNING id::text`,
		fixture.conversationID,
		fmt.Sprintf("learning-event-side-%d", time.Now().UnixNano()),
		model.AgentRunModeSide,
		sideInteractionID,
		now,
	).Scan(&runID)
	if err != nil {
		t.Fatal(err)
	}
	return sideInteractionID, runID
}

func learningEventRepositoryVector() []float32 {
	vector := make([]float32, 1024)
	for index := range vector {
		vector[index] = float32(index+1) / 1024
	}
	return vector
}

func requireLearningEventSource(
	t *testing.T,
	actual *model.LearningEvent,
	expected model.LearningEvent,
) {
	t.Helper()
	if actual.ID == "" ||
		actual.UserID != expected.UserID ||
		actual.SourceType != expected.SourceType ||
		actual.SourceID != expected.SourceID ||
		actual.EventType != expected.EventType ||
		actual.ConversationID == nil != (expected.ConversationID == nil) ||
		actual.SourceAgentRunID == nil != (expected.SourceAgentRunID == nil) {
		t.Fatal("学习事件来源字段没有完整保留")
	}
	if expected.ConversationID != nil && *actual.ConversationID != *expected.ConversationID {
		t.Fatal("学习事件会话来源不正确")
	}
	if expected.SourceAgentRunID != nil && *actual.SourceAgentRunID != *expected.SourceAgentRunID {
		t.Fatal("学习事件 AgentRun 来源不正确")
	}
}

func TestLearningEventRepository_Create_LinksCanonicalKnowledgePoint(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()
	fixture := createAIConversationSchemaFixture(t, pool)

	t.Run("目录名称和别名", func(t *testing.T) {
		// 每个用例的标签都只在一个作用域内能命中目录，期望编号用 SQL 按
		// 正式名称取，避免拿仓储的解析结果当自己的预期值。
		cases := []struct {
			subject        string
			educationStage string
			label          string
			displayName    string
		}{
			{
				subject:        model.KnowledgePointSubjectPhysics,
				educationStage: model.KnowledgePointEducationStageHigh,
				label:          "匀变速直线运动",
				displayName:    "匀变速直线运动",
			},
			{
				subject:        model.KnowledgePointSubjectPhysics,
				educationStage: model.KnowledgePointEducationStageHigh,
				label:          "匀加速直线运动",
				displayName:    "匀变速直线运动",
			},
			{
				subject:        model.KnowledgePointSubjectPhysics,
				educationStage: model.KnowledgePointEducationStageHigh,
				label:          "质点参考系位移与路程",
				displayName:    "质点、参考系、位移与路程",
			},
			{
				subject:        model.KnowledgePointSubjectMath,
				educationStage: model.KnowledgePointEducationStageMiddle,
				label:          "ＡＳＡ",
				displayName:    "全等三角形",
			},
			{
				subject:        model.KnowledgePointSubjectMath,
				educationStage: model.KnowledgePointEducationStagePrimary,
				label:          "直线射线与线段",
				displayName:    "直线、射线与线段",
			},
		}

		for _, testCase := range cases {
			subject := testCase.subject
			educationStage := testCase.educationStage
			expectedID := learningEventKnowledgePointCatalogID(
				t,
				pool,
				subject,
				educationStage,
				testCase.displayName,
			)

			event := learningEventKnowledgePointEvent(
				t,
				pool,
				fixture.userID,
				&subject,
				&educationStage,
				testCase.label,
			)
			created, inserted, err := repository.Create(ctx, event)
			if err != nil {
				t.Fatalf("创建标签 %q 的学习事件失败：%v", testCase.label, err)
			}
			if !inserted {
				t.Fatalf("首次创建标签 %q 的学习事件应报告新建", testCase.label)
			}
			if created.KnowledgePointID == nil {
				t.Fatalf(
					"标签 %q 应关联到目录知识点 %q，实际没有关联",
					testCase.label,
					testCase.displayName,
				)
			}
			if *created.KnowledgePointID != expectedID {
				t.Fatalf(
					"标签 %q 关联到 %s，预期关联到 %s",
					testCase.label,
					*created.KnowledgePointID,
					expectedID,
				)
			}
			if created.KnowledgePointLabel != testCase.label ||
				created.KnowledgePointKey != testCase.label {
				t.Fatal("关联规范知识点不应改写事件发生时的文本快照")
			}
		}
	})

	t.Run("未知名称创建临时知识点并复用", func(t *testing.T) {
		subject := model.KnowledgePointSubjectPhysics
		educationStage := model.KnowledgePointEducationStageHigh
		label := knowledgePointRepositoryName("事件未知名称")
		registerKnowledgePointRepositoryCleanup(
			t,
			pool,
			subject,
			educationStage,
			label,
		)

		event := learningEventKnowledgePointEvent(
			t,
			pool,
			fixture.userID,
			&subject,
			&educationStage,
			label,
		)
		created, _, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if created.KnowledgePointID == nil {
			t.Fatal("目录中没有的名称应创建临时知识点并关联")
		}
		pointID := *created.KnowledgePointID

		var canonicalKey, displayName, origin string
		err = pool.QueryRow(
			ctx,
			`SELECT canonical_key, display_name, origin
			 FROM knowledge_points
			 WHERE id = $1::uuid`,
			pointID,
		).Scan(&canonicalKey, &displayName, &origin)
		if err != nil {
			t.Fatalf("读取临时知识点失败：%v", err)
		}
		if canonicalKey != NormalizeKnowledgePointAlias(label) ||
			displayName != label ||
			origin != model.KnowledgePointOriginProvisional {
			t.Fatalf(
				"临时知识点的稳定键 %q、名称 %q 或来源 %q 不正确",
				canonicalKey,
				displayName,
				origin,
			)
		}

		// 只有标点和空白不同的写法归一化后同名，必须复用同一个临时知识点，
		// 否则同一知识点会被拆成多条记录。
		for _, variant := range []string{
			label + "。",
			"\u3000" + label + " ",
		} {
			variantEvent := learningEventKnowledgePointEvent(
				t,
				pool,
				fixture.userID,
				&subject,
				&educationStage,
				variant,
			)
			variantCreated, _, err := repository.Create(ctx, variantEvent)
			if err != nil {
				t.Fatal(err)
			}
			if variantCreated.KnowledgePointID == nil ||
				*variantCreated.KnowledgePointID != pointID {
				t.Fatalf(
					"写法 %q 归一化后同名，应复用同一个临时知识点",
					variant,
				)
			}
		}
		if count := countKnowledgePointRows(
			t,
			pool,
			subject,
			educationStage,
			NormalizeKnowledgePointAlias(label),
		); count != 1 {
			t.Fatalf("同一名称只应有一个临时知识点，实际为 %d 个", count)
		}
	})

	t.Run("自动提取事件写入规范编号", func(t *testing.T) {
		// 这条事件的形状与 LearningEventIngestionService 写入的完全一致：
		// 主线来源、主线运行、运行时给出的文本快照。提取服务只负责传递文本，
		// 规范编号必须由仓储在同一个事务里补上。
		extractionFixture := createAIConversationSchemaFixture(t, pool)
		sourceID, runID := createLearningEventMainSource(t, pool, extractionFixture)
		conversationID := extractionFixture.conversationID
		event := newLearningEventRepositoryEvent(
			extractionFixture.userID,
			model.LearningEventSourceMain,
			sourceID,
			"learning_signal",
			"physics.kinematics.uniform_acceleration",
		)
		event.ConversationID = &conversationID
		event.SourceAgentRunID = &runID
		subject := model.KnowledgePointSubjectPhysics
		educationStage := model.KnowledgePointEducationStageHigh
		event.Subject = &subject
		event.EducationStage = &educationStage
		expectedID := learningEventKnowledgePointCatalogID(
			t,
			pool,
			subject,
			educationStage,
			event.KnowledgePointLabel,
		)

		created, inserted, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if !inserted {
			t.Fatal("首次创建自动提取事件应报告新建")
		}
		if created.KnowledgePointID == nil || *created.KnowledgePointID != expectedID {
			t.Fatalf("自动提取事件应关联到目录知识点 %s", expectedID)
		}
		if created.KnowledgePointKey != event.KnowledgePointKey ||
			created.KnowledgePointLabel != event.KnowledgePointLabel {
			t.Fatal("关联规范编号不应改写运行时给出的文本快照")
		}
	})

	t.Run("同名知识点按学段区分", func(t *testing.T) {
		// 目录里只有物理高中的匀变速直线运动，数学高中没有，因此同一个
		// 名称在另一个学段必须落到另一个知识点上。
		subject := model.KnowledgePointSubjectMath
		educationStage := model.KnowledgePointEducationStageHigh
		label := "匀变速直线运动"
		registerKnowledgePointRepositoryCleanup(
			t,
			pool,
			subject,
			educationStage,
			label,
		)
		physicsID := learningEventKnowledgePointCatalogID(
			t,
			pool,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
			label,
		)

		event := learningEventKnowledgePointEvent(
			t,
			pool,
			fixture.userID,
			&subject,
			&educationStage,
			label,
		)
		created, _, err := repository.Create(ctx, event)
		if err != nil {
			t.Fatal(err)
		}
		if created.KnowledgePointID == nil {
			t.Fatal("数学高中没有该知识点时应创建临时知识点")
		}
		if *created.KnowledgePointID == physicsID {
			t.Fatal("不同学段的知识点不能互相共用")
		}

		var pointSubject, pointStage, origin string
		err = pool.QueryRow(
			ctx,
			`SELECT subject, education_stage, origin
			 FROM knowledge_points
			 WHERE id = $1::uuid`,
			*created.KnowledgePointID,
		).Scan(&pointSubject, &pointStage, &origin)
		if err != nil {
			t.Fatalf("读取临时知识点失败：%v", err)
		}
		if pointSubject != subject ||
			pointStage != educationStage ||
			origin != model.KnowledgePointOriginProvisional {
			t.Fatalf(
				"临时知识点的作用域 %s/%s 或来源 %q 不正确",
				pointSubject,
				pointStage,
				origin,
			)
		}
	})

	t.Run("无法确定作用域或名称时保持空关联", func(t *testing.T) {
		cases := []struct {
			name           string
			subject        *string
			educationStage *string
			label          string
		}{
			{
				name:  "学科和学段缺失",
				label: "匀变速直线运动",
			},
			{
				// 历史数据里存在旧写法的中文取值，无法判断属于哪个作用域，
				// 此时宁可保持空值也不能猜。
				name:           "学科和学段不是规范取值",
				subject:        learningEventTextPointer("物理"),
				educationStage: learningEventTextPointer("高中"),
				label:          "匀变速直线运动",
			},
			{
				name:           "名称归一化后为空",
				subject:        learningEventTextPointer(model.KnowledgePointSubjectPhysics),
				educationStage: learningEventTextPointer(model.KnowledgePointEducationStageHigh),
				label:          "、、、",
			},
		}

		for _, testCase := range cases {
			event := learningEventKnowledgePointEvent(
				t,
				pool,
				fixture.userID,
				testCase.subject,
				testCase.educationStage,
				testCase.label,
			)
			created, inserted, err := repository.Create(ctx, event)
			if err != nil {
				t.Fatalf("用例 %s：创建学习事件失败：%v", testCase.name, err)
			}
			if !inserted {
				t.Fatalf("用例 %s：事件仍应正常写入", testCase.name)
			}
			if created.KnowledgePointID != nil {
				t.Fatalf(
					"用例 %s：不应关联知识点，实际关联到 %s",
					testCase.name,
					*created.KnowledgePointID,
				)
			}
			if created.KnowledgePointLabel != testCase.label {
				t.Fatalf("用例 %s：文本快照必须原样保留", testCase.name)
			}
		}

		// 无法归一化时不允许留下稳定键为空的知识点。
		if count := countKnowledgePointRows(
			t,
			pool,
			model.KnowledgePointSubjectPhysics,
			model.KnowledgePointEducationStageHigh,
			"",
		); count != 0 {
			t.Fatalf("名称归一化后为空时不应创建知识点，实际为 %d 个", count)
		}
	})
}

func TestLearningEventRepository_Create_RollsBackKnowledgePointWithEvent(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()
	fixture := createAIConversationSchemaFixture(t, pool)

	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh
	label := knowledgePointRepositoryName("事件回滚")
	canonicalKey := NormalizeKnowledgePointAlias(label)
	registerKnowledgePointRepositoryCleanup(t, pool, subject, educationStage, label)

	// 置信度超出 0 到 1 会被数据库拒绝。知识点解析和事件写入在同一个事务
	// 里，失败时必须一起回滚，否则会留下没有任何事件引用的临时知识点。
	event := learningEventKnowledgePointEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		label,
	)
	event.Confidence = 1.5
	if _, _, err := repository.Create(ctx, event); err == nil {
		t.Fatal("置信度超出范围的事件应被数据库拒绝")
	}
	if count := countKnowledgePointRows(
		t,
		pool,
		subject,
		educationStage,
		canonicalKey,
	); count != 0 {
		t.Fatalf("事件写入失败后不应留下临时知识点，实际为 %d 个", count)
	}
	var stored int
	if err := pool.QueryRow(
		ctx,
		`SELECT count(*)
		 FROM learning_events
		 WHERE user_id = $1::uuid
		   AND source_type = $2
		   AND source_id = $3`,
		fixture.userID,
		model.LearningEventSourcePractice,
		event.SourceID,
	).Scan(&stored); err != nil {
		t.Fatalf("统计学习事件失败：%v", err)
	}
	if stored != 0 {
		t.Fatalf("写入失败的事件不应留在库里，实际为 %d 条", stored)
	}

	// 用同一个来源键重试：成功即证明上次失败没有留下任何半成品，
	// 否则幂等键会命中残留记录并返回 inserted=false。
	event.Confidence = 0.6
	created, inserted, err := repository.Create(ctx, event)
	if err != nil {
		t.Fatalf("重试创建学习事件失败：%v", err)
	}
	if !inserted {
		t.Fatal("失败重试应真正写入，说明上次没有留下残留记录")
	}
	if created.KnowledgePointID == nil {
		t.Fatal("重试成功后应关联到临时知识点")
	}
	if count := countKnowledgePointRows(
		t,
		pool,
		subject,
		educationStage,
		canonicalKey,
	); count != 1 {
		t.Fatalf("重试成功后应恰好有一个临时知识点，实际为 %d 个", count)
	}
}

func TestLearningEventRepository_BackfillsLegacyKnowledgePoints(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()
	fixture := createAIConversationSchemaFixture(t, pool)
	backfill := readLearningEventKnowledgePointBackfill(t)

	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh

	// 目录命中：目录里的正式名称带顿号，事件标签去掉顿号后必须回填。
	punctuatedID := learningEventKnowledgePointCatalogID(
		t,
		pool,
		subject,
		educationStage,
		"质点、参考系、位移与路程",
	)
	matchedEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		"质点参考系位移与路程",
		nil,
	)
	// 希腊字母不是保留字符，两个实现都会删除它，因此仍应命中。
	greekEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		"α质点参考系位移与路程",
		nil,
	)
	// 〇是汉字而不是标点，删掉它就会和"质点参考系位移与路程"撞名，
	// 因此必须保持空值：这类误配比漏配危险得多。
	circleEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		"〇质点参考系位移与路程",
		nil,
	)
	// 未知名称没有可确定的目录项，保留空值等待运行时解析或人工处理。
	unknownEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		knowledgePointRepositoryName("回填未知"),
		nil,
	)
	// 学科或学段缺失时无法确定解析作用域。
	missingScopeEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		nil,
		nil,
		"质点参考系位移与路程",
		nil,
	)
	// 已经关联过的事件必须原样保留，回填只处理空值。
	presetID := learningEventKnowledgePointCatalogID(
		t,
		pool,
		subject,
		educationStage,
		"匀变速直线运动",
	)
	presetEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		"质点参考系位移与路程",
		presetID,
	)

	// 跨分支多义：一个临时知识点的稳定键等于该名称，另一个知识点把该
	// 名称登记成了别名，同时命中两个不同知识点时不能猜。
	ambiguousLabel := knowledgePointRepositoryName("回填多义")
	ambiguousKey := NormalizeKnowledgePointAlias(ambiguousLabel)
	insertKnowledgePointRow(
		t,
		pool,
		subject,
		educationStage,
		ambiguousKey,
		ambiguousLabel,
	)
	aliasPointID := createKnowledgePointInScope(t, pool, subject, educationStage)
	createKnowledgePointAliasWithName(
		t,
		pool,
		aliasPointID,
		subject,
		educationStage,
		ambiguousKey,
		ambiguousLabel,
	)
	ambiguousEventID := insertLegacyLearningEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		ambiguousLabel,
		nil,
	)

	var pointsBefore, aliasesBefore int
	if err := pool.QueryRow(
		ctx,
		`SELECT
			(SELECT count(*) FROM knowledge_points),
			(SELECT count(*) FROM knowledge_point_aliases)`,
	).Scan(&pointsBefore, &aliasesBefore); err != nil {
		t.Fatalf("统计回填前的目录规模失败：%v", err)
	}

	// 回填语句直接取自迁移文件，执行两次验证幂等。
	for round := 1; round <= 2; round++ {
		if _, err := pool.Exec(ctx, backfill); err != nil {
			t.Fatalf("第 %d 次执行兼容回填失败：%v", round, err)
		}
	}

	var pointsAfter, aliasesAfter int
	if err := pool.QueryRow(
		ctx,
		`SELECT
			(SELECT count(*) FROM knowledge_points),
			(SELECT count(*) FROM knowledge_point_aliases)`,
	).Scan(&pointsAfter, &aliasesAfter); err != nil {
		t.Fatalf("统计回填后的目录规模失败：%v", err)
	}
	if pointsAfter != pointsBefore || aliasesAfter != aliasesBefore {
		t.Fatalf(
			"兼容回填不应增删知识点或别名：知识点 %d 到 %d，别名 %d 到 %d",
			pointsBefore,
			pointsAfter,
			aliasesBefore,
			aliasesAfter,
		)
	}

	cases := []struct {
		name     string
		eventID  string
		expected string
	}{
		{name: "目录名称去标点", eventID: matchedEventID, expected: punctuatedID},
		{name: "被删除字符不影响命中", eventID: greekEventID, expected: punctuatedID},
		{name: "汉字〇不能当成标点删除", eventID: circleEventID},
		{name: "未知名称保持空值", eventID: unknownEventID},
		{name: "缺少作用域保持空值", eventID: missingScopeEventID},
		{name: "已有编号不被改写", eventID: presetEventID, expected: presetID},
		{name: "多义名称保持空值", eventID: ambiguousEventID},
	}
	for _, testCase := range cases {
		requireLearningEventKnowledgePointLink(
			t,
			pool,
			testCase.eventID,
			testCase.expected,
			testCase.name,
		)
	}

	// 文本快照是事件发生时的证据，回填只补规范编号。
	_, label, key := readLearningEventKnowledgePointLink(t, pool, matchedEventID)
	if label != "质点参考系位移与路程" || key != label {
		t.Fatalf("兼容回填改写了事件文本快照：%q / %q", label, key)
	}
	_, circleLabel, _ := readLearningEventKnowledgePointLink(t, pool, circleEventID)
	if circleLabel != "〇质点参考系位移与路程" {
		t.Fatalf("兼容回填改写了事件文本快照：%q", circleLabel)
	}
}

func TestLearningEventRepository_KnowledgePointFoldMatchesGo(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()
	fold := readLearningEventKnowledgePointFold(t)

	// 逐字符比对是回填安全性的直接证据：只有 SQL 和 Go 折叠出同一个字符串，
	// 兼容回填才可能把旧事件准确挂到目录知识点上。表达式直接取自迁移文件，
	// 迁移改了测试就会跟着变。
	t.Run("每个BMP字符", func(t *testing.T) {
		symbols := make([]string, 0, 0xFFFF)
		for code := 0x0001; code <= 0xFFFF; code++ {
			if code >= 0xD800 && code <= 0xDFFF {
				// 代理区不是合法码位，Go 会替换成 U+FFFD，比较的已经不是
				// 同一个字符。
				continue
			}
			symbols = append(symbols, string(rune(code)))
		}
		requireLearningEventFoldMatchesGo(t, pool, fold, symbols, "a", "1")
	})

	t.Run("非BMP样本和汉字区间边界", func(t *testing.T) {
		symbols := []string{
			"\U00016FE2",  // Go 汉字表 R32 区间起点
			"\U00016FE4",  // 紧邻区间之后的已分配码位
			"\U0001F600",  // 表情符号，两边都应删除
			"\U0001D400",  // NFKC 折叠成拉丁字母 A
			"\U0001D7CE",  // NFKC 折叠成数字 0
			"\U00020000",  // Go 汉字表 R32 区间起点
			"\U0002A6DF",  // Go 汉字表区间终点
			"\U0002A6E0",  // 紧邻区间之后的码位
			"\U0002EBE0",  // Go 汉字表区间终点
			"\U0002EBE1",  // 紧邻区间之后的码位
			"\U0002F800",  // Go 汉字表兼容补充区间起点
			"\U00030000",  // Go 汉字表 R32 最后一个区间起点
			"\U000323AF",  // Go 汉字表最后一个区间终点
			"\U000323B0",  // 紧邻区间之后的码位
			"\U000E0100",  // 变体选择符，两边都应删除
			"\U00010FFFF", // 最大码位，两边都应删除
		}
		requireLearningEventFoldMatchesGo(t, pool, fold, symbols, "a", "1")
	})

	t.Run("首尾空白与标点", func(t *testing.T) {
		// 去空白和删字符是两步，标点和空白出现在名称开头、中间、结尾时
		// 结果都必须与 Go 一致。
		symbols := []string{
			" ", "\t", "\n", "\r", "\v", "\f",
			"\u0085", // NEL：Go 视为空白，PostgreSQL 的 btrim 不处理
			"\u00a0", "\u1680", "\u2000", "\u2007",
			"\u2028", "\u2029", "\u202f", "\u205f",
			"\u3000", "\u200b", "\ufeff",
			".", "\u3001", "\u3002", "\uff0c", "\uff08", "\uff09",
			"\u00d7", "\u2236", "\uff5c", "_", "~", "-", "=",
			"a", "0", "F", "x", "\u4e05",
		}
		positions := []struct {
			name   string
			prefix string
			suffix string
		}{
			{name: "开头", suffix: "a1"},
			{name: "中间", prefix: "a", suffix: "1"},
			{name: "结尾", prefix: "a1"},
		}
		for _, position := range positions {
			t.Run(position.name, func(t *testing.T) {
				requireLearningEventFoldMatchesGo(
					t,
					pool,
					fold,
					symbols,
					position.prefix,
					position.suffix,
				)
			})
		}
	})

	t.Run("目录别名与正式名称", func(t *testing.T) {
		// 目录里 1300 多条别名和 373 个正式名称是线上真实数据，逐个比对
		// 才能证明回填不会漏挂任何目录知识点。
		rows, err := pool.Query(
			ctx,
			`SELECT alias.normalized_alias, `+fold+`
			 FROM (
				SELECT normalized_alias,
				       display_alias AS knowledge_point_label
				FROM knowledge_point_aliases
			 ) AS alias`,
		)
		if err != nil {
			t.Fatalf("比对目录别名失败：%v", err)
		}
		compared := 0
		for rows.Next() {
			var expected, actual string
			if err := rows.Scan(&expected, &actual); err != nil {
				t.Fatal(err)
			}
			if actual != expected {
				t.Fatalf(
					"目录别名的 SQL 归一化结果为 %q，存储值为 %q",
					actual,
					expected,
				)
			}
			compared++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if compared == 0 {
			t.Fatal("目录里没有别名，比对没有意义")
		}

		var missing int
		if err := pool.QueryRow(
			ctx,
			`SELECT count(*)
			 FROM (
				SELECT id, display_name AS knowledge_point_label
				FROM knowledge_points
			 ) AS point
			 WHERE NOT EXISTS (
				SELECT 1
				FROM knowledge_point_aliases AS alias
				WHERE alias.knowledge_point_id = point.id
				  AND alias.normalized_alias = `+fold+`
			 )`,
		).Scan(&missing); err != nil {
			t.Fatalf("比对目录正式名称失败：%v", err)
		}
		if missing != 0 {
			t.Fatalf("有 %d 个目录知识点的正式名称在别名表里找不到，回填会漏挂", missing)
		}
	})
}

func TestLearningEventRepository_DeletingKnowledgePointKeepsEventSnapshot(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewLearningEventRepository(pool)
	ctx := context.Background()
	fixture := createAIConversationSchemaFixture(t, pool)

	subject := model.KnowledgePointSubjectPhysics
	educationStage := model.KnowledgePointEducationStageHigh
	label := knowledgePointRepositoryName("事件删除知识点")
	registerKnowledgePointRepositoryCleanup(t, pool, subject, educationStage, label)

	event := learningEventKnowledgePointEvent(
		t,
		pool,
		fixture.userID,
		&subject,
		&educationStage,
		label,
	)
	created, _, err := repository.Create(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if created.KnowledgePointID == nil {
		t.Fatal("未知名称应关联到临时知识点")
	}

	// 删除知识点（合并或清理临时知识点）不能让历史事件一起消失：
	// 事件仍然靠文本快照保持可读，只失去规范指针。
	if _, err := pool.Exec(
		ctx,
		`DELETE FROM knowledge_points WHERE id = $1::uuid`,
		*created.KnowledgePointID,
	); err != nil {
		t.Fatalf("删除知识点失败：%v", err)
	}

	stored, err := repository.GetByID(ctx, fixture.userID, created.ID)
	if err != nil {
		t.Fatalf("知识点删除后学习事件应仍然可读：%v", err)
	}
	if stored.KnowledgePointID != nil {
		t.Fatalf("知识点删除后规范编号应置空，实际为 %s", *stored.KnowledgePointID)
	}
	if stored.KnowledgePointLabel != label || stored.KnowledgePointKey != label {
		t.Fatal("知识点删除后事件的文本快照必须保持不变")
	}
}

// learningEventKnowledgePointMigrationPath 是学习事件增加规范知识点编号的迁移。
//
// 归一化表达式和兼容回填语句都从这一个文件里取出，测试跑的就是迁移写的 SQL，
// 不会出现"迁移改了、测试还在比对旧副本"的漂移。
const learningEventKnowledgePointMigrationPath = "../../migrations/20260914020000_link_learning_events_to_knowledge_points.sql"

// readLearningEventKnowledgePointFold 取出迁移里的归一化表达式。
func readLearningEventKnowledgePointFold(t *testing.T) string {
	t.Helper()
	return readLearningEventMigrationSection(
		t,
		"-- G7_NORMALIZATION_BEGIN",
		"-- G7_NORMALIZATION_END",
	)
}

// readLearningEventKnowledgePointBackfill 取出迁移里的兼容回填语句。
func readLearningEventKnowledgePointBackfill(t *testing.T) string {
	t.Helper()
	return readLearningEventMigrationSection(
		t,
		"-- G7_COMPAT_BACKFILL_BEGIN",
		"-- G7_COMPAT_BACKFILL_END",
	)
}

func readLearningEventMigrationSection(
	t *testing.T,
	begin string,
	end string,
) string {
	t.Helper()

	migration, err := os.ReadFile(learningEventKnowledgePointMigrationPath)
	if err != nil {
		t.Fatalf("读取学习事件知识点迁移失败：%v", err)
	}
	source := string(migration)
	startIndex := strings.Index(source, begin)
	endIndex := strings.Index(source, end)
	if startIndex < 0 || endIndex <= startIndex {
		t.Fatalf("学习事件知识点迁移缺少 %s 或 %s 标记", begin, end)
	}
	section := strings.TrimSpace(source[startIndex+len(begin) : endIndex])
	if section == "" {
		t.Fatalf("学习事件知识点迁移的 %s 段落为空", begin)
	}

	return section
}

// requireLearningEventFoldMatchesGo 比较迁移 SQL 和 Go 在同一批输入上的结果。
//
// 输入统一构造成"前缀 + 待测字符 + 后缀"，因此结果里保存下来的字符既反映
// 保留集，也反映首尾处理。SQL 的保留集是 Go unicode.Han 的超集（汉字区间里
// 夹杂的未分配码位），因此只容忍"SQL 多保留一个未分配码位"这一个方向，
// 并在结尾报告出现次数：其余任何差异都说明两个实现真的分歧了。
func requireLearningEventFoldMatchesGo(
	t *testing.T,
	pool *pgxpool.Pool,
	fold string,
	symbols []string,
	prefix string,
	suffix string,
) {
	t.Helper()

	ctx := context.Background()
	inputs := make([]string, len(symbols))
	for index, symbol := range symbols {
		inputs[index] = prefix + symbol + suffix
	}

	rows, err := pool.Query(
		ctx,
		`SELECT source.ord,
		        source.knowledge_point_label,
		        `+fold+`
		 FROM unnest($1::text[]) WITH ORDINALITY
		      AS source (knowledge_point_label, ord)
		 ORDER BY source.ord`,
		inputs,
	)
	if err != nil {
		t.Fatalf("执行迁移里的归一化表达式失败：%v", err)
	}
	defer rows.Close()

	tolerated := 0
	compared := 0
	for rows.Next() {
		var ord int64
		var input, actual string
		if err := rows.Scan(&ord, &input, &actual); err != nil {
			t.Fatal(err)
		}
		compared++

		expected := NormalizeKnowledgePointAlias(input)
		if actual == expected {
			continue
		}

		symbolRunes := []rune(symbols[ord-1])
		if len(symbolRunes) == 1 &&
			!unicode.IsGraphic(symbolRunes[0]) &&
			strings.Replace(actual, symbols[ord-1], "", 1) == expected {
			// 未分配码位：SQL 保留了它、Go 丢弃了它。这类字符在真实标签
			// 里不存在，多保留只会让结果变长，不可能等于任何目录键。
			tolerated++
			continue
		}

		t.Fatalf(
			"输入 %q（插入字符 %U）的 SQL 归一化结果为 %q，Go 为 %q",
			input,
			symbolRunes,
			actual,
			expected,
		)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if compared != len(inputs) {
		t.Fatalf("归一化比对返回 %d 行，预期 %d 行", compared, len(inputs))
	}
	if tolerated > 0 {
		t.Logf("其中 %d 个未分配码位由 SQL 保留、Go 丢弃，方向安全", tolerated)
	}
}

// learningEventKnowledgePointCatalogID 按正式名称读出目录知识点编号。
//
// 用 SQL 直接查询而不是调用知识点仓储：仓储的解析路径正是 Create 内部复用
// 的那一条，拿它当预期值等于自己验证自己。
func learningEventKnowledgePointCatalogID(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
	displayName string,
) string {
	t.Helper()

	var pointID string
	err := pool.QueryRow(
		context.Background(),
		`SELECT id::text
		 FROM knowledge_points
		 WHERE subject = $1
		   AND education_stage = $2
		   AND display_name = $3`,
		subject,
		educationStage,
		displayName,
	).Scan(&pointID)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("目录里找不到 %s/%s 的知识点 %q", subject, educationStage, displayName)
	}
	if err != nil {
		t.Fatalf("查询目录知识点失败：%v", err)
	}

	return pointID
}

// learningEventKnowledgePointEvent 构造一条最简学习事件。
//
// 来源取练习记录，因此不需要会话、消息或 AgentRun 行，测试只关心知识点关联。
func learningEventKnowledgePointEvent(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	subject *string,
	educationStage *string,
	label string,
) model.LearningEvent {
	t.Helper()

	return model.LearningEvent{
		UserID:              userID,
		Subject:             subject,
		EducationStage:      educationStage,
		KnowledgePointKey:   label,
		KnowledgePointLabel: label,
		EventType:           "learning_signal",
		EvidenceDirection:   model.LearningEventEvidenceDirectionNeutral,
		EvidenceStrength:    model.LearningEventEvidenceStrengthLow,
		Confidence:          0.6,
		Summary:             "知识点关联测试摘要",
		SourceType:          model.LearningEventSourcePractice,
		SourceID:            createLearningEventUUID(t, pool),
		Status:              model.LearningEventStatusActive,
	}
}

// insertKnowledgePointRow 直接写入一个知识点并登记按编号清理。
//
// 兼容回填测试需要构造"稳定键就是中文名称"的临时知识点这类历史数据。
func insertKnowledgePointRow(
	t *testing.T,
	pool *pgxpool.Pool,
	subject string,
	educationStage string,
	canonicalKey string,
	displayName string,
) string {
	t.Helper()

	var pointID string
	if err := pool.QueryRow(
		context.Background(),
		`INSERT INTO knowledge_points (
			subject,
			education_stage,
			canonical_key,
			display_name
		 )
		 VALUES ($1, $2, $3, $4)
		 RETURNING id::text`,
		subject,
		educationStage,
		canonicalKey,
		displayName,
	).Scan(&pointID); err != nil {
		t.Fatalf("写入测试知识点失败：%v", err)
	}

	t.Cleanup(func() {
		cleanupKnowledgePointSchemaFixture(t, pool, pointID)
	})

	return pointID
}

// insertLegacyLearningEvent 直接写入一条"迁移前"的学习事件。
//
// 只带文本快照和来源引用，规范编号留空或按参数预置，用来验证兼容回填。
// knowledge_point_key 和 knowledge_point_label 写同一个值，对应当年只按
// 名称记录知识点的历史数据。
func insertLegacyLearningEvent(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	subject any,
	educationStage any,
	label string,
	presetPointID any,
) string {
	t.Helper()

	var eventID string
	err := pool.QueryRow(
		context.Background(),
		`INSERT INTO learning_events (
			user_id,
			subject,
			education_stage,
			knowledge_point_key,
			knowledge_point_label,
			knowledge_point_id,
			event_type,
			evidence_direction,
			evidence_strength,
			confidence,
			summary,
			source_type,
			source_id,
			status
		 )
		 VALUES (
			$1::uuid, $2, $3, $4, $4, $5::uuid, 'learning_signal',
			'neutral', 'low', 0.6, '兼容回填测试摘要',
			'practice', $6::uuid, 'active'
		 )
		 RETURNING id::text`,
		userID,
		subject,
		educationStage,
		label,
		presetPointID,
		createLearningEventUUID(t, pool),
	).Scan(&eventID)
	if err != nil {
		t.Fatalf("写入历史学习事件失败：%v", err)
	}

	return eventID
}

// readLearningEventKnowledgePointLink 读出一条事件的知识点编号和文本快照。
func readLearningEventKnowledgePointLink(
	t *testing.T,
	pool *pgxpool.Pool,
	eventID string,
) (*string, string, string) {
	t.Helper()

	var knowledgePointID *string
	var label, key string
	err := pool.QueryRow(
		context.Background(),
		`SELECT knowledge_point_id::text,
		        knowledge_point_label,
		        knowledge_point_key
		 FROM learning_events
		 WHERE id = $1::uuid`,
		eventID,
	).Scan(&knowledgePointID, &label, &key)
	if err != nil {
		t.Fatalf("读取学习事件的知识点关联失败：%v", err)
	}

	return knowledgePointID, label, key
}

// requireLearningEventKnowledgePointLink 断言事件的规范编号。
//
// expected 为空字符串表示断言保持空关联。
func requireLearningEventKnowledgePointLink(
	t *testing.T,
	pool *pgxpool.Pool,
	eventID string,
	expected string,
	description string,
) {
	t.Helper()

	actual, _, _ := readLearningEventKnowledgePointLink(t, pool, eventID)
	switch {
	case expected == "" && actual != nil:
		t.Fatalf("%s：预期保持空关联，实际关联到 %s", description, *actual)
	case expected != "" && actual == nil:
		t.Fatalf("%s：预期关联到 %s，实际为空", description, expected)
	case expected != "" && *actual != expected:
		t.Fatalf("%s：预期关联到 %s，实际关联到 %s", description, expected, *actual)
	}
}

// learningEventTextPointer 构造必填文本指针，供表驱动用例声明作用域。
func learningEventTextPointer(value string) *string {
	return &value
}

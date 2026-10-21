package repository

import (
	"context"       // 提供旁路仓储集成测试的数据库上下文。
	"encoding/json" // 序列化复习旁路上下文，断言隐藏字段没有进入。
	"errors"        // 判断权限、活跃运行和重试冲突。
	"fmt"           // 构造近期历史集成测试请求编号。
	"reflect"       // 比较幂等请求返回的完整记录。
	"strconv"       // 构造带序号的旁路快照请求编号与投影。
	"strings"       // 构造数据库拒绝的超长回答。
	"sync"          // 并发验证锚点线程和轮次分配。
	"testing"       // 提供 Go 测试能力。
	"time"          // 构造运行启动和结束时间。

	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 测试连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 断言旁路快照的视觉三态常量。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 检查旁路线程、轮次和运行状态。
)

func TestSideInteractionRepository_CreateOrGetThread_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_thread")
	repository := NewSideInteractionRepository(pool)

	const workerCount = 4
	results := make(chan *model.SideThread, workerCount)
	errs := make(chan error, workerCount)
	createdCount := make(chan bool, workerCount)
	start := make(chan struct{})
	var waitGroup sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			thread, created, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
			results <- thread
			createdCount <- created
			errs <- err
		}()
	}
	close(start)
	waitGroup.Wait()
	close(results)
	close(createdCount)
	close(errs)

	var threadID string
	created := 0
	for i := 0; i < workerCount; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		thread := <-results
		if thread == nil {
			t.Fatal("并发创建没有返回线程")
		}
		if threadID == "" {
			threadID = thread.ID
		} else if thread.ID != threadID {
			t.Fatal("同一锚点并发创建返回了不同线程")
		}
		if <-createdCount {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("同一锚点应只创建一条线程，实际创建 %d 条", created)
	}
}

func TestSideInteractionRepository_CreateListAndParallelMain(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_interaction")
	repository := NewSideInteractionRepository(pool)
	thread, created, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
	if err != nil || !created {
		t.Fatalf("创建旁路线程失败：%v", err)
	}

	first, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: "side_first_" + thread.ID, QuestionContent: "公式中的符号是什么意思？",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Interaction.TurnNumber != 1 || first.Run.Mode != model.AgentRunModeSide ||
		first.Run.MemorySearchMode != model.AgentRunMemorySearchModeAuto ||
		first.Run.Status != model.AgentRunStatusPending ||
		first.Run.SideInteractionID == nil || *first.Run.SideInteractionID != first.Interaction.ID || first.Run.UserMessageID != nil || first.Run.AssistantMessageID != nil {
		t.Fatalf("旁路首次创建结果不正确：%+v", first)
	}

	repeated, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: first.Run.RequestID, QuestionContent: "不同文本不应覆盖原请求",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
	})
	if err != nil || !reflect.DeepEqual(repeated, first) {
		t.Fatalf("相同 request_id 没有返回同一旁路运行：%v first=%+v repeated=%+v", err, first, repeated)
	}
	_, err = repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID:           userID,
		SideThreadID:     thread.ID,
		RequestID:        first.Run.RequestID,
		QuestionContent:  "相同请求号不能改变检索策略",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if !errors.Is(err, ErrAgentRunRequestConflict) {
		t.Fatalf("同一请求号更改记忆检索模式应发生幂等冲突，实际为 %v", err)
	}

	_, err = repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: "side_conflict_" + thread.ID, QuestionContent: "活跃冲突",
	})
	if !errors.Is(err, ErrAgentRunActiveConflict) {
		t.Fatalf("同线程活跃旁路应返回冲突，实际为 %v", err)
	}

	runRepository := NewAgentRunRepository(pool)
	started, err := runRepository.Start(context.Background(), first.Run.ID, first.Run.Version, first.Run.CreatedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	completed, err := repository.CompleteSideInteraction(context.Background(), CompleteSideInteractionInput{
		RunID: started.ID, ExpectedVersion: started.Version, AnswerContent: "这是一个局部概念解释。", FinishedAt: started.CreatedAt.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if completed.LatestRun == nil || completed.LatestRun.Status != model.AgentRunStatusCompleted || completed.Interaction.AnswerContent == "" {
		t.Fatalf("旁路完成结果不正确：%+v", completed)
	}

	second, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: "side_second_" + thread.ID, QuestionContent: "再补充一个例子。",
	})
	if err != nil || second.Interaction.TurnNumber != 2 {
		t.Fatalf("旁路第二轮序号不正确：%v %+v", err, second)
	}

	page, err := repository.ListInteractions(context.Background(), userID, thread.ID, 20, 0)
	if err != nil || page.Total != 2 || len(page.Items) != 2 || page.Items[0].Interaction.TurnNumber != 1 || page.Items[1].Interaction.TurnNumber != 2 {
		t.Fatalf("旁路历史分页或顺序不正确：%v %+v", err, page)
	}

	// 旁路运行活跃时仍允许同一会话创建 main 运行。
	mainRepository := NewAgentRunRepository(pool)
	main, err := mainRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: conversationID, UserID: userID, RequestID: "side_parallel_main_" + conversationID, UserContent: "主线问题",
	})
	if err != nil {
		t.Fatal(err)
	}
	if main.Run.Mode != model.AgentRunModeMain || main.Run.Status != model.AgentRunStatusPending {
		t.Fatal("旁路活跃时主线运行没有成功创建")
	}
}

func TestSideInteractionRepository_CreateInteraction_DoesNotWaitOnLockedActiveRun(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_locked_active")
	repository := NewSideInteractionRepository(pool)
	thread, _, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID,
		RequestID:       "side_locked_active_" + thread.ID,
		QuestionContent: "先创建一个运行中的旁路问题。",
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := NewAgentRunRepository(pool).Start(
		context.Background(), created.Run.ID, created.Run.Version, created.Run.CreatedAt.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}

	// 模拟旁路完成事务已经锁住 active run、即将更新线程版本的窗口。
	lockTx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback(context.Background()) }()
	var lockedRunID string
	if err := lockTx.QueryRow(context.Background(), `
		SELECT id::text
		FROM agent_runs
		WHERE id = $1::uuid AND status = 'running'
		FOR UPDATE
	`, started.ID).Scan(&lockedRunID); err != nil {
		t.Fatal(err)
	}

	type createResult struct {
		created *CreatedSideInteraction
		err     error
	}
	create := func(input CreateSideInteractionInput) <-chan createResult {
		result := make(chan createResult, 1)
		go func() {
			value, createErr := repository.CreateInteraction(context.Background(), input)
			result <- createResult{created: value, err: createErr}
		}()
		return result
	}
	await := func(result <-chan createResult) createResult {
		t.Helper()
		select {
		case value := <-result:
			return value
		case <-time.After(3 * time.Second):
			_ = lockTx.Rollback(context.Background())
			<-result // 释放数据库锁后等待后台 goroutine 退出。
			t.Fatal("创建旁路轮次等待活跃运行锁，疑似发生锁顺序冲突")
			return createResult{}
		}
	}

	duplicate := await(create(CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID,
		RequestID:       created.Run.RequestID,
		QuestionContent: "幂等请求不得等待完成事务持有的运行锁。",
	}))
	if duplicate.err != nil || duplicate.created == nil || duplicate.created.Interaction.ID != created.Interaction.ID {
		t.Fatalf("同一请求号应无锁等待并返回原轮次：%v %+v", duplicate.err, duplicate.created)
	}

	activeConflict := await(create(CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID,
		RequestID:       "side_locked_active_conflict_" + thread.ID,
		QuestionContent: "活跃运行期间的新问题应快速返回冲突。",
	}))
	if !errors.Is(activeConflict.err, ErrAgentRunActiveConflict) {
		t.Fatalf("活跃旁路应快速返回冲突，实际为 %v", activeConflict.err)
	}
	var nextTurnNumber int64
	var interactionCount int
	if err := pool.QueryRow(context.Background(), `
		SELECT next_turn_number
		FROM side_threads
		WHERE id = $1::uuid
	`, thread.ID).Scan(&nextTurnNumber); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM side_interactions
		WHERE side_thread_id = $1::uuid
	`, thread.ID).Scan(&interactionCount); err != nil {
		t.Fatal(err)
	}
	if nextTurnNumber != 2 || interactionCount != 1 {
		t.Fatalf("活跃冲突不应消耗旁路轮次：next_turn_number=%d interactions=%d", nextTurnNumber, interactionCount)
	}
}

func TestSideInteractionRepository_RuntimeContextAndStart(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_runtime_context")
	repository := NewSideInteractionRepository(pool)
	thread, _, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID,
		RequestID:       "side_runtime_context_" + thread.ID,
		QuestionContent: "请解释锚点中的公式。",
	})
	if err != nil {
		t.Fatal(err)
	}

	runtimeContext, err := repository.GetRuntimeContext(context.Background(), userID, created.Run.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if runtimeContext.Run.Mode != model.AgentRunModeSide ||
		runtimeContext.Run.Status != model.AgentRunStatusPending ||
		runtimeContext.AnchorMessage.ID != anchorID ||
		runtimeContext.ConversationSubject == nil ||
		runtimeContext.ConversationEducationStage == nil {
		t.Fatalf("side Runtime 上下文不完整：%+v", runtimeContext)
	}

	started, err := repository.StartSideInteraction(
		context.Background(), created.Run.ID, created.Run.Version,
		created.Run.CreatedAt.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != model.AgentRunStatusRunning || started.Mode != model.AgentRunModeSide {
		t.Fatalf("side 运行没有正确启动：%+v", started)
	}
}

func TestSideInteractionRepository_DeleteAndRetry(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_delete_retry")
	repository := NewSideInteractionRepository(pool)
	thread, _, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: "side_delete_" + thread.ID, QuestionContent: "需要重试的问题",
		MemorySearchMode: model.AgentRunMemorySearchModeForce,
	})
	if err != nil {
		t.Fatal(err)
	}

	currentThread, err := repository.GetThread(context.Background(), userID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	versionBeforeRetry := currentThread.Version
	_, err = repository.SoftDeleteThread(context.Background(), userID, thread.ID, currentThread.Version)
	if !errors.Is(err, ErrSideThreadActiveRunConflict) {
		t.Fatalf("活跃旁路线程删除应返回冲突，实际为 %v", err)
	}

	failed, err := repository.FailSideInteraction(context.Background(), FinishSideInteractionInput{
		RunID: created.Run.ID, ExpectedVersion: created.Run.Version, FinishedAt: created.Run.CreatedAt.Add(time.Second), ErrorCode: "runtime_error", ErrorMessage: "模型失败",
	})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != model.AgentRunStatusFailed {
		t.Fatal("旁路运行没有进入 failed")
	}

	retried, err := repository.RetrySideInteraction(context.Background(), RetrySideInteractionInput{
		UserID: userID, ParentRequestID: created.Run.RequestID, RequestID: "side_retry_" + thread.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if retried.Interaction.ID != created.Interaction.ID || retried.Interaction.TurnNumber != 1 || retried.LatestRun == nil ||
		retried.LatestRun.RetryOfRunID == nil || *retried.LatestRun.RetryOfRunID != created.Run.ID ||
		retried.LatestRun.MemorySearchMode != model.AgentRunMemorySearchModeForce ||
		retried.LatestRun.Status != model.AgentRunStatusPending {
		t.Fatalf("旁路重试没有复用原轮次：%+v", retried)
	}

	repeated, err := repository.RetrySideInteraction(context.Background(), RetrySideInteractionInput{
		UserID: userID, ParentRequestID: created.Run.RequestID, RequestID: "side_retry_" + thread.ID,
	})
	if err != nil || !reflect.DeepEqual(repeated, retried) {
		t.Fatalf("旁路重试幂等失败：%v", err)
	}
	_, err = repository.RetrySideInteraction(context.Background(), RetrySideInteractionInput{
		UserID: userID, ParentRequestID: created.Run.RequestID, RequestID: "side_retry_other_" + thread.ID,
	})
	if !errors.Is(err, ErrSideRetryConflict) {
		t.Fatalf("旁路重试链分叉应被拒绝，实际为 %v", err)
	}

	currentThread, err = repository.GetThread(context.Background(), userID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if currentThread.Version != versionBeforeRetry {
		t.Fatalf("失败与待重试状态不应改变历史内容版本：want=%d got=%d", versionBeforeRetry, currentThread.Version)
	}
	if _, err := repository.SoftDeleteThread(context.Background(), userID, thread.ID, currentThread.Version); !errors.Is(err, ErrSideThreadActiveRunConflict) {
		t.Fatal("重试运行活跃时线程不应删除")
	}
	startedRetry, err := NewAgentRunRepository(pool).Start(
		context.Background(),
		retried.LatestRun.ID,
		retried.LatestRun.Version,
		retried.LatestRun.CreatedAt.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CompleteSideInteraction(context.Background(), CompleteSideInteractionInput{
		RunID: startedRetry.ID, ExpectedVersion: startedRetry.Version,
		AnswerContent: "重试成功后补全历史内容。", FinishedAt: startedRetry.CreatedAt.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	currentThread, err = repository.GetThread(context.Background(), userID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if currentThread.Version != versionBeforeRetry+1 {
		t.Fatalf("失败轮次重试成功后线程历史版本应恰好增加一次：want=%d got=%d", versionBeforeRetry+1, currentThread.Version)
	}
	recentSnapshot, err := repository.GetNextSideRecentContextSnapshot(
		context.Background(), userID, thread.ID, 5,
	)
	if err != nil {
		t.Fatal(err)
	}
	if recentSnapshot.HasActiveRun || recentSnapshot.DataVersion != int64(currentThread.Version+1) ||
		recentSnapshot.Boundary != currentThread.NextTurnNumber ||
		len(recentSnapshot.Value.History) != 1 ||
		recentSnapshot.Value.History[0].AnswerContent != "重试成功后补全历史内容。" {
		t.Fatalf("重试成功后必须以新线程版本缓存改变后的历史：thread=%+v snapshot=%+v", currentThread, recentSnapshot)
	}
	deleted, err := repository.SoftDeleteThread(context.Background(), userID, thread.ID, currentThread.Version)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.DeletedAt == nil {
		t.Fatal("旁路线程没有软删除时间")
	}
	if _, err := repository.GetThread(context.Background(), userID, thread.ID); !errors.Is(err, ErrSideThreadNotFound) {
		t.Fatal("软删除旁路线程不应继续可见")
	}
}

func TestSideInteractionRepository_CompleteRollbackAndAuthorization(t *testing.T) {
	pool := setupTestDB(t)
	userID, conversationID, anchorID := createSideRepositoryFixture(t, pool, "side_rollback")
	otherUserID := createConversationRepositoryUser(t, pool, "side_rollback_other")
	repository := NewSideInteractionRepository(pool)
	thread, _, err := repository.CreateOrGetThread(context.Background(), userID, conversationID, anchorID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := repository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: userID, SideThreadID: thread.ID, RequestID: "side_rollback_" + thread.ID, QuestionContent: "回答事务回滚",
	})
	if err != nil {
		t.Fatal(err)
	}
	runRepository := NewAgentRunRepository(pool)
	started, err := runRepository.Start(context.Background(), created.Run.ID, created.Run.Version, created.Run.CreatedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.CompleteSideInteraction(context.Background(), CompleteSideInteractionInput{
		RunID: started.ID, ExpectedVersion: started.Version, AnswerContent: strings.Repeat("超", 20001), FinishedAt: started.CreatedAt.Add(2 * time.Second),
	})
	if err == nil {
		t.Fatal("超长旁路回答应被数据库拒绝")
	}
	stored, err := repository.GetInteraction(context.Background(), userID, created.Interaction.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Interaction.AnswerContent != "" || stored.LatestRun == nil || stored.LatestRun.Status != model.AgentRunStatusRunning {
		t.Fatal("回答失败后事务没有完整回滚")
	}

	if _, err := repository.GetThread(context.Background(), otherUserID, thread.ID); !errors.Is(err, ErrSideThreadNotFound) {
		t.Fatal("其他用户不应读取旁路线程")
	}
	if _, err := repository.GetInteraction(context.Background(), otherUserID, created.Interaction.ID); !errors.Is(err, ErrSideInteractionNotFound) {
		t.Fatal("其他用户不应读取旁路轮次")
	}
}

func TestSideInteractionRepository_GetNextRecentContextSnapshot(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	runRepository := NewAgentRunRepository(pool)
	baseTime := time.Now().UTC().Add(time.Minute)
	var anchorMessageID string
	for index := 1; index <= 2; index++ {
		turn, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
			ConversationID: fixture.conversationID,
			UserID:         fixture.userID,
			RequestID:      fmt.Sprintf("side-snapshot-main-%s-%d", fixture.conversationID, index),
			UserContent:    fmt.Sprintf("主线问题 %d", index),
		})
		if err != nil {
			t.Fatal(err)
		}
		startedAt := baseTime.Add(time.Duration(index) * time.Second)
		started, err := runRepository.Start(
			context.Background(), turn.Run.ID, turn.Run.Version, startedAt,
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runRepository.Complete(context.Background(), CompleteAgentRunInput{
			RunID: started.ID, ExpectedVersion: started.Version,
			Content: fmt.Sprintf("主线回答 %d", index), FinishedAt: startedAt.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		anchorMessageID = turn.AssistantMessage.ID
	}

	sideRepository := NewSideInteractionRepository(pool)
	thread, _, err := sideRepository.CreateOrGetThread(
		context.Background(), fixture.userID, fixture.conversationID, anchorMessageID,
	)
	if err != nil {
		t.Fatal(err)
	}
	created, err := sideRepository.CreateInteraction(context.Background(), CreateSideInteractionInput{
		UserID: fixture.userID, SideThreadID: thread.ID,
		RequestID: "side-snapshot-turn-" + thread.ID, QuestionContent: "旁路问题",
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := runRepository.Start(
		context.Background(), created.Run.ID, created.Run.Version, baseTime.Add(10*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sideRepository.CompleteSideInteraction(context.Background(), CompleteSideInteractionInput{
		RunID: started.ID, ExpectedVersion: started.Version,
		AnswerContent: "旁路回答", FinishedAt: baseTime.Add(11 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	snapshot, err := sideRepository.GetNextSideRecentContextSnapshot(
		context.Background(), fixture.userID, thread.ID, 5,
	)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.HasActiveRun || len(snapshot.Value.History) != 1 ||
		snapshot.Value.History[0].QuestionContent != "旁路问题" ||
		snapshot.Value.History[0].AnswerContent != "旁路回答" {
		t.Fatalf("旁路缓存快照应包含最新成功回答：%+v", snapshot)
	}
	if snapshot.ConversationID != fixture.conversationID || len(snapshot.MainValue.History) != 2 ||
		snapshot.MainValue.History[0].UserMessage.Content != "主线问题 1" ||
		snapshot.MainValue.History[1].AssistantMessage.Content != "主线回答 2" ||
		snapshot.MainBoundary != 5 || snapshot.MainDataVersion < 1 {
		t.Fatalf("旁路快照应同时缓存锚点之前的主线历史：%+v", snapshot)
	}
}

// TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContext
// 验证旁路快照的主线历史携带精简视觉投影，且只携带本轮运行与本轮用户消息的投影。
//
// 四轮依次为 sufficient、needs_reupload、纯文字、needs_clarification，投影各不
// 相同：任何串轮都会让逐轮比对失败。每轮完整分析里埋入对象键、签名 URL、摘要等
// 标记，一旦实现误读 analysis_json，渲染断言就会命中。旁路快照的主线历史窗口是
// 最近 sideAnchorMainHistoryLimit（3）轮，因此第一轮有意落在窗口外，进入快照的
// 恰好是后三轮：三种合法状态各一轮，加一轮纯文字。
func TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContext(
	t *testing.T,
) {
	fixture := newRunImageFixture(t)

	turns := []struct {
		status     string // 空字符串表示纯文字轮次，不保存任何视觉分析。
		projection string
	}{
		{
			status:     cache.RuntimeVisionStatusSufficient,
			projection: "视觉状态：sufficient\n题目：第一轮的图",
		},
		{
			status:     cache.RuntimeVisionStatusNeedsReupload,
			projection: "视觉状态：needs_reupload\n重拍要求：右下角被裁掉",
		},
		{},
		{
			status:     cache.RuntimeVisionStatusNeedsClarification,
			projection: "视觉状态：needs_clarification\n待确认：求的是角 A 还是角 B",
		},
	}

	userMessageIDs := make([]string, 0, len(turns))
	assistantMessageIDs := make([]string, 0, len(turns))

	for index, turn := range turns {
		pending, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"side_snapshot_vision_"+strconv.Itoa(index),
			"第 "+strconv.Itoa(index+1)+" 轮问题",
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "创建旁路快照运行")

		started, err := fixture.runs.Start(
			context.Background(),
			pending.Run.ID,
			pending.Run.Version,
			pending.Run.CreatedAt.Add(time.Second),
		)
		requireAIImageRepoNoError(t, err, "启动旁路快照运行")

		completed, err := fixture.runs.Complete(
			context.Background(),
			CompleteAgentRunInput{
				RunID:           started.ID,
				ExpectedVersion: started.Version,
				Content:         "第 " + strconv.Itoa(index+1) + " 轮回答",
				FinishedAt:      started.StartedAt.Add(time.Second),
			},
		)
		requireAIImageRepoNoError(t, err, "完成旁路快照运行")

		if completed.AssistantMessageID == nil {
			t.Fatal("完成运行缺少助手消息")
		}

		if turn.status != "" {
			fingerprint, err := ComputeVisionSourceFingerprint(
				VisionSourceFingerprintInput{
					MessageContent: pending.UserMessage.Content,
					Images:         aiImageRepoVisionImages(byte(0x40 + index)),
					ModelName:      aiImageRepoVisionModelName,
					PromptVersion:  aiImageRepoVisionPromptVersion,
					SchemaVersion:  aiImageRepoVisionSchemaVersion,
				},
			)
			requireAIImageRepoNoError(t, err, "构造旁路快照指纹")

			_, err = fixture.images.repo.SaveMessageVisionAnalysis(
				context.Background(),
				SaveMessageVisionAnalysisInput{
					MessageID:         pending.UserMessage.ID,
					AgentRunID:        completed.ID,
					SourceFingerprint: fingerprint,
					Status:            turn.status,
					ModelName:         aiImageRepoVisionModelName,
					PromptVersion:     aiImageRepoVisionPromptVersion,
					SchemaVersion:     aiImageRepoVisionSchemaVersion,
					AnalysisJSON: json.RawMessage(
						`{"schema_version":"vision-analysis-v1","problem":"` +
							strconv.Itoa(index+1) +
							`","object_key":"uploads/leak-marker.png",` +
							`"read_url":"https://example.invalid/leak-marker.png",` +
							`"sha256":"leak-marker-sha256"}`,
					),
					CompactProjection: turn.projection,
				},
			)
			requireAIImageRepoNoError(t, err, "保存旁路快照视觉分析")
		}

		userMessageIDs = append(userMessageIDs, pending.UserMessage.ID)
		assistantMessageIDs = append(assistantMessageIDs, *completed.AssistantMessageID)
	}

	// 窗口是最近 3 轮：第 1 轮在窗口外，后三轮按序进入快照。
	expected := turns[1:]

	if len(expected) != sideAnchorMainHistoryLimit {
		t.Fatalf(
			"测试期望覆盖完整窗口，期望轮数 = %d，窗口 = %d",
			len(expected),
			sideAnchorMainHistoryLimit,
		)
	}

	sideRepository := NewSideInteractionRepository(fixture.pool)

	thread, _, err := sideRepository.CreateOrGetThread(
		context.Background(),
		fixture.images.userID,
		fixture.images.conversationID,
		assistantMessageIDs[len(turns)-1],
	)
	requireAIImageRepoNoError(t, err, "创建旁路快照线程")

	snapshot, err := sideRepository.GetNextSideRecentContextSnapshot(
		context.Background(),
		fixture.images.userID,
		thread.ID,
		10,
	)
	requireAIImageRepoNoError(t, err, "读取旁路快照")

	if snapshot.HasActiveRun || len(snapshot.MainValue.History) != len(expected) {
		t.Fatalf(
			"旁路快照主线历史 = %d 轮（活跃运行 = %t），期望 %d 轮",
			len(snapshot.MainValue.History),
			snapshot.HasActiveRun,
			len(expected),
		)
	}

	for index, turn := range expected {
		// 窗口外的第 1 轮因此对应 expected 的 index+1。
		turnNumber := index + 2
		stored := snapshot.MainValue.History[index]

		if stored.UserMessage.ID != userMessageIDs[index+1] ||
			stored.AssistantMessage.ID != assistantMessageIDs[index+1] {
			t.Fatalf(
				"第 %d 轮消息顺序不正确：%s / %s",
				turnNumber,
				stored.UserMessage.ID,
				stored.AssistantMessage.ID,
			)
		}

		if turn.status == "" {
			// 纯文字轮次必须保持 VisionContext == nil。
			if stored.VisionContext != nil {
				t.Fatalf(
					"第 %d 轮是纯文字轮次，不得携带视觉上下文：%+v",
					turnNumber,
					stored.VisionContext,
				)
			}

			continue
		}

		if stored.VisionContext == nil {
			t.Fatalf("第 %d 轮缺少视觉投影", turnNumber)
		}

		// 投影必须来自本轮运行绑定在本轮用户消息上的那条分析。
		if stored.VisionContext.Status != turn.status ||
			stored.VisionContext.CompactProjection != turn.projection {
			t.Fatalf(
				"第 %d 轮视觉上下文不正确：%+v",
				turnNumber,
				stored.VisionContext,
			)
		}
	}

	// 快照是即将写入 main:recent 的原值：只允许出现精简投影，绝不允许出现
	// 完整分析或任何图片访问字段。
	rendered := fmt.Sprintf("%+v", snapshot.MainValue)

	for _, marker := range []string{
		"analysis_json",
		"object_key",
		"read_url",
		"sha256",
		"leak-marker",
		"uploads/",
		"https://",
	} {
		if strings.Contains(rendered, marker) {
			t.Fatalf(
				"旁路快照不得携带完整分析或图片访问字段，命中 %q：%s",
				marker,
				rendered,
			)
		}
	}
}

// TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContextRunMismatch
// 验证旁路快照同样执行冻结关系：分析必须同时绑定产生它的运行与本轮用户消息。
//
// 两条错配行互为反向：一条挂在第二轮消息上但生产者是第一轮运行，另一条挂在
// 第一轮运行上但消息是第二轮。任何只按消息或只按运行匹配的退化连接都会被其中
// 一条命中，因此两轮都必须保持 VisionContext == nil。
func TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContextRunMismatch(
	t *testing.T,
) {
	fixture := newRunImageFixture(t)

	turns := make([]*AgentRunTurn, 0, 2)
	runIDs := make([]string, 0, 2)

	for index := 1; index <= 2; index++ {
		pending, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"side_snapshot_mismatch_"+strconv.Itoa(index),
			"错配轮问题 "+strconv.Itoa(index),
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "创建错配轮运行")

		started, err := fixture.runs.Start(
			context.Background(),
			pending.Run.ID,
			pending.Run.Version,
			pending.Run.CreatedAt.Add(time.Second),
		)
		requireAIImageRepoNoError(t, err, "启动错配轮运行")

		completed, err := fixture.runs.Complete(
			context.Background(),
			CompleteAgentRunInput{
				RunID:           started.ID,
				ExpectedVersion: started.Version,
				Content:         "错配轮回答 " + strconv.Itoa(index),
				FinishedAt:      started.StartedAt.Add(time.Second),
			},
		)
		requireAIImageRepoNoError(t, err, "完成错配轮运行")

		turns = append(turns, pending)
		runIDs = append(runIDs, completed.ID)
	}

	// 生产写入路径用 candidate CTE 断言"分析绑定的是本运行的用户消息"，拒绝
	// 这种错配；这里直接落表，复现运行被删除后 agent_run_id 置空再被改写、
	// 分析仍留在旧消息上这类历史数据错配。
	for index, wrong := range []struct {
		messageID string
		runID     string
	}{
		// 第二轮消息 + 第一轮运行：只按消息匹配会把投影错误地串给第二轮。
		{messageID: turns[1].UserMessage.ID, runID: runIDs[0]},
		// 第一轮消息 + 第二轮运行：只按运行匹配会把投影错误地串给第一轮。
		{messageID: turns[0].UserMessage.ID, runID: runIDs[1]},
	} {
		if _, err := fixture.pool.Exec(
			context.Background(),
			`
			INSERT INTO message_vision_analyses (
				message_id,
				agent_run_id,
				source_fingerprint,
				status,
				model_name,
				prompt_version,
				schema_version,
				analysis_json,
				compact_projection
			)
			VALUES ($1::uuid, $2::uuid, $3::bytea, $4, $5, $6, $7, $8::jsonb, $9)
			`,
			wrong.messageID,
			wrong.runID,
			[]byte("0123456789abcdef0123456789abcdef"),
			cache.RuntimeVisionStatusSufficient,
			aiImageRepoVisionModelName,
			aiImageRepoVisionPromptVersion,
			aiImageRepoVisionSchemaVersion,
			`{"schema_version":"vision-analysis-v1","problem":"mismatch"}`,
			fmt.Sprintf("视觉状态：sufficient\n题目：第 %d 条错配投影", index+1),
		); err != nil {
			t.Fatalf("落错配视觉分析 %d：%v", index+1, err)
		}
	}

	sideRepository := NewSideInteractionRepository(fixture.pool)

	thread, _, err := sideRepository.CreateOrGetThread(
		context.Background(),
		fixture.images.userID,
		fixture.images.conversationID,
		turns[1].AssistantMessage.ID,
	)
	requireAIImageRepoNoError(t, err, "创建错配用例旁路线程")

	snapshot, err := sideRepository.GetNextSideRecentContextSnapshot(
		context.Background(),
		fixture.images.userID,
		thread.ID,
		10,
	)
	requireAIImageRepoNoError(t, err, "读取错配用例旁路快照")

	if len(snapshot.MainValue.History) != 2 {
		t.Fatalf(
			"错配用例旁路快照轮次 = %d，期望 2",
			len(snapshot.MainValue.History),
		)
	}

	for index, turn := range snapshot.MainValue.History {
		if turn.VisionContext != nil {
			t.Fatalf(
				"第 %d 轮在运行与消息不匹配时仍带出投影：%+v",
				index+1,
				turn.VisionContext,
			)
		}
	}
}

// TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContextInvalidProjection
// 验证非法数据库投影按"没有视觉上下文"处理，绝不写进旁路快照缓存值。
//
// 状态列有 CHECK 约束，非法状态无法入库，因此可构造的非法投影只有两种，都是
// 数据库允许、缓存规则禁止的形态：一条投影含回车，一条投影只有制表符与空格。
// 两者都必须经统一构建函数判为 nil，与 Python 侧"非法投影不进入 main:recent"
// 的语义一致。
func TestSideInteractionRepository_GetNextRecentContextSnapshotVisionContextInvalidProjection(
	t *testing.T,
) {
	fixture := newRunImageFixture(t)

	turns := make([]*AgentRunTurn, 0, 2)

	for index := 1; index <= 2; index++ {
		pending, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"side_snapshot_invalid_"+strconv.Itoa(index),
			"非法投影轮问题 "+strconv.Itoa(index),
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "创建非法投影轮运行")

		started, err := fixture.runs.Start(
			context.Background(),
			pending.Run.ID,
			pending.Run.Version,
			pending.Run.CreatedAt.Add(time.Second),
		)
		requireAIImageRepoNoError(t, err, "启动非法投影轮运行")

		completed, err := fixture.runs.Complete(
			context.Background(),
			CompleteAgentRunInput{
				RunID:           started.ID,
				ExpectedVersion: started.Version,
				Content:         "非法投影轮回答 " + strconv.Itoa(index),
				FinishedAt:      started.StartedAt.Add(time.Second),
			},
		)
		requireAIImageRepoNoError(t, err, "完成非法投影轮运行")

		turns = append(turns, pending)

		status := cache.RuntimeVisionStatusSufficient
		projection := "视觉状态：sufficient\r题目：含回车的非法投影"

		if index == 2 {
			// 数据库的 btrim 只去空格，纯制表符投影能入库；缓存校验用
			// TrimSpace 判空，会把这条判成"没有视觉上下文"。
			status = cache.RuntimeVisionStatusNeedsClarification
			projection = "\t\t"
		}

		if _, err := fixture.pool.Exec(
			context.Background(),
			`
			INSERT INTO message_vision_analyses (
				message_id,
				agent_run_id,
				source_fingerprint,
				status,
				model_name,
				prompt_version,
				schema_version,
				analysis_json,
				compact_projection
			)
			VALUES ($1::uuid, $2::uuid, $3::bytea, $4, $5, $6, $7, $8::jsonb, $9)
			`,
			pending.UserMessage.ID,
			completed.ID,
			[]byte("fedcba9876543210fedcba9876543210"),
			status,
			aiImageRepoVisionModelName,
			aiImageRepoVisionPromptVersion,
			aiImageRepoVisionSchemaVersion,
			`{"schema_version":"vision-analysis-v1","problem":"invalid"}`,
			projection,
		); err != nil {
			t.Fatalf("落非法投影视觉分析 %d：%v", index, err)
		}
	}

	sideRepository := NewSideInteractionRepository(fixture.pool)

	thread, _, err := sideRepository.CreateOrGetThread(
		context.Background(),
		fixture.images.userID,
		fixture.images.conversationID,
		turns[1].AssistantMessage.ID,
	)
	requireAIImageRepoNoError(t, err, "创建非法投影用例旁路线程")

	snapshot, err := sideRepository.GetNextSideRecentContextSnapshot(
		context.Background(),
		fixture.images.userID,
		thread.ID,
		10,
	)
	requireAIImageRepoNoError(t, err, "读取非法投影用例旁路快照")

	if len(snapshot.MainValue.History) != 2 {
		t.Fatalf(
			"非法投影用例旁路快照轮次 = %d，期望 2",
			len(snapshot.MainValue.History),
		)
	}

	for index, turn := range snapshot.MainValue.History {
		if turn.VisionContext != nil {
			t.Fatalf(
				"第 %d 轮的非法投影仍进入缓存值：%+v",
				index+1,
				turn.VisionContext,
			)
		}
	}

	rendered := fmt.Sprintf("%+v", snapshot.MainValue)

	for _, marker := range []string{"含回车", "视觉状态："} {
		if strings.Contains(rendered, marker) {
			t.Fatalf(
				"非法投影不得出现在旁路快照任何字段，命中 %q：%s",
				marker,
				rendered,
			)
		}
	}
}

func createSideRepositoryFixture(t *testing.T, pool *pgxpool.Pool, name string) (string, string, string) {
	t.Helper()
	userID := createConversationRepositoryUser(t, pool, name)
	conversationRepository := NewConversationRepository(pool)
	title := "旁路集成测试"
	subject := "physics"
	stage := "high"
	conversation, err := conversationRepository.Create(context.Background(), userID, &title, &subject, &stage)
	if err != nil {
		t.Fatal(err)
	}

	var anchorID string
	err = pool.QueryRow(context.Background(), `
		INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		VALUES ($1, 1, 'assistant', '主回答锚点', 'completed')
		RETURNING id::text
	`, conversation.ID).Scan(&anchorID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE conversations SET next_message_sequence = 2 WHERE id = $1`, conversation.ID); err != nil {
		t.Fatal(err)
	}
	return userID, conversation.ID, anchorID
}

// TestSideInteractionRepository_RejectsReviewConversation 验证普通旁路创建
// 入口不服务复习会话。
//
// 复习会话的旁路追问要等复习结束并完成评价后走任务 22 的受控入口，普通
// 创建接口不能绕开这道门禁。
func TestSideInteractionRepository_RejectsReviewConversation(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "side_review")
	reviewConversationID := createReviewConversationRecord(t, pool, userID)
	repository := NewSideInteractionRepository(pool)

	anchorMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		reviewConversationID,
		1,
		model.MessageRoleAssistant,
		"复习题目回答",
		model.MessageStatusCompleted,
	)

	thread, created, err := repository.CreateOrGetThread(
		context.Background(),
		userID,
		reviewConversationID,
		anchorMessageID,
	)
	if !errors.Is(err, ErrConversationNotFound) ||
		thread != nil ||
		created {
		t.Fatalf(
			"普通旁路创建不应服务复习会话：%v %+v %v",
			err,
			thread,
			created,
		)
	}

	var threadCount int

	if err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM side_threads
		WHERE conversation_id = $1
		`,
		reviewConversationID,
	).Scan(&threadCount); err != nil {
		t.Fatal(err)
	}

	if threadCount != 0 {
		t.Fatal("被拒绝的旁路创建不应写入线程")
	}
}

// reviewSideFixture 是一场已经结算、反馈已经公开的复习。
type reviewSideFixture struct {
	userID string

	sessionID string

	itemID string

	conversationID string

	questionMessageID string

	answerMessageID string

	feedbackMessageID string
}

// 隐藏内容标记写进复习题目的隐藏列，用来断言它们不会出现在旁路上下文里。
const (
	reviewSideHiddenAnswerMarker = "隐藏答案标记 x = 5"

	reviewSideHiddenReasonMarker = "隐藏理由标记 判别式写反了"

	reviewSideHiddenRulesMarker = `{"隐藏规则标记":"必须写出判别式"}`
)

// settleReviewSideFixture 走完整流程把一场复习结算掉。
//
// 逐题按真实顺序领取出题运行、落库题目、提交答案、写评价，最后带结论结算：
// 反馈消息由仓储自己写成已完成的主回答，正是学生可以追问的那条公开内容。
func settleReviewSideFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture reviewRepoFixture,
	requestPrefix string,
	now time.Time,
) reviewSideFixture {
	t.Helper()

	state := startReviewRepoSession(t, fixture, requestPrefix+"-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		"解一元二次方程 x²-5x+6=0。",
		reviewSideHiddenAnswerMarker,
		reviewSideHiddenRulesMarker,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"因式分解得到 (x-2)(x-3)=0，所以 x=2 或 x=3。",
		requestPrefix+"-answer",
		now,
	)

	item := state.Items[0]

	if item.FeedbackMessageID == nil ||
		item.QuestionMessageID == nil ||
		item.AnswerMessageID == nil {
		t.Fatalf("结算前题目缺少消息指针：%+v", item)
	}

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     state.ActiveRun.ID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	settled, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID: fixture.userID,
			RunID:  state.ActiveRun.ID,
			Evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Reason:     reviewSideHiddenReasonMarker,
				Feedback:   "解法正确，因式分解用得很稳。",
				Completion: &ReviewSessionCompletion{
					Result:       model.ReviewSessionResultPassed,
					ResultSource: model.ReviewSessionResultSourceModel,
					FinishedAt:   now,
				},
				CompletedAt: now,
			},
		},
	)
	if err != nil {
		t.Fatalf("结算复习失败：%v", err)
	}
	if settled.Session.Status != model.ReviewSessionStatusCompleted {
		t.Fatalf("复习没有结算完成：%q", settled.Session.Status)
	}

	settledItem := settled.Items[0]

	return reviewSideFixture{
		userID:            fixture.userID,
		sessionID:         settled.Session.ID,
		itemID:            settledItem.ID,
		conversationID:    settled.Session.ConversationID,
		questionMessageID: *settledItem.QuestionMessageID,
		answerMessageID:   *settledItem.AnswerMessageID,
		feedbackMessageID: *settledItem.FeedbackMessageID,
	}
}

// TestSideInteractionRepository_CreateReviewThread 验证复习结束后的受控锚定。
//
// 锚点必须是服务端按题目解析出的公开反馈，不能是客户端指定的任意消息；线程
// 可多轮追问，但一轮都不许改动复习会话、题目结果或计划周期。
func TestSideInteractionRepository_CreateReviewThread(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	review := settleReviewSideFixture(t, pool, fixture, "side-review-anchor", now)
	repository := NewSideInteractionRepository(pool)

	// 追问全程结束后要比对的计划快照：旁路既不推进周期也不推进阶段。
	var planNextReviewBefore time.Time

	var planStageBefore, planVersionBefore int

	if err := pool.QueryRow(ctx, `
		SELECT plan.next_review_at, plan.stage, plan.version
		FROM review_plans AS plan
		WHERE plan.id = $1::uuid
	`, fixture.planID).Scan(
		&planNextReviewBefore,
		&planStageBefore,
		&planVersionBefore,
	); err != nil {
		t.Fatalf("读取计划周期失败：%v", err)
	}

	thread, created, err := repository.CreateOrGetReviewThread(
		ctx,
		review.userID,
		review.sessionID,
		review.itemID,
	)
	if err != nil {
		t.Fatalf("锚定复习反馈失败：%v", err)
	}
	if !created {
		t.Fatal("首次锚定应创建线程")
	}
	if thread.ConversationID != review.conversationID ||
		thread.AnchorMessageID != review.feedbackMessageID {
		t.Fatalf("锚点必须是复习会话里的公开反馈：%+v", thread)
	}
	if thread.NextTurnNumber != 1 || thread.Version != 1 {
		t.Fatalf("新线程应从头开始：%+v", thread)
	}

	repeated, created, err := repository.CreateOrGetReviewThread(
		ctx,
		review.userID,
		review.sessionID,
		review.itemID,
	)
	if err != nil || created || repeated.ID != thread.ID {
		t.Fatalf("重复锚定应返回同一条线程：%v %v %+v", err, created, repeated)
	}

	// 多轮追问：同一线程上连续两轮，轮次递增且互不覆盖。
	first, err := repository.CreateInteraction(ctx, CreateSideInteractionInput{
		UserID:           review.userID,
		SideThreadID:     thread.ID,
		RequestID:        "side-review-turn-1",
		QuestionContent:  "为什么因式分解比公式法快？",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建第一轮追问失败：%v", err)
	}
	if first.Interaction.TurnNumber != 1 {
		t.Fatalf("第一轮追问轮次应为 1：%+v", first.Interaction)
	}

	// 侧跑运行只带会话与锚点：复习模式的两个编号不能出现在旁路运行上，
	// 数据库约束也不允许，旁路侧只能按公开反馈锚定。
	if first.Run.ReviewSessionID != nil || first.Run.ReviewItemID != nil {
		t.Fatalf("旁路运行不应携带复习编号：%+v", first.Run)
	}

	started, err := NewAgentRunRepository(pool).Start(
		ctx,
		first.Run.ID,
		first.Run.Version,
		first.Run.CreatedAt.Add(time.Second),
	)
	if err != nil {
		t.Fatalf("领取旁路运行失败：%v", err)
	}
	if _, err := repository.CompleteSideInteraction(ctx, CompleteSideInteractionInput{
		RunID:           started.ID,
		ExpectedVersion: started.Version,
		AnswerContent:   "因式分解只做一次整数分解。",
		FinishedAt:      started.CreatedAt.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("完成第一轮追问失败：%v", err)
	}

	second, err := repository.CreateInteraction(ctx, CreateSideInteractionInput{
		UserID:           review.userID,
		SideThreadID:     thread.ID,
		RequestID:        "side-review-turn-2",
		QuestionContent:  "如果常数项不是整数呢？",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建第二轮追问失败：%v", err)
	}
	if second.Interaction.TurnNumber != 2 {
		t.Fatalf("第二轮追问轮次应为 2：%+v", second.Interaction)
	}

	// 隐藏字段不泄漏：旁路上下文只有公开反馈那一条主回答。
	runtimeContext, err := repository.GetRuntimeContext(
		ctx,
		review.userID,
		second.Run.RequestID,
	)
	if err != nil {
		t.Fatalf("读取复习旁路上下文失败：%v", err)
	}
	if runtimeContext.AnchorMessage.ID != review.feedbackMessageID ||
		runtimeContext.AnchorMessage.Content != "解法正确，因式分解用得很稳。" {
		t.Fatalf("锚点应是公开反馈消息：%+v", runtimeContext.AnchorMessage)
	}

	serialized, err := json.Marshal(runtimeContext)
	if err != nil {
		t.Fatalf("序列化复习旁路上下文失败：%v", err)
	}
	for _, hidden := range []string{
		reviewSideHiddenAnswerMarker,
		reviewSideHiddenReasonMarker,
		reviewSideHiddenRulesMarker,
	} {
		if strings.Contains(string(serialized), hidden) {
			t.Fatalf("隐藏内容进入了旁路上下文：%s", hidden)
		}
	}

	// 追问不许改动复习侧的任何状态。
	var sessionStatus, itemStatus string

	var answerMessageID, feedbackMessageID string

	if err := pool.QueryRow(ctx, `
		SELECT session.status, item.status,
			item.answer_message_id::text, item.feedback_message_id::text
		FROM review_items AS item
		INNER JOIN review_sessions AS session
			ON session.id = item.review_session_id
		WHERE item.id = $1::uuid
	`, review.itemID).Scan(
		&sessionStatus,
		&itemStatus,
		&answerMessageID,
		&feedbackMessageID,
	); err != nil {
		t.Fatalf("读取复习状态失败：%v", err)
	}
	if sessionStatus != model.ReviewSessionStatusCompleted ||
		itemStatus != model.ReviewItemStatusCompleted ||
		answerMessageID != review.answerMessageID ||
		feedbackMessageID != review.feedbackMessageID {
		t.Fatalf(
			"追问改动了复习状态：会话=%q 题目=%q 答案=%s 反馈=%s",
			sessionStatus,
			itemStatus,
			answerMessageID,
			feedbackMessageID,
		)
	}

	var planNextReviewAfter time.Time

	var planStageAfter, planVersionAfter int

	if err := pool.QueryRow(ctx, `
		SELECT plan.next_review_at, plan.stage, plan.version
		FROM review_plans AS plan
		WHERE plan.id = $1::uuid
	`, fixture.planID).Scan(
		&planNextReviewAfter,
		&planStageAfter,
		&planVersionAfter,
	); err != nil {
		t.Fatalf("读取计划周期失败：%v", err)
	}
	if !planNextReviewAfter.Equal(planNextReviewBefore) ||
		planStageAfter != planStageBefore ||
		planVersionAfter != planVersionBefore {
		t.Fatalf(
			"追问改动了复习计划：周期 %v→%v 阶段 %d→%d 版本 %d→%d",
			planNextReviewBefore,
			planNextReviewAfter,
			planStageBefore,
			planStageAfter,
			planVersionBefore,
			planVersionAfter,
		)
	}
}

// TestSideInteractionRepository_ReviewSideThreadRetryVersion 验证复习追问沿用既有
// 重试链路，并保留"重试成功才递增线程版本"的缓存语义。
//
// 复习旁路不允许另起一套重试或缓存协议：失败与待重试期间版本不动，重试成功补全
// 历史内容后版本恰好加一，缓存快照随之换版本；同时复习侧状态不得被重试改写。
func TestSideInteractionRepository_ReviewSideThreadRetryVersion(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	review := settleReviewSideFixture(t, pool, fixture, "side-review-retry", now)
	repository := NewSideInteractionRepository(pool)

	thread, created, err := repository.CreateOrGetReviewThread(
		ctx,
		review.userID,
		review.sessionID,
		review.itemID,
	)
	if err != nil || !created {
		t.Fatalf("锚定复习反馈失败：%v %v", err, created)
	}

	// 结算之后再取快照：复习自身的计划推进不算在追问头上。
	var planNextReviewBefore time.Time

	var planStageBefore, planVersionBefore int

	if err := pool.QueryRow(ctx, `
		SELECT plan.next_review_at, plan.stage, plan.version
		FROM review_plans AS plan
		WHERE plan.id = $1::uuid
	`, fixture.planID).Scan(
		&planNextReviewBefore,
		&planStageBefore,
		&planVersionBefore,
	); err != nil {
		t.Fatalf("读取计划周期失败：%v", err)
	}

	first, err := repository.CreateInteraction(ctx, CreateSideInteractionInput{
		UserID:           review.userID,
		SideThreadID:     thread.ID,
		RequestID:        "side-review-retry-parent",
		QuestionContent:  "换元法这一步还能再省吗？",
		MemorySearchMode: model.AgentRunMemorySearchModeForce,
	})
	if err != nil {
		t.Fatalf("创建复习追问失败：%v", err)
	}

	// 新问题本身会让线程版本前进，失败与重试都不该再有额外推进。
	threadAfterQuestion, err := repository.GetThread(ctx, review.userID, thread.ID)
	if err != nil {
		t.Fatalf("读取复习旁路线程失败：%v", err)
	}

	versionBeforeRetry := threadAfterQuestion.Version

	failed, err := repository.FailSideInteraction(ctx, FinishSideInteractionInput{
		RunID:           first.Run.ID,
		ExpectedVersion: first.Run.Version,
		FinishedAt:      first.Run.CreatedAt.Add(time.Second),
		ErrorCode:       "runtime_error",
		ErrorMessage:    "模型失败",
	})
	if err != nil {
		t.Fatalf("标记复习追问失败：%v", err)
	}
	if failed.Status != model.AgentRunStatusFailed {
		t.Fatalf("复习追问运行没有进入 failed：%+v", failed)
	}

	retried, err := repository.RetrySideInteraction(ctx, RetrySideInteractionInput{
		UserID:           review.userID,
		ParentRequestID:  first.Run.RequestID,
		RequestID:        "side-review-retry-child",
		MemorySearchMode: model.AgentRunMemorySearchModeForce,
	})
	if err != nil {
		t.Fatalf("复习追问重试失败：%v", err)
	}
	if retried.Interaction.ID != first.Interaction.ID ||
		retried.Interaction.TurnNumber != first.Interaction.TurnNumber ||
		retried.LatestRun == nil ||
		retried.LatestRun.RetryOfRunID == nil ||
		*retried.LatestRun.RetryOfRunID != first.Run.ID ||
		retried.LatestRun.Status != model.AgentRunStatusPending ||
		retried.LatestRun.MemorySearchMode != model.AgentRunMemorySearchModeForce {
		t.Fatalf("复习追问重试没有复用原轮次：%+v", retried)
	}

	// 复习追问的重试同样不允许夹带复习编号。
	if retried.LatestRun.ReviewSessionID != nil || retried.LatestRun.ReviewItemID != nil {
		t.Fatalf("复习追问运行不应携带复习编号：%+v", retried.LatestRun)
	}

	currentThread, err := repository.GetThread(ctx, review.userID, thread.ID)
	if err != nil {
		t.Fatalf("读取复习旁路线程失败：%v", err)
	}
	if currentThread.Version != versionBeforeRetry {
		t.Fatalf(
			"失败与待重试状态不应改变历史内容版本：want=%d got=%d",
			versionBeforeRetry,
			currentThread.Version,
		)
	}

	startedRetry, err := NewAgentRunRepository(pool).Start(
		ctx,
		retried.LatestRun.ID,
		retried.LatestRun.Version,
		retried.LatestRun.CreatedAt.Add(time.Second),
	)
	if err != nil {
		t.Fatalf("领取复习追问重试运行失败：%v", err)
	}
	if _, err := repository.CompleteSideInteraction(ctx, CompleteSideInteractionInput{
		RunID:           startedRetry.ID,
		ExpectedVersion: startedRetry.Version,
		AnswerContent:   "换元之后再合并同类项即可。",
		FinishedAt:      startedRetry.CreatedAt.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("完成复习追问重试失败：%v", err)
	}

	currentThread, err = repository.GetThread(ctx, review.userID, thread.ID)
	if err != nil {
		t.Fatalf("读取复习旁路线程失败：%v", err)
	}
	if currentThread.Version != versionBeforeRetry+1 {
		t.Fatalf(
			"复习追问重试成功后线程历史版本应恰好增加一次：want=%d got=%d",
			versionBeforeRetry+1,
			currentThread.Version,
		)
	}

	recentSnapshot, err := repository.GetNextSideRecentContextSnapshot(
		ctx,
		review.userID,
		thread.ID,
		5,
	)
	if err != nil {
		t.Fatalf("读取复习追问缓存快照失败：%v", err)
	}
	if recentSnapshot.HasActiveRun ||
		recentSnapshot.DataVersion != int64(currentThread.Version+1) ||
		recentSnapshot.Boundary != currentThread.NextTurnNumber ||
		len(recentSnapshot.Value.History) != 1 ||
		recentSnapshot.Value.History[0].AnswerContent != "换元之后再合并同类项即可。" {
		t.Fatalf(
			"复习追问重试成功后必须以新线程版本缓存历史：thread=%+v snapshot=%+v",
			currentThread,
			recentSnapshot,
		)
	}

	// 重试链路同样不许触碰复习状态与计划周期。
	var sessionStatus, itemStatus string

	if err := pool.QueryRow(ctx, `
		SELECT session.status, item.status
		FROM review_items AS item
		INNER JOIN review_sessions AS session
			ON session.id = item.review_session_id
		WHERE item.id = $1::uuid
	`, review.itemID).Scan(&sessionStatus, &itemStatus); err != nil {
		t.Fatalf("读取复习状态失败：%v", err)
	}
	if sessionStatus != model.ReviewSessionStatusCompleted ||
		itemStatus != model.ReviewItemStatusCompleted {
		t.Fatalf("追问重试改动了复习状态：会话=%q 题目=%q", sessionStatus, itemStatus)
	}

	var planNextReviewAfter time.Time

	var planStageAfter, planVersionAfter int

	if err := pool.QueryRow(ctx, `
		SELECT plan.next_review_at, plan.stage, plan.version
		FROM review_plans AS plan
		WHERE plan.id = $1::uuid
	`, fixture.planID).Scan(
		&planNextReviewAfter,
		&planStageAfter,
		&planVersionAfter,
	); err != nil {
		t.Fatalf("读取计划周期失败：%v", err)
	}
	if !planNextReviewAfter.Equal(planNextReviewBefore) ||
		planStageAfter != planStageBefore ||
		planVersionAfter != planVersionBefore {
		t.Fatalf(
			"追问重试改动了复习计划：周期 %v→%v 阶段 %d→%d 版本 %d→%d",
			planNextReviewBefore,
			planNextReviewAfter,
			planStageBefore,
			planStageAfter,
			planVersionBefore,
			planVersionAfter,
		)
	}
}

// TestSideInteractionRepository_ReviewSideThreadRejections 验证受控入口的门禁。
//
// 逐条覆盖"不该开放追问"的情形：复习还在推进、题目还没完成评价、反馈还没写回、
// 复习不属于当前用户、题目不属于这场复习，以及受控入口不服务普通会话。
func TestSideInteractionRepository_ReviewSideThreadRejections(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	review := settleReviewSideFixture(t, pool, fixture, "side-review-gate", now)
	repository := NewSideInteractionRepository(pool)

	// 同一名学生名下的第二场复习：用来构造"会话与题目不属于同一场复习"。
	secondPlan := createReviewRepoSecondPlan(
		t,
		pool,
		fixture,
		now,
		reviewRepoDuePlanRow(now),
	)
	secondReview := settleReviewSideFixture(t, pool, secondPlan, "side-review-gate-2", now)

	otherUserID := createConversationRepositoryUser(t, pool, "side_review_other")

	// 被拒绝的状态改动都在诊断完立刻还原，避免污染后面的子用例。
	setSessionStatus := func(status string) {
		t.Helper()

		if _, err := pool.Exec(ctx, `
			UPDATE review_sessions SET status = $2 WHERE id = $1::uuid
		`, review.sessionID, status); err != nil {
			t.Fatalf("改写复习状态失败：%v", err)
		}
	}
	setItemStatus := func(status string) {
		t.Helper()

		if _, err := pool.Exec(ctx, `
			UPDATE review_items SET status = $2 WHERE id = $1::uuid
		`, review.itemID, status); err != nil {
			t.Fatalf("改写题目状态失败：%v", err)
		}
	}
	// 反馈写回前的真实形态是"待写内容的助手消息"：状态 pending 且正文为空。
	setFeedbackWritten := func(written bool) {
		t.Helper()

		status := model.MessageStatusCompleted
		content := "解法正确，因式分解用得很稳。"

		if !written {
			status = model.MessageStatusPending
			content = ""
		}
		if _, err := pool.Exec(ctx, `
			UPDATE messages SET status = $2, content = $3 WHERE id = $1::uuid
		`, review.feedbackMessageID, status, content); err != nil {
			t.Fatalf("改写反馈消息状态失败：%v", err)
		}
	}

	tests := []struct {
		name string

		userID string

		sessionID string

		itemID string

		prepare func()

		restore func()

		expected error
	}{
		{
			name:      "复习还在推进",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			prepare:   func() { setSessionStatus(model.ReviewSessionStatusAwaitingAnswer) },
			restore:   func() { setSessionStatus(model.ReviewSessionStatusCompleted) },
			expected:  ErrSideReviewNotSettled,
		},
		{
			name:      "复习等待显式重试",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			prepare:   func() { setSessionStatus(model.ReviewSessionStatusRetryableFailed) },
			restore:   func() { setSessionStatus(model.ReviewSessionStatusCompleted) },
			expected:  ErrSideReviewNotSettled,
		},
		{
			name:      "题目还没有完成评价",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			prepare:   func() { setItemStatus(model.ReviewItemStatusPendingEvaluation) },
			restore:   func() { setItemStatus(model.ReviewItemStatusCompleted) },
			expected:  ErrSideReviewNotSettled,
		},
		{
			name:      "题目评价失败未结算",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			prepare:   func() { setItemStatus(model.ReviewItemStatusRetryableFailed) },
			restore:   func() { setItemStatus(model.ReviewItemStatusCompleted) },
			expected:  ErrSideReviewNotSettled,
		},
		{
			name:      "反馈还没有写回",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			prepare:   func() { setFeedbackWritten(false) },
			restore:   func() { setFeedbackWritten(true) },
			expected:  ErrSideAnchorNotFound,
		},
		{
			name:      "跨用户访问他人的复习",
			userID:    otherUserID,
			sessionID: review.sessionID,
			itemID:    review.itemID,
			expected:  ErrConversationNotFound,
		},
		{
			name:      "题目不属于这场复习",
			userID:    review.userID,
			sessionID: review.sessionID,
			itemID:    secondReview.itemID,
			expected:  ErrConversationNotFound,
		},
		{
			name:      "复习会话不存在",
			userID:    review.userID,
			sessionID: "11111111-2222-3333-4444-555555555555",
			itemID:    review.itemID,
			expected:  ErrConversationNotFound,
		},
		{
			name:      "受控入口不服务普通会话",
			userID:    review.userID,
			sessionID: review.conversationID,
			itemID:    review.itemID,
			expected:  ErrConversationNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.prepare != nil {
				test.prepare()
				defer test.restore()
			}

			thread, created, err := repository.CreateOrGetReviewThread(
				ctx,
				test.userID,
				test.sessionID,
				test.itemID,
			)
			if !errors.Is(err, test.expected) || thread != nil || created {
				t.Fatalf(
					"该情形应被拒绝：%v %+v %v",
					err,
					thread,
					created,
				)
			}
		})
	}

	// 上面所有拒绝都不该留下任何线程。
	var threadCount int

	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM side_threads
		WHERE conversation_id = $1::uuid
	`, review.conversationID).Scan(&threadCount); err != nil {
		t.Fatalf("统计旁路线程失败：%v", err)
	}
	if threadCount != 0 {
		t.Fatalf("被拒绝的复习追问不应写入线程，实际 %d 条", threadCount)
	}

	// 门禁撤掉后同一个入口必须立刻可用，证明拒绝来自状态而不是入口本身坏了。
	thread, created, err := repository.CreateOrGetReviewThread(
		ctx,
		review.userID,
		review.sessionID,
		review.itemID,
	)
	if err != nil || !created || thread.AnchorMessageID != review.feedbackMessageID {
		t.Fatalf("状态恢复后应能锚定：%v %v %+v", err, created, thread)
	}
}

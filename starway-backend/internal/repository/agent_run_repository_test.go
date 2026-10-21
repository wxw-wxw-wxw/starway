package repository

import (
	"context"       // 提供数据库操作和并发测试上下文。
	"encoding/json" // 解析返回的视觉分析对象。
	"errors"        // 判断仓储层错误类型。
	"fmt"           // 构造唯一的近期历史集成测试请求编号。
	"reflect"       // 比较幂等请求返回的完整结果。
	"strconv"       // 构造带编号的请求编号与文本。
	"strings"       // 核对部分唯一索引的定义片段。
	"testing"       // 提供 Go 测试能力。
	"time"          // 限制并发测试的最长执行时间。

	"github.com/google/uuid"          // 生成随机 UUID 作为消息编号与图片编号。
	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务。
	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 约束错误码和约束名。
	"github.com/jackc/pgx/v5/pgxpool" // 使用项目现有的 PostgreSQL 测试连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 断言预热视觉投影的领域值。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 检查消息和运行状态。
)

func TestAgentRunRepository_CreatePending(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_create",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"原子提问测试",
	)
	repository := NewAgentRunRepository(pool)

	input := CreatePendingAgentRunInput{
		ConversationID:   conversation.ID,
		UserID:           userID,
		RequestID:        "create_" + conversation.ID,
		UserContent:      "请解释二分查找的时间复杂度。",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
	}

	created, err := repository.CreatePending(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	if created.UserMessage.ConversationID != conversation.ID ||
		created.UserMessage.SequenceNumber != 1 ||
		created.UserMessage.Role != model.MessageRoleUser ||
		created.UserMessage.Content != input.UserContent ||
		created.UserMessage.Status != model.MessageStatusCompleted {
		t.Fatal("用户消息内容、序号、角色或状态不正确")
	}

	if created.AssistantMessage.ConversationID != conversation.ID ||
		created.AssistantMessage.SequenceNumber != 2 ||
		created.AssistantMessage.Role != model.MessageRoleAssistant ||
		created.AssistantMessage.Content != "" ||
		created.AssistantMessage.Status != model.MessageStatusPending {
		t.Fatal("等待中的 AI 消息内容、序号、角色或状态不正确")
	}

	if created.Run.ConversationID != conversation.ID ||
		created.Run.RequestID != input.RequestID ||
		created.Run.Status != model.AgentRunStatusPending ||
		created.Run.Mode != model.AgentRunModeMain ||
		created.Run.MemorySearchMode != model.AgentRunMemorySearchModeAuto ||
		created.Run.SideInteractionID != nil ||
		created.Run.RetryOfRunID != nil ||
		created.Run.UserMessageID == nil ||
		*created.Run.UserMessageID != created.UserMessage.ID ||
		created.Run.AssistantMessageID == nil ||
		*created.Run.AssistantMessageID != created.AssistantMessage.ID {
		t.Fatal("创建的运行记录不正确")
	}

	stored, err := repository.GetByRequestID(
		context.Background(),
		input.RequestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, created) {
		t.Fatal("按 request_id 查询的结果与创建结果不一致")
	}

	updatedConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if updatedConversation.NextMessageSequence != 3 ||
		updatedConversation.Version != conversation.Version+1 {
		t.Fatal("创建一次提问后，会话序号和版本没有正确推进")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		2,
		1,
	)
}

func TestAgentRunRepository_CreatePending_IdempotentRejectsDifferentMemoryMode(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_idempotent_memory_mode")
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"记忆模式幂等测试",
	)
	repository := NewAgentRunRepository(pool)
	input := CreatePendingAgentRunInput{
		ConversationID:   conversation.ID,
		UserID:           userID,
		RequestID:        "idempotent_memory_mode_" + conversation.ID,
		UserContent:      "请解释向量检索。",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
	}
	if _, err := repository.CreatePending(context.Background(), input); err != nil {
		t.Fatal(err)
	}

	input.MemorySearchMode = model.AgentRunMemorySearchModeForce
	turn, err := repository.CreatePending(context.Background(), input)
	if !errors.Is(err, ErrAgentRunRequestConflict) || turn != nil {
		t.Fatal("同一 request_id 使用不同记忆检索模式应返回请求冲突")
	}
}

func TestAgentRunRepository_GetRuntimeContext(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_runtime_context",
	)
	otherUserID := createConversationRepositoryUser(
		t,
		pool,
		"run_runtime_context_other",
	)
	conversationRepository := NewConversationRepository(pool)
	title := "Runtime 上下文"
	subject := "physics"
	educationStage := "high"
	conversation, err := conversationRepository.Create(
		context.Background(),
		userID,
		&title,
		&subject,
		&educationStage,
	)
	if err != nil {
		t.Fatal(err)
	}

	runRepository := NewAgentRunRepository(pool)
	requestID := "runtime_context_" + conversation.ID
	created, err := runRepository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      requestID,
			UserContent:    "请解释牛顿第二定律。",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	runtimeContext, err := runRepository.GetRuntimeContext(
		context.Background(),
		userID,
		requestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if runtimeContext.UserID != userID ||
		runtimeContext.UserRole != model.UserRoleStudent ||
		runtimeContext.UserStatus != model.UserStatusActive ||
		runtimeContext.ConversationSubject == nil ||
		runtimeContext.ConversationEducationStage == nil ||
		*runtimeContext.ConversationSubject != subject ||
		*runtimeContext.ConversationEducationStage != educationStage ||
		!reflect.DeepEqual(runtimeContext.Turn, *created) {
		t.Fatalf("Runtime 上下文不正确：%+v", runtimeContext)
	}

	unauthorized, err := runRepository.GetRuntimeContext(
		context.Background(),
		otherUserID,
		requestID,
	)
	if !errors.Is(err, ErrAgentRunNotFound) || unauthorized != nil {
		t.Fatal("其他用户不应读取 Runtime 上下文")
	}
}

func TestAgentRunRepository_CreatePending_Idempotent(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_idempotent",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"幂等请求测试",
	)
	repository := NewAgentRunRepository(pool)

	input := CreatePendingAgentRunInput{
		ConversationID: conversation.ID,
		UserID:         userID,
		RequestID:      "idempotent_" + conversation.ID,
		UserContent:    "什么是动态规划？",
	}

	first, err := repository.CreatePending(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	repeated, err := repository.CreatePending(
		context.Background(),
		input,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(repeated, first) {
		t.Fatal("相同 request_id 重试应返回同一次运行结果")
	}

	storedConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if storedConversation.NextMessageSequence != 3 ||
		storedConversation.Version != conversation.Version+1 {
		t.Fatal("幂等重试不应再次推进会话序号或版本")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		2,
		1,
	)
}

func TestAgentRunRepository_CreatePending_RequestConflict(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_conflict",
	)
	repository := NewAgentRunRepository(pool)
	conversationRepository := NewConversationRepository(pool)

	firstConversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"第一个会话",
	)
	secondConversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"第二个会话",
	)

	requestID := "conflict_" + firstConversation.ID

	first, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: firstConversation.ID,
			UserID:         userID,
			RequestID:      requestID,
			UserContent:    "原始问题",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []CreatePendingAgentRunInput{
		{
			ConversationID: firstConversation.ID,
			UserID:         userID,
			RequestID:      requestID,
			UserContent:    "不同的问题",
		},
		{
			ConversationID: secondConversation.ID,
			UserID:         userID,
			RequestID:      requestID,
			UserContent:    "原始问题",
		},
	}

	for _, input := range tests {
		result, err := repository.CreatePending(
			context.Background(),
			input,
		)

		if !errors.Is(err, ErrAgentRunRequestConflict) {
			t.Fatalf(
				"预期 ErrAgentRunRequestConflict，实际为 %v",
				err,
			)
		}

		if result != nil {
			t.Fatal("请求编号冲突时不应返回成功结果")
		}
	}

	stored, err := repository.GetByRequestID(
		context.Background(),
		requestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, first) {
		t.Fatal("冲突请求不应改变原有运行记录")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		firstConversation.ID,
		2,
		1,
	)
	requireAgentRunRepositoryCounts(
		t,
		pool,
		secondConversation.ID,
		0,
		0,
	)
}

func TestAgentRunRepository_RetryMain(t *testing.T) {
	tests := []struct {
		name      string
		cancelled bool
	}{
		{name: "failed", cancelled: false},
		{name: "cancelled", cancelled: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := setupTestDB(t)
			userID := createConversationRepositoryUser(
				t,
				pool,
				"run_retry_"+test.name,
			)
			conversationRepository := NewConversationRepository(pool)
			title := "重试测试会话"
			subject := "physics"
			stage := "high"
			conversation, err := conversationRepository.Create(
				context.Background(),
				userID,
				&title,
				&subject,
				&stage,
			)
			if err != nil {
				t.Fatal(err)
			}
			runRepository := NewAgentRunRepository(pool)
			parentRequestID := "retry_parent_" + conversation.ID
			parent, err := runRepository.CreatePending(
				context.Background(),
				CreatePendingAgentRunInput{
					ConversationID:   conversation.ID,
					UserID:           userID,
					RequestID:        parentRequestID,
					UserContent:      "请解释动量守恒定律。",
					MemorySearchMode: model.AgentRunMemorySearchModeForce,
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			finishedAt := parent.Run.CreatedAt.Add(time.Second)
			if test.cancelled {
				_, err = runRepository.Cancel(
					context.Background(),
					CancelAgentRunInput{
						RunID:           parent.Run.ID,
						ExpectedVersion: parent.Run.Version,
						FinishedAt:      finishedAt,
					},
				)
			} else {
				started, startErr := runRepository.Start(
					context.Background(),
					parent.Run.ID,
					parent.Run.Version,
					finishedAt,
				)
				if startErr != nil {
					t.Fatal(startErr)
				}
				_, err = runRepository.Fail(
					context.Background(),
					FailAgentRunInput{
						RunID:           started.ID,
						ExpectedVersion: started.Version,
						FinishedAt:      finishedAt.Add(time.Second),
						ErrorCode:       "MODEL_ERROR",
						ErrorMessage:    "模型调用失败",
					},
				)
			}
			if err != nil {
				t.Fatal(err)
			}

			retryRequestID := "retry_child_" + conversation.ID
			beforeRetry, err := runRepository.GetByRequestID(context.Background(), parentRequestID)
			if err != nil || beforeRetry.Run.HasRetry {
				t.Fatal("创建子运行前不应报告已经重试")
			}
			retried, err := runRepository.RetryMain(
				context.Background(),
				RetryMainAgentRunInput{
					UserID:          userID,
					ParentRequestID: parentRequestID,
					RequestID:       retryRequestID,
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			if retried.UserMessage.Content != parent.UserMessage.Content ||
				retried.UserMessage.SequenceNumber != 3 ||
				retried.AssistantMessage.SequenceNumber != 4 ||
				retried.AssistantMessage.Status != model.MessageStatusPending ||
				retried.AssistantMessage.Content != "" ||
				retried.Run.Mode != model.AgentRunModeMain ||
				retried.Run.MemorySearchMode != parent.Run.MemorySearchMode ||
				retried.Run.RetryOfRunID == nil ||
				*retried.Run.RetryOfRunID != parent.Run.ID ||
				retried.Run.RequestID != retryRequestID ||
				retried.Run.Status != model.AgentRunStatusPending {
				t.Fatalf("重试运行或复制消息不正确：%+v", retried)
			}

			original, err := runRepository.GetByRequestID(
				context.Background(),
				parentRequestID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if original.Run.Status != model.AgentRunStatusFailed &&
				original.Run.Status != model.AgentRunStatusCancelled {
				t.Fatal("重试不应改变父运行终态")
			}
			if !original.Run.HasRetry || retried.Run.HasRetry {
				t.Fatal("父运行应有已重试事实，新子运行自身还没有子运行")
			}
			// 子运行不在这一页，仍必须由数据库存在性判断父运行已重试。
			history, err := runRepository.ListMessagesByConversation(context.Background(), conversation.ID, userID, 2, 2)
			if err != nil {
				t.Fatal(err)
			}
			foundParent := false
			for _, item := range history.Items {
				if item.Message.ID == parent.AssistantMessage.ID {
					foundParent = item.Run != nil && item.Run.HasRetry
				}
			}
			if !foundParent {
				t.Fatal("历史页应包含父运行已重试事实，与子运行是否同页无关")
			}

			repeated, err := runRepository.RetryMain(
				context.Background(),
				RetryMainAgentRunInput{
					UserID:          userID,
					ParentRequestID: parentRequestID,
					RequestID:       retryRequestID,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(repeated, retried) {
				t.Fatal("相同新 request_id 重放应返回同一重试运行")
			}

			conflict, err := runRepository.RetryMain(
				context.Background(),
				RetryMainAgentRunInput{
					UserID:          userID,
					ParentRequestID: parentRequestID,
					RequestID:       "retry_other_" + conversation.ID,
				},
			)
			if !errors.Is(err, ErrAgentRunRetryConflict) || conflict != nil {
				t.Fatal("同一父运行不应创建第二条重试分支")
			}

			storedConversation, err := conversationRepository.GetByID(
				context.Background(),
				conversation.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if storedConversation.NextMessageSequence != 5 {
				t.Fatalf("重试应只额外推进两条消息序号，实际为 %d", storedConversation.NextMessageSequence)
			}
			requireAgentRunRepositoryCounts(t, pool, conversation.ID, 4, 2)
		})
	}
}

func TestAgentRunRepository_RetryMain_NotAllowed(t *testing.T) {
	tests := []struct {
		name      string
		terminal  bool
		completed bool
	}{
		{name: "pending"},
		{name: "running", terminal: false},
		{name: "completed", terminal: true, completed: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := setupTestDB(t)
			userID := createConversationRepositoryUser(t, pool, "run_retry_no_"+test.name)
			conversationRepository := NewConversationRepository(pool)
			conversation := createConversationRepositoryRecord(t, conversationRepository, userID, "不可重试测试")
			runRepository := NewAgentRunRepository(pool)
			parent, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
				ConversationID: conversation.ID,
				UserID:         userID,
				RequestID:      "retry_no_parent_" + conversation.ID,
				UserContent:    "原始问题",
			})
			if err != nil {
				t.Fatal(err)
			}
			if test.name == "running" || test.completed {
				started, startErr := runRepository.Start(context.Background(), parent.Run.ID, parent.Run.Version, parent.Run.CreatedAt.Add(time.Second))
				if startErr != nil {
					t.Fatal(startErr)
				}
				parent.Run = *started
			}
			if test.completed {
				completed, completeErr := runRepository.Complete(context.Background(), CompleteAgentRunInput{RunID: parent.Run.ID, ExpectedVersion: parent.Run.Version, Content: "已完成", FinishedAt: parent.Run.CreatedAt.Add(2 * time.Second)})
				if completeErr != nil {
					t.Fatal(completeErr)
				}
				parent.Run = *completed
			}

			result, err := runRepository.RetryMain(context.Background(), RetryMainAgentRunInput{UserID: userID, ParentRequestID: parent.Run.RequestID, RequestID: "retry_no_child_" + conversation.ID})
			if !errors.Is(err, ErrAgentRunRetryNotAllowed) || result != nil {
				t.Fatalf("%s 运行应不可重试，实际结果=%+v 错误=%v", test.name, result, err)
			}
		})
	}
}

func TestAgentRunRepository_RetryMain_RequestConflictAndUnauthorized(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_retry_conflict")
	otherUserID := createConversationRepositoryUser(t, pool, "run_retry_other")
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(t, conversationRepository, userID, "重试请求冲突")
	runRepository := NewAgentRunRepository(pool)
	parent, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{ConversationID: conversation.ID, UserID: userID, RequestID: "retry_conflict_parent_" + conversation.ID, UserContent: "原始问题"})
	if err != nil {
		t.Fatal(err)
	}
	started, err := runRepository.Start(context.Background(), parent.Run.ID, parent.Run.Version, parent.Run.CreatedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runRepository.Fail(context.Background(), FailAgentRunInput{RunID: started.ID, ExpectedVersion: started.Version, FinishedAt: started.CreatedAt.Add(2 * time.Second), ErrorCode: "MODEL_ERROR", ErrorMessage: "失败"}); err != nil {
		t.Fatal(err)
	}

	unauthed, err := runRepository.RetryMain(context.Background(), RetryMainAgentRunInput{UserID: otherUserID, ParentRequestID: parent.Run.RequestID, RequestID: "retry_unauthorized_" + conversation.ID})
	if !errors.Is(err, ErrAgentRunNotFound) || unauthed != nil {
		t.Fatal("其他用户不应重试当前用户的运行")
	}

	_, err = runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{ConversationID: conversation.ID, UserID: userID, RequestID: "retry_conflict_request_" + conversation.ID, UserContent: "占用请求编号"})
	if err != nil {
		t.Fatal(err)
	}
	conflict, err := runRepository.RetryMain(context.Background(), RetryMainAgentRunInput{UserID: userID, ParentRequestID: parent.Run.RequestID, RequestID: "retry_conflict_request_" + conversation.ID})
	if !errors.Is(err, ErrAgentRunRequestConflict) || conflict != nil {
		t.Fatal("已被其他运行使用的 request_id 应返回请求冲突")
	}
}

func TestAgentRunRepository_CleanupExpiredPending(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_cleanup")
	conversationRepository := NewConversationRepository(pool)
	firstConversation := createConversationRepositoryRecord(t, conversationRepository, userID, "过期清理一")
	secondConversation := createConversationRepositoryRecord(t, conversationRepository, userID, "过期清理二")
	runRepository := NewAgentRunRepository(pool)

	first, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: firstConversation.ID,
		UserID:         userID,
		RequestID:      "cleanup_first_" + firstConversation.ID,
		UserContent:    "第一个过期问题",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: secondConversation.ID,
		UserID:         userID,
		RequestID:      "cleanup_second_" + secondConversation.ID,
		UserContent:    "第二个过期问题",
	})
	if err != nil {
		t.Fatal(err)
	}

	sideUserID, sideConversationID, sideAnchorID :=
		createSideRepositoryFixture(t, pool, "run_cleanup_side")
	sideRepository := NewSideInteractionRepository(pool)
	sideThread, _, err := sideRepository.CreateOrGetThread(
		context.Background(),
		sideUserID,
		sideConversationID,
		sideAnchorID,
	)
	if err != nil {
		t.Fatal(err)
	}
	sideInteraction, err := sideRepository.CreateInteraction(
		context.Background(),
		CreateSideInteractionInput{
			UserID:          sideUserID,
			SideThreadID:    sideThread.ID,
			RequestID:       "run_cleanup_side_" + sideThread.ID,
			QuestionContent: "旁路过期问题",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(10 * time.Minute)

	cleanedRuns, err := runRepository.CleanupExpiredPending(
		context.Background(),
		CleanupExpiredPendingInput{
			CutoffAt:   now.Add(-2 * time.Minute),
			FinishedAt: now,
			Limit:      10,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleanedRuns) != 3 {
		t.Fatalf("过期运行清理数量不正确：%d", len(cleanedRuns))
	}
	mainScopes := 0
	sideScopeFound := false
	for _, cleanedRun := range cleanedRuns {
		switch cleanedRun.Mode {
		case model.AgentRunModeMain:
			mainScopes++
			if cleanedRun.UserID != userID ||
				(cleanedRun.ConversationID != firstConversation.ID &&
					cleanedRun.ConversationID != secondConversation.ID) {
				t.Fatalf("清理结果包含无关主线作用域：%+v", cleanedRun)
			}
		case model.AgentRunModeSide:
			sideScopeFound = cleanedRun.UserID == sideUserID &&
				cleanedRun.ConversationID == sideConversationID &&
				cleanedRun.SideThreadID != nil &&
				*cleanedRun.SideThreadID == sideThread.ID
		default:
			t.Fatalf("清理结果包含未知运行模式：%+v", cleanedRun)
		}
	}
	if mainScopes != 2 || !sideScopeFound {
		t.Fatalf("清理结果未覆盖主线与旁路线程作用域：%+v", cleanedRuns)
	}

	for _, requestID := range []string{first.Run.RequestID, second.Run.RequestID} {
		stored, getErr := runRepository.GetByRequestID(context.Background(), requestID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if stored.Run.Status != model.AgentRunStatusFailed ||
			stored.Run.ErrorCode == nil ||
			*stored.Run.ErrorCode != "agent_start_timeout" ||
			stored.AssistantMessage.Status != model.MessageStatusFailed ||
			stored.AssistantMessage.Content != "" {
			t.Fatalf("过期运行终态不正确：%+v", stored)
		}
	}
	cleanedSide, err := sideRepository.GetInteraction(
		context.Background(),
		sideUserID,
		sideInteraction.Interaction.ID,
	)
	if err != nil || cleanedSide.LatestRun == nil ||
		cleanedSide.LatestRun.Status != model.AgentRunStatusFailed {
		t.Fatalf("旁路过期运行状态不正确：result=%+v err=%v", cleanedSide, err)
	}

	newRun, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: firstConversation.ID,
		UserID:         userID,
		RequestID:      "cleanup_fresh_" + firstConversation.ID,
		UserContent:    "未过期问题",
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanedRuns, err = runRepository.CleanupExpiredPending(
		context.Background(),
		CleanupExpiredPendingInput{
			CutoffAt:   time.Now().UTC().Add(-2 * time.Minute),
			FinishedAt: time.Now().UTC(),
			Limit:      10,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleanedRuns) != 0 {
		t.Fatalf("未过期运行不应被清理：%d", len(cleanedRuns))
	}
	if stored, getErr := runRepository.GetByRequestID(context.Background(), newRun.Run.RequestID); getErr != nil || stored.Run.Status != model.AgentRunStatusPending {
		t.Fatal("未过期运行状态被错误修改")
	}
}

// TestAgentRunRepository_CleanupExpiredPending_SkipsReviewRuns 守住复习运行的
// 归属：通用启动超时清理只能碰主线与旁路运行。
//
// 复习运行的清理由复习任务统一负责，它会把运行、题目和会话一起转成可恢复状
// 态。如果通用清理抢先把运行判成启动超时，会话就会停在"还在进行、却没有活动
// 运行、也不能重试"的死角，学生只能取消整场复习。
func TestAgentRunRepository_CleanupExpiredPending_SkipsReviewRuns(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()

	fixture := createReviewRepoFixture(t, pool, now, reviewPlanSchemaRow(now))
	state := startReviewRepoSession(t, fixture, "cleanup_review_"+fixture.planID, now)
	if state.ActiveRun == nil {
		t.Fatalf("开始复习后应有出题运行")
	}

	cutoff := now.Add(2 * time.Minute)
	cleanedRuns, err := NewAgentRunRepository(pool).CleanupExpiredPending(
		context.Background(),
		CleanupExpiredPendingInput{
			CutoffAt:   cutoff,
			FinishedAt: cutoff,
			Limit:      10,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, cleanedRun := range cleanedRuns {
		if cleanedRun.ConversationID == state.Session.ConversationID ||
			model.AgentRunModeIsReview(cleanedRun.Mode) {
			t.Fatalf("通用清理不应接管复习运行：%+v", cleanedRun)
		}
	}

	stored := readReviewRepoRun(t, pool, state.ActiveRun.ID)
	if stored.status != model.AgentRunStatusPending || stored.errorCode != nil {
		t.Fatalf("复习运行被通用清理改写：%+v", stored)
	}

	// 复习清理任务随后独立接管：运行终结，会话进入可重试状态。
	recoveredAt := now.Add(5 * time.Minute)
	recovered, err := fixture.repository.RecoverStaleRuns(
		context.Background(),
		RecoverStaleReviewRunsInput{
			Cutoff:      recoveredAt,
			RecoveredAt: recoveredAt,
			Limit:       10,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if recovered < 1 {
		t.Fatalf("复习清理应回收未开始的出题运行：%d", recovered)
	}
	stored = readReviewRepoRun(t, pool, state.ActiveRun.ID)
	if stored.status != model.AgentRunStatusCancelled || stored.finishedAt == nil {
		t.Fatalf("复习清理没有终结运行：%+v", stored)
	}
	session := readReviewRepoSession(t, pool, state.Session.ID)
	if session.status != model.ReviewSessionStatusRetryableFailed {
		t.Fatalf("复习会话应进入可重试失败：%+v", session)
	}
}

func TestAgentRunRepository_CleanupExpiredPending_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_cleanup_concurrent")
	conversation := createConversationRepositoryRecord(t, NewConversationRepository(pool), userID, "并发过期清理")
	runRepository := NewAgentRunRepository(pool)
	_, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: conversation.ID,
		UserID:         userID,
		RequestID:      "cleanup_concurrent_" + conversation.ID,
		UserContent:    "并发过期问题",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(10 * time.Minute)
	input := CleanupExpiredPendingInput{CutoffAt: now.Add(-2 * time.Minute), FinishedAt: now, Limit: 1}
	counts := make(chan int, 2)
	errs := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			cleanedRuns, cleanupErr := runRepository.CleanupExpiredPending(context.Background(), input)
			counts <- len(cleanedRuns)
			errs <- cleanupErr
		}()
	}
	close(start)

	total := 0
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		total += <-counts
	}
	if total != 1 {
		t.Fatalf("并发清理应只有一个事务成功：%d", total)
	}
}

func TestAgentRunRepository_CreatePending_ConversationUnavailable(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_unavailable",
	)
	otherUserID := createConversationRepositoryUser(
		t,
		pool,
		"run_unavailable_other",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"访问限制测试",
	)
	repository := NewAgentRunRepository(pool)

	tests := []CreatePendingAgentRunInput{
		{
			ConversationID: missingAISchemaUUID,
			UserID:         userID,
			RequestID:      "missing_" + conversation.ID,
			UserContent:    "找不到会话",
		},
		{
			ConversationID: conversation.ID,
			UserID:         otherUserID,
			RequestID:      "wrong_user_" + conversation.ID,
			UserContent:    "不能访问别人的会话",
		},
	}

	for _, input := range tests {
		result, err := repository.CreatePending(
			context.Background(),
			input,
		)

		if !errors.Is(err, ErrConversationNotFound) {
			t.Fatalf(
				"预期 ErrConversationNotFound，实际为 %v",
				err,
			)
		}

		if result != nil {
			t.Fatal("不可访问会话不应返回成功结果")
		}
	}

	deleted, err := conversationRepository.SoftDelete(
		context.Background(),
		conversation.ID,
		userID,
		conversation.Version,
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      "deleted_" + conversation.ID,
			UserContent:    "已删除会话不能继续提问",
		},
	)
	if !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf(
			"预期 ErrConversationNotFound，实际为 %v",
			err,
		)
	}
	if result != nil {
		t.Fatal("已删除会话不应返回成功结果")
	}

	if deleted.DeletedAt == nil {
		t.Fatal("测试会话没有成功软删除")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		0,
		0,
	)
}

func TestAgentRunRepository_CreatePending_RollsBack(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_rollback",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"事务回滚测试",
	)
	repository := NewAgentRunRepository(pool)

	result, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      "rollback_" + conversation.ID,
			UserContent:    "   ",
		},
	)
	if err == nil {
		t.Fatal("空白用户消息应被数据库拒绝")
	}
	if result != nil {
		t.Fatal("事务失败时不应返回成功结果")
	}

	storedConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(storedConversation, conversation) {
		t.Fatal("事务失败后，会话序号、版本和更新时间都应保持不变")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		0,
		0,
	)
}

func TestAgentRunRepository_CreatePending_ConcurrentRequests(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_concurrent",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"并发提问测试",
	)
	repository := NewAgentRunRepository(pool)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	requestIDs := []string{
		"concurrent_a_" + conversation.ID,
		"concurrent_b_" + conversation.ID,
	}

	results := make(chan *AgentRunTurn, 2)
	errs := make(chan error, 2)
	start := make(chan struct{})

	for _, requestID := range requestIDs {
		go func(requestID string) {
			<-start

			result, err := repository.CreatePending(
				ctx,
				CreatePendingAgentRunInput{
					ConversationID: conversation.ID,
					UserID:         userID,
					RequestID:      requestID,
					UserContent:    "问题：" + requestID,
				},
			)

			results <- result
			errs <- err
		}(requestID)
	}

	close(start)

	received := []*AgentRunTurn{
		<-results,
		<-results,
	}
	receivedErrors := []error{
		<-errs,
		<-errs,
	}

	successCount := 0
	conflictCount := 0
	firstSequences := make(map[int64]bool)

	for _, result := range received {
		if result != nil {
			successCount++

			if result.AssistantMessage.SequenceNumber !=
				result.UserMessage.SequenceNumber+1 {
				t.Fatal("一次提问的两条消息序号必须连续")
			}

			firstSequences[result.UserMessage.SequenceNumber] = true
		}
	}

	for _, err := range receivedErrors {
		switch {
		case err == nil:
		case errors.Is(err, ErrAgentRunActiveConflict):
			conflictCount++
		default:
			t.Fatalf(
				"并发提问出现非预期错误：%v",
				err,
			)
		}
	}

	if successCount != 1 ||
		conflictCount != 1 {
		t.Fatalf(
			"预期一个成功、一个活跃冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	if !firstSequences[1] ||
		len(firstSequences) != 1 {
		t.Fatalf(
			"活跃冲突请求不应分配消息序号：%v",
			firstSequences,
		)
	}

	storedConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if storedConversation.NextMessageSequence != 3 ||
		storedConversation.Version != conversation.Version+1 {
		t.Fatal("活跃冲突请求不应推进会话序号和版本")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		2,
		1,
	)
}

func TestAgentRunRepository_CreatePending_ConcurrentRetry(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"run_retry",
	)
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"并发重试测试",
	)
	repository := NewAgentRunRepository(pool)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	input := CreatePendingAgentRunInput{
		ConversationID: conversation.ID,
		UserID:         userID,
		RequestID:      "retry_" + conversation.ID,
		UserContent:    "同一个请求只应创建一次。",
	}

	results := make(chan *AgentRunTurn, 2)
	errs := make(chan error, 2)
	start := make(chan struct{})

	for range 2 {
		go func() {
			<-start

			result, err := repository.CreatePending(
				ctx,
				input,
			)

			results <- result
			errs <- err
		}()
	}

	close(start)

	first := <-results
	second := <-results
	firstErr := <-errs
	secondErr := <-errs

	if firstErr != nil || secondErr != nil {
		t.Fatalf(
			"并发幂等重试不应失败：%v，%v",
			firstErr,
			secondErr,
		)
	}

	if first == nil ||
		second == nil ||
		!reflect.DeepEqual(first, second) {
		t.Fatal("并发幂等重试应返回同一次运行结果")
	}

	storedConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if storedConversation.NextMessageSequence != 3 ||
		storedConversation.Version != conversation.Version+1 {
		t.Fatal("并发幂等重试只能推进一次序号和版本")
	}

	requireAgentRunRepositoryCounts(
		t,
		pool,
		conversation.ID,
		2,
		1,
	)
}

func TestAgentRunRepository_ListMessagesByConversation(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_history")
	otherUserID := createConversationRepositoryUser(t, pool, "run_history_other")
	conversationRepository := NewConversationRepository(pool)
	conversation := createConversationRepositoryRecord(
		t,
		conversationRepository,
		userID,
		"消息历史测试",
	)
	repository := NewAgentRunRepository(pool)

	for index, content := range []string{
		"第一个问题",
		"第二个问题",
		"第三个问题",
	} {
		created, err := repository.CreatePending(
			context.Background(),
			CreatePendingAgentRunInput{
				ConversationID: conversation.ID,
				UserID:         userID,
				RequestID:      conversation.ID + string(rune('a'+index)),
				UserContent:    content,
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		started, err := repository.Start(
			context.Background(),
			created.Run.ID,
			created.Run.Version,
			created.Run.CreatedAt.Add(time.Second),
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = repository.Complete(
			context.Background(),
			CompleteAgentRunInput{
				RunID:           started.ID,
				ExpectedVersion: started.Version,
				Content:         "回答：" + content,
				FinishedAt:      started.StartedAt.Add(time.Second),
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	firstPage, err := repository.ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		userID,
		4,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	if firstPage.Total != 6 ||
		len(firstPage.Items) != 4 {
		t.Fatal("消息第一页数量或总数不正确")
	}

	wantFirstSequences := []int64{3, 4, 5, 6}

	for index, expected := range wantFirstSequences {
		if firstPage.Items[index].Message.SequenceNumber != expected {
			t.Fatalf(
				"第一页第 %d 条消息序号错误：%d",
				index+1,
				firstPage.Items[index].Message.SequenceNumber,
			)
		}
	}

	// 纯文字历史不返回图片与分析，旧响应形状逐字段保持兼容。
	for index := range firstPage.Items {
		if len(firstPage.Items[index].Images) != 0 ||
			firstPage.Items[index].VisionAnalysis != nil {
			t.Fatal("纯文字消息不应携带图片或视觉分析")
		}
	}

	secondPage, err := repository.ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		userID,
		4,
		4,
	)
	if err != nil {
		t.Fatal(err)
	}

	if secondPage.Total != 6 ||
		len(secondPage.Items) != 2 ||
		secondPage.Items[0].Message.SequenceNumber != 1 ||
		secondPage.Items[1].Message.SequenceNumber != 2 {
		t.Fatal("消息第二页结果不正确")
	}

	beyond, err := repository.ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		userID,
		4,
		20,
	)
	if err != nil {
		t.Fatal(err)
	}

	if beyond.Items == nil ||
		beyond.Total != 6 ||
		len(beyond.Items) != 0 {
		t.Fatal("超出总数的消息分页结果不正确")
	}

	unauthorized, err := repository.ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		otherUserID,
		4,
		0,
	)
	if !errors.Is(err, ErrConversationNotFound) ||
		unauthorized != nil {
		t.Fatal("其他用户不应读取该会话历史")
	}

	currentConversation, err := conversationRepository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = conversationRepository.SoftDelete(
		context.Background(),
		conversation.ID,
		userID,
		currentConversation.Version,
	)
	if err != nil {
		t.Fatal(err)
	}

	deleted, err := repository.ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		userID,
		4,
		0,
	)
	if !errors.Is(err, ErrConversationNotFound) ||
		deleted != nil {
		t.Fatal("已删除会话不应再返回消息历史")
	}
}

func TestAgentRunRepository_ListMessagesByConversation_Empty(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_history_empty")
	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(pool),
		userID,
		"空消息历史",
	)

	page, err := NewAgentRunRepository(pool).ListMessagesByConversation(
		context.Background(),
		conversation.ID,
		userID,
		20,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	if page == nil ||
		page.Items == nil ||
		page.Total != 0 ||
		len(page.Items) != 0 {
		t.Fatal("空历史应返回总数为零的非 nil 空切片")
	}
}

func TestAgentRunRepository_StartAndComplete(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_complete")
	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(pool),
		userID,
		"完成运行测试",
	)
	repository := NewAgentRunRepository(pool)

	created, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      "complete_" + conversation.ID,
			UserContent:    "解释时间复杂度。",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	startedAt := created.Run.CreatedAt.Add(time.Second)

	running, err := repository.Start(
		context.Background(),
		created.Run.ID,
		created.Run.Version,
		startedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if running.Status != model.AgentRunStatusRunning ||
		running.StartedAt == nil ||
		!running.StartedAt.Equal(startedAt) ||
		running.Version != created.Run.Version+1 {
		t.Fatal("运行没有正确进入 running 状态")
	}

	answer := "二分查找的时间复杂度是 O(log n)。"
	finishedAt := startedAt.Add(time.Second)

	completed, err := repository.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           running.ID,
			ExpectedVersion: running.Version,
			Content:         answer,
			FinishedAt:      finishedAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if completed.Status != model.AgentRunStatusCompleted ||
		completed.FinishedAt == nil ||
		!completed.FinishedAt.Equal(finishedAt) ||
		completed.Version != running.Version+1 ||
		completed.ErrorCode != nil ||
		completed.ErrorMessage != nil {
		t.Fatal("运行完成状态不正确")
	}

	stored, err := repository.GetByRequestID(
		context.Background(),
		created.Run.RequestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if stored.AssistantMessage.Status != model.MessageStatusCompleted ||
		stored.AssistantMessage.Content != answer ||
		stored.AssistantMessage.Version !=
			created.AssistantMessage.Version+1 {
		t.Fatal("AI 回答没有与运行终态一起保存")
	}

	again, err := repository.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           completed.ID,
			ExpectedVersion: completed.Version,
			Content:         "不应覆盖已有回答",
			FinishedAt:      finishedAt.Add(time.Second),
		},
	)
	if !errors.Is(err, ErrAgentRunStateConflict) ||
		again != nil {
		t.Fatal("终态运行不应再次完成")
	}

	restarted, err := repository.Start(
		context.Background(),
		completed.ID,
		completed.Version,
		finishedAt.Add(time.Second),
	)
	if !errors.Is(err, ErrAgentRunStateConflict) ||
		restarted != nil {
		t.Fatal("终态运行不应重新开始")
	}
}

func TestAgentRunRepository_Complete_RollsBack(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_complete_rollback")
	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(pool),
		userID,
		"完成事务回滚测试",
	)
	repository := NewAgentRunRepository(pool)

	created, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      "complete_rollback_" + conversation.ID,
			UserContent:    "生成一个回答。",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	startedAt := created.Run.CreatedAt.Add(time.Second)

	running, err := repository.Start(
		context.Background(),
		created.Run.ID,
		created.Run.Version,
		startedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := repository.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           running.ID,
			ExpectedVersion: running.Version,
			Content:         "   ",
			FinishedAt:      startedAt.Add(time.Second),
		},
	)
	if err == nil || result != nil {
		t.Fatal("空白回答应被数据库拒绝")
	}

	stored, err := repository.GetByRequestID(
		context.Background(),
		created.Run.RequestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored.Run, *running) {
		t.Fatal("回答保存失败后，运行状态不应变化")
	}

	if stored.AssistantMessage.Status != model.MessageStatusPending ||
		stored.AssistantMessage.Content != "" ||
		stored.AssistantMessage.Version != created.AssistantMessage.Version {
		t.Fatal("回答保存失败后，AI 消息应完整回滚")
	}
}

func TestAgentRunRepository_FailAndCancel(t *testing.T) {
	tests := []struct {
		name       string
		startFirst bool
		fail       bool
	}{
		{
			name: "fail_pending",
			fail: true,
		},
		{
			name:       "fail_running",
			startFirst: true,
			fail:       true,
		},
		{
			name: "cancel_pending",
		},
		{
			name:       "cancel_running",
			startFirst: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := setupTestDB(t)
			userID := createConversationRepositoryUser(
				t,
				pool,
				"run_"+test.name,
			)
			conversation := createConversationRepositoryRecord(
				t,
				NewConversationRepository(pool),
				userID,
				"失败取消测试",
			)
			repository := NewAgentRunRepository(pool)

			created, err := repository.CreatePending(
				context.Background(),
				CreatePendingAgentRunInput{
					ConversationID: conversation.ID,
					UserID:         userID,
					RequestID:      test.name + "_" + conversation.ID,
					UserContent:    "等待生成回答。",
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			currentRun := &created.Run
			startedAt := created.Run.CreatedAt.Add(time.Second)

			if test.startFirst {
				currentRun, err = repository.Start(
					context.Background(),
					currentRun.ID,
					currentRun.Version,
					startedAt,
				)
				if err != nil {
					t.Fatal(err)
				}
			}

			finishedAt := created.Run.CreatedAt.Add(2 * time.Second)
			var finished *model.AgentRun

			if test.fail {
				finished, err = repository.Fail(
					context.Background(),
					FailAgentRunInput{
						RunID:           currentRun.ID,
						ExpectedVersion: currentRun.Version,
						FinishedAt:      finishedAt,
						ErrorCode:       "MODEL_ERROR",
						ErrorMessage:    "模型调用失败",
					},
				)
			} else {
				finished, err = repository.Cancel(
					context.Background(),
					CancelAgentRunInput{
						RunID:           currentRun.ID,
						ExpectedVersion: currentRun.Version,
						FinishedAt:      finishedAt,
					},
				)
			}
			if err != nil {
				t.Fatal(err)
			}

			if finished.Version != currentRun.Version+1 ||
				finished.FinishedAt == nil ||
				!finished.FinishedAt.Equal(finishedAt) {
				t.Fatal("终态版本或结束时间不正确")
			}

			if test.fail {
				if finished.Status != model.AgentRunStatusFailed ||
					finished.StartedAt == nil ||
					finished.ErrorCode == nil ||
					*finished.ErrorCode != "MODEL_ERROR" ||
					finished.ErrorMessage == nil ||
					*finished.ErrorMessage != "模型调用失败" {
					t.Fatal("失败运行字段不正确")
				}

				if !test.startFirst &&
					!finished.StartedAt.Equal(finishedAt) {
					t.Fatal("等待中失败时应以结束时间补充开始时间")
				}
			} else {
				if finished.Status != model.AgentRunStatusCancelled ||
					finished.ErrorCode != nil ||
					finished.ErrorMessage != nil {
					t.Fatal("取消运行字段不正确")
				}

				if test.startFirst {
					if finished.StartedAt == nil ||
						!finished.StartedAt.Equal(startedAt) {
						t.Fatal("运行中取消应保留原开始时间")
					}
				} else if finished.StartedAt != nil {
					t.Fatal("等待中取消不应伪造开始时间")
				}
			}

			stored, err := repository.GetByRequestID(
				context.Background(),
				created.Run.RequestID,
			)
			if err != nil {
				t.Fatal(err)
			}

			if stored.AssistantMessage.Status != model.MessageStatusFailed {
				t.Fatal("失败或取消后，等待中的 AI 消息应进入失败状态")
			}
		})
	}
}

func TestAgentRunRepository_FinalStateConcurrent(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(t, pool, "run_final_race")
	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(pool),
		userID,
		"终态竞争测试",
	)
	repository := NewAgentRunRepository(pool)

	created, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversation.ID,
			UserID:         userID,
			RequestID:      "final_race_" + conversation.ID,
			UserContent:    "并发完成测试。",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	startedAt := created.Run.CreatedAt.Add(time.Second)

	running, err := repository.Start(
		context.Background(),
		created.Run.ID,
		created.Run.Version,
		startedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type finishResult struct {
		run *model.AgentRun
		err error
	}

	results := make(chan finishResult, 2)
	start := make(chan struct{})
	finishedAt := startedAt.Add(time.Second)

	go func() {
		<-start

		run, err := repository.Complete(
			ctx,
			CompleteAgentRunInput{
				RunID:           running.ID,
				ExpectedVersion: running.Version,
				Content:         "成功生成的回答",
				FinishedAt:      finishedAt,
			},
		)

		results <- finishResult{
			run: run,
			err: err,
		}
	}()

	go func() {
		<-start

		run, err := repository.Fail(
			ctx,
			FailAgentRunInput{
				RunID:           running.ID,
				ExpectedVersion: running.Version,
				FinishedAt:      finishedAt,
				ErrorCode:       "MODEL_ERROR",
				ErrorMessage:    "并发失败结果",
			},
		)

		results <- finishResult{
			run: run,
			err: err,
		}
	}()

	close(start)

	received := []finishResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0

	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++

			if result.run == nil {
				t.Fatal("成功终态请求不应返回空结果")
			}

		case errors.Is(result.err, ErrAgentRunStateConflict):
			conflictCount++

			if result.run != nil {
				t.Fatal("冲突请求不应返回运行记录")
			}

		default:
			t.Fatalf(
				"出现非预期终态竞争错误：%v",
				result.err,
			)
		}
	}

	if successCount != 1 ||
		conflictCount != 1 {
		t.Fatalf(
			"预期一个成功、一个冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	stored, err := repository.GetByRequestID(
		context.Background(),
		created.Run.RequestID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if stored.Run.Version != running.Version+1 {
		t.Fatal("终态竞争只能使版本增加一次")
	}

	switch stored.Run.Status {
	case model.AgentRunStatusCompleted:
		if stored.AssistantMessage.Status != model.MessageStatusCompleted ||
			stored.AssistantMessage.Content != "成功生成的回答" {
			t.Fatal("完成状态与 AI 消息不一致")
		}

	case model.AgentRunStatusFailed:
		if stored.AssistantMessage.Status != model.MessageStatusFailed ||
			stored.Run.ErrorCode == nil ||
			*stored.Run.ErrorCode != "MODEL_ERROR" {
			t.Fatal("失败状态与 AI 消息不一致")
		}

	default:
		t.Fatalf(
			"并发结束后出现非法状态：%s",
			stored.Run.Status,
		)
	}
}

func TestAgentRunRepository_GetNextMainRecentContextSnapshot(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	runRepository := NewAgentRunRepository(pool)
	baseTime := time.Now().UTC().Add(time.Minute)
	for index := 1; index <= 3; index++ {
		turn, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
			ConversationID: fixture.conversationID,
			UserID:         fixture.userID,
			RequestID:      fmt.Sprintf("snapshot-main-%s-%d", fixture.conversationID, index),
			UserContent:    fmt.Sprintf("问题 %d", index),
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
			Content: fmt.Sprintf("回答 %d", index), FinishedAt: startedAt.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}

	snapshot, err := runRepository.GetNextMainRecentContextSnapshot(
		context.Background(), fixture.userID, fixture.conversationID, 2,
	)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.HasActiveRun || len(snapshot.Value.History) != 2 ||
		snapshot.Value.History[0].UserMessage.Content != "问题 2" ||
		snapshot.Value.History[1].AssistantMessage.Content != "回答 3" {
		t.Fatalf("主线快照应只包含最新两轮且保持正序：%+v", snapshot)
	}
	var version int
	var nextSequence int64
	if err := pool.QueryRow(context.Background(), `
		SELECT version, next_message_sequence
		FROM conversations WHERE id = $1::uuid
	`, fixture.conversationID).Scan(&version, &nextSequence); err != nil {
		t.Fatal(err)
	}
	if snapshot.DataVersion != int64(version+1) || snapshot.Boundary != nextSequence {
		t.Fatalf("预热键应面向下一轮会话版本和消息边界：snapshot=%+v version=%d next=%d", snapshot, version, nextSequence)
	}

	if _, err := runRepository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: fixture.conversationID,
		UserID:         fixture.userID,
		RequestID:      "snapshot-main-active-" + fixture.conversationID,
		UserContent:    "活跃请求",
	}); err != nil {
		t.Fatal(err)
	}
	activeSnapshot, err := runRepository.GetNextMainRecentContextSnapshot(
		context.Background(), fixture.userID, fixture.conversationID, 2,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !activeSnapshot.HasActiveRun || len(activeSnapshot.Value.History) != 0 {
		t.Fatalf("存在活跃主回答时必须跳过缓存预热：%+v", activeSnapshot)
	}
}

// requireAgentRunRepositoryCounts 检查会话中的消息和运行记录数量。
func requireAgentRunRepositoryCounts(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	expectedMessages int,
	expectedRuns int,
) {
	t.Helper()

	var messageCount int
	var runCount int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			(
				SELECT COUNT(*)
				FROM messages
				WHERE conversation_id = $1
			),
			(
				SELECT COUNT(*)
				FROM agent_runs
				WHERE conversation_id = $1
			)
		`,
		conversationID,
	).Scan(
		&messageCount,
		&runCount,
	)
	if err != nil {
		t.Fatal(err)
	}

	if messageCount != expectedMessages ||
		runCount != expectedRuns {
		t.Fatalf(
			"预期消息 %d 条、运行记录 %d 条，实际为 %d 条、%d 条",
			expectedMessages,
			expectedRuns,
			messageCount,
			runCount,
		)
	}
}

// 复习运行（任务 10）的库内契约。
//
// 四种 mode 共用同一个扫描器，所以这里既验证复习模式的两个引用列，也回归
// main/side 不会读到复习引用。复习运行由复习聚合事务写入并收尾（任务 11），
// 测试直接写库推进状态：主线 finishAgentRun 要求运行挂着助手消息，而冻结
// 文档第 15 节规定复习运行的消息外键必须为空。
const (
	// reviewRunSessionActiveIndex 保证同一场复习同一时刻只有一个活跃运行。
	reviewRunSessionActiveIndex = "idx_agent_runs_review_session_active_unique"

	// reviewRunItemEvaluateActiveIndex 保证同一道题只有一个活跃评价运行。
	reviewRunItemEvaluateActiveIndex = "idx_agent_runs_review_item_evaluate_active_unique"

	// reviewRunConversationModeActiveIndex 是主线与旁路已有的按会话和模式的活跃唯一索引。
	reviewRunConversationModeActiveIndex = "idx_agent_runs_conversation_mode_active_unique"

	// reviewRunRetryParentIndex 保证一次失败只产生一个重试子运行。
	reviewRunRetryParentIndex = "idx_agent_runs_retry_parent_unique"

	// reviewAgentRunMigrationPath 是复习运行迁移，升降级测试直接执行它的 Down/Up。
	reviewAgentRunMigrationPath = "../../migrations/20260916000000_extend_review_agent_runs.sql"

	// reviewAgentRunReviewColumnCount 是复习运行迁移新增的引用列数量。
	reviewAgentRunReviewColumnCount = 2
)

// reviewAgentRunObjectNames 是复习运行迁移引入的约束和索引名。
//
// Up 之后必须全部存在、Down 之后必须全部消失：三个新约束加两个部分唯一索引。
var reviewAgentRunObjectNames = []string{
	"agent_runs_review_memory_search_mode_check",
	"agent_runs_review_session_id_fkey",
	"agent_runs_review_item_id_fkey",
	reviewRunSessionActiveIndex,
	reviewRunItemEvaluateActiveIndex,
}

// reviewAgentRunQueryer 覆盖连接池和事务，让迁移测试能在事务里写运行。
type reviewAgentRunQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// reviewAgentRunFixture 是一场可写入复习运行的复习。
type reviewAgentRunFixture struct {
	userID string

	conversationID string

	sessionID string

	itemID string
}

// createReviewAgentRunFixture 创建复习会话和它的第一道题目。
func createReviewAgentRunFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) reviewAgentRunFixture {
	t.Helper()

	base := createReviewSessionSchemaFixture(t, pool)
	now := time.Now().UTC().Truncate(time.Millisecond)

	sessionID := insertReviewSessionRow(
		t,
		pool,
		base.userID,
		base.planID,
		base.conversationID,
		reviewSessionSchemaRow(now, model.ReviewPlanStageNeedsConsolidation),
	)

	return reviewAgentRunFixture{
		userID:         base.userID,
		conversationID: base.conversationID,
		sessionID:      sessionID,
		itemID: insertReviewItemRow(
			t,
			pool,
			sessionID,
			reviewItemSchemaRow(now),
		),
	}
}

// addReviewAgentRunItem 给复习会话追加一道题并返回编号。
func addReviewAgentRunItem(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
	ordinal int,
) string {
	t.Helper()

	row := reviewItemSchemaRow(time.Now().UTC().Truncate(time.Millisecond))
	row.ordinal = ordinal

	return insertReviewItemRow(t, pool, sessionID, row)
}

// reviewAgentRunRow 描述一次直接写入 agent_runs 的参数。
//
// 空字符串表示 SQL NULL，便于覆盖各种引用组合。
type reviewAgentRunRow struct {
	conversationID string

	requestID string

	mode string

	memorySearchMode string

	sideInteractionID string

	reviewSessionID string

	reviewItemID string

	retryOfRunID string

	userMessageID string

	assistantMessageID string

	status string
}

// reviewAgentRunSchemaRow 返回一条满足复习约束的生成运行写入参数。
func reviewAgentRunSchemaRow(
	fixture reviewAgentRunFixture,
	requestID string,
) reviewAgentRunRow {
	return reviewAgentRunRow{
		conversationID:   fixture.conversationID,
		requestID:        requestID,
		mode:             model.AgentRunModeReviewGenerate,
		memorySearchMode: model.AgentRunMemorySearchModeOff,
		reviewSessionID:  fixture.sessionID,
		reviewItemID:     fixture.itemID,
		status:           model.AgentRunStatusPending,
	}
}

// reviewAgentRunInsertStatement 生成显式列出引用列的插入语句。
func reviewAgentRunInsertStatement(
	row reviewAgentRunRow,
) (string, []any) {
	const statement = `
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			mode,
			memory_search_mode,
			side_interaction_id,
			review_session_id,
			review_item_id,
			retry_of_run_id,
			user_message_id,
			assistant_message_id,
			status
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			$4,
			$5::uuid,
			$6::uuid,
			$7::uuid,
			$8::uuid,
			$9::uuid,
			$10::uuid,
			$11
		)`

	args := []any{
		reviewAgentRunUUIDOrNil(row.conversationID),
		row.requestID,
		row.mode,
		row.memorySearchMode,
		reviewAgentRunUUIDOrNil(row.sideInteractionID),
		reviewAgentRunUUIDOrNil(row.reviewSessionID),
		reviewAgentRunUUIDOrNil(row.reviewItemID),
		reviewAgentRunUUIDOrNil(row.retryOfRunID),
		reviewAgentRunUUIDOrNil(row.userMessageID),
		reviewAgentRunUUIDOrNil(row.assistantMessageID),
		row.status,
	}

	return statement, args
}

// reviewAgentRunUUIDOrNil 把空字符串转成 SQL NULL。
func reviewAgentRunUUIDOrNil(value string) any {
	if value == "" {
		return nil
	}

	return value
}

// insertReviewAgentRunRow 直接写入一条复习运行并返回编号。
func insertReviewAgentRunRow(
	t *testing.T,
	pool *pgxpool.Pool,
	row reviewAgentRunRow,
) string {
	t.Helper()

	return insertReviewAgentRunRowWithQueryer(
		t,
		context.Background(),
		pool,
		row,
	)
}

// insertReviewAgentRunRowWithQueryer 在指定连接或事务里写入复习运行。
func insertReviewAgentRunRowWithQueryer(
	t *testing.T,
	ctx context.Context,
	queryer reviewAgentRunQueryer,
	row reviewAgentRunRow,
) string {
	t.Helper()

	var runID string

	statement, args := reviewAgentRunInsertStatement(row)

	if err := queryer.QueryRow(
		ctx,
		statement+"\nRETURNING id::text",
		args...,
	).Scan(&runID); err != nil {
		t.Fatalf("写入复习运行失败：%v", err)
	}

	return runID
}

// insertReviewAgentRunError 写入一条复习运行并返回数据库错误。
func insertReviewAgentRunError(
	pool *pgxpool.Pool,
	row reviewAgentRunRow,
) error {
	statement, args := reviewAgentRunInsertStatement(row)

	_, err := pool.Exec(
		context.Background(),
		statement,
		args...,
	)

	return err
}

// setReviewAgentRunStatus 直接推进复习运行状态，并按状态机补齐时间戳。
func setReviewAgentRunStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
	status string,
) {
	t.Helper()

	const statement = `
		UPDATE agent_runs
		SET
			status = $2,
			started_at = CASE
				WHEN $2 IN ('running', 'completed', 'failed')
					THEN COALESCE(started_at, NOW())
				ELSE NULL
			END,
			finished_at = CASE
				WHEN $2 IN ('completed', 'failed', 'cancelled') THEN NOW()
				ELSE NULL
			END,
			error_code = CASE
				WHEN $2 = 'failed' THEN 'review_run_failed'
				ELSE NULL
			END,
			error_message = CASE
				WHEN $2 = 'failed' THEN '复习运行失败'
				ELSE NULL
			END,
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
	`

	if _, err := pool.Exec(
		context.Background(),
		statement,
		runID,
		status,
	); err != nil {
		t.Fatalf("推进复习运行状态失败：%v", err)
	}
}

// reviewAgentRunState 是复习运行引用与终态字段的库内快照。
type reviewAgentRunState struct {
	status string

	errorCode *string

	retryOfRunID *string

	reviewSessionID *string

	reviewItemID *string

	sideInteractionID *string

	userMessageID *string

	assistantMessageID *string
}

// readReviewAgentRunState 读取复习运行的引用与终态字段。
func readReviewAgentRunState(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
) reviewAgentRunState {
	t.Helper()

	var state reviewAgentRunState

	if err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			status,
			error_code,
			retry_of_run_id::text,
			review_session_id::text,
			review_item_id::text,
			side_interaction_id::text,
			user_message_id::text,
			assistant_message_id::text
		FROM agent_runs
		WHERE id = $1::uuid
		`,
		runID,
	).Scan(
		&state.status,
		&state.errorCode,
		&state.retryOfRunID,
		&state.reviewSessionID,
		&state.reviewItemID,
		&state.sideInteractionID,
		&state.userMessageID,
		&state.assistantMessageID,
	); err != nil {
		t.Fatalf("读取复习运行失败：%v", err)
	}

	return state
}

// assertReviewAgentRunIndexConflict 断言写入被活跃唯一索引拦下。
//
// 同一条插入可能同时违反多个部分唯一索引，Postgres 报告哪一个并不做保证，
// 因此只要求落在预期集合内的任意一个索引上。
func assertReviewAgentRunIndexConflict(
	t *testing.T,
	err error,
	allowed ...string,
) {
	t.Helper()

	if err == nil {
		t.Fatal("预期唯一索引冲突，但写入成功")
	}

	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		t.Fatalf("预期 PostgreSQL 约束错误，实际为：%v", err)
	}

	if postgresError.Code != "23505" {
		t.Fatalf(
			"预期错误码 23505，实际为 %s：%v",
			postgresError.Code,
			err,
		)
	}

	for _, index := range allowed {
		if postgresError.ConstraintName == index {
			return
		}
	}

	t.Fatalf(
		"预期冲突索引为 %v，实际为 %s",
		allowed,
		postgresError.ConstraintName,
	)
}

// requireIndexDefinition 断言索引定义包含全部关键片段。
func requireIndexDefinition(
	t *testing.T,
	pool *pgxpool.Pool,
	indexName string,
	fragments []string,
) {
	t.Helper()

	var definition string

	if err := pool.QueryRow(
		context.Background(),
		`
		SELECT indexdef
		FROM pg_indexes
		WHERE schemaname = current_schema()
			AND indexname = $1
		`,
		indexName,
	).Scan(&definition); err != nil {
		t.Fatalf("读取索引 %s 定义失败：%v", indexName, err)
	}

	for _, fragment := range fragments {
		if !strings.Contains(definition, fragment) {
			t.Fatalf(
				"索引 %s 定义缺少 %q：%s",
				indexName,
				fragment,
				definition,
			)
		}
	}
}

// TestAgentRunRepository_ReviewModesScanning 验证四种 mode 都能被同一个
// 扫描器读回，复习运行带引用且没有主线消息，main/side 不会读到复习引用。
func TestAgentRunRepository_ReviewModesScanning(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()
	repository := NewAgentRunRepository(pool)

	t.Run("主线运行不带复习引用", func(t *testing.T) {
		userID := createConversationRepositoryUser(t, pool, "run_scan_main")
		conversation := createConversationRepositoryRecord(
			t,
			NewConversationRepository(pool),
			userID,
			"复习运行主线回归",
		)

		created, err := repository.CreatePending(
			ctx,
			CreatePendingAgentRunInput{
				ConversationID:   conversation.ID,
				UserID:           userID,
				RequestID:        "review_scan_main_" + conversation.ID,
				UserContent:      "主线回归问题",
				MemorySearchMode: model.AgentRunMemorySearchModeAuto,
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		turn, err := repository.GetByRequestID(ctx, created.Run.RequestID)
		if err != nil {
			t.Fatal(err)
		}

		if turn.Run.Mode != model.AgentRunModeMain ||
			turn.Run.ReviewSessionID != nil ||
			turn.Run.ReviewItemID != nil {
			t.Fatalf("主线运行读到了复习引用：%+v", turn.Run)
		}

		if turn.UserMessage.ID != created.UserMessage.ID ||
			turn.AssistantMessage.ID != created.AssistantMessage.ID {
			t.Fatalf("主线运行没有一起返回两条主线消息：%+v", turn)
		}

		mode, err := repository.GetMode(
			ctx,
			userID,
			created.Run.RequestID,
		)
		if err != nil {
			t.Fatal(err)
		}

		if mode != model.AgentRunModeMain {
			t.Fatalf("主线运行的 mode 应为 main，实际为 %s", mode)
		}
	})

	t.Run("旁路运行不带复习引用", func(t *testing.T) {
		userID, conversationID, anchorID := createSideRepositoryFixture(
			t,
			pool,
			"run_scan_side",
		)
		sideRepository := NewSideInteractionRepository(pool)

		thread, _, err := sideRepository.CreateOrGetThread(
			ctx,
			userID,
			conversationID,
			anchorID,
		)
		if err != nil {
			t.Fatal(err)
		}

		created, err := sideRepository.CreateInteraction(
			ctx,
			CreateSideInteractionInput{
				UserID:          userID,
				SideThreadID:    thread.ID,
				RequestID:       "review_scan_side_" + thread.ID,
				QuestionContent: "旁路回归问题",
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		turn, err := repository.GetByRequestID(ctx, created.Run.RequestID)
		if err != nil {
			t.Fatal(err)
		}

		if turn.Run.Mode != model.AgentRunModeSide ||
			turn.Run.SideInteractionID == nil ||
			turn.Run.ReviewSessionID != nil ||
			turn.Run.ReviewItemID != nil {
			t.Fatalf("旁路运行读到的引用不正确：%+v", turn.Run)
		}

		// 旁路运行按冻结设计不挂主线消息，外连接扫描必须给出零值而不是报错。
		if turn.UserMessage.ID != "" || turn.AssistantMessage.ID != "" {
			t.Fatalf("旁路运行不应返回主线消息：%+v", turn)
		}

		mode, err := repository.GetMode(
			ctx,
			userID,
			created.Run.RequestID,
		)
		if err != nil {
			t.Fatal(err)
		}

		if mode != model.AgentRunModeSide {
			t.Fatalf("旁路运行的 mode 应为 side，实际为 %s", mode)
		}

		started, err := sideRepository.StartSideInteraction(
			ctx,
			created.Run.ID,
			created.Run.Version,
			created.Run.CreatedAt.Add(time.Second),
		)
		if err != nil {
			t.Fatal(err)
		}

		if started.Status != model.AgentRunStatusRunning ||
			started.ReviewSessionID != nil ||
			started.ReviewItemID != nil {
			t.Fatalf("旁路运行启动后的引用不正确：%+v", started)
		}
	})

	t.Run("复习生成运行只关联会话和题目", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)
		requestID := "review_scan_generate_" + fixture.sessionID
		runID := insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(fixture, requestID),
		)

		turn, err := repository.GetByRequestID(ctx, requestID)
		if err != nil {
			t.Fatal(err)
		}

		if turn.Run.ID != runID ||
			turn.Run.Mode != model.AgentRunModeReviewGenerate ||
			turn.Run.MemorySearchMode != model.AgentRunMemorySearchModeOff ||
			turn.Run.ReviewSessionID == nil ||
			*turn.Run.ReviewSessionID != fixture.sessionID ||
			turn.Run.ReviewItemID == nil ||
			*turn.Run.ReviewItemID != fixture.itemID ||
			turn.Run.SideInteractionID != nil {
			t.Fatalf("复习生成运行的引用不正确：%+v", turn.Run)
		}

		if turn.UserMessage.ID != "" || turn.AssistantMessage.ID != "" {
			t.Fatalf("复习运行不应返回主线消息：%+v", turn)
		}

		mode, err := repository.GetMode(ctx, fixture.userID, requestID)
		if err != nil {
			t.Fatal(err)
		}

		if mode != model.AgentRunModeReviewGenerate {
			t.Fatalf(
				"复习生成运行的 mode 应为 review_generate，实际为 %s",
				mode,
			)
		}
	})

	t.Run("复习评价运行只关联会话和题目", func(t *testing.T) {
		// 独立夹具：生成和评价同时活跃会违反按复习会话的活跃唯一索引，
		// 这里只验证扫描结果。
		fixture := createReviewAgentRunFixture(t, pool)
		requestID := "review_scan_evaluate_" + fixture.sessionID

		row := reviewAgentRunSchemaRow(fixture, requestID)
		row.mode = model.AgentRunModeReviewEvaluate
		runID := insertReviewAgentRunRow(t, pool, row)

		turn, err := repository.GetByRequestID(ctx, requestID)
		if err != nil {
			t.Fatal(err)
		}

		if turn.Run.ID != runID ||
			turn.Run.Mode != model.AgentRunModeReviewEvaluate ||
			turn.Run.ReviewSessionID == nil ||
			*turn.Run.ReviewSessionID != fixture.sessionID ||
			turn.Run.ReviewItemID == nil ||
			*turn.Run.ReviewItemID != fixture.itemID {
			t.Fatalf("复习评价运行的引用不正确：%+v", turn.Run)
		}

		if turn.UserMessage.ID != "" || turn.AssistantMessage.ID != "" {
			t.Fatalf("复习运行不应返回主线消息：%+v", turn)
		}

		mode, err := repository.GetMode(ctx, fixture.userID, requestID)
		if err != nil {
			t.Fatal(err)
		}

		if mode != model.AgentRunModeReviewEvaluate {
			t.Fatalf(
				"复习评价运行的 mode 应为 review_evaluate，实际为 %s",
				mode,
			)
		}
	})
}

// TestAgentRunRepository_ReviewModeReferenceIntegrity 验证复习运行的引用
// 组合约束：会话和题目必须齐全，主线消息和旁路引用必须为空，检索固定关闭。
func TestAgentRunRepository_ReviewModeReferenceIntegrity(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()

	fixture := createReviewAgentRunFixture(t, pool)

	messageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"复习会话里的用户消息",
		model.MessageStatusCompleted,
	)

	sideUserID, sideConversationID, anchorID := createSideRepositoryFixture(
		t,
		pool,
		"run_ref_side",
	)
	sideRepository := NewSideInteractionRepository(pool)

	thread, _, err := sideRepository.CreateOrGetThread(
		ctx,
		sideUserID,
		sideConversationID,
		anchorID,
	)
	if err != nil {
		t.Fatal(err)
	}

	interaction, err := sideRepository.CreateInteraction(
		ctx,
		CreateSideInteractionInput{
			UserID:          sideUserID,
			SideThreadID:    thread.ID,
			RequestID:       "review_ref_side_" + thread.ID,
			QuestionContent: "引用完整性旁路问题",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	sideInteractionID := readReviewAgentRunState(
		t,
		pool,
		interaction.Run.ID,
	).sideInteractionID

	if sideInteractionID == nil {
		t.Fatal("旁路运行没有写入 side_interaction_id")
	}

	// 不存在的引用用全零 UUID 表示，能通过类型检查但查不到行。
	const missingUUID = "00000000-0000-0000-0000-000000000000"

	tests := []struct {
		name string

		mutate func(row *reviewAgentRunRow)

		code string

		constraint string
	}{
		{
			name: "生成运行缺少复习题目",
			mutate: func(row *reviewAgentRunRow) {
				row.reviewItemID = ""
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "评价运行缺少复习会话",
			mutate: func(row *reviewAgentRunRow) {
				row.mode = model.AgentRunModeReviewEvaluate
				row.reviewSessionID = ""
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "复习运行不能带主线用户消息",
			mutate: func(row *reviewAgentRunRow) {
				row.userMessageID = messageID
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "复习运行不能带主线助手消息",
			mutate: func(row *reviewAgentRunRow) {
				row.assistantMessageID = messageID
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "复习运行不能带旁路引用",
			mutate: func(row *reviewAgentRunRow) {
				row.sideInteractionID = *sideInteractionID
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "复习运行固定关闭检索",
			mutate: func(row *reviewAgentRunRow) {
				row.memorySearchMode = model.AgentRunMemorySearchModeAuto
			},
			code:       "23514",
			constraint: "agent_runs_review_memory_search_mode_check",
		},
		{
			name: "主线运行不能带复习引用",
			mutate: func(row *reviewAgentRunRow) {
				row.mode = model.AgentRunModeMain
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "旁路运行不能带复习引用",
			mutate: func(row *reviewAgentRunRow) {
				row.mode = model.AgentRunModeSide
				row.sideInteractionID = *sideInteractionID
			},
			code:       "23514",
			constraint: "agent_runs_mode_reference_check",
		},
		{
			name: "复习会话不存在时拒绝写入",
			mutate: func(row *reviewAgentRunRow) {
				row.reviewSessionID = missingUUID
			},
			code:       "23503",
			constraint: "agent_runs_review_session_id_fkey",
		},
		{
			name: "复习题目不存在时拒绝写入",
			mutate: func(row *reviewAgentRunRow) {
				row.reviewItemID = missingUUID
			},
			code:       "23503",
			constraint: "agent_runs_review_item_id_fkey",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			row := reviewAgentRunSchemaRow(
				fixture,
				"review_ref_"+test.name+"_"+fixture.sessionID,
			)
			test.mutate(&row)

			assertReviewSessionSchemaError(
				t,
				insertReviewAgentRunError(pool, row),
				test.code,
				test.constraint,
			)
		})
	}

	t.Run("复习运行的消息外键保持为空", func(t *testing.T) {
		row := reviewAgentRunSchemaRow(
			fixture,
			"review_ref_blank_messages_"+fixture.sessionID,
		)
		runID := insertReviewAgentRunRow(t, pool, row)

		state := readReviewAgentRunState(t, pool, runID)

		if state.userMessageID != nil ||
			state.assistantMessageID != nil ||
			state.sideInteractionID != nil {
			t.Fatalf("复习运行不应挂主线或旁路引用：%+v", state)
		}

		if state.reviewSessionID == nil ||
			*state.reviewSessionID != fixture.sessionID ||
			state.reviewItemID == nil ||
			*state.reviewItemID != fixture.itemID {
			t.Fatalf("复习运行的权威关联不完整：%+v", state)
		}
	})
}

// TestAgentRunRepository_ReviewActiveRunConcurrency 验证复习运行的活跃唯一
// 约束：同一场复习不能同时生成和评价，同一道题不能并行评价两次，终态释放
// 活跃位置。
func TestAgentRunRepository_ReviewActiveRunConcurrency(t *testing.T) {
	pool := setupTestDB(t)

	t.Run("同一场复习不能同时生成和评价", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)

		insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(
				fixture,
				"review_active_generate_"+fixture.sessionID,
			),
		)

		row := reviewAgentRunSchemaRow(
			fixture,
			"review_active_evaluate_"+fixture.sessionID,
		)
		row.mode = model.AgentRunModeReviewEvaluate
		row.reviewItemID = addReviewAgentRunItem(
			t,
			pool,
			fixture.sessionID,
			2,
		)

		// 生成和评价是两个不同的 mode，按 (conversation_id, mode) 的活跃唯一
		// 索引挡不住它们，只能由按复习会话的活跃唯一索引收口。
		assertReviewAgentRunIndexConflict(
			t,
			insertReviewAgentRunError(pool, row),
			reviewRunSessionActiveIndex,
		)
	})

	t.Run("同一道题不能并行评价两次", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)

		row := reviewAgentRunSchemaRow(
			fixture,
			"review_active_evaluate_first_"+fixture.sessionID,
		)
		row.mode = model.AgentRunModeReviewEvaluate
		insertReviewAgentRunRow(t, pool, row)

		duplicate := row
		duplicate.requestID = "review_active_evaluate_second_" + fixture.sessionID

		// 同题同场的两条活跃评价同时违反按会话、按会话和模式、按题目的三个
		// 活跃唯一索引，Postgres 报告哪一个不做保证：题目一定属于这场复习，
		// 按题目的索引因此永远轮不到单独触发，靠下面的定义断言钉住。
		assertReviewAgentRunIndexConflict(
			t,
			insertReviewAgentRunError(pool, duplicate),
			reviewRunSessionActiveIndex,
			reviewRunItemEvaluateActiveIndex,
			reviewRunConversationModeActiveIndex,
		)
	})

	// 按复习会话的活跃唯一索引已经覆盖了"同一道题不能并行评价两次"：
	// 一道题只属于一场复习，两条活跃评价必然同场。按题目的索引是更窄的
	// 兜底，行为上无法单独触发，因此在这里把它的谓词钉住。
	t.Run("评价活跃唯一索引只覆盖活跃的评价运行", func(t *testing.T) {
		requireIndexDefinition(
			t,
			pool,
			reviewRunSessionActiveIndex,
			[]string{
				"UNIQUE INDEX",
				"review_session_id",
				"review_session_id IS NOT NULL",
				"'pending'",
				"'running'",
			},
		)

		requireIndexDefinition(
			t,
			pool,
			reviewRunItemEvaluateActiveIndex,
			[]string{
				"UNIQUE INDEX",
				"review_item_id",
				"'review_evaluate'",
				"'pending'",
				"'running'",
			},
		)
	})

	t.Run("终态释放复习会话位置", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)
		failedID := insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(
				fixture,
				"review_active_failed_"+fixture.sessionID,
			),
		)

		setReviewAgentRunStatus(
			t,
			pool,
			failedID,
			model.AgentRunStatusFailed,
		)

		row := reviewAgentRunSchemaRow(
			fixture,
			"review_active_after_failure_"+fixture.sessionID,
		)
		row.mode = model.AgentRunModeReviewEvaluate
		row.retryOfRunID = failedID

		retryID := insertReviewAgentRunRow(t, pool, row)
		state := readReviewAgentRunState(t, pool, retryID)

		if state.retryOfRunID == nil || *state.retryOfRunID != failedID {
			t.Fatalf("终态运行没有释放活跃位置：%+v", state)
		}
	})

	t.Run("运行中的复习运行同样占用活跃位置", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)
		runningID := insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(
				fixture,
				"review_active_running_"+fixture.sessionID,
			),
		)

		setReviewAgentRunStatus(
			t,
			pool,
			runningID,
			model.AgentRunStatusRunning,
		)

		row := reviewAgentRunSchemaRow(
			fixture,
			"review_active_running_duplicate_"+fixture.sessionID,
		)
		row.reviewItemID = addReviewAgentRunItem(
			t,
			pool,
			fixture.sessionID,
			2,
		)

		// 两条同类复习运行同时违反按会话和按 (conversation_id, mode) 的活跃
		// 唯一索引，两个索引都算拦住。
		assertReviewAgentRunIndexConflict(
			t,
			insertReviewAgentRunError(pool, row),
			reviewRunSessionActiveIndex,
			reviewRunConversationModeActiveIndex,
		)
	})
}

// requireReviewAgentRunColumns 断言 agent_runs 上复习引用列的数量。
func requireReviewAgentRunColumns(
	t *testing.T,
	ctx context.Context,
	queryer reviewAgentRunQueryer,
	expected int,
) {
	t.Helper()

	var count int

	if err := queryer.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = current_schema()
			AND table_name = 'agent_runs'
			AND column_name IN ('review_session_id', 'review_item_id')
		`,
	).Scan(&count); err != nil {
		t.Fatalf("读取 agent_runs 复习引用列失败：%v", err)
	}

	if count != expected {
		t.Fatalf(
			"预期 agent_runs 有 %d 个复习引用列，实际为 %d 个",
			expected,
			count,
		)
	}
}

// requireReviewAgentRunObjects 断言复习运行迁移引入的约束和索引数量。
func requireReviewAgentRunObjects(
	t *testing.T,
	ctx context.Context,
	queryer reviewAgentRunQueryer,
	expected int,
) {
	t.Helper()

	var count int

	if err := queryer.QueryRow(
		ctx,
		`
		SELECT
			(
				SELECT COUNT(*)
				FROM information_schema.table_constraints
				WHERE table_schema = current_schema()
					AND constraint_name = ANY($1)
			)
			+
			(
				SELECT COUNT(*)
				FROM pg_indexes
				WHERE schemaname = current_schema()
					AND indexname = ANY($1)
			)
		`,
		reviewAgentRunObjectNames,
	).Scan(&count); err != nil {
		t.Fatalf("读取复习运行约束和索引失败：%v", err)
	}

	if count != expected {
		t.Fatalf(
			"预期复习运行约束和索引共 %d 个，实际为 %d 个",
			expected,
			count,
		)
	}
}

// TestAgentRunRepository_ReviewMigrationUpDownUp 验证复习运行迁移可以反复升降级。
//
// 与复习会话迁移不同，这条迁移只改 agent_runs，可以直接在真实 schema 上
// 执行 Down/Up；事务结束时整体回滚，数据库状态不变。
func TestAgentRunRepository_ReviewMigrationUpDownUp(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()
	fixture := createReviewAgentRunFixture(t, pool)

	up, down := readMigrationStatements(t, reviewAgentRunMigrationPath)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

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

	apply("Down", down)
	requireReviewAgentRunColumns(t, ctx, tx, 0)
	requireReviewAgentRunObjects(t, ctx, tx, 0)

	apply("首次 Up", up)
	requireReviewAgentRunColumns(t, ctx, tx, reviewAgentRunReviewColumnCount)
	requireReviewAgentRunObjects(
		t,
		ctx,
		tx,
		len(reviewAgentRunObjectNames),
	)

	// 重放出来的表必须可写：复习运行要能指向夹具里真实存在的会话和题目。
	insertReviewAgentRunRowWithQueryer(
		t,
		ctx,
		tx,
		reviewAgentRunSchemaRow(
			fixture,
			"review_migration_"+fixture.sessionID,
		),
	)

	apply("再次 Down", down)
	requireReviewAgentRunColumns(t, ctx, tx, 0)
	requireReviewAgentRunObjects(t, ctx, tx, 0)

	apply("再次 Up", up)
	requireReviewAgentRunColumns(t, ctx, tx, reviewAgentRunReviewColumnCount)
	requireReviewAgentRunObjects(
		t,
		ctx,
		tx,
		len(reviewAgentRunObjectNames),
	)
}

// TestAgentRunRepository_ReviewRunRetry 验证复习失败的审计保留与显式重试：
// 重试创建新运行、沿用会话和题目、不触发现有消息唯一索引，且只能有一个子运行。
func TestAgentRunRepository_ReviewRunRetry(t *testing.T) {
	pool := setupTestDB(t)
	ctx := context.Background()
	repository := NewAgentRunRepository(pool)

	t.Run("评价失败后重试不触发现有消息唯一索引", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)

		parentRow := reviewAgentRunSchemaRow(
			fixture,
			"review_retry_parent_"+fixture.sessionID,
		)
		parentRow.mode = model.AgentRunModeReviewEvaluate
		parentID := insertReviewAgentRunRow(t, pool, parentRow)

		setReviewAgentRunStatus(
			t,
			pool,
			parentID,
			model.AgentRunStatusFailed,
		)

		childRow := parentRow
		childRow.requestID = "review_retry_child_" + fixture.sessionID
		childRow.retryOfRunID = parentID
		childID := insertReviewAgentRunRow(t, pool, childRow)

		parentState := readReviewAgentRunState(t, pool, parentID)

		if parentState.status != model.AgentRunStatusFailed ||
			parentState.errorCode == nil {
			t.Fatalf("失败运行的审计记录被覆盖：%+v", parentState)
		}

		childState := readReviewAgentRunState(t, pool, childID)

		if childState.retryOfRunID == nil ||
			*childState.retryOfRunID != parentID ||
			childState.reviewSessionID == nil ||
			*childState.reviewSessionID != fixture.sessionID ||
			childState.reviewItemID == nil ||
			*childState.reviewItemID != fixture.itemID {
			t.Fatalf("重试子运行没有沿用会话和题目：%+v", childState)
		}

		// 两条复习运行的消息外键都为空，主线的两个消息唯一索引条件为
		// <列> IS NOT NULL，不参与判重，重试因此不会被旧消息挡下。
		if parentState.userMessageID != nil ||
			parentState.assistantMessageID != nil ||
			childState.userMessageID != nil ||
			childState.assistantMessageID != nil {
			t.Fatalf(
				"复习运行不应挂主线消息：父 %+v 子 %+v",
				parentState,
				childState,
			)
		}
	})

	t.Run("一次失败只能有一个重试子运行", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)

		parentRow := reviewAgentRunSchemaRow(
			fixture,
			"review_retry_unique_parent_"+fixture.sessionID,
		)
		parentID := insertReviewAgentRunRow(t, pool, parentRow)

		setReviewAgentRunStatus(
			t,
			pool,
			parentID,
			model.AgentRunStatusFailed,
		)

		firstRow := parentRow
		firstRow.requestID = "review_retry_unique_first_" + fixture.sessionID
		firstRow.retryOfRunID = parentID
		firstID := insertReviewAgentRunRow(t, pool, firstRow)

		// 先把第一个子运行推进到终态，否则第二条插入会先撞上按复习会话的
		// 活跃唯一索引，测不到按父运行的唯一约束。
		setReviewAgentRunStatus(
			t,
			pool,
			firstID,
			model.AgentRunStatusCompleted,
		)

		secondRow := parentRow
		secondRow.requestID = "review_retry_unique_second_" + fixture.sessionID
		secondRow.retryOfRunID = parentID

		assertReviewAgentRunIndexConflict(
			t,
			insertReviewAgentRunError(pool, secondRow),
			reviewRunRetryParentIndex,
		)
	})

	t.Run("主线重试入口不接受复习运行", func(t *testing.T) {
		fixture := createReviewAgentRunFixture(t, pool)

		parentRow := reviewAgentRunSchemaRow(
			fixture,
			"review_retry_main_entry_"+fixture.sessionID,
		)
		parentID := insertReviewAgentRunRow(t, pool, parentRow)

		setReviewAgentRunStatus(
			t,
			pool,
			parentID,
			model.AgentRunStatusFailed,
		)

		requestID := "review_retry_main_entry_child_" + fixture.sessionID

		result, err := repository.RetryMain(
			ctx,
			RetryMainAgentRunInput{
				UserID:          fixture.userID,
				ParentRequestID: parentRow.requestID,
				RequestID:       requestID,
			},
		)

		if !errors.Is(err, ErrAgentRunRetryNotAllowed) || result != nil {
			t.Fatalf(
				"复习运行不应走主线重试，实际结果=%+v 错误=%v",
				result,
				err,
			)
		}

		if _, err := repository.GetByRequestID(ctx, requestID); !errors.Is(
			err,
			ErrAgentRunNotFound,
		) {
			t.Fatalf("主线重试入口不应写入任何运行，实际错误=%v", err)
		}
	})
}

// ---------- 任务 6：主线消息图片绑定与重试 ----------

// runImageFixture 汇总任务 6 需要的连接池、图片夹具与运行仓储。
type runImageFixture struct {
	pool *pgxpool.Pool

	images aiImageRepoFixture

	runs *AgentRunRepository
}

// newRunImageFixture 建立任务 6 的连接池、图片夹具（含用户与会话）与运行仓储。
func newRunImageFixture(
	t *testing.T,
) runImageFixture {
	t.Helper()

	images := newAIImageRepoFixture(t)

	return runImageFixture{
		pool:   images.pool,
		images: images,
		runs:   NewAgentRunRepository(images.pool),
	}
}

// createRunImageConversation 给同一用户再建一个普通会话，用于互不干扰的多次提问。
//
// 同一会话同一模式同时只允许一个活跃运行，需要连续发起多次提问的用例必须换会话。
func createRunImageConversation(
	t *testing.T,
	fixture runImageFixture,
	title string,
) string {
	t.Helper()

	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(fixture.pool),
		fixture.images.userID,
		title,
	)

	// 夹具的用户清理依赖外键 RESTRICT 之外的会话先被删掉：本函数追加的会话
	// 必须自己登记清理，否则夹具收尾删用户时会失败。Cleanup 后进先出，这里
	// 登记的删除会排在夹具的用户清理之前。
	t.Cleanup(func() {
		_, err := fixture.pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE id = $1",
			conversation.ID,
		)
		if err != nil {
			t.Errorf("清理任务 6 追加会话失败：%s", describeAIImageSchemaError(err))
		}
	})

	return conversation.ID
}

// rewriteRunImageID 在图片尚未被任何消息绑定时改写主键，用于把排序断言固定下来。
//
// ai_images 没有触发器；引用它的外键只有 message_images（NO ACTION 更新检查只约束
// 被引用行），因此未绑定前改写主键安全，绑定后会被数据库直接拒绝。
func rewriteRunImageID(
	t *testing.T,
	pool *pgxpool.Pool,
	from string,
	to string,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		"UPDATE ai_images SET id = $2::uuid WHERE id = $1::uuid",
		from,
		to,
	)
	requireAIImageRepoNoError(t, err, "改写图片编号")
}

// insertRunImageRow 以指定状态插入一张属于该用户的图片，返回图片编号。
func insertRunImageRow(
	t *testing.T,
	fixture runImageFixture,
	prefix string,
	status string,
	fixtureTime time.Time,
) string {
	t.Helper()

	row := aiImageRepoStateRow(
		fixture.images.userID,
		prefix+"-"+uuid.NewString(),
		"ai-images/"+prefix+"-"+uuid.NewString()+".png",
		status,
		fixtureTime,
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入图片行")

	return imageID
}

// snapshotRunImages 取多张图片的整行快照，便于事后逐列比较是否被改动。
func snapshotRunImages(
	t *testing.T,
	pool *pgxpool.Pool,
	imageIDs []string,
) [][]string {
	t.Helper()

	snapshots := make([][]string, len(imageIDs))

	for index, imageID := range imageIDs {
		snapshots[index] = aiImageRepoRowSnapshot(t, pool, imageID)
	}

	return snapshots
}

// requireRunImagesUnchanged 断言多张图片在操作前后逐列完全一致。
func requireRunImagesUnchanged(
	t *testing.T,
	pool *pgxpool.Pool,
	imageIDs []string,
	snapshots [][]string,
	label string,
) {
	t.Helper()

	for index, imageID := range imageIDs {
		requireAIImageRepoRowUnchanged(t, pool, imageID, snapshots[index], label)
	}
}

// requireRunImageReferences 直接查库断言引用的 ordinal 与图片编号顺序。
func requireRunImageReferences(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	expectedImageIDs []string,
) {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		`
		SELECT ordinal, image_id::text
		FROM message_images
		WHERE message_id = $1::uuid
		ORDER BY ordinal
		`,
		messageID,
	)
	requireAIImageRepoNoError(t, err, "读取消息图片引用")

	defer rows.Close()

	ordinals := make([]int, 0)
	imageIDs := make([]string, 0)

	for rows.Next() {
		var ordinal int
		var imageID string

		if err := rows.Scan(&ordinal, &imageID); err != nil {
			t.Fatalf("扫描消息图片引用失败：%s", describeAIImageSchemaError(err))
		}

		ordinals = append(ordinals, ordinal)
		imageIDs = append(imageIDs, imageID)
	}

	requireAIImageRepoNoError(t, rows.Err(), "遍历消息图片引用")

	if len(ordinals) != len(expectedImageIDs) {
		t.Fatalf(
			"消息图片引用数 = %d，期望 %d",
			len(ordinals),
			len(expectedImageIDs),
		)
	}

	for index := range ordinals {
		if ordinals[index] != index+1 {
			t.Fatalf(
				"第 %d 条引用的 ordinal = %d，期望 %d",
				index+1,
				ordinals[index],
				index+1,
			)
		}
	}

	requireAIImageRepoIDsEqual(t, imageIDs, expectedImageIDs, "消息图片引用顺序")
}

// requireRunImagesOnUserMessageOnly 断言引用只挂在用户消息上。
func requireRunImagesOnUserMessageOnly(
	t *testing.T,
	pool *pgxpool.Pool,
	turn *AgentRunTurn,
	expectedImageIDs []string,
) {
	t.Helper()

	requireRunImageReferences(t, pool, turn.UserMessage.ID, expectedImageIDs)

	var assistantReferences int

	err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM message_images WHERE message_id = $1::uuid",
		turn.AssistantMessage.ID,
	).Scan(&assistantReferences)
	requireAIImageRepoNoError(t, err, "统计助手消息图片引用")

	if assistantReferences != 0 {
		t.Fatalf("助手消息不得挂图片引用，实际 %d 条", assistantReferences)
	}
}

// requireRunImageTurnOrder 断言返回快照的编号顺序。
func requireRunImageTurnOrder(
	t *testing.T,
	turn *AgentRunTurn,
	expectedImageIDs []string,
	label string,
) {
	t.Helper()

	requireAIImageRepoIDsEqual(
		t,
		aiImageIDsOf(turn.Images),
		expectedImageIDs,
		label,
	)
}

// createRunImagePending 以给定请求编号发起一次提问。
func createRunImagePending(
	t *testing.T,
	fixture runImageFixture,
	conversationID string,
	requestID string,
	content string,
	imageIDs []string,
	boundTTL time.Duration,
) (*AgentRunTurn, error) {
	t.Helper()

	return fixture.runs.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: conversationID,
			UserID:         fixture.images.userID,
			RequestID:      requestID,
			UserContent:    content,
			ImageIDs:       imageIDs,
			BoundTTL:       boundTTL,
		},
	)
}

// TestAgentRunRepository_CreatePendingImageInputAndTextOnlyRegression 验证图片输入边界与纯文本回归。
//
// 纯文本路径不得要求绑定周期，也不得写入任何引用；非法图片输入必须在事务与任何
// 状态查询之前被拒绝，因此不会留下运行、消息或引用，图片行也不会被改动。
func TestAgentRunRepository_CreatePendingImageInputAndTextOnlyRegression(t *testing.T) {
	t.Run("纯文本三种写法", func(t *testing.T) {
		for _, test := range []struct {
			name     string
			imageIDs []string
			boundTTL time.Duration
		}{
			{name: "nil 图片"},
			{name: "空切片", imageIDs: []string{}},
			{name: "空切片带负数周期", imageIDs: []string{}, boundTTL: -time.Hour},
		} {
			t.Run(test.name, func(t *testing.T) {
				fixture := newRunImageFixture(t)

				turn, err := createRunImagePending(
					t,
					fixture,
					fixture.images.conversationID,
					"run_text_"+uuid.NewString(),
					"纯文本提问",
					test.imageIDs,
					test.boundTTL,
				)
				requireAIImageRepoNoError(t, err, "纯文本创建")

				if turn.Images != nil {
					t.Fatalf("纯文本运行的图片快照必须是 nil")
				}

				requireRunImagesOnUserMessageOnly(t, fixture.pool, turn, nil)
				requireAgentRunRepositoryCounts(
					t,
					fixture.pool,
					fixture.images.conversationID,
					2,
					1,
				)
			})
		}
	})

	for count := 1; count <= 3; count++ {
		t.Run(fmt.Sprintf("%d 张图片按调用方顺序绑定", count), func(t *testing.T) {
			fixture := newRunImageFixture(t)

			inserted := aiImageRepoInsertReadyImages(
				t,
				fixture.images,
				fmt.Sprintf("req-run-bind-%d", count),
				count,
			)

			// 输入顺序与 UUID 升序相反：返回顺序必须来自调用方语义顺序。
			callerOrder := aiImageRepoReverseIDs(inserted)
			beforeSnapshots := snapshotRunImages(t, fixture.pool, callerOrder)
			inputImageIDs := append([]string(nil), callerOrder...)

			turn, err := createRunImagePending(
				t,
				fixture,
				fixture.images.conversationID,
				"run_bind_"+uuid.NewString(),
				"带图片提问",
				callerOrder,
				48*time.Hour,
			)
			requireAIImageRepoNoError(t, err, "带图片创建")

			requireRunImageTurnOrder(t, turn, callerOrder, "返回快照顺序")
			requireRunImagesOnUserMessageOnly(t, fixture.pool, turn, callerOrder)
			requireAgentRunRepositoryCounts(
				t,
				fixture.pool,
				fixture.images.conversationID,
				2,
				1,
			)

			// 延期只改动绑定时间、到期时间、更新时间与版本。
			expectedChanged := []string{
				"last_effective_bound_at",
				"expires_at",
				"updated_at",
				"version",
			}

			for index, imageID := range callerOrder {
				requireAIImageRepoRowChangedOnly(
					t,
					fixture.pool,
					imageID,
					beforeSnapshots[index],
					expectedChanged,
					"绑定后的图片行",
				)
			}

			requireAIImageRepoIDsEqual(
				t,
				callerOrder,
				inputImageIDs,
				"调用方切片未被改写",
			)
		})
	}

	t.Run("非法图片输入在事务之前拒绝", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(
			t,
			fixture.images,
			"req-run-invalid",
			4,
		)
		beforeSnapshots := snapshotRunImages(t, fixture.pool, inserted)

		for _, test := range []struct {
			name     string
			imageIDs []string
			boundTTL time.Duration
		}{
			{
				name:     "四张图片",
				imageIDs: inserted,
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "非法编号",
				imageIDs: []string{"不是编号"},
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "重复编号",
				imageIDs: []string{inserted[0], inserted[0]},
				boundTTL: 48 * time.Hour,
			},
			{
				name: "同一 UUID 的两种文本形式算重复",
				imageIDs: []string{
					inserted[1],
					strings.ToUpper(inserted[1]),
				},
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "带图片但周期为零",
				imageIDs: inserted[:1],
			},
			{
				name:     "带图片但周期为负",
				imageIDs: inserted[:1],
				boundTTL: -time.Second,
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				conversationID := createRunImageConversation(
					t,
					fixture,
					"非法图片输入会话",
				)

				turn, err := createRunImagePending(
					t,
					fixture,
					conversationID,
					"run_invalid_"+uuid.NewString(),
					"非法图片输入",
					test.imageIDs,
					test.boundTTL,
				)

				if turn != nil {
					t.Fatalf("非法图片输入不得返回运行")
				}

				requireAIImageRepoError(
					t,
					err,
					ErrInvalidAIImageInput,
					"非法图片输入",
				)
				requireAgentRunRepositoryCounts(
					t,
					fixture.pool,
					conversationID,
					0,
					0,
				)
				requireRunImagesUnchanged(
					t,
					fixture.pool,
					inserted,
					beforeSnapshots,
					"非法输入后的图片行",
				)
			})
		}
	})
}

// TestAgentRunRepository_CreatePendingImageBindingRules 验证首次绑定的可见性、状态与整体回滚。
func TestAgentRunRepository_CreatePendingImageBindingRules(t *testing.T) {
	t.Run("他人图片与不存在的图片都按不存在处理", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		otherUserID := createAIImageRepoOtherUser(t, fixture.pool)

		otherRow := aiImageRepoStateRow(
			otherUserID,
			"run-other-"+uuid.NewString(),
			"ai-images/run-other-"+uuid.NewString()+".png",
			model.AIImageStatusReady,
			time.Now().Add(-2*time.Hour),
		)

		otherImageID, err := insertAIImageSchemaRow(t, fixture.pool, otherRow)
		requireAIImageRepoNoError(t, err, "插入他人图片")

		otherBefore := aiImageRepoRowSnapshot(t, fixture.pool, otherImageID)

		for _, test := range []struct {
			name    string
			imageID string
			label   string
			foreign bool
		}{
			{name: "他人图片", imageID: otherImageID, label: "他人图片", foreign: true},
			{name: "不存在的图片", imageID: uuid.NewString(), label: "不存在的图片"},
		} {
			t.Run(test.name, func(t *testing.T) {
				conversationID := createRunImageConversation(
					t,
					fixture,
					"图片归属会话",
				)

				turn, err := createRunImagePending(
					t,
					fixture,
					conversationID,
					"run_ownership_"+uuid.NewString(),
					"归属校验提问",
					[]string{test.imageID},
					48*time.Hour,
				)

				if turn != nil {
					t.Fatalf("不可用图片不得返回运行")
				}

				// 越权与不存在必须返回同一个哨兵，不形成所有权枚举侧信道。
				requireAIImageRepoError(t, err, ErrAIImageNotFound, test.label)
				requireAgentRunRepositoryCounts(
					t,
					fixture.pool,
					conversationID,
					0,
					0,
				)

				if test.foreign {
					requireAIImageRepoRowUnchanged(
						t,
						fixture.pool,
						test.imageID,
						otherBefore,
						"失败后的他人图片",
					)
				}
			})
		}
	})

	t.Run("过期图片", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		imageID := insertRunImageRow(
			t,
			fixture,
			"run-expired",
			model.AIImageStatusReady,
			time.Now().Add(-48*time.Hour),
		)
		before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"run_expired_"+uuid.NewString(),
			"过期图片提问",
			[]string{imageID},
			48*time.Hour,
		)

		if turn != nil {
			t.Fatalf("过期图片不得返回运行")
		}

		requireAIImageRepoError(t, err, ErrAIImageExpired, "过期图片")
		requireAIImageRepoRowUnchanged(
			t,
			fixture.pool,
			imageID,
			before,
			"过期失败后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			0,
			0,
		)
	})

	for _, status := range []string{
		model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	} {
		t.Run("不可绑定状态 "+status, func(t *testing.T) {
			fixture := newRunImageFixture(t)

			imageID := insertRunImageRow(
				t,
				fixture,
				"run-not-bindable",
				status,
				time.Now().Add(-2*time.Hour),
			)
			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			turn, err := createRunImagePending(
				t,
				fixture,
				fixture.images.conversationID,
				"run_status_"+uuid.NewString(),
				"不可绑定状态提问",
				[]string{imageID},
				48*time.Hour,
			)

			if turn != nil {
				t.Fatalf("不可绑定状态不得返回运行")
			}

			requireAIImageRepoError(t, err, ErrAIImageNotBindable, status)
			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				"状态失败后的图片行",
			)
			requireAgentRunRepositoryCounts(
				t,
				fixture.pool,
				fixture.images.conversationID,
				0,
				0,
			)
		})
	}

	t.Run("多张中任一张失败则整体回滚", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(
			t,
			fixture.images,
			"req-run-partial",
			2,
		)

		// 让第二张在绑定观察时间之前到期：第一张的延期必须随事务一起回滚。
		aiImageRepoTightenExpiry(t, fixture.pool, inserted[1], -1000)

		beforeSnapshots := snapshotRunImages(t, fixture.pool, inserted)

		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"run_partial_"+uuid.NewString(),
			"部分失败提问",
			inserted,
			48*time.Hour,
		)

		if turn != nil {
			t.Fatalf("任一张失败不得返回运行")
		}

		requireAIImageRepoError(t, err, ErrAIImageExpired, "多张中一张过期")
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			inserted,
			beforeSnapshots,
			"整体回滚后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			0,
			0,
		)
	})
}

// runImagePauseProbeLockKey 是任务 6 暂停探针使用的会话级咨询锁键。
//
// 与任务 3 的提交探针错开；探针对象名按会话编号拼接，因此即使多个测试进程并行，
// 也只会在取锁时排队，不会删掉对方的探针对象。
const runImagePauseProbeLockKey = int64(2026092701)

// installRunImagePauseProbe 在 messages 上安装一个只对本用例会话生效的暂停闸门。
//
// 触发器在插入该会话的消息时执行 pg_advisory_xact_lock：测试进程先持有该键，
// 于是发起提问的事务会精确停在用户消息插入之前——也就是图片延期之后、真实
// 约束失败之前。事务级咨询锁随事务结束自动归还，不会像会话锁那样漏在连接池里。
//
// 返回 resume（释放闸门，可重复调用）与探针连接的后端号。拆除登记在 t.Cleanup 里，
// 且先解锁再删对象：被阻塞的 INSERT 持有 messages 的表锁，先删触发器会与它互等。
func installRunImagePauseProbe(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) (func(), int32) {
	t.Helper()

	ctx := context.Background()

	suffix := strings.ReplaceAll(conversationID, "-", "")

	probeFunction := "messages_t6_pause_probe_" + suffix
	probeTrigger := "messages_t6_pause_trigger_" + suffix

	conn, err := pool.Acquire(ctx)
	requireAIImageRepoNoError(t, err, "获取暂停探针连接")

	var probePID int32

	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&probePID); err != nil {
		destroyAIImageRepoProbeConn(conn)
		t.Fatalf("读取暂停探针后端号失败：%s", describeAIImageRepoProbeError(err))
	}

	lockCtx, cancelLock := context.WithTimeout(ctx, aiImageRepoShortCtxTimeout)

	_, lockErr := conn.Exec(
		lockCtx,
		"SELECT pg_advisory_lock($1::bigint)",
		runImagePauseProbeLockKey,
	)
	cancelLock()

	if lockErr != nil {
		// 没有取得锁：只销毁专用连接，绝不执行任何 DROP。
		destroyAIImageRepoProbeConn(conn)
		t.Fatalf("取得暂停探针咨询锁失败：%s", describeAIImageRepoProbeError(lockErr))
	}

	connReleased := false

	resume := func() {
		if connReleased {
			return
		}

		connReleased = true

		unlockCtx, cancelUnlock := context.WithTimeout(ctx, aiImageRepoShortCtxTimeout)
		defer cancelUnlock()

		var unlocked bool

		err := conn.QueryRow(
			unlockCtx,
			"SELECT pg_advisory_unlock($1::bigint)",
			runImagePauseProbeLockKey,
		).Scan(&unlocked)

		if err != nil || !unlocked {
			// 锁状态不明：销毁连接，由 PostgreSQL 在断开时释放会话锁。
			destroyAIImageRepoProbeConn(conn)
			t.Errorf("释放暂停探针咨询锁失败：%s", describeAIImageRepoProbeError(err))

			return
		}

		if _, err := conn.Exec(
			unlockCtx,
			"DROP TRIGGER IF EXISTS "+probeTrigger+" ON messages",
		); err != nil {
			t.Errorf("拆除暂停触发器失败：%s", describeAIImageRepoProbeError(err))
		}

		if _, err := conn.Exec(
			unlockCtx,
			"DROP FUNCTION IF EXISTS "+probeFunction+"()",
		); err != nil {
			t.Errorf("拆除暂停函数失败：%s", describeAIImageRepoProbeError(err))
		}

		conn.Release()
	}

	t.Cleanup(resume)

	functionSQL := `CREATE FUNCTION ` + probeFunction + `() RETURNS trigger AS $$
BEGIN
	PERFORM pg_advisory_xact_lock(` + fmt.Sprintf("%d", runImagePauseProbeLockKey) + `);
	RETURN NEW;
END;
$$ LANGUAGE plpgsql`

	if _, err := conn.Exec(ctx, functionSQL); err != nil {
		resume()
		t.Fatalf("创建暂停探针函数失败：%s", describeAIImageRepoProbeError(err))
	}

	triggerSQL := `CREATE TRIGGER ` + probeTrigger + `
	BEFORE INSERT ON messages
	FOR EACH ROW
	WHEN (NEW.conversation_id = '` + conversationID + `'::uuid)
	EXECUTE FUNCTION ` + probeFunction + `()`

	if _, err := conn.Exec(ctx, triggerSQL); err != nil {
		resume()
		t.Fatalf("创建暂停触发器失败：%s", describeAIImageRepoProbeError(err))
	}

	return resume, probePID
}

// TestAgentRunRepository_CreatePendingImageRollsBackOnLaterMessageFailure 验证图片延期之后的真实后段失败会整体回滚。
//
// 失败点固定在 messages_role_status_content_check：空白用户正文在用户消息插入时
// 被数据库拒绝，而这条插入发生在图片加锁延期之后。用例用暂停闸门把事务停在用户
// 消息插入之前，并在此期间从另一条连接确认两件事：确实有后端被探针连接阻塞在闸门
// 上，且图片行已被该事务加上行锁——后者证明加锁延期语句已经执行过。释放闸门后
// 插入失败、事务回滚，图片的版本、绑定时间、到期时间与运行、消息、引用全部回到原样。
func TestAgentRunRepository_CreatePendingImageRollsBackOnLaterMessageFailure(t *testing.T) {
	fixture := newRunImageFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(
		t,
		fixture.images,
		"req-run-rollback",
		2,
	)
	beforeSnapshots := snapshotRunImages(t, fixture.pool, imageIDs)

	resume, probePID := installRunImagePauseProbe(
		t,
		fixture.pool,
		fixture.images.conversationID,
	)

	type createOutcome struct {
		turn *AgentRunTurn

		err error
	}

	outcomes := make(chan createOutcome, 1)

	go func() {
		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"run_rollback_"+uuid.NewString(),
			"   ",
			imageIDs,
			48*time.Hour,
		)

		outcomes <- createOutcome{turn: turn, err: err}
	}()

	// 证据一：确实有后端被探针连接阻塞在锁上，也就是提问事务已经走到用户消息
	// 插入并停在闸门里。
	if _, observed := waitForAIImageRepoLockWait(
		t,
		fixture.pool,
		probePID,
		aiImageRepoWaitTimeout,
	); !observed {
		t.Fatalf("未在限定时间内观察到提问事务停在暂停闸门上")
	}

	// 证据二：图片行已被在飞事务加上行锁——另一条连接立即取锁会被拒绝。这条
	// 断言证明加锁延期语句确实执行过，而不是只靠代码顺序推断。
	var probeImageID string

	probeErr := fixture.pool.QueryRow(
		context.Background(),
		`
		SELECT id
		FROM ai_images
		WHERE id = $1::uuid
		FOR UPDATE NOWAIT
		`,
		imageIDs[0],
	).Scan(&probeImageID)

	var probePostgresError *pgconn.PgError

	if !errors.As(probeErr, &probePostgresError) || probePostgresError.Code != "55P03" {
		t.Fatalf(
			"期望图片行已被在飞事务锁住（SQLSTATE 55P03），实际：%s",
			describeAIImageSchemaError(probeErr),
		)
	}

	// 未提交的延期对其它连接不可见：行快照必须仍是旧值。
	requireRunImagesUnchanged(
		t,
		fixture.pool,
		imageIDs,
		beforeSnapshots,
		"未提交时的图片行",
	)

	resume()

	var outcome createOutcome

	select {
	case outcome = <-outcomes:
	case <-time.After(aiImageRepoWaitTimeout):
		t.Fatalf("释放暂停闸门后提问仍未结束")
	}

	if outcome.turn != nil {
		t.Fatalf("后段失败不得返回运行")
	}

	var postgresError *pgconn.PgError

	if !errors.As(outcome.err, &postgresError) ||
		postgresError.Code != "23514" ||
		postgresError.ConstraintName != "messages_role_status_content_check" {
		t.Fatalf(
			"期望 messages_role_status_content_check 违反错误，实际：%s",
			describeAIImageSchemaError(outcome.err),
		)
	}

	// 回滚后：图片行逐列回到原样，运行、消息、引用都不存在。
	requireRunImagesUnchanged(
		t,
		fixture.pool,
		imageIDs,
		beforeSnapshots,
		"回滚后的图片行",
	)
	requireAgentRunRepositoryCounts(
		t,
		fixture.pool,
		fixture.images.conversationID,
		0,
		0,
	)
}

// failRunImageParent 把父运行推进到 failed，使它可以被重试。
func failRunImageParent(
	t *testing.T,
	fixture runImageFixture,
	turn *AgentRunTurn,
) *model.AgentRun {
	t.Helper()

	ctx := context.Background()

	started, err := fixture.runs.Start(
		ctx,
		turn.Run.ID,
		turn.Run.Version,
		turn.Run.CreatedAt.Add(time.Second),
	)
	requireAIImageRepoNoError(t, err, "启动父运行")

	failed, err := fixture.runs.Fail(
		ctx,
		FailAgentRunInput{
			RunID:           started.ID,
			ExpectedVersion: started.Version,
			FinishedAt:      started.CreatedAt.Add(time.Second),
			ErrorCode:       "MODEL_ERROR",
			ErrorMessage:    "模型调用失败",
		},
	)
	requireAIImageRepoNoError(t, err, "父运行失败")

	return failed
}

// TestAgentRunRepository_CreatePendingImageIdempotentFingerprint 验证图片请求的幂等指纹。
//
// 指纹由会话、用户正文、检索模式与按序图片编号构成：少一张、多一张、换一张、
// 顺序变化、正文变化、模式变化都会冲突；绑定周期不参与指纹，因此同指纹重放
// 必须返回同一运行且不续期。同一 UUID 的其它合法文本形式在规范化后仍是同一语义。
func TestAgentRunRepository_CreatePendingImageIdempotentFingerprint(t *testing.T) {
	t.Run("同指纹重放不续期", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-fp-replay", 3)
		order := aiImageRepoReverseIDs(inserted)[:2]
		requestID := "run_fp_replay_" + uuid.NewString()

		first, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"带图片提问",
			order,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "首次创建")
		requireRunImageTurnOrder(t, first, order, "首次返回顺序")

		afterBind := snapshotRunImages(t, fixture.pool, order)

		// 绑定周期不参与指纹：换成 6 小时也必须命中同一次创建。
		replayed, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"带图片提问",
			order,
			6*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "同指纹重放")

		if !reflect.DeepEqual(replayed, first) {
			t.Fatalf("同指纹重放必须返回同一次创建的结果")
		}

		requireRunImagesUnchanged(
			t,
			fixture.pool,
			order,
			afterBind,
			"重放后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("同一 UUID 的其它文本形式仍是同一指纹", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-fp-form", 3)
		order := aiImageRepoReverseIDs(inserted)
		requestID := "run_fp_form_" + uuid.NewString()

		first, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"文本形式提问",
			order,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "首次创建")

		afterBind := snapshotRunImages(t, fixture.pool, order)

		// 大写、去掉连字符、urn 前缀都是仓储接受的同一 UUID。
		alternateForms := []string{
			strings.ToUpper(order[0]),
			strings.ReplaceAll(order[1], "-", ""),
			"urn:uuid:" + order[2],
		}

		replayed, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"文本形式提问",
			alternateForms,
			6*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "同一 UUID 的其它文本形式重放")

		if replayed.Run.ID != first.Run.ID {
			t.Fatalf("规范化后语义相同，必须命中同一次创建")
		}

		requireRunImageTurnOrder(t, replayed, order, "重放返回规范化顺序")
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			order,
			afterBind,
			"文本形式重放后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("指纹冲突不写库", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-fp-conflict", 4)
		order := aiImageRepoReverseIDs(inserted)[:2]

		// 备用图片必须按编号挑选：UUID 随机，按下标取到的可能是已用图片。
		spare := ""

		for _, imageID := range inserted {
			if imageID != order[0] && imageID != order[1] {
				spare = imageID

				break
			}
		}

		if spare == "" {
			t.Fatalf("夹具必须提供一张未使用的备用图片")
		}

		requestID := "run_fp_conflict_" + uuid.NewString()

		first, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"指纹基准提问",
			order,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "基准创建")

		afterBind := snapshotRunImages(t, fixture.pool, inserted)

		for _, test := range []struct {
			name             string
			content          string
			memorySearchMode string
			imageIDs         []string
			boundTTL         time.Duration
		}{
			{
				name:     "正文变化",
				content:  "被改写的提问",
				imageIDs: order,
				boundTTL: 48 * time.Hour,
			},
			{
				name:             "检索模式变化",
				content:          "指纹基准提问",
				memorySearchMode: model.AgentRunMemorySearchModeForce,
				imageIDs:         order,
				boundTTL:         48 * time.Hour,
			},
			{
				name:     "少一张图片",
				content:  "指纹基准提问",
				imageIDs: order[:1],
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "多一张图片",
				content:  "指纹基准提问",
				imageIDs: append(append([]string(nil), order...), spare),
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "换一张图片",
				content:  "指纹基准提问",
				imageIDs: []string{order[0], spare},
				boundTTL: 48 * time.Hour,
			},
			{
				name:     "顺序变化",
				content:  "指纹基准提问",
				imageIDs: []string{order[1], order[0]},
				boundTTL: 48 * time.Hour,
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				turn, err := fixture.runs.CreatePending(
					context.Background(),
					CreatePendingAgentRunInput{
						ConversationID:   fixture.images.conversationID,
						UserID:           fixture.images.userID,
						RequestID:        requestID,
						UserContent:      test.content,
						MemorySearchMode: test.memorySearchMode,
						ImageIDs:         test.imageIDs,
						BoundTTL:         test.boundTTL,
					},
				)

				if turn != nil {
					t.Fatalf("指纹冲突不得返回运行")
				}

				requireAIImageRepoError(
					t,
					err,
					ErrAgentRunRequestConflict,
					test.name,
				)

				// 冲突不得改动任何图片行，也不得新增消息或运行。
				requireRunImagesUnchanged(
					t,
					fixture.pool,
					inserted,
					afterBind,
					"冲突后的图片行",
				)
				requireAgentRunRepositoryCounts(
					t,
					fixture.pool,
					fixture.images.conversationID,
					2,
					1,
				)

				stored, err := fixture.runs.GetByRequestID(
					context.Background(),
					requestID,
				)
				requireAIImageRepoNoError(t, err, "冲突后读取基准运行")

				if stored.Run.ID != first.Run.ID ||
					stored.UserMessage.Content != "指纹基准提问" {
					t.Fatalf("冲突后基准运行必须保持原样")
				}
			})
		}
	})

	t.Run("原本不带图片的重放带图片必须冲突", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-fp-text", 1)
		requestID := "run_fp_text_" + uuid.NewString()

		_, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"纯文本基准",
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "纯文本基准创建")

		before := aiImageRepoRowSnapshot(t, fixture.pool, inserted[0])

		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"纯文本基准",
			inserted,
			48*time.Hour,
		)

		if turn != nil {
			t.Fatalf("纯文本重放带图片不得返回运行")
		}

		requireAIImageRepoError(
			t,
			err,
			ErrAgentRunRequestConflict,
			"纯文本重放带图片",
		)
		requireAIImageRepoRowUnchanged(
			t,
			fixture.pool,
			inserted[0],
			before,
			"冲突后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("原本带图片的重放不带图片必须冲突", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-fp-image", 1)
		requestID := "run_fp_image_" + uuid.NewString()

		_, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"带图片基准",
			inserted,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "带图片基准创建")

		afterBind := snapshotRunImages(t, fixture.pool, inserted)

		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"带图片基准",
			nil,
			0,
		)

		if turn != nil {
			t.Fatalf("带图片重放纯文本不得返回运行")
		}

		requireAIImageRepoError(
			t,
			err,
			ErrAgentRunRequestConflict,
			"带图片重放纯文本",
		)
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			inserted,
			afterBind,
			"冲突后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})
}

// TestAgentRunRepository_CreatePendingImageReaderRegressions 验证读取路径与既有模式不受影响。
//
// 只有确实存在主线用户消息时才读图片引用：复习运行没有主线消息，拿空编号执行
// $1::uuid 会直接触发 UUID 解析错误；旁路运行有主线消息但没有引用，必须返回零引用
// 而不是报错。
func TestAgentRunRepository_CreatePendingImageReaderRegressions(t *testing.T) {
	ctx := context.Background()

	t.Run("空消息编号会被数据库拒绝", func(t *testing.T) {
		// 这条断言解释读侧为什么要先判空：空字符串不是合法 UUID。
		fixture := newRunImageFixture(t)

		var count int

		err := fixture.pool.QueryRow(
			ctx,
			"SELECT COUNT(*) FROM message_images WHERE message_id = $1::uuid",
			"",
		).Scan(&count)

		var postgresError *pgconn.PgError

		if !errors.As(err, &postgresError) || postgresError.Code != "22P02" {
			t.Fatalf(
				"期望空字符串触发 UUID 解析错误（SQLSTATE 22P02），实际：%s",
				describeAIImageSchemaError(err),
			)
		}
	})

	t.Run("主线纯文本与带图片运行的读取", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		textTurn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"run_read_text_"+uuid.NewString(),
			"纯文本读取",
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "纯文本创建")

		stored, err := fixture.runs.GetByRequestID(ctx, textTurn.Run.RequestID)
		requireAIImageRepoNoError(t, err, "读取纯文本运行")

		if stored.Images != nil {
			t.Fatalf("主线纯文本运行的图片快照必须是 nil")
		}

		imageTurn, err := createRunImagePending(
			t,
			fixture,
			createRunImageConversation(t, fixture, "读取图片会话"),
			"run_read_image_"+uuid.NewString(),
			"带图片读取",
			func() []string {
				ids := aiImageRepoInsertReadyImages(t, fixture.images, "req-read-image", 2)

				return aiImageRepoReverseIDs(ids)
			}(),
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "带图片创建")

		stored, err = fixture.runs.GetByRequestID(ctx, imageTurn.Run.RequestID)
		requireAIImageRepoNoError(t, err, "读取带图片运行")

		requireRunImageTurnOrder(t, stored, aiImageIDsOf(imageTurn.Images), "读取顺序")
		requireRunImagesOnUserMessageOnly(
			t,
			fixture.pool,
			stored,
			aiImageIDsOf(imageTurn.Images),
		)
	})

	t.Run("复习运行读取成功且图片为空", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewAgentRunFixture(t, pool)
		repository := NewAgentRunRepository(pool)

		requestID := "run_read_review_" + uuid.NewString()

		runID := insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(fixture, requestID),
		)

		turn, err := repository.GetByRequestID(ctx, requestID)
		requireAIImageRepoNoError(t, err, "读取复习运行")

		if turn.Run.ID != runID || turn.UserMessage.ID != "" {
			t.Fatalf("复习运行读取结果不正确：%+v", turn.Run)
		}

		if turn.Images != nil {
			t.Fatalf("复习运行的图片快照必须是 nil")
		}
	})

	t.Run("旁路运行读取成功且图片为空", func(t *testing.T) {
		pool := setupTestDB(t)

		sideUserID, sideConversationID, anchorID := createSideRepositoryFixture(
			t,
			pool,
			"run_read_side",
		)
		sideRepository := NewSideInteractionRepository(pool)

		thread, _, err := sideRepository.CreateOrGetThread(
			ctx,
			sideUserID,
			sideConversationID,
			anchorID,
		)
		requireAIImageRepoNoError(t, err, "创建旁路线程")

		interaction, err := sideRepository.CreateInteraction(
			ctx,
			CreateSideInteractionInput{
				UserID:          sideUserID,
				SideThreadID:    thread.ID,
				RequestID:       "run_read_side_" + thread.ID,
				QuestionContent: "旁路读取问题",
			},
		)
		requireAIImageRepoNoError(t, err, "创建旁路交互")

		turn, err := NewAgentRunRepository(pool).GetByRequestID(
			ctx,
			interaction.Run.RequestID,
		)
		requireAIImageRepoNoError(t, err, "读取旁路运行")

		if turn.Run.Mode != model.AgentRunModeSide {
			t.Fatalf("旁路运行的 mode 应为 side，实际为 %s", turn.Run.Mode)
		}

		// 旁路运行没有主线用户消息：读取必须照样成功，且不得因为空消息编号
		// 去执行 $1::uuid 查询——那会直接抛 UUID 解析错误。
		if turn.UserMessage.ID != "" {
			t.Fatalf("旁路运行不应返回主线用户消息")
		}

		if turn.Images != nil {
			t.Fatalf("旁路运行的图片快照必须是 nil")
		}
	})
}

// TestAgentRunRepository_RetryMainImageInputHasNoImageIDs 从类型层面固定重试输入的形状。
//
// 重试只允许沿父运行原有引用复制图片，输入结构里必须没有图片编号字段，客户端
// 无法借重试替换图片。用反射断言"字段不存在"，而不是靠约定。
func TestAgentRunRepository_RetryMainImageInputHasNoImageIDs(t *testing.T) {
	inputType := reflect.TypeOf(RetryMainAgentRunInput{})

	if field, ok := inputType.FieldByName("ImageIDs"); ok {
		t.Fatalf("重试输入不得包含图片编号字段：%s", field.Name)
	}

	if _, ok := inputType.FieldByName("BoundTTL"); !ok {
		t.Fatalf("重试输入必须包含绑定周期字段，否则断言会因改名而静默失效")
	}
}

// TestAgentRunRepository_RetryMainImageCopyAndReplay 验证重试复制引用、只延期一次且重放不延期。
func TestAgentRunRepository_RetryMainImageCopyAndReplay(t *testing.T) {
	fixture := newRunImageFixture(t)
	ctx := context.Background()

	inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-retry-copy", 3)
	order := aiImageRepoReverseIDs(inserted)[:2]

	parent, err := createRunImagePending(
		t,
		fixture,
		fixture.images.conversationID,
		"retry_parent_"+uuid.NewString(),
		"带图片的原始提问",
		order,
		48*time.Hour,
	)
	requireAIImageRepoNoError(t, err, "创建父运行")

	failRunImageParent(t, fixture, parent)

	afterParentBind := snapshotRunImages(t, fixture.pool, order)

	retryRequestID := "retry_child_" + uuid.NewString()

	retried, err := fixture.runs.RetryMain(
		ctx,
		RetryMainAgentRunInput{
			UserID:          fixture.images.userID,
			ParentRequestID: parent.Run.RequestID,
			RequestID:       retryRequestID,
			BoundTTL:        72 * time.Hour,
		},
	)
	requireAIImageRepoNoError(t, err, "创建重试运行")

	// 新运行、新消息，并指向父运行。
	if retried.Run.ID == parent.Run.ID ||
		retried.UserMessage.ID == parent.UserMessage.ID ||
		retried.AssistantMessage.ID == parent.AssistantMessage.ID {
		t.Fatalf("重试必须建立新的运行与消息")
	}

	if retried.Run.RetryOfRunID == nil || *retried.Run.RetryOfRunID != parent.Run.ID {
		t.Fatalf("重试运行必须指向父运行")
	}

	if retried.UserMessage.Content != parent.UserMessage.Content ||
		retried.Run.MemorySearchMode != parent.Run.MemorySearchMode {
		t.Fatalf("重试必须复制正文与检索模式")
	}

	// 引用只挂在新用户消息上，顺序与父运行一致。
	requireRunImagesOnUserMessageOnly(t, fixture.pool, retried, order)
	requireRunImageTurnOrder(t, retried, order, "重试返回顺序")
	requireRunImageReferences(t, fixture.pool, parent.UserMessage.ID, order)
	requireAgentRunRepositoryCounts(
		t,
		fixture.pool,
		fixture.images.conversationID,
		4,
		2,
	)

	// 相对父运行绑定只延期一次：改动集合恰好是四个延期列。
	expectedChanged := []string{
		"last_effective_bound_at",
		"expires_at",
		"updated_at",
		"version",
	}

	for _, imageID := range order {
		requireAIImageRepoRowChangedOnly(
			t,
			fixture.pool,
			imageID,
			afterParentBind[indexOfRunImage(order, imageID)],
			expectedChanged,
			"重试延期后的图片行",
		)
	}

	afterRetryBind := snapshotRunImages(t, fixture.pool, order)

	// 重放：返回同一条重试运行，且不再次延期。
	replayed, err := fixture.runs.RetryMain(
		ctx,
		RetryMainAgentRunInput{
			UserID:          fixture.images.userID,
			ParentRequestID: parent.Run.RequestID,
			RequestID:       retryRequestID,
			BoundTTL:        6 * time.Hour,
		},
	)
	requireAIImageRepoNoError(t, err, "重放重试运行")

	if !reflect.DeepEqual(replayed, retried) {
		t.Fatalf("相同重试请求编号必须返回同一条重试运行")
	}

	requireRunImagesUnchanged(
		t,
		fixture.pool,
		order,
		afterRetryBind,
		"重放后的图片行",
	)
	requireAgentRunRepositoryCounts(
		t,
		fixture.pool,
		fixture.images.conversationID,
		4,
		2,
	)

	// 同一父运行不允许第二条直接重试分支。
	conflict, err := fixture.runs.RetryMain(
		ctx,
		RetryMainAgentRunInput{
			UserID:          fixture.images.userID,
			ParentRequestID: parent.Run.RequestID,
			RequestID:       "retry_other_" + uuid.NewString(),
			BoundTTL:        72 * time.Hour,
		},
	)

	if conflict != nil || !errors.Is(err, ErrAgentRunRetryConflict) {
		t.Fatalf("同一父运行不得创建第二条重试分支")
	}

	requireRunImagesUnchanged(
		t,
		fixture.pool,
		order,
		afterRetryBind,
		"第二条重试被拒后的图片行",
	)
}

// indexOfRunImage 返回编号在有序列表中的下标；调用方保证编号存在。
func indexOfRunImage(
	imageIDs []string,
	imageID string,
) int {
	for index, candidate := range imageIDs {
		if candidate == imageID {
			return index
		}
	}

	return -1
}

// TestAgentRunRepository_RetryMainImageReplayConflicts 验证重试重放的结构与语义一致性。
//
// 命中已有重试运行时不只看运行编号：子运行的用户消息正文、会话、角色与状态，
// 助手消息的角色与会话，以及图片编号、数量与 ordinal 顺序都要与父运行一致。
// 任何一项被篡改都必须返回请求冲突，绝不能当成成功重放。
func TestAgentRunRepository_RetryMainImageReplayConflicts(t *testing.T) {
	ctx := context.Background()

	tampers := []struct {
		name   string
		tamper func(t *testing.T, fixture runImageFixture, retried *AgentRunTurn)
	}{
		{
			name: "用户消息正文被篡改",
			tamper: func(t *testing.T, fixture runImageFixture, retried *AgentRunTurn) {
				_, err := fixture.pool.Exec(
					ctx,
					"UPDATE messages SET content = $2 WHERE id = $1::uuid",
					retried.UserMessage.ID,
					"被篡改的正文",
				)
				requireAIImageRepoNoError(t, err, "篡改用户消息正文")
			},
		},
		{
			name: "图片顺序被篡改",
			tamper: func(t *testing.T, fixture runImageFixture, retried *AgentRunTurn) {
				// 两条引用互换 ordinal：先把第一条挪到空位 3，再依次填回 1 与 2。
				for _, statement := range []struct {
					sql     string
					ordinal int
					from    int
				}{
					{sql: "UPDATE message_images SET ordinal = $3 WHERE message_id = $1::uuid AND ordinal = $2", ordinal: 3, from: 1},
					{sql: "UPDATE message_images SET ordinal = $3 WHERE message_id = $1::uuid AND ordinal = $2", ordinal: 1, from: 2},
					{sql: "UPDATE message_images SET ordinal = $3 WHERE message_id = $1::uuid AND ordinal = $2", ordinal: 2, from: 3},
				} {
					_, err := fixture.pool.Exec(
						ctx,
						statement.sql,
						retried.UserMessage.ID,
						statement.from,
						statement.ordinal,
					)
					requireAIImageRepoNoError(t, err, "篡改引用顺序")
				}
			},
		},
		{
			name: "助手消息被改成已完成的用户消息",
			tamper: func(t *testing.T, fixture runImageFixture, retried *AgentRunTurn) {
				// 三列一起改才满足 messages_role_status_content_check，
				// 这样篡改本身合法，暴露的是派生语义不一致。
				_, err := fixture.pool.Exec(
					ctx,
					`
					UPDATE messages
					SET role = $2,
						status = $3,
						content = $4
					WHERE id = $1::uuid
					`,
					retried.AssistantMessage.ID,
					model.MessageRoleUser,
					model.MessageStatusCompleted,
					"伪装成用户消息",
				)
				requireAIImageRepoNoError(t, err, "篡改助手消息角色")
			},
		},
		{
			name: "子运行图片引用被删除",
			tamper: func(t *testing.T, fixture runImageFixture, retried *AgentRunTurn) {
				_, err := fixture.pool.Exec(
					ctx,
					"DELETE FROM message_images WHERE message_id = $1::uuid",
					retried.UserMessage.ID,
				)
				requireAIImageRepoNoError(t, err, "删除子运行图片引用")
			},
		},
	}

	for _, test := range tampers {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRunImageFixture(t)

			inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-retry-tamper", 2)
			order := aiImageRepoReverseIDs(inserted)

			parent, err := createRunImagePending(
				t,
				fixture,
				fixture.images.conversationID,
				"retry_tamper_parent_"+uuid.NewString(),
				"重试一致性提问",
				order,
				48*time.Hour,
			)
			requireAIImageRepoNoError(t, err, "创建父运行")

			failRunImageParent(t, fixture, parent)

			retryRequestID := "retry_tamper_child_" + uuid.NewString()

			retried, err := fixture.runs.RetryMain(
				ctx,
				RetryMainAgentRunInput{
					UserID:          fixture.images.userID,
					ParentRequestID: parent.Run.RequestID,
					RequestID:       retryRequestID,
					BoundTTL:        72 * time.Hour,
				},
			)
			requireAIImageRepoNoError(t, err, "创建重试运行")

			afterRetryBind := snapshotRunImages(t, fixture.pool, order)

			test.tamper(t, fixture, retried)

			conflict, err := fixture.runs.RetryMain(
				ctx,
				RetryMainAgentRunInput{
					UserID:          fixture.images.userID,
					ParentRequestID: parent.Run.RequestID,
					RequestID:       retryRequestID,
					BoundTTL:        72 * time.Hour,
				},
			)

			if conflict != nil {
				t.Fatalf("一致性异常不得返回成功重放")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAgentRunRequestConflict,
				test.name,
			)

			// 冲突路径不得延期图片。
			requireRunImagesUnchanged(
				t,
				fixture.pool,
				order,
				afterRetryBind,
				"冲突后的图片行",
			)
		})
	}
}

// expireRunImage 把已绑定的图片改成"早已过期"。
//
// 不能只把 expires_at 往前挪：ai_images_last_effective_bound_at_check 要求
// last_effective_bound_at 落在 created_at 与 updated_at 之间且早于 expires_at。
// 这里按夹具的 created_at 整体前移三个时间列，既满足约束又稳定过期。
func expireRunImage(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET last_effective_bound_at = created_at + INTERVAL '1 minute',
			expires_at = created_at + INTERVAL '1 hour',
			updated_at = created_at + INTERVAL '2 hours'
		WHERE id = $1::uuid
		`,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "把图片改成已过期")
}

// TestAgentRunRepository_RetryMainImageFailures 验证重试在图片不可用时不产生子运行。
func TestAgentRunRepository_RetryMainImageFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("缺少绑定周期", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-retry-nottl", 1)

		parent, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"retry_nottl_parent_"+uuid.NewString(),
			"缺少周期提问",
			inserted,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "创建父运行")

		failRunImageParent(t, fixture, parent)

		afterBind := snapshotRunImages(t, fixture.pool, inserted)

		retried, err := fixture.runs.RetryMain(
			ctx,
			RetryMainAgentRunInput{
				UserID:          fixture.images.userID,
				ParentRequestID: parent.Run.RequestID,
				RequestID:       "retry_nottl_child_" + uuid.NewString(),
			},
		)

		if retried != nil {
			t.Fatalf("缺少绑定周期不得创建重试运行")
		}

		requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "缺少绑定周期")
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			inserted,
			afterBind,
			"缺少周期后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("父运行图片已过期", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-retry-expired", 1)

		parent, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"retry_expired_parent_"+uuid.NewString(),
			"过期重试提问",
			inserted,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "创建父运行")

		failRunImageParent(t, fixture, parent)
		expireRunImage(t, fixture.pool, inserted[0])

		afterBind := snapshotRunImages(t, fixture.pool, inserted)

		retried, err := fixture.runs.RetryMain(
			ctx,
			RetryMainAgentRunInput{
				UserID:          fixture.images.userID,
				ParentRequestID: parent.Run.RequestID,
				RequestID:       "retry_expired_child_" + uuid.NewString(),
				BoundTTL:        72 * time.Hour,
			},
		)

		if retried != nil {
			t.Fatalf("过期图片不得创建重试运行")
		}

		requireAIImageRepoError(t, err, ErrAIImageExpired, "父运行图片过期")
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			inserted,
			afterBind,
			"过期失败后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("父运行图片进入删除流程", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-retry-deleting", 1)

		parent, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"retry_deleting_parent_"+uuid.NewString(),
			"删除流程重试提问",
			inserted,
			48*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "创建父运行")

		failRunImageParent(t, fixture, parent)

		// 直接改状态，模拟图片在父运行结束后被推进到删除流程。
		_, err = fixture.pool.Exec(
			ctx,
			`
			UPDATE ai_images
			SET status = 'delete_pending',
				delete_reason = '用户请求删除',
				delete_after = clock_timestamp() + INTERVAL '24 hours',
				next_cleanup_at = clock_timestamp() + INTERVAL '24 hours'
			WHERE id = $1::uuid
			`,
			inserted[0],
		)
		requireAIImageRepoNoError(t, err, "推进图片删除状态")

		afterBind := snapshotRunImages(t, fixture.pool, inserted)

		retried, err := fixture.runs.RetryMain(
			ctx,
			RetryMainAgentRunInput{
				UserID:          fixture.images.userID,
				ParentRequestID: parent.Run.RequestID,
				RequestID:       "retry_deleting_child_" + uuid.NewString(),
				BoundTTL:        72 * time.Hour,
			},
		)

		if retried != nil {
			t.Fatalf("删除流程中的图片不得创建重试运行")
		}

		requireAIImageRepoError(t, err, ErrAIImageNotBindable, "父运行图片进入删除流程")
		requireRunImagesUnchanged(
			t,
			fixture.pool,
			inserted,
			afterBind,
			"删除流程失败后的图片行",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})
}

// runImageCreateOutcome 汇总一次并发提问的结果。
type runImageCreateOutcome struct {
	turn *AgentRunTurn

	err error
}

// startRunImageCreates 用同一个开始屏障并发发起多次提问。
func startRunImageCreates(
	t *testing.T,
	fixture runImageFixture,
	inputs []struct {
		conversationID string
		requestID      string
		imageIDs       []string
	},
) []runImageCreateOutcome {
	t.Helper()

	start := make(chan struct{})
	outcomes := make(chan runImageCreateOutcome, len(inputs))

	for _, input := range inputs {
		go func(input struct {
			conversationID string
			requestID      string
			imageIDs       []string
		}) {
			<-start

			turn, err := createRunImagePending(
				t,
				fixture,
				input.conversationID,
				input.requestID,
				"并发提问",
				input.imageIDs,
				48*time.Hour,
			)

			outcomes <- runImageCreateOutcome{turn: turn, err: err}
		}(input)
	}

	close(start)

	collected := make([]runImageCreateOutcome, 0, len(inputs))

	for range inputs {
		select {
		case outcome := <-outcomes:
			collected = append(collected, outcome)
		case <-time.After(aiImageRepoWaitTimeout):
			t.Fatalf("并发提问未在限定时间内全部结束")
		}
	}

	return collected
}

// requireRunImageVersionDelta 断言图片版本恰好推进了给定步数。
func requireRunImageVersionDelta(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
	before int,
	expectedDelta int,
	label string,
) {
	t.Helper()

	after, ok := aiImageRepoLoadStored(t, pool, imageID)
	if !ok {
		t.Fatalf("%s：数据库中找不到图片行", label)
	}

	if after.version != before+expectedDelta {
		t.Fatalf(
			"%s：版本推进 %d 步，期望 %d 步",
			label,
			after.version-before,
			expectedDelta,
		)
	}
}

// TestAgentRunRepository_CreatePendingImageConcurrency 验证并发提问下的幂等与延期次数。
//
// 两个方向都用同一开始屏障触发，不靠睡眠猜顺序：
//   - 同一请求编号同一指纹：只能创建一个运行，另一个读回同一结果，图片只延期一次；
//   - 同一请求编号不同图片顺序：一个创建、一个指纹冲突，图片只延期一次；
//   - 输入顺序相反同时提问：两笔都成功，锁顺序按 UUID 升序不会死锁，引用各自按
//     调用方顺序落库，图片各延期一次。
func TestAgentRunRepository_CreatePendingImageConcurrency(t *testing.T) {
	t.Run("同一请求编号同一指纹并发", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-conc-same", 2)
		order := aiImageRepoReverseIDs(inserted)
		requestID := "run_conc_same_" + uuid.NewString()

		beforeVersions := make([]int, len(order))
		for index, imageID := range order {
			stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
			if !ok {
				t.Fatalf("数据库中找不到图片行")
			}

			beforeVersions[index] = stored.version
		}

		beforeSnapshots := snapshotRunImages(t, fixture.pool, order)

		outcomes := startRunImageCreates(
			t,
			fixture,
			[]struct {
				conversationID string
				requestID      string
				imageIDs       []string
			}{
				{
					conversationID: fixture.images.conversationID,
					requestID:      requestID,
					imageIDs:       order,
				},
				{
					conversationID: fixture.images.conversationID,
					requestID:      requestID,
					imageIDs:       order,
				},
			},
		)

		for _, outcome := range outcomes {
			requireAIImageRepoNoError(t, outcome.err, "同一指纹并发提问")
		}

		if outcomes[0].turn.Run.ID != outcomes[1].turn.Run.ID {
			t.Fatalf("同一请求编号必须返回同一次创建的运行")
		}

		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
		requireRunImagesOnUserMessageOnly(t, fixture.pool, outcomes[0].turn, order)

		for index, imageID := range order {
			requireAIImageRepoRowChangedOnly(
				t,
				fixture.pool,
				imageID,
				beforeSnapshots[index],
				[]string{
					"last_effective_bound_at",
					"expires_at",
					"updated_at",
					"version",
				},
				"并发同指纹后的图片行",
			)
			requireRunImageVersionDelta(
				t,
				fixture.pool,
				imageID,
				beforeVersions[index],
				1,
				"并发同指纹",
			)
		}
	})

	t.Run("同一请求编号不同图片顺序并发", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-conc-order", 2)
		order := aiImageRepoReverseIDs(inserted)
		requestID := "run_conc_order_" + uuid.NewString()

		beforeVersions := make([]int, len(order))
		for index, imageID := range order {
			stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
			if !ok {
				t.Fatalf("数据库中找不到图片行")
			}

			beforeVersions[index] = stored.version
		}

		outcomes := startRunImageCreates(
			t,
			fixture,
			[]struct {
				conversationID string
				requestID      string
				imageIDs       []string
			}{
				{
					conversationID: fixture.images.conversationID,
					requestID:      requestID,
					imageIDs:       order,
				},
				{
					conversationID: fixture.images.conversationID,
					requestID:      requestID,
					imageIDs:       []string{order[1], order[0]},
				},
			},
		)

		created := 0
		conflicted := 0

		var winner *AgentRunTurn

		for _, outcome := range outcomes {
			switch {
			case outcome.err == nil && outcome.turn != nil:
				created++
				winner = outcome.turn
			case errors.Is(outcome.err, ErrAgentRunRequestConflict):
				conflicted++
			default:
				t.Fatalf(
					"并发不同顺序只允许创建或指纹冲突，实际：%s",
					describeAIImageSchemaError(outcome.err),
				)
			}
		}

		if created != 1 || conflicted != 1 {
			t.Fatalf(
				"期望一次创建一次冲突，实际创建 %d 次、冲突 %d 次",
				created,
				conflicted,
			)
		}

		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)

		// 胜出者必须是两种提交顺序之一，且库里引用顺序与返回快照一致。
		winnerIDs := aiImageIDsOf(winner.Images)
		if !sameOrderedAIImageIDs(winnerIDs, order) &&
			!sameOrderedAIImageIDs(winnerIDs, []string{order[1], order[0]}) {
			t.Fatalf("胜出运行的图片顺序必须是本次提交的两种顺序之一")
		}

		requireRunImagesOnUserMessageOnly(t, fixture.pool, winner, winnerIDs)

		for index, imageID := range order {
			requireRunImageVersionDelta(
				t,
				fixture.pool,
				imageID,
				beforeVersions[index],
				1,
				"并发不同顺序",
			)
		}
	})

	t.Run("输入顺序相反同时提问不死锁", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-conc-opposite", 2)
		order := aiImageRepoReverseIDs(inserted)
		reversed := []string{order[1], order[0]}

		leftConversation := createRunImageConversation(t, fixture, "反向并发左")
		rightConversation := createRunImageConversation(t, fixture, "反向并发右")

		beforeVersions := make([]int, len(order))
		for index, imageID := range order {
			stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
			if !ok {
				t.Fatalf("数据库中找不到图片行")
			}

			beforeVersions[index] = stored.version
		}

		outcomes := startRunImageCreates(
			t,
			fixture,
			[]struct {
				conversationID string
				requestID      string
				imageIDs       []string
			}{
				{
					conversationID: leftConversation,
					requestID:      "run_conc_left_" + uuid.NewString(),
					imageIDs:       order,
				},
				{
					conversationID: rightConversation,
					requestID:      "run_conc_right_" + uuid.NewString(),
					imageIDs:       reversed,
				},
			},
		)

		byConversation := map[string]*AgentRunTurn{}

		for _, outcome := range outcomes {
			requireAIImageRepoNoError(t, outcome.err, "反向顺序并发提问")

			byConversation[outcome.turn.Run.ConversationID] = outcome.turn
		}

		leftTurn, leftOK := byConversation[leftConversation]
		rightTurn, rightOK := byConversation[rightConversation]

		if !leftOK || !rightOK {
			t.Fatalf("两笔并发提问都必须成功")
		}

		// 引用顺序各自跟随调用方语义顺序，不受 UUID 升序锁顺序影响。
		requireRunImagesOnUserMessageOnly(t, fixture.pool, leftTurn, order)
		requireRunImagesOnUserMessageOnly(t, fixture.pool, rightTurn, reversed)

		requireAgentRunRepositoryCounts(t, fixture.pool, leftConversation, 2, 1)
		requireAgentRunRepositoryCounts(t, fixture.pool, rightConversation, 2, 1)

		for index, imageID := range order {
			requireRunImageVersionDelta(
				t,
				fixture.pool,
				imageID,
				beforeVersions[index],
				2,
				"反向顺序两次绑定",
			)
		}
	})
}

// TestAgentRunRepository_CreatePendingImageBindingDeletionInterleaving 验证绑定与删除请求的交错方向。
//
// 方向一（绑定先提交）：提问事务先锁住图片，删除请求排队等待；提问提交后删除必须
// 看到已写入的引用并拒绝。方向二（删除先提交）：提问随后必须看到删除状态并拒绝，
// 不产生任何运行、消息或引用。两个方向都不使用睡眠猜顺序：方向一用暂停闸门把提问
// 事务精确停在写引用之前，再用锁等待证据确认删除请求已经排队。
func TestAgentRunRepository_CreatePendingImageBindingDeletionInterleaving(t *testing.T) {
	t.Run("绑定先提交则删除必须拒绝", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-conc-bind-first", 1)
		imageID := inserted[0]

		beforeSnapshot := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

		beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
		if !ok {
			t.Fatalf("数据库中找不到图片行")
		}

		resume, probePID := installRunImagePauseProbe(
			t,
			fixture.pool,
			fixture.images.conversationID,
		)

		outcomes := make(chan runImageCreateOutcome, 1)

		go func() {
			turn, err := createRunImagePending(
				t,
				fixture,
				fixture.images.conversationID,
				"run_conc_bind_first_"+uuid.NewString(),
				"绑定先提交提问",
				inserted,
				48*time.Hour,
			)

			outcomes <- runImageCreateOutcome{turn: turn, err: err}
		}()

		// 提问事务停在写引用之前，此时图片行锁已经持有。
		lockEvidence, observed := waitForAIImageRepoLockWait(
			t,
			fixture.pool,
			probePID,
			aiImageRepoWaitTimeout,
		)

		if !observed {
			t.Fatalf("未在限定时间内观察到提问事务停在暂停闸门上")
		}

		binderPID := lockEvidence.waiterPID

		if binderPID == 0 {
			t.Fatalf("锁等待证据缺少被阻塞的后端号")
		}

		type scheduleOutcome struct {
			result *ScheduleAIImageDeletionResult

			err error
		}

		scheduled := make(chan scheduleOutcome, 1)

		go func() {
			waitCtx, cancel := context.WithTimeout(
				context.Background(),
				aiImageRepoShortCtxTimeout,
			)
			defer cancel()

			result, err := fixture.images.repo.ScheduleDeletion(
				waitCtx,
				fixture.images.userID,
				imageID,
				"用户请求删除",
				24*time.Hour,
			)

			scheduled <- scheduleOutcome{result: result, err: err}
		}()

		// 删除请求必须排在提问事务后面等锁，而不是先跑完。
		deletionEvidence, queued := waitForAIImageRepoLockWait(
			t,
			fixture.pool,
			binderPID,
			aiImageRepoWaitTimeout,
		)

		if !queued {
			t.Fatalf("未在限定时间内观察到删除请求等待图片行锁")
		}

		if !deletionEvidence.waitsForRowLock {
			t.Fatalf("等待中的语句不是预期的加锁删除语句")
		}

		resume()

		var binding runImageCreateOutcome

		select {
		case binding = <-outcomes:
		case <-time.After(aiImageRepoWaitTimeout):
			t.Fatalf("释放暂停闸门后提问仍未结束")
		}

		requireAIImageRepoNoError(t, binding.err, "绑定先提交的提问")
		requireRunImagesOnUserMessageOnly(t, fixture.pool, binding.turn, inserted)

		select {
		case outcome := <-scheduled:
			if outcome.result != nil {
				t.Fatalf("被引用的图片不得返回排队结果")
			}

			requireAIImageRepoError(
				t,
				outcome.err,
				ErrAIImageInUse,
				"交错后的排队删除",
			)

		case <-time.After(aiImageRepoWaitTimeout):
			t.Fatalf("提问提交后删除请求仍未结束")
		}

		// 删除被拒后图片仍是 ready：只发生了那一次延期。
		requireAIImageRepoRowChangedOnly(
			t,
			fixture.pool,
			imageID,
			beforeSnapshot,
			[]string{
				"last_effective_bound_at",
				"expires_at",
				"updated_at",
				"version",
			},
			"交错后的图片行",
		)
		requireRunImageVersionDelta(
			t,
			fixture.pool,
			imageID,
			beforeStored.version,
			1,
			"绑定先提交",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			2,
			1,
		)
	})

	t.Run("删除先提交则绑定必须拒绝", func(t *testing.T) {
		fixture := newRunImageFixture(t)

		inserted := aiImageRepoInsertReadyImages(t, fixture.images, "req-conc-delete-first", 1)
		imageID := inserted[0]

		beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
		if !ok {
			t.Fatalf("数据库中找不到图片行")
		}

		// 先走真实的排队删除路径并提交，再发起提问。
		result, err := fixture.images.repo.ScheduleDeletion(
			context.Background(),
			fixture.images.userID,
			imageID,
			"用户请求删除",
			24*time.Hour,
		)
		requireAIImageRepoNoError(t, err, "排队删除")

		if result == nil || result.Image.Status != model.AIImageStatusDeletePending {
			t.Fatalf("排队删除必须把图片置为 delete_pending")
		}

		afterSchedule := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

		turn, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			"run_conc_delete_first_"+uuid.NewString(),
			"删除先提交提问",
			inserted,
			48*time.Hour,
		)

		if turn != nil {
			t.Fatalf("删除流程中的图片不得返回运行")
		}

		requireAIImageRepoError(t, err, ErrAIImageNotBindable, "删除先提交")
		requireAIImageRepoRowUnchanged(
			t,
			fixture.pool,
			imageID,
			afterSchedule,
			"删除先提交后的图片行",
		)
		requireRunImageVersionDelta(
			t,
			fixture.pool,
			imageID,
			beforeStored.version,
			1,
			"删除先提交",
		)
		requireAgentRunRepositoryCounts(
			t,
			fixture.pool,
			fixture.images.conversationID,
			0,
			0,
		)
	})
}

// TestAgentRunRepository_CreatePendingImageNonMainModes 验证旁路与复习路径不写图片引用。
//
// 这两条路径不经过主线提问入口：它们既不接受图片编号，也不会写 message_images，
// 读回来必须保持零引用。
func TestAgentRunRepository_CreatePendingImageNonMainModes(t *testing.T) {
	ctx := context.Background()

	t.Run("复习运行不写引用", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createReviewAgentRunFixture(t, pool)

		requestID := "run_nonmain_review_" + uuid.NewString()

		runID := insertReviewAgentRunRow(
			t,
			pool,
			reviewAgentRunSchemaRow(fixture, requestID),
		)

		var references int

		err := pool.QueryRow(
			ctx,
			`
			SELECT COUNT(*)
			FROM message_images AS ref
			JOIN messages AS message
				ON message.id = ref.message_id
			WHERE message.conversation_id = $1::uuid
			`,
			fixture.conversationID,
		).Scan(&references)
		requireAIImageRepoNoError(t, err, "统计复习会话引用")

		if references != 0 {
			t.Fatalf("复习会话不得有图片引用，实际 %d 条", references)
		}

		turn, err := NewAgentRunRepository(pool).GetByRequestID(ctx, requestID)
		requireAIImageRepoNoError(t, err, "读取复习运行")

		if turn.Run.ID != runID || turn.Images != nil {
			t.Fatalf("复习运行读取结果不正确：%+v", turn.Run)
		}
	})

	t.Run("旁路运行不写引用", func(t *testing.T) {
		pool := setupTestDB(t)

		sideUserID, sideConversationID, anchorID := createSideRepositoryFixture(
			t,
			pool,
			"run_nonmain_side",
		)
		sideRepository := NewSideInteractionRepository(pool)

		thread, _, err := sideRepository.CreateOrGetThread(
			ctx,
			sideUserID,
			sideConversationID,
			anchorID,
		)
		requireAIImageRepoNoError(t, err, "创建旁路线程")

		interaction, err := sideRepository.CreateInteraction(
			ctx,
			CreateSideInteractionInput{
				UserID:          sideUserID,
				SideThreadID:    thread.ID,
				RequestID:       "run_nonmain_side_" + thread.ID,
				QuestionContent: "旁路提问",
			},
		)
		requireAIImageRepoNoError(t, err, "创建旁路交互")

		var references int

		err = pool.QueryRow(
			ctx,
			`
			SELECT COUNT(*)
			FROM message_images AS ref
			JOIN messages AS message
				ON message.id = ref.message_id
			WHERE message.conversation_id = $1::uuid
			`,
			sideConversationID,
		).Scan(&references)
		requireAIImageRepoNoError(t, err, "统计旁路会话引用")

		if references != 0 {
			t.Fatalf("旁路会话不得有图片引用，实际 %d 条", references)
		}

		turn, err := NewAgentRunRepository(pool).GetByRequestID(
			ctx,
			interaction.Run.RequestID,
		)
		requireAIImageRepoNoError(t, err, "读取旁路运行")

		if turn.Run.Mode != model.AgentRunModeSide || turn.Images != nil {
			t.Fatalf("旁路运行读取结果不正确：%+v", turn.Run)
		}
	})
}

// ---------- 任务 13：历史图片与视觉分析安全读取 ----------

// createHistoryMessage 在会话里追加一条已完成消息。
func createHistoryMessage(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	sequenceNumber int64,
	role string,
	content string,
) string {
	t.Helper()

	return createAIConversationSchemaMessage(
		t,
		pool,
		conversationID,
		sequenceNumber,
		role,
		content,
		model.MessageStatusCompleted,
	)
}

// bindHistoryImage 按显式 ordinal 把一张图片绑定到消息上。
//
// 直接写 message_images 是为了构造 ordinal 与插入顺序不一致、以及助手消息
// 误挂图片这类异常输入；生产绑定路径由任务 6 的用例覆盖。
func bindHistoryImage(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	imageID string,
	ordinal int,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO message_images (message_id, image_id, ordinal)
		VALUES ($1::uuid, $2::uuid, $3)
		`,
		messageID,
		imageID,
		ordinal,
	)
	requireAIImageRepoNoError(t, err, "绑定消息图片")
}

// readHistoryPage 读取一页历史并要求成功。
func readHistoryPage(
	t *testing.T,
	fixture runImageFixture,
	limit int,
	offset int,
) *MessageListPage {
	t.Helper()

	page, err := fixture.runs.ListMessagesByConversation(
		context.Background(),
		fixture.images.conversationID,
		fixture.images.userID,
		limit,
		offset,
	)
	requireAIImageRepoNoError(t, err, "读取消息历史")

	return page
}

// requireHistoryItem 在历史页里按消息编号取出对应项。
func requireHistoryItem(
	t *testing.T,
	page *MessageListPage,
	messageID string,
) *MessageHistoryItem {
	t.Helper()

	for index := range page.Items {
		if page.Items[index].Message.ID == messageID {
			return &page.Items[index]
		}
	}

	t.Fatalf("历史页里没有消息 %s", messageID)

	return nil
}

// requireHistoryAvailability 断言一条消息的第一张图片的可见性。
func requireHistoryAvailability(
	t *testing.T,
	page *MessageListPage,
	messageID string,
	want string,
	label string,
) {
	t.Helper()

	item := requireHistoryItem(t, page, messageID)

	if len(item.Images) != 1 {
		t.Fatalf("%s：图片数量 = %d，期望 1", label, len(item.Images))
	}

	if item.Images[0].Availability != want {
		t.Fatalf(
			"%s：availability = %s，期望 %s",
			label,
			item.Images[0].Availability,
			want,
		)
	}
}

func TestAgentRunRepository_ListMessagesByConversationImageMetadata(t *testing.T) {
	fixture := newRunImageFixture(t)

	now := time.Now()

	messageID := createHistoryMessage(
		t,
		fixture.pool,
		fixture.images.conversationID,
		1,
		model.MessageRoleUser,
		"带三张图的问题",
	)
	assistantID := createHistoryMessage(
		t,
		fixture.pool,
		fixture.images.conversationID,
		2,
		model.MessageRoleAssistant,
		"回答带图问题",
	)

	availableID := insertRunImageRow(
		t, fixture, "history_ready", model.AIImageStatusReady, now,
	)
	expiredID := insertRunImageRow(
		t,
		fixture,
		"history_expired",
		model.AIImageStatusReady,
		now.Add(-48*time.Hour),
	)
	pendingID := insertRunImageRow(
		t,
		fixture,
		"history_pending",
		model.AIImageStatusDeletePending,
		now,
	)
	assistantImageID := insertRunImageRow(
		t, fixture, "history_assistant", model.AIImageStatusReady, now,
	)

	// 把三张图的编号固定成与 ordinal 顺序刻意相反的字节序：
	// available < expired < pending。随机编号会让"去掉 ordinal 排序"有一半概率
	// 仍碰巧给出期望顺序，断言就不可反证；固定后按编号排序必然得到不同顺序。
	// 此刻尚未绑定，ai_images 无触发器、只被 message_images 一列外键引用
	// （NO ACTION 的更新检查只约束被引用行），改写主键安全。
	const (
		availableImageID = "11111111-1111-4111-8111-111111111111"
		expiredImageID   = "22222222-2222-4222-8222-222222222222"
		pendingImageID   = "33333333-3333-4333-8333-333333333333"
	)

	rewriteRunImageID(t, fixture.pool, availableID, availableImageID)
	rewriteRunImageID(t, fixture.pool, expiredID, expiredImageID)
	rewriteRunImageID(t, fixture.pool, pendingID, pendingImageID)
	availableID = availableImageID
	expiredID = expiredImageID
	pendingID = pendingImageID

	// 故意按 2、3、1 绑定：对外顺序只能来自 ordinal，不能来自插入顺序或编号。
	bindHistoryImage(t, fixture.pool, messageID, availableID, 2)
	bindHistoryImage(t, fixture.pool, messageID, expiredID, 3)
	bindHistoryImage(t, fixture.pool, messageID, pendingID, 1)

	// 助手消息误挂图片引用：读取必须按角色过滤，不得把图片发给客户端。
	bindHistoryImage(t, fixture.pool, assistantID, assistantImageID, 1)

	imageIDs := []string{availableID, expiredID, pendingID, assistantImageID}
	snapshots := snapshotRunImages(t, fixture.pool, imageIDs)

	page := readHistoryPage(t, fixture, 20, 0)

	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("历史页总数 = %d，条数 = %d", page.Total, len(page.Items))
	}

	item := requireHistoryItem(t, page, messageID)

	if len(item.Images) != 3 {
		t.Fatalf("图片数量 = %d，期望 3", len(item.Images))
	}

	wantOrder := []string{pendingID, availableID, expiredID}
	wantAvailability := []string{
		MessageImageAvailabilityExpired,
		MessageImageAvailabilityAvailable,
		MessageImageAvailabilityExpired,
	}

	for index := range item.Images {
		image := item.Images[index]

		if image.ID != wantOrder[index] {
			t.Fatalf(
				"第 %d 张图片编号 = %s，期望 %s",
				index+1,
				image.ID,
				wantOrder[index],
			)
		}

		if image.Ordinal != index+1 {
			t.Fatalf("第 %d 张图片 ordinal = %d", index+1, image.Ordinal)
		}

		if image.Availability != wantAvailability[index] {
			t.Fatalf(
				"第 %d 张图片 availability = %s，期望 %s",
				index+1,
				image.Availability,
				wantAvailability[index],
			)
		}
	}

	available := item.Images[1]

	if available.OriginalFilename != "题目截图.png" ||
		available.MIMEType != "image/png" ||
		available.SizeBytes != 204800 ||
		available.Width != 1280 ||
		available.Height != 720 {
		t.Fatalf("图片基础元数据不正确：%+v", available)
	}

	if item.VisionAnalysis != nil {
		t.Fatal("没有视觉分析的消息不得返回该字段")
	}

	assistantItem := requireHistoryItem(t, page, assistantID)

	if len(assistantItem.Images) != 0 {
		t.Fatalf("助手消息不得返回图片，实际 %d 张", len(assistantItem.Images))
	}

	if assistantItem.VisionAnalysis != nil {
		t.Fatal("助手消息不得返回视觉分析")
	}

	// 历史读取不更新图片行：到期时间、版本和租约都必须逐列保持不变。
	requireRunImagesUnchanged(
		t, fixture.pool, imageIDs, snapshots, "历史读取",
	)
}

func TestAgentRunRepository_ListMessagesByConversationAvailabilityBoundaries(t *testing.T) {
	fixture := newRunImageFixture(t)

	now := time.Now()

	readyID := insertRunImageRow(
		t, fixture, "bound_ready", model.AIImageStatusReady, now,
	)
	boundaryID := insertRunImageRow(
		t, fixture, "bound_equal", model.AIImageStatusReady, now,
	)
	pastID := insertRunImageRow(
		t, fixture, "bound_past", model.AIImageStatusReady, now.Add(-48*time.Hour),
	)
	pendingID := insertRunImageRow(
		t, fixture, "bound_pending", model.AIImageStatusDeletePending, now,
	)
	deletingID := insertRunImageRow(
		t, fixture, "bound_deleting", model.AIImageStatusDeleting, now,
	)
	deletedID := insertRunImageRow(
		t, fixture, "bound_deleted", model.AIImageStatusDeleted, now,
	)

	// 到期时间恰好取数据库当前时间：读取事务的观察时间必然不早于它，
	// 因此必须严格判为 expired，而不是 available。
	_, err := fixture.pool.Exec(
		context.Background(),
		"UPDATE ai_images SET expires_at = now() WHERE id = $1::uuid",
		boundaryID,
	)
	requireAIImageRepoNoError(t, err, "把到期时间设为数据库当前时间")

	cases := []struct {
		label   string
		imageID string
		want    string
	}{
		{label: "就绪且未到期", imageID: readyID, want: MessageImageAvailabilityAvailable},
		{label: "到期时间等于观察时间", imageID: boundaryID, want: MessageImageAvailabilityExpired},
		{label: "已经过期", imageID: pastID, want: MessageImageAvailabilityExpired},
		{label: "删除排队中", imageID: pendingID, want: MessageImageAvailabilityExpired},
		{label: "删除中", imageID: deletingID, want: MessageImageAvailabilityExpired},
		{label: "已删除且对象键为空", imageID: deletedID, want: MessageImageAvailabilityExpired},
	}

	messageIDs := make([]string, 0, len(cases))

	for index, test := range cases {
		messageID := createHistoryMessage(
			t,
			fixture.pool,
			fixture.images.conversationID,
			int64(index+1),
			model.MessageRoleUser,
			"可见性用例："+test.label,
		)

		bindHistoryImage(t, fixture.pool, messageID, test.imageID, 1)
		messageIDs = append(messageIDs, messageID)
	}

	page := readHistoryPage(t, fixture, 20, 0)

	for index, test := range cases {
		requireHistoryAvailability(
			t,
			page,
			messageIDs[index],
			test.want,
			test.label,
		)
	}
}

func TestAgentRunRepository_ListMessagesByConversationVisionAnalysis(t *testing.T) {
	fixture := newAIImageRepoVisionFixture(t)
	repository := NewAgentRunRepository(fixture.pool)

	analysisJSON := `{"schema_version":"vision-analysis-v1","status":"sufficient",` +
		`"combined_problem_text":"已知 a<b 且 c>d&e","images":[],` +
		`"cross_image_notes":[],"uncertainties":[]}`

	saved, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		aiImageRepoVisionInput(
			t,
			fixture.messageID,
			fixture.runID,
			"求角 A 的度数",
			aiImageRepoVisionImages(0x2A, 0x3B),
			analysisJSON,
			"视觉状态：sufficient\n题目：求角 A 的度数",
			false,
		),
	)
	requireAIImageRepoNoError(t, err, "保存视觉分析")

	// 澄清回答消息：没有直接绑定图片，但确实已经持久化了一份分析。
	answerMessageID := fixture.addMessage(t, 2)
	answerRunID := fixture.addRun(t, answerMessageID)

	answerAnalysisJSON := `{"schema_version":"vision-analysis-v1","status":"sufficient",` +
		`"combined_problem_text":"回答里补充的条件","images":[],` +
		`"cross_image_notes":[],"uncertainties":[]}`

	_, err = fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		aiImageRepoVisionInput(
			t,
			answerMessageID,
			answerRunID,
			"回答里补充的条件",
			aiImageRepoVisionImages(0x7C),
			answerAnalysisJSON,
			"视觉状态：sufficient\n题目：回答里补充的条件",
			false,
		),
	)
	requireAIImageRepoNoError(t, err, "保存澄清回答消息的视觉分析")

	page, err := repository.ListMessagesByConversation(
		context.Background(),
		fixture.conversationID,
		fixture.userID,
		20,
		0,
	)
	requireAIImageRepoNoError(t, err, "读取消息历史")

	item := requireHistoryItem(t, page, fixture.messageID)

	if len(item.Images) != 0 {
		t.Fatal("该消息没有绑定图片，不得返回 images")
	}

	if item.VisionAnalysis == nil {
		t.Fatal("已持久化分析的消息必须返回 vision_analysis")
	}

	var decoded map[string]any

	requireAIImageRepoNoError(
		t,
		json.Unmarshal(item.VisionAnalysis, &decoded),
		"解析返回的视觉分析",
	)

	if decoded["status"] != "sufficient" {
		t.Fatalf("视觉分析内容不正确：%+v", decoded)
	}

	// 中文与 <、>、& 必须原样保留，不能被二次编码成字符串或实体。
	if decoded["combined_problem_text"] != "已知 a<b 且 c>d&e" {
		t.Fatalf("视觉分析文本被改写：%+v", decoded["combined_problem_text"])
	}

	// 只暴露分析对象本身：来源指纹、模型、投影和内部生命周期字段都不得出现。
	for _, forbidden := range []string{
		"compact_projection",
		"source_fingerprint",
		"model_name",
		"prompt_version",
		"agent_run_id",
		"object_key",
	} {
		if _, ok := decoded[forbidden]; ok {
			t.Fatalf("视觉分析不得包含内部字段 %s", forbidden)
		}
	}

	if saved.Analysis.MessageID != fixture.messageID {
		t.Fatal("保存结果与读取目标不一致")
	}

	answerItem := requireHistoryItem(t, page, answerMessageID)

	if len(answerItem.Images) != 0 {
		t.Fatal("澄清回答消息没有绑定图片，不得返回 images")
	}

	if answerItem.VisionAnalysis == nil {
		t.Fatal("澄清回答消息必须返回自己的视觉分析")
	}

	var answerDecoded map[string]any

	requireAIImageRepoNoError(
		t,
		json.Unmarshal(answerItem.VisionAnalysis, &answerDecoded),
		"解析澄清回答消息的视觉分析",
	)

	if answerDecoded["combined_problem_text"] != "回答里补充的条件" {
		t.Fatalf("两条消息的分析串了：%+v", answerDecoded)
	}
}

func TestAgentRunRepository_ListMessagesByConversationVisionAnalysisConflict(t *testing.T) {
	fixture := newAIImageRepoVisionFixture(t)
	repository := NewAgentRunRepository(fixture.pool)

	baseInput := aiImageRepoVisionBaseInput(t, fixture)

	_, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		baseInput,
	)
	requireAIImageRepoNoError(t, err, "保存第一条视觉分析")

	// 一条用户消息同时只允许一个运行；运行被保留期清理删除后分析保留、指针置空，
	// 之后重新读图会再产生一行。这里走的就是这条真实路径。
	_, err = fixture.pool.Exec(
		context.Background(),
		"DELETE FROM agent_runs WHERE id = $1::uuid",
		fixture.runID,
	)
	requireAIImageRepoNoError(t, err, "删除产生分析的运行")

	var orphanRunID *string

	err = fixture.pool.QueryRow(
		context.Background(),
		`
		SELECT agent_run_id::text
		FROM message_vision_analyses
		WHERE message_id = $1::uuid
		`,
		fixture.messageID,
	).Scan(&orphanRunID)
	requireAIImageRepoNoError(t, err, "读取分析的产生者指针")

	if orphanRunID != nil {
		t.Fatal("运行删除后分析的运行指针必须置空")
	}

	secondRunID := fixture.addRun(t, fixture.messageID)

	_, err = fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		aiImageRepoVisionInput(
			t,
			fixture.messageID,
			secondRunID,
			"求角 B 的度数",
			aiImageRepoVisionImages(0x51),
			`{"schema_version":"vision-analysis-v1","problem":"求角 B 的度数"}`,
			"视觉状态：sufficient\n题目：求角 B 的度数",
			false,
		),
	)
	requireAIImageRepoNoError(t, err, "保存第二条视觉分析")

	page, err := repository.ListMessagesByConversation(
		context.Background(),
		fixture.conversationID,
		fixture.userID,
		20,
		0,
	)

	if !errors.Is(err, ErrMessageHistoryAnalysisConflict) || page != nil {
		t.Fatalf("同一消息的多条分析必须返回稳定冲突，实际为：%v", err)
	}
}

func TestAgentRunRepository_ListMessagesByConversationVisionAnalysisIdenticalDuplicate(t *testing.T) {
	fixture := newAIImageRepoVisionFixture(t)
	repository := NewAgentRunRepository(fixture.pool)

	input := aiImageRepoVisionBaseInput(t, fixture)

	_, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		input,
	)
	requireAIImageRepoNoError(t, err, "保存第一条视觉分析")

	// 与冲突用例同一条真实路径：运行被清理后重新读图，产生第二条分析行。
	_, err = fixture.pool.Exec(
		context.Background(),
		"DELETE FROM agent_runs WHERE id = $1::uuid",
		fixture.runID,
	)
	requireAIImageRepoNoError(t, err, "删除产生分析的运行")

	secondRunID := fixture.addRun(t, fixture.messageID)

	// 内容完全相同、只是来源指纹不同：对外仍是同一份分析，不属于冲突。
	_, err = fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		aiImageRepoVisionInput(
			t,
			fixture.messageID,
			secondRunID,
			"求角 A 的度数",
			aiImageRepoVisionImages(0x11),
			string(input.AnalysisJSON),
			input.CompactProjection,
			false,
		),
	)
	requireAIImageRepoNoError(t, err, "保存内容相同的第二条视觉分析")

	page, err := repository.ListMessagesByConversation(
		context.Background(),
		fixture.conversationID,
		fixture.userID,
		20,
		0,
	)
	requireAIImageRepoNoError(t, err, "读取消息历史")

	item := requireHistoryItem(t, page, fixture.messageID)

	if item.VisionAnalysis == nil {
		t.Fatal("内容相同的重复分析仍必须返回一次")
	}
}

func TestAgentRunRepository_GetNextMainRecentContextSnapshotVisionContext(t *testing.T) {
	fixture := newRunImageFixture(t)

	projections := []string{
		"视觉状态：sufficient\n题目：第一轮的图",
		"视觉状态：needs_clarification\n题目：第二轮的图需要澄清",
	}

	messageIDs := make([]string, 0, len(projections))

	for index, projection := range projections {
		requestID := "history_vision_" + strconv.Itoa(index)

		pending, err := createRunImagePending(
			t,
			fixture,
			fixture.images.conversationID,
			requestID,
			"带图问题 "+strconv.Itoa(index+1),
			nil,
			0,
		)
		requireAIImageRepoNoError(t, err, "创建带图提问运行")

		started, err := fixture.runs.Start(
			context.Background(),
			pending.Run.ID,
			pending.Run.Version,
			pending.Run.CreatedAt.Add(time.Second),
		)
		requireAIImageRepoNoError(t, err, "启动带图提问运行")

		completed, err := fixture.runs.Complete(
			context.Background(),
			CompleteAgentRunInput{
				RunID:           started.ID,
				ExpectedVersion: started.Version,
				Content:         "回答 " + strconv.Itoa(index+1),
				FinishedAt:      started.StartedAt.Add(time.Second),
			},
		)
		requireAIImageRepoNoError(t, err, "完成带图提问运行")

		status := model.VisionAnalysisStatusSufficient
		if index == 1 {
			status = model.VisionAnalysisStatusNeedsClarification
		}

		fingerprint, err := ComputeVisionSourceFingerprint(
			VisionSourceFingerprintInput{
				MessageContent: pending.UserMessage.Content,
				Images:         aiImageRepoVisionImages(byte(0x30 + index)),
				ModelName:      aiImageRepoVisionModelName,
				PromptVersion:  aiImageRepoVisionPromptVersion,
				SchemaVersion:  aiImageRepoVisionSchemaVersion,
			},
		)
		requireAIImageRepoNoError(t, err, "构造预热用例指纹")

		_, err = fixture.images.repo.SaveMessageVisionAnalysis(
			context.Background(),
			SaveMessageVisionAnalysisInput{
				MessageID:         pending.UserMessage.ID,
				AgentRunID:        completed.ID,
				SourceFingerprint: fingerprint,
				Status:            status,
				ModelName:         aiImageRepoVisionModelName,
				PromptVersion:     aiImageRepoVisionPromptVersion,
				SchemaVersion:     aiImageRepoVisionSchemaVersion,
				AnalysisJSON: json.RawMessage(
					`{"schema_version":"vision-analysis-v1","problem":"` +
						strconv.Itoa(index+1) + `"}`,
				),
				CompactProjection: projection,
			},
		)
		requireAIImageRepoNoError(t, err, "保存预热用例的视觉分析")

		messageIDs = append(messageIDs, pending.UserMessage.ID)
	}

	// 第三轮没有任何视觉分析：纯文字轮次必须省略该字段。
	plainPending, err := createRunImagePending(
		t,
		fixture,
		fixture.images.conversationID,
		"history_vision_plain",
		"纯文字问题",
		nil,
		0,
	)
	requireAIImageRepoNoError(t, err, "创建纯文字提问运行")

	plainStarted, err := fixture.runs.Start(
		context.Background(),
		plainPending.Run.ID,
		plainPending.Run.Version,
		plainPending.Run.CreatedAt.Add(time.Second),
	)
	requireAIImageRepoNoError(t, err, "启动纯文字提问运行")

	plainCompleted, err := fixture.runs.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           plainStarted.ID,
			ExpectedVersion: plainStarted.Version,
			Content:         "纯文字回答",
			FinishedAt:      plainStarted.StartedAt.Add(time.Second),
		},
	)
	requireAIImageRepoNoError(t, err, "完成纯文字提问运行")

	snapshot, err := fixture.runs.GetNextMainRecentContextSnapshot(
		context.Background(),
		fixture.images.userID,
		fixture.images.conversationID,
		10,
	)
	requireAIImageRepoNoError(t, err, "读取下一轮预热快照")

	if snapshot.HasActiveRun || len(snapshot.Value.History) != 3 {
		t.Fatalf(
			"预热快照不正确：活跃运行 = %t，历史轮次 = %d",
			snapshot.HasActiveRun,
			len(snapshot.Value.History),
		)
	}

	for index, messageID := range messageIDs {
		turn := snapshot.Value.History[index]

		if turn.UserMessage.ID != messageID {
			t.Fatalf(
				"第 %d 轮用户消息 = %s，期望 %s",
				index+1,
				turn.UserMessage.ID,
				messageID,
			)
		}

		if turn.VisionContext == nil {
			t.Fatalf("第 %d 轮缺少视觉投影", index+1)
		}

		// 每轮只能携带自己运行产生的投影，不能串到另一轮的图上。
		if turn.VisionContext.CompactProjection != projections[index] {
			t.Fatalf(
				"第 %d 轮投影串轮：%s",
				index+1,
				turn.VisionContext.CompactProjection,
			)
		}

		wantStatus := cache.RuntimeVisionStatusSufficient
		if index == 1 {
			wantStatus = cache.RuntimeVisionStatusNeedsClarification
		}

		if turn.VisionContext.Status != wantStatus {
			t.Fatalf(
				"第 %d 轮状态 = %s，期望 %s",
				index+1,
				turn.VisionContext.Status,
				wantStatus,
			)
		}
	}

	plainTurn := snapshot.Value.History[2]

	if plainTurn.UserMessage.ID != plainPending.UserMessage.ID ||
		plainCompleted.AssistantMessageID == nil ||
		plainTurn.AssistantMessage.ID != *plainCompleted.AssistantMessageID {
		t.Fatal("纯文字轮次顺序不正确")
	}

	if plainTurn.VisionContext != nil {
		t.Fatalf(
			"纯文字轮次不得携带视觉上下文：%+v",
			plainTurn.VisionContext,
		)
	}
}

// TestAgentRunRepository_GetNextMainRecentContextSnapshotVisionContextRunMismatch
// 验证冻结关系：视觉分析必须同时绑定产生它的运行与用户消息。分析即使挂在
// 本轮用户消息上，只要生产者运行不是本轮运行，就不得进入预热历史。
func TestAgentRunRepository_GetNextMainRecentContextSnapshotVisionContextRunMismatch(
	t *testing.T,
) {
	fixture := newRunImageFixture(t)

	// 第一轮：正常的带图运行，随后被当成“另一条运行”的生产者指针。
	firstPending, err := createRunImagePending(
		t,
		fixture,
		fixture.images.conversationID,
		"history_mismatch_first",
		"第一轮带图问题",
		nil,
		0,
	)
	requireAIImageRepoNoError(t, err, "创建第一轮运行")

	firstStarted, err := fixture.runs.Start(
		context.Background(),
		firstPending.Run.ID,
		firstPending.Run.Version,
		firstPending.Run.CreatedAt.Add(time.Second),
	)
	requireAIImageRepoNoError(t, err, "启动第一轮运行")

	firstCompleted, err := fixture.runs.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           firstStarted.ID,
			ExpectedVersion: firstStarted.Version,
			Content:         "第一轮回答",
			FinishedAt:      firstStarted.StartedAt.Add(time.Second),
		},
	)
	requireAIImageRepoNoError(t, err, "完成第一轮运行")

	// 第二轮：分析挂在第二轮用户消息上，但 agent_run_id 故意指向第一轮运行。
	secondPending, err := createRunImagePending(
		t,
		fixture,
		fixture.images.conversationID,
		"history_mismatch_second",
		"第二轮带图问题",
		nil,
		0,
	)
	requireAIImageRepoNoError(t, err, "创建第二轮运行")

	secondStarted, err := fixture.runs.Start(
		context.Background(),
		secondPending.Run.ID,
		secondPending.Run.Version,
		secondPending.Run.CreatedAt.Add(time.Second),
	)
	requireAIImageRepoNoError(t, err, "启动第二轮运行")

	_, err = fixture.runs.Complete(
		context.Background(),
		CompleteAgentRunInput{
			RunID:           secondStarted.ID,
			ExpectedVersion: secondStarted.Version,
			Content:         "第二轮回答",
			FinishedAt:      secondStarted.StartedAt.Add(time.Second),
		},
	)
	requireAIImageRepoNoError(t, err, "完成第二轮运行")

	// 生产写入路径用 candidate CTE 断言“分析绑定的是本运行的用户消息”，
	// 拒绝这种错配；这里直接落表，复现运行被删除后 agent_run_id 置空、
	// 分析仍留在旧消息上这类历史数据错配。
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
		secondPending.UserMessage.ID,
		firstCompleted.ID,
		[]byte("0123456789abcdef0123456789abcdef"),
		string(model.VisionAnalysisStatusSufficient),
		aiImageRepoVisionModelName,
		aiImageRepoVisionPromptVersion,
		aiImageRepoVisionSchemaVersion,
		`{"schema_version":"vision-analysis-v1","problem":"mismatch"}`,
		"视觉状态：sufficient\n题目：不该串到第二轮的图",
	); err != nil {
		t.Fatalf("落错配视觉分析：%v", err)
	}

	snapshot, err := fixture.runs.GetNextMainRecentContextSnapshot(
		context.Background(),
		fixture.images.userID,
		fixture.images.conversationID,
		10,
	)
	requireAIImageRepoNoError(t, err, "读取错配用例预热快照")

	if len(snapshot.Value.History) != 2 {
		t.Fatalf(
			"错配用例预热轮次 = %d，期望 2",
			len(snapshot.Value.History),
		)
	}

	for index, turn := range snapshot.Value.History {
		if turn.VisionContext != nil {
			t.Fatalf(
				"第 %d 轮在运行与消息不匹配时仍带出投影：%+v",
				index+1,
				turn.VisionContext,
			)
		}
	}
}

// ---------------------------------------------------------------------------
// 任务 15 补修：首次返回事实、继承比较与完成收口
// ---------------------------------------------------------------------------

// agentRunDualRequestID 生成一个本用例专属的请求编号。
func agentRunDualRequestID(t *testing.T) string {
	t.Helper()
	return "req_" + dualPathSchemaRandomHex(t, 8)
}

// agentRunMessageContent 读取一条消息的正文与状态（全量测试库版本）。
func agentRunMessageContent(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
) (string, string) {
	t.Helper()

	var content, status string
	if err := pool.QueryRow(
		context.Background(),
		`SELECT content, status FROM messages WHERE id = $1::uuid`,
		messageID,
	).Scan(&content, &status); err != nil {
		t.Fatalf("读取消息失败：%s", describeDualPathSchemaError(err))
	}
	return content, status
}

// agentRunCreateConversation 建立一条属于给定用户的新会话。
func agentRunCreateConversation(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	title string,
) string {
	t.Helper()

	conversation := createConversationRepositoryRecord(
		t,
		NewConversationRepository(pool),
		userID,
		title,
	)
	return conversation.ID
}

// agentRunCreatePendingWithAnswerMode 按给定回答模式创建一次普通主线提问。
func agentRunCreatePendingWithAnswerMode(
	t *testing.T,
	repo *AgentRunRepository,
	conversationID string,
	userID string,
	answerMode *string,
) *AgentRunTurn {
	t.Helper()

	turn, err := repo.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        agentRunDualRequestID(t),
		UserContent:      "求：首次返回事实。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
		AnswerMode:       answerMode,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}
	return turn
}

// agentRunFailTurn 把一条运行驱动到 failed（重试的合法父状态）。
func agentRunFailTurn(
	t *testing.T,
	repo *AgentRunRepository,
	turn *AgentRunTurn,
) {
	t.Helper()

	ctx := context.Background()
	startedAt := turn.Run.CreatedAt.Add(time.Second)
	running, err := repo.Start(ctx, turn.Run.ID, turn.Run.Version, startedAt)
	if err != nil {
		t.Fatalf("启动运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.Fail(ctx, FailAgentRunInput{
		RunID:           running.ID,
		ExpectedVersion: running.Version,
		FinishedAt:      startedAt.Add(time.Second),
		ErrorCode:       "runtime_unavailable",
		ErrorMessage:    "AI 回答失败，请重试",
	}); err != nil {
		t.Fatalf("置运行失败失败：%s", describeDualPathSchemaError(err))
	}
}

// TestAgentRunRepository_FirstReturnFactsAreComplete 断言**首次返回**（普通创建、
// 重试、通用继续）返回的运行对象就带齐已保存的准入事实与来源关系。
//
// 这些事实只在同一条 `UPDATE ... RETURNING` 里读回：既不凭请求参数伪造，
// 也不在 COMMIT 之后另开一次读回制造新的不确定窗口。
func TestAgentRunRepository_FirstReturnFactsAreComplete(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_first_facts")
	askConversationID := agentRunCreateConversation(t, pool, userID, "首次返回事实")
	legacyConversationID := agentRunCreateConversation(t, pool, userID, "legacy 首次返回")

	answerMode := model.AnswerModeAuto

	// ① 普通创建：首次返回必须带本次保存的回答模式。
	turn := agentRunCreatePendingWithAnswerMode(
		t, repo, askConversationID, userID, &answerMode,
	)
	if turn.Run.AnswerMode == nil || *turn.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatalf("首次创建返回必须带已保存的回答模式：%v", turn.Run.AnswerMode)
	}
	// 只声明"按新能力准入"：execution_path / result_kind 只在完成时写入，
	// 首次返回绝不允许把它们预先编出来。
	if turn.Run.ExecutionPath != nil || turn.Run.ResultKind != nil ||
		turn.Run.CheckStrength != nil || turn.Run.TerminationReason != nil ||
		turn.Run.AuthoritativeMessageID != nil {
		t.Fatal("首次创建不得预先写出结果事实")
	}
	if turn.Run.SourceRunID != nil {
		t.Fatal("普通提问不得带来源关系")
	}

	// ② 同事实 replay：逐字返回同一份事实。
	replayed, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   askConversationID,
		UserID:           userID,
		RequestID:        turn.Run.RequestID,
		UserContent:      "求：首次返回事实。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
		AnswerMode:       &answerMode,
	})
	if err != nil {
		t.Fatalf("同事实重放必须被接受：%s", describeDualPathSchemaError(err))
	}
	if replayed.Run.ID != turn.Run.ID {
		t.Fatalf("重放必须返回同一条运行：%s / %s", replayed.Run.ID, turn.Run.ID)
	}
	if replayed.Run.AnswerMode == nil || *replayed.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatalf("重放返回必须带回答模式：%v", replayed.Run.AnswerMode)
	}

	// ③ 后续权威读取必须与首次返回一致。
	stored, err := repo.GetByRequestID(ctx, turn.Run.RequestID)
	if err != nil {
		t.Fatalf("读取运行失败：%s", describeDualPathSchemaError(err))
	}
	if stored.Run.AnswerMode == nil || *stored.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatal("后续读取必须与首次返回一致")
	}
	if stored.Run.ID != turn.Run.ID || stored.Run.Version != turn.Run.Version {
		t.Fatal("后续读取的身份与版本必须与首次返回一致")
	}

	// ④ 重试：子运行必须继承父运行的准入事实。
	agentRunFailTurn(t, repo, turn)
	child, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: turn.Run.RequestID,
		RequestID:       agentRunDualRequestID(t),
		DualPathEnabled: true,
	})
	if err != nil {
		t.Fatalf("重试失败：%s", describeDualPathSchemaError(err))
	}
	if child.Run.AnswerMode == nil || *child.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatalf("重试首次返回必须继承回答模式：%v", child.Run.AnswerMode)
	}
	if child.Run.RetryOfRunID == nil || *child.Run.RetryOfRunID != turn.Run.ID {
		t.Fatal("重试首次返回必须带父运行引用")
	}

	// ⑤ legacy 对照：未按新能力准入的运行，首次返回与后续读取都保持未知。
	legacy := agentRunCreatePendingWithAnswerMode(
		t, repo, legacyConversationID, userID, nil,
	)
	if legacy.Run.AnswerMode != nil {
		t.Fatalf("legacy 运行的回答模式必须保持未知：%v", legacy.Run.AnswerMode)
	}
	legacyStored, err := repo.GetByRequestID(ctx, legacy.Run.RequestID)
	if err != nil {
		t.Fatalf("读取 legacy 运行失败：%s", describeDualPathSchemaError(err))
	}
	if legacyStored.Run.AnswerMode != nil {
		t.Fatal("legacy 运行后续读取必须保持未知")
	}
}

// TestAgentRunRepository_ContinuationFirstReturnCarriesSource 断言通用继续的
// **首次返回**就带来源关系，且与后续权威读取一致。
func TestAgentRunRepository_ContinuationFirstReturnCarriesSource(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_cont_first")
	conversationID := agentRunCreateConversation(t, pool, userID, "继续首次返回")

	sourceTurn := agentRunCreatePendingWithAnswerMode(
		t, repo, conversationID, userID, nil,
	)
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(
			sourceTurn.Run.ID, sourceTurn.Run.Version, "请补充范围。",
		),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}

	continuation, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			ConversationID:   conversationID,
			UserID:           userID,
			RequestID:        agentRunDualRequestID(t),
			UserContent:      "范围是 0 到 10。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	)
	if err != nil {
		t.Fatalf("通用继续必须被接受：%s", describeDualPathSchemaError(err))
	}

	if continuation.Run.SourceRunID == nil ||
		*continuation.Run.SourceRunID != sourceTurn.Run.ID {
		t.Fatalf("通用继续首次返回必须带来源关系：%v", continuation.Run.SourceRunID)
	}
	if continuation.Run.AnswerMode == nil ||
		*continuation.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatalf("通用继续首次返回必须带回答模式：%v", continuation.Run.AnswerMode)
	}

	stored, err := repo.GetByRequestID(ctx, continuation.Run.RequestID)
	if err != nil {
		t.Fatalf("读取继续运行失败：%s", describeDualPathSchemaError(err))
	}
	if stored.Run.SourceRunID == nil || *stored.Run.SourceRunID != sourceTurn.Run.ID {
		t.Fatal("后续权威读取的来源关系必须与首次返回一致")
	}
	if stored.Run.AnswerMode == nil || *stored.Run.AnswerMode != model.AnswerModeAuto {
		t.Fatal("后续权威读取的回答模式必须与首次返回一致")
	}
}

// TestAgentRunRepository_RetryRejectsTamperedInheritance 断言**继承事实被改动**
// 的运行不能被当作同一次重试重放：必须按冲突处理，而不是静默复用。
//
// 这里只改写子运行继承来的 answer_mode（NULL 与非 NULL 的差别也是差别），
// 其余字段保持不变，确保失败只可能来自继承比较。
func TestAgentRunRepository_RetryRejectsTamperedInheritance(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_retry_tamper")
	conversationID := agentRunCreateConversation(t, pool, userID, "重试继承比较")

	answerMode := model.AnswerModeAuto

	parent := agentRunCreatePendingWithAnswerMode(
		t, repo, conversationID, userID, &answerMode,
	)
	agentRunFailTurn(t, repo, parent)

	requestID := agentRunDualRequestID(t)
	child, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       requestID,
		DualPathEnabled: true,
	})
	if err != nil {
		t.Fatalf("重试失败：%s", describeDualPathSchemaError(err))
	}

	// 先做**正控制**：未改动时同事实重放必须成功。
	replayed, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       requestID,
		DualPathEnabled: true,
	})
	if err != nil {
		t.Fatalf("同事实重放必须被接受：%s", describeDualPathSchemaError(err))
	}
	if replayed.Run.ID != child.Run.ID {
		t.Fatal("同事实重放必须返回同一条子运行")
	}

	// 反证：把子运行继承来的回答模式改掉（auto → deep）。
	if _, err := pool.Exec(
		ctx,
		`UPDATE agent_runs SET answer_mode = $2 WHERE id = $1::uuid`,
		child.Run.ID,
		model.AnswerModeDeep,
	); err != nil {
		t.Fatalf("改写继承事实失败：%s", describeDualPathSchemaError(err))
	}

	if _, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       requestID,
		DualPathEnabled: true,
	}); !errors.Is(err, ErrAgentRunRequestConflict) {
		t.Fatalf("继承事实被改动必须按冲突处理，实际 %v", err)
	}
}

// TestAgentRunRepository_FinalizeKeepsKnownZeroAndFalse 断言**已知的 0 与 false**
// 不会被塌成未知：真正保存的是"已知为零"，不是"没有值"。
func TestAgentRunRepository_FinalizeKeepsKnownZeroAndFalse(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_known_zero")
	conversationID := agentRunCreateConversation(t, pool, userID, "已知零与假")

	turn := agentRunCreatePendingWithAnswerMode(t, repo, conversationID, userID, nil)

	zero := 0
	var zeroTokens int64
	estimated := false
	input := answerFinalizeInput(turn.Run.ID, turn.Run.Version, "结论：0。")
	input.SolverTurnsStarted = &zero
	input.ModelRequestsStarted = &zero
	input.ToolCallsStarted = &zero
	input.VerificationTurnsStarted = &zero
	input.RevisionCount = &zero
	input.ChargedTokens = &zeroTokens
	input.UsageEstimated = &estimated

	if _, err := repo.FinalizeMainRun(ctx, input); err != nil {
		t.Fatalf("完成运行失败：%s", describeDualPathSchemaError(err))
	}

	metadata, err := repo.GetDualPathRunMetadata(ctx, turn.Run.ID)
	if err != nil {
		t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
	}

	if metadata.SolverTurnsStarted == nil || *metadata.SolverTurnsStarted != 0 {
		t.Fatal("已知的 0 轮求解必须保持为已知的 0")
	}
	if metadata.ModelRequestsStarted == nil || *metadata.ModelRequestsStarted != 0 {
		t.Fatal("已知的 0 次模型请求必须保持为已知的 0")
	}
	if metadata.ToolCallsStarted == nil || *metadata.ToolCallsStarted != 0 {
		t.Fatal("已知的 0 次工具调用必须保持为已知的 0")
	}
	if metadata.VerificationTurnsStarted == nil || *metadata.VerificationTurnsStarted != 0 {
		t.Fatal("已知的 0 轮核查必须保持为已知的 0")
	}
	if metadata.RevisionCount == nil || *metadata.RevisionCount != 0 {
		t.Fatal("已知的 0 次修正必须保持为已知的 0")
	}
	if metadata.ChargedTokens == nil || *metadata.ChargedTokens != 0 {
		t.Fatal("已知的 0 令牌必须保持为已知的 0")
	}
	if metadata.UsageEstimated == nil || *metadata.UsageEstimated {
		t.Fatal("已知的 false 必须保持为已知的 false")
	}
}

// TestAgentRunRepository_StaleFinalizeKeepsWinner 断言**迟到的完成**不会覆盖
// 赢家：用完成前的旧版本再次完成必须冲突，且赢家的事实一个字节都不变。
func TestAgentRunRepository_StaleFinalizeKeepsWinner(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_stale_winner")
	conversationID := agentRunCreateConversation(t, pool, userID, "迟到完成")

	turn := agentRunCreatePendingWithAnswerMode(t, repo, conversationID, userID, nil)

	const winnerBody = "赢家的正文"

	winner, err := repo.FinalizeMainRun(
		ctx,
		answerFinalizeInput(turn.Run.ID, turn.Run.Version, winnerBody),
	)
	if err != nil {
		t.Fatalf("赢家完成失败：%s", describeDualPathSchemaError(err))
	}

	// 迟到者：拿着**完成之前**的版本再试一次。
	staleInput := answerFinalizeInput(turn.Run.ID, turn.Run.Version, "迟到者的正文")
	if _, err := repo.FinalizeMainRun(ctx, staleInput); !errors.Is(
		err,
		ErrAgentRunStateConflict,
	) {
		t.Fatalf("旧版本的完成必须按冲突处理，实际 %v", err)
	}

	content, status := agentRunMessageContent(t, pool, turn.AssistantMessage.ID)
	if content != winnerBody || status != model.MessageStatusCompleted {
		t.Fatalf("赢家的权威正文被改写：content=%q status=%q", content, status)
	}

	metadata, err := repo.GetDualPathRunMetadata(ctx, turn.Run.ID)
	if err != nil {
		t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
	}
	if metadata.Status != model.AgentRunStatusCompleted {
		t.Fatalf("赢家的终态被改写：%s", metadata.Status)
	}

	var version int
	if err := pool.QueryRow(
		ctx,
		`SELECT version FROM agent_runs WHERE id = $1::uuid`,
		turn.Run.ID,
	).Scan(&version); err != nil {
		t.Fatalf("读取版本失败：%s", describeDualPathSchemaError(err))
	}
	if version != winner.Version {
		t.Fatalf("赢家的版本被改写：期望 %d，实际 %d", winner.Version, version)
	}
}

// TestAgentRunRepository_RetryParentLookupErrorClassification 断言父运行查询的
// **真实错误**先于归属判定被分类：加锁等待与请求取消都不能被谎报成"不存在"。
func TestAgentRunRepository_RetryParentLookupErrorClassification(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAgentRunRepository(pool)
	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "run_retry_lookup")
	conversationID := agentRunCreateConversation(t, pool, userID, "重试查询分类")

	// ① 不存在：父运行查询确实查不到，必须按不存在返回。
	if _, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: agentRunDualRequestID(t),
		RequestID:       agentRunDualRequestID(t),
		DualPathEnabled: true,
	}); !errors.Is(err, ErrAgentRunNotFound) {
		t.Fatalf("不存在的父运行必须按不存在处理，实际 %v", err)
	}

	parent := agentRunCreatePendingWithAnswerMode(t, repo, conversationID, userID, nil)
	agentRunFailTurn(t, repo, parent)

	// ② 请求取消：另一个事务持有父运行行锁，本请求在等待中取消。
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("建立持有事务失败：%s", describeDualPathSchemaError(err))
	}
	defer func() { _ = holder.Rollback(ctx) }()

	var lockedID string
	if err := holder.QueryRow(
		ctx,
		`SELECT id::text FROM agent_runs WHERE id = $1::uuid FOR UPDATE`,
		parent.Run.ID,
	).Scan(&lockedID); err != nil {
		t.Fatalf("锁定父运行失败：%s", describeDualPathSchemaError(err))
	}

	cancelCtx, cancelRequest := context.WithCancel(ctx)
	cancelled := make(chan struct{})
	go func() {
		defer close(cancelled)
		time.Sleep(200 * time.Millisecond)
		cancelRequest()
	}()

	_, err = repo.RetryMain(cancelCtx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       agentRunDualRequestID(t),
		DualPathEnabled: true,
	})
	<-cancelled

	if err == nil {
		t.Fatal("等待中被取消必须报错")
	}
	if errors.Is(err, ErrAgentRunNotFound) {
		t.Fatalf("等待中被取消不得谎报成不存在：%v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("等待中被取消必须保留取消归因，实际 %v", err)
	}

	// ③ 加锁等待超时：锁仍被持有且不取消，到达有界上限后必须按准入超时收口。
	if _, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       agentRunDualRequestID(t),
		DualPathEnabled: true,
	}); !errors.Is(err, ErrAgentRunAdmissionTimeout) {
		t.Fatalf("加锁等待超时必须按准入超时收口，实际 %v", err)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("释放持有事务失败：%s", describeDualPathSchemaError(err))
	}

	// ④ 正控制：锁释放之后同一重试必须成功，证明上面的红不是环境使坏。
	if _, err := repo.RetryMain(ctx, RetryMainAgentRunInput{
		UserID:          userID,
		ParentRequestID: parent.Run.RequestID,
		RequestID:       agentRunDualRequestID(t),
		DualPathEnabled: true,
	}); err != nil {
		t.Fatalf("锁释放后重试必须成功：%s", describeDualPathSchemaError(err))
	}
}

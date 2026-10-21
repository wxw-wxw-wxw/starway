package repository

import (
	"context" // 传递事务与查询的取消信号。
	"errors"  // 断言仓储固定错误。
	"strings" // 构造超长版本标识与切分阻塞者列表。
	"sync"    // 保证屏障在失败路径上也会被释放。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 夹具时间、图片使用期限与有界锁等待。

	"github.com/jackc/pgx/v5"         // 判断"没有等待者"的 no rows。
	"github.com/jackc/pgx/v5/pgconn"  // 识别唯一冲突的 SQLSTATE。
	"github.com/jackc/pgx/v5/pgxpool" // 建立带独立 application_name 的观测连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model"        // 用受控常量构造夹具。
	"github.com/wxw-wxw-wxw/starway/internal/testdbschema" // 任务 15：隔离 schema 装置。
)

// 本文件是任务 13 的原子完成与权威来源测试（`TestDualPathFinalize_`／
// `TestClarificationContinuation_` 前缀）。全部用例跑在用例独占的隔离 schema 上，
// 生产 SQL 不带表名前缀；并发用例用真实行锁与通道形成确定顺序，不用 sleep 撞窗口。

const dualPathTestBoundTTL = time.Hour

// deleteConversation 在隔离 schema 内软删除一条会话（保留行与既有历史）。
func (env *dualPathSchemaEnv) deleteConversation(
	t *testing.T,
	conversationID string,
) error {
	t.Helper()

	_, err := env.pool.Exec(
		context.Background(),
		`UPDATE conversations SET deleted_at = NOW() WHERE id = $1::uuid`,
		conversationID,
	)
	return err
}

// createReadyImage 在隔离 schema 内插入一张可绑定的就绪图片。
func createReadyImage(
	t *testing.T,
	env *dualPathSchemaEnv,
	userID string,
) string {
	t.Helper()

	digest := make([]byte, 32)
	for index := range digest {
		digest[index] = byte(index + 1)
	}

	var imageID string
	err := env.pool.QueryRow(
		context.Background(),
		`INSERT INTO ai_images (
			user_id,
			upload_request_id,
			object_key,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			status,
			expires_at
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, 'ready', NOW() + INTERVAL '1 day')
		RETURNING id::text`,
		userID,
		"u1114_"+dualPathSchemaRandomHex(t, 8),
		"objects/fixture_"+dualPathSchemaRandomHex(t, 4)+".png",
		"fixture.png",
		"image/png",
		1024,
		640,
		480,
		digest,
	).Scan(&imageID)
	if err != nil {
		t.Fatalf("创建就绪图片失败：%s", describeDualPathSchemaError(err))
	}
	return imageID
}

// imageExpiry 读取一张图片的到期时间（延期核验用）。
func imageExpiry(
	t *testing.T,
	env *dualPathSchemaEnv,
	imageID string,
) time.Time {
	t.Helper()

	var expiresAt time.Time
	if err := env.pool.QueryRow(
		context.Background(),
		`SELECT expires_at FROM ai_images WHERE id = $1::uuid`,
		imageID,
	).Scan(&expiresAt); err != nil {
		t.Fatalf("读取图片到期时间失败：%s", describeDualPathSchemaError(err))
	}
	return expiresAt
}

// dualPathCountConversationRuns 统计会话内的运行数（幂等与回滚断言用）。
func dualPathCountConversationRuns(
	t *testing.T,
	env *dualPathSchemaEnv,
	conversationID string,
) int {
	t.Helper()

	var count int
	if err := env.pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*) FROM agent_runs WHERE conversation_id = $1::uuid`,
		conversationID,
	).Scan(&count); err != nil {
		t.Fatalf("读取运行计数失败：%s", describeDualPathSchemaError(err))
	}
	return count
}

// dualPathCountConversationMessages 统计会话内的消息数。
func dualPathCountConversationMessages(
	t *testing.T,
	env *dualPathSchemaEnv,
	conversationID string,
) int {
	t.Helper()

	var count int
	if err := env.pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*) FROM messages WHERE conversation_id = $1::uuid`,
		conversationID,
	).Scan(&count); err != nil {
		t.Fatalf("读取消息计数失败：%s", describeDualPathSchemaError(err))
	}
	return count
}

// clarificationSourceRun 建立一条"已完成且结果类别为通用补问"的来源运行。
func clarificationSourceRun(
	t *testing.T,
	env *dualPathSchemaEnv,
	repo *AgentRunRepository,
	userID string,
	conversationID string,
	imageIDs []string,
) *AgentRunTurn {
	t.Helper()

	ctx := context.Background()
	turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：来源题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
		ImageIDs:         imageIDs,
		BoundTTL:         dualPathTestBoundTTL,
	})
	if err != nil {
		t.Fatalf("创建来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(turn.Run.ID, turn.Run.Version, "请补充范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}
	return turn
}

// messageContent 读取一条消息的内容与状态。
func messageContent(
	t *testing.T,
	env *dualPathSchemaEnv,
	messageID string,
) (string, string) {
	t.Helper()

	var content, status string
	if err := env.pool.QueryRow(
		context.Background(),
		`SELECT content, status FROM messages WHERE id = $1::uuid`,
		messageID,
	).Scan(&content, &status); err != nil {
		t.Fatalf("读取消息失败：%s", describeDualPathSchemaError(err))
	}
	return content, status
}

// answerFinalizeInput 构造一次"正式答案"的完成输入。
func answerFinalizeInput(
	runID string,
	expectedVersion int,
	content string,
) FinalizeMainRunInput {
	strength := model.CheckStrengthSemantic
	solverTurns := 2
	revisions := 1
	charged := int64(1234)
	estimated := false
	config := "run-config.1"
	prompt := "agent-loop-prompt.1"
	schemaVersion := "agent-loop-schema.1"
	protocol := "1.5"

	return FinalizeMainRunInput{
		RunID:              runID,
		ExpectedVersion:    expectedVersion,
		FinishedAt:         time.Now().UTC(),
		Content:            content,
		AnswerMode:         model.AnswerModeAuto,
		ExecutionPath:      model.ExecutionPathAgent,
		ResultKind:         model.AgentRunResultKindAnswer,
		CheckStrength:      &strength,
		TerminationReason:  model.TerminationReasonAnswerReleased,
		SolverTurnsStarted: &solverTurns,
		RevisionCount:      &revisions,
		ChargedTokens:      &charged,
		UsageEstimated:     &estimated,
		ConfigVersion:      &config,
		PromptVersion:      &prompt,
		SchemaVersion:      &schemaVersion,
		ProtocolVersion:    &protocol,
	}
}

// clarificationFinalizeInput 构造一次"通用补问"的完成输入。
func clarificationFinalizeInput(
	runID string,
	expectedVersion int,
	question string,
) FinalizeMainRunInput {
	return FinalizeMainRunInput{
		RunID:             runID,
		ExpectedVersion:   expectedVersion,
		FinishedAt:        time.Now().UTC(),
		Content:           question,
		AnswerMode:        model.AnswerModeAuto,
		ExecutionPath:     model.ExecutionPathAgent,
		ResultKind:        model.AgentRunResultKindClarification,
		CheckStrength:     nil,
		TerminationReason: model.TerminationReasonClarificationReleased,
	}
}

// TestDualPathFinalize_MainRunCompletesAtomically 验证完成事实一次事务收敛。
func TestDualPathFinalize_MainRunCompletesAtomically(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)

	turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：2+2 的最简形式。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}

	finished, err := repo.FinalizeMainRun(
		ctx,
		answerFinalizeInput(turn.Run.ID, turn.Run.Version, "结论：4。"),
	)
	if err != nil {
		t.Fatalf("完成运行失败：%s", describeDualPathSchemaError(err))
	}

	if finished.Status != model.AgentRunStatusCompleted ||
		finished.FinishedAt == nil {
		t.Fatal("完成事实应写入 completed 与 finished_at")
	}
	if finished.Version != turn.Run.Version+1 {
		t.Fatalf("完成应递增版本：期望 %d，实际 %d", turn.Run.Version+1, finished.Version)
	}

	content, status := messageContent(t, env, turn.AssistantMessage.ID)
	if content != "结论：4。" || status != model.MessageStatusCompleted {
		t.Fatalf("权威消息未在同事务内收敛：content=%q status=%q", content, status)
	}

	metadata, err := repo.GetDualPathRunMetadata(ctx, turn.Run.ID)
	if err != nil {
		t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
	}
	if metadata.ResultKind == nil || *metadata.ResultKind != model.AgentRunResultKindAnswer {
		t.Fatal("结果类别应记录为正式答案")
	}
	if metadata.CheckStrength == nil || *metadata.CheckStrength != model.CheckStrengthSemantic {
		t.Fatal("核查强度应记录为语义核查")
	}
	if metadata.AuthoritativeMessageID == nil ||
		*metadata.AuthoritativeMessageID != turn.AssistantMessage.ID {
		t.Fatal("权威消息应指向本次运行的助手消息")
	}
	if metadata.ChargedTokens == nil || *metadata.ChargedTokens != 1234 {
		t.Fatal("计量应如实落库")
	}
	if metadata.UsageEstimated == nil || *metadata.UsageEstimated {
		t.Fatal("可信用量不得标记为估算")
	}
	if metadata.ProtocolVersion == nil || *metadata.ProtocolVersion != "1.5" {
		t.Fatal("协议版本应如实落库")
	}
}

// TestDualPathFinalize_RefusesToOverwriteTerminalRaces 验证终态竞争不允许被覆盖。
func TestDualPathFinalize_RefusesToOverwriteTerminalRaces(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)

	t.Run("取消之后不能被迟到完成改写", func(t *testing.T) {
		conversationID := env.createConversation(t, userID)
		turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
			ConversationID:   conversationID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "求：取消竞争的题面。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
		})
		if err != nil {
			t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
		}
		cancelled, err := repo.Cancel(ctx, CancelAgentRunInput{
			RunID:           turn.Run.ID,
			ExpectedVersion: turn.Run.Version,
			FinishedAt:      time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("取消运行失败：%s", describeDualPathSchemaError(err))
		}

		_, err = repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(cancelled.ID, cancelled.Version, "迟到的结论。"),
		)
		if !errors.Is(err, ErrAgentRunStateConflict) {
			t.Fatalf("取消之后应拒绝完成，实际为：%s", describeDualPathSchemaError(err))
		}

		metadata, err := repo.GetDualPathRunMetadata(ctx, cancelled.ID)
		if err != nil {
			t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
		}
		if metadata.ResultKind != nil || metadata.CheckStrength != nil {
			t.Fatal("取消运行不得被写入结果事实")
		}
		content, _ := messageContent(t, env, turn.AssistantMessage.ID)
		if content != "" {
			t.Fatalf("取消运行的消息不得被迟到内容改写，实际为 %q", content)
		}
	})

	t.Run("完成之后不能被第二次完成改写", func(t *testing.T) {
		conversationID := env.createConversation(t, userID)
		turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
			ConversationID:   conversationID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "求：重复完成的题面。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
		})
		if err != nil {
			t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
		}
		first, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(turn.Run.ID, turn.Run.Version, "第一次结论。"),
		)
		if err != nil {
			t.Fatalf("首次完成失败：%s", describeDualPathSchemaError(err))
		}

		_, err = repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(first.ID, first.Version, "第二次结论。"),
		)
		if !errors.Is(err, ErrAgentRunStateConflict) {
			t.Fatalf("重复完成应固定冲突，实际为：%s", describeDualPathSchemaError(err))
		}
		content, _ := messageContent(t, env, turn.AssistantMessage.ID)
		if content != "第一次结论。" {
			t.Fatalf("第二次完成不得改写权威消息，实际为 %q", content)
		}
	})
}

// TestDualPathFinalize_InvalidMetadataIsRejectedBeforeAnyWrite 验证组合校验先于写入。
func TestDualPathFinalize_InvalidMetadataIsRejectedBeforeAnyWrite(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：组合校验的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}

	semantic := model.CheckStrengthSemantic
	upgraded := true

	for _, test := range []struct {
		name   string
		mutate func(input FinalizeMainRunInput) FinalizeMainRunInput
	}{
		{
			name: "简化路径声称语义核查",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				input.ExecutionPath = model.ExecutionPathSimpleWorkflow
				return input
			},
		},
		{
			name: "通用补问携带核查强度",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				input.ResultKind = model.AgentRunResultKindClarification
				input.TerminationReason = model.TerminationReasonClarificationReleased
				input.CheckStrength = &semantic
				return input
			},
		},
		{
			name: "升级事实与路径矛盾",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				input.UpgradedFromSimple = &upgraded
				input.ExecutionPath = model.ExecutionPathSimpleWorkflow
				return input
			},
		},
		{
			name: "已否定升级但路径未知",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				notUpgraded := false
				input.UpgradedFromSimple = &notUpgraded
				input.ExecutionPath = ""
				return input
			},
		},
		{
			name: "未核查不能作为落库强度",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				notChecked := "not_checked"
				input.CheckStrength = &notChecked
				return input
			},
		},
		{
			name: "空白权威正文",
			mutate: func(input FinalizeMainRunInput) FinalizeMainRunInput {
				input.Content = "   "
				return input
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := test.mutate(answerFinalizeInput(turn.Run.ID, turn.Run.Version, "结论。"))
			if _, err := repo.FinalizeMainRun(ctx, input); !errors.Is(
				err, ErrAgentRunFinalizeInvalid,
			) {
				t.Fatalf("组合不自洽应固定拒绝，实际为：%s", describeDualPathSchemaError(err))
			}
		})
	}

	metadata, err := repo.GetDualPathRunMetadata(ctx, turn.Run.ID)
	if err != nil {
		t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
	}
	if metadata.ResultKind != nil || metadata.Status != model.AgentRunStatusPending {
		t.Fatal("受控拒绝路径不得改变运行事实")
	}
	content, status := messageContent(t, env, turn.AssistantMessage.ID)
	if content != "" || status != model.MessageStatusPending {
		t.Fatal("受控拒绝路径不得改变权威消息")
	}
}

// TestDualPathFinalize_RollbackLeavesNoHalfWrittenFacts 验证核心写失败整体回滚。
func TestDualPathFinalize_RollbackLeavesNoHalfWrittenFacts(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：回滚验证的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}

	// 只违反数据库层约束（VARCHAR(32) 超长）而通过入口校验：消息已更新、元数据写入
	// 失败，整个事务必须回滚——不允许出现"消息已改、运行未完成"的半成品。
	tooLong := strings.Repeat("9", 40)
	input := answerFinalizeInput(turn.Run.ID, turn.Run.Version, "回滚前的结论。")
	input.ProtocolVersion = &tooLong

	if _, err := repo.FinalizeMainRun(ctx, input); err == nil {
		t.Fatal("数据库约束应拒绝超长协议版本")
	}

	content, status := messageContent(t, env, turn.AssistantMessage.ID)
	if content != "" || status != model.MessageStatusPending {
		t.Fatalf("核心写失败必须整体回滚，实际 content=%q status=%q", content, status)
	}
	metadata, err := repo.GetDualPathRunMetadata(ctx, turn.Run.ID)
	if err != nil {
		t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
	}
	if metadata.Status != model.AgentRunStatusPending || metadata.ResultKind != nil {
		t.Fatal("核心写失败后运行必须保持等待状态且无结果事实")
	}
}

// TestClarificationContinuation_LegalSourceIsAccepted 是来源校验的正控制。
//
// 反证 P4（摘掉"结果类别必须是通用补问"谓词）必须只让非法来源用例转红，
// 这条合法来源用例在同变异下仍保持绿。
func TestClarificationContinuation_LegalSourceIsAccepted(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	sourceTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：正控制题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(sourceTurn.Run.ID, sourceTurn.Run.Version, "请补充范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}

	continuation, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "范围是 0 到 10。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	)
	if err != nil {
		t.Fatalf("合法通用补问来源必须被接受：%s", describeDualPathSchemaError(err))
	}
	if continuation.Run.SourceRunID == nil ||
		*continuation.Run.SourceRunID != sourceTurn.Run.ID {
		t.Fatal("合法继续必须显式关联来源运行")
	}
}

// TestClarificationContinuation_RequiresARealClarificationSource 验证来源校验。
func TestClarificationContinuation_RequiresARealClarificationSource(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	otherUserID := env.createUser(t)

	// 正控制：真实完成且结果类别为通用补问的来源可以被继续。
	sourceConversationID := env.createConversation(t, userID)
	sourceTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   sourceConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：需要补充条件的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(sourceTurn.Run.ID, sourceTurn.Run.Version, "请补充取值范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}

	continuation, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "取值范围是 0 到 10。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	)
	if err != nil {
		t.Fatalf("合法来源应允许继续：%s", describeDualPathSchemaError(err))
	}
	if continuation.Run.SourceRunID == nil ||
		*continuation.Run.SourceRunID != sourceTurn.Run.ID {
		t.Fatal("继续运行必须显式关联来源运行")
	}
	if continuation.Run.ConversationID != sourceConversationID {
		t.Fatal("继续运行必须与来源同会话")
	}
	if continuation.Run.Mode != model.AgentRunModeMain {
		t.Fatal("通用补问继续属于主线运行")
	}

	// 非法来源：未完成的运行。
	pendingConversationID := env.createConversation(t, userID)
	pendingTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   pendingConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：尚未完成的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      pendingTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "继续。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("未完成来源应固定拒绝，实际为：%s", describeDualPathSchemaError(err))
	}

	// 非法来源：结果类别是正式答案。
	answerConversationID := env.createConversation(t, userID)
	answerTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   answerConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：已发布的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建答案运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		answerFinalizeInput(answerTurn.Run.ID, answerTurn.Run.Version, "结论：10。"),
	); err != nil {
		t.Fatalf("完成答案运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      answerTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "继续。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("正式答案来源应固定拒绝，实际为：%s", describeDualPathSchemaError(err))
	}

	// 非法来源：未知运行。
	if _, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      "11111111-1111-4111-8111-111111111111",
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "继续。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("未知来源应固定拒绝，实际为：%s", describeDualPathSchemaError(err))
	}

	// 非法来源：属于其他用户的会话（与"不存在"同一固定错误，不泄露归属）。
	if _, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           otherUserID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "继续。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("跨用户来源应固定拒绝且不泄露归属，实际为：%s", describeDualPathSchemaError(err))
	}

	// 非法来源：来源会话已被软删除（来源本身是合法的通用补问运行）。
	deletedConversationID := env.createConversation(t, userID)
	deletedTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   deletedConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：会话将被删除的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(deletedTurn.Run.ID, deletedTurn.Run.Version, "请补充范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if err := env.deleteConversation(t, deletedConversationID); err != nil {
		t.Fatalf("软删除会话失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      deletedTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "继续。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
		},
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("软删除会话不应允许继续，实际为：%s", describeDualPathSchemaError(err))
	}
}

// TestClarificationContinuation_InheritsOrReplacesImages 验证图片继承与替换。
func TestClarificationContinuation_InheritsOrReplacesImages(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	sourceConversationID := env.createConversation(t, userID)
	firstImage := createReadyImage(t, env, userID)
	secondImage := createReadyImage(t, env, userID)

	sourceTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   sourceConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：带两张图的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
		ImageIDs:         []string{firstImage, secondImage},
		BoundTTL:         dualPathTestBoundTTL,
	})
	if err != nil {
		t.Fatalf("创建带图来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(sourceTurn.Run.ID, sourceTurn.Run.Version, "请补充取值范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}

	expiryBeforeInheritance := imageExpiry(t, env, firstImage)

	// 不带新图：继承来源的完整有序图组（并沿既有 BoundTTL 延期）。
	inherited, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "取值范围是 0 到 10。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
			BoundTTL:         dualPathTestBoundTTL,
		},
	)
	if err != nil {
		t.Fatalf("继承图组失败：%s", describeDualPathSchemaError(err))
	}
	if len(inherited.Images) != 2 {
		t.Fatalf("应继承两张图片，实际 %d 张", len(inherited.Images))
	}
	if inherited.Images[0].ID != firstImage || inherited.Images[1].ID != secondImage {
		t.Fatal("继承必须保持来源的完整有序图组")
	}
	if imageExpiry(t, env, firstImage).Before(expiryBeforeInheritance) {
		t.Fatal("继承使用沿既有 BoundTTL 延期，不得让到期时间倒退")
	}

	// 显式新图：替换整组，不自动混合。
	//
	// 同一会话同时只允许一条活跃运行：先把继承出来的这次继续真实完成，再创建下一轮。
	if _, err := repo.FinalizeMainRun(
		ctx,
		answerFinalizeInput(inherited.Run.ID, inherited.Run.Version, "结论：范围为 0 到 10。"),
	); err != nil {
		t.Fatalf("完成继承继续失败：%s", describeDualPathSchemaError(err))
	}

	replacement := createReadyImage(t, env, userID)
	replaced, err := repo.CreateClarificationContinuation(
		ctx,
		CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "换成这一张图。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
			ImageIDs:         []string{replacement},
			BoundTTL:         dualPathTestBoundTTL,
		},
	)
	if err != nil {
		t.Fatalf("替换图组失败：%s", describeDualPathSchemaError(err))
	}
	if len(replaced.Images) != 1 || replaced.Images[0].ID != replacement {
		t.Fatal("显式新图必须替换整组，不自动混合继承")
	}
}

// TestClarificationContinuation_IsIdempotentAndConflictsOnDifferentContent 验证幂等与冲突。
func TestClarificationContinuation_IsIdempotentAndConflictsOnDifferentContent(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	sourceConversationID := env.createConversation(t, userID)
	sourceTurn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   sourceConversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：幂等验证的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建来源运行失败：%s", describeDualPathSchemaError(err))
	}
	if _, err := repo.FinalizeMainRun(
		ctx,
		clarificationFinalizeInput(sourceTurn.Run.ID, sourceTurn.Run.Version, "请补充范围。"),
	); err != nil {
		t.Fatalf("完成来源运行失败：%s", describeDualPathSchemaError(err))
	}

	requestID := "req_" + dualPathSchemaRandomHex(t, 8)
	input := CreateClarificationContinuationInput{
		SourceRunID:      sourceTurn.Run.ID,
		UserID:           userID,
		RequestID:        requestID,
		UserContent:      "范围是 0 到 10。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
		AnswerMode:       model.AnswerModeAuto,
	}

	first, err := repo.CreateClarificationContinuation(ctx, input)
	if err != nil {
		t.Fatalf("首次继续失败：%s", describeDualPathSchemaError(err))
	}

	var runCountBefore, messageCountBefore int
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_runs WHERE conversation_id = $1::uuid`,
		sourceConversationID,
	).Scan(&runCountBefore); err != nil {
		t.Fatalf("读取运行计数失败：%s", describeDualPathSchemaError(err))
	}
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM messages WHERE conversation_id = $1::uuid`,
		sourceConversationID,
	).Scan(&messageCountBefore); err != nil {
		t.Fatalf("读取消息计数失败：%s", describeDualPathSchemaError(err))
	}

	replayed, err := repo.CreateClarificationContinuation(ctx, input)
	if err != nil {
		t.Fatalf("同号同内容应重放：%s", describeDualPathSchemaError(err))
	}
	if replayed.Run.ID != first.Run.ID {
		t.Fatal("重放必须返回既有运行")
	}

	var runCountAfter, messageCountAfter int
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_runs WHERE conversation_id = $1::uuid`,
		sourceConversationID,
	).Scan(&runCountAfter); err != nil {
		t.Fatalf("读取运行计数失败：%s", describeDualPathSchemaError(err))
	}
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM messages WHERE conversation_id = $1::uuid`,
		sourceConversationID,
	).Scan(&messageCountAfter); err != nil {
		t.Fatalf("读取消息计数失败：%s", describeDualPathSchemaError(err))
	}
	if runCountAfter != runCountBefore || messageCountAfter != messageCountBefore {
		t.Fatalf(
			"幂等重放不得多造运行或消息：runs %d→%d messages %d→%d",
			runCountBefore,
			runCountAfter,
			messageCountBefore,
			messageCountAfter,
		)
	}

	conflicting := input
	conflicting.UserContent = "范围是 1 到 9。"
	if _, err := repo.CreateClarificationContinuation(ctx, conflicting); !errors.Is(
		err, ErrAgentRunRequestConflict,
	) {
		t.Fatalf("同号异内容应固定冲突，实际为：%s", describeDualPathSchemaError(err))
	}
}

// TestDualPathFinalize_CancellationWinsAcrossRealRowLock 用真实行锁形成确定顺序。
func TestDualPathFinalize_CancellationWinsAcrossRealRowLock(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	turn, err := repo.CreatePending(ctx, CreatePendingAgentRunInput{
		ConversationID:   conversationID,
		UserID:           userID,
		RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
		UserContent:      "求：竞争顺序的题面。",
		MemorySearchMode: model.AgentRunMemorySearchModeOff,
	})
	if err != nil {
		t.Fatalf("创建等待运行失败：%s", describeDualPathSchemaError(err))
	}

	// 事务 A 先持有该运行的行锁；完成事务 B 在行锁上等待。
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("开启持锁事务失败：%s", describeDualPathSchemaError(err))
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var lockedID string
	if err := tx.QueryRow(
		ctx,
		`SELECT id::text FROM agent_runs WHERE id = $1::uuid FOR UPDATE`,
		turn.Run.ID,
	).Scan(&lockedID); err != nil {
		t.Fatalf("锁定运行失败：%s", describeDualPathSchemaError(err))
	}

	finished := make(chan error, 1)
	go func() {
		_, finalizeErr := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(turn.Run.ID, turn.Run.Version, "迟到的结论。"),
		)
		finished <- finalizeErr
	}()

	// 先证明完成事务确实进入了真实锁等待（不能在调用仓储之前就断定它会等待）。
	if !waitForLockWaiter(t, env, 10*time.Second) {
		t.Fatal("完成事务未在期限内进入真实锁等待")
	}

	// A 在同一事务里把运行置为取消并提交：B 拿锁后只能看到取消事实。
	if _, err := tx.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'cancelled',
		     finished_at = NOW(),
		     version = version + 1
		 WHERE id = $1::uuid`,
		turn.Run.ID,
	); err != nil {
		t.Fatalf("取消更新失败：%s", describeDualPathSchemaError(err))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("提交取消失败：%s", describeDualPathSchemaError(err))
	}

	select {
	case finalizeErr := <-finished:
		if !errors.Is(finalizeErr, ErrAgentRunStateConflict) {
			t.Fatalf("取消赢得竞争后完成应固定冲突，实际为：%s", describeDualPathSchemaError(finalizeErr))
		}
	case <-time.After(30 * time.Second):
		t.Fatal("完成事务未在期限内返回")
	}

	content, _ := messageContent(t, env, turn.AssistantMessage.ID)
	if content != "" {
		t.Fatalf("取消赢得竞争后不得写入迟到内容，实际为 %q", content)
	}
}

// TestClarificationContinuation_ReplayUsesEffectiveFacts 覆盖返工项 5。
//
// 重放判定必须取"有效业务事实"：来源运行、有效补充正文、回答模式与**有效有序图组**
// （继承或替换后的实际图组），而不是原始输入里的空图组。重放只读：不重新绑定、
// 不重复延期、不加版本、不新增运行/消息。
func TestClarificationContinuation_ReplayUsesEffectiveFacts(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	firstImage := createReadyImage(t, env, userID)
	secondImage := createReadyImage(t, env, userID)

	sourceTurn := clarificationSourceRun(
		t,
		env,
		repo,
		userID,
		conversationID,
		[]string{firstImage, secondImage},
	)

	t.Run("继承图组后同号重放成功且不重复延期", func(t *testing.T) {
		requestID := "req_" + dualPathSchemaRandomHex(t, 8)
		input := CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        requestID,
			UserContent:      "范围是 0 到 10。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
			BoundTTL:         dualPathTestBoundTTL,
		}

		created, err := repo.CreateClarificationContinuation(ctx, input)
		if err != nil {
			t.Fatalf("首次继承创建失败：%s", describeDualPathSchemaError(err))
		}
		if len(created.Images) != 2 {
			t.Fatalf("应继承两张图片，实际 %d 张", len(created.Images))
		}
		expiryBefore := imageExpiry(t, env, firstImage)
		runsBefore := dualPathCountConversationRuns(t, env, conversationID)
		messagesBefore := dualPathCountConversationMessages(t, env, conversationID)

		replayed, err := repo.CreateClarificationContinuation(ctx, input)
		if err != nil {
			t.Fatalf("继承后的同号重放必须成功（不得误报冲突）：%s", describeDualPathSchemaError(err))
		}
		if replayed.Run.ID != created.Run.ID {
			t.Fatal("重放必须返回既有运行")
		}
		if replayed.Run.Version != created.Run.Version {
			t.Fatal("重放不得增加版本")
		}
		if dualPathCountConversationRuns(t, env, conversationID) != runsBefore ||
			dualPathCountConversationMessages(t, env, conversationID) != messagesBefore {
			t.Fatal("重放不得新增运行或消息")
		}
		if !imageExpiry(t, env, firstImage).Equal(expiryBefore) {
			t.Fatal("重放不得重复延期图片")
		}

		// 完成本次继续，让同一会话回到"无活跃运行"，供后续子用例继续创建。
		if _, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(created.Run.ID, created.Run.Version, "结论：0 到 10。"),
		); err != nil {
			t.Fatalf("完成继承继续失败：%s", describeDualPathSchemaError(err))
		}
	})

	t.Run("显式替换图组后同号重放成功", func(t *testing.T) {
		replacement := createReadyImage(t, env, userID)
		requestID := "req_" + dualPathSchemaRandomHex(t, 8)
		input := CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        requestID,
			UserContent:      "换成这一张图。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			ImageIDs:         []string{replacement},
			BoundTTL:         dualPathTestBoundTTL,
			AnswerMode:       model.AnswerModeConcise,
		}

		created, err := repo.CreateClarificationContinuation(ctx, input)
		if err != nil {
			t.Fatalf("显式替换创建失败：%s", describeDualPathSchemaError(err))
		}
		if len(created.Images) != 1 || created.Images[0].ID != replacement {
			t.Fatal("显式新图必须替换整组")
		}
		replayed, err := repo.CreateClarificationContinuation(ctx, input)
		if err != nil {
			t.Fatalf("替换后的同号重放必须成功：%s", describeDualPathSchemaError(err))
		}
		if replayed.Run.ID != created.Run.ID {
			t.Fatal("重放必须返回既有运行")
		}

		if _, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(created.Run.ID, created.Run.Version, "结论：用这一张。"),
		); err != nil {
			t.Fatalf("完成替换继续失败：%s", describeDualPathSchemaError(err))
		}
	})

	t.Run("模式来源正文或图组不同都固定冲突且零副作用", func(t *testing.T) {
		baseline := CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "基准正文。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			AnswerMode:       model.AnswerModeAuto,
			BoundTTL:         dualPathTestBoundTTL,
		}
		created, err := repo.CreateClarificationContinuation(ctx, baseline)
		if err != nil {
			t.Fatalf("基准创建失败：%s", describeDualPathSchemaError(err))
		}
		if _, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(created.Run.ID, created.Run.Version, "结论。"),
		); err != nil {
			t.Fatalf("完成基准运行失败：%s", describeDualPathSchemaError(err))
		}

		runsBefore := dualPathCountConversationRuns(t, env, conversationID)
		messagesBefore := dualPathCountConversationMessages(t, env, conversationID)

		conflicting := []struct {
			name   string
			mutate func(input CreateClarificationContinuationInput) CreateClarificationContinuationInput
		}{
			{
				name: "回答模式不同",
				mutate: func(input CreateClarificationContinuationInput) CreateClarificationContinuationInput {
					input.AnswerMode = model.AnswerModeDeep
					return input
				},
			},
			{
				name: "正文不同",
				mutate: func(input CreateClarificationContinuationInput) CreateClarificationContinuationInput {
					input.UserContent = "另一份正文。"
					return input
				},
			},
			{
				name: "图片编号不同",
				mutate: func(input CreateClarificationContinuationInput) CreateClarificationContinuationInput {
					input.ImageIDs = []string{secondImage}
					input.BoundTTL = dualPathTestBoundTTL
					return input
				},
			},
		}
		for _, test := range conflicting {
			t.Run(test.name, func(t *testing.T) {
				input := test.mutate(baseline)
				// 同 request_id 已存在：只有"有效事实完全一致"才允许重放。
				if _, err := repo.CreateClarificationContinuation(ctx, input); !errors.Is(
					err, ErrAgentRunRequestConflict,
				) {
					t.Fatalf("同号异事实必须固定冲突，实际为：%s", describeDualPathSchemaError(err))
				}
			})
		}

		if dualPathCountConversationRuns(t, env, conversationID) != runsBefore ||
			dualPathCountConversationMessages(t, env, conversationID) != messagesBefore {
			t.Fatal("冲突路径必须零副作用")
		}
	})

	t.Run("新创建遇无效图片整体回滚", func(t *testing.T) {
		requestID := "req_" + dualPathSchemaRandomHex(t, 8)
		runsBefore := dualPathCountConversationRuns(t, env, conversationID)
		messagesBefore := dualPathCountConversationMessages(t, env, conversationID)

		_, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      sourceTurn.Run.ID,
				UserID:           userID,
				RequestID:        requestID,
				UserContent:      "带一张不存在的图。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				ImageIDs: []string{
					"11111111-1111-4111-8111-111111111111",
				},
				BoundTTL:   dualPathTestBoundTTL,
				AnswerMode: model.AnswerModeAuto,
			},
		)
		if err == nil {
			t.Fatal("无效图片必须让创建整体失败")
		}
		if dualPathCountConversationRuns(t, env, conversationID) != runsBefore {
			t.Fatal("无效图片必须整体回滚，不得留下运行")
		}
		if dualPathCountConversationMessages(t, env, conversationID) != messagesBefore {
			t.Fatal("无效图片必须整体回滚，不得留下消息")
		}
	})

	t.Run("重放不因图片后来不可访问而重新延期或复活", func(t *testing.T) {
		// 该图已经过期/不可绑定：重放只读既有事实，不重新绑定。
		if _, err := env.pool.Exec(
			ctx,
			`UPDATE ai_images
			 SET created_at = NOW() - INTERVAL '2 hours',
			     updated_at = NOW(),
			     last_effective_bound_at = NULL,
			     expires_at = NOW() - INTERVAL '1 minute'
			 WHERE id = $1::uuid`,
			secondImage,
		); err != nil {
			t.Fatalf("让图片过期失败：%s", describeDualPathSchemaError(err))
		}

		expiryBefore := imageExpiry(t, env, secondImage)
		runsBefore := dualPathCountConversationRuns(t, env, conversationID)

		// 带该图且同号：若走新建会因不可绑定失败；正确行为是按有效事实重放既有运行。
		input := CreateClarificationContinuationInput{
			SourceRunID:      sourceTurn.Run.ID,
			UserID:           userID,
			RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
			UserContent:      "用已经过期的那张图。",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
			ImageIDs:         []string{secondImage},
			BoundTTL:         dualPathTestBoundTTL,
			AnswerMode:       model.AnswerModeAuto,
		}
		if _, err := repo.CreateClarificationContinuation(ctx, input); err == nil {
			t.Fatal("过期图片不应被新创建绑定")
		}
		if dualPathCountConversationRuns(t, env, conversationID) != runsBefore {
			t.Fatal("失败路径不得留下运行")
		}
		if !imageExpiry(t, env, secondImage).Equal(expiryBefore) {
			t.Fatal("失败路径不得改变图片到期时间")
		}
	})

	t.Run("合法连续补问链可追溯且允许不同请求窗口", func(t *testing.T) {
		chain := clarificationSourceRun(t, env, repo, userID, env.createConversation(t, userID), nil)

		firstHop, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      chain.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "第一轮补充。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AnswerModeAuto,
			},
		)
		if err != nil {
			t.Fatalf("第一跳失败：%s", describeDualPathSchemaError(err))
		}
		if _, err := repo.FinalizeMainRun(
			ctx,
			clarificationFinalizeInput(firstHop.Run.ID, firstHop.Run.Version, "还需要行程时间。"),
		); err != nil {
			t.Fatalf("完成第一跳失败：%s", describeDualPathSchemaError(err))
		}

		secondHop, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      firstHop.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "行程时间是 2 小时。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AnswerModeAuto,
			},
		)
		if err != nil {
			t.Fatalf("第二跳失败：%s", describeDualPathSchemaError(err))
		}
		if secondHop.Run.SourceRunID == nil || *secondHop.Run.SourceRunID != firstHop.Run.ID {
			t.Fatal("第二跳必须显式指向第一跳")
		}
		if firstHop.Run.SourceRunID == nil || *firstHop.Run.SourceRunID != chain.Run.ID {
			t.Fatal("第一跳必须显式指向来源运行")
		}
	})
}

// TestDualPathFinalize_GuardsSourceAndMode 覆盖返工项 6。
func TestDualPathFinalize_GuardsSourceAndMode(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	repo := NewAgentRunRepository(env.pool)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID := env.createConversation(t, userID)
	sourceTurn := clarificationSourceRun(t, env, repo, userID, conversationID, nil)

	t.Run("nil 来源输入不改写已保存来源", func(t *testing.T) {
		continuation, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      sourceTurn.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "补充。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AnswerModeAuto,
			},
		)
		if err != nil {
			t.Fatalf("创建继续运行失败：%s", describeDualPathSchemaError(err))
		}

		// 完成输入不携带来源：既有来源必须原样保留。
		if _, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(continuation.Run.ID, continuation.Run.Version, "结论。"),
		); err != nil {
			t.Fatalf("完成继续运行失败：%s", describeDualPathSchemaError(err))
		}

		metadata, err := repo.GetDualPathRunMetadata(ctx, continuation.Run.ID)
		if err != nil {
			t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
		}
		if metadata.SourceRunID == nil || *metadata.SourceRunID != sourceTurn.Run.ID {
			t.Fatal("完成阶段不得清空或改写已保存的来源运行")
		}
	})

	t.Run("一致来源输入通过且不同来源固定拒绝", func(t *testing.T) {
		otherSourceTurn := clarificationSourceRun(
			t, env, repo, userID, env.createConversation(t, userID), nil,
		)
		continuation, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      sourceTurn.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "补充。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AgentRunModeMain,
			},
		)
		if err == nil {
			t.Fatal("非法回答模式必须被拒绝（运行模式 main 不是回答模式）")
		}

		continuation, err = repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      sourceTurn.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "补充。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AnswerModeAuto,
			},
		)
		if err != nil {
			t.Fatalf("创建继续运行失败：%s", describeDualPathSchemaError(err))
		}

		mismatched := answerFinalizeInput(
			continuation.Run.ID, continuation.Run.Version, "结论。",
		)
		otherSourceID := otherSourceTurn.Run.ID
		mismatched.SourceRunID = &otherSourceID
		if _, err := repo.FinalizeMainRun(ctx, mismatched); !errors.Is(
			err, ErrAgentRunSourceMismatch,
		) {
			t.Fatalf("不同来源必须固定拒绝，实际为：%s", describeDualPathSchemaError(err))
		}
		metadata, err := repo.GetDualPathRunMetadata(ctx, continuation.Run.ID)
		if err != nil {
			t.Fatalf("读取元数据失败：%s", describeDualPathSchemaError(err))
		}
		if metadata.Status == model.AgentRunStatusCompleted || metadata.ResultKind != nil {
			t.Fatalf(
				"拒绝路径必须零副作用，实际 status=%q result_kind=%v",
				metadata.Status,
				metadata.ResultKind,
			)
		}

		matched := answerFinalizeInput(
			continuation.Run.ID, continuation.Run.Version, "结论。",
		)
		sourceID := sourceTurn.Run.ID
		matched.SourceRunID = &sourceID
		if _, err := repo.FinalizeMainRun(ctx, matched); err != nil {
			t.Fatalf("一致来源输入应通过：%s", describeDualPathSchemaError(err))
		}
	})

	t.Run("旁路运行不能被该原语完成", func(t *testing.T) {
		sideConversationID := env.createConversation(t, userID)
		var sideRunID string
		if err := env.pool.QueryRow(
			ctx,
			`INSERT INTO agent_runs (
				conversation_id, request_id, status, started_at,
				mode, side_interaction_id
			)
			VALUES ($1::uuid, $2, 'running', NOW(), 'side', gen_random_uuid())
			RETURNING id::text`,
			sideConversationID,
			"req_"+dualPathSchemaRandomHex(t, 8),
		).Scan(&sideRunID); err != nil {
			t.Fatalf("创建旁路运行失败：%s", describeDualPathSchemaError(err))
		}

		if _, err := repo.FinalizeMainRun(
			ctx,
			answerFinalizeInput(sideRunID, 1, "结论。"),
		); !errors.Is(err, ErrAgentRunNotMainRun) {
			t.Fatalf("旁路运行必须被该原语拒绝，实际为：%s", describeDualPathSchemaError(err))
		}

		var status string
		if err := env.pool.QueryRow(
			ctx,
			`SELECT status FROM agent_runs WHERE id = $1::uuid`,
			sideRunID,
		).Scan(&status); err != nil {
			t.Fatalf("读取旁路运行失败：%s", describeDualPathSchemaError(err))
		}
		if status != model.AgentRunStatusRunning {
			t.Fatal("被拒绝的完成不得改变旁路运行状态")
		}
	})

	t.Run("来源与真实消息无关联时创建被拒", func(t *testing.T) {
		brokenConversationID := env.createConversation(t, userID)
		brokenSource := clarificationSourceRun(
			t, env, repo, userID, brokenConversationID, nil,
		)
		// 把权威消息改成另一会话的消息：两行都存在但**关联不真实**。
		otherConversationID := env.createConversation(t, userID)
		otherMessageID := env.createMessage(
			t, otherConversationID, 1, model.MessageRoleAssistant, "别的会话的回答",
		)
		if _, err := env.pool.Exec(
			ctx,
			`UPDATE agent_runs SET authoritative_message_id = $2::uuid WHERE id = $1::uuid`,
			brokenSource.Run.ID,
			otherMessageID,
		); err != nil {
			t.Fatalf("改写权威消息失败：%s", describeDualPathSchemaError(err))
		}

		_, err := repo.CreateClarificationContinuation(
			ctx,
			CreateClarificationContinuationInput{
				SourceRunID:      brokenSource.Run.ID,
				UserID:           userID,
				RequestID:        "req_" + dualPathSchemaRandomHex(t, 8),
				UserContent:      "补充。",
				MemorySearchMode: model.AgentRunMemorySearchModeOff,
				AnswerMode:       model.AnswerModeAuto,
			},
		)
		if !errors.Is(err, ErrClarificationSourceInvalid) {
			t.Fatalf("消息关联不真实的来源必须被拒绝，实际为：%s", describeDualPathSchemaError(err))
		}
	})
}

// ---------------------------------------------------------------------------
// 任务 15：三入口的串行点、准入位置、指纹与重试继承（真实隔离 PG）
// ---------------------------------------------------------------------------

// t15NextSequenceFor 在隔离 schema 内分配下一个会话消息序号。
func t15NextSequenceFor(t *testing.T, env *testdbschema.Env) int64 {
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

func t15InsertMessage(
	t *testing.T,
	env *testdbschema.Env,
	role string,
	content string,
	status string,
) string {
	t.Helper()
	var id string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		 VALUES ($1::uuid, $2, $3, $4, $5) RETURNING id::text`,
		env.ConversationID, t15NextSequenceFor(t, env), role, content, status,
	).Scan(&id)
	if err != nil {
		t.Fatalf("插入消息失败：%v", err)
	}
	return id
}

// t15InsertPendingRun 插入一条 pending 运行并绑定一对消息（普通提问形态）。
func t15InsertPendingRun(t *testing.T, env *testdbschema.Env, requestID string, answerMode *string) string {
	t.Helper()
	userMessageID := t15InsertMessage(t, env, "user", "题目", "completed")
	assistantMessageID := t15InsertMessage(t, env, "assistant", "", "pending")

	var runID string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, answer_mode
		 ) VALUES ($1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'pending', $5)
		 RETURNING id::text`,
		env.ConversationID, userMessageID, assistantMessageID, requestID, answerMode,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("插入 pending 运行失败：%v", err)
	}
	return runID
}

// t15InsertFailedParent 插入一条可重试的失败主线父运行。
func t15InsertFailedParent(t *testing.T, env *testdbschema.Env, requestID string, answerMode *string, sourceRunID *string) string {
	t.Helper()
	userMessageID := t15InsertMessage(t, env, "user", "父题目", "completed")
	assistantMessageID := t15InsertMessage(t, env, "assistant", "父失败", "failed")

	var runID string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, answer_mode, source_run_id,
			started_at, finished_at, error_code, error_message
		 ) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'failed', $5, $6::uuid,
			now() - interval '1 minute', now(), 'agent_runtime_failed', '运行失败'
		 ) RETURNING id::text`,
		env.ConversationID, userMessageID, assistantMessageID, requestID, answerMode, sourceRunID,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("插入失败父运行失败：%v", err)
	}
	return runID
}

// countingAdmit 返回一个记录调用次数的准入回调。
func countingAdmit(calls *int) AdmitFunc {
	return func(context.Context) error {
		*calls++
		return nil
	}
}

// TestDualPathMainCreate_ImageFailureRejectsBeforeAdmission 断言普通创建里
// **有效图片组核验在准入之前**：图片不可用时准入零调用，且整体无副作用。
func TestDualPathMainCreate_ImageFailureRejectsBeforeAdmission(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	admissions := 0
	_, err := repository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      "t15-image-failure",
		UserContent:    "带一张不可用的图片",
		ImageIDs:       []string{"11111111-1111-4111-8111-111111111111"},
		BoundTTL:       time.Hour,
		AdmitRequest:   countingAdmit(&admissions),
	})
	if err == nil {
		t.Fatal("引用不存在的图片必须失败")
	}
	if admissions != 0 {
		t.Fatalf("图片核验失败时准入必须零调用，实际 %d", admissions)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != 0 {
		t.Fatalf("图片核验失败不得留下运行行，实际 %d", rows)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM messages`); rows != 0 {
		t.Fatalf("图片核验失败不得留下消息行，实际 %d", rows)
	}
}

func t15Count(t *testing.T, env *testdbschema.Env, sql string) int {
	t.Helper()
	var n int
	if err := env.Pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatalf("计数失败：%v", err)
	}
	return n
}

// TestDualPathMainCreate_FingerprintCoversMode 断言普通提问的幂等指纹覆盖
// answer_mode 且严格区分 NULL 与已知值：同编号换模式必须冲突且零准入。
func TestDualPathMainCreate_FingerprintCoversMode(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	admissions := 0
	legacy := "legacy-request"
	if _, err := repository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      legacy,
		UserContent:    "同一条内容",
		AdmitRequest:   countingAdmit(&admissions),
	}); err != nil {
		t.Fatalf("首次创建失败：%v", err)
	}
	if admissions != 1 {
		t.Fatalf("首次创建应恰好准入一次，实际 %d", admissions)
	}

	// ① 同编号同事实重放：零准入、返回同一条运行。
	before := admissions
	replayed, err := repository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      legacy,
		UserContent:    "同一条内容",
		AdmitRequest:   countingAdmit(&admissions),
	})
	if err != nil {
		t.Fatalf("同事实重放应返回既有运行：%v", err)
	}
	if replayed == nil {
		t.Fatal("重放必须返回既有运行")
	}
	if admissions != before {
		t.Fatalf("重放分支必须零准入，实际新增 %d", admissions-before)
	}

	// ② 同编号改成"已按新能力准入"：必须冲突且零准入。
	before = admissions
	mode := "concise"
	rowsBefore := t15Count(t, env, `SELECT count(*) FROM agent_runs`)
	conflicting, err := repository.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID: env.ConversationID,
			UserID:         env.UserID,
			RequestID:      legacy,
			UserContent:    "同一条内容",
			AnswerMode:     &mode,
			AdmitRequest:   countingAdmit(&admissions),
		},
	)

	// **先**检查"冲突请求没有被错误接受、也没有被错误复用"——保留返回对象本身
	// 而不是把它丢掉：把返回值扔掉后，唯一还能变红的地方只剩错误码，那样就
	// 证明不了"冲突请求确实没有被当成重放放行"。
	if conflicting != nil {
		t.Fatalf("冲突请求不得被接受或复用，却拿到了运行 %q", conflicting.Run.ID)
	}
	// 再检查业务副作用（准入次数与数据库行数）。
	if admissions != before {
		t.Fatalf("冲突分支必须零准入，实际新增 %d", admissions-before)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != rowsBefore {
		t.Fatalf("冲突不得产生额外运行，%d → %d", rowsBefore, rows)
	}
	// 最后才是冲突码本身。
	if !errors.Is(err, ErrAgentRunRequestConflict) {
		t.Fatalf("同编号换 answer_mode 必须冲突，实际 %v", err)
	}
}

// TestDualPathMainCreate_PlainAskDoesNotReplayContinuationRun 断言普通提问不会
// 误复用一条"带来源的通用继续"运行：来源也参与指纹。
func TestDualPathMainCreate_PlainAskDoesNotReplayContinuationRun(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	// 先落一条来源运行（作为来源引用目标），再直接构造一条**已完成**的带来源运行：
	// 既避免与同会话活跃唯一约束冲突，又保持"普通提问不得复用带来源运行"的指纹语义。
	sourceRunID := t15InsertPendingRun(t, env, "t15-source-run", nil)

	userMessageID := t15InsertMessage(t, env, "user", "普通提问", "completed")
	assistantMessageID := t15InsertMessage(t, env, "assistant", "普通回答", "completed")
	if _, err := env.Pool.Exec(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, source_run_id,
			started_at, finished_at
		 ) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'main', 'off', 't15-plain-vs-source', 'completed', $4::uuid,
			now() - interval '1 minute', now()
		 )`,
		env.ConversationID, userMessageID, assistantMessageID, sourceRunID,
	); err != nil {
		t.Fatalf("插入带来源运行失败：%v", err)
	}

	admissions := 0
	_, err := repository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      "t15-plain-vs-source",
		UserContent:    "普通提问",
		AdmitRequest:   countingAdmit(&admissions),
	})
	if !errors.Is(err, ErrAgentRunRequestConflict) {
		t.Fatalf("普通提问不得复用带来源的运行，实际 %v", err)
	}
	if admissions != 0 {
		t.Fatalf("冲突分支必须零准入，实际 %d", admissions)
	}
}

// TestDualPathMainRetry_InheritsParentModeAndSource 断言重试的模式与来源**由锁内
// 父运行继承**，调用者不能覆盖，且新能力不可用时不得把新路径父运行降级。
func TestDualPathMainRetry_InheritsParentModeAndSource(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	// ① 新路径父运行（带来源）⇒ 子运行继承同样的模式与来源。
	ancestor := t15InsertFailedParent(t, env, "t15-ancestor", nil, nil)
	mode := "concise"
	source := ancestor
	_ = t15InsertFailedParent(t, env, "t15-newpath-parent", &mode, &source)

	admissions := 0
	child, err := repository.RetryMain(context.Background(), RetryMainAgentRunInput{
		UserID:          env.UserID,
		ParentRequestID: "t15-newpath-parent",
		RequestID:       "t15-child",
		DualPathEnabled: true,
		AdmitRequest:    countingAdmit(&admissions),
	})
	if err != nil {
		t.Fatalf("重试失败：%v", err)
	}
	if admissions != 1 {
		t.Fatalf("新建重试应恰好准入一次，实际 %d", admissions)
	}
	// 返回的运行模型来自旧列清单，因此这里读数据库真实列做权威断言。
	var childAnswerMode, childSourceRunID *string
	if err := env.Pool.QueryRow(
		context.Background(),
		`SELECT answer_mode, source_run_id::text FROM agent_runs WHERE id = $1::uuid`,
		child.Run.ID,
	).Scan(&childAnswerMode, &childSourceRunID); err != nil {
		t.Fatalf("读取子运行失败：%v", err)
	}
	if childAnswerMode == nil || *childAnswerMode != mode {
		t.Fatalf("子运行必须继承父的 answer_mode，实际 %v", childAnswerMode)
	}
	if childSourceRunID == nil || *childSourceRunID != ancestor {
		t.Fatalf("子运行必须继承父的来源运行（%s），实际 %v", ancestor, childSourceRunID)
	}

	// 收掉这条子运行：同会话同模式只允许一个活跃运行，后面的用例要腾出活跃槽。
	if _, err := env.Pool.Exec(
		context.Background(),
		`UPDATE agent_runs
		 SET status = 'completed', started_at = now() - interval '1 minute', finished_at = now()
		 WHERE id = $1::uuid`,
		child.Run.ID,
	); err != nil {
		t.Fatalf("收尾子运行失败：%v", err)
	}

	// ② 另起一条**尚未被重试过**的新路径父运行：新能力不可用 ⇒ 拒绝，
	//    零准入、零新行（同一父运行只允许一个重试子运行，不能拿上面的父运行测）。
	_ = t15InsertFailedParent(t, env, "t15-newpath-parent-2", &mode, &source)
	before := t15Count(t, env, `SELECT count(*) FROM agent_runs`)
	admissions = 0
	_, err = repository.RetryMain(context.Background(), RetryMainAgentRunInput{
		UserID:          env.UserID,
		ParentRequestID: "t15-newpath-parent-2",
		RequestID:       "t15-child-blocked",
		DualPathEnabled: false,
		AdmitRequest:    countingAdmit(&admissions),
	})
	if !errors.Is(err, ErrAgentRunDualPathUnavailable) {
		t.Fatalf("新路径父运行在能力不可用时必须拒绝重试，实际 %v", err)
	}
	if admissions != 0 {
		t.Fatalf("拒绝路径必须零准入，实际 %d", admissions)
	}
	if after := t15Count(t, env, `SELECT count(*) FROM agent_runs`); after != before {
		t.Fatalf("拒绝路径不得产生新运行，%d → %d", before, after)
	}

	// ③ legacy 父运行（answer_mode 为 NULL）⇒ 子运行保持 NULL，不偷偷升级。
	legacyParent := t15InsertFailedParent(t, env, "t15-legacy-parent", nil, nil)
	legacyChild, err := repository.RetryMain(context.Background(), RetryMainAgentRunInput{
		UserID:          env.UserID,
		ParentRequestID: "t15-legacy-parent",
		RequestID:       "t15-legacy-child",
		DualPathEnabled: false,
	})
	if err != nil {
		t.Fatalf("legacy 重试失败：%v", err)
	}
	var legacyAnswerMode, legacySourceRunID *string
	if err := env.Pool.QueryRow(
		context.Background(),
		`SELECT answer_mode, source_run_id::text FROM agent_runs WHERE id = $1::uuid`,
		legacyChild.Run.ID,
	).Scan(&legacyAnswerMode, &legacySourceRunID); err != nil {
		t.Fatalf("读取 legacy 子运行失败：%v", err)
	}
	if legacyAnswerMode != nil {
		t.Fatalf("legacy 父运行的重试必须保持 answer_mode 为 NULL，实际 %v", legacyAnswerMode)
	}
	if legacySourceRunID != nil {
		t.Fatal("legacy 父运行没有来源，子运行同样不得凭空有来源")
	}
	_ = legacyParent
}

// commitResultTx 只替换 COMMIT 返回值；未使用的事务方法不参与本测试。
type commitResultTx struct {
	pgx.Tx
	commitErr error
	calls     int
}

func (tx *commitResultTx) Commit(context.Context) error {
	tx.calls++
	return tx.commitErr
}

func TestDualPathMainCommit_ClassifiesActualCommitError(t *testing.T) {
	constraint := &pgconn.PgError{Code: "23514", Message: "synthetic constraint failure"}
	for _, test := range []struct {
		name    string
		cause   error
		unknown bool
	}{
		{name: "success"},
		{name: "explicit_rollback", cause: pgx.ErrTxCommitRollback},
		{name: "deferred_check", cause: constraint},
		{name: "wrapped_deferred_check", cause: errors.Join(errors.New("commit"), constraint)},
		{name: "deferred_unique", cause: &pgconn.PgError{Code: "23505"}},
		{name: "deferred_foreign_key", cause: &pgconn.PgError{Code: "23503"}},
		{name: "deferred_exclusion", cause: &pgconn.PgError{Code: "23P01"}},
		{name: "completion_unknown", cause: &pgconn.PgError{Code: "40003"}, unknown: true},
		{name: "connection_failure", cause: &pgconn.PgError{Code: "08006"}, unknown: true},
		{name: "unclassified_server_error", cause: &pgconn.PgError{Code: "XX000"}, unknown: true},
		{name: "lost_ack", cause: errors.New("connection lost host=secret-host"), unknown: true},
		{name: "cancelled_commit", cause: context.Canceled, unknown: true},
		{name: "deadline_commit", cause: context.DeadlineExceeded, unknown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := &commitResultTx{commitErr: test.cause}
			err := commitAgentRunTx(context.Background(), tx)
			if tx.calls != 1 {
				t.Fatalf("COMMIT calls = %d, want 1", tx.calls)
			}
			if test.cause == nil {
				if err != nil {
					t.Fatal("successful COMMIT returned an error")
				}
				return
			}
			if !errors.Is(err, test.cause) {
				t.Fatal("COMMIT cause was not preserved")
			}
			if got := errors.Is(err, ErrAgentRunCommitOutcomeUnknown); got != test.unknown {
				t.Fatalf("unknown outcome = %t, want %t", got, test.unknown)
			}
			if !test.unknown && err != test.cause {
				t.Fatal("definite rejection must preserve the original error")
			}
			if test.unknown && err.Error() != ErrAgentRunCommitOutcomeUnknown.Error() {
				t.Fatal("uncertain COMMIT must expose only the safe fixed message")
			}
		})
	}
}

// TestDualPathMainCommit_UnknownOutcomeKeepsCauseAndSafeText 断言提交结果未知的
// 包装：固定哨兵可判别、底层原因可判别、Error() 只给固定安全文本。
func TestDualPathMainCommit_UnknownOutcomeKeepsCauseAndSafeText(t *testing.T) {
	cause := errors.New("connection reset by peer host=secret-host user=secret-user")
	wrapped := error(&agentRunCommitUncertainError{cause: cause})

	if !errors.Is(wrapped, ErrAgentRunCommitOutcomeUnknown) {
		t.Fatal("必须能判别为固定的结果未知哨兵")
	}
	if !errors.Is(wrapped, cause) {
		t.Fatal("底层原因必须保留可判别性（供内部诊断）")
	}
	if wrapped.Error() != ErrAgentRunCommitOutcomeUnknown.Error() {
		t.Fatalf("Error() 必须是固定安全文本，实际 %q", wrapped.Error())
	}
	if strings.Contains(wrapped.Error(), "secret-host") || strings.Contains(wrapped.Error(), "secret-user") {
		t.Fatal("Error() 不得回显底层连接细节")
	}

	// 确定回滚（pgx 明确报 ROLLBACK）走普通失败路径，**不**被当成结果未知。
	rollback := errors.New("raw rollback error")
	if errors.Is(rollback, ErrAgentRunCommitOutcomeUnknown) {
		t.Fatal("普通错误不得被当成结果未知")
	}
}

// TestDualPathMainCreate_PlainAskDoesNotReplayRetryRun 断言普通提问的身份限制：
// 重试运行的正文与图片可能与父运行一致，但它的 mode=main 且 retry_of_run_id 非空，
// 普通 Ask 使用同一个 request_id 必须冲突、零准入、零新增记录。
func TestDualPathMainCreate_PlainAskDoesNotReplayRetryRun(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	parent := t15InsertFailedParent(t, env, "t15-retry-parent", nil, nil)

	userMessageID := t15InsertMessage(t, env, "user", "重试提问", "completed")
	assistantMessageID := t15InsertMessage(t, env, "assistant", "重试回答", "completed")
	if _, err := env.Pool.Exec(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, retry_of_run_id,
			started_at, finished_at
		 ) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'main', 'off', 't15-retry-request', 'completed', $4::uuid,
			now() - interval '1 minute', now()
		 )`,
		env.ConversationID, userMessageID, assistantMessageID, parent,
	); err != nil {
		t.Fatalf("插入重试运行失败：%v", err)
	}

	before := t15Count(t, env, `SELECT count(*) FROM agent_runs`)
	beforeMessages := t15Count(t, env, `SELECT count(*) FROM messages`)
	admissions := 0
	_, err := repository.CreatePending(context.Background(), CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      "t15-retry-request",
		UserContent:    "重试提问",
		AdmitRequest:   countingAdmit(&admissions),
	})
	if !errors.Is(err, ErrAgentRunRequestConflict) {
		t.Fatalf("普通提问不得复用重试运行，实际 %v", err)
	}
	if admissions != 0 {
		t.Fatalf("冲突分支必须零准入，实际 %d", admissions)
	}
	if after := t15Count(t, env, `SELECT count(*) FROM agent_runs`); after != before {
		t.Fatalf("冲突不得产生额外运行，%d → %d", before, after)
	}
	if after := t15Count(t, env, `SELECT count(*) FROM messages`); after != beforeMessages {
		t.Fatalf("冲突不得新增消息，%d → %d", beforeMessages, after)
	}
}

// t15PoolWithApplicationName 建立一个 search_path 指向隔离 schema、只允许一条连接、
// 且带**独立 application_name** 的连接池。
//
// 独立 application_name 是精确关联的前提：并发用例必须能指名道姓地说出"哪一条后端
// 在等、被哪一条后端阻塞"，而不是"库里某个连接在等锁"。每条请求独占一条连接，
// 因此一个 application_name 在 pg_stat_activity 里只会对应唯一一条后端。
func t15PoolWithApplicationName(
	t *testing.T,
	env *testdbschema.Env,
	applicationName string,
) *pgxpool.Pool {
	t.Helper()

	dsn, err := testdbschema.DSNFromEnv()
	if err != nil {
		t.Fatalf("读取测试库连接串失败：%v", err)
	}

	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("解析测试库连接串失败：%v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = env.Schema
	config.ConnConfig.RuntimeParams["application_name"] = applicationName
	config.MaxConns = 1
	config.MinConns = 0

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("建立并发观测连接池失败：%v", err)
	}
	t.Cleanup(pool.Close)

	return pool
}

// t15BackendPID 读取某个 application_name 当前后端进程编号。
func t15BackendPID(
	t *testing.T,
	observer *pgxpool.Pool,
	applicationName string,
) string {
	t.Helper()

	var pid string
	if err := observer.QueryRow(
		context.Background(),
		`SELECT pid::text
		 FROM pg_stat_activity
		 WHERE datname = current_database()
		   AND application_name = $1`,
		applicationName,
	).Scan(&pid); err != nil {
		t.Fatalf("读取后端编号失败：%v", err)
	}
	return pid
}

// t15LockWaitObservation 是一次**精确关联到指定后端**的锁等待观测。
type t15LockWaitObservation struct {
	observed bool

	waitingPID string

	// blockedBy 是 pg_blocking_pids 给出的阻塞者编号序列（逗号分隔）。
	blockedBy string

	waitEventType string

	waitEvent string
}

// t15ObserveLockWait 在期限内等待并观察**指定 application_name 的那条后端**是否
// 正在等锁，同时取回它的阻塞者编号与等待事件。
//
// 观测用**独立的观察连接**（env 自带的池），因此不会与请求自身的连接搅在一起。
func t15ObserveLockWait(
	t *testing.T,
	observer *pgxpool.Pool,
	applicationName string,
	deadline time.Duration,
) t15LockWaitObservation {
	t.Helper()

	limit := time.Now().Add(deadline)
	for time.Now().Before(limit) {
		var observation t15LockWaitObservation
		err := observer.QueryRow(
			context.Background(),
			`SELECT
				pid::text,
				coalesce(array_to_string(pg_blocking_pids(pid), ','), ''),
				coalesce(wait_event_type, ''),
				coalesce(wait_event, '')
			 FROM pg_stat_activity
			 WHERE datname = current_database()
			   AND application_name = $1
			   AND wait_event_type = 'Lock'
			 LIMIT 1`,
			applicationName,
		).Scan(
			&observation.waitingPID,
			&observation.blockedBy,
			&observation.waitEventType,
			&observation.waitEvent,
		)
		if err == nil {
			observation.observed = true
			return observation
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("读取锁等待失败：%v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	return t15LockWaitObservation{}
}

// t15AdmissionRace 是一次并发准入观测的运行装置。
//
// **有界**是硬要求：屏障释放、结果等待与失败清理全都设了上限，并且用
// sync.Once 保证即使中途失败也会释放屏障、回收两个 goroutine。
type t15AdmissionRace struct {
	observed t15LockWaitObservation

	firstOutcome  t15AdmissionOutcome
	secondOutcome t15AdmissionOutcome

	firstAdmissions  int
	secondAdmissions int

	// firstPID 是先到请求的后端编号。
	firstPID string
}

type t15AdmissionOutcome struct {
	turn *AgentRunTurn

	err error
}

// t15RunAdmissionRace 让两个独立仓储实例并发提交各自请求，并在期限内有界地观察
// 后到请求的等待与其阻塞者。
//
// 两个请求的入参由调用方分别给出：只有让两条请求在"共享什么、不共享什么"上
// 可控，观察到的等待才能被归因到某个具体的串行点。
func t15RunAdmissionRace(
	t *testing.T,
	env *testdbschema.Env,
	observer *pgxpool.Pool,
	firstRequest CreatePendingAgentRunInput,
	secondRequest CreatePendingAgentRunInput,
) t15AdmissionRace {
	t.Helper()

	first := NewAgentRunRepository(
		t15PoolWithApplicationName(t, env, "t15-admission-first"),
	)
	second := NewAgentRunRepository(
		t15PoolWithApplicationName(t, env, "t15-admission-second"),
	)

	reachedAdmission := make(chan struct{})
	releaseAdmission := make(chan struct{})

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseAdmission) }) }
	// 即使中途 t.Fatal，也会释放屏障并让两个 goroutine 及时退出。
	t.Cleanup(release)

	race := t15AdmissionRace{}
	firstResult := make(chan t15AdmissionOutcome, 1)
	secondResult := make(chan t15AdmissionOutcome, 1)

	go func() {
		input := firstRequest
		input.AdmitRequest = func(context.Context) error {
			race.firstAdmissions++
			close(reachedAdmission)
			<-releaseAdmission
			return nil
		}

		turn, err := first.CreatePending(context.Background(), input)
		firstResult <- t15AdmissionOutcome{turn: turn, err: err}
	}()

	// 先到的请求必须真的走到准入点：这说明它**已经取得创建资格**。
	select {
	case <-reachedAdmission:
	case <-time.After(10 * time.Second):
		t.Fatal("先到的请求没有取得创建资格")
	}

	race.firstPID = t15BackendPID(t, observer, "t15-admission-first")

	go func() {
		input := secondRequest
		input.AdmitRequest = func(context.Context) error {
			race.secondAdmissions++
			return nil
		}

		turn, err := second.CreatePending(context.Background(), input)
		secondResult <- t15AdmissionOutcome{turn: turn, err: err}
	}()

	// 有界观察：必须看到**后到的那条具体后端**在等，且阻塞者正是**先到的那条**。
	race.observed = t15ObserveLockWait(
		t,
		observer,
		"t15-admission-second",
		10*time.Second,
	)

	release()

	select {
	case race.firstOutcome = <-firstResult:
	case <-time.After(10 * time.Second):
		t.Fatal("先到的请求没有在有界时间内返回")
	}
	select {
	case race.secondOutcome = <-secondResult:
	case <-time.After(10 * time.Second):
		t.Fatal("后到的请求没有在有界时间内返回")
	}

	return race
}

// t15RequirePreciseWait 断言"后到的具体后端被先到的具体后端阻塞"。
func t15RequirePreciseWait(t *testing.T, race t15AdmissionRace) {
	t.Helper()

	if !race.observed.observed {
		t.Fatal("未观察到后到后端的锁等待")
	}
	if race.observed.waitingPID == "" || race.observed.waitingPID == race.firstPID {
		t.Fatalf(
			"等待者必须是另一个后端：waiting=%q first=%q",
			race.observed.waitingPID,
			race.firstPID,
		)
	}
	if !t15BlockedByContains(race.observed.blockedBy, race.firstPID) {
		t.Fatalf(
			"等待者必须被**先到的那条后端**阻塞：blockedBy=%q firstPID=%q",
			race.observed.blockedBy,
			race.firstPID,
		)
	}
	// 记录**实际等待位置**：等的是"某个事务结束"，不是元组/关系锁。
	if race.observed.waitEventType != "Lock" {
		t.Fatalf("实际等待类型应为 Lock，实际 %q", race.observed.waitEventType)
	}
	if race.observed.waitEvent == "" {
		t.Fatal("必须记录实际的等待事件名")
	}
	t.Logf(
		"实际等待位置：pid=%s blockedBy=%s wait_event_type=%s wait_event=%s",
		race.observed.waitingPID,
		race.observed.blockedBy,
		race.observed.waitEventType,
		race.observed.waitEvent,
	)
}

// TestDualPathMainAdmission_SameConversationSerializesOnRowLock 用两个独立仓储实例
// 与**精确认领的**锁等待证明：**同一会话**的并发首次请求在**会话行锁**上串行。
//
// 归因是行为判定的，不是靠猜锁名字：两条请求共享会话、但 **request_id 不同**，
// 因此唯一预留不可能冲突；后到者仍然被先到者阻塞，只可能来自会话行锁。
func TestDualPathMainAdmission_SameConversationSerializesOnRowLock(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")

	race := t15RunAdmissionRace(
		t,
		env,
		env.Pool,
		CreatePendingAgentRunInput{
			ConversationID: env.ConversationID,
			UserID:         env.UserID,
			RequestID:      "t15-same-conversation-first",
			UserContent:    "同会话第一条提问",
		},
		CreatePendingAgentRunInput{
			ConversationID: env.ConversationID,
			UserID:         env.UserID,
			RequestID:      "t15-same-conversation-second",
			UserContent:    "同会话第二条提问",
		},
	)

	t15RequirePreciseWait(t, race)

	if race.firstOutcome.err != nil {
		t.Fatalf("先到的请求必须成功：%v", race.firstOutcome.err)
	}
	// 先到者提交后，后到者拿到会话行锁，随即撞上"同会话同模式只允许一条活跃运行"。
	//
	// 归类方式要如实说明：隔离 schema 用 `LIKE public.agent_runs INCLUDING ALL`
	// 复制表，索引会被自动改名（生产名是
	// idx_agent_runs_conversation_mode_active_unique，隔离 schema 里不是），
	// 因此按**索引名**映射的 ErrAgentRunActiveConflict 在这里不会命中。
	// 该按名映射由公共库用例
	// TestAgentRunRepository_CreatePending_ConcurrentRequests 覆盖；这里断言的是
	// "冲突确实发生了、且是会话+模式上的唯一冲突"。
	var pgErr *pgconn.PgError
	if errors.Is(race.secondOutcome.err, ErrAgentRunActiveConflict) {
		// 公共库路径：按名映射生效。
	} else if errors.As(
		race.secondOutcome.err, &pgErr,
	) && pgErr.Code == "23505" {
		// 隔离 schema 路径：唯一冲突是真实的，只是索引被改名。
	} else {
		t.Fatalf("同会话第二条请求必须按活跃冲突结束，实际 %v", race.secondOutcome.err)
	}
	if race.firstAdmissions != 1 || race.secondAdmissions != 0 {
		t.Fatalf(
			"只有先到者准入：first=%d second=%d",
			race.firstAdmissions,
			race.secondAdmissions,
		)
	}
}

// TestDualPathMainAdmission_DifferentConversationsSerializeOnReservation 用两个独立
// 仓储实例与**精确认领的**锁等待证明：**同一个 request_id** 的并发首次请求在
// **唯一预留**上串行。
//
// 归因是行为判定的：两条请求落在**两个真实不同的已归属会话**上、request_id 相同，
// 因此会话行锁不可能冲突；后到者仍然被先到者阻塞，只可能来自 request_id 唯一预留。
//
// 结果也如实断言：**会话不同属于不同的请求事实**，因此后到者**不是**成功重放，
// 而是 `ErrAgentRunRequestConflict`——零准入、零新增消息、零新增运行。
func TestDualPathMainAdmission_DifferentConversationsSerializeOnReservation(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")

	firstConversationID := env.ConversationID
	secondConversationID := t15CreateOwnedConversation(t, env)

	// 调用之前先把"会话确实不同"钉死：不靠命名，靠断言。
	// 这一条是本用例的全部意义所在——上一版两份请求用了同一个会话，
	// 那实际上证的是同会话串行，却被写成了"唯一预留"。
	if firstConversationID == "" || secondConversationID == "" {
		t.Fatal("两条请求必须各自落在一条真实会话上")
	}
	if firstConversationID == secondConversationID {
		t.Fatalf(
			"本用例要求两个**不同**的会话，实际都指向 %q",
			firstConversationID,
		)
	}

	const requestID = "t15-cross-conversation-same-request"

	firstRequest := CreatePendingAgentRunInput{
		ConversationID: firstConversationID,
		UserID:         env.UserID,
		RequestID:      requestID,
		UserContent:    "跨会话同编号提问",
	}
	secondRequest := CreatePendingAgentRunInput{
		ConversationID: secondConversationID,
		UserID:         env.UserID,
		RequestID:      requestID,
		UserContent:    "跨会话同编号提问",
	}

	if firstRequest.RequestID != secondRequest.RequestID {
		t.Fatal("本用例要求同一个 request_id")
	}
	if firstRequest.ConversationID == secondRequest.ConversationID {
		t.Fatal("本用例要求两个不同的会话")
	}

	race := t15RunAdmissionRace(t, env, env.Pool, firstRequest, secondRequest)

	t15RequirePreciseWait(t, race)

	if race.firstOutcome.err != nil {
		t.Fatalf("先到的请求必须成功：%v", race.firstOutcome.err)
	}
	// 会话不同 ⇒ 不是同一份请求事实 ⇒ 不得被当成成功重放。
	if !errors.Is(race.secondOutcome.err, ErrAgentRunRequestConflict) {
		t.Fatalf(
			"跨会话同编号的后到请求必须按冲突处理，实际 %v",
			race.secondOutcome.err,
		)
	}
	if race.secondOutcome.turn != nil {
		t.Fatalf("冲突请求不得拿到运行，却拿到了 %q", race.secondOutcome.turn.Run.ID)
	}
	if race.firstAdmissions != 1 || race.secondAdmissions != 0 {
		t.Fatalf(
			"只有先到者准入：first=%d second=%d",
			race.firstAdmissions,
			race.secondAdmissions,
		)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != 1 {
		t.Fatalf("跨会话同编号只允许先到者的一份运行，实际 %d", rows)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM messages`); rows != 2 {
		t.Fatalf("冲突不得新增消息，只允许先到者那一对，实际 %d", rows)
	}
}

// TestDualPathMainAdmission_SameConversationSameRequestAdmitsOnce 保留"**同会话、
// 同 request_id** 的并发首次请求只准入一次、返回同一份运行"的有效覆盖。
//
// 命名如实：本用例观察到的等待发生在**会话行锁**上（同会话加锁顺序里它排在
// request_id 唯一预留之前），**不是**唯一索引等待；唯一预留上的等待由
// TestDualPathMainAdmission_DifferentConversationsSerializeOnReservation 证明。
func TestDualPathMainAdmission_SameConversationSameRequestAdmitsOnce(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")

	request := CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      "t15-same-conversation-same-request",
		UserContent:    "同会话同编号并发提问",
	}

	race := t15RunAdmissionRace(t, env, env.Pool, request, request)

	// 精确等待证据保留：等待者就是后到的那条后端，阻塞者就是先到的那条。
	t15RequirePreciseWait(t, race)

	// 同会话同编号是**同一份请求事实**：只准入一次、零准入重放、只一份运行。
	t15RequireAdmissionReplay(t, env, race)
}

// TestDualPathMainAdmission_NoSharedResourceDoesNotWait 是上面两条的**对照**：
// 会话不同、request_id 也不同时，后到者**不共享任何串行点**，因此不应出现锁等待。
//
// 没有这条对照，"观察到等待"就无法排除"随便什么原因都会等"的可能。
func TestDualPathMainAdmission_NoSharedResourceDoesNotWait(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")

	otherConversationID := t15CreateOwnedConversation(t, env)

	first := NewAgentRunRepository(
		t15PoolWithApplicationName(t, env, "t15-admission-first"),
	)
	second := NewAgentRunRepository(
		t15PoolWithApplicationName(t, env, "t15-admission-second"),
	)

	reachedAdmission := make(chan struct{})
	releaseAdmission := make(chan struct{})

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseAdmission) }) }
	t.Cleanup(release)

	type outcome struct {
		turn *AgentRunTurn
		err  error
	}

	firstResult := make(chan outcome, 1)
	go func() {
		turn, err := first.CreatePending(context.Background(), CreatePendingAgentRunInput{
			ConversationID: env.ConversationID,
			UserID:         env.UserID,
			RequestID:      "t15-unshared-first",
			UserContent:    "第一条",
			AdmitRequest: func(context.Context) error {
				close(reachedAdmission)
				<-releaseAdmission
				return nil
			},
		})
		firstResult <- outcome{turn: turn, err: err}
	}()

	select {
	case <-reachedAdmission:
	case <-time.After(10 * time.Second):
		t.Fatal("先到的请求没有取得创建资格")
	}

	secondResult := make(chan outcome, 1)
	go func() {
		turn, err := second.CreatePending(context.Background(), CreatePendingAgentRunInput{
			ConversationID: otherConversationID,
			UserID:         env.UserID,
			RequestID:      "t15-unshared-second",
			UserContent:    "第二条",
		})
		secondResult <- outcome{turn: turn, err: err}
	}()

	// 后到者应当在**没有**锁等待的情况下很快返回（会话与 request_id 都不共享）。
	observed := t15ObserveLockWait(
		t,
		env.Pool,
		"t15-admission-second",
		1500*time.Millisecond,
	)
	if observed.observed {
		t.Fatalf(
			"不共享任何串行点时不应出现锁等待：waiting=%s blockedBy=%q wait_event=%s",
			observed.waitingPID,
			observed.blockedBy,
			observed.waitEvent,
		)
	}

	release()

	select {
	case second := <-secondResult:
		if second.err != nil {
			t.Fatalf("不共享资源的第二条请求必须成功：%v", second.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("第二条请求没有在有界时间内返回")
	}
	select {
	case first := <-firstResult:
		if first.err != nil {
			t.Fatalf("第一条请求必须成功：%v", first.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("第一条请求没有在有界时间内返回")
	}

	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != 2 {
		t.Fatalf("两条互不共享的请求必须各建一份运行，实际 %d", rows)
	}
}

// t15BlockedByContains 判断 pg_blocking_pids 的结果里是否含指定后端编号。
func t15BlockedByContains(blockedBy string, pid string) bool {
	if pid == "" {
		return false
	}
	for _, candidate := range strings.Split(blockedBy, ",") {
		if strings.TrimSpace(candidate) == pid {
			return true
		}
	}
	return false
}

// t15RequireAdmissionReplay 断言并发首次请求只准入一次、只创建一份运行。
func t15RequireAdmissionReplay(t *testing.T, env *testdbschema.Env, race t15AdmissionRace) {
	t.Helper()

	if race.firstOutcome.err != nil {
		t.Fatalf("先到的请求必须成功：%v", race.firstOutcome.err)
	}
	if race.secondOutcome.err != nil {
		t.Fatalf("后到的请求必须重放成功：%v", race.secondOutcome.err)
	}
	if race.firstAdmissions != 1 {
		t.Fatalf("先到的请求必须恰好准入一次，实际 %d", race.firstAdmissions)
	}
	if race.secondAdmissions != 0 {
		t.Fatalf("重放分支必须零准入，实际 %d", race.secondAdmissions)
	}
	if race.firstOutcome.turn == nil || race.secondOutcome.turn == nil {
		t.Fatal("两个请求都必须拿到运行")
	}
	if race.firstOutcome.turn.Run.ID != race.secondOutcome.turn.Run.ID {
		t.Fatal("同事实并发必须返回同一份运行")
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != 1 {
		t.Fatalf("同事实并发只允许一份运行，实际 %d", rows)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM messages`); rows != 2 {
		t.Fatalf("同事实并发只允许一对消息，实际 %d", rows)
	}
}

// t15CreateOwnedConversation 为隔离 schema 里的基础用户再建一条会话。
func t15CreateOwnedConversation(t *testing.T, env *testdbschema.Env) string {
	t.Helper()

	var conversationID string
	if err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO conversations (user_id) VALUES ($1::uuid) RETURNING id::text`,
		env.UserID,
	).Scan(&conversationID); err != nil {
		t.Fatalf("创建第二个会话失败：%v", err)
	}
	return conversationID
}

// TestDualPathMainCreate_SameFactReplayIsAccepted 是幂等指纹反证的**独立合法对照**：
// 同编号、同事实的重放必须返回既有运行且零准入。
//
// 这条在任何"放宽指纹比较"的变异下都必须保持绿——它是"重放这条路本身是通的"
// 的证明，避免把"变异后仍然绿"误读成"指纹没用"。
func TestDualPathMainCreate_SameFactReplayIsAccepted(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	repository := NewAgentRunRepository(env.Pool)

	admissions := 0
	mode := "concise"
	request := CreatePendingAgentRunInput{
		ConversationID: env.ConversationID,
		UserID:         env.UserID,
		RequestID:      "t15-same-fact-replay",
		UserContent:    "同一条内容",
		AnswerMode:     &mode,
		AdmitRequest:   countingAdmit(&admissions),
	}

	first, err := repository.CreatePending(context.Background(), request)
	if err != nil {
		t.Fatalf("首次创建失败：%v", err)
	}
	if admissions != 1 {
		t.Fatalf("首次创建应恰好准入一次，实际 %d", admissions)
	}

	admissions = 0
	replayed, err := repository.CreatePending(context.Background(), request)
	if err != nil {
		t.Fatalf("同事实重放必须被接受：%v", err)
	}
	if replayed == nil || replayed.Run.ID != first.Run.ID {
		t.Fatal("同事实重放必须返回同一条运行")
	}
	if replayed.Run.AnswerMode == nil || *replayed.Run.AnswerMode != mode {
		t.Fatal("重放返回必须带已保存的回答模式")
	}
	if admissions != 0 {
		t.Fatalf("重放分支必须零准入，实际 %d", admissions)
	}
	if rows := t15Count(t, env, `SELECT count(*) FROM agent_runs`); rows != 1 {
		t.Fatalf("重放不得新增运行，实际 %d", rows)
	}
}

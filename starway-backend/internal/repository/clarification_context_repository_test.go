package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/testdbschema"
)

// t15ClarificationRun 插入一条**已完成、result_kind=clarification** 的主线运行。
//
// 它是"可被用户回复的通用补问来源"：既有权威助手消息（补问正文），也有用户
// 消息（该轮的原题或补充）。
func t15ClarificationRun(
	t *testing.T,
	env *testdbschema.Env,
	requestID string,
	userContent string,
	assistantContent string,
	sourceRunID *string,
) (runID string, userMessageID string, assistantMessageID string) {
	t.Helper()

	userMessageID = t15InsertMessage(t, env, "user", userContent, "completed")
	assistantMessageID = t15InsertMessage(t, env, "assistant", assistantContent, "completed")

	mode := "concise"
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id, mode,
			memory_search_mode, request_id, status, started_at, finished_at,
			answer_mode, execution_path, result_kind, termination_reason,
			authoritative_message_id, source_run_id
		 ) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'completed',
			now() - interval '2 minutes', now() - interval '1 minute',
			$5, 'simple_workflow', 'clarification', 'clarification_released',
			$3::uuid, $6::uuid
		 ) RETURNING id::text`,
		env.ConversationID, userMessageID, assistantMessageID, requestID,
		mode, sourceRunID,
	).Scan(&runID)
	if err != nil {
		t.Fatalf("插入通用补问来源运行失败：%v", err)
	}
	return runID, userMessageID, assistantMessageID
}

func t15ContinuationRepository(t *testing.T) (*testdbschema.Env, *ClarificationContextRepository) {
	t.Helper()
	env := testdbschema.New(t, "dpmain_")
	return env, NewClarificationContextRepository(env.Pool)
}

// TestClarificationContext_LegalChainIsLoaded 断言两次补问的完整来源链：
// 链首原题、被回复补问、全部必要引用都按序号升序取回。
func TestClarificationContext_LegalChainIsLoaded(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	firstRun, _, firstAssistant := t15ClarificationRun(
		t, env, "t15-src-1", "第一轮原题", "第一轮补问", nil,
	)
	secondRun, secondUser, secondAssistant := t15ClarificationRun(
		t, env, "t15-src-2", "第一轮补充", "第二轮补问", &firstRun,
	)

	facts, err := repository.LoadContinuationSource(
		context.Background(),
		env.UserID,
		env.ConversationID,
		secondRun,
		MaxContinuationRequiredMessageIDs,
	)
	if err != nil {
		t.Fatalf("合法来源链必须可读取：%v", err)
	}

	if facts.SourceRunID != secondRun || facts.SourceMessageID != secondUser {
		t.Fatalf("来源运行/来源消息指向错误：%+v", facts)
	}
	if facts.SourceQuestionContent != "第一轮原题" {
		t.Fatalf("原题必须取**链首**逐字，实际 %q", facts.SourceQuestionContent)
	}
	if facts.ClarificationQuestion != "第二轮补问" {
		t.Fatalf("被回复补问必须取来源运行的权威助手消息，实际 %q", facts.ClarificationQuestion)
	}
	// 必要引用：链首用户 + 链首助手 + 第二轮用户 + 第二轮助手，按序号升序。
	if len(facts.RequiredMessageIDs) != 4 {
		t.Fatalf("必要引用应为 4 条，实际 %v", facts.RequiredMessageIDs)
	}
	if facts.RequiredMessageIDs[0] == secondUser || facts.RequiredMessageIDs[3] == secondUser {
		t.Fatalf("必要引用必须按序号升序（由旧到新），实际 %v", facts.RequiredMessageIDs)
	}
	if len(facts.ChainEntries) != 2 {
		t.Fatalf("链应由两跳组成，实际 %d", len(facts.ChainEntries))
	}
	// 第二跳的助手消息必须出现在引用里（中间条件不得丢失）。
	found := false
	for _, id := range facts.RequiredMessageIDs {
		if id == secondAssistant || id == firstAssistant {
			found = true
		}
	}
	if !found {
		t.Fatal("链上补问消息必须进入必要引用")
	}
}

// TestClarificationContext_RejectsForeignAndCrossConversation 断言越权与跨会话
// 统一按"来源不可用"拒绝，不泄露来源是否存在。
func TestClarificationContext_RejectsForeignAndCrossConversation(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	runID, _, _ := t15ClarificationRun(t, env, "t15-src-owned", "原题", "补问", nil)

	// ① 他用户：用另一个用户编号读取。
	otherUser := env.UserID
	if _, err := env.Pool.Exec(
		context.Background(),
		`INSERT INTO users (username, password_hash) VALUES ('t15_other', 'x')`,
	); err != nil {
		t.Fatalf("插入第二个用户失败：%v", err)
	}
	_ = otherUser

	var secondUserID string
	if err := env.Pool.QueryRow(
		context.Background(),
		`SELECT id::text FROM users WHERE username = 't15_other'`,
	).Scan(&secondUserID); err != nil {
		t.Fatalf("读取第二个用户失败：%v", err)
	}

	_, err := repository.LoadContinuationSource(
		context.Background(), secondUserID, env.ConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	)
	if !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("他用户读取必须统一拒绝，实际 %v", err)
	}

	// ② 跨会话：会话编号换成另一个会话。
	var secondConversationID string
	if err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO conversations (user_id, subject, education_stage)
		 VALUES ($1::uuid, 'math', 'high') RETURNING id::text`,
		env.UserID,
	).Scan(&secondConversationID); err != nil {
		t.Fatalf("插入第二个会话失败：%v", err)
	}

	_, err = repository.LoadContinuationSource(
		context.Background(), env.UserID, secondConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	)
	if !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("跨会话读取必须统一拒绝，实际 %v", err)
	}
}

// TestClarificationContext_RejectsCycle 断言链成环受控拒绝。
func TestClarificationContext_RejectsCycle(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	firstRun, _, _ := t15ClarificationRun(t, env, "t15-cycle-a", "甲", "问甲", nil)
	secondRun, _, _ := t15ClarificationRun(t, env, "t15-cycle-b", "乙", "问乙", &firstRun)

	// 人为制造环：甲运行再指回乙运行。
	if _, err := env.Pool.Exec(
		context.Background(),
		`UPDATE agent_runs SET source_run_id = $2::uuid WHERE id = $1::uuid`,
		firstRun, secondRun,
	); err != nil {
		t.Fatalf("制造环失败：%v", err)
	}

	_, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, secondRun,
		MaxContinuationRequiredMessageIDs,
	)
	if !errors.Is(err, ErrClarificationChainCycle) {
		t.Fatalf("成环必须受控拒绝，实际 %v", err)
	}
}

// TestClarificationContext_RejectsNonClarificationSource 断言非通用补问来源被拒。
func TestClarificationContext_RejectsNonClarificationSource(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	// 一条 result_kind 为 NULL 的旧主线运行：不是通用补问来源。
	legacy, _, _ := t15MainRun(t, env, "t15-legacy-source", t15RunOptions{})

	_, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, legacy,
		MaxContinuationRequiredMessageIDs,
	)
	if !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("非通用补问来源必须统一拒绝，实际 %v", err)
	}
}

// t15WindowRound 插入一轮**已完成消息**的主线运行，运行状态由调用方给出。
//
// 消息一律是 completed：窗口的谓词同时要求运行 completed，因此运行状态是
// "这一轮算不算窗口名额"的唯一开关。
func t15WindowRound(
	t *testing.T,
	env *testdbschema.Env,
	requestID string,
	runStatus string,
) (userMessageID string, assistantMessageID string) {
	t.Helper()

	userMessageID = t15Message(
		t, env, t15NextSequence(t, env), "user", "窗口轮次提问", "completed",
	)
	assistantMessageID = t15Message(
		t, env, t15NextSequence(t, env), "assistant", "窗口轮次回答", "completed",
	)

	var statement string
	var arguments []any
	switch runStatus {
	case "completed":
		statement = `INSERT INTO agent_runs (
				conversation_id, user_message_id, assistant_message_id, mode,
				memory_search_mode, request_id, status, started_at, finished_at
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'completed',
				now() - interval '1 minute', now()
			)`
		arguments = []any{
			env.ConversationID, userMessageID, assistantMessageID, requestID,
		}
	case "failed":
		statement = `INSERT INTO agent_runs (
				conversation_id, user_message_id, assistant_message_id, mode,
				memory_search_mode, request_id, status, started_at, finished_at,
				error_code, error_message
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'failed',
				now() - interval '1 minute', now(), 'runtime_unavailable', '失败'
			)`
		arguments = []any{
			env.ConversationID, userMessageID, assistantMessageID, requestID,
		}
	case "running":
		statement = `INSERT INTO agent_runs (
				conversation_id, user_message_id, assistant_message_id, mode,
				memory_search_mode, request_id, status, started_at
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, 'main', 'off', $4, 'running',
				now() - interval '1 minute'
			)`
		arguments = []any{
			env.ConversationID, userMessageID, assistantMessageID, requestID,
		}
	default:
		t.Fatalf("夹具不支持的状态：%s", runStatus)
	}

	if _, err := env.Pool.Exec(
		context.Background(),
		statement+` RETURNING id::text`,
		arguments...,
	); err != nil {
		t.Fatalf("插入窗口轮次失败：%v", err)
	}

	return userMessageID, assistantMessageID
}

// TestClarificationContext_WindowCoverage 断言窗口自检（固定 10 轮）：
//   - 必要引用在窗口内通过，被额外已完成轮次挤出窗口则整体拒绝（不截断）；
//   - failed / running 轮次**不占**窗口名额。
func TestClarificationContext_WindowCoverage(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	firstRun, _, _ := t15ClarificationRun(t, env, "t15-win-1", "窗口原题", "窗口补问", nil)
	secondRun, _, _ := t15ClarificationRun(t, env, "t15-win-2", "窗口补充", "窗口补问二", &firstRun)

	facts, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, secondRun,
		MaxContinuationRequiredMessageIDs,
	)
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}

	// 此时链上已有 2 轮已完成（链首轮 + 被回复轮）。

	// 插入 failed 与 running 轮次：它们不算窗口名额。
	t15WindowRound(t, env, "t15-win-failed", "failed")
	t15WindowRound(t, env, "t15-win-running", "running")

	// 再补 8 轮**已完成**：合计 2 + 8 = 10 轮，正好占满固定 10 轮窗口。
	for index := 0; index < 8; index++ {
		t15WindowRound(
			t,
			env,
			fmt.Sprintf("t15-win-fill-%d", index),
			"completed",
		)
	}

	beforeSequence := t15NextSequenceFor(t, env)

	// ① 恰好占满窗口：链仍在窗口内 ⇒ 通过。
	//
	// 这一条同时证明 failed / running 轮次**没有**挤占名额：如果它们也计入
	// 10 轮，链首轮早就被挤出去了。
	if err := repository.VerifyContinuationWindow(
		context.Background(), env.UserID, env.ConversationID, beforeSequence, 10,
		facts.RequiredMessageIDs,
	); err != nil {
		t.Fatalf("窗口恰好容纳整条链时不应拒绝：%v", err)
	}

	// ② 窗口过窄：链被挤出窗口 ⇒ 整体拒绝，而不是截断。
	if err := repository.VerifyContinuationWindow(
		context.Background(), env.UserID, env.ConversationID, beforeSequence, 1,
		facts.RequiredMessageIDs,
	); !errors.Is(err, ErrClarificationChainOutOfContext) {
		t.Fatalf("必要时序来源被挤出窗口必须整体拒绝，实际 %v", err)
	}

	// ③ 再补 1 轮已完成（合计 11 轮 > 10）：链首轮被挤出 ⇒ 整体拒绝。
	t15WindowRound(t, env, "t15-win-overflow", "completed")
	beforeSequence = t15NextSequenceFor(t, env)

	if err := repository.VerifyContinuationWindow(
		context.Background(), env.UserID, env.ConversationID, beforeSequence, 10,
		facts.RequiredMessageIDs,
	); !errors.Is(err, ErrClarificationChainOutOfContext) {
		t.Fatalf("被额外已完成轮次挤出窗口必须整体拒绝，实际 %v", err)
	}

	// ④ 对照：把窗口放宽到 11 轮，同一条链又回到窗口内。
	//     这证明 ③ 的红来自名额，而不是来自别的理由。
	if err := repository.VerifyContinuationWindow(
		context.Background(), env.UserID, env.ConversationID, beforeSequence, 11,
		facts.RequiredMessageIDs,
	); err != nil {
		t.Fatalf("窗口放宽后同一条链必须重新落在窗口内：%v", err)
	}
}

// t15MessageWithConversation 往指定会话插入一条已完成助手消息。
func t15MessageWithConversation(
	t *testing.T,
	env *testdbschema.Env,
	conversationID string,
	content string,
) string {
	t.Helper()
	var id string
	err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		 VALUES ($1::uuid, 900, 'assistant', $2, 'completed') RETURNING id::text`,
		conversationID, content,
	).Scan(&id)
	if err != nil {
		t.Fatalf("插入跨会话消息失败：%v", err)
	}
	return id
}

// TestClarificationContext_RejectsMisAssociatedMessages 断言关联层面的错配被拒绝：
// 消息属于别的会话、权威消息不是本次助手消息，都不能靠"数据库 CHECK 已保证"放行。
func TestClarificationContext_RejectsMisAssociatedMessages(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	// ① 助手消息属于**另一个会话**。
	var otherConversationID string
	if err := env.Pool.QueryRow(
		context.Background(),
		`INSERT INTO conversations (user_id, subject, education_stage)
		 VALUES ($1::uuid, 'math', 'high') RETURNING id::text`,
		env.UserID,
	).Scan(&otherConversationID); err != nil {
		t.Fatalf("插入第二个会话失败：%v", err)
	}

	foreignMessageID := t15MessageWithConversation(
		t, env, otherConversationID, "别处的助手消息",
	)
	runID, _, _ := t15ClarificationRun(t, env, "t15-misassoc", "原题", "补问", nil)
	if _, err := env.Pool.Exec(
		context.Background(),
		`UPDATE agent_runs SET assistant_message_id = $2::uuid WHERE id = $1::uuid`,
		runID, foreignMessageID,
	); err != nil {
		t.Fatalf("替换助手消息失败：%v", err)
	}

	if _, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("跨会话消息必须被拒绝，实际 %v", err)
	}

	// ② 权威消息不是本次运行的助手消息。
	_, _, otherAssistant := t15ClarificationRun(
		t, env, "t15-authority-other", "别的原题", "别的补问", nil,
	)
	targetRun, _, _ := t15ClarificationRun(t, env, "t15-authority-target", "原题", "补问", nil)
	if _, err := env.Pool.Exec(
		context.Background(),
		`UPDATE agent_runs SET authoritative_message_id = $2::uuid WHERE id = $1::uuid`,
		targetRun, otherAssistant,
	); err != nil {
		t.Fatalf("替换权威消息失败：%v", err)
	}

	if _, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, targetRun,
		MaxContinuationRequiredMessageIDs,
	); !errors.Is(err, ErrClarificationSourceInvalid) {
		t.Fatalf("权威消息错配必须被拒绝，实际 %v", err)
	}
}

// TestClarificationContext_RejectsTooManyReferences 断言引用超容量受控拒绝。
func TestClarificationContext_RejectsTooManyReferences(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	first, _, _ := t15ClarificationRun(t, env, "t15-refs-1", "甲", "问甲", nil)
	second, _, _ := t15ClarificationRun(t, env, "t15-refs-2", "乙", "问乙", &first)

	if _, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, second, 1,
	); !errors.Is(err, ErrClarificationChainTooDeep) {
		t.Fatalf("引用超容量必须受控拒绝，实际 %v", err)
	}
}

// t15ConstrainedPool 建立一条 search_path 指向隔离 schema、**只允许一条连接**的
// 连接池。占住它唯一的一条连接，就能让后续事务真实地**等待**而不是立刻返回。
func t15ConstrainedPool(t *testing.T, env *testdbschema.Env) *pgxpool.Pool {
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
	config.MaxConns = 1
	config.MinConns = 0

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("建立受限连接池失败：%v", err)
	}
	t.Cleanup(pool.Close)

	return pool
}

// TestClarificationContext_ReadIsBoundedByItsOwnDeadline 断言读取期限是**真实等待
// 之后被自己的期限终止**，而不是"给了个已取消的上下文所以随便报个错"。
//
// 手法：用只有一条连接的连接池并占住它，读取必然在取连接处等待；此时
//   ① 调用方给一个远大于仓储自带期限的宽松截止 ⇒ 必须由**仓储自己的**期限终止；
//   ② 调用方给一个更短的截止 ⇒ 必须由**更短的**截止终止。
// 只用"已取消的上下文"是证明不了任何事的：那种写法即使把自带期限删掉也照样变绿。
func TestClarificationContext_ReadIsBoundedByItsOwnDeadline(t *testing.T) {
	env := testdbschema.New(t, "dpmain_")
	pool := t15ConstrainedPool(t, env)
	repository := NewClarificationContextRepository(pool)

	ctx := context.Background()
	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("占住受限连接池失败：%v", err)
	}
	defer holder.Release()

	runID, _, _ := t15ClarificationRun(t, env, "t15-bounded", "原题", "补问", nil)

	// ① 宽松的外部截止：等待必须由仓储**自己**的期限界定。
	generous, cancelGenerous := context.WithTimeout(ctx, 30*time.Second)
	defer cancelGenerous()

	started := time.Now()
	_, err = repository.LoadContinuationSource(
		generous, env.UserID, env.ConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	)
	elapsed := time.Since(started)

	if err == nil {
		t.Fatal("连接被占满时读取必须失败（读取有界）")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("必须由期限终止等待，实际 %v", err)
	}
	if elapsed < 3*time.Second {
		t.Fatalf("必须**真实等待**到自带期限，实际只用了 %s", elapsed)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("自带期限没有生效，等待了 %s", elapsed)
	}

	// ② 更短的调用方截止：必须由更短的截止终止，而不是等满自带期限。
	short, cancelShort := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancelShort()

	started = time.Now()
	_, err = repository.LoadContinuationSource(
		short, env.UserID, env.ConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	)
	elapsed = time.Since(started)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("更短的调用方截止必须生效，实际 %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("更短的调用方截止没有生效，等待了 %s", elapsed)
	}

	// ③ 已取消的调用方上下文：仍然必须失败（这一条只作为补充，不作为有界性证据）。
	expired, cancelExpired := context.WithCancel(ctx)
	cancelExpired()

	if _, err := repository.LoadContinuationSource(
		expired, env.UserID, env.ConversationID, runID,
		MaxContinuationRequiredMessageIDs,
	); err == nil {
		t.Fatal("已取消的上下文必须让读取失败")
	}
}

// TestClarificationContext_LegalChainWithEqualFinishedAt 断言完成时间相等或有偏差
// 不影响链的合法性（完成时间来自应用时钟，不能作为方向判据）。
func TestClarificationContext_LegalChainWithEqualFinishedAt(t *testing.T) {
	env, repository := t15ContinuationRepository(t)

	first, _, _ := t15ClarificationRun(t, env, "t15-clock-1", "甲", "问甲", nil)
	second, _, _ := t15ClarificationRun(t, env, "t15-clock-2", "乙", "问乙", &first)

	// 两跳完成时间改成完全相同（跨实例时钟偏差的极端情形）。
	if _, err := env.Pool.Exec(
		context.Background(),
		`UPDATE agent_runs SET finished_at = now() WHERE id IN ($1::uuid, $2::uuid)`,
		first, second,
	); err != nil {
		t.Fatalf("统一完成时间失败：%v", err)
	}

	if _, err := repository.LoadContinuationSource(
		context.Background(), env.UserID, env.ConversationID, second,
		MaxContinuationRequiredMessageIDs,
	); err != nil {
		t.Fatalf("完成时间相等不得判定链非法：%v", err)
	}
}

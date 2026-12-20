package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
	"github.com/wxw-wxw-wxw/starway/internal/storage"
)

type dualPathE2EUnknownCommitAckFinalizer struct {
	repository *repository.AgentRunRepository
	used       bool
	calls      atomic.Int32
}

func (f *dualPathE2EUnknownCommitAckFinalizer) FinalizeMainRun(
	ctx context.Context,
	input repository.FinalizeMainRunInput,
) (*model.AgentRun, error) {
	f.calls.Add(1)
	run, err := f.repository.FinalizeMainRun(ctx, input)
	if err != nil {
		return run, err
	}
	if !f.used {
		f.used = true
		return nil, repository.ErrAgentRunCommitOutcomeUnknown
	}
	return run, nil
}

type dualPathE2ERecordingRunRepository struct {
	service.AgentRunStreamRepository
	failCalls   atomic.Int32
	cancelCalls atomic.Int32
}

func (r *dualPathE2ERecordingRunRepository) Fail(ctx context.Context, input repository.FailAgentRunInput) (*model.AgentRun, error) {
	r.failCalls.Add(1)
	return r.AgentRunStreamRepository.Fail(ctx, input)
}

func (r *dualPathE2ERecordingRunRepository) Cancel(ctx context.Context, input repository.CancelAgentRunInput) (*model.AgentRun, error) {
	r.cancelCalls.Add(1)
	return r.AgentRunStreamRepository.Cancel(ctx, input)
}

// TestDualPathEndToEnd_Integration crosses the production Go route, repositories,
// NDJSON client, Python Runtime app/factory/domain loop and Go SSE/persistence.
// Models are scripted only at physical HTTP; the independent quota adapter is
// recording/no-op. SessionAuth, dual-path allowlisting and persistence are real.
func TestDualPathEndToEnd_Integration(t *testing.T) {
	requireDualPathE2EEnv(t)
	previousGinMode := gin.Mode()
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(previousGinMode) })
	env := createAIImageE2EEnv(t)
	t.Cleanup(func() {
		// Exact ownership comes from successful guarded Put registrations only.
		if remaining := cleanupDualPathE2EObjectKeys(
			env.guard.createdSnapshot(), env.guard.Delete, env.objectStorage.Stat,
		); remaining != 0 {
			t.Errorf("本轮精确归属对象清理后仍有 %d 个对象存在或状态未知", remaining)
		}
	})

	// The shared image E2E fixture intentionally keeps its original 14-table
	// contract. This task adds the real step table only to its owned schema.
	ddlCtx, cancelDDL := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelDDL()
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"CREATE TABLE %s.agent_run_steps (LIKE public.agent_run_steps INCLUDING ALL)", env.schema,
	)); err != nil {
		t.Fatalf("创建本任务隔离步骤表失败：%v", err)
	}
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"ALTER TABLE %s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey FOREIGN KEY (run_id) REFERENCES %s.agent_runs(id) ON DELETE CASCADE",
		env.schema, env.schema,
	)); err != nil {
		t.Fatalf("补齐本任务隔离步骤外键失败：%v", err)
	}
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"CREATE FUNCTION %s.task17_reject_completed() RETURNS trigger LANGUAGE plpgsql AS $task17$ BEGIN IF NEW.status = 'completed' AND NEW.request_id LIKE 'task17-commit-failure-%%' THEN RAISE EXCEPTION 'task17 deferred completion failure' USING ERRCODE = '23514'; END IF; RETURN NEW; END $task17$; CREATE CONSTRAINT TRIGGER task17_reject_completed AFTER UPDATE ON %s.agent_runs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %s.task17_reject_completed()",
		env.schema, env.schema, env.schema,
	)); err != nil {
		t.Fatalf("创建延迟提交失败测试钩子失败：%v", err)
	}

	goListener := openDualPathE2EListener(t)
	python := startDualPathE2EPython(t, env, goListener)
	allowlistedID := aiImageE2ERandomUUID(t)
	quotaAdmission := &dualPathE2ERecordingAdmission{}
	server := buildDualPathE2EServer(t, env, python, os.Getenv(aiImageE2ERedisURLEnv), allowlistedID, goListener,
		dualPathE2EServerOptions{admission: quotaAdmission})
	user := createDualPathE2EUser(t, env, server, allowlistedID)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, user.UserID, user.ConversationID)
	})

	state := func() map[string]any {
		t.Helper()
		var value map[string]any
		if err := json.Unmarshal(python.controlJSON(t, http.MethodGet, "/state", nil), &value); err != nil {
			t.Fatalf("解析脚本模型计数失败：%v", err)
		}
		return value
	}
	roleCount := func(snapshot map[string]any, role string) int {
		t.Helper()
		roles, ok := snapshot["by_role"].(map[string]any)
		if !ok {
			t.Fatalf("脚本模型缺少角色计数")
		}
		count, _ := roles[role].(float64)
		return int(count)
	}
	countFor := func(requestID string) int {
		t.Helper()
		var count int
		if err := env.pool.QueryRow(context.Background(),
			"SELECT count(*) FROM agent_runs WHERE request_id = $1", requestID,
		).Scan(&count); err != nil {
			t.Fatalf("读取运行权威计数失败：%v", err)
		}
		return count
	}
	assertUsage := func(requestID string, before, after map[string]any, estimated *bool) {
		t.Helper()
		beforeCalls, beforeOK := before["calls"].([]any)
		afterCalls, afterOK := after["calls"].([]any)
		if !beforeOK || !afterOK {
			t.Fatalf("计量对账缺少脚本物理调用记录")
		}
		var started int
		var charged int64
		var recordedEstimate *bool
		if err := env.pool.QueryRow(context.Background(), `
			SELECT model_requests_started, charged_tokens, usage_estimated
			FROM agent_runs WHERE request_id = $1
		`, requestID).Scan(&started, &charged, &recordedEstimate); err != nil {
			t.Fatalf("读取权威计量事实失败：%v", err)
		}
		physical := afterCalls[len(beforeCalls):]
		var reportedTotal int64
		allUsageKnown := true
		for _, rawCall := range physical {
			call, ok := rawCall.(map[string]any)
			if !ok || call["response_status"] != float64(http.StatusOK) || call["response_write_completed"] != true {
				allUsageKnown = false
				continue
			}
			total, ok := call["reported_total_tokens"].(float64)
			if !ok || total <= 0 {
				allUsageKnown = false
				continue
			}
			reportedTotal += int64(total)
		}
		if started != len(physical) || charged <= 0 ||
			(estimated != nil && (recordedEstimate == nil || *recordedEstimate != *estimated)) {
			t.Fatalf("权威计量与 SDK 物理请求不一致：requests=%d physical=%d charged_positive=%t estimated_known=%t",
				started, len(physical), charged > 0, recordedEstimate != nil)
		}
		if recordedEstimate != nil && !*recordedEstimate && (!allUsageKnown || charged != reportedTotal) {
			t.Fatalf("精确用量未与权威收费逐 token 对账：charged=%d reported=%d all_known=%t",
				charged, reportedTotal, allUsageKnown)
		}
	}
	assertUsageForCase := func(requestID, caseID string, snapshot map[string]any, exact bool) {
		t.Helper()
		calls, ok := snapshot["calls"].([]any)
		if !ok {
			t.Fatal("计量对账缺少 SDK 调用快照")
		}
		var physical int
		var reported int64
		for _, raw := range calls {
			call, ok := raw.(map[string]any)
			if !ok || call["case_id"] != caseID {
				continue
			}
			physical++
			if total, ok := call["reported_total_tokens"].(float64); ok {
				reported += int64(total)
			}
		}
		var started int
		var charged int64
		var estimated *bool
		if err := env.pool.QueryRow(context.Background(), `SELECT model_requests_started, charged_tokens, usage_estimated FROM agent_runs WHERE request_id = $1`, requestID).Scan(&started, &charged, &estimated); err != nil {
			t.Fatalf("读取并发场景权威计量失败")
		}
		if started != physical || charged <= 0 {
			t.Fatalf("并发场景物理请求计量不一致：started=%d physical=%d", started, physical)
		}
		if exact && (estimated == nil || *estimated || charged != reported) {
			t.Fatalf("已知 usage 未精确对账：charged=%d reported=%d estimated_known=%t", charged, reported, estimated != nil)
		}
	}

	// A real SessionAuth request is allowlisted, explicitly selects deep, and
	// crosses Python's production solver/checker before Go publishes completion.
	before := state()
	requestID := "task17-deep-" + aiImageE2ERandomHex(t, 8)
	deepQuestion := "计算 1+1，并给出结果。"
	runRequestID := askDualPathE2E(t, server, user, requestID, "deep", deepQuestion)
	admissionsBeforeReplay := quotaAdmission.calls.Load()
	beforeReplay := state()
	replayResponse, replayRaw := server.doJSON(t, http.MethodPost,
		"/api/v1/conversations/"+user.ConversationID+"/messages", user,
		map[string]any{"request_id": requestID, "answer_mode": "deep", "content": "TASK17_CASE=" + requestID + " " + deepQuestion})
	if replayResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("相同事实重放未被幂等接受：status=%d", replayResponse.StatusCode)
	}
	var replayTurn struct {
		Run struct {
			RequestID string `json:"request_id"`
		} `json:"run"`
	}
	if err := json.Unmarshal(replayRaw, &replayTurn); err != nil || replayTurn.Run.RequestID != runRequestID {
		t.Fatal("幂等重放未指向同一运行")
	}
	conflictResponse, _ := server.doJSON(t, http.MethodPost,
		"/api/v1/conversations/"+user.ConversationID+"/messages", user,
		map[string]any{"request_id": requestID, "answer_mode": "deep", "content": "TASK17_CASE=" + requestID + " changed request facts"})
	if conflictResponse.StatusCode != http.StatusConflict || countFor(requestID) != 1 {
		t.Fatalf("请求事实冲突未拒绝或产生了第二条运行")
	}
	if len(state()["calls"].([]any)) != len(beforeReplay["calls"].([]any)) {
		t.Fatal("重放/冲突在 stream 前不应触发模型调用")
	}
	if quotaAdmission.calls.Load() != admissionsBeforeReplay {
		t.Fatal("重放或冲突再次调用了配额准入")
	}
	var originalMessageCount int
	if err := env.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM messages m JOIN agent_runs r ON m.id IN (r.user_message_id, r.assistant_message_id) WHERE r.request_id = $1", requestID,
	).Scan(&originalMessageCount); err != nil || originalMessageCount != 2 {
		t.Fatal("重放或冲突改变了本运行的两条消息事实")
	}
	events := streamDualPathE2E(t, server, user, runRequestID)
	completed := requireDualPathCompleted(t, events)
	var persistedRunID, persistedStatus, persistedMode string
	var authoritativeMessageID string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT id::text, status, answer_mode, authoritative_message_id::text
		FROM agent_runs WHERE request_id = $1
	`, runRequestID).Scan(&persistedRunID, &persistedStatus, &persistedMode, &authoritativeMessageID); err != nil {
		t.Fatalf("读取成功运行权威事实失败：%v", err)
	}
	if completed.RunID != persistedRunID || completed.MainResult == nil || completed.MainResult.Body == "" {
		t.Fatalf("completed 帧缺少运行身份或正文")
	}
	if persistedStatus != model.AgentRunStatusCompleted || persistedMode != "deep" || authoritativeMessageID == "" {
		t.Fatalf("运行持久化事实不匹配：status=%s mode=%s authoritative=%t", persistedStatus, persistedMode, authoritativeMessageID != "")
	}
	var persistedAnswer string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT content FROM messages WHERE id = $1::uuid", authoritativeMessageID,
	).Scan(&persistedAnswer); err != nil {
		t.Fatalf("读取权威回答失败：%v", err)
	}
	if persistedAnswer == "" || persistedAnswer != completed.MainResult.Body {
		t.Fatalf("SSE 正文与权威回答不一致")
	}
	var steps []model.AgentRunStep
	stepRepository := repository.NewAgentRunStepRepository(env.pool)
	steps, err := stepRepository.ListStepsOrdered(context.Background(), persistedRunID)
	if err != nil {
		t.Fatalf("读取真实运行步骤失败：%v", err)
	}
	seenSolver, seenChecker := false, false
	for index, step := range steps {
		if index > 0 && steps[index-1].StepNo >= step.StepNo {
			t.Fatalf("步骤序号没有严格递增")
		}
		seenSolver = seenSolver || step.Role == model.AgentRunStepRoleSolver
		seenChecker = seenChecker || step.Role == model.AgentRunStepRoleChecker
	}
	if !seenSolver || !seenChecker {
		t.Fatalf("持久化步骤缺少真实 solver/checker 行动")
	}
	after := state()
	if roleCount(after, "solver")-roleCount(before, "solver") != 1 || roleCount(after, "checker")-roleCount(before, "checker") != 1 {
		t.Fatalf("物理模型边界没有记录 solver 与 checker 请求")
	}
	if countFor(requestID) != 1 {
		t.Fatalf("深度请求未形成唯一权威运行")
	}
	knownUsage := false
	assertUsage(requestID, before, after, &knownUsage)
	if roleCount(after, "classifier") != roleCount(before, "classifier") {
		t.Fatal("deep 路径不允许执行分类请求")
	}
	// Exercise the real history HTTP projection, not just a direct PG read.
	historyResponse, historyRaw := server.doJSON(t, http.MethodGet,
		"/api/v1/conversations/"+user.ConversationID+"/messages?limit=50", user, nil)
	var history struct {
		Items []struct {
			ID      string `json:"id"`
			Content string `json:"content"`
			Run     *struct {
				RunID                string  `json:"run_id"`
				AnswerMode           *string `json:"answer_mode"`
				ExecutionPath        *string `json:"execution_path"`
				VerificationStrength *string `json:"check_strength"`
				ChargedTokens        *int64  `json:"charged_tokens"`
			} `json:"run"`
		} `json:"items"`
	}
	if historyResponse.StatusCode != http.StatusOK || json.Unmarshal(historyRaw, &history) != nil {
		t.Fatal("正式历史接口读取失败")
	}
	foundHistory := false
	for _, item := range history.Items {
		if item.ID == authoritativeMessageID {
			foundHistory = item.Content == persistedAnswer && item.Run != nil &&
				item.Run.RunID == persistedRunID && item.Run.AnswerMode != nil && *item.Run.AnswerMode == "deep" &&
				item.Run.ExecutionPath != nil && *item.Run.ExecutionPath == "agent" &&
				item.Run.VerificationStrength != nil && *item.Run.VerificationStrength == "semantic" &&
				item.Run.ChargedTokens != nil && *item.Run.ChargedTokens == 208
		}
	}
	if !foundHistory {
		t.Fatal("正式历史接口与 PG/SSE 的运行事实不一致")
	}

	// Two real requests execute concurrently with disjoint model controls. A's
	// one-shot 503 must remain attached to A while B performs its checker revision.
	concurrentA := "task17-concurrent-a-" + aiImageE2ERandomHex(t, 8)
	concurrentB := "task17-concurrent-b-" + aiImageE2ERandomHex(t, 8)
	userB := *user
	userB.ConversationID = createDualPathE2EConversation(t, server, user)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, userB.UserID, userB.ConversationID)
	})
	python.configureCase(t, concurrentA, map[string]any{"fail_role": "solver"})
	python.configureCase(t, concurrentB, map[string]any{"revision": true})
	concurrentRunA := askDualPathE2E(t, server, user, concurrentA, "deep", "并发场景 A 计算 1+1。")
	concurrentRunB := askDualPathE2E(t, server, &userB, concurrentB, "deep", "并发场景 B 计算 1+1。")
	type streamResult struct {
		name   string
		events []dualPathE2ESSEEvent
		err    error
	}
	streamResults := make(chan streamResult, 2)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		events, err := streamDualPathE2EWithContext(ctx, server, user, concurrentRunA)
		streamResults <- streamResult{name: "a", events: events, err: err}
	}()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		events, err := streamDualPathE2EWithContext(ctx, server, &userB, concurrentRunB)
		streamResults <- streamResult{name: "b", events: events, err: err}
	}()
	concurrentEvents := map[string][]dualPathE2ESSEEvent{}
	for range 2 {
		select {
		case result := <-streamResults:
			if result.err != nil {
				t.Fatalf("并发 %s 流返回错误：%v", result.name, result.err)
			}
			concurrentEvents[result.name] = result.events
		case <-time.After(4 * time.Minute):
			t.Fatal("并发双路径流等待超时")
		}
	}
	_ = requireDualPathCompleted(t, concurrentEvents["a"])
	_ = requireDualPathCompleted(t, concurrentEvents["b"])
	afterConcurrent := state()
	assertCaseStatuses := func(caseID string, want []int) {
		t.Helper()
		calls := afterConcurrent["calls"].([]any)
		var statuses []int
		for _, raw := range calls {
			call := raw.(map[string]any)
			if call["case_id"] == caseID && call["role"] == "solver" {
				statuses = append(statuses, int(call["response_status"].(float64)))
			}
		}
		if len(statuses) != len(want) {
			t.Fatalf("并发场景模型请求次数错误：case=%s count=%d", caseID, len(statuses))
		}
		for i := range want {
			if statuses[i] != want[i] {
				t.Fatalf("故障归属错位：case=%s statuses=%v", caseID, statuses)
			}
		}
	}
	assertCaseStatuses(concurrentA, []int{503, 200})
	assertCaseStatuses(concurrentB, []int{200, 200})
	assertUsageForCase(concurrentA, concurrentA, afterConcurrent, false)
	assertUsageForCase(concurrentB, concurrentB, afterConcurrent, true)

	// Both requests remain active at independent SDK barriers when A is cancelled.
	// Releasing A afterwards simulates a late dependency response after caller
	// cancellation; it must not create a second request or a completed frame.
	cancelCaseA := "task17-cancel-a-" + aiImageE2ERandomHex(t, 8)
	cancelCaseB := "task17-cancel-b-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, cancelCaseA, map[string]any{"block_role": "solver"})
	python.configureCase(t, cancelCaseB, map[string]any{"block_role": "solver"})
	cancelRunA := askDualPathE2E(t, server, user, cancelCaseA, "deep", "TASK17_CANCEL_A=case-a-only 取消隔离 A。 ")
	cancelRunB := askDualPathE2E(t, server, &userB, cancelCaseB, "deep", "TASK17_CANCEL_B=case-b-only 取消隔离 B。 ")
	cancelCtx, cancelCaller := context.WithCancel(context.Background())
	t.Cleanup(cancelCaller)
	type canceledStream struct {
		events []dualPathE2ESSEEvent
		err    error
	}
	cancelResult := make(chan canceledStream, 1)
	go func() {
		events, err := streamDualPathE2EWithContext(cancelCtx, server, user, cancelRunA)
		cancelResult <- canceledStream{events: events, err: err}
	}()
	awaitBlocked := func(caseID string) bool {
		t.Helper()
		blockedDeadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(blockedDeadline) {
			blockedCases, _ := state()["blocked_cases"].(map[string]any)
			if blockedCases[caseID] == true {
				return true
			}
			time.Sleep(25 * time.Millisecond)
		}
		return false
	}
	if !awaitBlocked(cancelCaseA) {
		cancelCaller()
		python.releaseCase(t, cancelCaseA)
		t.Fatal("A 请求未真实到达受控阻塞的 SDK 边界")
	}
	type cancelBStreamResult struct {
		events []dualPathE2ESSEEvent
		err    error
	}
	cancelBResult := make(chan cancelBStreamResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		events, err := streamDualPathE2EWithContext(ctx, server, &userB, cancelRunB)
		cancelBResult <- cancelBStreamResult{events: events, err: err}
	}()
	if !awaitBlocked(cancelCaseB) {
		cancelCaller()
		python.releaseCase(t, cancelCaseA)
		python.releaseCase(t, cancelCaseB)
		t.Fatal("A、B 并发请求未同时到达各自 SDK 屏障")
	}
	var bStatus string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status FROM agent_runs WHERE request_id = $1", cancelCaseB,
	).Scan(&bStatus); err != nil || bStatus != model.AgentRunStatusRunning {
		cancelCaller()
		python.releaseCase(t, cancelCaseA)
		python.releaseCase(t, cancelCaseB)
		t.Fatalf("取消 A 前 B 未保持真实 running：status=%q err=%v", bStatus, err)
	}
	cancelCaller()
	var canceled canceledStream
	select {
	case canceled = <-cancelResult:
	case <-time.After(30 * time.Second):
		python.releaseCase(t, cancelCaseA)
		python.releaseCase(t, cancelCaseB)
		t.Fatal("取消 A 后的流调用未有界返回")
	}
	if canceled.err == nil {
		t.Fatal("取消 A 的请求必须以外部取消错误收口")
	}
	for _, event := range canceled.events {
		if event.Type == "completed" || event.Type == "answer" {
			t.Fatal("取消 A 后发布了成功终帧或回答")
		}
	}
	var bStillRunning string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status FROM agent_runs WHERE request_id = $1", cancelCaseB,
	).Scan(&bStillRunning); err != nil || bStillRunning != model.AgentRunStatusRunning {
		python.releaseCase(t, cancelCaseA)
		python.releaseCase(t, cancelCaseB)
		t.Fatalf("取消 A 同时影响了仍被阻塞的 B：status=%q err=%v", bStillRunning, err)
	}
	liveB, _ := state()["runs"].(map[string]any)[cancelCaseB].(map[string]any)
	if liveB == nil || liveB["closed_reason"] != nil {
		t.Fatal("取消 A 关闭了仍活跃的 B 原预算")
	}
	python.releaseCase(t, cancelCaseA)
	lateObserved := false
	lateDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(lateDeadline) {
		for _, rawCall := range state()["calls"].([]any) {
			call := rawCall.(map[string]any)
			if call["case_id"] == cancelCaseA && call["role"] == "solver" && call["response_status"] != nil {
				lateObserved = true
				break
			}
		}
		if lateObserved {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !lateObserved {
		python.releaseCase(t, cancelCaseB)
		t.Fatal("释放 A 屏障后未观察到迟到响应写回或断连结果")
	}
	python.releaseCase(t, cancelCaseB)
	select {
	case result := <-cancelBResult:
		if result.err != nil {
			t.Fatalf("B 请求在 A 取消后返回错误：%v", result.err)
		}
		_ = requireDualPathCompleted(t, result.events)
	case <-time.After(4 * time.Minute):
		python.releaseCase(t, cancelCaseB)
		t.Fatal("取消 A 后独立 B 请求未完成")
	}
	afterCancel := state()
	var aSolverCalls, bSolverCalls int
	for _, rawCall := range afterCancel["calls"].([]any) {
		call := rawCall.(map[string]any)
		if call["role"] == "solver" && call["case_id"] == cancelCaseA {
			aSolverCalls++
			if call["has_task17_cancel_a_payload"] != true || call["has_task17_cancel_b_payload"] == true {
				t.Fatalf("A 的模型请求正文与请求身份串线：%v", call)
			}
		}
		if call["role"] == "solver" && call["case_id"] == cancelCaseB {
			bSolverCalls++
			if call["has_task17_cancel_b_payload"] != true || call["has_task17_cancel_a_payload"] == true {
				t.Fatalf("B 的模型请求正文与请求身份串线：%v", call)
			}
		}
	}
	if aSolverCalls != 1 || bSolverCalls != 1 || countFor(cancelCaseA) != 1 || countFor(cancelCaseB) != 1 {
		t.Fatalf("取消未按运行隔离：A_calls=%d B_calls=%d", aSolverCalls, bSolverCalls)
	}
	cancelStatus := ""
	cancelDeadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(cancelDeadline) {
		if err := env.pool.QueryRow(context.Background(),
			"SELECT status FROM agent_runs WHERE request_id = $1", cancelCaseA,
		).Scan(&cancelStatus); err != nil {
			t.Fatal("读取取消运行状态失败")
		}
		if cancelStatus == model.AgentRunStatusCancelled {
			break
		}
		if cancelStatus == model.AgentRunStatusCompleted {
			t.Fatal("客户端取消后的迟到结果覆盖了运行终态")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if cancelStatus != model.AgentRunStatusCancelled {
		t.Fatalf("客户端取消未收敛到权威 cancelled 终态：%s", cancelStatus)
	}
	assertDualPathE2ELedgerClosed(t, python, cancelCaseA)
	assertUsageForCase(cancelCaseB, cancelCaseB, state(), true)

	// Compete with the real running request's terminal CAS while its solver
	// response is held. The late response may not overwrite the cancellation.
	terminalCaseID := "task17-terminal-race-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, terminalCaseID, map[string]any{"block_role": "solver"})
	terminalRunID := askDualPathE2E(t, server, user, terminalCaseID, "deep", "终态竞争验收题。")
	type terminalStreamResult struct {
		events []dualPathE2ESSEEvent
		err    error
	}
	terminalEventsChannel := make(chan terminalStreamResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		events, err := streamDualPathE2EWithContext(ctx, server, user, terminalRunID)
		terminalEventsChannel <- terminalStreamResult{events: events, err: err}
	}()
	terminalBlocked := false
	terminalDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(terminalDeadline) {
		blockedCases, _ := state()["blocked_cases"].(map[string]any)
		if blockedCases[terminalCaseID] == true {
			terminalBlocked = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !terminalBlocked {
		python.releaseCase(t, terminalCaseID)
		t.Fatal("终态竞争请求未到达受控 SDK 屏障")
	}
	var terminalRunUUID string
	var terminalVersion int
	var terminalFinishedAt time.Time
	if err := env.pool.QueryRow(context.Background(),
		"SELECT id::text, version, clock_timestamp() FROM agent_runs WHERE request_id = $1", terminalCaseID,
	).Scan(&terminalRunUUID, &terminalVersion, &terminalFinishedAt); err != nil {
		python.releaseCase(t, terminalCaseID)
		t.Fatal("读取终态竞争权威版本失败")
	}
	if _, err := server.agentRunRepository.Cancel(context.Background(),
		repository.CancelAgentRunInput{
			RunID: terminalRunUUID, ExpectedVersion: terminalVersion, FinishedAt: terminalFinishedAt,
		},
	); err != nil {
		python.releaseCase(t, terminalCaseID)
		t.Fatalf("真实仓储终态竞争取消失败：%v", err)
	}
	python.releaseCase(t, terminalCaseID)
	var terminalResult terminalStreamResult
	select {
	case terminalResult = <-terminalEventsChannel:
	case <-time.After(30 * time.Second):
		python.releaseCase(t, terminalCaseID)
		t.Fatal("终态竞争流在释放模型屏障后未有界返回")
	}
	if terminalResult.err != nil {
		t.Fatalf("终态竞争流返回错误：%v", terminalResult.err)
	}
	for _, event := range terminalResult.events {
		if event.Type == "completed" {
			t.Fatal("迟到的模型响应覆盖了真实仓储写入的 cancelled 终态")
		}
	}
	var terminalStatus string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status FROM agent_runs WHERE request_id = $1", terminalCaseID,
	).Scan(&terminalStatus); err != nil || terminalStatus != model.AgentRunStatusCancelled {
		t.Fatalf("迟到模型结果改写权威取消终态：status=%s", terminalStatus)
	}

	// Auto is a real, classified selection (the test capability table is
	// explicit and local); the persisted path must match the scripted route.
	beforeAuto := state()
	autoRequestID := "task17-auto-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, autoRequestID, map[string]any{"simple_mismatch": true})
	autoRunRequestID := askDualPathE2E(
		t, server, user, autoRequestID, "auto", "计算 1+1。",
	)
	autoEvents := streamDualPathE2E(t, server, user, autoRunRequestID)
	autoCompleted := requireDualPathCompleted(t, autoEvents)
	if autoCompleted.MainResult == nil || autoCompleted.MainResult.ExecutionPath != "agent" ||
		autoCompleted.MainResult.UpgradedFromSimple == nil || !*autoCompleted.MainResult.UpgradedFromSimple {
		t.Fatalf("auto 简化升级事实不一致：path=%q counts=%v",
			autoCompleted.MainResult.ExecutionPath, state()["by_role"])
	}
	var autoPersistedMode, autoPersistedPath string
	var autoPersistedUpgrade bool
	if err := env.pool.QueryRow(context.Background(),
		"SELECT answer_mode, execution_path, upgraded_from_simple FROM agent_runs WHERE request_id = $1", autoRequestID,
	).Scan(&autoPersistedMode, &autoPersistedPath, &autoPersistedUpgrade); err != nil {
		t.Fatalf("读取 auto 权威路由事实失败：%v", err)
	}
	afterAuto := state()
	var upgradeToolCalls int
	if err := env.pool.QueryRow(context.Background(),
		"SELECT tool_calls_started FROM agent_runs WHERE request_id=$1", autoRequestID,
	).Scan(&upgradeToolCalls); err != nil || upgradeToolCalls != 1 {
		t.Fatal("数学不符升级未复用首次真实 calculate 工具事实")
	}
	upgradeDiagnosticsSeen := false
	for _, raw := range afterAuto["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == autoRequestID && call["role"] == "solver" && call["has_upgrade_mismatch_diagnostics"] == true {
			upgradeDiagnosticsSeen = true
		}
	}
	if !upgradeDiagnosticsSeen {
		t.Fatal("升级接收方实际 SDK 未保留带来源和非事实标签的数学不符诊断")
	}
	if autoPersistedMode != "auto" || autoPersistedPath != "agent" || !autoPersistedUpgrade ||
		roleCount(afterAuto, "classifier")-roleCount(beforeAuto, "classifier") != 1 ||
		roleCount(afterAuto, "simple_generator")-roleCount(beforeAuto, "simple_generator") != 1 ||
		roleCount(afterAuto, "solver")-roleCount(beforeAuto, "solver") != 1 ||
		roleCount(afterAuto, "checker")-roleCount(beforeAuto, "checker") != 1 {
		t.Fatalf("auto 简化升级、持久化与物理调用计数不一致")
	}
	assertUsage(autoRequestID, beforeAuto, afterAuto, &knownUsage)
	grayID := "task17-concise-gray-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, grayID, map[string]any{"complexity": "uncertain"})
	grayRun := askDualPathE2E(t, server, user, grayID, "concise", "简洁回答，但复杂性无法确定。")
	grayResult := requireDualPathCompleted(t, streamDualPathE2E(t, server, user, grayRun))
	if grayResult.MainResult == nil || grayResult.MainResult.ExecutionPath != "agent" {
		t.Fatal("concise 灰区未走保守 Agent")
	}
	for _, raw := range state()["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == grayID && call["role"] == "simple_generator" {
			t.Fatal("concise 被强制进入简化路径")
		}
	}
	beforeConcise := state()
	conciseRequestID := "task17-concise-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, conciseRequestID, map[string]any{"simple_direct": true})
	conciseStreamID := askDualPathE2E(
		t, server, user, conciseRequestID, "concise", "用一句话计算 1+1。",
	)
	conciseEvents := streamDualPathE2E(t, server, user, conciseStreamID)
	conciseCompleted := requireDualPathCompleted(t, conciseEvents)
	if conciseCompleted.MainResult == nil || conciseCompleted.MainResult.ExecutionPath == "" {
		t.Fatalf("concise 运行缺少真实选路完成事实")
	}
	var conciseMode, concisePath string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT answer_mode, execution_path FROM agent_runs WHERE request_id = $1", conciseRequestID,
	).Scan(&conciseMode, &concisePath); err != nil || conciseMode != "concise" ||
		concisePath != conciseCompleted.MainResult.ExecutionPath {
		t.Fatalf("concise 实际路径与权威持久化不一致")
	}
	afterConcise := state()
	assertUsage(conciseRequestID, beforeConcise, afterConcise, &knownUsage)
	if conciseCompleted.MainResult.ExecutionPath != "simple_workflow" ||
		roleCount(afterConcise, "simple_generator")-roleCount(beforeConcise, "simple_generator") != 1 ||
		roleCount(afterConcise, "solver") != roleCount(beforeConcise, "solver") ||
		roleCount(afterConcise, "checker") != roleCount(beforeConcise, "checker") {
		t.Fatalf("concise 直接成功没有真实走简化路径：path=%q generator=%d solver=%d checker=%d",
			conciseCompleted.MainResult.ExecutionPath,
			roleCount(afterConcise, "simple_generator")-roleCount(beforeConcise, "simple_generator"),
			roleCount(afterConcise, "solver")-roleCount(beforeConcise, "solver"),
			roleCount(afterConcise, "checker")-roleCount(beforeConcise, "checker"))
	}

	// An adversarial model first proposes an unverified candidate. The real
	// checker/controller must reject it, collect a revised candidate, and only
	// then expose the approved body through SSE and the authoritative message.
	beforeRevision := state()
	revisionRequestID := "task17-revision-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, revisionRequestID, map[string]any{"revision": true})
	revisionStreamID := askDualPathE2E(
		t, server, user, revisionRequestID, "deep", "计算 1+1 并说明结果。",
	)
	revisionEvents := streamDualPathE2E(t, server, user, revisionStreamID)
	revisionCompleted := requireDualPathCompleted(t, revisionEvents)
	if revisionCompleted.MainResult == nil || revisionCompleted.MainResult.Body != "2" {
		t.Fatalf("核查修正后的结果不正确")
	}
	for _, event := range revisionEvents {
		if strings.Contains(string(event.Raw), "task17-unverified-candidate") {
			t.Fatalf("未核查候选泄漏到原始 SSE 事件字节")
		}
	}
	var revisionMessage string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT m.content FROM messages m
		JOIN agent_runs r ON r.authoritative_message_id = m.id
		WHERE r.request_id = $1
	`, revisionRequestID).Scan(&revisionMessage); err != nil || revisionMessage != "2" {
		t.Fatalf("权威消息不是核查通过后的修正版本")
	}
	revisionSteps, err := stepRepository.ListStepsOrdered(context.Background(), revisionCompleted.RunID)
	if err != nil {
		t.Fatalf("读取核查修正步骤失败：%v", err)
	}
	var stageOrder []string
	for _, step := range revisionSteps {
		if step.Stage == model.AgentRunStepStageChecking || step.Stage == model.AgentRunStepStageRevising {
			if len(stageOrder) == 0 || stageOrder[len(stageOrder)-1] != step.Stage {
				stageOrder = append(stageOrder, step.Stage)
			}
		}
	}
	if len(stageOrder) != 3 || stageOrder[0] != model.AgentRunStepStageChecking ||
		stageOrder[1] != model.AgentRunStepStageRevising || stageOrder[2] != model.AgentRunStepStageChecking {
		t.Fatalf("权威阶段轨迹未记录核查→修正→核查顺序：%v", stageOrder)
	}
	afterRevision := state()
	if roleCount(afterRevision, "solver")-roleCount(beforeRevision, "solver") != 2 ||
		roleCount(afterRevision, "checker")-roleCount(beforeRevision, "checker") != 2 {
		t.Fatalf("修正场景的实际模型调用次数不匹配")
	}
	assertUsage(revisionRequestID, beforeRevision, afterRevision, &knownUsage)

	// Two consecutive revision cycles prove ordering and ensure only the final
	// checker-approved candidate is ever published.
	beforeTwoRevisions := state()
	twoRevisionID := "task17-two-revisions-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, twoRevisionID, map[string]any{"revision_count": 2})
	twoRevisionRun := askDualPathE2E(t, server, user, twoRevisionID, "deep", "连续修正验收题。 ")
	twoRevisionEvents := streamDualPathE2E(t, server, user, twoRevisionRun)
	twoRevisionCompleted := requireDualPathCompleted(t, twoRevisionEvents)
	if twoRevisionCompleted.MainResult == nil || twoRevisionCompleted.MainResult.Body != "2" {
		t.Fatalf("两次修正后的正式结果不正确")
	}
	for _, event := range twoRevisionEvents {
		if strings.Contains(string(event.Raw), "task17-unverified-candidate") {
			t.Fatal("未核查候选出现在两次修正的公开事件中")
		}
	}
	twoRevisionSteps, err := stepRepository.ListStepsOrdered(context.Background(), twoRevisionCompleted.RunID)
	if err != nil {
		t.Fatal("读取两次修正权威步骤失败")
	}
	var checkingRevisionOrder []string
	for _, step := range twoRevisionSteps {
		if step.Stage == model.AgentRunStepStageChecking || step.Stage == model.AgentRunStepStageRevising {
			if len(checkingRevisionOrder) == 0 || checkingRevisionOrder[len(checkingRevisionOrder)-1] != step.Stage {
				checkingRevisionOrder = append(checkingRevisionOrder, step.Stage)
			}
		}
	}
	wantRevisionOrder := []string{
		model.AgentRunStepStageChecking, model.AgentRunStepStageRevising,
		model.AgentRunStepStageChecking, model.AgentRunStepStageRevising,
		model.AgentRunStepStageChecking,
	}
	if fmt.Sprint(checkingRevisionOrder) != fmt.Sprint(wantRevisionOrder) {
		t.Fatalf("两次修正的真实阶段顺序不符：%v", checkingRevisionOrder)
	}
	afterTwoRevisions := state()
	assertUsage(twoRevisionID, beforeTwoRevisions, afterTwoRevisions, &knownUsage)

	// Technical failure after two legal revisions is not semantic exhaustion.
	finalFailureID := "task17-checker-failure-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, finalFailureID, map[string]any{
		"revision_count": 2,
		"fail_role":      "checker",
		"fail_after":     2,
		"fail_count":     8,
	})
	finalFailureRun := askDualPathE2E(t, server, user, finalFailureID, "deep", "核查失败验收题。")
	finalFailureEvents := streamDualPathE2E(t, server, user, finalFailureRun)
	hasError, hasCompleted := false, false
	var failureCodes []string
	for _, event := range finalFailureEvents {
		if event.Type == "error" {
			hasError = true
			failureCodes = append(failureCodes, event.Code)
		}
		hasCompleted = hasCompleted || event.Type == "completed"
		if event.Type == "answer" || strings.Contains(string(event.Raw), "task17-unverified-candidate") {
			t.Fatal("核查耗尽场景公开了未批准候选")
		}
	}
	if !hasError || hasCompleted || len(failureCodes) != 1 || failureCodes[0] == "" || countFor(finalFailureID) != 1 {
		t.Fatalf("最终核查失败未保持单一失败终态：error=%t codes=%v completed=%t", hasError, failureCodes, hasCompleted)
	}
	var failureStatus string
	var failureCode string
	if err := env.pool.QueryRow(context.Background(), "SELECT status, error_code FROM agent_runs WHERE request_id = $1", finalFailureID).Scan(&failureStatus, &failureCode); err != nil || failureStatus != model.AgentRunStatusFailed || failureCode == "" || failureCodes[0] != failureCode {
		t.Fatalf("最终核查失败被持久化为成功：status=%s", failureStatus)
	}
	finalCheckerCalls := make([]map[string]any, 0)
	for _, raw := range state()["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == finalFailureID && call["role"] == "checker" {
			finalCheckerCalls = append(finalCheckerCalls, call)
		}
	}
	if len(finalCheckerCalls) != 4 || finalCheckerCalls[0]["scripted_variant"] != "require_revision" ||
		finalCheckerCalls[1]["scripted_variant"] != "require_revision" ||
		finalCheckerCalls[0]["response_status"] != float64(http.StatusOK) ||
		finalCheckerCalls[1]["response_status"] != float64(http.StatusOK) {
		t.Fatalf("合法的两次 revision_required 未先发生：checker_calls=%v", finalCheckerCalls)
	}
	for _, call := range finalCheckerCalls[2:] {
		if call["scripted_variant"] != "approve_revision" || call["response_status"] != float64(http.StatusServiceUnavailable) || call["response_write_completed"] != true {
			t.Fatalf("最终核查传输失败未与三次合法核查区分：call=%v", call)
		}
	}

	// All three checker responses are valid business rejections, not 503s.
	semanticFailureID := "task17-semantic-exhausted-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, semanticFailureID, map[string]any{"revision_count": 3})
	semanticRun := askDualPathE2E(t, server, user, semanticFailureID, "deep", "三次核查均要求修正。")
	semanticEvents := streamDualPathE2E(t, server, user, semanticRun)
	assertDualPathE2EFailed(t, env, semanticFailureID, semanticEvents)
	semanticSnapshot := state()
	var semanticSolvers, semanticCheckers int
	for _, raw := range semanticSnapshot["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] != semanticFailureID {
			continue
		}
		if call["response_status"] != float64(http.StatusOK) {
			t.Fatal("语义耗尽被技术故障替代")
		}
		if call["role"] == "solver" {
			semanticSolvers++
		}
		if call["role"] == "checker" {
			semanticCheckers++
			if call["scripted_variant"] != "require_revision" {
				t.Fatal("核查未真实要求修正")
			}
		}
	}
	if semanticSolvers != 3 || semanticCheckers != 3 ||
		semanticSnapshot["failures"].(map[string]any)[semanticFailureID] != "controller_revision_limit_exhausted" {
		t.Fatalf("语义修正耗尽事实不符：solver=%d checker=%d", semanticSolvers, semanticCheckers)
	}
	assertDualPathE2ELedgerClosed(t, python, semanticFailureID)

	// Exceed the current 200000-token runtime budget through one provider response.
	budgetID := "task17-budget-overdraw-" + aiImageE2ERandomHex(t, 8)
	const overdrawnProviderTotal = 200001
	python.configureCase(t, budgetID, map[string]any{"usage_total": overdrawnProviderTotal})
	budgetRun := askDualPathE2E(t, server, user, budgetID, "deep", "计量超额后不得安排核查。")
	budgetEvents := streamDualPathE2E(t, server, user, budgetRun)
	assertDualPathE2EFailed(t, env, budgetID, budgetEvents)
	budgetFacts := assertDualPathE2ELedgerClosed(t, python, budgetID)
	if budgetFacts["charged_tokens"] != float64(overdrawnProviderTotal) || budgetFacts["model_requests_started"] != float64(1) ||
		budgetFacts["closed_reason"] != "token_overdrawn" {
		t.Fatalf("原预算超额事实不符：%v", budgetFacts)
	}
	var budgetPhysical int
	for _, raw := range state()["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == budgetID {
			budgetPhysical++
			if call["role"] != "solver" {
				t.Fatal("预算耗尽后启动了下游角色")
			}
		}
	}
	if budgetPhysical != 1 {
		t.Fatal("预算耗尽后出现新物理请求")
	}

	// Missing provider usage is charged conservatively and remains explicitly
	// marked estimated; it is not compared as if the local estimate were exact.
	beforeEstimated := state()
	estimatedID := "task17-estimated-usage-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, estimatedID, map[string]any{"omit_usage": true})
	estimatedRun := askDualPathE2E(t, server, user, estimatedID, "deep", "缺失 usage 的保守结算验收。")
	estimatedEvents := streamDualPathE2E(t, server, user, estimatedRun)
	_ = requireDualPathCompleted(t, estimatedEvents)
	afterEstimated := state()
	estimatedExpected := true
	assertUsage(estimatedID, beforeEstimated, afterEstimated, &estimatedExpected)
	estimatedCalls := afterEstimated["calls"].([]any)
	var estimatedPhysical int
	for _, rawCall := range estimatedCalls[len(beforeEstimated["calls"].([]any)):] {
		call := rawCall.(map[string]any)
		if call["case_id"] == estimatedID {
			estimatedPhysical++
			if call["reported_total_tokens"] != nil {
				t.Fatal("缺失 usage 场景的 SDK 响应意外携带精确 usage")
			}
		}
	}
	var estimated bool
	var estimatedStarted int
	var estimatedCharge int64
	if err := env.pool.QueryRow(context.Background(), "SELECT usage_estimated, model_requests_started, charged_tokens FROM agent_runs WHERE request_id = $1", estimatedID).Scan(&estimated, &estimatedStarted, &estimatedCharge); err != nil || !estimated || estimatedPhysical != estimatedStarted || estimatedCharge <= 0 {
		t.Fatalf("保守计量未与实际物理调用对齐：estimated=%t started=%d physical=%d charged=%d", estimated, estimatedStarted, estimatedPhysical, estimatedCharge)
	}
	estimatedFacts := assertDualPathE2ELedgerClosed(t, python, estimatedID)
	var estimatedRecordTotal int64
	for _, raw := range estimatedFacts["charges"].([]any) {
		charge := raw.(map[string]any)
		if charge["source"] != "conservative" {
			t.Fatal("缺失 usage 未走保守结算")
		}
		estimatedRecordTotal += int64(charge["tokens"].(float64))
	}
	if estimatedRecordTotal != estimatedCharge || estimatedFacts["charged_tokens"] != float64(estimatedCharge) {
		t.Fatal("保守调用记录、同一预算与数据库计量不一致")
	}

	// A one-shot physical 503 is followed by the real client's bounded retry.
	// This proves the failure is observed at SDK transport, without treating the
	// scripted model as a precomputed domain result.
	beforeRetry := state()
	retryRequestID := "task17-retry-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, retryRequestID, map[string]any{"fail_role": "solver"})
	retryRequestKey := askDualPathE2E(t, server, user, retryRequestID, "deep", "再算一次 1+1。")
	retryEvents := streamDualPathE2E(t, server, user, retryRequestKey)
	_ = requireDualPathCompleted(t, retryEvents)
	afterRetry := state()
	if roleCount(afterRetry, "solver")-roleCount(beforeRetry, "solver") != 2 {
		t.Fatalf("一次物理 503 后未观察到 solver 的失败尝试与重试")
	}
	allCalls, ok := afterRetry["calls"].([]any)
	if !ok {
		t.Fatalf("重试后缺少物理请求记录")
	}
	var retryStatuses []int
	for _, rawCall := range allCalls[len(beforeRetry["calls"].([]any)):] {
		call, ok := rawCall.(map[string]any)
		if ok && call["role"] == "solver" {
			retryStatuses = append(retryStatuses, int(call["response_status"].(float64)))
		}
	}
	if len(retryStatuses) != 2 || retryStatuses[0] != 503 || retryStatuses[1] != 200 {
		t.Fatalf("solver 物理重试次序不是 503→200")
	}
	if countFor(retryRequestID) != 1 {
		t.Fatalf("重试请求没有唯一权威运行")
	}
	assertUsage(retryRequestID, beforeRetry, afterRetry, nil)

	// The explicit retry endpoint creates a new run that inherits the failed
	// parent's selected mode and records the authoritative parent relationship.
	failedParentRequestID := "task17-retry-parent-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, failedParentRequestID, map[string]any{
		"fail_role": "solver", "fail_count": 2,
	})
	failedParentStreamID := askDualPathE2E(
		t, server, user, failedParentRequestID, "deep", "重试继承父运行验收题。",
	)
	failedParentEvents := streamDualPathE2E(t, server, user, failedParentStreamID)
	parentFailed, parentCompleted := false, false
	for _, event := range failedParentEvents {
		parentFailed = parentFailed || event.Type == "error"
		parentCompleted = parentCompleted || event.Type == "completed"
	}
	if !parentFailed || parentCompleted {
		t.Fatal("耗尽传输重试的父运行未以失败终态结束")
	}
	var failedParentID, failedParentMode string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT id::text, answer_mode FROM agent_runs WHERE request_id = $1", failedParentRequestID,
	).Scan(&failedParentID, &failedParentMode); err != nil || failedParentMode != "deep" {
		t.Fatal("失败父运行的权威模式缺失")
	}
	explicitRetryID := "task17-explicit-retry-" + aiImageE2ERandomHex(t, 8)
	retryResponse, retryRaw := server.doJSON(t, http.MethodPost,
		"/api/v1/agent-runs/"+failedParentStreamID+"/retries", user,
		map[string]string{"request_id": explicitRetryID})
	if retryResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("主动重试未被接受：status=%d", retryResponse.StatusCode)
	}
	var retryEnvelope map[string]any
	if err := json.Unmarshal(retryRaw, &retryEnvelope); err != nil {
		t.Fatal("主动重试响应 JSON 无效")
	}
	retryRun, ok := retryEnvelope["run"].(map[string]any)
	if !ok || retryRun["request_id"] == "" || retryRun["answer_mode"] != "deep" ||
		retryRun["retry_of_run_id"] != failedParentID {
		t.Fatal("主动重试没有继承父运行模式与身份")
	}
	retryStreamID, _ := retryRun["request_id"].(string)
	explicitRetryEvents := streamDualPathE2E(t, server, user, retryStreamID)
	_ = requireDualPathCompleted(t, explicitRetryEvents)
	var persistedRetryMode, persistedRetryParent string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT answer_mode, retry_of_run_id::text FROM agent_runs WHERE request_id = $1", explicitRetryID,
	).Scan(&persistedRetryMode, &persistedRetryParent); err != nil ||
		persistedRetryMode != "deep" || persistedRetryParent != failedParentID {
		t.Fatal("主动重试继承未反映到权威运行记录")
	}

	// A deferred constraint trigger makes the final transaction fail at COMMIT,
	// after its UPDATE statement has succeeded. The public stream must not claim
	// completion and the rolled-back authoritative row must not contain an answer.
	commitFailureUser := *user
	commitFailureUser.ConversationID = createDualPathE2EConversation(t, server, user)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, commitFailureUser.UserID, commitFailureUser.ConversationID)
	})
	commitFailureID := "task17-commit-failure-" + aiImageE2ERandomHex(t, 8)
	commitFailureRun := askDualPathE2E(t, server, &commitFailureUser, commitFailureID, "deep", "完成事务失败验收题。")
	commitFailureEvents := streamDualPathE2E(t, server, &commitFailureUser, commitFailureRun)
	commitFailureHasError, commitFailureHasCompleted := false, false
	for _, event := range commitFailureEvents {
		commitFailureHasError = commitFailureHasError || event.Type == "error"
		commitFailureHasCompleted = commitFailureHasCompleted || event.Type == "completed"
	}
	var commitFailureStatus string
	var commitFailureMessage string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status, COALESCE(authoritative_message_id::text, '') FROM agent_runs WHERE request_id = $1",
		commitFailureID,
	).Scan(&commitFailureStatus, &commitFailureMessage); err != nil {
		t.Fatal("读取提交失败运行权威事实失败")
	}
	if commitFailureHasCompleted || commitFailureMessage != "" {
		t.Fatalf("完成事务提交失败仍产生成功事实：completed=%t authoritative_message=%t",
			commitFailureHasCompleted, commitFailureMessage != "")
	}
	if !commitFailureHasError || commitFailureStatus != model.AgentRunStatusFailed {
		t.Fatalf("完成事务确定回滚后未收口为失败：status=%s error_event=%t",
			commitFailureStatus, commitFailureHasError)
	}

	// Explicit deep on an unlisted account is denied before a run or SDK request.
	unlistedID := aiImageE2ERandomUUID(t)
	unlisted := createDualPathE2EUser(t, env, server, unlistedID)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, unlisted.UserID, unlisted.ConversationID)
	})
	// Real SessionAuth and ownership rejection are distinct from allowlisting.
	admissionsBeforeAuth := quotaAdmission.calls.Load()
	beforeAuthCalls := len(state()["calls"].([]any))
	for _, denied := range []struct {
		name   string
		actor  *aiImageE2EUser
		status int
	}{
		{"anonymous", &aiImageE2EUser{}, http.StatusUnauthorized},
		{"cross_user", unlisted, http.StatusNotFound},
	} {
		deniedID := "task17-auth-" + denied.name + "-" + aiImageE2ERandomHex(t, 6)
		response, _ := server.doJSON(t, http.MethodPost,
			"/api/v1/conversations/"+user.ConversationID+"/messages", denied.actor,
			map[string]any{"request_id": deniedID, "content": "隔离权限测试"})
		if response.StatusCode != denied.status || countFor(deniedID) != 0 {
			t.Fatalf("真实认证/归属拒绝不符：case=%s status=%d", denied.name, response.StatusCode)
		}
	}
	if quotaAdmission.calls.Load() != admissionsBeforeAuth || len(state()["calls"].([]any)) != beforeAuthCalls {
		t.Fatal("权限拒绝触发了准入或物理模型请求")
	}
	beforeDenied := state()
	deniedRequestID := "task17-denied-" + aiImageE2ERandomHex(t, 8)
	deniedResponse, deniedBody := server.doJSON(t, http.MethodPost,
		"/api/v1/conversations/"+unlisted.ConversationID+"/messages", unlisted,
		map[string]any{"request_id": deniedRequestID, "content": "计算 1+1。", "answer_mode": "deep"})
	if deniedResponse.StatusCode == http.StatusAccepted {
		t.Fatalf("未授权账号不应创建深度运行")
	}
	if countFor(deniedRequestID) != 0 {
		t.Fatalf("拒绝的双路径请求不应创建运行；响应长度=%d", len(deniedBody))
	}
	afterDenied := state()
	if roleCount(afterDenied, "solver") != roleCount(beforeDenied, "solver") || roleCount(afterDenied, "checker") != roleCount(beforeDenied, "checker") {
		t.Fatalf("未授权请求到达了物理模型边界")
	}

	// Omitted mode for the same unlisted account remains on the legacy route.
	legacyRequestID := "task17-legacy-" + aiImageE2ERandomHex(t, 8)
	legacyRequestKey := askDualPathE2E(t, server, unlisted, legacyRequestID, "", "请给出一个兼容路径回答。")
	legacyEvents := streamDualPathE2E(t, server, unlisted, legacyRequestKey)
	_ = requireDualPathCompleted(t, legacyEvents)
	var legacyStatus string
	var legacyMode *string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status, answer_mode FROM agent_runs WHERE request_id = $1", legacyRequestKey,
	).Scan(&legacyStatus, &legacyMode); err != nil {
		t.Fatalf("读取 legacy 兼容运行失败：%v", err)
	}
	if legacyStatus != model.AgentRunStatusCompleted || legacyMode != nil {
		t.Fatalf("legacy 运行未保持旧模式：status=%s answer_mode_known=%t", legacyStatus, legacyMode != nil)
	}
	legacyState := state()
	if roleCount(legacyState, "legacy_planner") < 1 && roleCount(legacyState, "legacy_solution") < 1 {
		t.Fatalf("legacy 请求没有到达本地脚本 SDK")
	}

	// A real generic clarification continuation must carry both the original
	// source and the user's answer into the next physical SDK request.
	clarificationUser := *user
	clarificationUser.ConversationID = createDualPathE2EConversation(t, server, user)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, clarificationUser.UserID, clarificationUser.ConversationID)
	})
	clarificationParentID := "task17-clarification-parent-" + aiImageE2ERandomHex(t, 8)
	clarificationCase := clarificationParentID
	python.configureCase(t, clarificationCase, map[string]any{
		"clarification_marker": "task17-clarification-marker",
	})
	parentRequestID := askDualPathE2E(
		t, server, &clarificationUser, clarificationParentID, "deep",
		"TASK17_ORIGINAL_SOURCE=task17-original-source-marker 请解答这道题。",
	)
	parentEvents := streamDualPathE2E(t, server, &clarificationUser, parentRequestID)
	parentResult := requireDualPathCompleted(t, parentEvents)
	if parentResult.MainResult == nil || parentResult.MainResult.ResultKind != "clarification" {
		t.Fatalf("脚本补问没有经过正式领域释放")
	}
	// Three optional completed turns exceed the existing 4000-token soft target
	// but each stays below its hard limit. The original source must survive even
	// though it is no longer the most recent turn; do not copy it into the answer.
	for filler := 0; filler < 3; filler++ {
		fillerID := "task17-optional-" + aiImageE2ERandomHex(t, 8)
		fillerRun := askDualPathE2E(t, server, &clarificationUser, fillerID, "deep",
			"TASK17_OPTIONAL_HISTORY="+fmt.Sprint(filler)+" "+strings.Repeat("可选历史", 575))
		_ = requireDualPathCompleted(t, streamDualPathE2E(t, server, &clarificationUser, fillerRun))
	}
	clarificationAnswerID := "task17-clarification-answer-" + aiImageE2ERandomHex(t, 8)
	beforeClarificationContinuation := state()
	continuationRequestID := askDualPathE2EContinuation(
		t, server, &clarificationUser, clarificationAnswerID, parentResult.RunID,
		"TASK17_CLARIFICATION_ANSWER=task17-answer-marker 图中交点在左上角。",
	)
	continuationEvents := streamDualPathE2E(t, server, &clarificationUser, continuationRequestID)
	continuationResult := requireDualPathCompleted(t, continuationEvents)
	if continuationResult.MainResult == nil || continuationResult.MainResult.ResultKind != "answer" {
		t.Fatalf("通用补问继续未产生正式答案")
	}
	afterClarificationContinuation := state()
	continuationCalls, ok := afterClarificationContinuation["calls"].([]any)
	if !ok {
		t.Fatal("补问继续缺少 SDK 物理调用事实")
	}
	foundSourceAndAnswer := false
	for _, rawCall := range continuationCalls[len(beforeClarificationContinuation["calls"].([]any)):] {
		call := rawCall.(map[string]any)
		if call["case_id"] == clarificationAnswerID &&
			call["role"] == "solver" &&
			call["has_task17_original_source"] == true &&
			call["has_task17_clarification_answer"] == true &&
			call["historical_original_source"].(float64) >= 1 &&
			call["historical_optional_turns"].(float64) < 3 {
			foundSourceAndAnswer = true
		}
	}
	if !foundSourceAndAnswer {
		var safeFacts []string
		for _, rawCall := range continuationCalls[len(beforeClarificationContinuation["calls"].([]any)):] {
			call := rawCall.(map[string]any)
			if call["role"] == "solver" {
				safeFacts = append(safeFacts, fmt.Sprintf("case_match=%t source=%v answer=%v source_occurrences=%v",
					call["case_id"] == clarificationAnswerID,
					call["has_task17_original_source"],
					call["has_task17_clarification_answer"],
					call["original_source_marker_occurrences"]))
			}
		}
		t.Fatalf("下一次真实 SDK 请求未同时携带必要原题来源与用户澄清回答：%v", safeFacts)
	}
	var continuationSource string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT source_run_id::text FROM agent_runs WHERE request_id = $1", clarificationAnswerID,
	).Scan(&continuationSource); err != nil || continuationSource != parentResult.RunID {
		t.Fatalf("通用补问来源运行未按权威关系继承：source_matches=%t", continuationSource == parentResult.RunID)
	}
	assertUsage(clarificationAnswerID, beforeClarificationContinuation, afterClarificationContinuation, &knownUsage)

	historyMarkerID := "task17-cache-source-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, historyMarkerID, map[string]any{"answer_marker": "new-authoritative-answer"})
	historyMarkerRun := askDualPathE2E(t, server, user, historyMarkerID, "deep", "缓存失效后新权威回答必须进入下一轮历史。")
	_ = requireDualPathCompleted(t, streamDualPathE2E(t, server, user, historyMarkerRun))
	nextHistoryID := "task17-cache-next-" + aiImageE2ERandomHex(t, 8)
	nextHistoryRun := askDualPathE2E(t, server, user, nextHistoryID, "deep", "继续上一轮，不复述上一轮答案。")
	_ = requireDualPathCompleted(t, streamDualPathE2E(t, server, user, nextHistoryRun))
	foundNewHistory := false
	for _, raw := range state()["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == nextHistoryID && call["role"] == "solver" && call["has_historical_previous_answer"] == true {
			foundNewHistory = true
		}
	}
	if !foundNewHistory {
		t.Fatal("后续真实 SDK 请求未读取新权威回答历史")
	}

	// Retry a failed continuation with a NON-NULL source; ordinary NULL-source
	// retry coverage above cannot establish this inheritance contract.
	sourcedFailureID := "task17-sourced-parent-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, sourcedFailureID, map[string]any{"fail_role": "solver", "fail_count": 2})
	sourcedStream := askDualPathE2EContinuation(t, server, &clarificationUser, sourcedFailureID,
		parentResult.RunID, "TASK17_CLARIFICATION_ANSWER=source-retry 所需条件已补齐。")
	assertDualPathE2EFailed(t, env, sourcedFailureID, streamDualPathE2E(t, server, &clarificationUser, sourcedStream))
	sourcedRetryID := "task17-sourced-retry-" + aiImageE2ERandomHex(t, 8)
	sourcedResponse, sourcedRaw := server.doJSON(t, http.MethodPost,
		"/api/v1/agent-runs/"+sourcedStream+"/retries", &clarificationUser,
		map[string]string{"request_id": sourcedRetryID})
	if sourcedResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("带来源父运行重试未接受：%v",
			dualPathE2EHTTPStatusError(sourcedResponse.StatusCode, strings.NewReader(string(sourcedRaw))))
	}
	var sourcedEnvelope struct {
		Run struct {
			RequestID string `json:"request_id"`
		} `json:"run"`
	}
	if json.Unmarshal(sourcedRaw, &sourcedEnvelope) != nil || sourcedEnvelope.Run.RequestID == "" {
		t.Fatal("来源重试响应非法")
	}
	_ = requireDualPathCompleted(t, streamDualPathE2E(t, server, &clarificationUser, sourcedEnvelope.Run.RequestID))
	var inheritedSource, inheritedMode string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT source_run_id::text, answer_mode FROM agent_runs WHERE request_id=$1", sourcedRetryID,
	).Scan(&inheritedSource, &inheritedMode); err != nil || inheritedSource != parentResult.RunID || inheritedMode != "deep" {
		t.Fatal("带来源主动重试未继承非空来源与模式")
	}

	// A real uploaded image crosses Go's internal run/message authorization,
	// short-lived signing, Python's safe downloader and the production
	// observe_image tool. Only the physical model endpoint is scripted.
	imageUser := *user
	imageUser.ConversationID = createDualPathE2EConversation(t, server, user)
	t.Cleanup(func() {
		removeDualPathE2ECache(t, server.contextCache, imageUser.UserID, imageUser.ConversationID)
	})
	fixture := newAIImageE2EImageFixture(t, 64, 48, 0x37)
	uploaded := uploadAIImageForUser(t, env, server, &imageUser, fixture)
	imageCaseID := "task17-image-observe-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, imageCaseID, map[string]any{"observe": true})
	beforeImage := state()
	imageTurn := askConversationWithImages(
		t, env, server, &imageUser,
		"TASK17_CASE="+imageCaseID+" 请读图并核对图中标记。",
		[]string{uploaded.Image.ID},
	)
	imageEvents := streamDualPathE2E(t, server, &imageUser, imageTurn.Run.RequestID)
	imageCompleted := requireDualPathCompleted(t, imageEvents)
	if imageCompleted.RunID != imageTurn.Run.ID || imageCompleted.MainResult == nil {
		t.Fatalf("带图运行 completed 与创建响应不一致")
	}
	imageState := state()
	if roleCount(imageState, "vision_initial")-roleCount(beforeImage, "vision_initial") != 1 ||
		roleCount(imageState, "vision_observation")-roleCount(beforeImage, "vision_observation") != 1 {
		t.Fatalf("带图观察没有各执行一次真实初读与细节观察模型请求")
	}
	calls, ok := imageState["calls"].([]any)
	if !ok {
		t.Fatalf("脚本模型未返回物理调用记录")
	}
	var initialImageParts, observationImageParts int
	for _, rawCall := range calls {
		call, ok := rawCall.(map[string]any)
		if !ok {
			continue
		}
		count := int(call["image_parts"].(float64))
		switch call["role"] {
		case "vision_initial":
			initialImageParts += count
		case "vision_observation":
			observationImageParts += count
		}
	}
	if initialImageParts < 1 || observationImageParts < 1 {
		t.Fatalf("初读与 observe_image 的模型请求必须实际携带图片数据部分")
	}
	imageRunID := imageTurn.Run.ID
	var analysisCount int
	if err := env.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM message_vision_analyses WHERE agent_run_id = $1::uuid", imageRunID,
	).Scan(&analysisCount); err != nil || analysisCount != 1 {
		t.Fatalf("真实初读分析未按运行持久化：count=%d err=%v", analysisCount, err)
	}
	imageSteps, err := stepRepository.ListStepsOrdered(context.Background(), imageRunID)
	if err != nil {
		t.Fatalf("读取 observe_image 真实步骤失败：%v", err)
	}
	observedTool := false
	for _, step := range imageSteps {
		if step.Action != nil && *step.Action == model.AgentRunStepActionCallTool &&
			step.Stage == model.AgentRunStepStageObservingImage &&
			step.Status == model.AgentRunStepStatusSucceeded {
			observedTool = true
		}
	}
	if !observedTool {
		t.Fatalf("权威运行步骤未记录成功的 observe_image 行动")
	}
	// Vision adapter usage classification is validated by its real completion
	// record; this cross-service assertion freezes request count and positive
	// charge without assuming that every vision transport reports provider usage.
	assertUsage(imageTurn.Run.RequestID, beforeImage, imageState, nil)

	// A model-proposed image that belongs to the same user but is not bound to
	// this run remains outside the trusted directory. The tool must reject it
	// before another image-bearing SDK request.
	foreignUpload := uploadAIImageForUser(
		t, env, server, &imageUser, newAIImageE2EImageFixture(t, 40, 32, 0x38),
	)
	foreignCaseID := "task17-image-foreign-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, foreignCaseID, map[string]any{
		"observe": true, "image_id": foreignUpload.Image.ID,
	})
	beforeForeign := state()
	foreignTurn := askConversationWithImages(
		t, env, server, &imageUser,
		"TASK17_CASE="+foreignCaseID+" 请观察本次题图。",
		[]string{uploaded.Image.ID},
	)
	foreignEvents := streamDualPathE2E(t, server, &imageUser, foreignTurn.Run.RequestID)
	_ = requireDualPathCompleted(t, foreignEvents)
	afterForeign := state()
	if roleCount(afterForeign, "vision_observation") != roleCount(beforeForeign, "vision_observation") {
		t.Fatalf("未绑定到本次运行的图片不应转发到观察模型")
	}
	foreignSteps, err := stepRepository.ListStepsOrdered(context.Background(), foreignTurn.Run.ID)
	if err != nil {
		t.Fatalf("读取跨运行图片拒绝步骤失败：%v", err)
	}
	foreignRejected := false
	for _, step := range foreignSteps {
		if step.Action != nil && *step.Action == model.AgentRunStepActionCallTool &&
			step.Code != nil && *step.Code == "tool_access_denied" &&
			step.Status == model.AgentRunStepStatusFailed {
			foreignRejected = true
		}
	}
	if !foreignRejected {
		t.Fatalf("跨运行图片选择未以受控访问拒绝写入权威步骤")
	}

	for index, visionStatus := range []string{"needs_clarification", "needs_reupload"} {
		stoppedUser := *user
		stoppedUser.ConversationID = createDualPathE2EConversation(t, server, user)
		t.Cleanup(func() { removeDualPathE2ECache(t, server.contextCache, stoppedUser.UserID, stoppedUser.ConversationID) })
		stoppedImage := uploadAIImageForUser(t, env, server, &stoppedUser,
			newAIImageE2EImageFixture(t, 50+index, 42, byte(0x50+index)))
		stoppedID := "task17-vision-stop-" + aiImageE2ERandomHex(t, 8)
		python.configureCase(t, stoppedID, map[string]any{"vision_status": visionStatus})
		stoppedTurn := askConversationWithImages(t, env, server, &stoppedUser,
			"TASK17_CASE="+stoppedID+" 信息不足的图片不得猜答案。", []string{stoppedImage.Image.ID})
		stoppedEvents := streamDualPathE2E(t, server, &stoppedUser, stoppedTurn.Run.RequestID)
		stoppedCompleted := requireDualPathCompleted(t, stoppedEvents)
		if stoppedCompleted.MainResult != nil {
			t.Fatal("非充分视觉结果产生了双路径正式答案")
		}
		for _, event := range stoppedEvents {
			if event.Type == "answer" {
				t.Fatal("非充分视觉结果发布答案事件")
			}
		}
		var visionCalls int
		for _, raw := range state()["calls"].([]any) {
			call := raw.(map[string]any)
			if call["case_id"] != stoppedID {
				continue
			}
			visionCalls++
			if call["role"] != "vision_initial" {
				t.Fatal("非充分图片启动了下游模型")
			}
		}
		if visionCalls != 1 {
			t.Fatal("非充分图片初读不是恰一次真实请求")
		}
		var persistedVision string
		if err := env.pool.QueryRow(context.Background(),
			"SELECT status FROM message_vision_analyses WHERE agent_run_id=$1::uuid", stoppedTurn.Run.ID,
		).Scan(&persistedVision); err != nil || persistedVision != visionStatus {
			t.Fatal("图片三态未如实持久化")
		}
	}
}

func assertDualPathE2EFailed(t *testing.T, env *aiImageE2EEnv, requestID string, events []dualPathE2ESSEEvent) {
	t.Helper()
	errors := 0
	for _, event := range events {
		if event.Type == "error" {
			errors++
		}
		if event.Type == "completed" || event.Type == "answer" || event.Type == "invalid" ||
			strings.Contains(string(event.Raw), "task17-unverified-candidate") {
			t.Fatal("失败运行发布成功、无效帧或未核查正文")
		}
	}
	var status, code string
	var authoritative *string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status, COALESCE(error_code,''), authoritative_message_id::text FROM agent_runs WHERE request_id=$1", requestID,
	).Scan(&status, &code, &authoritative); err != nil || status != model.AgentRunStatusFailed || code == "" || authoritative != nil || errors != 1 {
		t.Fatalf("失败未收敛：status=%s code=%s authoritative=%t errors=%d", status, code, authoritative != nil, errors)
	}
}

func assertDualPathE2ELedgerClosed(t *testing.T, python *dualPathE2EPythonRuntime, requestID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	var lastFacts map[string]any
	for time.Now().Before(deadline) {
		var snapshot map[string]any
		if json.Unmarshal(python.controlJSON(t, http.MethodGet, "/state", nil), &snapshot) != nil {
			t.Fatal("运行账本观察载荷非法")
		}
		runs, _ := snapshot["runs"].(map[string]any)
		facts, _ := runs[requestID].(map[string]any)
		lastFacts = facts
		if facts != nil && facts["state"] == "closed" && facts["active_owned_tasks"] == float64(0) {
			if facts["in_flight_tokens"] != float64(0) || facts["model_requests_reserved"] != float64(0) || facts["tool_calls_reserved"] != float64(0) {
				t.Fatalf("所有者关闭后仍有预留：%v", facts)
			}
			return facts
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("真实请求所有者未在上限内关闭并清空预留：facts=%v", lastFacts)
	return nil
}

func cleanupDualPathE2EObjectKeys(
	keys []string,
	deleteObject func(context.Context, string) error,
	statObject func(context.Context, string) (*storage.ObjectInfo, error),
) int {
	remainingOrUnknown := 0
	for _, key := range keys {
		deleteCtx, cancelDelete := context.WithTimeout(context.Background(), 10*time.Second)
		deleteErr := deleteObject(deleteCtx, key)
		cancelDelete()

		statCtx, cancelStat := context.WithTimeout(context.Background(), 10*time.Second)
		_, statErr := statObject(statCtx, key)
		cancelStat()
		if errors.Is(statErr, storage.ErrObjectNotFound) {
			continue
		}
		// Preserve the fact that Delete failed even if Stat itself is ambiguous;
		// callers get an incomplete cleanup count and must not claim success.
		if deleteErr != nil || statErr != nil {
			remainingOrUnknown++
			continue
		}
		remainingOrUnknown++
	}
	return remainingOrUnknown
}

func TestDualPathEndToEnd_InternalDeadlineStopsLateModelResult(t *testing.T) {
	requireDualPathE2EEnv(t)
	previousGinMode := gin.Mode()
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(previousGinMode) })
	env := createAIImageE2EEnv(t)
	t.Cleanup(func() {
		if remaining := cleanupDualPathE2EObjectKeys(
			env.guard.createdSnapshot(), env.guard.Delete, env.objectStorage.Stat,
		); remaining != 0 {
			t.Errorf("期限用例精确清理后仍有 %d 个对象", remaining)
		}
	})
	ddlCtx, cancelDDL := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelDDL()
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"CREATE TABLE %s.agent_run_steps (LIKE public.agent_run_steps INCLUDING ALL)", env.schema,
	)); err != nil {
		t.Fatalf("创建期限用例隔离步骤表失败：%v", err)
	}
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"ALTER TABLE %s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey FOREIGN KEY (run_id) REFERENCES %s.agent_runs(id) ON DELETE CASCADE",
		env.schema, env.schema,
	)); err != nil {
		t.Fatalf("补齐期限用例隔离外键失败：%v", err)
	}
	listener := openDualPathE2EListener(t)
	python := startDualPathE2EPython(t, env, listener)
	state := func() map[string]any {
		t.Helper()
		var snapshot map[string]any
		if err := json.Unmarshal(python.controlJSON(t, http.MethodGet, "/state", nil), &snapshot); err != nil {
			t.Fatalf("读取期限测试装置状态失败：%v", err)
		}
		return snapshot
	}
	allowlistedID := aiImageE2ERandomUUID(t)
	server := buildDualPathE2EServer(
		t, env, python, os.Getenv(aiImageE2ERedisURLEnv), allowlistedID, listener,
		dualPathE2EServerOptions{mainTotalTimeout: 900 * time.Millisecond},
	)
	user := createDualPathE2EUser(t, env, server, allowlistedID)
	requestID := "task17-internal-deadline-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, requestID, map[string]any{"block_role": "solver"})
	t.Cleanup(func() { python.releaseCase(t, requestID) })
	streamID := askDualPathE2E(t, server, user, requestID, "deep", "内部期限与迟到模型返回。")
	type streamResult struct {
		events []dualPathE2ESSEEvent
		err    error
	}
	streamDone := make(chan streamResult, 1)
	go func() {
		streamCtx, cancelStream := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancelStream()
		events, err := streamDualPathE2EWithContext(streamCtx, server, user, streamID)
		streamDone <- streamResult{events: events, err: err}
	}()
	blockedDeadline := time.Now().Add(15 * time.Second)
	blocked := false
	for time.Now().Before(blockedDeadline) {
		blockedCases, _ := state()["blocked_cases"].(map[string]any)
		if blockedCases[requestID] == true {
			blocked = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !blocked {
		python.releaseCase(t, requestID)
		t.Fatal("内部期限用例未真实进入受控 SDK 阻塞")
	}
	select {
	case result := <-streamDone:
		if result.err != nil {
			t.Fatalf("内部运行期限应通过终态错误事件收口而非传输失败：%v", result.err)
		}
		errorCount := 0
		for _, event := range result.events {
			if event.Type == "error" {
				errorCount++
				if event.Code != "runtime_timeout" {
					t.Fatalf("内部 deadline 错误码不符：%q", event.Code)
				}
			}
			if event.Type == "completed" || event.Type == "answer" || event.Type == "answer_delta" {
				t.Fatal("内部 deadline 后发布成功终帧或回答")
			}
		}
		if errorCount != 1 {
			t.Fatalf("内部 deadline 应恰有一条错误终帧：%d", errorCount)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("内部期限后的迟到模型返回未有界收口")
	}
	blockedState := state()
	var blockedCallCount int
	for _, raw := range blockedState["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == requestID && call["role"] == "solver" {
			blockedCallCount++
			if call["response_status"] != nil || call["response_write_completed"] == true {
				t.Fatalf("迟到依赖在 deadline 终态前已返回响应：%v", call)
			}
		}
	}
	if blockedCallCount != 1 {
		t.Fatalf("deadline 等待期间真实物理模型请求数错误：%d", blockedCallCount)
	}
	// Release the server-side dependency only after the Go request has emitted its
	// internal deadline terminal. The late write must not create another call.
	python.releaseCase(t, requestID)
	lateDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(lateDeadline) {
		lateState := state()
		ready := false
		count := 0
		for _, raw := range lateState["calls"].([]any) {
			call := raw.(map[string]any)
			if call["case_id"] == requestID && call["role"] == "solver" {
				count++
				ready = call["response_status"] != nil
			}
		}
		if count != 1 {
			t.Fatalf("迟到返回触发了额外物理模型请求：%d", count)
		}
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	finalModelState := state()
	lateResponseCount := 0
	for _, raw := range finalModelState["calls"].([]any) {
		call := raw.(map[string]any)
		if call["case_id"] == requestID && call["role"] == "solver" {
			lateResponseCount++
			if call["response_status"] != float64(http.StatusOK) || call["response_write_completed"] != true {
				t.Fatalf("受控依赖迟到响应未实际写回：%v", call)
			}
		}
	}
	if lateResponseCount != 1 {
		t.Fatalf("迟到依赖响应后物理请求数发生变化：%d", lateResponseCount)
	}
	var status, errorCode string
	if err := env.pool.QueryRow(context.Background(),
		"SELECT status, error_code FROM agent_runs WHERE request_id = $1", requestID,
	).Scan(&status, &errorCode); err != nil {
		t.Fatalf("读取内部期限运行终态失败：%v", err)
	}
	if status != model.AgentRunStatusFailed || errorCode != "runtime_timeout" {
		t.Fatalf("内部期限权威终态不符：status=%s code=%s", status, errorCode)
	}
	assertDualPathE2ELedgerClosed(t, python, requestID)
}

func TestDualPathEndToEnd_CommitAckUnknownDoesNotPublishSuccess(t *testing.T) {
	requireDualPathE2EEnv(t)
	previousGinMode := gin.Mode()
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(previousGinMode) })
	env := createAIImageE2EEnv(t)
	t.Cleanup(func() {
		if remaining := cleanupDualPathE2EObjectKeys(
			env.guard.createdSnapshot(), env.guard.Delete, env.objectStorage.Stat,
		); remaining != 0 {
			t.Errorf("提交回执未知用例精确清理后仍有 %d 个对象", remaining)
		}
	})
	ddlCtx, cancelDDL := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelDDL()
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"CREATE TABLE %s.agent_run_steps (LIKE public.agent_run_steps INCLUDING ALL)", env.schema,
	)); err != nil {
		t.Fatalf("创建提交回执未知用例隔离步骤表失败：%v", err)
	}
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"ALTER TABLE %s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey FOREIGN KEY (run_id) REFERENCES %s.agent_runs(id) ON DELETE CASCADE",
		env.schema, env.schema,
	)); err != nil {
		t.Fatalf("补齐提交回执未知用例隔离外键失败：%v", err)
	}
	listener := openDualPathE2EListener(t)
	python := startDualPathE2EPython(t, env, listener)
	allowlistedID := aiImageE2ERandomUUID(t)
	runRepository := repository.NewAgentRunRepository(env.pool)
	finalizer := &dualPathE2EUnknownCommitAckFinalizer{repository: runRepository}
	recordedRepository := &dualPathE2ERecordingRunRepository{AgentRunStreamRepository: runRepository}
	server := buildDualPathE2EServer(
		t, env, python, os.Getenv(aiImageE2ERedisURLEnv), allowlistedID, listener,
		dualPathE2EServerOptions{
			mainRunFinalizer: finalizer,
			streamRepository: recordedRepository,
		},
	)
	user := createDualPathE2EUser(t, env, server, allowlistedID)
	requestID := "task17-commit-ack-unknown-" + aiImageE2ERandomHex(t, 8)
	streamID := askDualPathE2E(t, server, user, requestID, "deep", "提交回执丢失模拟。")
	events := streamDualPathE2E(t, server, user, streamID)
	errorCount := 0
	for _, event := range events {
		if event.Type == "completed" || event.Type == "answer" {
			t.Fatal("完成事务已提交但回执未知时不得发送 completed")
		}
		if event.Type == "error" {
			errorCount++
			if event.Code != "run_outcome_unknown" {
				t.Fatalf("提交未知错误码不符：%s", event.Code)
			}
		}
	}
	if errorCount != 1 || finalizer.calls.Load() != 1 || recordedRepository.failCalls.Load() != 0 || recordedRepository.cancelCalls.Load() != 0 {
		t.Fatalf("提交未知必须单次完成、单条错误且零追加 Fail/Cancel：errors=%d finalize=%d fail=%d cancel=%d",
			errorCount, finalizer.calls.Load(), recordedRepository.failCalls.Load(), recordedRepository.cancelCalls.Load())
	}
	var status string
	var authoritativeMessage *string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT status, authoritative_message_id::text
		FROM agent_runs WHERE request_id = $1
	`, requestID).Scan(&status, &authoritativeMessage); err != nil {
		t.Fatalf("读取提交回执未知后的权威数据库状态失败：%v", err)
	}
	if status != model.AgentRunStatusCompleted || authoritativeMessage == nil {
		t.Fatalf("故障注入必须模拟提交已生效但回执未知：status=%s authoritative=%v", status, authoritativeMessage)
	}
}

// This standalone group exercises the public generic continuation endpoint with
// real uploaded bytes. It does not turn the legacy image-specific endpoint into
// a dual-path route, or inject a completed source directly into the database.
func TestDualPathEndToEnd_ContinuationImages(t *testing.T) {
	requireDualPathE2EEnv(t)
	previousGinMode := gin.Mode()
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(previousGinMode) })
	env := createAIImageE2EEnv(t)
	t.Cleanup(func() {
		if remaining := cleanupDualPathE2EObjectKeys(
			env.guard.createdSnapshot(), env.guard.Delete, env.objectStorage.Stat,
		); remaining != 0 {
			t.Errorf("图片继续测试精确归属对象清理不完整：remaining=%d", remaining)
		}
	})
	ddlCtx, cancelDDL := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelDDL()
	if _, err := env.pool.Exec(ddlCtx, fmt.Sprintf(
		"CREATE TABLE %s.agent_run_steps (LIKE public.agent_run_steps INCLUDING ALL); "+
			"ALTER TABLE %s.agent_run_steps ADD CONSTRAINT agent_run_steps_run_id_fkey "+
			"FOREIGN KEY (run_id) REFERENCES %s.agent_runs(id) ON DELETE CASCADE",
		env.schema, env.schema, env.schema,
	)); err != nil {
		t.Fatal("创建图片继续测试的隔离步骤表失败")
	}
	listener := openDualPathE2EListener(t)
	python := startDualPathE2EPython(t, env, listener)
	userID := aiImageE2ERandomUUID(t)
	server := buildDualPathE2EServer(t, env, python, os.Getenv(aiImageE2ERedisURLEnv), userID, listener)
	user := createDualPathE2EUser(t, env, server, userID)
	t.Cleanup(func() { removeDualPathE2ECache(t, server.contextCache, user.UserID, user.ConversationID) })

	firstFixture := newAIImageE2EImageFixture(t, 46, 38, 0x62)
	secondFixture := newAIImageE2EImageFixture(t, 52, 42, 0x63)
	replacementFixture := newAIImageE2EImageFixture(t, 58, 44, 0x64)
	first := uploadAIImageForUser(t, env, server, user, firstFixture)
	second := uploadAIImageForUser(t, env, server, user, secondFixture)
	replacement := uploadAIImageForUser(t, env, server, user, replacementFixture)
	// Deliberately reverse upload order: sorting or silently retaining only the
	// first image must not satisfy the order assertion.
	sourceImages := []string{second.Image.ID, first.Image.ID}
	sourceHashes := []string{fmt.Sprintf("%x", secondFixture.SHA256), fmt.Sprintf("%x", firstFixture.SHA256)}
	if sourceHashes[0] == sourceHashes[1] || sourceHashes[0] == fmt.Sprintf("%x", replacementFixture.SHA256) {
		t.Fatal("不同图片夹具必须具有可区分的字节指纹")
	}

	post := func(t *testing.T, requestID, sourceID string, imageIDs []string) aiImageE2ETurnResponse {
		t.Helper()
		body := map[string]any{
			"request_id": requestID, "answer_mode": "deep",
			"content": "TASK17_CASE=" + requestID + " TASK17_CLARIFICATION_ANSWER=image-order 条件已补充，请使用本轮图片。",
		}
		if sourceID != "" {
			body["source_run_id"] = sourceID
		}
		if imageIDs != nil {
			body["image_ids"] = imageIDs
		}
		response, raw := server.doJSON(t, http.MethodPost,
			"/api/v1/conversations/"+user.ConversationID+"/messages", user, body)
		if response.StatusCode != http.StatusAccepted {
			t.Fatalf("图片通用补问请求未接受：%v",
				dualPathE2EHTTPStatusError(response.StatusCode, strings.NewReader(string(raw))))
		}
		var turn aiImageE2ETurnResponse
		if json.Unmarshal(raw, &turn) != nil || turn.Run.RequestID != requestID ||
			turn.Run.ID == "" || turn.UserMessage.ID == "" {
			t.Fatal("图片通用补问响应缺少本轮真实身份")
		}
		return turn
	}

	parentID := "task17-images-source-" + aiImageE2ERandomHex(t, 8)
	python.configureCase(t, parentID, map[string]any{"clarification_marker": "image-order-condition"})
	parent := post(t, parentID, "", sourceImages)
	parentResult := requireDualPathCompleted(t, streamDualPathE2E(t, server, user, parent.Run.RequestID))
	if parentResult.MainResult == nil || parentResult.MainResult.ResultKind != "clarification" ||
		parentResult.RunID != parent.Run.ID {
		t.Fatal("带图来源必须由真实领域释放为通用补问")
	}

	for _, test := range []struct {
		name    string
		input   []string
		wantIDs []string
		wantSHA []string
	}{
		{"inherit_ordered_group", nil, sourceImages, sourceHashes},
		{"replace_entire_group", []string{replacement.Image.ID}, []string{replacement.Image.ID},
			[]string{fmt.Sprintf("%x", replacementFixture.SHA256)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := "task17-images-child-" + aiImageE2ERandomHex(t, 8)
			turn := post(t, id, parent.Run.ID, test.input)
			if turn.Run.ID == parent.Run.ID || turn.UserMessage.ID == parent.UserMessage.ID ||
				len(turn.Images) != len(test.wantIDs) {
				t.Fatal("继续必须创建新消息/运行并返回完整有效图组")
			}
			for index, image := range turn.Images {
				if image.ID != test.wantIDs[index] || image.Ordinal != index+1 {
					t.Fatal("公开继续响应的有序图组错误")
				}
			}
			result := requireDualPathCompleted(t, streamDualPathE2E(t, server, user, turn.Run.RequestID))
			if result.RunID != turn.Run.ID || result.MainResult == nil || result.MainResult.ResultKind != "answer" {
				t.Fatal("图片继续未经真实领域核查发布本轮答案")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var storedMessage, storedSource, visionMessage, mode string
			if err := env.pool.QueryRow(ctx, `
				SELECT r.user_message_id::text, r.source_run_id::text, a.message_id::text, r.answer_mode
				FROM agent_runs r JOIN message_vision_analyses a ON a.agent_run_id=r.id
				WHERE r.id=$1::uuid AND r.status='completed' AND a.status='sufficient'
			`, turn.Run.ID).Scan(&storedMessage, &storedSource, &visionMessage, &mode); err != nil ||
				storedMessage != turn.UserMessage.ID || visionMessage != storedMessage ||
				storedSource != parent.Run.ID || mode != "deep" {
				t.Fatal("运行来源/初读分析/当前消息的权威关联不一致")
			}
			rows, err := env.pool.Query(ctx,
				"SELECT image_id::text, ordinal FROM message_images WHERE message_id=$1::uuid ORDER BY ordinal", storedMessage)
			if err != nil {
				t.Fatal("读取本轮真实消息图片绑定失败")
			}
			defer rows.Close()
			index := 0
			for rows.Next() {
				var imageID string
				var ordinal int
				if rows.Scan(&imageID, &ordinal) != nil || index >= len(test.wantIDs) ||
					imageID != test.wantIDs[index] || ordinal != index+1 {
					t.Fatal("PG 当前消息图组错序、漏图或混入旧图")
				}
				index++
			}
			if rows.Err() != nil || index != len(test.wantIDs) {
				t.Fatal("PG 当前消息图组不完整")
			}
			rows.Close()
			var state map[string]any
			if json.Unmarshal(python.controlJSON(t, http.MethodGet, "/state", nil), &state) != nil {
				t.Fatal("读取 Python 安全观察快照失败")
			}
			requests, _ := state["request_image_facts"].(map[string]any)
			facts, _ := requests[id].(map[string]any)
			if facts == nil || facts["run_id"] != turn.Run.ID || facts["message_id"] != storedMessage ||
				facts["source_run_id"] != parent.Run.ID || facts["source_message_id"] != parent.UserMessage.ID ||
				facts["answer_matches_message"] != true {
				t.Fatal("Python 实收当前消息/来源身份不等于 Go 权威事实")
			}
			assertStrings := func(value any, expected []string, label string) {
				t.Helper()
				values, ok := value.([]any)
				if !ok || len(values) != len(expected) {
					t.Fatalf("%s 数量或形状错误", label)
				}
				for index, want := range expected {
					if values[index] != want {
						t.Fatalf("%s 顺序或身份错误：index=%d", label, index)
					}
				}
			}
			assertStrings(facts["image_ids"], test.wantIDs, "Python 请求图片编号")
			assertStrings(facts["image_sha256s"], test.wantSHA, "Python 请求图片哈希")
			ordinals, _ := facts["image_ordinals"].([]any)
			if len(ordinals) != len(test.wantIDs) {
				t.Fatal("Python 请求图片序号数量错误")
			}
			for index, ordinal := range ordinals {
				if ordinal != float64(index+1) {
					t.Fatal("Python 请求图片序号错误")
				}
			}
			calls, _ := state["calls"].([]any)
			visionCalls, solverCalls, checkerCalls := 0, 0, 0
			for _, raw := range calls {
				call, ok := raw.(map[string]any)
				if !ok || call["case_id"] != id {
					continue
				}
				switch call["role"] {
				case "vision_initial":
					visionCalls++
					assertStrings(call["image_sha256s"], test.wantSHA, "物理 SDK 图片字节")
					if call["image_parts"] != float64(len(test.wantIDs)) ||
						call["response_status"] != float64(http.StatusOK) || call["response_write_completed"] != true {
						t.Fatal("图片初读物理请求未完整成功或图片数量错误")
					}
				case "solver":
					solverCalls++
				case "checker":
					checkerCalls++
				default:
					t.Fatal("deep 图片继续出现非预期角色/恢复请求")
				}
			}
			if visionCalls != 1 || solverCalls != 1 || checkerCalls != 1 {
				t.Fatalf("本轮请求归属或调用数错误：vision=%d solver=%d checker=%d", visionCalls, solverCalls, checkerCalls)
			}
		})
	}
}

func TestDualPathE2EExactObjectCleanupContinuesAfterFailure(t *testing.T) {
	keys := []string{"ai-images/integration/owned/a.png", "ai-images/integration/owned/b.png"}
	var deleted []string
	remaining := map[string]bool{keys[0]: true, keys[1]: true}
	got := cleanupDualPathE2EObjectKeys(keys,
		func(_ context.Context, key string) error {
			deleted = append(deleted, key)
			if key == keys[0] {
				return errors.New("scripted_delete_failure")
			}
			remaining[key] = false
			return nil
		},
		func(_ context.Context, key string) (*storage.ObjectInfo, error) {
			if !remaining[key] {
				return nil, storage.ErrObjectNotFound
			}
			return &storage.ObjectInfo{ObjectKey: key}, nil
		})
	if len(deleted) != 2 || deleted[0] != keys[0] || deleted[1] != keys[1] {
		t.Fatalf("清理失败后未继续处理后续精确对象：%v", deleted)
	}
	if got != 1 {
		t.Fatalf("清理失败对象没有被报告为残留：remaining_or_unknown=%d", got)
	}
}

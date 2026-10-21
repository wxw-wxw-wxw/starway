package repository

import (
	"context" // 传递数据库查询的取消信号。
	"errors"  // 断言仓储固定错误。
	"sync"    // 协调并发追加用例的两个工作者。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 有界锁等待观测。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 用受控常量构造步骤与运行。
)

// waitForLockWaiter 有界观察"确实有事务在等锁"。
//
// 这是真实数据库锁等待观测（db 层 pg_stat_activity 的 Lock 等待），不是 sleep 猜
// 窗口：只要在期限内观察到等待者就立即返回，超时才算失败。
func waitForLockWaiter(
	t *testing.T,
	env *dualPathSchemaEnv,
	deadline time.Duration,
) bool {
	t.Helper()

	ctx := context.Background()
	limit := time.Now().Add(deadline)
	for time.Now().Before(limit) {
		var waiters int
		if err := env.pool.QueryRow(
			ctx,
			`SELECT COUNT(*)
			 FROM pg_stat_activity
			 WHERE datname = current_database()
			   AND wait_event_type = 'Lock'`,
		).Scan(&waiters); err != nil {
			t.Fatalf("读取锁等待失败：%s", describeDualPathSchemaError(err))
		}
		if waiters > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// countSteps 统计某运行已登记的步骤数。
func countSteps(
	t *testing.T,
	env *dualPathSchemaEnv,
	runID string,
) int {
	t.Helper()

	var count int
	if err := env.pool.QueryRow(
		context.Background(),
		`SELECT COUNT(*) FROM agent_run_steps WHERE run_id = $1::uuid`,
		runID,
	).Scan(&count); err != nil {
		t.Fatalf("读取步骤计数失败：%s", describeDualPathSchemaError(err))
	}
	return count
}

// 本文件是任务 12 的轻量步骤仓储测试（`TestAgentRunStepRepository_` 前缀）。
// 全部用例跑在用例独占的隔离 schema 上（dual_path_schema_test.go 的夹具），
// 生产 SQL 不带表名前缀，读写都只命中本用例私有的同名表。

// newStepRepoEnv 建立隔离 schema 与步骤仓储。
func newStepRepoEnv(
	t *testing.T,
) (*dualPathSchemaEnv, *AgentRunStepRepository) {
	t.Helper()

	env := createDualPathSchemaEnv(t)
	return env, NewAgentRunStepRepository(env.pool)
}

// stepFixture 构造一条受控步骤；可按需覆盖字段。
func stepFixture(
	runID string,
	stepNo int,
) model.AgentRunStep {
	action := model.AgentRunStepActionCallTool
	return model.AgentRunStep{
		RunID:  runID,
		StepNo: stepNo,
		Role:   model.AgentRunStepRoleSolver,
		Stage:  model.AgentRunStepStageCalculating,
		Action: &action,
		Status: model.AgentRunStepStatusSucceeded,
		Code:   nil,
	}
}

// TestAgentRunStepRepository_AppendReplayConflictTerminalNotFound 覆盖幂等与固定错误。
func TestAgentRunStepRepository_AppendReplayConflictTerminalNotFound(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	_, runID := env.createRunningRun(t, userID)

	step := stepFixture(runID, 1)
	inserted, replayed, err := repo.AppendStep(ctx, step)
	if err != nil {
		t.Fatalf("首次追加步骤失败：%s", describeDualPathSchemaError(err))
	}
	if replayed {
		t.Fatal("首次追加不应是重放")
	}
	if inserted.ID == "" || inserted.CreatedAt.IsZero() {
		t.Fatal("追加成功应返回带编号与创建时间的步骤")
	}
	if inserted.Action == nil || *inserted.Action != model.AgentRunStepActionCallTool {
		t.Fatal("追加成功应原样返回受控动作")
	}

	// 同键同受控事实：重放，返回既有行。
	replayedStep, replayed, err := repo.AppendStep(ctx, step)
	if err != nil {
		t.Fatalf("同键同事实重放失败：%s", describeDualPathSchemaError(err))
	}
	if !replayed {
		t.Fatal("同键同事实必须是重放")
	}
	if replayedStep.ID != inserted.ID {
		t.Fatal("重放应返回既有行")
	}

	// 同键异受控事实：固定冲突，不覆盖。
	conflicting := stepFixture(runID, 1)
	conflicting.Status = model.AgentRunStepStatusFailed
	if _, _, err := repo.AppendStep(ctx, conflicting); !errors.Is(err, ErrAgentRunStepConflict) {
		t.Fatalf("同键异事实应固定冲突，实际为：%s", describeDualPathSchemaError(err))
	}

	// 运行终态：新步骤被拒（同键同事实的重放仍允许，见下）。
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs SET status = 'completed', finished_at = NOW() WHERE id = $1::uuid`,
		runID,
	); err != nil {
		t.Fatalf("推进到终态失败：%s", describeDualPathSchemaError(err))
	}

	late := stepFixture(runID, 2)
	late.Role = model.AgentRunStepRoleChecker
	late.Stage = model.AgentRunStepStageChecking
	late.Action = nil
	if _, _, err := repo.AppendStep(ctx, late); !errors.Is(err, ErrAgentRunStepTerminal) {
		t.Fatalf("终态运行应拒绝新步骤，实际为：%s", describeDualPathSchemaError(err))
	}

	if _, replayed, err := repo.AppendStep(ctx, step); err != nil || !replayed {
		t.Fatalf("终态运行下已存在的同键同事实仍应重放：%s", describeDualPathSchemaError(err))
	}

	// 运行不存在：固定 not found（不区分是否属于其他用户）。
	orphan := stepFixture("11111111-1111-4111-8111-111111111111", 1)
	if _, _, err := repo.AppendStep(ctx, orphan); !errors.Is(err, ErrAgentRunStepRunNotFound) {
		t.Fatalf("未知运行应固定 not found，实际为：%s", describeDualPathSchemaError(err))
	}
}

// TestAgentRunStepRepository_ValidationRejectsUncontrolledFacts 覆盖入口字段核验。
func TestAgentRunStepRepository_ValidationRejectsUncontrolledFacts(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	_, runID := env.createRunningRun(t, userID)

	blankCode := "   "
	longCode := ""
	for index := 0; index < 120; index++ {
		longCode += "c"
	}

	for _, test := range []struct {
		name string
		step model.AgentRunStep
	}{
		{
			name: "非法角色",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.Role = "reviewer"
				return step
			}(),
		},
		{
			name: "非法阶段",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.Stage = "thinking"
				return step
			}(),
		},
		{
			name: "非法动作",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				action := "publish_answer"
				step.Action = &action
				return step
			}(),
		},
		{
			name: "非法状态",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.Status = "running"
				return step
			}(),
		},
		{
			name: "非正序号",
			step: stepFixture(runID, 0),
		},
		{
			name: "空白 code",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.Code = &blankCode
				return step
			}(),
		},
		{
			name: "超长 code",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.Code = &longCode
				return step
			}(),
		},
		{
			name: "空白证据引用",
			step: func() model.AgentRunStep {
				step := stepFixture(runID, 1)
				step.EvidenceRefs = []string{"  "}
				return step
			}(),
		},
		{
			name: "空运行编号",
			step: func() model.AgentRunStep {
				step := stepFixture("", 1)
				return step
			}(),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := repo.AppendStep(ctx, test.step); !errors.Is(err, ErrAgentRunStepInvalid) {
				t.Fatalf("应固定拒绝非法步骤，实际为：%s", describeDualPathSchemaError(err))
			}
		})
	}

	// 受控拒绝路径零写入。
	var count int
	if err := env.pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM agent_run_steps WHERE run_id = $1::uuid`,
		runID,
	).Scan(&count); err != nil {
		t.Fatalf("读取步骤计数失败：%s", describeDualPathSchemaError(err))
	}
	if count != 0 {
		t.Fatalf("受控拒绝路径不得写入任何步骤，实际 %d 条", count)
	}
}

// TestAgentRunStepRepository_LockContentionWithTerminalTransition 是返工项 7 的核心竞争用例。
//
// 顺序完全由真实行锁决定：A 先持运行行锁，B 的追加必须在锁上等待（用
// pg_stat_activity 观测到真实等待）；A 把运行置为取消并提交后，B 才拿到锁并
// 看到已经定局的终态，因此必须被拒绝且零新增步骤。
func TestAgentRunStepRepository_LockContentionWithTerminalTransition(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	_, runID := env.createRunningRun(t, userID)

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
		runID,
	).Scan(&lockedID); err != nil {
		t.Fatalf("锁定运行失败：%s", describeDualPathSchemaError(err))
	}

	type appendOutcome struct {
		replayed bool
		err      error
	}
	outcome := make(chan appendOutcome, 1)
	go func() {
		_, replayed, appendErr := repo.AppendStep(ctx, stepFixture(runID, 1))
		outcome <- appendOutcome{replayed: replayed, err: appendErr}
	}()

	// 先确认真实进入锁等待，再推进终态：不是 sleep 猜窗口。
	if !waitForLockWaiter(t, env, 10*time.Second) {
		t.Fatal("追加事务未在期限内进入真实锁等待")
	}

	if _, err := tx.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'cancelled',
		     finished_at = NOW(),
		     version = version + 1
		 WHERE id = $1::uuid`,
		runID,
	); err != nil {
		t.Fatalf("推进终态失败：%s", describeDualPathSchemaError(err))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("提交终态失败：%s", describeDualPathSchemaError(err))
	}

	select {
	case result := <-outcome:
		if !errors.Is(result.err, ErrAgentRunStepTerminal) {
			t.Fatalf("终态赢得竞争后追加必须被拒绝，实际为：%s", describeDualPathSchemaError(result.err))
		}
		if result.replayed {
			t.Fatal("被拒绝的追加不得报告为重放")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("追加事务未在期限内返回")
	}

	if steps := countSteps(t, env, runID); steps != 0 {
		t.Fatalf("被拒绝的追加必须零新增步骤，实际 %d 条", steps)
	}
}

// TestAgentRunStepRepository_ExistingStepsSurviveTerminalTransition 验证既有步骤保留。
func TestAgentRunStepRepository_ExistingStepsSurviveTerminalTransition(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	_, runID := env.createRunningRun(t, userID)

	if _, _, err := repo.AppendStep(ctx, stepFixture(runID, 1)); err != nil {
		t.Fatalf("追加步骤失败：%s", describeDualPathSchemaError(err))
	}

	if _, err := env.pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed', started_at = NOW(), finished_at = NOW()
		 WHERE id = $1::uuid`,
		runID,
	); err != nil {
		t.Fatalf("推进终态失败：%s", describeDualPathSchemaError(err))
	}

	steps, err := repo.ListStepsOrdered(ctx, runID)
	if err != nil {
		t.Fatalf("终态后读取步骤失败：%s", describeDualPathSchemaError(err))
	}
	if len(steps) != 1 || steps[0].StepNo != 1 {
		t.Fatalf("终态转换不得删除既有步骤，实际 %d 条", len(steps))
	}

	// 终态下新增步骤被拒；同键同事实按登记策略仍可重放。
	if _, _, err := repo.AppendStep(ctx, stepFixture(runID, 2)); !errors.Is(
		err, ErrAgentRunStepTerminal,
	) {
		t.Fatalf("终态下新增步骤必须被拒，实际为：%s", describeDualPathSchemaError(err))
	}
	replayedStep, replayed, err := repo.AppendStep(ctx, stepFixture(runID, 1))
	if err != nil || !replayed {
		t.Fatalf("终态下同键同事实应重放：%s", describeDualPathSchemaError(err))
	}
	if replayedStep.StepNo != 1 {
		t.Fatal("重放应返回既有步骤")
	}
}

// TestAgentRunStepRepository_ConcurrentSameKeyReplayAndConflict 覆盖同键并发两种事实。
func TestAgentRunStepRepository_ConcurrentSameKeyReplayAndConflict(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)

	t.Run("同键同事实只落一行且一次重放", func(t *testing.T) {
		_, runID := env.createRunningRun(t, userID)
		step := stepFixture(runID, 1)

		var waitGroup sync.WaitGroup
		results := make([]struct {
			replayed bool
			err      error
		}, 2)
		for index := 0; index < 2; index++ {
			waitGroup.Add(1)
			go func(slot int) {
				defer waitGroup.Done()
				_, replayed, err := repo.AppendStep(ctx, step)
				results[slot].replayed = replayed
				results[slot].err = err
			}(index)
		}
		waitGroup.Wait()

		inserts := 0
		replays := 0
		for _, result := range results {
			if result.err != nil {
				t.Fatalf("同键同事实并发不得报错：%s", describeDualPathSchemaError(result.err))
			}
			if result.replayed {
				replays++
			} else {
				inserts++
			}
		}
		if inserts != 1 || replays != 1 {
			t.Fatalf("同键同事实应恰一次写入一次重放，实际 inserts=%d replays=%d", inserts, replays)
		}
		if steps := countSteps(t, env, runID); steps != 1 {
			t.Fatalf("应只落一行，实际 %d 行", steps)
		}
	})

	t.Run("同键异事实恰一个胜者", func(t *testing.T) {
		_, runID := env.createRunningRun(t, userID)
		first := stepFixture(runID, 1)
		second := stepFixture(runID, 1)
		second.Status = model.AgentRunStepStatusFailed

		var waitGroup sync.WaitGroup
		results := make([]error, 2)
		waitGroup.Add(2)
		go func() {
			defer waitGroup.Done()
			_, _, results[0] = repo.AppendStep(ctx, first)
		}()
		go func() {
			defer waitGroup.Done()
			_, _, results[1] = repo.AppendStep(ctx, second)
		}()
		waitGroup.Wait()

		winners := 0
		conflicts := 0
		for _, result := range results {
			switch {
			case result == nil:
				winners++
			case errors.Is(result, ErrAgentRunStepConflict):
				conflicts++
			default:
				t.Fatalf("同键异事实只允许冲突，实际为：%s", describeDualPathSchemaError(result))
			}
		}
		if winners != 1 || conflicts != 1 {
			t.Fatalf("同键异事实应恰一个胜者一个冲突，实际 winners=%d conflicts=%d", winners, conflicts)
		}
		if steps := countSteps(t, env, runID); steps != 1 {
			t.Fatalf("应只落一行，实际 %d 行", steps)
		}
	})
}

// TestAgentRunStepRepository_CleanupClaimSkipsRowLockedByUsage 覆盖图片绑定对清理竞争。
//
// 正在被使用（行锁被持有）的待删图片，不能在这一刻被清理领取抢走；持锁事务结束
// 后领取才能拿到它。领取查询使用 SKIP LOCKED，因此这里观察的是确定结果而不是等待。
func TestAgentRunStepRepository_CleanupClaimSkipsRowLockedByUsage(t *testing.T) {
	env := createDualPathSchemaEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	imageID := createReadyImage(t, env, userID)

	// 直接构造"已排入延迟删除且已到期"的图片行（状态组合见 ai_images_state_check）。
	//
	// 时间约束要求 delete_after >= created_at、expires_at > created_at，因此先把
	// 创建时间前移，再写入已到期的删除时间。
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE ai_images
		 SET created_at = NOW() - INTERVAL '2 hours',
		     updated_at = NOW(),
		     expires_at = NOW() + INTERVAL '1 day',
		     status = 'delete_pending',
		     delete_reason = 'conversation_deleted',
		     delete_after = NOW() - INTERVAL '1 minute',
		     next_cleanup_at = NOW() - INTERVAL '1 minute'
		 WHERE id = $1::uuid`,
		imageID,
	); err != nil {
		t.Fatalf("排入延迟删除失败：%s", describeDualPathSchemaError(err))
	}

	cleanupRepo := NewAIImageRepository(env.pool)

	// 持锁事务模拟"正在被使用/绑定"。
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("开启持锁事务失败：%s", describeDualPathSchemaError(err))
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var lockedImageID string
	if err := tx.QueryRow(
		ctx,
		`SELECT id::text FROM ai_images WHERE id = $1::uuid FOR UPDATE`,
		imageID,
	).Scan(&lockedImageID); err != nil {
		t.Fatalf("锁定图片失败：%s", describeDualPathSchemaError(err))
	}

	claimed := func() bool {
		result, err := cleanupRepo.ClaimDeletionBatch(
			ctx,
			ClaimAIImageDeletionBatchInput{
				BatchSize:   10,
				LeaseTTL:    time.Minute,
				DeleteDelay: time.Hour,
			},
		)
		if err != nil {
			t.Fatalf("领取清理批次失败：%s", describeDualPathSchemaError(err))
		}
		for _, claim := range result.Claims {
			if claim.ImageID == imageID {
				return true
			}
		}
		return false
	}

	if claimed() {
		t.Fatal("行锁被持有（正在使用）的图片不得被清理领取抢走")
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("提交持锁事务失败：%s", describeDualPathSchemaError(err))
	}
	if !claimed() {
		t.Fatal("持锁结束后清理领取应能拿到该图片")
	}
}

// TestAgentRunStepRepository_OrderedReadsAndSoftDelete 覆盖有序读取与软删除可见性。
func TestAgentRunStepRepository_OrderedReadsAndSoftDelete(t *testing.T) {
	env, repo := newStepRepoEnv(t)
	ctx := context.Background()

	userID := env.createUser(t)
	conversationID, runID := env.createRunningRun(t, userID)

	latest, err := repo.LatestStepNo(ctx, runID)
	if err != nil {
		t.Fatalf("读取最大序号失败：%s", describeDualPathSchemaError(err))
	}
	if latest != 0 {
		t.Fatalf("无步骤时最大序号应为 0，实际 %d", latest)
	}

	for _, stepNo := range []int{1, 2, 3} {
		if _, _, err := repo.AppendStep(ctx, stepFixture(runID, stepNo)); err != nil {
			t.Fatalf("追加第 %d 步失败：%s", stepNo, describeDualPathSchemaError(err))
		}
	}

	latest, err = repo.LatestStepNo(ctx, runID)
	if err != nil {
		t.Fatalf("读取最大序号失败：%s", describeDualPathSchemaError(err))
	}
	if latest != 3 {
		t.Fatalf("最大序号应为 3，实际 %d", latest)
	}

	steps, err := repo.ListStepsOrdered(ctx, runID)
	if err != nil {
		t.Fatalf("有序读取步骤失败：%s", describeDualPathSchemaError(err))
	}
	if len(steps) != 3 {
		t.Fatalf("应读到 3 条步骤，实际 %d 条", len(steps))
	}
	for index, step := range steps {
		if step.StepNo != index+1 {
			t.Fatalf("步骤应按序号升序：第 %d 位是 %d", index, step.StepNo)
		}
	}

	// 软删除会话：历史步骤不再可见（与既有运行读取同一口径）。
	if _, err := env.pool.Exec(
		ctx,
		`UPDATE conversations SET deleted_at = NOW() WHERE id = $1::uuid`,
		conversationID,
	); err != nil {
		t.Fatalf("软删除会话失败：%s", describeDualPathSchemaError(err))
	}
	steps, err = repo.ListStepsOrdered(ctx, runID)
	if err != nil {
		t.Fatalf("软删除后读取步骤失败：%s", describeDualPathSchemaError(err))
	}
	if len(steps) != 0 {
		t.Fatalf("软删除会话的历史步骤不应可见，实际 %d 条", len(steps))
	}
}

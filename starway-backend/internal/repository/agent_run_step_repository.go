package repository

import (
	"context" // 传递数据库查询的取消信号和超时。
	"errors"  // 定义和识别仓储层固定错误。
	"strings" // 判断受控 code 与证据引用是否只含空白。
	"time"    // 承载步骤创建时间。

	"github.com/jackc/pgx/v5"         // 识别无记录错误并逐行扫描。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用轻量步骤的受控常量与类型。
)

var (
	// ErrAgentRunStepInvalid 表示步骤不满足受控字段约束（不入库、不回显内容）。
	ErrAgentRunStepInvalid = errors.New(
		"agent run step invalid",
	)

	// ErrAgentRunStepConflict 表示同一运行序号已存在不同受控事实的步骤。
	ErrAgentRunStepConflict = errors.New(
		"agent run step conflict",
	)

	// ErrAgentRunStepRunNotFound 表示目标运行不存在。
	//
	// 与"属于其他用户"不做区分：仓储不回显记录归属，也不泄露是否存在。
	ErrAgentRunStepRunNotFound = errors.New(
		"agent run step run not found",
	)

	// ErrAgentRunStepTerminal 表示运行已进入终态，不再接受新的迟到步骤。
	ErrAgentRunStepTerminal = errors.New(
		"agent run step after terminal state",
	)
)

// agentRunStepColumns 是 agent_run_steps 的完整读取列清单。
const agentRunStepColumns = `
		id::text,
		run_id::text,
		step_no,
		role,
		stage,
		action,
		status,
		duration_ms,
		code,
		evidence_refs,
		created_at
	`

// agentRunStepColumnsWithAlias 是带表别名的同一列清单（连接查询用，避免歧义）。
const agentRunStepColumnsWithAlias = `
		step.id::text,
		step.run_id::text,
		step.step_no,
		step.role,
		step.stage,
		step.action,
		step.status,
		step.duration_ms,
		step.code,
		step.evidence_refs,
		step.created_at
	`

// maxAgentRunStepEvidenceRefs 与数据库 CHECK 上限一致。
const maxAgentRunStepEvidenceRefs = 32

// AgentRunStepRepository 是轻量步骤的仓储入口。
//
// 这里不访问模型、HTTP、对象存储或长期工作状态：只做受控事实的幂等追加与
// 有序读取，事务组合由调用方（任务 13 的原子完成原语）持有。
type AgentRunStepRepository struct {
	pool *pgxpool.Pool
}

// NewAgentRunStepRepository 构造步骤仓储。
func NewAgentRunStepRepository(
	pool *pgxpool.Pool,
) *AgentRunStepRepository {
	return &AgentRunStepRepository{
		pool: pool,
	}
}

// AppendStep 幂等追加一条轻量步骤，并与运行终态转换串行化。
//
// 语义（与卡片任务 13 §7.3.1 冻结一致）：
//   - 同键（run_id, step_no）同受控事实 → 重放，返回既有行与 replayed=true；
//   - 同键异受控事实 → ErrAgentRunStepConflict，不覆盖、不合并；
//   - 运行已进入终态（completed/failed/cancelled）→ ErrAgentRunStepTerminal，
//     终态不接受**新的**迟到步骤（既有等价重放仍按登记策略放行）；
//   - 运行不存在 → ErrAgentRunStepRunNotFound。
//
// 并发正确性：整个判定与写入在一个事务里，且**先对运行行加 FOR UPDATE 行锁**。
// 完成/取消/失败路径同样先锁该运行行，因此步骤追加与终态转换在数据库层有确定
// 顺序：谁先拿到行锁谁先成立，后来者看到的是已经定局的状态。`INSERT … SELECT`
// 的状态快照做不到这一点（快照读取不加锁，可能与终态提交交错）。
func (r *AgentRunStepRepository) AppendStep(
	ctx context.Context,
	step model.AgentRunStep,
) (model.AgentRunStep, bool, error) {

	if err := validateAgentRunStep(step); err != nil {
		return model.AgentRunStep{}, false, err
	}

	// 证据引用列是 NOT NULL DEFAULT '{}'：显式传 nil 会覆盖默认值并触发非空约束，
	// 因此这里把 nil 规范化为空切片（"没有引用"与"未知"在这一列上同义）。
	evidenceRefs := step.EvidenceRefs
	if evidenceRefs == nil {
		evidenceRefs = []string{}
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return model.AgentRunStep{}, false, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// ① 锁定运行行：与完成、取消、失败在同一行上串行化。
	var status string
	err = tx.QueryRow(
		ctx,
		`SELECT status
		 FROM agent_runs
		 WHERE id = $1::uuid
		 FOR UPDATE`,
		step.RunID,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AgentRunStep{}, false, ErrAgentRunStepRunNotFound
	}
	if err != nil {
		return model.AgentRunStep{}, false, err
	}

	// ② 同键幂等：重放与冲突判定同样在锁内完成。
	existing, lookupErr := scanAgentRunStep(tx.QueryRow(
		ctx,
		`SELECT `+agentRunStepColumns+`
		 FROM agent_run_steps
		 WHERE run_id = $1::uuid
		   AND step_no = $2`,
		step.RunID,
		step.StepNo,
	))
	if lookupErr == nil {
		if sameAgentRunStepFacts(existing, step) {
			if err := tx.Commit(ctx); err != nil {
				return model.AgentRunStep{}, false, err
			}
			return existing, true, nil
		}
		return model.AgentRunStep{}, false, ErrAgentRunStepConflict
	}
	if !errors.Is(lookupErr, pgx.ErrNoRows) {
		return model.AgentRunStep{}, false, lookupErr
	}

	// ③ 终态拒收新步骤（锁内判定，与 ② 组合成确定顺序）。
	if status != model.AgentRunStatusPending && status != model.AgentRunStatusRunning {
		return model.AgentRunStep{}, false, ErrAgentRunStepTerminal
	}

	// ④ 追加并提交。
	inserted, err := scanAgentRunStep(tx.QueryRow(
		ctx,
		`INSERT INTO agent_run_steps (
			run_id,
			step_no,
			role,
			stage,
			action,
			status,
			duration_ms,
			code,
			evidence_refs
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::text[])
		RETURNING `+agentRunStepColumns,
		step.RunID,
		step.StepNo,
		step.Role,
		step.Stage,
		step.Action,
		step.Status,
		step.DurationMS,
		step.Code,
		evidenceRefs,
	))
	if err != nil {
		return model.AgentRunStep{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return model.AgentRunStep{}, false, err
	}
	return inserted, false, nil
}

// ListStepsOrdered 按运行内序号升序读取步骤。
//
// 软删除会话的历史步骤不再可见：与既有运行读取同一口径，连接会话并排除
// deleted_at 非空的会话；这里不复活、不外泄已删除会话的步骤。
func (r *AgentRunStepRepository) ListStepsOrdered(
	ctx context.Context,
	runID string,
) ([]model.AgentRunStep, error) {

	rows, err := r.pool.Query(
		ctx,
		`SELECT `+agentRunStepColumnsWithAlias+`
		 FROM agent_run_steps AS step
		 JOIN agent_runs AS run
		   ON run.id = step.run_id
		 JOIN conversations AS conversation
		   ON conversation.id = run.conversation_id
		 WHERE step.run_id = $1::uuid
		   AND conversation.deleted_at IS NULL
		 ORDER BY step.step_no ASC`,
		runID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	steps := make([]model.AgentRunStep, 0)
	for rows.Next() {
		step, scanErr := scanAgentRunStep(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return steps, nil
}

// LatestStepNo 返回运行内已使用的最大序号；没有任何步骤时为 0。
//
// 只读、不含正文，供调用方在同一事务里分配下一个序号。
func (r *AgentRunStepRepository) LatestStepNo(
	ctx context.Context,
	runID string,
) (int, error) {

	var latest *int
	err := r.pool.QueryRow(
		ctx,
		`SELECT MAX(step_no)
		 FROM agent_run_steps
		 WHERE run_id = $1::uuid`,
		runID,
	).Scan(&latest)
	if err != nil {
		return 0, err
	}
	if latest == nil {
		return 0, nil
	}
	return *latest, nil
}

// agentRunStepScanner 覆盖 pgx.Row 与 pgx.Rows 的公共扫描面。
type agentRunStepScanner interface {
	Scan(dest ...any) error
}

// scanAgentRunStep 按固定列序扫描一行步骤。
func scanAgentRunStep(source agentRunStepScanner) (model.AgentRunStep, error) {
	var (
		step      model.AgentRunStep
		createdAt time.Time
	)
	err := source.Scan(
		&step.ID,
		&step.RunID,
		&step.StepNo,
		&step.Role,
		&step.Stage,
		&step.Action,
		&step.Status,
		&step.DurationMS,
		&step.Code,
		&step.EvidenceRefs,
		&createdAt,
	)
	if err != nil {
		return model.AgentRunStep{}, err
	}
	step.CreatedAt = createdAt
	return step, nil
}

// validateAgentRunStep 在进入数据库之前核对受控字段。
func validateAgentRunStep(step model.AgentRunStep) error {
	if strings.TrimSpace(step.RunID) == "" {
		return ErrAgentRunStepInvalid
	}
	if step.StepNo < 1 {
		return ErrAgentRunStepInvalid
	}
	if !model.IsAgentRunStepRole(step.Role) {
		return ErrAgentRunStepInvalid
	}
	if !model.IsAgentRunStepStage(step.Stage) {
		return ErrAgentRunStepInvalid
	}
	if step.Action != nil && !model.IsAgentRunStepAction(*step.Action) {
		return ErrAgentRunStepInvalid
	}
	if !model.IsAgentRunStepStatus(step.Status) {
		return ErrAgentRunStepInvalid
	}
	if step.DurationMS != nil && *step.DurationMS < 0 {
		return ErrAgentRunStepInvalid
	}
	if step.Code != nil {
		if strings.TrimSpace(*step.Code) == "" || len(*step.Code) > 100 {
			return ErrAgentRunStepInvalid
		}
	}
	if len(step.EvidenceRefs) > maxAgentRunStepEvidenceRefs {
		return ErrAgentRunStepInvalid
	}
	for _, reference := range step.EvidenceRefs {
		if strings.TrimSpace(reference) == "" {
			return ErrAgentRunStepInvalid
		}
	}
	return nil
}

// sameAgentRunStepFacts 判断既有步骤与提交步骤的受控事实是否完全一致。
func sameAgentRunStepFacts(
	existing model.AgentRunStep,
	step model.AgentRunStep,
) bool {
	if existing.RunID != step.RunID || existing.StepNo != step.StepNo {
		return false
	}
	if existing.Role != step.Role || existing.Stage != step.Stage {
		return false
	}
	if existing.Status != step.Status {
		return false
	}
	if !sameOptionalString(existing.Action, step.Action) {
		return false
	}
	if !sameOptionalInt(existing.DurationMS, step.DurationMS) {
		return false
	}
	if !sameOptionalString(existing.Code, step.Code) {
		return false
	}
	if len(existing.EvidenceRefs) != len(step.EvidenceRefs) {
		return false
	}
	for index := range existing.EvidenceRefs {
		if existing.EvidenceRefs[index] != step.EvidenceRefs[index] {
			return false
		}
	}
	return true
}

// sameOptionalString 比较可空字符串。
func sameOptionalString(left *string, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// sameOptionalInt 比较可空整数。
func sameOptionalInt(left *int, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

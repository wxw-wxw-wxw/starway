-- +goose Up

-- 任务 11–14：主路径运行元数据与轻量步骤。
--
-- 旧行为（main 之外的一切、以及本迁移之前的全部 main 运行）在新列上保持 NULL：
-- 未产生结果、未核查、未升级、来源未知都被如实表达为"未知/未适用"，绝不回填成
-- semantic、未升级答案或假成功。所有组合约束都是"填了就必须自洽"，不是"必须填"。

ALTER TABLE agent_runs
    ADD COLUMN answer_mode TEXT,

    ADD COLUMN execution_path TEXT,

    ADD COLUMN upgraded_from_simple BOOLEAN,

    ADD COLUMN result_kind TEXT,

    ADD COLUMN check_strength TEXT,

    ADD COLUMN termination_reason TEXT,

    ADD COLUMN authoritative_message_id UUID,

    ADD COLUMN source_run_id UUID,

    ADD COLUMN solver_turns_started INTEGER,

    ADD COLUMN model_requests_started INTEGER,

    ADD COLUMN tool_calls_started INTEGER,

    ADD COLUMN verification_turns_started INTEGER,

    ADD COLUMN revision_count INTEGER,

    ADD COLUMN charged_tokens BIGINT,

    ADD COLUMN usage_estimated BOOLEAN,

    ADD COLUMN config_version VARCHAR(128),

    ADD COLUMN prompt_version VARCHAR(128),

    ADD COLUMN schema_version VARCHAR(128),

    ADD COLUMN protocol_version VARCHAR(32);

-- 回答模式是"表达偏好"，与 mode（main/side/review_*）和预算的 main/side 是三个
-- 互不顶替的维度：这里只表达本次运行采用的回答模式。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_answer_mode_check
        CHECK (
            answer_mode IS NULL
            OR answer_mode IN ('auto', 'concise', 'deep')
        ),

    ADD CONSTRAINT agent_runs_execution_path_check
        CHECK (
            execution_path IS NULL
            OR execution_path IN ('simple_workflow', 'agent')
        ),

    ADD CONSTRAINT agent_runs_result_kind_check
        CHECK (
            result_kind IS NULL
            OR result_kind IN ('answer', 'clarification')
        ),

    ADD CONSTRAINT agent_runs_check_strength_check
        CHECK (
            check_strength IS NULL
            OR check_strength IN ('structure', 'deterministic', 'semantic')
        ),

    ADD CONSTRAINT agent_runs_termination_reason_check
        CHECK (
            termination_reason IS NULL
            OR termination_reason IN (
                'answer_released',
                'clarification_released',
                'budget_exhausted',
                'deadline_reached',
                'upstream_failure',
                'cancelled',
                'run_closed'
            )
        );

-- 结果事实只在运行真实完成时成立：completed 之前的运行不得携带结果类别、
-- 权威消息或核查强度；取消/失败永远不会"顺手"留下通过事实。
--
-- NULL 边界：SQL 的三值逻辑会把"字段缺失导致的 UNKNOWN"当成不违反约束，因此
-- 每个必需字段都显式写 `IS NOT NULL`；声明了结果事实就必须把运行选择与终止原因
-- 一并声明齐备，不能用 NULL 绕过。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_dual_path_result_check
        CHECK (
            (
                result_kind IS NULL
                AND check_strength IS NULL
                AND termination_reason IS NULL
                AND authoritative_message_id IS NULL
            )
            OR
            (
                status = 'completed'
                AND result_kind IS NOT NULL
                AND authoritative_message_id IS NOT NULL
                AND answer_mode IS NOT NULL
                AND execution_path IS NOT NULL
                AND termination_reason IS NOT NULL
                AND termination_reason = CASE result_kind
                    WHEN 'answer' THEN 'answer_released'
                    ELSE 'clarification_released'
                END
                AND (
                    (
                        result_kind = 'answer'
                        AND check_strength IS NOT NULL
                    )
                    OR (
                        result_kind = 'clarification'
                        AND check_strength IS NULL
                    )
                )
            )
        );

-- 核查强度只描述"正式答案的放行事实"：通用补问不携带强度；semantic 只可能来自
-- 完整智能体路径的真实语义核查，普通简化路径不能凭一个 semantic 字段获得通过事实。
-- 同样显式区分 NULL：没有结果类别时不得单独存在核查强度。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_dual_path_strength_check
        CHECK (
            check_strength IS NULL
            OR (
                result_kind IS NOT NULL
                AND result_kind = 'answer'
                AND (
                    check_strength IN ('structure', 'deterministic')
                    OR (
                        check_strength = 'semantic'
                        AND execution_path IS NOT NULL
                        AND execution_path = 'agent'
                    )
                )
            )
        );

-- 由简化路径升级而来必须是完整智能体路径；没有升级来源时不得声称升级。
-- 声称升级但执行路径未知属于"缺失必需字段"，必须被拒绝而不是被 UNKNOWN 放过。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_dual_path_upgrade_check
        CHECK (
            upgraded_from_simple IS NULL
            OR (
                upgraded_from_simple = TRUE
                AND execution_path IS NOT NULL
                AND execution_path = 'agent'
            )
            OR (
                upgraded_from_simple = FALSE
                AND execution_path IS NOT NULL
            )
        );

-- 通用补问来源：与 retry_of_run_id（主动重试）、图片澄清一次性 pending→resolved
-- 明确分开，只在主线运行上表达，且不得指向自己。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_source_run_id_check
        CHECK (
            source_run_id IS NULL
            OR (
                mode = 'main'
                AND source_run_id <> id
            )
        ),

    ADD CONSTRAINT agent_runs_authoritative_message_id_fkey
        FOREIGN KEY (authoritative_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    ADD CONSTRAINT agent_runs_source_run_id_fkey
        FOREIGN KEY (source_run_id)
        REFERENCES agent_runs(id)
        ON DELETE SET NULL;

-- 计量列：未知一律 NULL，不写 0 冒充已知；usage_estimated 只区分可信与估算。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_dual_path_counters_check
        CHECK (
            (solver_turns_started IS NULL OR solver_turns_started >= 0)
            AND (model_requests_started IS NULL OR model_requests_started >= 0)
            AND (tool_calls_started IS NULL OR tool_calls_started >= 0)
            AND (verification_turns_started IS NULL OR verification_turns_started >= 0)
            AND (revision_count IS NULL OR revision_count >= 0)
            AND (charged_tokens IS NULL OR charged_tokens >= 0)
        );

-- 版本标识只存标识本身，不存密钥、不存正文副本。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_dual_path_versions_check
        CHECK (
            (config_version IS NULL OR char_length(btrim(config_version)) BETWEEN 1 AND 128)
            AND (prompt_version IS NULL OR char_length(btrim(prompt_version)) BETWEEN 1 AND 128)
            AND (schema_version IS NULL OR char_length(btrim(schema_version)) BETWEEN 1 AND 128)
            AND (protocol_version IS NULL OR char_length(btrim(protocol_version)) BETWEEN 1 AND 32)
        );

-- 通用补问来源反查：按来源运行列出它的继续运行。
CREATE INDEX idx_agent_runs_source_run_id
    ON agent_runs (source_run_id)
    WHERE source_run_id IS NOT NULL;

-- 轻量步骤：一次运行内的受控进度事实。只放受控角色/阶段/动作/状态、耗时、固定
-- code 与必要证据引用；不放原始推理、完整工具正文、候选轨迹、模型原始错误、
-- 签名地址或 Base64。耗时未知为 NULL，不写 0 冒充已知。
CREATE TABLE agent_run_steps (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    run_id UUID NOT NULL,

    step_no INTEGER NOT NULL,

    role TEXT NOT NULL,

    stage TEXT NOT NULL,

    action TEXT,

    status TEXT NOT NULL,

    duration_ms INTEGER,

    code VARCHAR(100),

    evidence_refs TEXT[] NOT NULL DEFAULT '{}',

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT agent_run_steps_run_id_fkey
        FOREIGN KEY (run_id)
        REFERENCES agent_runs(id)
        ON DELETE CASCADE,

    CONSTRAINT agent_run_steps_run_step_unique
        UNIQUE (run_id, step_no),

    CONSTRAINT agent_run_steps_step_no_check
        CHECK (step_no >= 1),

    CONSTRAINT agent_run_steps_role_check
        CHECK (
            role IN ('classifier', 'simple_generator', 'solver', 'checker', 'system')
        ),

    CONSTRAINT agent_run_steps_stage_check
        CHECK (
            stage IN (
                'classifying',
                'retrieving',
                'observing_image',
                'calculating',
                'generating_candidate',
                'checking',
                'revising'
            )
        ),

    CONSTRAINT agent_run_steps_action_check
        CHECK (
            action IS NULL
            OR action IN (
                'call_tool',
                'update_state',
                'submit_candidate',
                'request_clarification',
                'submit_verification'
            )
        ),

    CONSTRAINT agent_run_steps_status_check
        CHECK (status IN ('started', 'succeeded', 'failed', 'skipped')),

    CONSTRAINT agent_run_steps_duration_check
        CHECK (duration_ms IS NULL OR duration_ms >= 0),

    CONSTRAINT agent_run_steps_code_check
        CHECK (
            code IS NULL
            OR char_length(btrim(code)) BETWEEN 1 AND 100
        ),

    CONSTRAINT agent_run_steps_evidence_refs_check
        CHECK (
            array_length(evidence_refs, 1) IS NULL
            OR array_length(evidence_refs, 1) <= 32
        )
);

-- 有序步骤读取与运行内时间线读取各一条索引。
CREATE INDEX idx_agent_run_steps_run_sequence
    ON agent_run_steps (run_id, step_no);

CREATE INDEX idx_agent_run_steps_run_created
    ON agent_run_steps (run_id, created_at, step_no);


-- +goose Down

DROP INDEX idx_agent_run_steps_run_created;

DROP INDEX idx_agent_run_steps_run_sequence;

DROP TABLE agent_run_steps;

DROP INDEX idx_agent_runs_source_run_id;

ALTER TABLE agent_runs
    DROP CONSTRAINT agent_runs_dual_path_versions_check,

    DROP CONSTRAINT agent_runs_dual_path_counters_check,

    DROP CONSTRAINT agent_runs_source_run_id_fkey,

    DROP CONSTRAINT agent_runs_authoritative_message_id_fkey,

    DROP CONSTRAINT agent_runs_source_run_id_check,

    DROP CONSTRAINT agent_runs_dual_path_upgrade_check,

    DROP CONSTRAINT agent_runs_dual_path_strength_check,

    DROP CONSTRAINT agent_runs_dual_path_result_check,

    DROP CONSTRAINT agent_runs_termination_reason_check,

    DROP CONSTRAINT agent_runs_check_strength_check,

    DROP CONSTRAINT agent_runs_result_kind_check,

    DROP CONSTRAINT agent_runs_execution_path_check,

    DROP CONSTRAINT agent_runs_answer_mode_check;

ALTER TABLE agent_runs
    DROP COLUMN protocol_version,

    DROP COLUMN schema_version,

    DROP COLUMN prompt_version,

    DROP COLUMN config_version,

    DROP COLUMN usage_estimated,

    DROP COLUMN charged_tokens,

    DROP COLUMN revision_count,

    DROP COLUMN verification_turns_started,

    DROP COLUMN tool_calls_started,

    DROP COLUMN model_requests_started,

    DROP COLUMN solver_turns_started,

    DROP COLUMN source_run_id,

    DROP COLUMN authoritative_message_id,

    DROP COLUMN termination_reason,

    DROP COLUMN check_strength,

    DROP COLUMN result_kind,

    DROP COLUMN upgraded_from_simple,

    DROP COLUMN execution_path,

    DROP COLUMN answer_mode;

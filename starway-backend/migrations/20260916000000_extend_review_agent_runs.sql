-- +goose Up

-- 冻结文档第 15 节：一次复习有两个模型运行——生成题目和评价作答。它们不挂在
-- 主线消息上，权威关联改为复习会话与当前复习题目。
ALTER TABLE agent_runs
    ADD COLUMN review_session_id UUID,

    ADD COLUMN review_item_id UUID;

ALTER TABLE agent_runs
    DROP CONSTRAINT agent_runs_mode_check,

    DROP CONSTRAINT agent_runs_mode_reference_check;

-- mode 从 main/side 扩展为四种。main/side 的语义保持不变：复习模式不复用
-- 主线消息外键，user_message_id、assistant_message_id 和 side_interaction_id
-- 必须为空；题目、学生答案和公开反馈由 review_items 指向对应消息，评价重试
-- 也就不会撞上主线的消息唯一索引。
--
-- 两种复习模式都要求同时关联会话和题目：生成运行对应正在出的那道题，评价
-- 运行对应已经正式作答的那道题。"这道题已经作答"是 review_items.status 的
-- 约束，由复习聚合事务在同一个事务里保证，数据库层只看引用是否齐全。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_mode_check
        CHECK (
            mode IN (
                'main',
                'side',
                'review_generate',
                'review_evaluate'
            )
        ),

    ADD CONSTRAINT agent_runs_mode_reference_check
        CHECK (
            (
                mode = 'main'
                AND side_interaction_id IS NULL
                AND review_session_id IS NULL
                AND review_item_id IS NULL
            )
            OR
            (
                mode = 'side'
                AND side_interaction_id IS NOT NULL
                AND user_message_id IS NULL
                AND assistant_message_id IS NULL
                AND review_session_id IS NULL
                AND review_item_id IS NULL
            )
            OR
            (
                mode IN ('review_generate', 'review_evaluate')
                AND review_session_id IS NOT NULL
                AND review_item_id IS NOT NULL
                AND user_message_id IS NULL
                AND assistant_message_id IS NULL
                AND side_interaction_id IS NULL
            )
        );

-- 复习上下文检索由专用工作流内部策略控制，main/side 的用户检索开关不能误用
-- 到复习状态机上，所以复习运行固定为 off。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_review_memory_search_mode_check
        CHECK (
            mode NOT IN ('review_generate', 'review_evaluate')
            OR memory_search_mode = 'off'
        );

-- 复习运行随会话和题目一起消失：题目只在复习会话被删除时物理删除，而复习
-- 会话的物理删除只发生在用户被删除时，审计链不会被单独打断。
ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_review_session_id_fkey
        FOREIGN KEY (review_session_id)
        REFERENCES review_sessions(id)
        ON DELETE CASCADE,

    ADD CONSTRAINT agent_runs_review_item_id_fkey
        FOREIGN KEY (review_item_id)
        REFERENCES review_items(id)
        ON DELETE CASCADE;

-- 同一场复习同一时刻只能有一个活跃运行：出题和评价必须串行。
-- 只靠 (conversation_id, mode) 的活跃唯一索引挡不住"一边生成一边评价"，
-- 因为那是两个不同的 mode，必须按复习会话再收一次口。
CREATE UNIQUE INDEX idx_agent_runs_review_session_active_unique
    ON agent_runs (review_session_id)
    WHERE status IN ('pending', 'running')
      AND review_session_id IS NOT NULL;

-- 同一道题同时只能有一个活跃评价运行：失败后由显式重试创建新的合法运行，
-- 不允许并行重复评分。
CREATE UNIQUE INDEX idx_agent_runs_review_item_evaluate_active_unique
    ON agent_runs (review_item_id)
    WHERE status IN ('pending', 'running')
      AND mode = 'review_evaluate';


-- +goose Down

DROP INDEX idx_agent_runs_review_item_evaluate_active_unique;

DROP INDEX idx_agent_runs_review_session_active_unique;

-- 恢复更窄的 mode 约束之前必须先清掉复习运行，否则重加约束会失败。
DELETE FROM agent_runs
WHERE mode IN ('review_generate', 'review_evaluate');

ALTER TABLE agent_runs
    DROP CONSTRAINT agent_runs_review_item_id_fkey,

    DROP CONSTRAINT agent_runs_review_session_id_fkey,

    DROP CONSTRAINT agent_runs_review_memory_search_mode_check,

    DROP CONSTRAINT agent_runs_mode_reference_check,

    DROP CONSTRAINT agent_runs_mode_check;

ALTER TABLE agent_runs
    ADD CONSTRAINT agent_runs_mode_check
        CHECK (mode IN ('main', 'side')),

    ADD CONSTRAINT agent_runs_mode_reference_check
        CHECK (
            (
                mode = 'main'
                AND side_interaction_id IS NULL
            )
            OR
            (
                mode = 'side'
                AND side_interaction_id IS NOT NULL
                AND user_message_id IS NULL
                AND assistant_message_id IS NULL
            )
        );

ALTER TABLE agent_runs
    DROP COLUMN review_item_id,

    DROP COLUMN review_session_id;

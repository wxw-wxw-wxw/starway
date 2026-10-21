-- +goose Up

-- 冻结文档第 15 节：会话分为普通主线会话和复习会话。已有会话全部是普通
-- 会话，回填 main；普通创建路径固定写入 main，不接受客户端传入类型。
ALTER TABLE conversations
    ADD COLUMN conversation_type TEXT NOT NULL DEFAULT 'main';

ALTER TABLE conversations
    ADD CONSTRAINT conversations_conversation_type_check
        CHECK (conversation_type IN ('main', 'review'));


CREATE TABLE review_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    review_plan_id UUID NOT NULL,

    conversation_id UUID NOT NULL,

    start_stage INTEGER NOT NULL,

    status TEXT NOT NULL DEFAULT 'pending',

    result TEXT,

    result_source TEXT,

    confidence DOUBLE PRECISION,

    item_count INTEGER NOT NULL DEFAULT 0,

    finished_at TIMESTAMPTZ,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    deleted_at TIMESTAMPTZ,

    CONSTRAINT review_sessions_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE,

    -- 计划是复习会话的身份之一。计划行只在用户被删除时才物理消失（正常
    -- 下线走软删除），因此这里用 CASCADE 保证用户级联删除不会被会话挡住。
    CONSTRAINT review_sessions_review_plan_id_fkey
        FOREIGN KEY (review_plan_id)
        REFERENCES review_plans(id)
        ON DELETE CASCADE,

    -- 一场复习必须有自己的独立会话，内容序列不与普通主线会话共用。
    -- 会话物理删除同样只发生在用户被删除时，复习会话应一并消失。
    CONSTRAINT review_sessions_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    -- 开始阶段决定结算时按哪一档周期推进，取值域与 review_plans.stage 相同。
    CONSTRAINT review_sessions_start_stage_check
        CHECK (start_stage BETWEEN 0 AND 4),

    -- 状态取值域对应冻结文档第 13 节。pending/generating 只在同一场复习内
    -- 流转；retryable_failed 是显式重试的入口，不是终态。
    CONSTRAINT review_sessions_status_check
        CHECK (
            status IN (
                'pending',
                'generating',
                'awaiting_answer',
                'evaluating',
                'awaiting_self_assessment',
                'retryable_failed',
                'completed',
                'failed',
                'cancelled'
            )
        ),

    CONSTRAINT review_sessions_result_check
        CHECK (
            result IS NULL
            OR result IN ('passed', 'partial', 'failed')
        ),

    -- 结论来自模型判断或低置信度时的学生自评，两者必须同时出现或同时为空。
    CONSTRAINT review_sessions_result_source_check
        CHECK (
            result_source IS NULL
            OR result_source IN ('model', 'self_assessment')
        ),

    CONSTRAINT review_sessions_result_pair_check
        CHECK ((result IS NULL) = (result_source IS NULL)),

    CONSTRAINT review_sessions_confidence_check
        CHECK (
            confidence IS NULL
            OR (confidence >= 0 AND confidence <= 1)
        ),

    -- 冻结文档第 16 节：一场复习最多 3 题，0 表示还没有正式出题。
    CONSTRAINT review_sessions_item_count_check
        CHECK (item_count BETWEEN 0 AND 3),

    CONSTRAINT review_sessions_version_check
        CHECK (version >= 1),

    CONSTRAINT review_sessions_updated_at_check
        CHECK (updated_at >= created_at),

    -- 结束时间和软删除时间只能落在会话生命周期内，早于创建时间或晚于本次
    -- 更新时间都说明服务端时间取错，或更新时忘了推进 updated_at。
    CONSTRAINT review_sessions_finished_at_check
        CHECK (
            finished_at IS NULL
            OR finished_at BETWEEN created_at AND updated_at
        ),

    CONSTRAINT review_sessions_deleted_at_check
        CHECK (
            deleted_at IS NULL
            OR deleted_at BETWEEN created_at AND updated_at
        )
);

-- 冻结文档第 13 节：一个学生同时只能有一场未结束的复习，但复习和普通主线
-- 回答可以并行。终态（completed/failed/cancelled）与软删除都不再占用唯一
-- 位置，因此取消之后可以立刻开始下一场。
CREATE UNIQUE INDEX review_sessions_user_open_key
    ON review_sessions (user_id)
    WHERE deleted_at IS NULL
      AND status NOT IN ('completed', 'failed', 'cancelled');

-- 一个会话只能对应一场复习：复习会话题目不与普通会话复用，反过来也不允许
-- 两个复习会话指向同一个 conversation。
CREATE UNIQUE INDEX review_sessions_conversation_key
    ON review_sessions (conversation_id);

-- 按计划查询历史复习场次（同一知识点可能被反复复习）。
CREATE INDEX idx_review_sessions_plan
    ON review_sessions (review_plan_id);


CREATE TABLE review_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    review_session_id UUID NOT NULL,

    ordinal INTEGER NOT NULL,

    difficulty TEXT NOT NULL DEFAULT 'medium',

    status TEXT NOT NULL DEFAULT 'pending_generation',

    question_message_id UUID,

    answer_message_id UUID,

    feedback_message_id UUID,

    question_snapshot TEXT,

    standard_answer TEXT,

    grading_rules JSONB,

    evaluation_result TEXT,

    evaluation_confidence DOUBLE PRECISION,

    evaluation_reason TEXT,

    self_assessment TEXT,

    hint_count INTEGER NOT NULL DEFAULT 0,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT review_items_review_session_id_fkey
        FOREIGN KEY (review_session_id)
        REFERENCES review_sessions(id)
        ON DELETE CASCADE,

    -- 题目、学生答案和公开反馈都是会话消息，这里只保存指针。消息在会话被
    -- 物理删除时才消失（只发生在用户被删除时，此时复习会话也一并级联），
    -- 因此 SET NULL 不会留下悬空引用，只让题目失去消息指针。
    CONSTRAINT review_items_question_message_id_fkey
        FOREIGN KEY (question_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    CONSTRAINT review_items_answer_message_id_fkey
        FOREIGN KEY (answer_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    CONSTRAINT review_items_feedback_message_id_fkey
        FOREIGN KEY (feedback_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    -- 题号从 1 开始，一场复习最多 3 题；同一场复习里题号唯一由下面的唯一
    -- 索引保证。
    CONSTRAINT review_items_ordinal_check
        CHECK (ordinal BETWEEN 1 AND 3),

    CONSTRAINT review_items_difficulty_check
        CHECK (difficulty IN ('basic', 'medium', 'advanced')),

    CONSTRAINT review_items_status_check
        CHECK (
            status IN (
                'pending_generation',
                'awaiting_answer',
                'pending_evaluation',
                'awaiting_self_assessment',
                'completed',
                'retryable_failed',
                'failed'
            )
        ),

    -- 下面的隐藏字段可以落库供评价使用，但绝不能进入学生接口的响应。
    -- 空串没有意义：要么还没有生成，要么必须有内容。
    CONSTRAINT review_items_question_snapshot_check
        CHECK (
            question_snapshot IS NULL
            OR char_length(btrim(question_snapshot)) BETWEEN 1 AND 20000
        ),

    CONSTRAINT review_items_standard_answer_check
        CHECK (
            standard_answer IS NULL
            OR char_length(btrim(standard_answer)) BETWEEN 1 AND 20000
        ),

    CONSTRAINT review_items_grading_rules_check
        CHECK (
            grading_rules IS NULL
            OR jsonb_typeof(grading_rules) = 'object'
        ),

    CONSTRAINT review_items_evaluation_result_check
        CHECK (
            evaluation_result IS NULL
            OR evaluation_result IN ('passed', 'partial', 'failed')
        ),

    CONSTRAINT review_items_evaluation_confidence_check
        CHECK (
            evaluation_confidence IS NULL
            OR (evaluation_confidence >= 0 AND evaluation_confidence <= 1)
        ),

    CONSTRAINT review_items_evaluation_reason_check
        CHECK (
            evaluation_reason IS NULL
            OR char_length(btrim(evaluation_reason)) BETWEEN 1 AND 4000
        ),

    -- 只有在模型对整场结果仍然低置信度时才会写入学生自评，取值与计划级
    -- 自评使用同一套学生可见词汇。
    CONSTRAINT review_items_self_assessment_check
        CHECK (
            self_assessment IS NULL
            OR self_assessment IN ('mastered', 'needs_review')
        ),

    CONSTRAINT review_items_hint_count_check
        CHECK (hint_count >= 0),

    CONSTRAINT review_items_version_check
        CHECK (version >= 1),

    CONSTRAINT review_items_updated_at_check
        CHECK (updated_at >= created_at)
);

-- 冻结文档第 14 节：review_session_id + ordinal 唯一，同一场复习不能出现
-- 两个同号题目。
CREATE UNIQUE INDEX review_items_session_ordinal_key
    ON review_items (review_session_id, ordinal);


-- +goose Down

DROP TABLE review_items;

DROP TABLE review_sessions;

ALTER TABLE conversations
    DROP CONSTRAINT conversations_conversation_type_check;

ALTER TABLE conversations
    DROP COLUMN conversation_type;

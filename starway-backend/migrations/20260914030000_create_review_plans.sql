-- +goose Up

CREATE TABLE review_plans (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    knowledge_point_id UUID NOT NULL,

    stage INTEGER NOT NULL DEFAULT 0,

    status TEXT NOT NULL DEFAULT 'active',

    next_review_at TIMESTAMPTZ NOT NULL,

    snoozed_until TIMESTAMPTZ,

    last_reviewed_at TIMESTAMPTZ,

    created_from_learning_event_id UUID,

    latest_trigger_learning_event_id UUID,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    deleted_at TIMESTAMPTZ,

    CONSTRAINT review_plans_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE,

    -- 知识点是计划的身份之一，物理删除必须先显式迁移计划：RESTRICT 让误删
    -- 当场失败，而不是留下一个指向不明却仍参与到期查询的僵尸计划。目录项
    -- 下线走 status='retired'，不需要物理删除，因此这条限制不影响正常流程。
    CONSTRAINT review_plans_knowledge_point_id_fkey
        FOREIGN KEY (knowledge_point_id)
        REFERENCES knowledge_points(id)
        ON DELETE RESTRICT,

    -- 来源事件只是可追溯证据，不是计划的组成部分：学生删除事件后复习安排
    -- 必须保留，只失去溯源指针，所以是 SET NULL 而不是 CASCADE。
    CONSTRAINT review_plans_created_from_learning_event_id_fkey
        FOREIGN KEY (created_from_learning_event_id)
        REFERENCES learning_events(id)
        ON DELETE SET NULL,

    CONSTRAINT review_plans_latest_trigger_learning_event_id_fkey
        FOREIGN KEY (latest_trigger_learning_event_id)
        REFERENCES learning_events(id)
        ON DELETE SET NULL,

    -- 阶段取值域对应冻结文档第 11 节的 S0～S4。周期如何推进、什么时候把
    -- 同知识点的新负向事件折算成提前复习，是业务规则，数据库不重复实现。
    CONSTRAINT review_plans_stage_check
        CHECK (stage BETWEEN 0 AND 4),

    -- paused 只表示不再主动提醒，阶段和 next_review_at 原样保留，仍然占用
    -- 下面的部分唯一索引位置。
    CONSTRAINT review_plans_status_check
        CHECK (status IN ('active', 'paused')),

    CONSTRAINT review_plans_version_check
        CHECK (version >= 1),

    -- 成功结算时间只能落在计划生命周期内：早于创建时间或晚于本次更新时间
    -- 都说明服务端时间取错，或更新时忘了推进 updated_at。
    CONSTRAINT review_plans_last_reviewed_at_check
        CHECK (
            last_reviewed_at IS NULL
            OR last_reviewed_at BETWEEN created_at AND updated_at
        ),

    -- 延后只写 snoozed_until。这里只挡住早于计划创建的时间（零值或时区写错
    -- 的信号），延后与下一次到期之间的先后由业务层判断。
    CONSTRAINT review_plans_snoozed_until_check
        CHECK (
            snoozed_until IS NULL
            OR snoozed_until >= created_at
        ),

    CONSTRAINT review_plans_deleted_at_check
        CHECK (
            deleted_at IS NULL
            OR deleted_at BETWEEN created_at AND updated_at
        ),

    CONSTRAINT review_plans_updated_at_check
        CHECK (updated_at >= created_at)
);

-- 冻结文档第 27 节不变量 1：一个用户、一个知识点最多一条未删除计划。
-- 暂停计划仍然占用唯一位置（status 不进索引条件）；软删除后重新加入同一
-- 知识点必须插入新行，不复用旧计划。
CREATE UNIQUE INDEX review_plans_user_knowledge_point_live_key
    ON review_plans (user_id, knowledge_point_id)
    WHERE deleted_at IS NULL;

-- 到期查询按 user_id + status 过滤、按 next_review_at 取区间，并稳定排序。
CREATE INDEX idx_review_plans_user_status_next_review
    ON review_plans (
        user_id,
        status,
        next_review_at,
        id
    );

-- 服务知识点删除时的 RESTRICT 检查，以及"某知识点的复习计划"查询。
CREATE INDEX idx_review_plans_knowledge_point
    ON review_plans (knowledge_point_id);


-- +goose Down

DROP TABLE review_plans;

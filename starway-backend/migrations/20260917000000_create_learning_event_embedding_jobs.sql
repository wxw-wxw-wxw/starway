-- +goose Up

-- 学习事件的向量化任务：一条学习事件最多一条任务，任务在写入事件的同一个
-- 事务里入队，真正的向量化调用由后台处理器在事务之外执行。任务保留租约、
-- 重试次数与可用时间，Embedding 服务降级或进程重启都不会丢掉待补齐的事件。
CREATE TABLE learning_event_embedding_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    learning_event_id UUID NOT NULL,

    status TEXT NOT NULL DEFAULT 'pending',

    attempt_count INTEGER NOT NULL DEFAULT 0,

    available_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    lease_token UUID,

    lease_expires_at TIMESTAMPTZ,

    last_error_code VARCHAR(100),

    finished_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT learning_event_embedding_jobs_learning_event_id_fkey
        FOREIGN KEY (learning_event_id)
        REFERENCES learning_events(id)
        ON DELETE CASCADE,

    CONSTRAINT learning_event_embedding_jobs_learning_event_id_key
        UNIQUE (learning_event_id),

    CONSTRAINT learning_event_embedding_jobs_status_check
        CHECK (status IN ('pending', 'processing', 'completed', 'skipped')),

    CONSTRAINT learning_event_embedding_jobs_attempt_count_check
        CHECK (attempt_count >= 0),

    CONSTRAINT learning_event_embedding_jobs_error_code_check
        CHECK (
            last_error_code IS NULL
            OR char_length(btrim(last_error_code)) BETWEEN 1 AND 100
        ),

    CONSTRAINT learning_event_embedding_jobs_state_check
        CHECK (
            (
                status = 'pending'
                AND lease_token IS NULL
                AND lease_expires_at IS NULL
                AND finished_at IS NULL
            )
            OR
            (
                status = 'processing'
                AND attempt_count >= 1
                AND lease_token IS NOT NULL
                AND lease_expires_at IS NOT NULL
                AND finished_at IS NULL
            )
            OR
            (
                status IN ('completed', 'skipped')
                AND lease_token IS NULL
                AND lease_expires_at IS NULL
                AND finished_at IS NOT NULL
            )
        ),

    CONSTRAINT learning_event_embedding_jobs_updated_at_check
        CHECK (updated_at >= created_at)
);

CREATE INDEX idx_learning_event_embedding_jobs_available
    ON learning_event_embedding_jobs (available_at, id)
    WHERE status = 'pending';

CREATE INDEX idx_learning_event_embedding_jobs_expired_lease
    ON learning_event_embedding_jobs (lease_expires_at, id)
    WHERE status = 'processing';


-- +goose Down

DROP TABLE learning_event_embedding_jobs;

-- +goose Up

CREATE TABLE learning_event_extraction_state (
    singleton_key BOOLEAN PRIMARY KEY DEFAULT TRUE,

    scan_after TIMESTAMPTZ NOT NULL,

    CONSTRAINT learning_event_extraction_state_singleton_check
        CHECK (singleton_key)
);

INSERT INTO learning_event_extraction_state (
    singleton_key,
    scan_after
)
VALUES (TRUE, NOW());


CREATE TABLE learning_event_extraction_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    agent_run_id UUID NOT NULL,

    status TEXT NOT NULL DEFAULT 'pending',

    attempt_count INTEGER NOT NULL DEFAULT 0,

    available_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    lease_token UUID,

    lease_expires_at TIMESTAMPTZ,

    last_error_code VARCHAR(100),

    finished_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT learning_event_extraction_jobs_agent_run_id_fkey
        FOREIGN KEY (agent_run_id)
        REFERENCES agent_runs(id)
        ON DELETE CASCADE,

    CONSTRAINT learning_event_extraction_jobs_agent_run_id_key
        UNIQUE (agent_run_id),

    CONSTRAINT learning_event_extraction_jobs_status_check
        CHECK (status IN ('pending', 'processing', 'completed', 'skipped')),

    CONSTRAINT learning_event_extraction_jobs_attempt_count_check
        CHECK (attempt_count >= 0),

    CONSTRAINT learning_event_extraction_jobs_error_code_check
        CHECK (
            last_error_code IS NULL
            OR char_length(btrim(last_error_code)) BETWEEN 1 AND 100
        ),

    CONSTRAINT learning_event_extraction_jobs_state_check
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

    CONSTRAINT learning_event_extraction_jobs_updated_at_check
        CHECK (updated_at >= created_at)
);

CREATE INDEX idx_learning_event_extraction_jobs_available
    ON learning_event_extraction_jobs (available_at, id)
    WHERE status = 'pending';

CREATE INDEX idx_learning_event_extraction_jobs_expired_lease
    ON learning_event_extraction_jobs (lease_expires_at, id)
    WHERE status = 'processing';

CREATE INDEX idx_agent_runs_learning_event_extraction_scan
    ON agent_runs (finished_at, id)
    WHERE status = 'completed';


-- +goose Down

DROP INDEX idx_agent_runs_learning_event_extraction_scan;

DROP TABLE learning_event_extraction_jobs;

DROP TABLE learning_event_extraction_state;

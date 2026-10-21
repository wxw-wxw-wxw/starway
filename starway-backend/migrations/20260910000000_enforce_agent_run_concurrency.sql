-- +goose Up

CREATE UNIQUE INDEX idx_agent_runs_conversation_mode_active_unique
    ON agent_runs (conversation_id, mode)
    WHERE status IN ('pending', 'running');

CREATE UNIQUE INDEX idx_side_threads_conversation_anchor_active_unique
    ON side_threads (conversation_id, anchor_message_id)
    WHERE deleted_at IS NULL;

DROP INDEX idx_agent_runs_retry_of_run_id;

CREATE UNIQUE INDEX idx_agent_runs_retry_parent_unique
    ON agent_runs (retry_of_run_id)
    WHERE retry_of_run_id IS NOT NULL;


-- +goose Down

DROP INDEX idx_agent_runs_retry_parent_unique;

CREATE INDEX idx_agent_runs_retry_of_run_id
    ON agent_runs (retry_of_run_id)
    WHERE retry_of_run_id IS NOT NULL;

DROP INDEX idx_side_threads_conversation_anchor_active_unique;

DROP INDEX idx_agent_runs_conversation_mode_active_unique;

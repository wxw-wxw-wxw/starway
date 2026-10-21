-- +goose Up

CREATE TABLE side_threads (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    conversation_id UUID NOT NULL,

    anchor_message_id UUID NOT NULL,

    next_turn_number BIGINT NOT NULL DEFAULT 1,

    summary_content TEXT,

    summary_through_turn_number BIGINT NOT NULL DEFAULT 0,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    closed_at TIMESTAMPTZ,

    deleted_at TIMESTAMPTZ,

    CONSTRAINT side_threads_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT side_threads_anchor_message_id_fkey
        FOREIGN KEY (anchor_message_id)
        REFERENCES messages(id)
        ON DELETE CASCADE,

    CONSTRAINT side_threads_next_turn_number_check
        CHECK (next_turn_number >= 1),

    CONSTRAINT side_threads_summary_content_check
        CHECK (
            summary_content IS NULL
            OR (
                char_length(btrim(summary_content)) >= 1
                AND char_length(summary_content) <= 20000
            )
        ),

    CONSTRAINT side_threads_summary_through_turn_number_check
        CHECK (
            summary_through_turn_number >= 0
            AND summary_through_turn_number < next_turn_number
        ),

    CONSTRAINT side_threads_version_check
        CHECK (version >= 1),

    CONSTRAINT side_threads_updated_at_check
        CHECK (updated_at >= created_at),

    CONSTRAINT side_threads_closed_at_check
        CHECK (
            closed_at IS NULL
            OR closed_at >= created_at
        ),

    CONSTRAINT side_threads_deleted_at_check
        CHECK (
            deleted_at IS NULL
            OR deleted_at >= created_at
        )
);

CREATE INDEX idx_side_threads_conversation_updated
    ON side_threads (
        conversation_id,
        updated_at DESC,
        id DESC
    )
    WHERE deleted_at IS NULL;

CREATE INDEX idx_side_threads_anchor_created
    ON side_threads (
        anchor_message_id,
        created_at DESC,
        id DESC
    );


CREATE TABLE side_interactions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    side_thread_id UUID NOT NULL,

    turn_number BIGINT NOT NULL,

    question_content TEXT NOT NULL,

    answer_content TEXT NOT NULL DEFAULT '',

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT side_interactions_side_thread_id_fkey
        FOREIGN KEY (side_thread_id)
        REFERENCES side_threads(id)
        ON DELETE CASCADE,

    CONSTRAINT side_interactions_thread_turn_key
        UNIQUE (side_thread_id, turn_number),

    CONSTRAINT side_interactions_turn_number_check
        CHECK (turn_number >= 1),

    CONSTRAINT side_interactions_question_content_check
        CHECK (
            char_length(btrim(question_content)) >= 1
            AND char_length(question_content) <= 5000
        ),

    CONSTRAINT side_interactions_answer_content_check
        CHECK (
            answer_content = ''
            OR (
                char_length(btrim(answer_content)) >= 1
                AND char_length(answer_content) <= 20000
            )
        ),

    CONSTRAINT side_interactions_version_check
        CHECK (version >= 1),

    CONSTRAINT side_interactions_updated_at_check
        CHECK (updated_at >= created_at)
);


ALTER TABLE agent_runs
    ADD COLUMN mode TEXT NOT NULL DEFAULT 'main',

    ADD COLUMN side_interaction_id UUID,

    ADD COLUMN retry_of_run_id UUID,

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
        ),

    ADD CONSTRAINT agent_runs_side_interaction_id_fkey
        FOREIGN KEY (side_interaction_id)
        REFERENCES side_interactions(id)
        ON DELETE CASCADE,

    ADD CONSTRAINT agent_runs_retry_of_run_id_fkey
        FOREIGN KEY (retry_of_run_id)
        REFERENCES agent_runs(id)
        ON DELETE SET NULL,

    ADD CONSTRAINT agent_runs_retry_of_run_id_not_self_check
        CHECK (
            retry_of_run_id IS NULL
            OR retry_of_run_id <> id
        );

CREATE INDEX idx_agent_runs_side_interaction_created
    ON agent_runs (
        side_interaction_id,
        created_at DESC,
        id DESC
    )
    WHERE side_interaction_id IS NOT NULL;

CREATE INDEX idx_agent_runs_retry_of_run_id
    ON agent_runs (retry_of_run_id)
    WHERE retry_of_run_id IS NOT NULL;


-- +goose Down

DROP INDEX idx_agent_runs_retry_of_run_id;

DROP INDEX idx_agent_runs_side_interaction_created;

ALTER TABLE agent_runs
    DROP CONSTRAINT agent_runs_retry_of_run_id_not_self_check,

    DROP CONSTRAINT agent_runs_retry_of_run_id_fkey,

    DROP CONSTRAINT agent_runs_side_interaction_id_fkey,

    DROP CONSTRAINT agent_runs_mode_reference_check,

    DROP CONSTRAINT agent_runs_mode_check,

    DROP COLUMN retry_of_run_id,

    DROP COLUMN side_interaction_id,

    DROP COLUMN mode;

DROP TABLE side_interactions;

DROP TABLE side_threads;
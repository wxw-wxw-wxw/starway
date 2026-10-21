-- +goose Up

CREATE EXTENSION IF NOT EXISTS vector;

ALTER TABLE agent_runs
    ADD COLUMN memory_search_mode TEXT NOT NULL DEFAULT 'off',

    ADD CONSTRAINT agent_runs_memory_search_mode_check
        CHECK (
            memory_search_mode IN ('off', 'auto', 'force')
        );


CREATE TABLE learning_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    subject VARCHAR(100),

    education_stage VARCHAR(100),

    knowledge_point_key VARCHAR(200) NOT NULL,

    knowledge_point_label VARCHAR(200) NOT NULL,

    event_type VARCHAR(50) NOT NULL,

    evidence_direction TEXT NOT NULL,

    evidence_strength TEXT NOT NULL,

    confidence NUMERIC NOT NULL,

    summary TEXT NOT NULL,

    source_type VARCHAR(50) NOT NULL,

    source_id UUID NOT NULL,

    conversation_id UUID,

    source_agent_run_id UUID,

    status TEXT NOT NULL DEFAULT 'active',

    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    resolved_at TIMESTAMPTZ,

    version INTEGER NOT NULL DEFAULT 1,

    embedding vector(1024),

    embedding_model VARCHAR(100),

    embedding_version VARCHAR(100),

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT learning_events_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE,

    CONSTRAINT learning_events_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT learning_events_source_agent_run_id_fkey
        FOREIGN KEY (source_agent_run_id)
        REFERENCES agent_runs(id)
        ON DELETE SET NULL,

    CONSTRAINT learning_events_source_idempotency_key
        UNIQUE (
            user_id,
            source_type,
            source_id,
            event_type,
            knowledge_point_key
        ),

    CONSTRAINT learning_events_subject_length_check
        CHECK (
            subject IS NULL
            OR char_length(btrim(subject)) BETWEEN 1 AND 100
        ),

    CONSTRAINT learning_events_education_stage_length_check
        CHECK (
            education_stage IS NULL
            OR char_length(btrim(education_stage)) BETWEEN 1 AND 100
        ),

    CONSTRAINT learning_events_knowledge_point_key_length_check
        CHECK (
            char_length(btrim(knowledge_point_key)) BETWEEN 1 AND 200
        ),

    CONSTRAINT learning_events_knowledge_point_label_length_check
        CHECK (
            char_length(btrim(knowledge_point_label)) BETWEEN 1 AND 200
        ),

    CONSTRAINT learning_events_event_type_length_check
        CHECK (
            char_length(btrim(event_type)) BETWEEN 1 AND 50
        ),

    CONSTRAINT learning_events_evidence_direction_check
        CHECK (
            evidence_direction IN ('positive', 'neutral', 'negative')
        ),

    CONSTRAINT learning_events_evidence_strength_check
        CHECK (
            evidence_strength IN ('low', 'medium', 'high')
        ),

    CONSTRAINT learning_events_confidence_check
        CHECK (confidence BETWEEN 0 AND 1),

    CONSTRAINT learning_events_summary_length_check
        CHECK (
            char_length(btrim(summary)) BETWEEN 1 AND 4000
        ),

    CONSTRAINT learning_events_source_type_length_check
        CHECK (
            char_length(btrim(source_type)) BETWEEN 1 AND 50
        ),

    CONSTRAINT learning_events_status_check
        CHECK (
            status IN (
                'active',
                'resolved_by_user',
                'hidden',
                'disputed',
                'superseded'
            )
        ),

    CONSTRAINT learning_events_resolved_at_check
        CHECK (
            resolved_at IS NULL
            OR resolved_at BETWEEN created_at AND updated_at
        ),

    CONSTRAINT learning_events_version_check
        CHECK (version >= 1),

    CONSTRAINT learning_events_embedding_metadata_check
        CHECK (
            (
                embedding IS NULL
                AND embedding_model IS NULL
                AND embedding_version IS NULL
            )
            OR
            (
                embedding IS NOT NULL
                AND embedding_model IS NOT NULL
                AND embedding_version IS NOT NULL
                AND char_length(btrim(embedding_model)) BETWEEN 1 AND 100
                AND char_length(btrim(embedding_version)) BETWEEN 1 AND 100
            )
        ),

    CONSTRAINT learning_events_updated_at_check
        CHECK (updated_at >= created_at)
);

CREATE INDEX idx_learning_events_user_status_occurred
    ON learning_events (
        user_id,
        status,
        occurred_at DESC,
        id DESC
    );

CREATE INDEX idx_learning_events_user_subject_stage_occurred
    ON learning_events (
        user_id,
        subject,
        education_stage,
        occurred_at DESC,
        id DESC
    );

CREATE INDEX idx_learning_events_user_knowledge_status_occurred
    ON learning_events (
        user_id,
        knowledge_point_key,
        status,
        occurred_at DESC,
        id DESC
    );

CREATE INDEX idx_learning_events_embedding_hnsw
    ON learning_events
    USING hnsw (embedding vector_cosine_ops)
    WHERE embedding IS NOT NULL;


-- +goose Down

DROP TABLE learning_events;

ALTER TABLE agent_runs
    DROP COLUMN memory_search_mode;

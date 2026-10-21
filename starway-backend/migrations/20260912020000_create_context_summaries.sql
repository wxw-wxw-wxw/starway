-- +goose Up

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM side_threads
        WHERE summary_content IS NOT NULL
          AND char_length(btrim(summary_content)) > 0
          AND summary_through_turn_number < 1
    ) THEN
        RAISE EXCEPTION
            'cannot migrate a side-thread summary without a covered turn boundary';
    END IF;
END;
$$;
-- +goose StatementEnd

CREATE TABLE context_summaries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    scope_type TEXT NOT NULL,

    conversation_id UUID,

    side_thread_id UUID,

    summary_type TEXT NOT NULL,

    start_position BIGINT NOT NULL,

    end_position BIGINT NOT NULL,

    content TEXT NOT NULL,

    source_token_count INTEGER NOT NULL DEFAULT 0,

    summary_token_count INTEGER NOT NULL DEFAULT 0,

    embedding vector(1024),

    embedding_model VARCHAR(100),

    embedding_version VARCHAR(100),

    coverage_version BIGINT NOT NULL DEFAULT 1,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT context_summaries_scope_type_check
        CHECK (scope_type IN ('main', 'side')),

    CONSTRAINT context_summaries_scope_reference_check
        CHECK (
            (scope_type = 'main' AND conversation_id IS NOT NULL AND side_thread_id IS NULL)
            OR
            (scope_type = 'side' AND conversation_id IS NULL AND side_thread_id IS NOT NULL)
        ),

    CONSTRAINT context_summaries_summary_type_check
        CHECK (summary_type IN ('overview', 'segment')),

    CONSTRAINT context_summaries_position_check
        CHECK (start_position >= 1 AND end_position >= start_position),

    CONSTRAINT context_summaries_content_check
        CHECK (char_length(btrim(content)) BETWEEN 1 AND 20000),

    CONSTRAINT context_summaries_source_token_count_check
        CHECK (source_token_count >= 0),

    CONSTRAINT context_summaries_summary_token_count_check
        CHECK (summary_token_count >= 0),

    CONSTRAINT context_summaries_coverage_version_check
        CHECK (coverage_version >= 1),

    CONSTRAINT context_summaries_version_check
        CHECK (version >= 1),

    CONSTRAINT context_summaries_embedding_metadata_check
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

    CONSTRAINT context_summaries_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT context_summaries_side_thread_id_fkey
        FOREIGN KEY (side_thread_id)
        REFERENCES side_threads(id)
        ON DELETE CASCADE,

    CONSTRAINT context_summaries_updated_at_check
        CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX idx_context_summaries_main_overview
    ON context_summaries (conversation_id)
    WHERE scope_type = 'main'
      AND summary_type = 'overview';

CREATE UNIQUE INDEX idx_context_summaries_side_overview
    ON context_summaries (side_thread_id)
    WHERE scope_type = 'side'
      AND summary_type = 'overview';

CREATE UNIQUE INDEX idx_context_summaries_main_segment_range
    ON context_summaries (conversation_id, start_position, end_position)
    WHERE scope_type = 'main'
      AND summary_type = 'segment';

CREATE UNIQUE INDEX idx_context_summaries_side_segment_range
    ON context_summaries (side_thread_id, start_position, end_position)
    WHERE scope_type = 'side'
      AND summary_type = 'segment';

CREATE INDEX idx_context_summaries_embedding_hnsw
    ON context_summaries
    USING hnsw (embedding vector_cosine_ops)
    WHERE embedding IS NOT NULL;

-- 旁路线程的旧摘要保留在 side_threads 中供现有代码继续读写；此处仅进行可重复的前向兼容回填。
-- G7_COMPAT_BACKFILL_BEGIN
INSERT INTO context_summaries (
    scope_type,
    side_thread_id,
    summary_type,
    start_position,
    end_position,
    content,
    source_token_count,
    summary_token_count,
    coverage_version,
    version,
    created_at,
    updated_at
)
SELECT
    'side',
    side_threads.id,
    'overview',
    1,
    side_threads.summary_through_turn_number,
    side_threads.summary_content,
    0,
    0,
    1,
    1,
    side_threads.created_at,
    side_threads.updated_at
FROM side_threads
WHERE side_threads.summary_content IS NOT NULL
  AND char_length(btrim(side_threads.summary_content)) > 0
  AND side_threads.summary_through_turn_number >= 1
ON CONFLICT DO NOTHING;
-- G7_COMPAT_BACKFILL_END


-- +goose Down

DROP TABLE context_summaries;

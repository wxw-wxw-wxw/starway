-- +goose Up

CREATE TABLE conversations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    title VARCHAR(200),

    subject VARCHAR(100),

    education_stage VARCHAR(100),

    next_message_sequence BIGINT NOT NULL DEFAULT 1,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    deleted_at TIMESTAMPTZ,

    CONSTRAINT conversations_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT conversations_title_length_check
        CHECK (
            title IS NULL
            OR char_length(btrim(title)) BETWEEN 1 AND 200
        ),

    CONSTRAINT conversations_subject_length_check
        CHECK (
            subject IS NULL
            OR char_length(btrim(subject)) BETWEEN 1 AND 100
        ),

    CONSTRAINT conversations_education_stage_length_check
        CHECK (
            education_stage IS NULL
            OR char_length(btrim(education_stage)) BETWEEN 1 AND 100
        ),

    CONSTRAINT conversations_next_message_sequence_check
        CHECK (next_message_sequence >= 1),

    CONSTRAINT conversations_version_check
        CHECK (version >= 1),

    CONSTRAINT conversations_updated_at_check
        CHECK (updated_at >= created_at),

    CONSTRAINT conversations_deleted_at_check
        CHECK (
            deleted_at IS NULL
            OR deleted_at >= created_at
        )
);

CREATE INDEX idx_conversations_user_active_updated
    ON conversations (
        user_id,
        updated_at DESC,
        id DESC
    )
    WHERE deleted_at IS NULL;


CREATE TABLE messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    conversation_id UUID NOT NULL,

    sequence_number BIGINT NOT NULL,

    role TEXT NOT NULL,

    content TEXT NOT NULL DEFAULT '',

    status TEXT NOT NULL,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT messages_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT messages_conversation_sequence_key
        UNIQUE (conversation_id, sequence_number),

    CONSTRAINT messages_sequence_number_check
        CHECK (sequence_number >= 1),

    CONSTRAINT messages_role_check
        CHECK (role IN ('user', 'assistant')),

    CONSTRAINT messages_status_check
        CHECK (status IN ('pending', 'completed', 'failed')),

    CONSTRAINT messages_content_length_check
        CHECK (char_length(content) <= 100000),

    CONSTRAINT messages_role_status_content_check
        CHECK (
            (
                role = 'user'
                AND status = 'completed'
                AND char_length(btrim(content)) BETWEEN 1 AND 100000
            )
            OR
            (
                role = 'assistant'
                AND status = 'pending'
                AND content = ''
            )
            OR
            (
                role = 'assistant'
                AND status = 'completed'
                AND char_length(btrim(content)) BETWEEN 1 AND 100000
            )
            OR
            (
                role = 'assistant'
                AND status = 'failed'
            )
        ),

    CONSTRAINT messages_version_check
        CHECK (version >= 1),

    CONSTRAINT messages_updated_at_check
        CHECK (updated_at >= created_at)
);

CREATE INDEX idx_messages_conversation_sequence
    ON messages (
        conversation_id,
        sequence_number DESC,
        id DESC
    );


CREATE TABLE agent_runs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    conversation_id UUID NOT NULL,

    user_message_id UUID,

    assistant_message_id UUID,

    request_id VARCHAR(100) NOT NULL,

    status TEXT NOT NULL DEFAULT 'pending',

    started_at TIMESTAMPTZ,

    finished_at TIMESTAMPTZ,

    error_code VARCHAR(100),

    error_message TEXT,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT agent_runs_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT agent_runs_user_message_id_fkey
        FOREIGN KEY (user_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    CONSTRAINT agent_runs_assistant_message_id_fkey
        FOREIGN KEY (assistant_message_id)
        REFERENCES messages(id)
        ON DELETE SET NULL,

    CONSTRAINT agent_runs_request_id_key
        UNIQUE (request_id),

    CONSTRAINT agent_runs_request_id_length_check
        CHECK (
            char_length(btrim(request_id)) BETWEEN 1 AND 100
        ),

    CONSTRAINT agent_runs_status_check
        CHECK (
            status IN (
                'pending',
                'running',
                'completed',
                'failed',
                'cancelled'
            )
        ),

    CONSTRAINT agent_runs_message_ids_check
        CHECK (
            user_message_id IS NULL
            OR assistant_message_id IS NULL
            OR user_message_id <> assistant_message_id
        ),

    CONSTRAINT agent_runs_error_code_length_check
        CHECK (
            error_code IS NULL
            OR char_length(btrim(error_code)) BETWEEN 1 AND 100
        ),

    CONSTRAINT agent_runs_error_message_length_check
        CHECK (
            error_message IS NULL
            OR char_length(btrim(error_message)) BETWEEN 1 AND 2000
        ),

    CONSTRAINT agent_runs_version_check
        CHECK (version >= 1),

    CONSTRAINT agent_runs_updated_at_check
        CHECK (updated_at >= created_at),

    CONSTRAINT agent_runs_finished_at_check
        CHECK (
            finished_at IS NULL
            OR finished_at >= COALESCE(started_at, created_at)
        ),

    CONSTRAINT agent_runs_state_check
        CHECK (
            (
                status = 'pending'
                AND started_at IS NULL
                AND finished_at IS NULL
                AND error_code IS NULL
                AND error_message IS NULL
            )
            OR
            (
                status = 'running'
                AND started_at IS NOT NULL
                AND finished_at IS NULL
                AND error_code IS NULL
                AND error_message IS NULL
            )
            OR
            (
                status = 'completed'
                AND started_at IS NOT NULL
                AND finished_at IS NOT NULL
                AND error_code IS NULL
                AND error_message IS NULL
            )
            OR
            (
                status = 'failed'
                AND started_at IS NOT NULL
                AND finished_at IS NOT NULL
                AND error_code IS NOT NULL
                AND error_message IS NOT NULL
            )
            OR
            (
                status = 'cancelled'
                AND finished_at IS NOT NULL
                AND error_code IS NULL
                AND error_message IS NULL
            )
        )
);

CREATE UNIQUE INDEX idx_agent_runs_user_message_unique
    ON agent_runs (user_message_id)
    WHERE user_message_id IS NOT NULL;

CREATE UNIQUE INDEX idx_agent_runs_assistant_message_unique
    ON agent_runs (assistant_message_id)
    WHERE assistant_message_id IS NOT NULL;

CREATE INDEX idx_agent_runs_conversation_created
    ON agent_runs (
        conversation_id,
        created_at DESC,
        id DESC
    );

CREATE INDEX idx_agent_runs_active_status
    ON agent_runs (
        status,
        created_at,
        id
    )
    WHERE status IN ('pending', 'running');


-- +goose Down

DROP TABLE agent_runs;

DROP TABLE messages;

DROP TABLE conversations;
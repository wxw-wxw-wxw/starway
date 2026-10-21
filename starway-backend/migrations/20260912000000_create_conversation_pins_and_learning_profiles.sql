-- +goose Up

CREATE TABLE conversation_pins (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    conversation_id UUID NOT NULL,

    message_id UUID NOT NULL,

    message_version INTEGER NOT NULL,

    version INTEGER NOT NULL DEFAULT 1,

    drift_count INTEGER NOT NULL DEFAULT 0,

    last_drift_notice_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT conversation_pins_conversation_id_key
        UNIQUE (conversation_id),

    CONSTRAINT conversation_pins_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT conversation_pins_message_id_fkey
        FOREIGN KEY (message_id)
        REFERENCES messages(id)
        ON DELETE CASCADE,

    CONSTRAINT conversation_pins_message_version_check
        CHECK (message_version >= 1),

    CONSTRAINT conversation_pins_version_check
        CHECK (version >= 1),

    CONSTRAINT conversation_pins_drift_count_check
        CHECK (drift_count >= 0),

    CONSTRAINT conversation_pins_updated_at_check
        CHECK (updated_at >= created_at),

    CONSTRAINT conversation_pins_last_drift_notice_at_check
        CHECK (
            last_drift_notice_at IS NULL
            OR last_drift_notice_at BETWEEN created_at AND updated_at
        )
);

CREATE INDEX idx_conversation_pins_message
    ON conversation_pins (message_id);


CREATE TABLE user_learning_profiles (
    user_id UUID PRIMARY KEY,

    education_stage VARCHAR(50),

    grade_level VARCHAR(50),

    primary_subject VARCHAR(100),

    learning_goal TEXT,

    detail_level TEXT NOT NULL DEFAULT 'standard',

    guidance_mode TEXT NOT NULL DEFAULT 'hint_first',

    prefer_examples BOOLEAN NOT NULL DEFAULT FALSE,

    prefer_formulas BOOLEAN NOT NULL DEFAULT FALSE,

    prefer_visuals BOOLEAN NOT NULL DEFAULT FALSE,

    proactive_correction BOOLEAN NOT NULL DEFAULT FALSE,

    review_reminders BOOLEAN NOT NULL DEFAULT FALSE,

    personalization_enabled BOOLEAN NOT NULL DEFAULT TRUE,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT user_learning_profiles_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE,

    CONSTRAINT user_learning_profiles_education_stage_check
        CHECK (
            education_stage IS NULL
            OR char_length(btrim(education_stage)) BETWEEN 1 AND 50
        ),

    CONSTRAINT user_learning_profiles_grade_level_check
        CHECK (
            grade_level IS NULL
            OR char_length(btrim(grade_level)) BETWEEN 1 AND 50
        ),

    CONSTRAINT user_learning_profiles_primary_subject_check
        CHECK (
            primary_subject IS NULL
            OR char_length(btrim(primary_subject)) BETWEEN 1 AND 100
        ),

    CONSTRAINT user_learning_profiles_learning_goal_check
        CHECK (
            learning_goal IS NULL
            OR char_length(btrim(learning_goal)) BETWEEN 1 AND 1000
        ),

    CONSTRAINT user_learning_profiles_detail_level_check
        CHECK (detail_level IN ('concise', 'standard', 'detailed')),

    CONSTRAINT user_learning_profiles_guidance_mode_check
        CHECK (guidance_mode IN ('hint_first', 'direct')),

    CONSTRAINT user_learning_profiles_version_check
        CHECK (version >= 1),

    CONSTRAINT user_learning_profiles_updated_at_check
        CHECK (updated_at >= created_at)
);


-- +goose Down

DROP TABLE user_learning_profiles;

DROP TABLE conversation_pins;

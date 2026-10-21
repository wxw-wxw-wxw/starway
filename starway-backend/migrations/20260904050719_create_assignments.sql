-- +goose Up

CREATE TABLE assignments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    course_id UUID NOT NULL,

    creator_id UUID NOT NULL,

    title VARCHAR(120) NOT NULL,

    description TEXT,

    status TEXT NOT NULL DEFAULT 'draft',

    due_at TIMESTAMPTZ,

    max_score NUMERIC(8, 2),

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT assignments_course_id_fkey
        FOREIGN KEY (course_id)
        REFERENCES courses(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignments_creator_id_fkey
        FOREIGN KEY (creator_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignments_title_length_check
        CHECK (char_length(btrim(title)) BETWEEN 1 AND 120),

    CONSTRAINT assignments_status_check
        CHECK (status IN ('draft', 'published', 'closed')),

    CONSTRAINT assignments_max_score_check
        CHECK (
            max_score IS NULL
            OR (
                max_score > 0
                AND max_score <= 999999.99
            )
        ),

    CONSTRAINT assignments_version_check
        CHECK (version >= 1)
);

CREATE INDEX idx_assignments_course_id_status
    ON assignments (course_id, status);

CREATE INDEX idx_assignments_creator_id
    ON assignments (creator_id);


-- +goose Down

DROP TABLE assignments;
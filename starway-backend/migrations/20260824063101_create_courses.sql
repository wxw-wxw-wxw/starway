-- +goose Up

CREATE TABLE courses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    teacher_id UUID NOT NULL,

    title VARCHAR(120) NOT NULL,

    description TEXT,

    status TEXT NOT NULL DEFAULT 'draft',

    capacity INTEGER,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT courses_teacher_id_fkey
        FOREIGN KEY (teacher_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT courses_title_length_check
        CHECK (char_length(btrim(title)) BETWEEN 1 AND 120),

    CONSTRAINT courses_status_check
        CHECK (status IN ('draft', 'published', 'archived')),

    CONSTRAINT courses_capacity_check
        CHECK (capacity IS NULL OR capacity > 0)
);

CREATE INDEX idx_courses_teacher_id
    ON courses (teacher_id);

CREATE INDEX idx_courses_status
    ON courses (status);


-- +goose Down

DROP TABLE courses;
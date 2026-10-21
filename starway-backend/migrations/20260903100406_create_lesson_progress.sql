-- +goose Up

CREATE TABLE lesson_progress (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    lesson_id UUID NOT NULL,

    student_id UUID NOT NULL,

    progress_seconds INTEGER NOT NULL DEFAULT 0,

    completed_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT lesson_progress_lesson_id_fkey
        FOREIGN KEY (lesson_id)
        REFERENCES lessons(id)
        ON DELETE CASCADE,

    CONSTRAINT lesson_progress_student_id_fkey
        FOREIGN KEY (student_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT lesson_progress_lesson_student_key
        UNIQUE (lesson_id, student_id),

    CONSTRAINT lesson_progress_seconds_check
        CHECK (progress_seconds >= 0)
);

CREATE INDEX idx_lesson_progress_student_id
    ON lesson_progress (student_id);


-- +goose Down

DROP TABLE lesson_progress;
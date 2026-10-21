-- +goose Up

CREATE TABLE course_enrollments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    course_id UUID NOT NULL,

    student_id UUID NOT NULL,

    status TEXT NOT NULL DEFAULT 'active',

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT course_enrollments_course_id_fkey
        FOREIGN KEY (course_id)
        REFERENCES courses(id)
        ON DELETE CASCADE,

    CONSTRAINT course_enrollments_student_id_fkey
        FOREIGN KEY (student_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT course_enrollments_course_student_key
        UNIQUE (course_id, student_id),

    CONSTRAINT course_enrollments_status_check
        CHECK (status IN ('active', 'withdrawn'))
);

CREATE INDEX idx_course_enrollments_student_id
    ON course_enrollments (student_id);

CREATE INDEX idx_course_enrollments_active_course_id
    ON course_enrollments (course_id)
    WHERE status = 'active';


-- +goose Down

DROP TABLE course_enrollments;
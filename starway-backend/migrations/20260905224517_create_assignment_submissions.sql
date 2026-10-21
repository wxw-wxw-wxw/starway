-- +goose Up

CREATE TABLE assignment_submissions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    assignment_id UUID NOT NULL,

    student_id UUID NOT NULL,

    latest_attempt_number INTEGER NOT NULL DEFAULT 1,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT assignment_submissions_assignment_id_fkey
        FOREIGN KEY (assignment_id)
        REFERENCES assignments(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignment_submissions_student_id_fkey
        FOREIGN KEY (student_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignment_submissions_assignment_student_key
        UNIQUE (assignment_id, student_id),

    CONSTRAINT assignment_submissions_latest_attempt_number_check
        CHECK (latest_attempt_number >= 1),

    CONSTRAINT assignment_submissions_version_check
        CHECK (version >= 1)
);

CREATE INDEX idx_assignment_submissions_assignment_updated
    ON assignment_submissions (
        assignment_id,
        updated_at DESC,
        id DESC
    );

CREATE INDEX idx_assignment_submissions_student_updated
    ON assignment_submissions (
        student_id,
        updated_at DESC,
        id DESC
    );

CREATE TABLE assignment_submission_attempts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    submission_id UUID NOT NULL,

    attempt_number INTEGER NOT NULL,

    content TEXT,

    status TEXT NOT NULL DEFAULT 'submitted',

    submitted_at TIMESTAMPTZ NOT NULL,

    score NUMERIC(8, 2),

    feedback TEXT,

    graded_by UUID,

    graded_at TIMESTAMPTZ,

    grade_published_at TIMESTAMPTZ,

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT assignment_submission_attempts_submission_id_fkey
        FOREIGN KEY (submission_id)
        REFERENCES assignment_submissions(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignment_submission_attempts_graded_by_fkey
        FOREIGN KEY (graded_by)
        REFERENCES users(id)
        ON DELETE SET NULL,

    CONSTRAINT assignment_submission_attempts_submission_number_key
        UNIQUE (submission_id, attempt_number),

    CONSTRAINT assignment_submission_attempts_attempt_number_check
        CHECK (attempt_number >= 1),

    CONSTRAINT assignment_submission_attempts_content_length_check
        CHECK (
            content IS NULL
            OR char_length(btrim(content)) BETWEEN 1 AND 100000
        ),

    CONSTRAINT assignment_submission_attempts_status_check
        CHECK (status IN ('submitted', 'graded')),

    CONSTRAINT assignment_submission_attempts_score_check
        CHECK (
            score IS NULL
            OR (
                score >= 0
                AND score <= 999999.99
            )
        ),

    CONSTRAINT assignment_submission_attempts_feedback_length_check
        CHECK (
            feedback IS NULL
            OR char_length(btrim(feedback)) BETWEEN 1 AND 10000
        ),

    CONSTRAINT assignment_submission_attempts_version_check
        CHECK (version >= 1),

    CONSTRAINT assignment_submission_attempts_grading_state_check
        CHECK (
            (
                status = 'submitted'
                AND score IS NULL
                AND feedback IS NULL
                AND graded_by IS NULL
                AND graded_at IS NULL
                AND grade_published_at IS NULL
            )
            OR
            (
                status = 'graded'
                AND graded_at IS NOT NULL
                AND (
                    score IS NOT NULL
                    OR feedback IS NOT NULL
                )
            )
        ),

    CONSTRAINT assignment_submission_attempts_grade_publication_check
        CHECK (
            grade_published_at IS NULL
            OR (
                status = 'graded'
                AND graded_at IS NOT NULL
                AND grade_published_at >= graded_at
            )
        )
);

CREATE INDEX idx_assignment_submission_attempts_submission_number
    ON assignment_submission_attempts (
        submission_id,
        attempt_number DESC,
        id DESC
    );

CREATE INDEX idx_assignment_submission_attempts_unpublished_graded
    ON assignment_submission_attempts (submission_id)
    WHERE status = 'graded'
        AND grade_published_at IS NULL;

CREATE TABLE submission_attachments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    attempt_id UUID NOT NULL,

    original_filename VARCHAR(255) NOT NULL,

    object_key VARCHAR(512) NOT NULL,

    content_type VARCHAR(255) NOT NULL,

    size_bytes BIGINT NOT NULL,

    sha256 VARCHAR(64) NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT submission_attachments_attempt_id_fkey
        FOREIGN KEY (attempt_id)
        REFERENCES assignment_submission_attempts(id)
        ON DELETE CASCADE,

    CONSTRAINT submission_attachments_object_key_key
        UNIQUE (object_key),

    CONSTRAINT submission_attachments_original_filename_check
        CHECK (char_length(btrim(original_filename)) BETWEEN 1 AND 255),

    CONSTRAINT submission_attachments_object_key_check
        CHECK (char_length(btrim(object_key)) BETWEEN 1 AND 512),

    CONSTRAINT submission_attachments_content_type_check
        CHECK (char_length(btrim(content_type)) BETWEEN 1 AND 255),

    CONSTRAINT submission_attachments_size_bytes_check
        CHECK (size_bytes BETWEEN 1 AND 20971520),

    CONSTRAINT submission_attachments_sha256_check
        CHECK (sha256 ~ '^[0-9a-f]{64}$')
);

CREATE INDEX idx_submission_attachments_attempt_created
    ON submission_attachments (
        attempt_id,
        created_at,
        id
    );


-- +goose Down

DROP TABLE submission_attachments;

DROP TABLE assignment_submission_attempts;

DROP TABLE assignment_submissions;

-- +goose Up

CREATE TABLE lessons (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    course_id UUID NOT NULL,

    title VARCHAR(120) NOT NULL,

    description TEXT,

    video_url TEXT,

    position INTEGER NOT NULL,

    duration_seconds INTEGER,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT lessons_course_id_fkey
        FOREIGN KEY (course_id)
        REFERENCES courses(id)
        ON DELETE CASCADE,

    CONSTRAINT lessons_title_length_check
        CHECK (char_length(btrim(title)) BETWEEN 1 AND 120),

    CONSTRAINT lessons_video_url_not_blank_check
        CHECK (
            video_url IS NULL
            OR char_length(btrim(video_url)) > 0
        ),

    CONSTRAINT lessons_position_check
        CHECK (position > 0),

    CONSTRAINT lessons_duration_seconds_check
        CHECK (
            duration_seconds IS NULL
            OR duration_seconds > 0
        ),

    CONSTRAINT lessons_course_id_position_key
        UNIQUE (course_id, position)
);


-- +goose Down

DROP TABLE lessons;
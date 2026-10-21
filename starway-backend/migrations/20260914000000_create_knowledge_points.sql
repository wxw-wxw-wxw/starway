-- +goose Up

CREATE TABLE knowledge_points (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    subject TEXT NOT NULL,

    education_stage TEXT NOT NULL,

    canonical_key VARCHAR(200) NOT NULL,

    display_name VARCHAR(200) NOT NULL,

    origin TEXT NOT NULL DEFAULT 'catalog',

    status TEXT NOT NULL DEFAULT 'canonical',

    version INTEGER NOT NULL DEFAULT 1,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT knowledge_points_subject_check
        CHECK (subject IN ('math', 'physics')),

    CONSTRAINT knowledge_points_education_stage_check
        CHECK (education_stage IN ('primary', 'middle', 'high')),

    CONSTRAINT knowledge_points_canonical_key_check
        CHECK (
            char_length(btrim(canonical_key)) BETWEEN 1 AND 200
        ),

    CONSTRAINT knowledge_points_display_name_check
        CHECK (
            char_length(btrim(display_name)) BETWEEN 1 AND 200
        ),

    -- origin 与 status 的取值域由同一条约束定义，避免两条约束同时命中时
    -- PostgreSQL 报告哪一条不确定，调用方无法据约束名定位问题。
    CONSTRAINT knowledge_points_origin_status_check
        CHECK (
            (
                origin = 'catalog'
                AND status IN ('canonical', 'retired')
            )
            OR
            (
                origin = 'provisional'
                AND status = 'provisional'
            )
        ),

    CONSTRAINT knowledge_points_version_check
        CHECK (version >= 1),

    CONSTRAINT knowledge_points_updated_at_check
        CHECK (updated_at >= created_at),

    CONSTRAINT knowledge_points_scope_key_key
        UNIQUE (subject, education_stage, canonical_key),

    CONSTRAINT knowledge_points_id_scope_key
        UNIQUE (id, subject, education_stage)
);


CREATE TABLE knowledge_point_aliases (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    knowledge_point_id UUID NOT NULL,

    subject TEXT NOT NULL,

    education_stage TEXT NOT NULL,

    normalized_alias VARCHAR(200) NOT NULL,

    display_alias VARCHAR(200) NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT knowledge_point_aliases_point_fkey
        FOREIGN KEY (
            knowledge_point_id,
            subject,
            education_stage
        )
        REFERENCES knowledge_points (
            id,
            subject,
            education_stage
        )
        ON DELETE CASCADE,

    -- 别名的 subject 与 education_stage 必须与所属知识点完全一致，组合外键
    -- 已经蕴含两者的取值域，因此不再重复声明单列检查约束。
    CONSTRAINT knowledge_point_aliases_normalized_alias_check
        CHECK (
            char_length(btrim(normalized_alias)) BETWEEN 1 AND 200
        ),

    CONSTRAINT knowledge_point_aliases_display_alias_check
        CHECK (
            char_length(btrim(display_alias)) BETWEEN 1 AND 200
        ),

    CONSTRAINT knowledge_point_aliases_scope_alias_key
        UNIQUE (subject, education_stage, normalized_alias)
);

CREATE INDEX idx_knowledge_point_aliases_point
    ON knowledge_point_aliases (knowledge_point_id);


-- +goose Down

DROP TABLE knowledge_point_aliases;

DROP TABLE knowledge_points;

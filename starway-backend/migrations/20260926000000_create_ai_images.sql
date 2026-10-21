-- +goose Up

-- AI 图片输入的持久化结构，四张表各表达一件事：
-- 1) ai_images 是用户拥有的原图事实（文件元数据、生命周期状态与清理租约）；
-- 2) message_images 是用户消息与图片的有序引用关系；
-- 3) message_vision_analyses 是按“消息 + 源指纹”复用的视觉分析结果；
-- 4) image_clarifications 是图片视觉澄清问答，同一会话最多一条待处理。
-- 原图对象物理删除后 ai_images 只留墓碑（status = 'deleted'、object_key 可清空），
-- 消息历史、文件展示元数据、分析结果与上传幂等键都继续保留。

CREATE TABLE ai_images (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    upload_request_id VARCHAR(100) NOT NULL,

    object_key VARCHAR(512),

    original_filename VARCHAR(255) NOT NULL,

    mime_type VARCHAR(100) NOT NULL,

    size_bytes BIGINT NOT NULL,

    width INTEGER NOT NULL,

    height INTEGER NOT NULL,

    sha256 BYTEA NOT NULL,

    status TEXT NOT NULL DEFAULT 'ready',

    last_effective_bound_at TIMESTAMPTZ,

    expires_at TIMESTAMPTZ NOT NULL,

    delete_after TIMESTAMPTZ,

    delete_reason VARCHAR(100),

    cleanup_attempt_count INTEGER NOT NULL DEFAULT 0,

    cleanup_lease_until TIMESTAMPTZ,

    next_cleanup_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    deleted_at TIMESTAMPTZ,

    version INTEGER NOT NULL DEFAULT 1,

    -- 删除用户行会让对象清理依据一起消失，因此必须显式 RESTRICT。
    CONSTRAINT ai_images_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE RESTRICT,

    -- 同一用户的上传请求编号是幂等键；图片进入墓碑后仍然保留，防止重放再建行。
    CONSTRAINT ai_images_user_id_upload_request_id_key
        UNIQUE (user_id, upload_request_id),

    CONSTRAINT ai_images_upload_request_id_check
        CHECK (char_length(btrim(upload_request_id)) BETWEEN 1 AND 100),

    -- 非 deleted 状态必须携带对象键（见状态约束），墓碑允许清空；
    -- 非空对象键的全局唯一由下方部分唯一索引保证。
    CONSTRAINT ai_images_object_key_check
        CHECK (
            object_key IS NULL
            OR char_length(btrim(object_key)) BETWEEN 1 AND 512
        ),

    CONSTRAINT ai_images_original_filename_check
        CHECK (char_length(btrim(original_filename)) BETWEEN 1 AND 255),

    CONSTRAINT ai_images_mime_type_check
        CHECK (mime_type IN ('image/jpeg', 'image/png', 'image/webp')),

    CONSTRAINT ai_images_size_bytes_check
        CHECK (size_bytes BETWEEN 1 AND 10485760),

    CONSTRAINT ai_images_width_check
        CHECK (width BETWEEN 1 AND 4096),

    CONSTRAINT ai_images_height_check
        CHECK (height BETWEEN 1 AND 4096),

    -- 4096 * 4096 已经超过 1600 万，所以像素上限必须独立约束；乘法先转
    -- bigint，即使以后放宽宽高上限也不会整数溢出。
    CONSTRAINT ai_images_pixel_count_check
        CHECK (width::bigint * height::bigint <= 16000000),

    -- 摘要必须是原始 32 字节，不接受十六进制文本冒充。
    CONSTRAINT ai_images_sha256_check
        CHECK (octet_length(sha256) = 32),

    CONSTRAINT ai_images_status_check
        CHECK (status IN ('ready', 'delete_pending', 'deleting', 'deleted')),

    CONSTRAINT ai_images_cleanup_attempt_count_check
        CHECK (cleanup_attempt_count >= 0),

    CONSTRAINT ai_images_delete_reason_check
        CHECK (
            delete_reason IS NULL
            OR char_length(btrim(delete_reason)) BETWEEN 1 AND 100
        ),

    CONSTRAINT ai_images_version_check
        CHECK (version >= 1),

    CONSTRAINT ai_images_expires_at_check
        CHECK (expires_at > created_at),

    CONSTRAINT ai_images_updated_at_check
        CHECK (updated_at >= created_at),

    -- 有效绑定时间必须落在创建与更新之间，并且早于到期时间：绑定发生在
    -- 图片已经过期之后没有意义。
    CONSTRAINT ai_images_last_effective_bound_at_check
        CHECK (
            last_effective_bound_at IS NULL
            OR (
                last_effective_bound_at >= created_at
                AND last_effective_bound_at <= updated_at
                AND last_effective_bound_at < expires_at
            )
        ),

    CONSTRAINT ai_images_delete_after_check
        CHECK (delete_after IS NULL OR delete_after >= created_at),

    CONSTRAINT ai_images_cleanup_lease_until_check
        CHECK (cleanup_lease_until IS NULL OR cleanup_lease_until >= created_at),

    CONSTRAINT ai_images_next_cleanup_at_check
        CHECK (next_cleanup_at IS NULL OR next_cleanup_at >= created_at),

    -- 防止对象在延迟删除期限到达之前被标记为已经删除。
    CONSTRAINT ai_images_deleted_at_check
        CHECK (
            deleted_at IS NULL
            OR deleted_at >= COALESCE(delete_after, created_at)
        ),

    -- 状态与字段组合，四个分支互斥。deleted_at 非空当且仅当 status = 'deleted'：
    -- 三个非终态都要求 deleted_at IS NULL，只有 deleted 要求非空，两个方向都在这里。
    -- next_cleanup_at 只属于 delete_pending（记录在等待下一次清理），
    -- cleanup_lease_until 只属于 deleting（清理任务已领取后的租约截止时间）。
    CONSTRAINT ai_images_state_check
        CHECK (
            (
                status = 'ready'
                AND object_key IS NOT NULL
                AND deleted_at IS NULL
                AND delete_reason IS NULL
                AND delete_after IS NULL
                AND next_cleanup_at IS NULL
                AND cleanup_lease_until IS NULL
            )
            OR (
                status = 'delete_pending'
                AND object_key IS NOT NULL
                AND deleted_at IS NULL
                AND delete_reason IS NOT NULL
                AND delete_after IS NOT NULL
                AND next_cleanup_at IS NOT NULL
                AND cleanup_lease_until IS NULL
            )
            OR (
                status = 'deleting'
                AND object_key IS NOT NULL
                AND deleted_at IS NULL
                AND delete_reason IS NOT NULL
                AND delete_after IS NOT NULL
                AND next_cleanup_at IS NULL
                AND cleanup_lease_until IS NOT NULL
            )
            OR (
                status = 'deleted'
                AND deleted_at IS NOT NULL
                AND delete_reason IS NOT NULL
                AND delete_after IS NOT NULL
                AND next_cleanup_at IS NULL
                AND cleanup_lease_until IS NULL
            )
        )
);

-- 用户按创建时间倒序读取自己的图片。
CREATE INDEX idx_ai_images_user_created
    ON ai_images (user_id, created_at DESC, id DESC);

-- ready 图片的到期扫描：只覆盖 ready，按到期时间升序取行。
CREATE INDEX idx_ai_images_ready_expires
    ON ai_images (expires_at, id)
    WHERE status = 'ready';

-- 待清理扫描：只覆盖 delete_pending，按记录声明的下一次清理时间取行。
CREATE INDEX idx_ai_images_delete_pending_due
    ON ai_images (next_cleanup_at, id)
    WHERE status = 'delete_pending';

-- 过期租约回收：只覆盖 deleting，按租约截止时间取回崩溃实例留下的行。
CREATE INDEX idx_ai_images_deleting_lease_expired
    ON ai_images (cleanup_lease_until, id)
    WHERE status = 'deleting';

-- 非空对象键全局唯一；进入墓碑清空对象键后不再参与唯一性。
CREATE UNIQUE INDEX idx_ai_images_object_key_unique
    ON ai_images (object_key)
    WHERE object_key IS NOT NULL;

CREATE TABLE message_images (
    message_id UUID NOT NULL,

    image_id UUID NOT NULL,

    ordinal INTEGER NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- 消息删除只解除引用关系，不删除 ai_images 行。
    CONSTRAINT message_images_message_id_fkey
        FOREIGN KEY (message_id)
        REFERENCES messages(id)
        ON DELETE CASCADE,

    -- 存在引用时不能物理删除图片墓碑，否则消息历史失去图片指向。
    CONSTRAINT message_images_image_id_fkey
        FOREIGN KEY (image_id)
        REFERENCES ai_images(id)
        ON DELETE RESTRICT,

    -- 一条消息最多三张图片：序号只能是 1、2、3。
    CONSTRAINT message_images_ordinal_check
        CHECK (ordinal BETWEEN 1 AND 3),

    CONSTRAINT message_images_pkey
        PRIMARY KEY (message_id, ordinal),

    CONSTRAINT message_images_message_id_image_id_key
        UNIQUE (message_id, image_id)
);

-- 外键引用列不会自动获得索引。按 image_id 反查“这张图片被哪些消息引用”
-- 是延迟删除判定与 image_in_use 的常规路径，因此显式建立。
-- 该索引随 message_images 表一起删除，Down 不需要单独删除。
CREATE INDEX idx_message_images_image_id
    ON message_images (image_id, message_id);

CREATE TABLE message_vision_analyses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    message_id UUID NOT NULL,

    agent_run_id UUID,

    source_fingerprint BYTEA NOT NULL,

    status TEXT NOT NULL,

    model_name VARCHAR(100) NOT NULL,

    prompt_version VARCHAR(100) NOT NULL,

    schema_version VARCHAR(100) NOT NULL,

    analysis_json JSONB NOT NULL,

    compact_projection VARCHAR(4000) NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    version INTEGER NOT NULL DEFAULT 1,

    -- 会话/消息删除时分析随之级联删除。
    CONSTRAINT message_vision_analyses_message_id_fkey
        FOREIGN KEY (message_id)
        REFERENCES messages(id)
        ON DELETE CASCADE,

    -- 运行只是“产生者指针”：分析要支持同一原消息重试复用，并在原图过期删除后
    -- 继续保留，因此运行消失时只置空指针，既不删除分析也不留下悬空引用。
    CONSTRAINT message_vision_analyses_agent_run_id_fkey
        FOREIGN KEY (agent_run_id)
        REFERENCES agent_runs(id)
        ON DELETE SET NULL,

    -- 同一原消息 + 同一源指纹只允许一条结果，支持重试复用；不做全局唯一，
    -- 两条独立消息可以有相同文字与图片内容。
    CONSTRAINT message_vision_analyses_message_id_source_fingerprint_key
        UNIQUE (message_id, source_fingerprint),

    CONSTRAINT message_vision_analyses_source_fingerprint_check
        CHECK (octet_length(source_fingerprint) = 32),

    CONSTRAINT message_vision_analyses_status_check
        CHECK (status IN ('sufficient', 'needs_clarification', 'needs_reupload')),

    CONSTRAINT message_vision_analyses_model_name_check
        CHECK (char_length(btrim(model_name)) BETWEEN 1 AND 100),

    CONSTRAINT message_vision_analyses_prompt_version_check
        CHECK (char_length(btrim(prompt_version)) BETWEEN 1 AND 100),

    CONSTRAINT message_vision_analyses_schema_version_check
        CHECK (char_length(btrim(schema_version)) BETWEEN 1 AND 100),

    -- 只接受 JSON 对象，且序列化文本不超过 64 KiB；临时地址、Base64 和模型
    -- 原始推理链由业务层内容校验拒绝，不在这里做子串匹配。
    CONSTRAINT message_vision_analyses_analysis_json_check
        CHECK (
            jsonb_typeof(analysis_json) = 'object'
            AND octet_length(analysis_json::text) <= 65536
        ),

    CONSTRAINT message_vision_analyses_compact_projection_check
        CHECK (char_length(btrim(compact_projection)) BETWEEN 1 AND 4000),

    CONSTRAINT message_vision_analyses_version_check
        CHECK (version >= 1),

    CONSTRAINT message_vision_analyses_updated_at_check
        CHECK (updated_at >= created_at)
);

-- 一次运行不能产生多条视觉分析；运行被删除后指针为空的行不参与唯一性。
CREATE UNIQUE INDEX idx_message_vision_analyses_agent_run_unique
    ON message_vision_analyses (agent_run_id)
    WHERE agent_run_id IS NOT NULL;

CREATE TABLE image_clarifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    conversation_id UUID NOT NULL,

    source_message_id UUID NOT NULL,

    source_run_id UUID,

    question_content VARCHAR(2000) NOT NULL,

    answer_content VARCHAR(2000),

    status TEXT NOT NULL DEFAULT 'pending',

    answer_request_id VARCHAR(100),

    continuation_request_id VARCHAR(100),

    resolved_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    version INTEGER NOT NULL DEFAULT 1,

    -- 三条外键都与会话级联删除一致：会话删除时澄清一并消失，删除顺序无关。
    CONSTRAINT image_clarifications_conversation_id_fkey
        FOREIGN KEY (conversation_id)
        REFERENCES conversations(id)
        ON DELETE CASCADE,

    CONSTRAINT image_clarifications_source_message_id_fkey
        FOREIGN KEY (source_message_id)
        REFERENCES messages(id)
        ON DELETE CASCADE,

    -- 来源运行同样是“产生者指针”：澄清包含学生的回答，是审计事实，
    -- 运行消失不应删除它，只置空指针。
    CONSTRAINT image_clarifications_source_run_id_fkey
        FOREIGN KEY (source_run_id)
        REFERENCES agent_runs(id)
        ON DELETE SET NULL,

    -- 首版不对同一原问题追问第二次；无论原记录处于什么状态都占用这一行。
    CONSTRAINT image_clarifications_source_message_id_key
        UNIQUE (source_message_id),

    CONSTRAINT image_clarifications_status_check
        CHECK (status IN ('pending', 'resolved', 'abandoned')),

    CONSTRAINT image_clarifications_question_content_check
        CHECK (char_length(btrim(question_content)) BETWEEN 1 AND 2000),

    CONSTRAINT image_clarifications_answer_content_check
        CHECK (
            answer_content IS NULL
            OR char_length(btrim(answer_content)) BETWEEN 1 AND 2000
        ),

    CONSTRAINT image_clarifications_answer_request_id_check
        CHECK (
            answer_request_id IS NULL
            OR char_length(btrim(answer_request_id)) BETWEEN 1 AND 100
        ),

    CONSTRAINT image_clarifications_continuation_request_id_check
        CHECK (
            continuation_request_id IS NULL
            OR char_length(btrim(continuation_request_id)) BETWEEN 1 AND 100
        ),

    -- 状态组合：pending 不能提前带回答、请求编号或终止时间；resolved 必须齐全；
    -- abandoned 必须具有终止时间（复用 resolved_at），且不能有继续运行请求编号。
    CONSTRAINT image_clarifications_state_check
        CHECK (
            (
                status = 'pending'
                AND answer_content IS NULL
                AND answer_request_id IS NULL
                AND continuation_request_id IS NULL
                AND resolved_at IS NULL
            )
            OR (
                status = 'resolved'
                AND answer_content IS NOT NULL
                AND answer_request_id IS NOT NULL
                AND continuation_request_id IS NOT NULL
                AND resolved_at IS NOT NULL
            )
            OR (
                status = 'abandoned'
                AND continuation_request_id IS NULL
                AND resolved_at IS NOT NULL
            )
        ),

    CONSTRAINT image_clarifications_resolved_at_check
        CHECK (resolved_at IS NULL OR resolved_at >= created_at),

    CONSTRAINT image_clarifications_version_check
        CHECK (version >= 1),

    CONSTRAINT image_clarifications_updated_at_check
        CHECK (updated_at >= created_at)
);

-- 同一会话同时最多一条待处理澄清。
CREATE UNIQUE INDEX idx_image_clarifications_pending_conversation
    ON image_clarifications (conversation_id)
    WHERE status = 'pending';

-- 非空回答请求编号唯一，支持幂等重放。
CREATE UNIQUE INDEX idx_image_clarifications_answer_request_id_unique
    ON image_clarifications (answer_request_id)
    WHERE answer_request_id IS NOT NULL;

-- 非空继续运行请求编号唯一。
CREATE UNIQUE INDEX idx_image_clarifications_continuation_request_id_unique
    ON image_clarifications (continuation_request_id)
    WHERE continuation_request_id IS NOT NULL;


-- +goose Down

DROP TABLE image_clarifications;

DROP TABLE message_vision_analyses;

DROP TABLE message_images;

DROP TABLE ai_images;

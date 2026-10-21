-- +goose Up

-- 设备会话与刷新令牌轮换：一次登录建立一条会话，同一账号允许多个设备或
-- 浏览器并行在线，因此不设“每个用户只有一条活跃会话”的唯一约束。会话只保存
-- CSRF 校验值的 SHA-256 摘要与创建、绝对过期、撤销时间，明文凭据不落库。
CREATE TABLE auth_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    user_id UUID NOT NULL,

    csrf_token_hash BYTEA NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    expires_at TIMESTAMPTZ NOT NULL,

    revoked_at TIMESTAMPTZ,

    CONSTRAINT auth_sessions_user_id_fkey
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE,

    CONSTRAINT auth_sessions_csrf_token_hash_check
        CHECK (octet_length(csrf_token_hash) = 32),

    CONSTRAINT auth_sessions_expires_at_check
        CHECK (expires_at > created_at),

    CONSTRAINT auth_sessions_revoked_at_check
        CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

-- 按用户查找未撤销会话；多设备并行登录，所以这里不是唯一索引。
CREATE INDEX idx_auth_sessions_user_active
    ON auth_sessions (user_id)
    WHERE revoked_at IS NULL;


-- 每枚刷新令牌单独成行：只保存哈希与轮换关系，旧记录不被后继覆盖，更早的
-- 令牌才能定位到所属会话并识别重放。父令牌通过同会话复合外键约束在同一会话
-- 内，跨会话伪造轮换关系会被数据库拒绝。
CREATE TABLE auth_refresh_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    session_id UUID NOT NULL,

    token_hash BYTEA NOT NULL,

    rotated_from_token_id UUID,

    issued_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    used_at TIMESTAMPTZ,

    CONSTRAINT auth_refresh_tokens_session_id_fkey
        FOREIGN KEY (session_id)
        REFERENCES auth_sessions(id)
        ON DELETE CASCADE,

    -- 复合唯一键既是同会话父子引用的目标，也让“父子同会话”由数据库保证，
    -- 而不是只靠业务代码。
    CONSTRAINT auth_refresh_tokens_id_session_id_key
        UNIQUE (id, session_id),

    -- 父令牌必须属于同一会话。删除父令牌而留下后继会被拒绝（默认 NO ACTION，
    -- 随会话级联删除时同一条语句内一并清除，不会误报）。
    CONSTRAINT auth_refresh_tokens_rotated_from_fkey
        FOREIGN KEY (rotated_from_token_id, session_id)
        REFERENCES auth_refresh_tokens (id, session_id),

    CONSTRAINT auth_refresh_tokens_token_hash_key
        UNIQUE (token_hash),

    CONSTRAINT auth_refresh_tokens_token_hash_check
        CHECK (octet_length(token_hash) = 32),

    CONSTRAINT auth_refresh_tokens_used_at_check
        CHECK (used_at IS NULL OR used_at >= issued_at)
);

-- 每条会话最多一枚未使用（当前）令牌；轮换后旧令牌立即被标记已使用。
CREATE UNIQUE INDEX idx_auth_refresh_tokens_session_current_unique
    ON auth_refresh_tokens (session_id)
    WHERE used_at IS NULL;

-- 一枚旧令牌最多产生一个后继，同一条轮换历史不允许分叉。
CREATE UNIQUE INDEX idx_auth_refresh_tokens_rotated_from_unique
    ON auth_refresh_tokens (rotated_from_token_id)
    WHERE rotated_from_token_id IS NOT NULL;

-- 按会话检索轮换历史。
CREATE INDEX idx_auth_refresh_tokens_session_history
    ON auth_refresh_tokens (session_id, issued_at, id);


-- +goose Down

DROP TABLE auth_refresh_tokens;

DROP TABLE auth_sessions;

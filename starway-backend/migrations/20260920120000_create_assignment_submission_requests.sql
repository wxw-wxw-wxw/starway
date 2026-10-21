-- +goose Up

-- 作业提交的请求级幂等记录：一个客户端请求编号最多对应一个提交尝试。
--
-- request_fingerprint 只用来判断同一请求编号下的内容是否一致，故意不设唯一约束：
-- 相同内容配上新的请求编号是一次合法的重新提交，必须允许。历史提交没有真实的
-- 客户端请求编号，因此不给旧数据回填，幂等记录允许缺失。

CREATE TABLE assignment_submission_requests (
    request_id UUID PRIMARY KEY,

    request_fingerprint BYTEA NOT NULL,

    attempt_id UUID NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT assignment_submission_requests_attempt_id_fkey
        FOREIGN KEY (attempt_id)
        REFERENCES assignment_submission_attempts(id)
        ON DELETE RESTRICT,

    CONSTRAINT assignment_submission_requests_attempt_id_key
        UNIQUE (attempt_id),

    CONSTRAINT assignment_submission_requests_fingerprint_check
        CHECK (octet_length(request_fingerprint) = 32)
);


-- +goose Down

DROP TABLE assignment_submission_requests;

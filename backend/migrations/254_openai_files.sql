-- OpenAI Files API（/v1/files）上传文件，内容直接存放在 BYTEA 列。
-- id 是对客户端暴露的 file-<random>；seq 提供稳定的列表排序与 after 游标。
-- 归属按 user_id 判定（同一用户的所有 Key 共享），api_key_id/group_id 仅作审计。
CREATE TABLE IF NOT EXISTS openai_files (
    seq          BIGSERIAL PRIMARY KEY,
    id           VARCHAR(64)  NOT NULL,
    user_id      BIGINT       NOT NULL,
    api_key_id   BIGINT       NOT NULL,
    group_id     BIGINT       NULL,
    filename     VARCHAR(512) NOT NULL,
    purpose      VARCHAR(64)  NOT NULL,
    bytes        BIGINT       NOT NULL,
    content_type VARCHAR(255) NOT NULL DEFAULT 'application/octet-stream',
    data         BYTEA        NOT NULL,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at   TIMESTAMPTZ  NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_openai_files_id
    ON openai_files (id);

CREATE INDEX IF NOT EXISTS idx_openai_files_user_seq
    ON openai_files (user_id, seq DESC);

CREATE INDEX IF NOT EXISTS idx_openai_files_user_purpose_seq
    ON openai_files (user_id, purpose, seq DESC);

CREATE INDEX IF NOT EXISTS idx_openai_files_expires_at
    ON openai_files (expires_at)
    WHERE expires_at IS NOT NULL;

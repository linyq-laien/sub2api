-- Conversation turns of HTTP /v1/responses served by upstreams that keep no
-- server-side response state (ChatGPT OAuth, Chat Completions providers,
-- stateless native Responses). A previous_response_id continuation is expanded
-- from this chain into the request input.
-- group_id is 0 for API keys without a group; user_id is 0 when the owner user
-- is unknown (continuations then fall back to api_key_id).
CREATE TABLE IF NOT EXISTS openai_response_states (
    group_id           BIGINT       NOT NULL,
    response_id        VARCHAR(255) NOT NULL,
    user_id            BIGINT       NOT NULL DEFAULT 0,
    api_key_id         BIGINT       NOT NULL DEFAULT 0,
    parent_response_id VARCHAR(255),
    model              VARCHAR(255) NOT NULL DEFAULT '',
    -- The request's own input only (JSON array); ancestors are reached via parent_response_id.
    input_items        JSONB        NOT NULL DEFAULT '[]'::jsonb,
    -- Client-facing output items of the response (JSON array).
    output_items       JSONB        NOT NULL DEFAULT '[]'::jsonb,
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at         TIMESTAMPTZ  NOT NULL,
    PRIMARY KEY (group_id, response_id)
);

CREATE INDEX IF NOT EXISTS idx_openai_response_states_expires_at
    ON openai_response_states (expires_at);

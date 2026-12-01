-- The client-facing final Response object of each locally recorded turn, so
-- GET /v1/responses/{response_id} can serve it for upstreams that keep no
-- state. NULL for turns recorded before this column existed, or whose object
-- exceeded the record size limit: those stay usable for previous_response_id
-- continuation but are not retrievable.
ALTER TABLE openai_response_states
    ADD COLUMN IF NOT EXISTS response_object JSONB;

-- Daily per-user usage tracking for organization-provided auxiliary LLM calls
-- (thought translation / summarization, session title generation).
CREATE TABLE aux_llm_usage (
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    usage_date   TEXT    NOT NULL,
    org_chars    INTEGER NOT NULL DEFAULT 0,
    org_requests INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, usage_date)
);

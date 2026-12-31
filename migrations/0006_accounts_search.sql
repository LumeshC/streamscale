-- Phase 8: local accounts, sessions, per-user API keys, principal ownership,
-- cancel/delete states, and full-text search over extraction results. Additive.

CREATE TABLE IF NOT EXISTS users (
    user_id        UUID PRIMARY KEY,
    email          TEXT NOT NULL,
    password_hash  TEXT NOT NULL,
    role           TEXT NOT NULL DEFAULT 'user',
    disabled       BOOLEAN NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at  TIMESTAMPTZ,
    CONSTRAINT users_role_check CHECK (role IN ('admin', 'user')),
    CONSTRAINT users_email_lower CHECK (email = lower(email) AND char_length(email) BETWEEN 3 AND 254)
);
CREATE UNIQUE INDEX IF NOT EXISTS users_email_uidx ON users (email);

-- Only SHA-256 hashes of session tokens and CSRF tokens are stored.
CREATE TABLE IF NOT EXISTS sessions (
    token_hash       BYTEA PRIMARY KEY,
    user_id          UUID NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    csrf_hash        BYTEA NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at       TIMESTAMPTZ NOT NULL,
    idle_expires_at  TIMESTAMPTZ NOT NULL,
    user_agent       TEXT,
    CONSTRAINT sessions_token_len CHECK (octet_length(token_hash) = 32 AND octet_length(csrf_hash) = 32),
    CONSTRAINT sessions_ua_len CHECK (user_agent IS NULL OR char_length(user_agent) <= 200)
);
CREATE INDEX IF NOT EXISTS sessions_user_idx ON sessions (user_id);
CREATE INDEX IF NOT EXISTS sessions_expiry_idx ON sessions (expires_at);

CREATE TABLE IF NOT EXISTS api_keys (
    key_id        TEXT PRIMARY KEY,
    user_id       UUID NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    key_hash      BYTEA NOT NULL,
    prefix        TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at  TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    CONSTRAINT api_keys_hash_len CHECK (octet_length(key_hash) = 32),
    CONSTRAINT api_keys_name_len CHECK (char_length(name) BETWEEN 1 AND 100)
);
CREATE UNIQUE INDEX IF NOT EXISTS api_keys_hash_uidx ON api_keys (key_hash);
CREATE INDEX IF NOT EXISTS api_keys_user_idx ON api_keys (user_id, created_at DESC);

-- Ownership by principal: 'user:<uuid>' (session or per-user key) or 'key:<env key id>' (Phase 7 keys).
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS owner TEXT;
UPDATE extraction_jobs SET owner = 'key:' || api_key_id WHERE owner IS NULL;
ALTER TABLE extraction_jobs ALTER COLUMN owner SET NOT NULL;
CREATE INDEX IF NOT EXISTS extraction_jobs_owner_created_idx ON extraction_jobs (owner, created_at DESC, job_id DESC);
-- Idempotency keys are scoped to the owner (browser sessions have no API key).
DROP INDEX IF EXISTS extraction_jobs_idem_uidx;
CREATE UNIQUE INDEX IF NOT EXISTS extraction_jobs_owner_idem_uidx
    ON extraction_jobs (owner, idempotency_key) WHERE idempotency_key IS NOT NULL;

ALTER TABLE extraction_jobs DROP CONSTRAINT IF EXISTS extraction_jobs_status_check;
ALTER TABLE extraction_jobs ADD CONSTRAINT extraction_jobs_status_check CHECK (status IN
    ('queued', 'running', 'succeeded', 'partially_succeeded', 'failed', 'deleting'));
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS delete_requested_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS extraction_jobs_deleting_idx ON extraction_jobs (delete_requested_at) WHERE status = 'deleting';

ALTER TABLE extraction_sources DROP CONSTRAINT IF EXISTS extraction_sources_status_check;
ALTER TABLE extraction_sources ADD CONSTRAINT extraction_sources_status_check CHECK (status IN
    ('pending_dispatch', 'queued', 'running', 'retry_scheduled', 'succeeded', 'failed', 'cancelled'));

-- Full-text search (not semantic): 'simple' config is language-agnostic.
ALTER TABLE extraction_results ADD COLUMN IF NOT EXISTS search_text TEXT;
ALTER TABLE extraction_results ADD COLUMN IF NOT EXISTS search_tsv TSVECTOR;
ALTER TABLE extraction_results ADD CONSTRAINT extraction_results_search_text_len
    CHECK (search_text IS NULL OR octet_length(search_text) <= 262144);
UPDATE extraction_results
   SET search_text = left(coalesce(title, '') || E'\n' || coalesce(text_excerpt, ''), 4200),
       search_tsv = to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(text_excerpt, ''))
 WHERE search_tsv IS NULL;
CREATE INDEX IF NOT EXISTS extraction_results_search_idx ON extraction_results USING GIN (search_tsv);

-- A job being deleted keeps its 'deleting' status; source changes no longer alter it.
CREATE OR REPLACE FUNCTION extraction_recompute_job(p_job_id UUID) RETURNS TEXT
LANGUAGE plpgsql AS $$
DECLARE
    v_total INT;
    v_ok INT;
    v_fail INT;
    v_started INT;
    v_status TEXT;
    v_current TEXT;
BEGIN
    SELECT source_count, status INTO v_total, v_current FROM extraction_jobs WHERE job_id = p_job_id FOR UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF v_current = 'deleting' THEN
        RETURN v_current;
    END IF;
    SELECT count(*) FILTER (WHERE status = 'succeeded'),
           count(*) FILTER (WHERE status = 'failed'),
           count(*) FILTER (WHERE attempts > 0 OR status IN ('running', 'retry_scheduled'))
      INTO v_ok, v_fail, v_started
      FROM extraction_sources WHERE job_id = p_job_id;
    v_status := CASE
        WHEN v_ok + v_fail = v_total AND v_fail = 0 THEN 'succeeded'
        WHEN v_ok + v_fail = v_total AND v_ok = 0 THEN 'failed'
        WHEN v_ok + v_fail = v_total THEN 'partially_succeeded'
        WHEN v_started > 0 OR v_ok + v_fail > 0 THEN 'running'
        ELSE 'queued'
    END;
    UPDATE extraction_jobs
       SET status = v_status,
           succeeded_count = v_ok,
           failed_count = v_fail,
           completed_at = CASE WHEN v_ok + v_fail = v_total THEN COALESCE(completed_at, now()) ELSE NULL END,
           updated_at = now()
     WHERE job_id = p_job_id;
    RETURN v_status;
END;
$$;

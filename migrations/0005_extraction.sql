-- Phase 7: extraction engine (jobs, sources, attempts, results, links). Additive only.
CREATE TABLE IF NOT EXISTS extraction_jobs (
    job_id            UUID PRIMARY KEY,
    api_key_id        TEXT NOT NULL,
    idempotency_key   TEXT,
    request_hash      TEXT NOT NULL,              -- sha256 of canonical request body
    status            TEXT NOT NULL,
    profile           TEXT NOT NULL,
    render_mode       TEXT NOT NULL,
    options           JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_count      INT  NOT NULL,
    succeeded_count   INT  NOT NULL DEFAULT 0,
    failed_count      INT  NOT NULL DEFAULT 0,
    request_id        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ,
    CONSTRAINT extraction_jobs_status_check CHECK (status IN
        ('queued','running','succeeded','partially_succeeded','failed')),
    CONSTRAINT extraction_jobs_profile_check CHECK (profile IN ('auto','generic','news','ecommerce')),
    CONSTRAINT extraction_jobs_render_check  CHECK (render_mode IN ('auto','never','always')),
    CONSTRAINT extraction_jobs_counts_check  CHECK (source_count BETWEEN 1 AND 1000
        AND succeeded_count >= 0 AND failed_count >= 0
        AND succeeded_count + failed_count <= source_count)
);
CREATE UNIQUE INDEX IF NOT EXISTS extraction_jobs_idem_uidx
    ON extraction_jobs (api_key_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS extraction_jobs_owner_recent_idx
    ON extraction_jobs (api_key_id, created_at DESC, job_id DESC);

CREATE TABLE IF NOT EXISTS extraction_sources (
    source_id         UUID PRIMARY KEY,
    job_id            UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    position          INT  NOT NULL,
    submitted_url     TEXT NOT NULL,
    normalized_url    TEXT NOT NULL,
    status            TEXT NOT NULL,
    attempts          INT  NOT NULL DEFAULT 0,
    max_attempts      INT  NOT NULL,
    source_type       TEXT,
    content_type      TEXT,
    final_url         TEXT,
    last_error_code   TEXT,
    last_error_class  TEXT,
    last_error_message TEXT,
    lease_owner       TEXT,
    lease_expires_at  TIMESTAMPTZ,
    next_attempt_at   TIMESTAMPTZ,
    dispatched_at     TIMESTAMPTZ,
    completed_at      TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT extraction_sources_pos_uq UNIQUE (job_id, position),
    CONSTRAINT extraction_sources_url_uq UNIQUE (job_id, normalized_url),
    CONSTRAINT extraction_sources_status_check CHECK (status IN
        ('pending_dispatch','queued','running','retry_scheduled','succeeded','failed')),
    CONSTRAINT extraction_sources_attempts_check CHECK (attempts >= 0 AND attempts <= max_attempts
        AND max_attempts BETWEEN 1 AND 10),
    CONSTRAINT extraction_sources_error_class_check CHECK (last_error_class IS NULL OR
        last_error_class IN ('malformed','permanent','transient')),
    CONSTRAINT extraction_sources_url_len CHECK (char_length(submitted_url) <= 2048)
);
CREATE INDEX IF NOT EXISTS extraction_sources_job_idx ON extraction_sources (job_id, position);
-- sweeper: stuck dispatch and expired leases
CREATE INDEX IF NOT EXISTS extraction_sources_sweep_idx
    ON extraction_sources (status, updated_at) WHERE status IN ('pending_dispatch','running');

CREATE TABLE IF NOT EXISTS extraction_attempts (
    id                BIGSERIAL PRIMARY KEY,
    source_id         UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    attempt           INT  NOT NULL,
    worker_id         TEXT NOT NULL,
    outcome           TEXT NOT NULL,
    error_code        TEXT,
    error_class       TEXT,
    error_message     TEXT,                       -- sanitized, <= 1024 chars
    http_status       INT,
    bytes_fetched     BIGINT,
    fetch_ms          INT,
    extract_ms        INT,
    kafka_topic       TEXT NOT NULL,
    kafka_partition   INT  NOT NULL,
    kafka_offset      BIGINT NOT NULL,
    started_at        TIMESTAMPTZ NOT NULL,
    finished_at       TIMESTAMPTZ NOT NULL,
    CONSTRAINT extraction_attempts_uq UNIQUE (source_id, attempt),
    CONSTRAINT extraction_attempts_outcome_check CHECK (outcome IN ('succeeded','failed')),
    CONSTRAINT extraction_attempts_msg_len CHECK (error_message IS NULL OR char_length(error_message) <= 1024)
);
CREATE INDEX IF NOT EXISTS extraction_attempts_failed_recent_idx
    ON extraction_attempts (finished_at DESC, id DESC) WHERE outcome = 'failed';

CREATE TABLE IF NOT EXISTS extraction_results (
    source_id          UUID PRIMARY KEY REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    job_id             UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    attempt            INT  NOT NULL,
    schema_version     TEXT NOT NULL,             -- 'extraction-result/1'
    status             TEXT NOT NULL,             -- succeeded | partial
    source_type        TEXT NOT NULL,
    content_type       TEXT NOT NULL,
    profile            TEXT NOT NULL,
    title              TEXT,
    text_excerpt       TEXT,                      -- first 4096 chars
    text_length        BIGINT NOT NULL DEFAULT 0,
    structured_data    JSONB,                     -- inline only if <= 256 KiB, else NULL + object key
    metadata           JSONB NOT NULL DEFAULT '{}'::jsonb,
    warnings           JSONB NOT NULL DEFAULT '[]'::jsonb,
    link_count         INT  NOT NULL DEFAULT 0,
    content_hash       TEXT NOT NULL,             -- 'sha256:<64 hex>'
    bytes_fetched      BIGINT NOT NULL,
    raw_object_key     TEXT NOT NULL,
    result_object_key  TEXT NOT NULL,
    text_object_key    TEXT,
    structured_object_key TEXT,
    connector_name     TEXT NOT NULL,
    connector_version  TEXT NOT NULL,
    extracted_at       TIMESTAMPTZ NOT NULL,
    CONSTRAINT extraction_results_status_check CHECK (status IN ('succeeded','partial')),
    CONSTRAINT extraction_results_hash_fmt CHECK (content_hash ~ '^sha256:[0-9a-f]{64}$'),
    CONSTRAINT extraction_results_excerpt_len CHECK (text_excerpt IS NULL OR char_length(text_excerpt) <= 4096)
);
CREATE INDEX IF NOT EXISTS extraction_results_job_idx  ON extraction_results (job_id);
CREATE INDEX IF NOT EXISTS extraction_results_hash_idx ON extraction_results (content_hash);

CREATE TABLE IF NOT EXISTS extracted_links (
    id          BIGSERIAL PRIMARY KEY,
    source_id   UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    position    INT  NOT NULL,
    url         TEXT NOT NULL,
    anchor_text TEXT,
    rel         TEXT,
    kind        TEXT NOT NULL,
    CONSTRAINT extracted_links_uq UNIQUE (source_id, position),
    CONSTRAINT extracted_links_kind_check CHECK (kind IN
        ('anchor','canonical','alternate','next','prev','image','document','api_next')),
    CONSTRAINT extracted_links_url_len CHECK (char_length(url) <= 2048),
    CONSTRAINT extracted_links_text_len CHECK (anchor_text IS NULL OR char_length(anchor_text) <= 500)
);
CREATE INDEX IF NOT EXISTS extracted_links_source_idx ON extracted_links (source_id, position);

-- Job status is recomputed in the same transaction that changes a source's
-- state. One implementation in SQL, shared by analytics-api (sweeper) and the
-- Python worker, so the two languages cannot drift. Locks the job row first.
CREATE OR REPLACE FUNCTION extraction_recompute_job(p_job_id UUID) RETURNS TEXT
LANGUAGE plpgsql AS $$
DECLARE
    v_total INT;
    v_ok INT;
    v_fail INT;
    v_started INT;
    v_status TEXT;
BEGIN
    SELECT source_count INTO v_total FROM extraction_jobs WHERE job_id = p_job_id FOR UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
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

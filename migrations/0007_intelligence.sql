-- Phase 9: AI content intelligence. Additive only.
-- Needs the pgvector extension (the streamscale-postgres image builds it in).

CREATE EXTENSION IF NOT EXISTS vector;

-- Opt-in AI features per job (decision D4). NULL = no AI.
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS ai_options JSONB;

-- One row per (source, feature, configuration, content): the idempotency key and
-- the work queue. Executors claim due rows with FOR UPDATE SKIP LOCKED and a lease.
CREATE TABLE IF NOT EXISTS ai_runs (
    run_id            UUID PRIMARY KEY,
    job_id            UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    source_id         UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    owner             TEXT NOT NULL,
    feature           TEXT NOT NULL,
    config_hash       TEXT NOT NULL,
    content_hash      TEXT NOT NULL,
    status            TEXT NOT NULL DEFAULT 'queued',
    attempts          INT  NOT NULL DEFAULT 0,
    max_attempts      INT  NOT NULL,
    next_attempt_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_owner       TEXT,
    lease_expires_at  TIMESTAMPTZ,
    provider          TEXT NOT NULL,
    model             TEXT NOT NULL,
    prompt_version    TEXT NOT NULL,
    options           JSONB NOT NULL DEFAULT '{}'::jsonb,
    output            JSONB,
    error_code        TEXT,
    error_class       TEXT,
    error_message     TEXT,
    model_calls       INT  NOT NULL DEFAULT 0,
    input_tokens      BIGINT NOT NULL DEFAULT 0,
    output_tokens     BIGINT NOT NULL DEFAULT 0,
    duration_ms       BIGINT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at        TIMESTAMPTZ,
    completed_at      TIMESTAMPTZ,
    CONSTRAINT ai_runs_feature_check CHECK (feature IN
        ('summary','entities','classification','topics','keywords','structured','embeddings')),
    CONSTRAINT ai_runs_status_check CHECK (status IN ('queued','running','succeeded','failed','skipped')),
    CONSTRAINT ai_runs_attempts_check CHECK (attempts >= 0 AND max_attempts BETWEEN 1 AND 10),
    CONSTRAINT ai_runs_error_len CHECK (error_message IS NULL OR char_length(error_message) <= 1024)
);
CREATE UNIQUE INDEX IF NOT EXISTS ai_runs_idem_uidx ON ai_runs (source_id, feature, config_hash, content_hash);
CREATE INDEX IF NOT EXISTS ai_runs_due_idx ON ai_runs (next_attempt_at) WHERE status = 'queued';
CREATE INDEX IF NOT EXISTS ai_runs_lease_idx ON ai_runs (lease_expires_at) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS ai_runs_job_idx ON ai_runs (job_id, source_id, feature);
CREATE INDEX IF NOT EXISTS ai_runs_owner_day_idx ON ai_runs (owner, created_at);

-- Text chunks and their embeddings for semantic search (milestone 9.2). Vectors are only
-- compared within one (embedding_model, embedding_version); the column width is fixed by
-- AI_EMBED_DIM's default (768, nomic-embed-text). A model with another width needs a migration.
CREATE TABLE IF NOT EXISTS ai_chunks (
    chunk_id           TEXT PRIMARY KEY,
    job_id             UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    source_id          UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    owner              TEXT NOT NULL,
    chunk_index        INT  NOT NULL,
    char_start         INT  NOT NULL,
    char_end           INT  NOT NULL,
    text               TEXT NOT NULL,
    content_hash       TEXT NOT NULL,
    embedding_model    TEXT NOT NULL,
    embedding_version  TEXT NOT NULL,
    embedding          vector(768) NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT ai_chunks_span_check CHECK (char_start >= 0 AND char_end > char_start),
    CONSTRAINT ai_chunks_text_len CHECK (char_length(text) <= 16384)
);
CREATE INDEX IF NOT EXISTS ai_chunks_source_idx ON ai_chunks (source_id, embedding_model, embedding_version);
CREATE INDEX IF NOT EXISTS ai_chunks_owner_idx ON ai_chunks (owner);
CREATE INDEX IF NOT EXISTS ai_chunks_embedding_idx ON ai_chunks USING hnsw (embedding vector_cosine_ops);

-- Provider usage per UTC day and model: usage tracking and the daily token limit.
CREATE TABLE IF NOT EXISTS ai_usage (
    day            DATE NOT NULL,
    provider       TEXT NOT NULL,
    model          TEXT NOT NULL,
    requests       BIGINT NOT NULL DEFAULT 0,
    input_tokens   BIGINT NOT NULL DEFAULT 0,
    output_tokens  BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (day, provider, model)
);

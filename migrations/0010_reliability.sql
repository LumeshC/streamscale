-- Phase 10.3: dead letters, reliability events and refresh jobs. Additive only.

-- Every message on extraction.dlq / intelligence.dlq, recorded by the analytics API's DLQ
-- consumer (idempotent on topic/partition/offset). Rows go with their job (user and job
-- deletion), so a deleted user's URLs never linger here.
CREATE TABLE IF NOT EXISTS dead_letters (
    id                 BIGSERIAL PRIMARY KEY,
    topic              TEXT NOT NULL,
    kafka_partition    INT NOT NULL,
    kafka_offset       BIGINT NOT NULL,
    original_topic     TEXT,
    reason             TEXT NOT NULL,
    failure_class      TEXT,
    error              TEXT,
    attempts           INT,
    job_id             UUID REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    source_id          UUID REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    message_key        TEXT,
    payload            BYTEA NOT NULL,
    payload_truncated  BOOLEAN NOT NULL DEFAULT false,
    headers            JSONB NOT NULL DEFAULT '{}',
    message_time       TIMESTAMPTZ,
    recorded_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    status             TEXT NOT NULL DEFAULT 'open',
    resolved_at        TIMESTAMPTZ,
    resolved_by        TEXT,
    resolution         TEXT,
    CONSTRAINT dead_letters_status_check CHECK (status IN ('open', 'replayed', 'discarded')),
    CONSTRAINT dead_letters_payload_len CHECK (octet_length(payload) <= 65536),
    CONSTRAINT dead_letters_position_uidx UNIQUE (topic, kafka_partition, kafka_offset)
);
CREATE INDEX IF NOT EXISTS dead_letters_status_idx ON dead_letters (status, recorded_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS dead_letters_reason_idx ON dead_letters (status, reason);
CREATE INDEX IF NOT EXISTS dead_letters_job_idx ON dead_letters (job_id);
CREATE INDEX IF NOT EXISTS dead_letters_source_idx ON dead_letters (source_id);

-- Audit trail of automatic and administrative reliability actions (stale recovery, DLQ
-- replay and discard).
CREATE TABLE IF NOT EXISTS extraction_events (
    id          BIGSERIAL PRIMARY KEY,
    kind        TEXT NOT NULL,
    job_id      UUID REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    source_id   UUID REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    actor       TEXT NOT NULL,
    detail      JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS extraction_events_job_idx ON extraction_events (job_id, created_at);
CREATE INDEX IF NOT EXISTS extraction_events_kind_idx ON extraction_events (kind, created_at DESC);

-- POST /v1/extractions/{id}/refresh creates a new job; it remembers which one it refreshed
-- (no foreign key: the original may be deleted later).
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS refresh_of UUID;

-- Stale detection looks for queued sources by dispatch time.
CREATE INDEX IF NOT EXISTS extraction_sources_queued_idx ON extraction_sources (dispatched_at)
    WHERE status = 'queued';

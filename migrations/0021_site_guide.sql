-- Phase 15.3: the AI guide of a website report. Additive only.

-- What the website's business is, in the owner's words; makes the advice say why something matters to its customers.
ALTER TABLE sites ADD COLUMN IF NOT EXISTS business TEXT;
ALTER TABLE sites DROP CONSTRAINT IF EXISTS sites_business_len;
ALTER TABLE sites ADD CONSTRAINT sites_business_len CHECK (business IS NULL OR char_length(business) <= 120);

-- Guidance asked for by the owner. Like ai_runs it is both the record and the work queue: the API inserts, the
-- intelligence worker claims with FOR UPDATE SKIP LOCKED and a lease. input holds all the model may see.
CREATE TABLE IF NOT EXISTS site_guide_runs (
    run_id            UUID PRIMARY KEY,
    report_id         UUID NOT NULL REFERENCES site_reports(report_id) ON DELETE CASCADE,
    site_id           UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    owner             TEXT NOT NULL,
    kind              TEXT NOT NULL,
    question          TEXT,
    input             JSONB NOT NULL,
    input_hash        TEXT NOT NULL, -- plan and suggestions: one per report and input
    status            TEXT NOT NULL DEFAULT 'queued',
    attempts          INT  NOT NULL DEFAULT 0,
    max_attempts      INT  NOT NULL,
    next_attempt_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_owner       TEXT,
    lease_expires_at  TIMESTAMPTZ,
    provider          TEXT, -- set by the worker that runs it
    model             TEXT,
    prompt_version    TEXT,
    output            JSONB,
    error_code        TEXT,
    error_class       TEXT,
    error_message     TEXT,
    model_calls       INT  NOT NULL DEFAULT 0,
    input_tokens      BIGINT NOT NULL DEFAULT 0,
    output_tokens     BIGINT NOT NULL DEFAULT 0,
    duration_ms       BIGINT,
    trace_parent      TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ,
    CONSTRAINT site_guide_runs_kind_check CHECK (kind IN ('plan', 'suggestions', 'answer')),
    CONSTRAINT site_guide_runs_question_check CHECK ((kind = 'answer') = (question IS NOT NULL)
        AND (question IS NULL OR char_length(question) BETWEEN 1 AND 300)),
    CONSTRAINT site_guide_runs_status_check CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    CONSTRAINT site_guide_runs_attempts_check CHECK (attempts >= 0 AND max_attempts BETWEEN 1 AND 10),
    CONSTRAINT site_guide_runs_error_len CHECK (error_message IS NULL OR char_length(error_message) <= 1024)
);
CREATE UNIQUE INDEX IF NOT EXISTS site_guide_runs_once_uidx ON site_guide_runs (report_id, kind, input_hash)
    WHERE kind <> 'answer';
-- One open question per report.
CREATE UNIQUE INDEX IF NOT EXISTS site_guide_runs_open_question_uidx ON site_guide_runs (report_id)
    WHERE kind = 'answer' AND status IN ('queued', 'running');
CREATE INDEX IF NOT EXISTS site_guide_runs_due_idx ON site_guide_runs (next_attempt_at) WHERE status = 'queued';
CREATE INDEX IF NOT EXISTS site_guide_runs_lease_idx ON site_guide_runs (lease_expires_at) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS site_guide_runs_report_idx ON site_guide_runs (report_id, created_at);
CREATE INDEX IF NOT EXISTS site_guide_runs_owner_day_idx ON site_guide_runs (owner, created_at) WHERE kind = 'answer';

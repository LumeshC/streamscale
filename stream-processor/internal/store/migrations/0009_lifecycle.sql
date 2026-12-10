-- Phase 10.2: content-addressed stored objects and data lifecycle. Additive only.

-- One row per stored object under extraction/v1/objects/{owner hash}/{sha256}. Result rows
-- reference objects through their key columns; an object no result references and nobody
-- touched for CLEANUP_GRACE_S is deleted by the cleanup job. States: pending (being
-- uploaded), live, deleting (cleanup in progress; a worker that meets it retries later).
CREATE TABLE IF NOT EXISTS extraction_objects (
    object_key          TEXT PRIMARY KEY,
    owner               TEXT NOT NULL,
    sha256              TEXT NOT NULL,
    kind                TEXT NOT NULL,
    size_bytes          BIGINT NOT NULL,
    state               TEXT NOT NULL DEFAULT 'pending',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_referenced_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT extraction_objects_state_check CHECK (state IN ('pending', 'live', 'deleting')),
    CONSTRAINT extraction_objects_kind_check CHECK (kind IN ('raw', 'text', 'structured'))
);
CREATE INDEX IF NOT EXISTS extraction_objects_gc_idx ON extraction_objects (last_referenced_at) WHERE state <> 'deleting';
CREATE INDEX IF NOT EXISTS extraction_objects_owner_idx ON extraction_objects (owner);

-- Reference lookups for the cleanup job.
CREATE INDEX IF NOT EXISTS extraction_results_raw_key_idx ON extraction_results (raw_object_key);
CREATE INDEX IF NOT EXISTS extraction_results_text_key_idx ON extraction_results (text_object_key);
CREATE INDEX IF NOT EXISTS extraction_results_struct_key_idx ON extraction_results (structured_object_key);

-- Raw-file retention clears the reference; the result and its text stay.
ALTER TABLE extraction_results ALTER COLUMN raw_object_key DROP NOT NULL;
ALTER TABLE extraction_results ADD COLUMN IF NOT EXISTS raw_expired_at TIMESTAMPTZ;

-- Jobs deleted by a retention policy or a user deletion say why (shown in logs and reports).
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS delete_reason TEXT;

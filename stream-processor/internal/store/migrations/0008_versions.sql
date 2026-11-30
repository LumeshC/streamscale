-- Phase 10.1: document identity, content versions and change detection. Additive only.
-- Sources and results created before this migration have no document (history starts here).

-- One document per (owner, canonical URL, profile, render, OCR, configuration version).
CREATE TABLE IF NOT EXISTS extraction_documents (
    document_id     UUID PRIMARY KEY,
    owner           TEXT NOT NULL,
    document_key    TEXT NOT NULL,             -- sha256 hex of the identity fields
    canonical_url   TEXT NOT NULL,
    profile         TEXT NOT NULL,
    render_mode     TEXT NOT NULL,
    ocr             BOOLEAN NOT NULL,
    config_version  TEXT NOT NULL,
    latest_version  INT  NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_checked_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS extraction_documents_key_uidx ON extraction_documents (owner, document_key);
CREATE INDEX IF NOT EXISTS extraction_documents_owner_idx ON extraction_documents (owner, updated_at DESC);

-- A new version only when the normalized content changes. Rows survive job deletion
-- (source_id becomes NULL: the history keeps the hash, dates and change summary).
CREATE TABLE IF NOT EXISTS extraction_versions (
    document_id         UUID NOT NULL REFERENCES extraction_documents(document_id) ON DELETE CASCADE,
    version             INT  NOT NULL,
    source_id           UUID REFERENCES extraction_sources(source_id) ON DELETE SET NULL,
    normalized_hash     TEXT NOT NULL,
    raw_hash            TEXT NOT NULL,
    extracted_at        TIMESTAMPTZ NOT NULL,
    connector_name      TEXT NOT NULL,
    connector_version   TEXT NOT NULL,
    config_version      TEXT NOT NULL,
    normalizer_version  TEXT NOT NULL,
    change_kind         TEXT NOT NULL,
    change_summary      JSONB NOT NULL DEFAULT '{}'::jsonb,
    checks              INT  NOT NULL DEFAULT 1,   -- extractions that found this exact content
    last_checked_at     TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (document_id, version),
    CONSTRAINT extraction_versions_kind_check CHECK (change_kind IN ('first', 'changed')),
    CONSTRAINT extraction_versions_hash_fmt CHECK (normalized_hash ~ '^sha256:[0-9a-f]{64}$')
);
CREATE INDEX IF NOT EXISTS extraction_versions_source_idx ON extraction_versions (source_id);

ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS document_key TEXT;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS canonical_url TEXT;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS config_version TEXT;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS refresh BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS document_id UUID
    REFERENCES extraction_documents(document_id) ON DELETE SET NULL;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS version INT;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS change_kind TEXT;
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS reused_from_source_id UUID;  -- no FK: provenance only
ALTER TABLE extraction_sources ADD COLUMN IF NOT EXISTS joined_source_id UUID;       -- the in-flight source it waits for
ALTER TABLE extraction_sources DROP CONSTRAINT IF EXISTS extraction_sources_change_kind_check;
ALTER TABLE extraction_sources ADD CONSTRAINT extraction_sources_change_kind_check
    CHECK (change_kind IS NULL OR change_kind IN ('first', 'changed', 'unchanged', 'reused'));
ALTER TABLE extraction_sources DROP CONSTRAINT IF EXISTS extraction_sources_status_check;
ALTER TABLE extraction_sources ADD CONSTRAINT extraction_sources_status_check CHECK (status IN
    ('pending_dispatch', 'queued', 'running', 'retry_scheduled', 'succeeded', 'failed', 'cancelled', 'waiting'));
CREATE INDEX IF NOT EXISTS extraction_sources_doc_active_idx ON extraction_sources (document_key, created_at)
    WHERE status IN ('pending_dispatch', 'queued', 'running', 'retry_scheduled');
CREATE INDEX IF NOT EXISTS extraction_sources_waiting_idx ON extraction_sources (joined_source_id)
    WHERE status = 'waiting';
CREATE INDEX IF NOT EXISTS extraction_sources_doc_version_idx ON extraction_sources (document_id, version, completed_at DESC);

-- Normalized content: hash and snapshot (paragraphs with volatile tokens masked, selected
-- metadata, structured data, canonical links) for change detection and comparison.
ALTER TABLE extraction_results ADD COLUMN IF NOT EXISTS normalized_hash TEXT;
ALTER TABLE extraction_results ADD COLUMN IF NOT EXISTS normalized JSONB;

-- 'waiting' (joined to an in-flight extraction) counts as started.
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
           count(*) FILTER (WHERE attempts > 0 OR status IN ('running', 'retry_scheduled', 'waiting'))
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

-- Copy a source's stored result (and links) to another source: a reused or joined
-- extraction shares the original's result and stored objects instead of fetching again.
CREATE OR REPLACE FUNCTION extraction_copy_result(p_from UUID, p_to UUID) RETURNS VOID
LANGUAGE plpgsql AS $$
DECLARE
    v_job UUID;
BEGIN
    SELECT job_id INTO v_job FROM extraction_sources WHERE source_id = p_to;
    INSERT INTO extraction_results (source_id, job_id, attempt, schema_version, status, source_type, content_type,
            profile, title, text_excerpt, text_length, structured_data, metadata, warnings, link_count, content_hash,
            bytes_fetched, raw_object_key, result_object_key, text_object_key, structured_object_key, connector_name,
            connector_version, extracted_at, search_text, search_tsv, normalized_hash, normalized)
    SELECT p_to, v_job, attempt, schema_version, status, source_type, content_type,
            profile, title, text_excerpt, text_length, structured_data, metadata, warnings, link_count, content_hash,
            bytes_fetched, raw_object_key, result_object_key, text_object_key, structured_object_key, connector_name,
            connector_version, extracted_at, search_text, search_tsv, normalized_hash, normalized
      FROM extraction_results WHERE source_id = p_from
    ON CONFLICT (source_id) DO NOTHING;
    INSERT INTO extracted_links (source_id, position, url, anchor_text, rel, kind)
    SELECT p_to, position, url, anchor_text, rel, kind FROM extracted_links WHERE source_id = p_from
    ON CONFLICT DO NOTHING;
END;
$$;

-- Complete the sources waiting for p_leader once it reached a terminal state, in the
-- leader's transaction. Returns the completed followers (for their outcome events).
CREATE OR REPLACE FUNCTION extraction_complete_followers(p_leader UUID)
RETURNS TABLE (follower_id UUID, follower_job UUID, follower_status TEXT, job_status TEXT)
LANGUAGE plpgsql AS $$
DECLARE
    l extraction_sources%ROWTYPE;
    f RECORD;
    v_status TEXT;
BEGIN
    SELECT * INTO l FROM extraction_sources WHERE source_id = p_leader;
    IF NOT FOUND OR l.status NOT IN ('succeeded', 'failed') THEN
        RETURN;
    END IF;
    FOR f IN SELECT s.source_id, s.job_id FROM extraction_sources s
              WHERE s.joined_source_id = p_leader AND s.status = 'waiting'
              ORDER BY s.source_id FOR UPDATE LOOP
        IF l.status = 'succeeded' THEN
            PERFORM extraction_copy_result(p_leader, f.source_id);
            UPDATE extraction_sources SET status = 'succeeded', source_type = l.source_type,
                   content_type = l.content_type, final_url = l.final_url, document_id = l.document_id,
                   version = l.version, change_kind = 'reused', reused_from_source_id = p_leader,
                   completed_at = now(), updated_at = now()
             WHERE source_id = f.source_id;
        ELSE
            UPDATE extraction_sources SET status = 'failed', last_error_code = l.last_error_code,
                   last_error_class = l.last_error_class,
                   last_error_message = left('the extraction this URL joined failed: ' ||
                                             coalesce(l.last_error_message, l.last_error_code), 1024),
                   reused_from_source_id = p_leader, completed_at = now(), updated_at = now()
             WHERE source_id = f.source_id;
        END IF;
        v_status := extraction_recompute_job(f.job_id);
        follower_id := f.source_id;
        follower_job := f.job_id;
        follower_status := l.status;
        job_status := v_status;
        RETURN NEXT;
    END LOOP;
END;
$$;

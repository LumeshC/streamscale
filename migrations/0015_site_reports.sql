-- Phase 13: websites and their reports. Additive only.

-- A website a user added. host is the start address's host without "www.".
CREATE TABLE IF NOT EXISTS sites (
    site_id     UUID PRIMARY KEY,
    owner       TEXT NOT NULL,
    url         TEXT NOT NULL,
    host        TEXT NOT NULL,
    name        TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT sites_owner_host_uq UNIQUE (owner, host),
    CONSTRAINT sites_url_len CHECK (char_length(url) <= 2048),
    CONSTRAINT sites_name_len CHECK (char_length(name) BETWEEN 1 AND 100)
);

-- One scan of a website. host may change once, when the start page redirects to another host.
CREATE TABLE IF NOT EXISTS site_reports (
    report_id     UUID PRIMARY KEY,
    site_id       UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    owner         TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'running',
    end_reason    TEXT,
    host          TEXT NOT NULL,
    page_limit    INTEGER NOT NULL,
    batches       INTEGER NOT NULL DEFAULT 0,
    truncated     BOOLEAN NOT NULL DEFAULT false,
    request_id    TEXT,
    summary       JSONB, -- written when the report ends: findings per check, speed, sizes
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    deadline_at   TIMESTAMPTZ NOT NULL,
    completed_at  TIMESTAMPTZ,
    CONSTRAINT site_reports_status_check CHECK (status IN ('running', 'completed', 'cancelled', 'failed')),
    CONSTRAINT site_reports_end_check CHECK ((status = 'running') = (completed_at IS NULL)),
    CONSTRAINT site_reports_limit_check CHECK (page_limit BETWEEN 1 AND 1000)
);
CREATE INDEX IF NOT EXISTS site_reports_site_idx ON site_reports (site_id, created_at DESC);
-- One running report per website, also when two requests arrive together.
CREATE UNIQUE INDEX IF NOT EXISTS site_reports_running_uidx ON site_reports (site_id) WHERE status = 'running';

-- Every address a report knows: what was read and what is still to be read. url_key identifies an
-- address within the website (no scheme, "www.", fragment or tracking parameters); path_key is the
-- same without parameters. depth is the number of clicks from the start page (NULL: only in a sitemap).
CREATE TABLE IF NOT EXISTS site_report_pages (
    page_id       BIGSERIAL PRIMARY KEY,
    report_id     UUID NOT NULL REFERENCES site_reports(report_id) ON DELETE CASCADE,
    url           TEXT NOT NULL,
    url_key       TEXT NOT NULL,
    path_key      TEXT NOT NULL,
    kind          TEXT NOT NULL,
    depth         INTEGER,
    status        TEXT NOT NULL DEFAULT 'pending',
    source_id     UUID,
    http_status   INTEGER,
    final_url     TEXT,
    content_type  TEXT,
    title         TEXT,
    fetch_ms      INTEGER,
    bytes         BIGINT,
    error_code    TEXT,
    redirects     INTEGER,  -- redirects followed until the answer
    facts         JSONB,    -- what the checks look at (worker: connectors/audit.py)
    links_in      INTEGER NOT NULL DEFAULT 0, -- pages of the website that link here
    linked_from   BIGINT[] NOT NULL DEFAULT '{}', -- the first of them
    read_at       TIMESTAMPTZ,
    CONSTRAINT site_report_pages_kind_check CHECK (kind IN ('page', 'file', 'sitemap', 'probe')),
    CONSTRAINT site_report_pages_status_check
        CHECK (status IN ('pending', 'reading', 'read', 'redirect', 'external', 'failed', 'not_read'))
);
-- Hashed: addresses can be longer than an index entry may be.
CREATE UNIQUE INDEX IF NOT EXISTS site_report_pages_key_uidx ON site_report_pages (report_id, md5(url_key), kind);
CREATE INDEX IF NOT EXISTS site_report_pages_open_idx ON site_report_pages (report_id, status) WHERE status IN ('pending', 'reading');

-- What the checks found, written once when the report ends. page_id is NULL for the website as a whole.
CREATE TABLE IF NOT EXISTS site_report_findings (
    finding_id    BIGSERIAL PRIMARY KEY,
    report_id     UUID NOT NULL REFERENCES site_reports(report_id) ON DELETE CASCADE,
    check_id      TEXT NOT NULL,
    severity      TEXT NOT NULL,
    page_id       BIGINT REFERENCES site_report_pages(page_id) ON DELETE CASCADE,
    details       JSONB NOT NULL DEFAULT '{}',
    CONSTRAINT site_report_findings_severity_check CHECK (severity IN ('problem', 'warning', 'info'))
);
CREATE INDEX IF NOT EXISTS site_report_findings_idx ON site_report_findings (report_id, finding_id);
CREATE INDEX IF NOT EXISTS site_report_findings_page_idx ON site_report_findings (page_id);

-- Pages are read by ordinary extraction jobs. These jobs never show up in the user's own lists or
-- search, and are purged as soon as the report has taken over what it needs.
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS purpose TEXT NOT NULL DEFAULT 'user';
ALTER TABLE extraction_jobs ADD COLUMN IF NOT EXISTS report_id UUID;
ALTER TABLE extraction_jobs DROP CONSTRAINT IF EXISTS extraction_jobs_purpose_check;
ALTER TABLE extraction_jobs ADD CONSTRAINT extraction_jobs_purpose_check CHECK (purpose IN ('user', 'site_report'));
CREATE INDEX IF NOT EXISTS extraction_jobs_report_idx ON extraction_jobs (report_id) WHERE report_id IS NOT NULL;

-- Phase 15.2: regular checks of websites, outages and weekly summaries. Additive only.

-- Whether a website is checked, and what the last check found. No row: never switched on.
CREATE TABLE IF NOT EXISTS site_monitors (
    site_id         UUID PRIMARY KEY REFERENCES sites(site_id) ON DELETE CASCADE,
    enabled         BOOLEAN NOT NULL,
    since           TIMESTAMPTZ NOT NULL, -- switched on (the last time)
    next_check_at   TIMESTAMPTZ NOT NULL,
    next_report_at  TIMESTAMPTZ NOT NULL, -- the next weekly report
    last_check_at   TIMESTAMPTZ,
    last_result     TEXT,
    http_status     INTEGER,
    error_code      TEXT,
    response_ms     INTEGER,
    cert_expires_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS site_monitors_check_idx ON site_monitors (next_check_at) WHERE enabled;
CREATE INDEX IF NOT EXISTS site_monitors_report_idx ON site_monitors (next_report_at) WHERE enabled;

-- One row per check; deleted after 35 days.
CREATE TABLE IF NOT EXISTS site_checks (
    site_id      UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    at           TIMESTAMPTZ NOT NULL,
    result       TEXT NOT NULL, -- unknown: StreamScale cannot tell
    http_status  INTEGER,
    error_code   TEXT,
    response_ms  INTEGER,
    PRIMARY KEY (site_id, at),
    CONSTRAINT site_checks_result_check CHECK (result IN ('up', 'down', 'unknown'))
);
CREATE INDEX IF NOT EXISTS site_checks_at_idx ON site_checks (at);

-- Checks in a row that found the website down; deleted after 13 months.
CREATE TABLE IF NOT EXISTS site_outages (
    outage_id    BIGSERIAL PRIMARY KEY,
    site_id      UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    started_at   TIMESTAMPTZ NOT NULL, -- the first failed check
    last_down_at TIMESTAMPTZ NOT NULL, -- the last one
    ended_at     TIMESTAMPTZ,          -- the first successful check after it
    end_known    BOOLEAN NOT NULL DEFAULT true, -- false: checks were missing, ended_at is the last failed check
    checks       INTEGER NOT NULL DEFAULT 1,
    http_status  INTEGER, -- of the first failed check
    error_code   TEXT,
    CONSTRAINT site_outages_order_check CHECK (last_down_at >= started_at AND ended_at >= last_down_at)
);
CREATE INDEX IF NOT EXISTS site_outages_site_idx ON site_outages (site_id, started_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS site_outages_open_uidx ON site_outages (site_id) WHERE ended_at IS NULL;

-- One row per website and week; digest is written when the week's report has ended.
CREATE TABLE IF NOT EXISTS site_weeks (
    site_id      UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    from_at      TIMESTAMPTZ NOT NULL,
    to_at        TIMESTAMPTZ NOT NULL,
    report_id    UUID REFERENCES site_reports(report_id) ON DELETE SET NULL,
    digest       JSONB,
    PRIMARY KEY (site_id, from_at)
);
CREATE INDEX IF NOT EXISTS site_weeks_report_idx ON site_weeks (report_id);
CREATE INDEX IF NOT EXISTS site_weeks_open_idx ON site_weeks (site_id) WHERE digest IS NULL;

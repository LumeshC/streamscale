-- Phase 14.2: visits of websites and their daily totals. Additive only.

-- Single visits; deleted after a few days (SITE_VISITS_RETENTION_DAYS).
CREATE TABLE IF NOT EXISTS site_events (
    event_id     UUID PRIMARY KEY, -- a repeated delivery has the same one
    site_id      UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    at           TIMESTAMPTZ NOT NULL,
    kind         TEXT NOT NULL, -- pageview, action, consent
    path         TEXT NOT NULL,
    entry        BOOLEAN NOT NULL, -- came from outside the website; also true for the consent given on that page
    referrer     TEXT NOT NULL DEFAULT '',
    utm_source   TEXT NOT NULL DEFAULT '',
    utm_medium   TEXT NOT NULL DEFAULT '',
    utm_campaign TEXT NOT NULL DEFAULT '',
    device       TEXT NOT NULL,
    browser      TEXT NOT NULL,
    country      TEXT NOT NULL DEFAULT '', -- '': unknown
    action       TEXT NOT NULL DEFAULT '',
    visitor      BYTEA, -- hash of the cookie; NULL: no consent
    new_visitor  BOOLEAN NOT NULL DEFAULT false, -- the cookie was set just before
    CONSTRAINT site_events_kind_check CHECK (kind IN ('pageview', 'action', 'consent')),
    CONSTRAINT site_events_visitor_check CHECK (octet_length(visitor) = 16)
);
CREATE INDEX IF NOT EXISTS site_events_site_at_idx ON site_events (site_id, at);

-- Totals per website and day in the website's time zone. Dimension 'total' has the single value ''.
-- The 1,000 most viewed values of a dimension are kept; the others are one row with rest = true.
CREATE TABLE IF NOT EXISTS site_daily (
    site_id      UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    day          DATE NOT NULL,
    dimension    TEXT NOT NULL,
    value        TEXT NOT NULL,
    rest         BOOLEAN NOT NULL DEFAULT false,
    views        BIGINT NOT NULL,  -- page views; for dimension 'action': how often it happened
    visitors     INTEGER NOT NULL, -- different visitors who agreed to the cookie
    new_visitors INTEGER NOT NULL DEFAULT 0, -- only for 'total'
    PRIMARY KEY (site_id, day, dimension, rest, value)
);

-- Days whose totals have to be computed (again). version counts the changes, so that a change during
-- the computation is noticed.
CREATE TABLE IF NOT EXISTS site_days_changed (
    site_id  UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    day      DATE NOT NULL,
    version  BIGINT NOT NULL DEFAULT 1,
    due_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (site_id, day)
);
CREATE INDEX IF NOT EXISTS site_days_changed_due_idx ON site_days_changed (due_at);

-- Every visit once per dimension it counts for; '' is an unknown country or referrer. is_view: counts as a
-- view there. A consent is no view, but names a visitor of that page. With a fixed dimension, PostgreSQL
-- reads only that part.
CREATE OR REPLACE VIEW site_event_values AS
SELECT 'page'::text AS dimension, site_id, at, visitor, path AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action'
UNION ALL
SELECT 'entry'::text AS dimension, site_id, at, visitor, path AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action' AND entry
UNION ALL
SELECT 'referrer'::text AS dimension, site_id, at, visitor, referrer AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action' AND entry
UNION ALL
SELECT 'source'::text AS dimension, site_id, at, visitor, utm_source AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action' AND utm_source <> ''
UNION ALL
SELECT 'medium'::text AS dimension, site_id, at, visitor, utm_medium AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action' AND utm_medium <> ''
UNION ALL
SELECT 'campaign'::text AS dimension, site_id, at, visitor, utm_campaign AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action' AND utm_campaign <> ''
UNION ALL
SELECT 'country'::text AS dimension, site_id, at, visitor, country AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action'
UNION ALL
SELECT 'device'::text AS dimension, site_id, at, visitor, device AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action'
UNION ALL
SELECT 'browser'::text AS dimension, site_id, at, visitor, browser AS value, kind = 'pageview' AS is_view
  FROM site_events WHERE kind <> 'action'
UNION ALL
SELECT 'action'::text AS dimension, site_id, at, visitor, action AS value, true AS is_view
  FROM site_events WHERE kind = 'action';

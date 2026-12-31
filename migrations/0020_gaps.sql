-- Closing gaps of Phases 14 and 15.2. Additive only.

ALTER TABLE sites
    -- How many visits were stored on visits_day (UTC), and when one was last left out because of the daily limit.
    ADD COLUMN IF NOT EXISTS visits_day DATE,
    ADD COLUMN IF NOT EXISTS visits_today INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS visits_limited_at TIMESTAMPTZ,
    -- What the start page must contain to count as reachable; null: only its answer counts.
    ADD COLUMN IF NOT EXISTS expected_text TEXT;

-- When the regular checks of a website were switched on: other times are not "not made".
CREATE TABLE IF NOT EXISTS site_watches (
    site_id  UUID NOT NULL REFERENCES sites(site_id) ON DELETE CASCADE,
    from_at  TIMESTAMPTZ NOT NULL,
    to_at    TIMESTAMPTZ, -- null: still on
    PRIMARY KEY (site_id, from_at)
);
CREATE UNIQUE INDEX IF NOT EXISTS site_watches_open_uidx ON site_watches (site_id) WHERE to_at IS NULL;

INSERT INTO site_watches (site_id, from_at)
SELECT site_id, since FROM site_monitors WHERE enabled
    ON CONFLICT DO NOTHING;

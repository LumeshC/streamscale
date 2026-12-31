-- Phase 14.1: visitor tracking settings of a website. Additive only.

ALTER TABLE sites
    -- Public: it is in the line the owner adds to the website. 32 hexadecimal digits, random per row.
    ADD COLUMN IF NOT EXISTS tracking_key TEXT NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    ADD COLUMN IF NOT EXISTS tracking BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS time_zone TEXT NOT NULL DEFAULT 'UTC',
    ADD COLUMN IF NOT EXISTS last_visit_at TIMESTAMPTZ;

CREATE UNIQUE INDEX IF NOT EXISTS sites_tracking_key_uidx ON sites (tracking_key);

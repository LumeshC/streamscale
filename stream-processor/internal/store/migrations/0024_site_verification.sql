-- P0-2: who has shown that they control a website. Additive only.
--
-- One row per owner and host, kept when the website is removed from the list (deleted with the account), so that
-- removing and adding it again neither changes the code nor gives another free report. Until verified_at is set or
-- while grace_until lies ahead, a website has every feature; otherwise one report of at most 25 pages and no
-- regular checks.
CREATE TABLE IF NOT EXISTS site_verifications (
    owner           TEXT NOT NULL,
    host            TEXT NOT NULL,
    -- Public: the owner puts it on the website. 32 hexadecimal digits, random per row.
    token           TEXT NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    verified_at     TIMESTAMPTZ,
    method          TEXT,
    grace_until     TIMESTAMPTZ, -- websites added before P0-2 keep everything until then
    free_report_at  TIMESTAMPTZ, -- the one report of an unverified website was started
    checked_at      TIMESTAMPTZ,
    check_error     TEXT,
    PRIMARY KEY (owner, host),
    CONSTRAINT site_verifications_method_check CHECK (method IN ('dns', 'meta', 'file', 'operator')),
    CONSTRAINT site_verifications_verified_check CHECK ((verified_at IS NULL) = (method IS NULL)),
    CONSTRAINT site_verifications_error_len CHECK (char_length(check_error) <= 200)
);
CREATE UNIQUE INDEX IF NOT EXISTS site_verifications_token_uidx ON site_verifications (token);

-- Websites already in lists: 14 days to verify. Admins' and service keys' websites count as verified.
INSERT INTO site_verifications (owner, host, grace_until)
SELECT DISTINCT owner, host, now() + interval '14 days' FROM sites
ON CONFLICT (owner, host) DO NOTHING;

UPDATE site_verifications v SET verified_at = now(), method = 'operator', grace_until = NULL
WHERE v.verified_at IS NULL AND (v.owner LIKE 'key:%'
    OR EXISTS (SELECT 1 FROM users u WHERE 'user:' || u.user_id::text = v.owner AND u.role = 'admin'));

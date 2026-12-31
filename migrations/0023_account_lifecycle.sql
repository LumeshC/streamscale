-- P0-1: account lifecycle. People sign up themselves and verify their email address; everyone can
-- change their password and reset it by email. Additive: existing accounts were made by an admin and
-- count as verified.

ALTER TABLE users ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN IF NOT EXISTS password_changed_at TIMESTAMPTZ;
UPDATE users SET email_verified_at = created_at WHERE email_verified_at IS NULL;

-- Links sent by email. Only the SHA-256 of a token is stored; a token works once and until it expires.
CREATE TABLE IF NOT EXISTS account_tokens (
    token_hash  BYTEA PRIMARY KEY,
    user_id     UUID NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    purpose     TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    CONSTRAINT account_tokens_purpose_check CHECK (purpose IN ('verify', 'reset')),
    CONSTRAINT account_tokens_hash_len CHECK (octet_length(token_hash) = 32)
);
CREATE INDEX IF NOT EXISTS account_tokens_user_idx ON account_tokens (user_id, purpose);
CREATE INDEX IF NOT EXISTS account_tokens_expiry_idx ON account_tokens (expires_at);
-- Unverified sign-ups are removed after a week (see the API's cleanup).
CREATE INDEX IF NOT EXISTS users_unverified_idx ON users (created_at) WHERE email_verified_at IS NULL;

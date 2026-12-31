-- Phase 15.3 fixes: when a plan or suggestions were last asked for, for the daily limit per user. Additive only.
-- Returning one that is already made costs no model time and does not count; making or remaking one does.
ALTER TABLE site_guide_runs ADD COLUMN IF NOT EXISTS asked_at TIMESTAMPTZ;
UPDATE site_guide_runs SET asked_at = created_at WHERE asked_at IS NULL AND kind <> 'answer';
CREATE INDEX IF NOT EXISTS site_guide_runs_owner_asked_idx ON site_guide_runs (owner, asked_at) WHERE kind <> 'answer';

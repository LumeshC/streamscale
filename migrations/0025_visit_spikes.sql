-- P2-6: when one network last sent a website most of its visits. The network itself is not stored. Additive only.
ALTER TABLE sites
    ADD COLUMN IF NOT EXISTS visits_spike_at TIMESTAMPTZ;

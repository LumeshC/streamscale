-- Phase 12.1: finished analytics windows are computed from the stored events, so several stream
-- processors (and restarts) give the same totals as one.
CREATE INDEX IF NOT EXISTS events_ts_idx ON events (ts);

-- One row. closed_until: every window whose end plus the allowed lateness is at or before this
-- database time has been computed, from the events ingested until then. The row lock also
-- elects the processor that computes.
CREATE TABLE IF NOT EXISTS analytics_window_state (
    id           BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    closed_until TIMESTAMPTZ NOT NULL
);

-- Existing database: start 10 minutes before the last window the in-memory engine closed, which
-- covers the windows it still held in memory when it stopped.
INSERT INTO analytics_window_state (closed_until)
SELECT COALESCE((SELECT max(closed_at) FROM metrics_windows) - interval '10 minutes', now())
ON CONFLICT DO NOTHING;

-- Phase 11.3: AI runs remember the trace that queued them (W3C traceparent), so a run executed
-- later continues the extraction's trace. Additive; NULL for runs queued before.
ALTER TABLE ai_runs ADD COLUMN IF NOT EXISTS trace_parent TEXT;
ALTER TABLE ai_runs DROP CONSTRAINT IF EXISTS ai_runs_trace_parent_len;
ALTER TABLE ai_runs ADD CONSTRAINT ai_runs_trace_parent_len CHECK (trace_parent IS NULL OR length(trace_parent) <= 128);

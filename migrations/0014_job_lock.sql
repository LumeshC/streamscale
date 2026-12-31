-- Phase 12.4: extraction_recompute_job locks the job row FOR NO KEY UPDATE instead of FOR UPDATE.
-- A worker saving a result first inserts rows that reference the job (results, versions), which
-- takes a KEY SHARE lock on the job row; FOR UPDATE conflicts with that, so two workers finishing
-- sources of the same job deadlocked (one aborted after deadlock_timeout, then backed off 10 s).
-- FOR NO KEY UPDATE still serializes the recomputes of one job but not with key-share locks.
-- Load test 2026-12-12: 74 deadlocks in 30 minutes; 6 workers were 5x slower than 1.
CREATE OR REPLACE FUNCTION extraction_recompute_job(p_job_id UUID) RETURNS TEXT
LANGUAGE plpgsql AS $$
DECLARE
    v_total INT;
    v_ok INT;
    v_fail INT;
    v_started INT;
    v_status TEXT;
    v_current TEXT;
BEGIN
    SELECT source_count, status INTO v_total, v_current FROM extraction_jobs WHERE job_id = p_job_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF v_current = 'deleting' THEN
        RETURN v_current;
    END IF;
    SELECT count(*) FILTER (WHERE status = 'succeeded'),
           count(*) FILTER (WHERE status = 'failed'),
           count(*) FILTER (WHERE attempts > 0 OR status IN ('running', 'retry_scheduled', 'waiting'))
      INTO v_ok, v_fail, v_started
      FROM extraction_sources WHERE job_id = p_job_id;
    v_status := CASE
        WHEN v_ok + v_fail = v_total AND v_fail = 0 THEN 'succeeded'
        WHEN v_ok + v_fail = v_total AND v_ok = 0 THEN 'failed'
        WHEN v_ok + v_fail = v_total THEN 'partially_succeeded'
        WHEN v_started > 0 OR v_ok + v_fail > 0 THEN 'running'
        ELSE 'queued'
    END;
    UPDATE extraction_jobs
       SET status = v_status,
           succeeded_count = v_ok,
           failed_count = v_fail,
           completed_at = CASE WHEN v_ok + v_fail = v_total THEN COALESCE(completed_at, now()) ELSE NULL END,
           updated_at = now()
     WHERE job_id = p_job_id;
    RETURN v_status;
END;
$$;

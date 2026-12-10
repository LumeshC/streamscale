-- Event retention: indexes no query uses. They cost about a third of the event tables' disk
-- space and a write per event. Dropping an index returns its space at once; no rows change.
--
-- Idempotency (ON CONFLICT (event_id)) is enforced by the primary key events_pkey; the Phase 2
-- index on the same column only duplicated it.
DROP INDEX IF EXISTS events_idempotency_event_id_uidx;
DROP INDEX IF EXISTS events_user_ts_idx;
DROP INDEX IF EXISTS events_type_ts_idx;
DROP INDEX IF EXISTS processing_status_event_id_idx;

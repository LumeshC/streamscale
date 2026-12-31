# Event retention

The event pipeline stored every raw event forever. Measured on 2026-12-10: 13.8 million events,
9 GB in `events` and `processing_status`, on a 40 GB Docker disk.

`EVENTS_RETENTION_DAYS=N` (in `.env`, applied by `make up`) deletes raw events after N days. The
default `0` keeps everything. Deleted events cannot be restored.

| Data | With retention on |
|---|---|
| `events` | deleted N days after they were stored (`ingested_at`) |
| `processing_status` | deleted N days after the last update, except failed events (`dlq`), which are kept |
| `metrics_windows` (historical charts) | kept |
| Kafka topic `events` | kept for 1 day instead of 7, in 1-hour segments |
| Extraction and AI data | not affected (see [phase-10.md](phase-10.md#data-lifecycle-102)) |

API queries further back than N days return only what is left: `/v1/demo/metrics/latency` finds no events
and `/v1/demo/errors` counts no processed or duplicate events, so its `error_rate` is too high there.

## How it works

The stream processor runs the cleanup 30 s after it starts and then every
`EVENTS_CLEANUP_INTERVAL_S` (3600). It deletes the oldest rows first, 5000 per statement, with a
50 ms pause in between. With several processors, a PostgreSQL advisory lock lets one clean up at
a time. A run that fails or is interrupted keeps what it deleted; the next run continues.

**Why at least 2 days:** duplicates are recognised by the stored `event_id`. If PostgreSQL dropped
an event that Kafka can still redeliver, it would be stored and counted again. So `kafka-init`
shortens the topic to 1 day when retention is on, and the processor refuses to start with 1 day,
a negative number or a typo. Outside Compose, set the topic's `retention.ms` yourself.

**The cost:** events the processor has not read within about a day are lost. `KafkaConsumerLagHigh`
and `EventProcessorStalled` warn long before that (monitoring profile).

Setting the value back to `0` stops the deletion and restores Kafka's default on the next `make up`.

## Disk space

Deleting rows lets PostgreSQL reuse the space but does not shrink its files. After the first
cleanup of a large backlog, run this once:

```bash
make compact-events
```

It stops the stream processor, rewrites both tables and starts the processor again. Kafka holds
new events meanwhile. API queries on these tables wait. It needs free disk space for a copy of the
remaining rows.

Migration `0012_event_retention.sql` also drops four indexes (2.9 GB here), with retention on or
off. `events_idempotency_event_id_uidx` duplicated the primary key, which still rejects
duplicates; no query used `events_user_ts_idx`, `events_type_ts_idx` or
`processing_status_event_id_idx`. To get one back, run its `CREATE INDEX` from migration 0001 or 0002.

## Monitoring

Metrics `streamscale_event_retention_runs_total` and `streamscale_event_retention_deleted_total`,
a panel on the event pipeline dashboard, the alert `EventRetentionFailing`, and the processor's
log line `event retention finished`.

## Live run (2026-12-10, `EVENTS_RETENTION_DAYS=2`)

- Migration 0012: free disk space 6.1 GB → 8.6 GB.
- First cleanup: 11,393,523 events and 8,162,129 processing records in 4 min 59 s, while events
  kept being processed. No expired row was left.
- `make compact-events`: 22 s; `events` 611 MB, `processing_status` 493 MB. The processor then
  caught up to lag 0 with no failed or duplicate events.
- Docker disk: 83 % → 63 % used (13.5 GB free).
- Kafka offsets restarted when Kafka was recreated on 2026-12-09, so new events overwrite old
  `processing_status` rows with the same topic, partition and offset. Those rows count as current.

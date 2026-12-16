# Phase 3 — Real-time stream analytics (windowing)

> **Changed in Phase 12.1.** Windows are computed from the stored events instead of one process's memory,
> so several processors, restarts and late events all give correct totals.

## Architecture

```
Kafka events → stream-processor (validate, idempotent persist) → PostgreSQL events
                     └─ every 2 s, one processor at a time:
                        finished windows ← SQL over events → metrics_windows (upsert)
                              ├── tumbling 1s   (events/sec)
                              ├── tumbling 1m   (per-minute metrics)
                              └── sliding 5m/1m (smoothed rates)
```

`store.Windows` (`stream-processor/internal/store/windows.go`) computes the windows and
`analytics.Closer` calls it. The original in-memory engine (`MemoryEngine`, behind the `Engine` and
`Sink` interfaces in `pkg/analytics`) no longer runs in the service. It is kept as the reference the
end-to-end test compares against, and for `make bench`.

## Metrics

| Metric | Source |
|---|---|
| Events per second | `event_count / window_seconds` (1s tumbling) |
| Events per minute | `event_count / window_minutes` |
| Purchases per minute | `purchase_count / window_minutes` |
| Revenue per minute | window purchase sum / window minutes |
| Payment success rate | successes / (successes + failures) |
| Payment failure rate | failures / (successes + failures) |
| Active users | distinct `user_id` in the window |
| Events by region | histogram map |
| Events by event type | histogram map |

Raw counts are stored; rates are derived at close time.

## Windowing strategy

### Tumbling

Half-open intervals `[start, end)` with `end = start + size`, starts aligned to size.

Defaults:

- `eps_1s` — size 1s
- `metrics_1m` — size 1m

### Sliding

Size S, slide D. An event at time `t` updates every window whose start is aligned to D
and whose interval contains `t`.

Default:

- `metrics_5m_slide_1m` — size 5m, slide 1m (up to 5 overlapping windows)

## Time semantics

| Concept | Choice |
|---|---|
| Time domain | **Event time** (`event.timestamp`) |
| Window close | When the database clock passes `window.end + allowed lateness` |
| Lateness default | 30s (`ANALYTICS_ALLOWED_LATENESS_MS`) |
| Late events | Added: the finished windows they belong to are computed again |
| Oldest event that still counts | 7 days, or one hour less than the event retention if that is shorter |

Windows close by the database clock, so they also close when no new events arrive, and the processors'
own clocks do not matter.

## State management

| State | Where | Lifetime |
|---|---|---|
| Progress (`closed_until`) | PostgreSQL `analytics_window_state`, one row | Durable; its row lock also decides which processor computes |
| Windows | PostgreSQL `metrics_windows` | Durable, upsert by `(spec_name, start, end)` |

- **Duplicates:** `events` holds each `event_id` once, so a redelivered event cannot count twice.
- **Restarts and outages:** the next run continues from `closed_until`, in steps of 5 minutes.
- **Deleted events:** a recount never lowers a stored total, and windows about as old as the event
  retention are not computed, so deleting raw events cannot change history.

## Tradeoffs

| Decision | Benefit | Cost |
|---|---|---|
| Compute from stored events | Correct with any number of processors and after restarts | One more index on `events`, and reads every 2 s |
| Database clock closes windows | No per-process watermark | After a processor backlog, windows first appear incomplete and are corrected as events arrive |
| Exact distinct users | Precise counts | Sorting per window in PostgreSQL |

## Configuration

| Variable | Default |
|---|---|
| `ANALYTICS_ENABLED` | `true` |
| `ANALYTICS_ALLOWED_LATENESS_MS` | `30000` |

## Benchmarks

Measure pure engine overhead (no Kafka/Postgres):

```bash
go test ./stream-processor/internal/analytics -bench=BenchmarkOnEvent -benchmem -count=3
```

Record results under `docs/benchmarks/` when publishing numbers. Do not claim
system-wide throughput from this microbenchmark alone.

## Out of scope

Redis hot state, Flink, analytics HTTP API, dashboard, Kubernetes, AWS.

# Operations guide

Day-to-day running of StreamScale: what to watch, routine tasks, scaling and maintenance. For things
going wrong see the [incident guide](incidents.md); for backups the [backup guide](backup.md).

## What to watch

| Signal | Where | Healthy |
|---|---|---|
| Service health | `make status` (Compose); `kubectl -n streamscale get pods` | all healthy / Ready |
| Event lag | dashboard 4 (Grafana), `make status`, KEDA's scaler | lag near 0; it clears within seconds after bursts |
| Windows | dashboard → Demo analytics (admins); `make windows` | the last closed minute is at most ~2 minutes old |
| Extraction | dashboard → Extraction; Grafana dashboard 3 | failures under 25 %, no growing dead letters |
| Visits of websites | Grafana dashboard 9 | none lost, none waiting; the country database is under 45 days old |
| Database | Grafana dashboard 6 | connections under 85 % of `max_connections` |
| Backups | `ss-backup` and `ss-restore-check` Jobs; the newest folder of `BACKUP_DIR` | both succeeded in the last 24 h |

Alerts (Prometheus, [phase-11](../phase-11.md#alerts-112)) cover these with runbooks; on Kubernetes,
point your Prometheus at the services' `/metrics` and load
`infrastructure/monitoring/prometheus/alerts.yml`. Add an alert for a backup or restore-check Job that
failed or has not succeeded in 26 hours (`kube_job_status_failed`, `kube_cronjob_status_last_successful_time`
from kube-state-metrics).

## Routine tasks

| When | Task | How |
|---|---|---|
| daily (automatic) | backup and restore check | CronJobs `ss-backup` 03:15 UTC and `ss-restore-check` 04:45 UTC; Compose: `make backup`, `make restore-check` (schedule them, see the [backup guide](backup.md#compose)) |
| daily | look at failed extraction sources and dead letters | dashboard → Dead letters: retry, replay or close ([phase-10](../phase-10.md#dead-letters)) |
| weekly | merge Dependabot updates once CI passes | GitHub pull requests |
| weekly | copy the latest backup off the machine | [backup guide](backup.md#protecting-backups) |
| monthly | run a restore drill on the test cluster | `infrastructure/k8s/backup.sh drill` |
| monthly | review security exceptions (they expire after 90 days) | `infrastructure/security/exceptions.yaml` |
| monthly (Compose only) | new country database | `make country-db`; on Kubernetes the collector does it itself |
| after deleting much data | give the space back to the disk | `make compact-events` ([event retention](../event-retention.md#disk-space)) |

## Scaling

On Kubernetes most scaling is automatic ([phase-12](../phase-12.md#kubernetes)):

- **stream-processor:** 1 to 3 copies on Kafka lag. More copies than partitions of `events` do
  nothing; to go further, add partitions (`kafka.partitions.events`) and raise `maxReplicas`.
- **collector:** HPA on CPU. One copy took far more visits than a website is allowed to send
  ([measured](../benchmarks/phase-14-visits.md)); the second copy is there for restarts. Limits are per copy.
- **extraction-pages / -documents:** on Kafka lag and unfinished sources; bounded by their topics'
  partitions (6 and 3). Three page workers were the fastest on the 4-CPU test cluster
  ([load results](../benchmarks/phase-12-load.md)); beyond the CPUs available, more workers are slower.
- **analytics-api, dashboard, renderer:** HPA on CPU (and memory for the renderer). `ss-analytics-api-background`
  (the API's loops, [P1-1](../p1-api-roles.md)) is not scaled: one copy, `workloads.analyticsApiBackground.replicas`.
- **Per-site politeness** (`EGRESS_DOMAIN_CONCURRENCY`, `EGRESS_DOMAIN_RPS`) holds across all proxies and
  workers, so adding workers never hits one website harder.

To hold a KEDA-scaled workload at a fixed count (for example during an investigation):

```bash
kubectl -n streamscale annotate scaledobject ss-extraction-pages autoscaling.keda.sh/paused-replicas=2
kubectl -n streamscale annotate scaledobject ss-extraction-pages autoscaling.keda.sh/paused-replicas-
```

Compose runs one copy of each service (the processor's health port is published, so it cannot be
scaled there as is).

## Data growth

- **Events** grow with traffic: about 790 bytes per event in PostgreSQL with indexes (measured on the
  live Compose stack, 2026-12-14). Turn on
  [event retention](../event-retention.md) to keep N days of raw events; windows stay.
- **Visits of websites:** 250 to 280 bytes each, at most 500,000 per website and day (`SITE_VISITS_PER_DAY`), kept 7 days; daily totals 13 months ([measured](../phase-14.md#storage-and-speed-measured-2026-12-16)).
- **Extraction files** are content-addressed, so the same page fetched twice is stored once. Optional
  retention policies remove old results and raw files ([phase-10](../phase-10.md#retention-decision-d2-all-off-by-default));
  the cleanup job removes files no result references.
- **Backups** keep 7 daily and 4 weekly copies by default (`backup.keepDaily`, `backup.keepWeekly`).
  Each holds a full dump and every object: size the volume for about 11 copies.
- **Kafka** keeps 7 days (1 day with event retention on).

## Maintenance

- **Upgrades:** see the deployment guide for [Compose](deployment.md#compose) and [Kubernetes](deployment.md#deploying-a-version). Take a backup first.
- **Database maintenance** is automatic (autovacuum). After a large deletion, `make compact-events`
  rewrites the `events` table; it pauses the stream processor while it runs, and events wait in Kafka.
- **Restarting a component** is always safe: the processor resumes from its committed offsets,
  extraction workers' leases expire and another worker takes the source over, and the API is
  stateless. The [failure tests](../benchmarks/phase-12-failure.md) kill each of them under load.
- **Test cluster:** `infrastructure/k8s/local.sh stop` when not in use; it keeps its data.

## Useful commands

```bash
make status | logs | psql | count | windows | realtime | topic   # Compose
kubectl -n streamscale get pods,scaledobject,hpa,cronjob,job
kubectl -n streamscale logs deploy/ss-stream-processor --tail 50
kubectl -n streamscale exec ss-postgres-0 -- psql -U streamscale -d streamscale   # local cluster
infrastructure/k8s/backup.sh now | check                         # backup or restore check now
```

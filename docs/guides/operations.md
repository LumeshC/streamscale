# Operations guide

Day-to-day running of StreamScale: what to watch, routine tasks, scaling and maintenance. For things
going wrong see the [incident guide](incidents.md); for backups the [backup guide](backup.md).

## What to watch

| Signal | Where | Healthy |
|---|---|---|
| Service health | `make status` (Compose); `kubectl -n streamscale get pods` | all healthy / Ready |
| Event lag | dashboard 4 (Grafana), `make status`, KEDA's scaler | lag near 0; it clears within seconds after bursts |
| Windows | `make windows` (only while demo events are generated) | the last closed minute is at most ~2 minutes old |
| Extraction | dashboard → Operations (admins); Grafana dashboard 3 | failures under 25 %, no growing dead letters |
| Visits of websites | Grafana dashboard 9 | none lost, none waiting; the country database is under 45 days old |
| Database | Grafana dashboard 6 | connections under 85 % of `max_connections` |
| Backups | `ss-backup` and `ss-restore-check` Jobs; the newest folder of `BACKUP_DIR` | both succeeded in the last 24 h |

Alerts (Prometheus, [phase-11](../phase-11.md#alerts-112)) cover these with runbooks; on Kubernetes,
point your Prometheus at the services' `/metrics` and load
`infrastructure/monitoring/prometheus/alerts.yml` and `slo.yml` ([objectives](#service-level-objectives)). Add an alert for a backup or restore-check Job that
failed or has not succeeded in 26 hours (`kube_job_status_failed`, `kube_cronjob_status_last_successful_time`
from kube-state-metrics).

## Service level objectives

From the audit of 2026-12-18 (P1-2). Each objective is the share of good events over **30 days**; what is left
of the bad share is the error budget.

| Objective | Target | Good event | Measured by |
|---|---|---|---|
| `api-availability` | 99.5 % | an API request answered without a server error (5xx) | `streamscale_http_requests_total` |
| `api-latency` | 95 % | an API request answered within 300 ms | `streamscale_http_request_seconds` (bucket `le="0.3"`) |
| `report-completion` | 95 % | a report of up to 100 pages that ends within 30 minutes | `streamscale_site_report_slo_total{pages="up_to_100"}` |
| `check-freshness` | 99 % | a website check that ends less than one interval after it was due, so a website's newest result is never older than two intervals | `streamscale_site_check_slo_total` |
| `guide-answer` | 90 % | a question about a report answered within 60 seconds of asking | `streamscale_ai_guide_wait_seconds{feature="guide_answer"}` |

What counts:

- **API:** every route except `/health` and artifact downloads (`…/artifacts/…`, as long as the file needs).
  Client errors (4xx) are good events: the API answered.
- **Reports:** a report stopped at its time limit is late, however short the limit; cancelled reports do not
  count. Reports of more than 100 pages are counted apart (`pages="over_100"`) and have no objective.
- **Checks:** a check that waited because the checks had stopped counts as late when it finally runs. While nothing
  runs at all no check is counted; `SiteChecksStopped` covers that.
- **Guide answers:** the wait from asking to the final outcome, retries and queueing included. A failed answer is
  bad. Answers whose worker vanished and that failed when their lease ran out are not counted.

The rules are `infrastructure/monitoring/prometheus/slo.yml`, written by `slo_gen.py` (change targets there and run
it). `slo:error_ratio:rate<window>{slo="…"}` is the bad share in a window; divided by `1 - target` it is the
**burn rate** (1 spends the budget in exactly 30 days). Alerts follow the multi-window scheme of the Google SRE
workbook, so a burst pages quickly and stops once it is over, and a slow leak still gets noticed:

| Alert | Burn rate | Long window, short window | Budget gone when it fires | Severity |
|---|---|---|---|---|
| `…BudgetBurnFast` | 14.4× | 1 h and 5 min | 2 % | critical (not for reports and guide answers, too rare) |
| `…BudgetBurnSlow` | 6× | 6 h and 30 min | 5 % | warning |
| `…BudgetBurnSteady` | 1× | 3 days and 6 h | 10 % | warning |

Rare events need a few in the long window before an alert fires: at least 100 requests in the hour for a page about
the API, and 3 reports or 5 answers in 6 hours. Tests: `slo_test.yml` (`make monitoring-check`).

Prometheus in Compose keeps 7 days, so it shows the last 7 days, not the 30-day attainment; keep 31 days or more where
the 30-day figure matters (`--storage.tsdb.retention.time`). Load `slo.yml` next to `alerts.yml` on Kubernetes.

#### SLO api-availability

Server errors. Look at `ApiErrorRateHigh` and the API's logs (`request_id` of the failing requests); usually a
dependency: PostgreSQL (connections, `DatabasePoolSaturated`) or a crash loop (`ServiceRestarting`). Then
[incidents](incidents.md).

#### SLO api-latency

Slow answers. Grafana dashboard 10 (service levels) shows the p95 of every route; slow routes are usually slow queries (database CPU, a
missing index after a migration) or a saturated pool. On Kubernetes check that the serving pods run no background
loop (`streamscale_api_background_loops` 0, [P1-1](../p1-api-roles.md)) and that the autoscaler has room.

#### SLO report-completion

Reports take too long. Usually the page workers lag (Kafka lag of `extraction.jobs`, KEDA at its maximum, browser
renders failing) or the report runner is not advancing (`SiteReportsFailing`, the `ss-analytics-api-background` pod).
Websites that answer slowly are part of the measure; look at which websites the late reports were for.

#### SLO check-freshness

Checks run late. The background API (`ss-analytics-api-background`, or the API in Compose) is down or overloaded,
the egress proxy's check port (3129) is slow, or more websites are watched than 64 checks at once can cover in one
interval. `SiteChecksStopped` fires if they stop.

#### SLO guide-answer

Answers take more than a minute. The AI worker waits behind document runs or the model is slow or away
(`streamscale_ai_runs_total{status="retry"}`, Ollama on the host). See the AI worker's logs; long document queues
delay answers by up to one document run each.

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

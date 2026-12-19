# Architecture

StreamScale has three pipelines that share PostgreSQL, Kafka, Redis and the API: **event analytics**
(events in, per-minute windows and real-time figures out), **content extraction** (URLs in,
structured results and files out) and **visitor tracking** (visits of websites in, statistics for their owners out). It runs the same images in Compose (development) and on
Kubernetes (the Helm chart). Details of each part are in the phase documents linked below.

## Components

```mermaid
flowchart LR
  subgraph clients[Clients]
    browser[Browser]
    apikey[API clients<br/>session or API key]
    visitor[Visitors of websites]
  end
  subgraph app[Applications]
    dash[dashboard<br/>nginx + React]
    api[analytics-api<br/>Go]
    sp[stream-processor<br/>Go, 1–3 copies]
    coll[collector<br/>Go, public]
    gen[event-generator<br/>local only]
    wp[extraction workers<br/>Python: pages, documents]
    rend[extraction-renderer<br/>Chromium]
    proxy[egress-proxy<br/>Go]
    ai[intelligence-worker<br/>optional]
  end
  subgraph data[Data services]
    pg[(PostgreSQL 16<br/>+ pgvector)]
    kafka[(Kafka 4.3)]
    redis[(Redis 7.4)]
    s3[(S3 object store)]
  end
  internet((Internet))

  browser --> dash --> api
  apikey --> api
  visitor --> coll -- site.events --> kafka
  gen -- events --> kafka
  kafka -- events / site.events --> sp --> pg
  sp --> redis
  api --> pg & redis & kafka & s3
  kafka -- extraction.jobs / .documents --> wp
  wp --> pg & s3
  wp --> rend
  wp & rend --> proxy --> internet
  proxy --> redis
  kafka -- extraction.completed --> ai --> pg
```

- **Event analytics** ([phase-1](../phase-1.md) to [phase-6](../phase-6.md), [phase-12](../phase-12.md#several-stream-processors)).
  Producers write JSON events to the `events` topic. The stream processor validates them, stores each
  once (`events.event_id` is the key), updates real-time figures in Redis, and computes each finished
  1-minute window from the stored events once its end plus 30 s of allowed lateness has passed. Bad
  events go to `events.dlq`. While PostgreSQL is down it waits and does not commit offsets.
- **Extraction** ([phase-7](../phase-7.md), [phase-10](../phase-10.md)). The API stores a job and its
  sources in PostgreSQL and dispatches them to `extraction.jobs` (web pages) or `extraction.documents`.
  Workers fetch through the egress proxy only, optionally render in Chromium, parse, store raw and
  derived files content-addressed in S3 and the result rows in PostgreSQL. Failed attempts go to the
  `.retry` topics and finally to dead letters.
- **Visitor tracking** ([phase-14](../phase-14.md)). A script on a website sends page views to the collector, a small service without a
  database that is open to everyone. The stream processor stores them with a consumer of its own and computes daily totals; the API
  shows each website to its owner only.
- **Accounts and access** ([phase-8](../phase-8.md)). Users sign in to the API with sessions (cookie and
  CSRF token) or API keys; every extraction job belongs to its owner.
- **AI intelligence** ([phase-9](../phase-9.md)). Optional: summaries, entities and embeddings from a
  local Ollama model server.
- **Monitoring** ([phase-11](../phase-11.md)). Every service exposes `/metrics`; the optional Compose
  monitoring profile runs Prometheus, Alertmanager, Grafana, Tempo and the OpenTelemetry Collector.

## Kubernetes deployment

```mermaid
flowchart TB
  ingress[Ingress controller<br/>TLS] --> dash
  ingress -- own host --> coll
  subgraph ns[namespace streamscale — restricted pod security, default deny]
    dash[dashboard ×2+] --> api[analytics-api ×2–4<br/>HPA on CPU, answers requests]
    apibg[analytics-api-background ×1<br/>reports, checks, clean-ups]
    coll[collector ×2–4<br/>HPA on CPU, optional]
    sp[stream-processor ×1–3<br/>KEDA on Kafka lag]
    pages[extraction-pages ×1–6<br/>KEDA on lag + pending sources]
    docs[extraction-documents ×0–3<br/>KEDA on lag]
    proxy[egress-proxy ×2]
    jobs[Jobs: migrate, topics, bucket]
    cron[CronJobs: backup, restore-check]
  end
  subgraph rns[namespace streamscale-renderer — baseline]
    rend[extraction-renderer ×1–3<br/>HPA on CPU and memory]
  end
  ext[(External in production:<br/>PostgreSQL, Kafka, Redis, S3)]
  internet((Internet,<br/>no private ranges))
  pages & docs --> rend
  pages & docs & rend --> proxy --> internet
  api & apibg & sp & pages & docs & cron --> ext
  apibg -- website checks --> proxy
  coll -- Kafka only --> ext
  coll -- country file --> proxy
  keda[KEDA] -. reads lag .-> ext
```

Every allowed connection is listed once in the chart and written as a NetworkPolicy on both ends;
everything else is denied. The API runs as two deployments of one image ([P1-1](../p1-api-roles.md)): the
copies that answer requests scale on CPU and run no background loop; one background copy runs the reports, website
checks, the extraction sweeper and the clean-ups. Compose keeps one API container that does both. On the local test cluster PostgreSQL, Kafka, Redis and the object store run
inside the cluster as single-copy StatefulSets; production refuses that and uses external services.
See the [deployment guide](deployment.md).

## Data and where it lives

| Data | Stored in | Kept | Backed up |
|---|---|---|---|
| Events, windows, accounts, jobs, results, dead letters | PostgreSQL | events: forever, or N days with [event retention](../event-retention.md); the rest until deleted | yes, daily dump |
| Raw pages and files, text, structured results | S3 bucket `streamscale-extraction`, content-addressed | until no result references them ([phase-10](../phase-10.md#data-lifecycle-102)) | yes, daily copy |
| Visits of websites | PostgreSQL `site_events`, `site_daily` | single visits 7 days, daily totals 13 months | yes |
| Messages in flight | Kafka | 7 days (1 day with event retention on); visits 3 days | no: see [backup](backup.md#what-is-not-backed-up) |
| Real-time figures, sessions' rate limits, per-site connection slots | Redis | minutes to hours (TTLs) | no: rebuilt from traffic |

## Event path, end to end

```mermaid
sequenceDiagram
  participant P as Producer
  participant K as Kafka "events"
  participant S as stream-processor
  participant DB as PostgreSQL
  participant R as Redis
  P->>K: event (JSON, event_id)
  K->>S: batch
  S->>S: validate (invalid → events.dlq)
  S->>DB: INSERT … ON CONFLICT (event_id) DO NOTHING
  S->>R: real-time counters
  S->>K: commit offsets (only after the database write)
  Note over S,DB: windows whose end + 30 s has passed are computed<br/>from stored events by one processor (row lock) and upserted
```

## Extraction path, end to end

```mermaid
sequenceDiagram
  participant C as Client
  participant A as analytics-api
  participant DB as PostgreSQL
  participant K as Kafka
  participant W as worker
  participant X as egress-proxy
  participant O as object store
  C->>A: POST /v1/extractions (≤ 100 URLs)
  A->>DB: job + sources (outbox)
  A->>K: extraction.jobs / extraction.documents
  K->>W: source
  W->>DB: claim (lease)
  W->>X: fetch (only path to the internet; SSRF checks, per-site limits)
  W->>O: raw, text, structured (content-addressed)
  W->>DB: result row, source succeeded, job recomputed
  W->>K: extraction.completed (or .retry / dead letter)
  C->>A: GET /v1/extractions/{job}/sources/{source}/result
  A->>O: read the result object
```

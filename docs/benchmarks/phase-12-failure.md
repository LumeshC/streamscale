# Phase 12.4 — failure tests on the local cluster

Run 2026-12-14 00:05–00:31 UTC on the local test cluster (same environment as
[phase-12-load.md](phase-12-load.md): one k3s node, 4 CPUs, 6 GB). Every figure comes from
[`phase-12-failure.jsonl`](phase-12-failure.jsonl), written by `infrastructure/k8s/tests.sh failure`.
Only the test cluster was touched. The last two tests were added and run on 2026-12-16, 02:33–02:42 UTC.

## Method

Each test sends 20,000 events at 200/s for 100 s and, where it matters, submits extraction jobs big
enough to still be running when the failure starts: 2,000 fixture pages in 20 jobs, or 120
browser-rendered pages. The failure starts 10 s in and lasts 30 s. Afterwards the test checks:

- every event Kafka accepted is stored exactly once, and none went to the dead-letter queue;
- every finished 1-minute window equals the stored events of its minute (events, purchases, revenue);
- every job finished, with one result row per succeeded source and every stored object present.

A test counts as failed if its extraction work had already finished when the failure started. The
event generator was stopped, and autoscaling was left on (KEDA and HPA).

"Backlog cleared" is the time from the dependency being ready again until the processor's Kafka lag
was 0, polled every 2 s.

## Results

| Failure (30 s) | How | Pages done at failure → at restore | Events stored | Windows | Jobs | Backlog cleared |
|---|---|---|---|---|---|---|
| Kafka down | StatefulSet scaled to 0, then 1 | 250 → 254 of 2,000 | 20,000 / 20,000 | equal | 2,000 / 2,000 succeeded | 44 s |
| PostgreSQL down | StatefulSet scaled to 0, then 1 | 674 → (database down) | 20,000 / 20,000 | equal | 2,000 / 2,000 | 23 s |
| Redis down | Deployment scaled to 0, then 1 | 670 → 795 | 20,000 / 20,000 | equal | 2,000 / 2,000 | 1 s |
| Object store down | StatefulSet scaled to 0, then 1 | 579 → 583 | 20,000 / 20,000 | equal | 2,000 / 2,000 | 2 s |
| Page workers killed | every pod deleted, grace 0 | 664 → 1,978 | 20,000 / 20,000 | equal | 2,000 / 2,000 | 4 s |
| Stream processor killed | every pod deleted, grace 0 | — | 20,000 / 20,000 | equal | — | 4 s |
| Renderer killed | every pod deleted, grace 0 | 30 → 94 of 120 | 20,000 / 20,000 | equal | 120 / 120 | 1 s |
| Network cut | see below | 634 → 646 | 20,000 / 20,000 | equal | 2,000 / 2,000 | 16 s |
| Open connections cut | packets dropped on the node | 483 → 505 | 20,000 / 20,000 | equal | 2,000 / 2,000 | 5 s |
| Duplicate and late messages | 4,000 events sent twice, 2,014 sent 20 s late | — | 20,000 / 20,000 | equal | — | — |
| Workers killed in mid-attempt | 2 workers, each fetching a page | — | — | — | 6 / 6 | — |

No dead letters in any test, and no manual step was needed to recover. Details:

- **Kafka down.** The producer could not deliver for the whole outage (43 batch retries) and resent
  when Kafka returned; nothing it had been told was accepted went missing. Event → stored latency
  p99 68 s, because events waited out the outage. Extraction stalled (250 → 254) and finished 93 s
  after submission.
- **PostgreSQL down.** The processor waited without committing offsets (Phase 12.1), so nothing went
  to the DLQ. The backlog cleared 23 s after PostgreSQL was ready; extraction finished 76 s after
  submission.
- **Redis down.** Processing and extraction continued (670 → 795 pages during the outage): the cache
  and the shared per-site limits fall back to in-process versions.
- **Object store down.** Extraction stalled (579 → 583) and resumed; every result row's objects exist.
- **Workers killed.** New pods were ready within the same second and finished most of the work
  during the hold (664 → 1,978). Each page was attempted once. This run does not show whether a page
  was in the middle of an attempt at the moment of the kill; the next one does.
- **Workers killed in mid-attempt** (`kill-mid-job`). The pages answer their first request only after 25 s.
  Both workers were killed while the database showed a page `running` on each. Those two pages were
  attempted a second time and succeeded, with one result each. All six pages were done 342 s after
  the kill, because an interrupted page waits for its 5-minute lease to expire.
- **Renderer killed.** 28 renders were retried (148 attempts for 120 pages, at most 2 per page); all
  120 succeeded.
- **Network cut.** The NetworkPolicies of the stream processor and the page workers were deleted, so
  the default deny refused their new connections, and their PostgreSQL sessions were ended so they had
  to reconnect; the policies were restored after 30 s. Two pages were retried (2,002 attempts). Limit:
  connections that stay open (Kafka) are not cut, because kube-router lets established connections
  through. The next test covers them.
- **Open connections cut** (`network-established`). For 30 s the node silently dropped every packet between
  the processor and page workers and PostgreSQL and Kafka, also of open connections (267 packets dropped).
  Events waited up to 29 s and were all stored once; every page was attempted once.
- **Duplicates and late events.** 24,000 messages for 20,000 events: 20,000 stored. 2,014 events were
  20 s late, within the 30 s allowed lateness, and the windows equal the stored events.

## Not covered

- Disk-full and out-of-memory conditions, and a Kafka broker losing its disk (Kafka keeps one copy in
  the test cluster).
- A failure longer than 30 s. Kafka keeps events 7 days (1 day with event retention on); the
  processor waits through a PostgreSQL outage of any length.

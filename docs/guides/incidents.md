# Incident guide

What to do when something breaks. Each case below was tested on the local cluster unless marked
otherwise ([failure results](../benchmarks/phase-12-failure.md)); the alert runbooks are in
[phase-11](../phase-11.md#runbooks).

## First steps, every time

1. **Scope.** Which alert, since when, which pipeline (events, extraction, API)? Grafana dashboard 1
   or `make status` / `kubectl -n streamscale get pods`.
2. **Protect the data.** If data may be lost or corrupted (a disk, a bad deploy, a bad migration), stop
   writers before anything else (scale the applications to 0) and take a backup of what is there now.
3. **Restore service** with the smallest change: restart, roll back, scale. Prefer a rollback over a fix
   under pressure.
4. **Verify** with the checks below, not by the absence of errors.
5. **Write down** the timeline, cause, impact (which data, how long) and follow-ups.

## Checks that show recovery

```bash
make status                      # Compose: lag per consumer group, health
make windows                     # newest closed window is at most ~2 minutes old
```

- Event lag is back to 0 and the newest windows match their stored events (the load tool's `windows`
  check, or `SELECT` the window against `count(*)` of its minute).
- Extraction: no sources stuck in `running` past their lease; new jobs finish.
- No new dead letters beyond the incident's.

## Playbooks

| Situation | What happens on its own | What to do |
|---|---|---|
| **Kafka down** | Producers retry; the API keeps jobs in PostgreSQL and dispatches them later; processing stops. Tested: 30 s down, 20,000 of 20,000 events stored, backlog cleared 44 s after Kafka was back. | Restart Kafka. If its disk is lost, see "Kafka data lost". |
| **PostgreSQL down** | The processor waits without committing (events stay in Kafka); workers retry; API requests that need the database fail until it is back. Tested: nothing lost, backlog cleared 23 s after. | Restart it. If it does not start: disk full (free space or grow the volume), or corruption (restore a backup). Watch for `EventsWaitingForDatabase`. |
| **PostgreSQL out of disk** | Writes fail; processing pauses as for an outage. *Not tested.* | Grow the volume; delete old raw events with retention, then `make compact-events`. |
| **Redis down** | Real-time figures pause; per-site limits fall back to one connection per site per proxy; everything else continues. Tested: no loss. | Restart. Real-time figures rebuild from new traffic (gaps are expected). |
| **Object store down** | Extraction pauses and retries; result downloads fail. Tested: all jobs finished afterwards with every file. | Restart it. |
| **A worker, processor or renderer crashes** | Restarted by Kubernetes or Compose; leases expire and others take over. Tested under load, no loss. | If it keeps restarting: its logs, and memory limits (`ServiceRestarting`). |
| **Network partition** | Connections fail and are retried. Tested by removing network policies for 30 s. | Fix the network; nothing to replay. |
| **Extraction stuck** | Sources keep their lease until it expires (5 min by default), then retry. | `ExtractionWorkerStalled`: worker logs; `/healthz` fails after two silent leases and the worker is restarted. Check deadlocks and lock waits on Grafana dashboard 6. |
| **Many failed extractions** | Retries, then dead letters. | Grafana dashboard 8 by error code: a site blocking us (403, robots), the egress proxy, the renderer. Retry or replay the dead letters when fixed. |
| **Bad deploy** | — | `helm rollback` ([deployment guide](deployment.md#rolling-back)); Compose: run the tagged previous image. Migrations are additive, so the older version runs on the newer schema. |
| **Data deleted or corrupted** | — | Stop the applications, keep a copy of the current state, restore the last good backup ([backup guide](backup.md#restoring)). If the restore fails, run it again; `backup.sh start` starts the applications without it. Data written since that backup is lost (RPO 24 h). |
| **Kafka data lost** | Unprocessed events in Kafka are gone. Jobs not yet dispatched are re-dispatched from PostgreSQL by the sweeper. | Recreate the topics (`ss-topics` Job, or `make up`); consumers start from the new topics. Note the time window of lost events. |
| **A secret leaked** | While PostgreSQL refuses the old password, the processor waits and events stay in Kafka (tested). | Rotate it: change it at the service (database user, Redis, S3 key, API key), update the Secret or `.env`, restart the services that use it. For a user password, an admin disables the account. Check access logs for its use. |

## Recovery objectives

| | Value | Source |
|---|---|---|
| RPO (data that may be lost) | Database: about 1 minute, to any moment of the last 7 days ([point-in-time recovery](backup.md#point-in-time-recovery), P1-2), while the object store and its archive survive. Objects, and everything if the machine is lost: 24 hours, daily backups | decision D4, P1-2 |
| RTO (time to restore after losing the database and object store) | measured in the restore drill: see the [backup guide](backup.md#restore-drill) | `infrastructure/k8s/backup.sh drill` |
| Kafka outage | no loss while Kafka keeps the events (7 days, or 1 day with event retention) | failure tests |

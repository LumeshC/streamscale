# Live update from P0 to P1

Plan for the Compose stack on the Mac, from `e09c7b7` (P0, live since 2026-12-18) to `9b9136a` (P1-1 to P1-5 and the release retries, version 0.12.14).
Prepared 2026-12-30. **Done 2026-12-31.** The dashboard has been on 0.12.16 since the same day ([P2-4](p2-4-phone-tables.md)).

## Result (2026-12-31)

| Step | Result |
|---|---|
| Backup and restore check | 358 MB in 27 s; restored in 28 s, row counts equal in all 36 tables |
| PostgreSQL | Healthy 4 s after the command; counts equal in all tables but `metrics_windows` (+11, written meanwhile) |
| API, AI worker, dashboard | Healthy after 12 s; the sign-in page did not answer for about 6 s |
| First base backup | 8 s; the disk lost 1.1 GB. Log archiving goes on, no failures |
| Point-in-time restore check | Passed; 4.8 GB free at the lowest point |
| Afterwards | 14 containers run, no errors in the logs, 8.1 GB free |

Step 9 was done the same day instead of waiting three days: at the owner's request, the remaining 2.1 million demo events were
deleted, not left to expire. Both event tables were emptied (`TRUNCATE`), so nothing was left to compact.

| Step 9 | Before | After |
|---|---:|---:|
| Database | 3.1 GB | 438 MB |
| Base backup | 1,055 MB | 104 MB, made in 2 s |
| Free on the Docker disk | 7.6 GB | 10.1 GB |

The row counts of the other 34 tables did not change. The stream processor was stopped for about 20 seconds. The new backup
passed the restore check.

The owner signed in and found everything as usual. Not checked: counting a real visit; none was sent, so the data stays real.

## What changes

| Container | Change |
|---|---|
| `postgres` | New image with wal-g; archives its log to the object store about once a minute (P1-2). Restart |
| `wal-backup` | New: a base backup every day, the newest 7 are kept |
| `objectstore-init` | Runs once more and creates the bucket `streamscale-wal` |
| `analytics-api` | P1-1 to P1-3; the demo analytics routes are off |
| `intelligence-worker` | The better AI guide (P1-4) |
| `dashboard` | New layout, Settings tab, setup steps, accessibility (P1-3, P1-5) |
| `event-generator` | Stopped: demo events are for development only (P1-3) |

No database migration (24 is the newest in both versions), no new setting in `.env`. The code of the other containers did not
change; they keep running. Compose's dry run agrees.

**Demo data ends.** With the generator stopped, the last demo events are deleted within 2 days by the retention that is already on.
Accounts, websites, reports and extractions are not touched.

## The generator has to stop before archiving starts

| Measured | |
|---|---:|
| Log written by the live database, 2026-12-16 to 12-31 | 92 GB, about 6 GB a day |
| Size of real log segments after lz4 | 64 % (3 segments) |
| Free on the live Docker disk | 9.5 GB |

With the generator on, the archive would grow by about 4 GB a day and fill the disk in two to three days. Without it, the test VM
wrote about 0.1 GB a day.

Expected use of the disk (estimates from the rehearsal): 0.7 GB for images, up to about 1.1 GB for each of the first
three base backups, and about 1.1 GB for the log of deleting the last demo events. That leaves about 4 GB at the tightest point.
After step 9 a base backup is about 0.1 GB. **If less than 3 GB is free at any time, go back to the old PostgreSQL** (below).

## Rehearsal (test VM, 2026-12-30)

The exact live PostgreSQL image, and the backup of 2026-12-18 with 3 million of its events (live has 3.1 million).

| Step | Result |
|---|---|
| Old image to new image on the same volume | 0.7 s without a database; row counts of all tables the same |
| First base backup | 4 s, 596 MB for a database of 1.7 GB (live: 3.1 GB) |
| Object store away for a while | The database kept answering; the log was archived after the store came back |
| Restore into a throwaway container | 3 s, exact row counts. It needs free space for a copy of the database |
| Back to the old image | 0.3 s, data complete |
| Demo events deleted, tables compacted | Database 267 MB, base backup about 71 MB |

Not rehearsed: the whole stack with live data at once. Its end-to-end tests pass with these versions on fresh data.

## Steps

About 15 minutes; the website is away for well under a minute in steps 5 and 6. Work in a checkout of `main`.

```bash
export DOCKER_HOST=unix://$HOME/.colima/default/docker.sock
C="docker compose -f infrastructure/docker/docker-compose.yml --env-file .env"
```

0. **Before:** release 0.12.14 is published and signed (checked 2026-12-31, all 13 images). All containers are healthy and
   9 GB are free.
1. **Backup:** `make backup`, then `make restore-check`. The newest backup is from 2026-12-18, so do not skip this.
2. **Images:** tag the four running images `rollback-p0:<container>`, pull the published images by digest (arm64), and tag them
   `docker-analytics-api`, `docker-intelligence-worker`, `docker-dashboard` and `streamscale-postgres:16-pgvector`.
3. **Generator:** `$C --profile demo stop event-generator`. Only stopped, so it can come back.
4. **Bucket:** `$C up -d --no-build --no-deps objectstore-init`; its log says `bucket streamscale-wal ready`.
5. **PostgreSQL:** `$C up -d --no-build --no-deps postgres`, wait until healthy, compare the row counts of users, websites and jobs.
6. **Services:** `$C up -d --no-build --no-deps analytics-api intelligence-worker dashboard`.
7. **Base backup:** `$C up -d --no-build --no-deps wal-backup`; `make pitr-status` shows one base backup and no failures.
8. **Check:** all containers healthy, no errors in the logs, sign-in page and API answer, visits are still counted, free disk space.
   Signing in needs your password, so that check is yours. `make pitr-restore-check`.
9. **Three days later:** `make compact-events` returns the space of the deleted demo events, then
   `infrastructure/docker/pitr.sh base`, and look at the free space again.

Do not use `make up` for the update: it builds images beside the live stack.

## Way back

No migration, so the data fits both versions. Keep `rollback-p0:*` for at least a week.

- **One service:** tag `rollback-p0:<container>` back to its name and run its `up` command again. For PostgreSQL the archiving must go
  too, so use the old Compose file:

  ```bash
  git show e09c7b7:infrastructure/docker/docker-compose.yml > infrastructure/docker/compose.p0.yml
  docker tag rollback-p0:docker-postgres-1 streamscale-postgres:16-pgvector
  docker compose -f infrastructure/docker/compose.p0.yml --env-file .env up -d --no-build --no-deps postgres
  ```

  Stop `wal-backup` first.
- **Everything:** the same with all four images and `postgres analytics-api intelligence-worker dashboard event-generator`.
- **Damaged data:** the backup of step 1 ([restore](guides/backup.md#restoring)); what was written after it is lost.

# Backup and restore

The RPO is **24 hours** (decision D4): one backup a day. Each backup is a consistent PostgreSQL dump
plus a copy of every object in the object store, with checksums. A daily restore check restores the
newest one into a throwaway database and compares it with what was counted at backup time.

## What a backup contains

A folder named after its UTC time, for example `20261214-011012Z/`:

| File | Contents |
|---|---|
| `db.dump` | `pg_dump` custom format of the whole database |
| `db-counts.txt` | rows of every table, counted in the same snapshot as the dump |
| `db-objects.txt` | every object key the database references (`referenced.sql`), same snapshot |
| `objects/`, `objects.tsv` | every object of the bucket, with its size and SHA-256 |
| `meta.json` | time, sizes, row counts |
| `SHA256SUMS` | checksum of every file above |

The dump and both lists come from one snapshot, so a restore can be checked exactly. Objects are
copied after the dump; any object referenced at the snapshot must be in the copy, or the backup fails.
A folder still being written is named `.incomplete-…` and is never used for a restore.

**Retention:** the newest backup of each of the last 7 days that have one, and of each of the last 4
weeks (`keepDaily`, `keepWeekly`). Unfinished folders older than a day are removed.

### What is not backed up

- **Kafka.** Messages are short-lived. Extraction jobs not yet dispatched are in PostgreSQL and are
  dispatched again; events not yet processed are lost if Kafka's disk is lost.
- **Events and visits of websites stored since the last backup.** They are gone after a restore; Kafka does not deliver them again.
- **Redis.** Real-time figures and rate-limit state rebuild from new traffic.
- **Monitoring data** (Prometheus, Tempo) and logs.

## Kubernetes

`backup.enabled: true` (on in `values-local.yaml`) adds:

- a volume `ss-backups` (kept when the release is uninstalled), and a setup Job that uses it once, so that
  it exists before the first night;
- CronJob `ss-backup`, 03:15 UTC: the database container (PostgreSQL image) dumps; the objects container
  (worker image, which has boto3) copies the bucket, writes the checksums, and prunes;
- CronJob `ss-restore-check`, 04:45 UTC: restores the newest backup into a PostgreSQL started inside
  its own pod, with **no network access**, and compares every table's row count and the referenced
  objects.

```bash
infrastructure/k8s/backup.sh now        # back up now and wait
infrastructure/k8s/backup.sh check      # restore check now
```

Both are ordinary Jobs: `kubectl -n streamscale get jobs` shows their history, and a failed Job is
the signal to alert on ([operations guide](operations.md#what-to-watch)).

The backup volume lives in the same cluster as the data. In production use a storage class whose
volumes are replicated or snapshotted, and copy the backups off the cluster (below).

## Compose

```bash
make backup                   # to ~/streamscale-backups/compose (BACKUP_DIR), outside the Docker disk
make restore-check            # restore the newest into a throwaway database and compare
make backup-prune             # apply the retention (BACKUP_KEEP_DAILY, BACKUP_KEEP_WEEKLY)
```

The live stack keeps running during a backup. Measured on the live stack (2026-12-14): 20 s for a
backup of 4.6 million rows (225 MB dump) and 52 objects; 41 s for the restore check.
The Docker VM must be running. To run it every day, add a line to your crontab (`crontab -e`):

```
15 3 * * * cd /path/to/streamscale && make backup >> ~/streamscale-backups/backup.log 2>&1
```

## Protecting backups

Backups hold account data (emails, password hashes), extraction results and fetched files.

- They are readable only by you (folders `0700`, files `0600` in Compose; a volume only the backup pods
  mount in Kubernetes).
- **Encrypt** before a backup leaves the machine, for example with [age](https://age-encryption.org):

  ```bash
  tar -C ~/streamscale-backups/compose -cf - 20261214-011012Z | age -r <your public key> > 20261214-011012Z.tar.age
  ```

  Keep the private key somewhere other than the backups.
- **Off-site:** copy the encrypted file to storage in another place (another disk, a cloud bucket with
  versioning and a retention lock). Check now and then that a copy decrypts and passes
  `restore-check`.

## Restoring

A restore **replaces** the database and puts back every object of the backup. Data written after the
backup is lost. Keep a backup of the current state first if it still exists.

### Kubernetes

```bash
infrastructure/k8s/backup.sh restore 20261214-011012Z --yes-replace-data
```

It stops every application (and pauses KEDA), runs a Job with the backup pod's images, credentials and
network rules that

1. checks every checksum,
2. refuses if any other client is still connected to the database,
3. empties the `public` schema and restores the dump, then checks every table's row count against the
   backup and that every referenced object is in it,
4. uploads every object and checks that each is in the bucket with its size,

and then starts the applications with their previous copies. If a step fails, the applications stay
stopped. Their earlier copies are kept in the ConfigMap `ss-stopped-applications`: fix the cause and run the same
command again, or run `infrastructure/k8s/backup.sh start` to start them without restoring. The database user needs to be able to drop and create the `public` schema and to create the
`vector` extension.

### Compose

Not scripted, because it replaces the live data. With the stack running:

```bash
docker compose -f infrastructure/docker/docker-compose.yml --env-file .env stop \
  stream-processor analytics-api dashboard event-generator extraction-worker extraction-renderer intelligence-worker egress-proxy
B=$HOME/streamscale-backups/compose/20261214-011012Z
docker run --rm --network docker_ss-backend -v "$PWD/infrastructure/helm/streamscale/files/backup:/scripts:ro" -v "$B:/backup:ro" \
  -e DATABASE_URL="postgres://streamscale:streamscale@postgres:5432/streamscale?sslmode=disable" \
  --entrypoint bash streamscale-postgres:16-pgvector /scripts/restore-db.sh /backup
docker run --rm --network docker_ss-backend -v "$PWD/infrastructure/helm/streamscale/files/backup:/scripts:ro" -v "$B:/backup:ro" \
  -e S3_ENDPOINT=http://objectstore:7070 -e S3_BUCKET=streamscale-extraction \
  -e S3_ACCESS_KEY_ID=streamscale-dev -e S3_SECRET_ACCESS_KEY=streamscale-dev-secret \
  --entrypoint python docker-extraction-worker /scripts/objects.py restore /backup
make up
```

`make up` runs `db-setup` again, which gives the restored tables back to the services' roles ([P0-3](../p0-roles.md)).
The restore itself needs the owner's address, as above, not the backup role's.

## Restore drill

`infrastructure/k8s/backup.sh drill` (local test cluster only) rehearses losing everything:

1. reads 20 extraction results through the API as the load-test user;
2. stops the applications, takes a backup, and fingerprints every table (row count and a hash of all
   rows);
3. **deletes the PostgreSQL and object-store pods and their volumes**; they come back empty;
4. restores the backup and starts the applications;
5. checks every table's fingerprint, the same 20 results through the API, and that new events are
   processed again.

Results: [benchmarks/phase-12-restore.jsonl](../benchmarks/phase-12-restore.jsonl).

**Result (2026-12-14, local test cluster: 4 CPUs, 6 GB; 2.73 million rows, 15,203 objects, 117 MB dump):
passed.** Every table equal (count and hash of all rows), the 20 results identical through the API,
new events stored 0.1 s after the start.

| Step | Time |
|---|---|
| Stop the applications (renderers have a 120 s grace period) | 63 s |
| Backup | 61 s |
| Empty PostgreSQL and object store ready after the volumes were deleted | 7.7 s |
| Restore: database 10 s, objects 28.7 s, with checksums and checks | 49 s |
| Start the applications | 10.8 s |
| **RTO: data volumes destroyed → service back** | **72 s** |

A second drill on 2026-12-16 (2.91 million rows, 17,225 objects) also passed, with an RTO of **102 s**:
the empty stores needed 15 s, the restore 65 s and the applications 14.5 s.

The RTO excludes noticing the problem and deciding to restore, and it grows with the data: the
database part with its rows, the objects part with their number. Two earlier runs of the drill
restored correctly but failed their own checks, and the checks were fixed: the first fingerprinted
the tables after the applications had started writing again (only the four tables the processor
writes differed, by new rows); the second counted events "of the last hour", a number that can fall
as old events leave the hour.

# P0-3: one database role per service

From the audit of 2026-12-18: every service logged in to PostgreSQL as the schema owner (a superuser in Compose). A
parser exploit in the extraction worker, or a mistake in any service, could read password hashes and sessions, change
any table or the schema itself. Now each service has a role of its own with only the tables it needs, and only the
setup step knows the owner's password.

## Who may do what

The table is `dbroles.Grants` ([pkg/dbroles](../pkg/dbroles/dbroles.go)); in short:

| Role | Reads | Writes | Never sees |
|---|---|---|---|
| `processor` | websites (to count visits) | events, windows, visits and their daily totals; of a website only its visit counters | accounts, sessions, keys, reports, extraction |
| `api` | everything it shows | accounts, websites, reports, checks, extraction jobs, dead letters | `ai_usage`, `analytics_window_state` |
| `worker` (extraction) | jobs, sources | results, attempts, documents, versions, links, objects; the status of jobs and sources | accounts, sessions, keys, websites, events |
| `intelligence` (AI) | jobs, sources, results | AI runs, chunks, usage; the status of guide runs | accounts, sessions, keys, verifications, events |
| `backup` | every table (`pg_read_all_data`) | nothing | |
| `monitor` (Compose's `postgres-exporter`) | statistics only (`pg_monitor`) | nothing | every table |

No role may create objects or roles, log in as a superuser, or replicate. Functions run with the caller's rights, so the
same grants apply inside them. Deleting a user still deletes their rows everywhere: cascades run as the table owner.

## How it is set up

The migration step runs as the schema owner, which needs `CREATEROLE`:

1. it applies the migrations, as before;
2. for every `DB_ROLE_<PURPOSE>_URL` it is given, it creates the role named in the address (or updates it) and sets
   its password. Only a SCRAM-SHA-256 verifier reaches the server, never the password, so it is not in its logs;
3. it revokes every right of those roles and grants the table above, in one transaction, under the migration lock.

A table without a line in `dbroles.Grants` stops step 3 with its name, so a new table is a decision. The setup refuses
the owner's or a superuser's name for a service, a user for two services, and passwords shorter than 16 characters
or with characters other than printable ASCII. Use `openssl rand -hex 24`.

The services never migrate any more: the processor starts with `DATABASE_MIGRATE=false` and waits until the newest
migration it knows of is applied.

### Compose

The one-off service `db-setup` (the processor's image, `MIGRATE_ONLY=true`) runs before the processor; every service
waits for it. Users are `ss_processor`, `ss_api`, `ss_worker`, `ss_intelligence`, `ss_backup` and `ss_monitor`.
Their passwords come from `.env` (`DB_PROCESSOR_PASSWORD` …); the defaults in `docker-compose.yml` are for the local
stack only, like the owner's `streamscale`. `infrastructure/docker/backup.sh` backs up as `ss_backup`.
`make create-user` and the other admin commands run in the API's container and so act with the API's role.

To change a password: set it in `.env` and run `make up`. `db-setup` runs again and sets it, and the services that
use it start again with it.

### Kubernetes

`database.roles.enabled: true` (the default; production refuses `false`). A second Secret,
`database.roles.secret.name` (`streamscale-database-roles`), holds one URL per service under the keys `processor`,
`api`, `worker`, `intelligence` and `backup`. Only the migration Job (and the load test of test clusters) gets the owner's Secret; each
Deployment gets its own key. `infrastructure/k8s/local.sh` creates random ones (labelled `local-only`, refused by
production). PostgreSQL 16 or later.

`infrastructure/k8s/backup.sh restore` restores with the owner's address of the migration Job, then runs that Job
again so the restored tables get their grants. In Compose, `make up` after a restore does the same.

## Tests

- `stream-processor/e2e` `TestDatabaseRoles`: every table has a decision and every decision a table. For every role,
  table and privilege, PostgreSQL's `has_table_privilege` matches the table. Real statements are allowed or refused
  (the worker reading `users`, the processor changing a website's address, `CREATE TABLE`). New passwords replace
  old ones and only a verifier is stored. Bad setups are refused. The processor waits for a missing migration.
- The e2e suites run the services with their roles: the processor of Phase 1 and 14.2 (in its container, with
  `DATABASE_MIGRATE=false`), the API in every API suite, and the extraction and AI workers in `TestExtraction`.
- `make chart-check`: every Deployment uses its own key, only the migration Job gets the owner's address, the
  processor does not migrate, and production refuses roles off.

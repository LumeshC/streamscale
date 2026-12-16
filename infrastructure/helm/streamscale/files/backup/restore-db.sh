#!/bin/bash
# Phase 12.5: replaces the database with a backup (disaster recovery). Runs in the PostgreSQL image.
#
#   restore-db.sh DIR       (DATABASE_URL in the environment; the applications must be stopped)
#
# Checks the backup's checksums, empties the public schema, restores the dump, and then checks that
# every table has the rows counted at backup time (restore-check.sh). Refuses while other clients are
# connected, so a running application cannot write into a half-restored database.
set -euo pipefail
d=${1:?usage: restore-db.sh DIR}
: "${DATABASE_URL:?DATABASE_URL is not set}"
here=$(cd "$(dirname "$0")" && pwd)
[ -s "$d/SHA256SUMS" ] || { echo "restore-db: $d is not a finished backup" >&2; exit 1; }

for i in $(seq 40); do # a new pod's network rules can take a few seconds
	psql "$DATABASE_URL" -XAtqc 'SELECT 1' >/dev/null 2>&1 && break
	[ "$i" -lt 40 ] || { psql "$DATABASE_URL" -XAtqc 'SELECT 1'; exit 1; }
	sleep 3
done

others=$(psql "$DATABASE_URL" -XAtqc "SELECT count(*) FROM pg_stat_activity
  WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'")
if [ "$others" -ne 0 ]; then
	echo "restore-db: $others other connections to the database; stop the applications first" >&2
	psql "$DATABASE_URL" -XAtqc "SELECT DISTINCT coalesce(nullif(application_name, ''), client_addr::text, 'local')
	  FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'" >&2
	exit 1
fi

t0=$(date +%s)
psql "$DATABASE_URL" -XAtq -v ON_ERROR_STOP=1 -c 'DROP SCHEMA IF EXISTS public CASCADE' -c 'CREATE SCHEMA public'
echo "restore-db: public schema emptied"
bash "$here/restore-check.sh" "$d" "$DATABASE_URL"
echo "restore-db: done in $(($(date +%s) - t0)) s"

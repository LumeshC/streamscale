#!/bin/bash
# Phase 12.5: restore-check.sh against a throwaway PostgreSQL started inside this container, so the
# check never touches the running database. Runs in the PostgreSQL image as the postgres user.
#
#   restore-local.sh DIR       (SCRATCH: a writable folder with room for the restored database)
set -euo pipefail
d=${1:?usage: restore-local.sh DIR}
scratch=${SCRATCH:-/scratch}
data=$scratch/pgdata
rm -rf "$data"
initdb -D "$data" -U postgres --auth=trust -E UTF8 --locale=C >"$scratch/initdb.log" 2>&1 || { cat "$scratch/initdb.log" >&2; exit 1; }
# Durability is pointless for a database that is deleted at the end.
pg_ctl -D "$data" -l "$scratch/postgres.log" -w start \
	-o "-c listen_addresses='' -k $scratch -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_wal_size=4GB" >/dev/null
trap 'pg_ctl -D "$data" -m immediate stop >/dev/null 2>&1 || true; rm -rf "$data"' EXIT
createdb -h "$scratch" -U postgres restore_check
bash "$(dirname "$0")/restore-check.sh" "$d" "postgresql:///restore_check?host=$scratch&user=postgres"

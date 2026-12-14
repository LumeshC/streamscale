#!/bin/bash
# Phase 12.5: the database part of a backup. Runs in the PostgreSQL image (pg_dump 16).
#
#   backup-db.sh DIR        (DATABASE_URL in the environment)
#
# Writes, all from ONE snapshot of the database, so a restore can be checked exactly:
#   DIR/db.dump          pg_dump custom format
#   DIR/db-counts.txt    "table rows" for every table in the public schema
#   DIR/db-objects.txt   object-store keys the database references (referenced.sql)
set -euo pipefail
out=${1:?usage: backup-db.sh DIR}
: "${DATABASE_URL:?DATABASE_URL is not set}"
mkdir -p "$out"
rm -f "$out/.dump-failed"

# A new pod's network rules can take a few seconds to apply; wait up to 2 minutes for the database.
for i in $(seq 40); do
	psql "$DATABASE_URL" -XAtqc 'SELECT 1' >/dev/null 2>&1 && break
	[ "$i" -lt 40 ] || { psql "$DATABASE_URL" -XAtqc 'SELECT 1'; exit 1; }
	sleep 3
done

# The transaction exports its snapshot; pg_dump (run from psql with \!) and the counts below use it.
psql "$DATABASE_URL" -XAtq -v ON_ERROR_STOP=1 <<EOF
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT pg_export_snapshot() AS snap \gset
\setenv SNAPSHOT :snap
\! pg_dump "\$DATABASE_URL" --snapshot="\$SNAPSHOT" --format=custom --file="$out/db.dump" || touch "$out/.dump-failed"
\o $out/db-counts.txt
SELECT format('SELECT %L || '' '' || count(*) FROM %I.%I', tablename, schemaname, tablename)
  FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename \gexec
\o $out/db-objects.txt
\\i $(dirname "$0")/referenced.sql
\o
COMMIT;
EOF

if [ -e "$out/.dump-failed" ] || [ ! -s "$out/db.dump" ]; then
	echo "backup-db: pg_dump failed" >&2
	exit 1
fi
echo "backup-db: $(wc -l <"$out/db-counts.txt") tables, $(wc -l <"$out/db-objects.txt") referenced objects, dump $(du -h "$out/db.dump" | cut -f1)"

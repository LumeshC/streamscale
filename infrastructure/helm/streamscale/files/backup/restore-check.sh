#!/bin/bash
# Phase 12.5: restores a backup into a TEMPORARY database and checks it. Runs in the PostgreSQL image.
#
#   restore-check.sh DIR TEMP_DATABASE_URL
#
# Checks: every file matches SHA256SUMS; pg_restore succeeds; every table has exactly the rows counted
# when the backup was taken; every object the restored database references is in the backup.
# Never point TEMP_DATABASE_URL at a real database: the restore replaces what is there.
set -euo pipefail
d=${1:?usage: restore-check.sh DIR TEMP_DATABASE_URL}
temp=${2:?usage: restore-check.sh DIR TEMP_DATABASE_URL}
t0=$(date +%s)
scripts=$(cd "$(dirname "$0")" && pwd)
cd "$d"
[ -s SHA256SUMS ] || { echo "restore-check: $d has no SHA256SUMS (not a finished backup?)" >&2; exit 1; }

if ! sums=$(sha256sum -c SHA256SUMS 2>&1); then
	echo "restore-check: checksum mismatch:" >&2
	echo "$sums" | grep -v ': OK$' >&2
	exit 1
fi
echo "restore-check: checksums ok ($(wc -l <SHA256SUMS) files)"

t1=$(date +%s)
pg_restore --dbname="$temp" --no-owner --no-privileges --exit-on-error db.dump
echo "restore-check: database restored in $(($(date +%s) - t1)) s"

psql "$temp" -XAtq -v ON_ERROR_STOP=1 >/tmp/restored-counts.txt <<'EOF'
SELECT format('SELECT %L || '' '' || count(*) FROM %I.%I', tablename, schemaname, tablename)
  FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename \gexec
EOF
if ! diff db-counts.txt /tmp/restored-counts.txt >/tmp/counts.diff; then
	echo "restore-check: row counts differ (backup < > restored):" >&2
	cat /tmp/counts.diff >&2
	exit 1
fi
echo "restore-check: row counts equal in all $(wc -l <db-counts.txt) tables ($(awk '{s+=$2} END {print s}' db-counts.txt) rows)"

psql "$temp" -XAtq -v ON_ERROR_STOP=1 -f "$scripts/referenced.sql" | sort >/tmp/referenced.txt
cut -f1 objects.tsv | sort >/tmp/backed-up.txt
missing=$(comm -23 /tmp/referenced.txt /tmp/backed-up.txt | wc -l)
if [ "$missing" -ne 0 ]; then
	echo "restore-check: $missing referenced objects are not in the backup" >&2
	exit 1
fi
echo "restore-check: all $(wc -l </tmp/referenced.txt) referenced objects present ($(wc -l <objects.tsv) in the backup)"
echo "restore-check: PASS in $(($(date +%s) - t0)) s"

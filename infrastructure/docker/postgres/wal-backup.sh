#!/bin/sh
# P1-2: base backups for restores to a point in time (docs/guides/backup.md#point-in-time-recovery). PostgreSQL
# itself archives every WAL segment with "wal-g wal-push"; a restore needs a base backup from before the target
# time plus the WAL after it. This runs beside PostgreSQL with its data folder mounted (read-only is enough).
#
#   wal-backup loop     a base backup whenever the newest is WAL_BACKUP_EVERY_H hours old (default 24), at once if
#                       there is none; then the retention: the newest WAL_BACKUP_KEEP (default 7) and the WAL they need
#   wal-backup now      one base backup and the retention
#   wal-backup status   the base backups
#   wal-backup health   fails if the newest base backup is more than WAL_BACKUP_EVERY_H + 2 hours old
#
# Settings come from the environment: WALG_S3_PREFIX, AWS_* (the object store), PG* (the database, as its owner).
set -eu
every_h=${WAL_BACKUP_EVERY_H:-24}
keep=${WAL_BACKUP_KEEP:-7}
data=${PGDATA:-/var/lib/postgresql/data}

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) wal-backup: $*"; }

# Seconds since the newest base backup ended; empty if there is none.
newest_age() {
	wal-g backup-list --detail --json 2>/dev/null |
		jq -r 'if type == "array" and length > 0 then (now - (map(.finish_time | sub("\\.[0-9]+"; "")
			| fromdateiso8601) | max) | floor) else empty end'
}

backup() {
	t0=$(date +%s)
	log "base backup of $data starts"
	wal-g backup-push "$data"
	log "base backup done in $(($(date +%s) - t0)) s; keeping the newest $keep"
	wal-g delete retain FULL "$keep" --confirm
}

case ${1:-} in
loop)
	while :; do
		age=$(newest_age || true)
		if [ -z "$age" ] || [ "$age" -ge $((every_h * 3600)) ]; then
			if backup; then
				sleep $((every_h * 3600))
			else
				log "base backup failed; again in 10 minutes"
				sleep 600
			fi
		else
			sleep $((every_h * 3600 - age))
		fi
	done
	;;
now) backup ;;
status) wal-g backup-list --detail ;;
health)
	age=$(newest_age)
	[ -n "$age" ] || { echo "no base backup yet"; exit 1; }
	[ "$age" -lt $(((every_h + 2) * 3600)) ] || { echo "newest base backup is $((age / 3600)) h old"; exit 1; }
	echo "newest base backup is $((age / 60)) min old"
	;;
*)
	sed -n '2,13p' "$0"
	exit 2
	;;
esac

#!/bin/sh
# P1-2: restore the archived database to a point in time into an empty folder, and look at it there
# (docs/guides/backup.md#point-in-time-recovery).
#
#   pitr-restore TARGET DIR [SQL]
#
# TARGET is a time with its zone (2026-12-22T01:02:03Z) or "latest". It fetches the newest base backup that ended
# before TARGET, replays the archived WAL up to TARGET, promotes, prints the time of the last replayed transaction,
# runs SQL if given and prints its result, and stops. The copy listens on a socket only and never archives, so it
# writes nothing to the archive. With PITR_KEEP=1 those settings are taken out again after the stop, and DIR is a
# data folder ready for PostgreSQL (infrastructure/docker/pitr.sh replace). Settings come from the environment:
# WALG_S3_PREFIX and AWS_* (the object store).
set -eu
target=${1:?TARGET (a time with its zone, or latest)}
dir=${2:?DIR (an empty folder)}
sql=${3:-}
sock=$(mktemp -d)

die() { echo "pitr-restore: $*" >&2; exit 1; }
[ -d "$dir" ] || mkdir -p "$dir"
[ -z "$(ls -A "$dir")" ] || die "$dir is not empty"
chmod 700 "$dir"

if [ "$target" = latest ]; then
	name=LATEST
else
	# A base backup that ended after TARGET cannot be wound back to it.
	name=$(wal-g backup-list --detail --json | jq -r --arg t "$target" '
		def epoch: sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601;
		[.[] | select((.finish_time | epoch) <= ($t | epoch))] | sort_by(.finish_time) | last | .backup_name // empty') ||
		die "cannot read the base backups (or TARGET $target is not a time like 2026-12-22T01:02:03Z)"
	[ -n "$name" ] || die "no base backup ended before $target"
fi
echo "pitr-restore: base backup $name, target $target"
t0=$(date +%s)
wal-g backup-fetch "$dir" "$name"
{
	echo "# pitr-restore begin"
	echo "restore_command = 'wal-g wal-fetch \"%f\" \"%p\"'"
	echo "recovery_target_action = 'promote'"
	# PostgreSQL's own form of the time: "2026-12-22 01:02:03.4+00", not "…T…Z".
	[ "$target" = latest ] || echo "recovery_target_time = '$(echo "$target" | sed 's/T/ /; s/Z$/+00/')'"
	echo "archive_mode = 'off'"
	echo "listen_addresses = ''"
	echo "unix_socket_directories = '$sock'"
	echo "# pitr-restore end"
} >>"$dir/postgresql.auto.conf"
touch "$dir/recovery.signal"
pg_ctl -D "$dir" -l "$dir/restore.log" -w -t 3600 start >/dev/null ||
	{ tail -20 "$dir/restore.log" >&2; die "the restored copy did not start"; }
stop() { pg_ctl -D "$dir" -m fast -w stop >/dev/null 2>&1 || true; }
trap stop EXIT
q() { psql -h "$sock" -U "${POSTGRES_USER:-streamscale}" -d "${POSTGRES_DB:-streamscale}" -XAtqc "$1"; }
i=0
until [ "$(q 'SELECT pg_is_in_recovery()' 2>/dev/null)" = f ]; do
	i=$((i + 1))
	[ "$i" -lt 3600 ] || die "still recovering after an hour"
	pg_ctl -D "$dir" status >/dev/null || { tail -20 "$dir/restore.log" >&2; die "recovery stopped"; }
	sleep 1
done
echo "pitr-restore: restored in $(($(date +%s) - t0)) s; last transaction replayed: $(grep -o 'last completed transaction was at log time [^"]*' "$dir/restore.log" | tail -1 | sed 's/.*log time //')"
[ -z "$sql" ] || q "$sql"
if [ "${PITR_KEEP:-}" = 1 ]; then
	stop
	trap - EXIT
	pg_ctl -D "$dir" status >/dev/null 2>&1 && die "the restored copy did not stop"
	sed -i '/^# pitr-restore begin$/,/^# pitr-restore end$/d' "$dir/postgresql.auto.conf"
	rm -f "$dir/restore.log"
	echo "pitr-restore: $dir is ready"
fi

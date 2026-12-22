#!/bin/bash
# P1-2: point-in-time recovery of the Compose stack (docs/guides/backup.md#point-in-time-recovery).
#
#   infrastructure/docker/pitr.sh status                 base backups, and the WAL archiver's state
#   infrastructure/docker/pitr.sh base                   a base backup now
#   infrastructure/docker/pitr.sh restore-check [TIME]   restore to TIME (default: the newest WAL) into a throwaway
#                                                        container, and count every table's rows there
#   infrastructure/docker/pitr.sh replace TIME --yes     replace the Compose database with its state at TIME: stops
#                                                        the stack, restores, copies the current data to the volume
#                                                        streamscale_pg_before_pitr, swaps, starts what ran before
#   infrastructure/docker/pitr.sh drill                  in containers of its own: write, pick a time, write more,
#                                                        restore to the time, check that exactly the first part is back
#
# TIME is a time with its zone, e.g. 2026-12-22T01:02:03Z. The drill needs only Docker and the images
# streamscale-postgres:16-pgvector and streamscale-objectstore:1.12.0 (make pitr-drill builds them).
set -euo pipefail
cd "$(dirname "$0")/../.."
pg_image=streamscale-postgres:16-pgvector
store_image=streamscale-objectstore:1.12.0
compose=(docker compose -f infrastructure/docker/docker-compose.yml --env-file .env)
# The object store of the Compose stack (dev credentials, as in docker-compose.yml).
s3=(-e WALG_S3_PREFIX=s3://streamscale-wal/postgres -e AWS_ENDPOINT=http://objectstore:7070 -e AWS_REGION=us-east-1
	-e AWS_S3_FORCE_PATH_STYLE=true -e AWS_ACCESS_KEY_ID=streamscale-dev -e AWS_SECRET_ACCESS_KEY=streamscale-dev-secret)
log() { echo "$(date -u +%H:%M:%S) pitr: $*" >&2; }

# Every table of the public schema and its rows, sorted.
COUNTS="SELECT string_agg(format('%s %s', c.relname, (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM public.%I', c.relname), false, true, '')))[1]), E'\n' ORDER BY c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')"

case ${1:-} in
status)
	"${compose[@]}" exec -T wal-backup wal-backup status
	"${compose[@]}" exec -T postgres psql -U streamscale -d streamscale -c \
		"SELECT archived_count, last_archived_wal, last_archived_time, failed_count, last_failed_time, now() - last_archived_time AS since_last FROM pg_stat_archiver"
	;;
base)
	"${compose[@]}" exec -T wal-backup wal-backup now
	;;
restore-check)
	target=${2:-latest}
	# On the container's own disk (removed with it), with no network but the object store's, and a memory limit.
	docker run --rm --network "${COMPOSE_PROJECT_NAME:-docker}_ss-backend" --cap-drop ALL --security-opt no-new-privileges --user 70:70 \
		--memory 768m --memory-swap 768m --oom-score-adj 900 "${s3[@]}" --entrypoint pitr-restore "$pg_image" \
		"$target" /var/lib/postgresql/data/restored "$COUNTS"
	;;
replace)
	target=${2:?TIME (a time with its zone, or latest)}
	[ "${3:-}" = --yes ] || { echo "pitr: this stops the stack and replaces its database; run again with --yes" >&2; exit 2; }
	when=$(date -u +%Y%m%dT%H%M%SZ)
	running=$("${compose[@]}" ps --services --status running | tr '\n' ' ')
	# A restore to a time stops at the first transaction after it, so one is recorded now (a transaction id and
	# nothing else). The WAL segment in use reaches the archive only when it is finished: finish it, and wait.
	pq() { "${compose[@]}" exec -T postgres psql -U streamscale -d streamscale -XAtqc "$1"; }
	pq "SELECT pg_current_xact_id()" >/dev/null || { log "PostgreSQL does not answer; nothing changed"; exit 1; }
	wal=$(pq "SELECT pg_walfile_name(pg_switch_wal())") || { log "PostgreSQL does not answer; nothing changed"; exit 1; }
	for _ in $(seq 1 120); do
		[ "$(pq "SELECT coalesce(last_archived_wal >= '$wal', false) FROM pg_stat_archiver")" = t ] && break
		sleep 1
	done
	[ "$(pq "SELECT coalesce(last_archived_wal >= '$wal', false) FROM pg_stat_archiver")" = t ] ||
		{ log "WAL segment $wal is not archived after 2 minutes (pitr.sh status); nothing changed"; exit 1; }
	log "WAL archived up to $wal; stopping the stack (was running: $running)"
	"${compose[@]}" stop >&2
	"${compose[@]}" start objectstore >&2
	# 1. restore into a folder of the data volume; 2. copy the current data to the volume streamscale_pg_before_pitr
	# (never into the data folder: base backups would take it along); 3. only then swap. Exit codes name the stage.
	docker run --rm --user 0 -v streamscale_pg_before_pitr:/aside --entrypoint chown "$pg_image" 70:70 /aside
	set +e
	# shellcheck disable=SC2016 # the script gets TIME and the stamp as $1 and $2
	"${compose[@]}" run --rm --no-deps -T --user 70:70 -e PITR_KEEP=1 -v streamscale_pg_before_pitr:/aside \
		--entrypoint sh postgres -c '
		set -u; d=/var/lib/postgresql/data; a=/aside/before-pitr-$2
		early() { rm -rf "$d/pitr-restored" "$a"; exit "$1"; } # nothing of it may stay in the data folder
		rm -rf "$d/pitr-restored"
		pitr-restore "$1" "$d/pitr-restored" || early 10
		mkdir "$a" && cd "$d" || early 11
		for f in * .[!.]*; do
			[ -e "$f" ] && [ "$f" != pitr-restored ] || continue
			cp -a "$f" "$a/" || early 11
		done
		[ "$(ls -A | grep -vx pitr-restored | sort)" = "$(ls -A "$a" | sort)" ] || early 11
		echo "pitr: the current data is in before-pitr-$2 of the volume streamscale_pg_before_pitr"
		for f in * .[!.]*; do
			[ -e "$f" ] && [ "$f" != pitr-restored ] || continue
			rm -rf "$f" || exit 12
		done
		mv pitr-restored/* pitr-restored/.[!.]* . 2>/dev/null; rmdir pitr-restored || exit 12' sh "$target" "$when" >&2
	rc=$?
	set -e
	case $rc in
	0) ;;
	10 | 11)
		log "FAILED before anything changed: the database is as it was; start it again with: docker compose start $running"
		exit 1
		;;
	*)
		log "FAILED while swapping (exit $rc): the data before is in before-pitr-$when of the volume streamscale_pg_before_pitr;"
		log "the data folder may be half swapped. Do not start PostgreSQL before putting one of the two in place."
		exit 1
		;;
	esac
	log "restored to $target; the data before it is in before-pitr-$when of the volume streamscale_pg_before_pitr"
	# shellcheck disable=SC2086 # one word per service
	"${compose[@]}" start $running >&2
	for _ in $(seq 1 60); do "${compose[@]}" exec -T postgres pg_isready -U streamscale -d streamscale >/dev/null 2>&1 && break; sleep 2; done
	"${compose[@]}" exec -T wal-backup wal-backup now >&2 || log "the new base backup failed; run: infrastructure/docker/pitr.sh base"
	log "done"
	;;
drill)
	id=pitr-drill-$$
	net=$id
	cleanup() { docker rm -f "$id-db" "$id-store" >/dev/null 2>&1 || true; docker network rm "$net" >/dev/null 2>&1 || true; }
	trap cleanup EXIT
	docker network create "$net" >/dev/null
	drill_s3=(-e WALG_S3_PREFIX=s3://wal/drill -e AWS_ENDPOINT=http://store:7070 -e AWS_REGION=us-east-1
		-e AWS_S3_FORCE_PATH_STYLE=true -e AWS_ACCESS_KEY_ID=drill-key -e AWS_SECRET_ACCESS_KEY=drill-secret-key)
	# A bucket of versitygw's posix store is a folder of its root.
	docker run -d --name "$id-store" --network "$net" --network-alias store --entrypoint sh \
		-e ROOT_ACCESS_KEY=drill-key -e ROOT_SECRET_KEY=drill-secret-key "$store_image" \
		-c 'mkdir -p /tmp/data/wal && exec versitygw --port :7070 posix /tmp/data' >/dev/null
	docker run -d --name "$id-db" --network "$net" -e POSTGRES_USER=streamscale -e POSTGRES_PASSWORD=drill \
		-e POSTGRES_DB=streamscale "${drill_s3[@]}" "$pg_image" postgres -c archive_mode=on -c archive_timeout=60 \
		-c 'archive_command=wal-g wal-push %p' >/dev/null
	sql() { docker exec "$id-db" psql -U streamscale -d streamscale -XAtqc "$1"; }
	for _ in $(seq 1 60); do sql 'SELECT 1' >/dev/null 2>&1 && break; sleep 1; done
	sql "CREATE TABLE drill (n int PRIMARY KEY, at timestamptz NOT NULL DEFAULT clock_timestamp());
		INSERT INTO drill (n) SELECT generate_series(1, 1000)" >/dev/null
	log "base backup"
	docker exec -u postgres -e PGHOST=/var/run/postgresql -e PGUSER=streamscale "$id-db" wal-backup now >&2
	sql "INSERT INTO drill (n) SELECT generate_series(1001, 2000)" >/dev/null
	sleep 1.5
	target=$(sql "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")
	sleep 1.5
	sql "INSERT INTO drill (n) SELECT generate_series(2001, 3000); DELETE FROM drill WHERE n <= 100" >/dev/null
	# Close the current WAL segment; PostgreSQL archives it within seconds (archive_timeout bounds the wait).
	t0=$(date +%s)
	wal=$(sql "SELECT pg_walfile_name(pg_switch_wal())")
	for _ in $(seq 1 120); do
		[ "$(sql "SELECT last_archived_wal >= '$wal' FROM pg_stat_archiver")" = t ] && break
		sleep 0.5
	done
	[ "$(sql "SELECT last_archived_wal >= '$wal' FROM pg_stat_archiver")" = t ] || { log "FAILED: $wal was not archived"; exit 1; }
	archived=$(($(date +%s) - t0))
	failed=$(sql "SELECT failed_count FROM pg_stat_archiver")
	log "WAL segment $wal archived $archived s after it was closed ($failed failed attempts); target $target"
	check() { # check TARGET WANT_ROWS WANT_MIN
		local out
		out=$(docker run --rm --network "$net" --user 70:70 "${drill_s3[@]}" --entrypoint pitr-restore "$pg_image" \
			"$1" /tmp/restored "SELECT count(*) || ' ' || min(n) || ' ' || max(n) FROM drill")
		echo "$out" | sed 's/^/  /' >&2
		[ "$(echo "$out" | tail -1)" = "$2 $3 $4" ] || { log "FAILED: restore to $1 has $(echo "$out" | tail -1), want $2 $3 $4"; exit 1; }
	}
	log "restore to $target: the first 2,000 rows, none of the later changes"
	check "$target" 2000 1 2000
	log "restore to the newest WAL: 3,000 rows written, the first 100 deleted"
	check latest 2900 101 3000
	log "drill passed"
	echo "{\"test\":\"pitr-drill\",\"target\":\"$target\",\"archived_after_switch_s\":$archived,\"archive_failures\":$failed,\"passed\":true}"
	;;
*)
	sed -n '2,16p' "$0"
	exit 2
	;;
esac

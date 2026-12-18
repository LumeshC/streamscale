#!/bin/bash
# Phase 12.5: backups of the Compose stack (docs/guides/backup.md).
#
#   infrastructure/docker/backup.sh backup          PostgreSQL dump + every object, checksums, prune
#   infrastructure/docker/backup.sh restore-check   restore the newest backup into a throwaway database and compare
#   infrastructure/docker/backup.sh prune           apply the retention (BACKUP_KEEP_DAILY, BACKUP_KEEP_WEEKLY)
#
# Backups go to BACKUP_DIR (default ~/streamscale-backups/compose), a folder on the Mac, outside the
# Docker disk. They hold account and extraction data: see docs/guides/backup.md for encrypting them and
# keeping a copy elsewhere. The live stack keeps running; the dump is one consistent snapshot.
set -euo pipefail
cd "$(dirname "$0")/../.."
root=${BACKUP_DIR:-$HOME/streamscale-backups/compose}
daily=${BACKUP_KEEP_DAILY:-7}
weekly=${BACKUP_KEEP_WEEKLY:-4}
scripts=$PWD/infrastructure/helm/streamscale/files/backup
pg_image=streamscale-postgres:16-pgvector
py_image=docker-extraction-worker # has Python and boto3
net=docker_ss-backend
mkdir -p "$root"
chmod 700 "$root"

run() { # run IMAGE [docker options...] -- COMMAND...
	local image=$1 opts=()
	shift
	while [ "$1" != -- ]; do opts+=("$1"); shift; done
	shift
	docker run --rm --network "$net" --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges \
		--user "$(id -u):$(id -g)" -v "$scripts:/scripts:ro" -v "$root:/backups" "${opts[@]}" "$image" "$@"
}

latest() { find "$root" -mindepth 1 -maxdepth 1 -type d -name '20*Z' | sort | tail -1; }

case ${1:-} in
backup)
	stamp=$(date -u +%Y%m%d-%H%M%SZ)
	work=.incomplete-$stamp
	t0=$(date +%s)
	# The backup role (P0-3): reads every table, changes nothing. Its password as docker-compose.yml takes it.
	pw=${DB_BACKUP_PASSWORD:-$(sed -n 's/^DB_BACKUP_PASSWORD=//p' .env 2>/dev/null | tail -1)}
	export DATABASE_URL="postgres://ss_backup:${pw:-local-backup-db-password}@postgres:5432/streamscale?sslmode=disable"
	run "$pg_image" --entrypoint bash -e DATABASE_URL \
		-- /scripts/backup-db.sh "/backups/$work" || { echo "backup failed; $root/$work left for inspection" >&2; exit 1; }
	run "$py_image" --entrypoint python \
		-e S3_ENDPOINT=http://objectstore:7070 -e S3_BUCKET=streamscale-extraction \
		-e S3_ACCESS_KEY_ID=streamscale-dev -e S3_SECRET_ACCESS_KEY=streamscale-dev-secret \
		-- /scripts/objects.py dump "/backups/$work"
	run "$py_image" --entrypoint python -- /scripts/objects.py finish "/backups/$work"
	chmod -R go-rwx "$root/$stamp"
	echo "backup: $root/$stamp ($(du -sh "$root/$stamp" | cut -f1)) in $(($(date +%s) - t0)) s"
	run "$py_image" --entrypoint python -- /scripts/objects.py prune /backups --daily "$daily" --weekly "$weekly"
	;;
restore-check)
	d=${2:-$(latest)}
	[ -n "$d" ] || { echo "no backup in $root" >&2; exit 1; }
	echo "restore-check: $d"
	# On disk (the image's own anonymous volume, removed with the container) and with a memory limit: the
	# database does not fit into the Docker VM's memory, and the live stack shares it.
	docker run --rm --network none --cap-drop ALL --security-opt no-new-privileges --user 70:70 \
		--memory 768m --memory-swap 768m --oom-score-adj 900 -e SCRATCH=/var/lib/postgresql/data \
		-v "$scripts:/scripts:ro" -v "$d:/backup:ro" --entrypoint bash "$pg_image" /scripts/restore-local.sh /backup
	;;
prune)
	run "$py_image" --entrypoint python -- /scripts/objects.py prune /backups --daily "$daily" --weekly "$weekly"
	;;
*)
	sed -n '2,11p' "$0"
	exit 2
	;;
esac

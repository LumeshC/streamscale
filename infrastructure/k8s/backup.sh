#!/usr/bin/env bash
# Phase 12.5: backups on Kubernetes (docs/guides/backup.md). The chart's CronJobs run them daily; this runs
# them now, restores one, or runs the timed restore drill.
#
#   infrastructure/k8s/backup.sh now                       run the backup CronJob now and wait
#   infrastructure/k8s/backup.sh check                     run the restore-check CronJob now and wait
#   infrastructure/k8s/backup.sh restore STAMP --yes-replace-data
#                                                          stop the applications, replace the database and
#                                                          put back the objects of backup STAMP, start them
#   infrastructure/k8s/backup.sh start                     start the applications that a failed restore left
#                                                          stopped, without restoring
#   infrastructure/k8s/backup.sh drill                     LOCAL TEST CLUSTER ONLY: back up, destroy the
#                                                          PostgreSQL and object-store volumes, restore,
#                                                          verify, and record the times
#
# KUBE_CONTEXT, K8S_NAMESPACE, K8S_RENDERER_NAMESPACE and RELEASE choose the target (default: the
# local test cluster). Drill results go to docs/benchmarks/phase-12-restore.jsonl.
set -euo pipefail

KCTX=${KUBE_CONTEXT:-colima-streamscale-k8s}
NS=${K8S_NAMESPACE:-streamscale}
RNS=${K8S_RENDERER_NAMESPACE:-streamscale-renderer}
REL=${RELEASE:-ss}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
RESULTS=${RESULTS:-$ROOT/docs/benchmarks/phase-12-restore.jsonl}
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

k() { kubectl --context "$KCTX" -n "$NS" "$@"; }
kr() { kubectl --context "$KCTX" -n "$RNS" "$@"; }
log() { echo "$(date -u +%H:%M:%S) $*" >&2; }
now() { python3 -c 'import time;print(f"{time.time():.3f}")'; }

# Waits for a Job to finish, prints its log, and fails if the Job failed.
wait_job() {
	local i st
	for i in $(seq 1200); do
		st=$(k get job "$1" -o jsonpath='{.status.succeeded}/{.status.failed}')
		case $st in 1/*) break ;; */[1-9]*) [ "$(k get job "$1" -o jsonpath='{.spec.backoffLimit}')" -lt "${st#*/}" ] && break ;; esac
		sleep 3
	done
	k logs "job/$1" --all-containers 2>&1 | grep -vE 'locale: not found|no usable system locales' >&2 || true
	[ "${st%/*}" = 1 ] || { log "job $1 failed"; return 1; }
}

run_cronjob() { # cronjob, job name
	k create job --from="cronjob/$1" "$2" >/dev/null
	wait_job "$2"
}

# The newest finished backup, read from the backup Job's last log line "finish: /backups/STAMP".
latest_stamp() {
	k logs "job/$1" -c objects 2>/dev/null | sed -n 's|^finish: /backups/\([0-9]*-[0-9]*Z\) .*|\1|p' | tail -1
}

# ---- stopping and starting the applications ----

APPS=(stream-processor analytics-api analytics-api-background dashboard extraction-pages extraction-documents egress-proxy event-generator intelligence-worker loadtest)
SCALED=(stream-processor extraction-pages extraction-documents intelligence-worker)

# How many copies each application had is kept in the cluster until they run again, so a restore that
# failed (or whose terminal was closed) can be repeated, or the applications started, from anywhere.
STATE=$REL-stopped-applications

stop_apps() {
	: >"$TMP/replicas"
	local ns a n saved=""
	saved=$(k get configmap "$STATE" --ignore-not-found -o jsonpath='{.data.replicas}')
	[ -z "$saved" ] || log "the applications were already stopped; their earlier copies are kept"
	while read -r ns a; do
		n=$(kubectl --context "$KCTX" -n "$ns" get deploy "$REL-$a" --ignore-not-found -o jsonpath='{.spec.replicas}')
		[ -n "$n" ] || continue # not part of this release
		[ "$n" != 0 ] || n=$(awk -v a="$a" '$2 == a {print $3}' <<<"$saved")
		echo "$ns $a ${n:-0}" >>"$TMP/replicas"
	done < <(printf "$NS %s\n" "${APPS[@]}"; echo "$RNS extraction-renderer")
	k create configmap "$STATE" --from-file=replicas="$TMP/replicas" --dry-run=client -o yaml | k apply -f - >/dev/null
	for a in "${SCALED[@]}"; do
		k annotate --overwrite scaledobject "$REL-$a" autoscaling.keda.sh/paused-replicas=0 >/dev/null 2>&1 || true
	done
	while read -r ns a n; do kubectl --context "$KCTX" -n "$ns" scale deploy "$REL-$a" --replicas=0 >/dev/null </dev/null; done <"$TMP/replicas"
	local i
	for i in $(seq 100); do
		[ -z "$(k get pods -o name | grep -E "/$REL-($(IFS='|'; echo "${APPS[*]}"))-" || true)" ] &&
			[ -z "$(kr get pods -o name 2>/dev/null)" ] && break
		sleep 3
	done
	log "applications stopped: $(tr '\n' ' ' <"$TMP/replicas")"
}

start_apps() {
	local ns a n
	k get configmap "$STATE" --ignore-not-found -o jsonpath='{.data.replicas}' >"$TMP/replicas"
	[ -s "$TMP/replicas" ] || { log "no stopped applications are recorded in $NS/$STATE"; return 1; }
	# A last line without a newline would be skipped by read.
	[ -z "$(tail -c1 "$TMP/replicas")" ] || echo >>"$TMP/replicas"
	while read -r ns a n; do
		kubectl --context "$KCTX" -n "$ns" scale deploy "$REL-$a" --replicas="$n" >/dev/null </dev/null
	done <"$TMP/replicas"
	for a in "${SCALED[@]}"; do
		k annotate scaledobject "$REL-$a" autoscaling.keda.sh/paused-replicas- >/dev/null 2>&1 || true
	done
	while read -r ns a n; do
		[ "$n" -gt 0 ] || continue
		kubectl --context "$KCTX" -n "$ns" rollout status deploy "$REL-$a" --timeout=10m >/dev/null </dev/null
	done <"$TMP/replicas"
	k delete configmap "$STATE" >/dev/null
	log "applications started: $(tr '\n' ' ' <"$TMP/replicas")"
}

# The newest migration Job of the chart's setup (the only one with the schema owner's address, P0-3).
migrate_job_json() {
	k get jobs -o json | python3 -c '
import json, sys
jobs = [j for j in json.load(sys.stdin)["items"]
        if j["spec"]["template"]["metadata"].get("labels", {}).get("streamscale.io/setup-job") == "migrate"]
if not jobs:
    sys.exit("no migration job of the chart in this namespace")
print(json.dumps(max(jobs, key=lambda j: j["metadata"]["creationTimestamp"])))'
}

# A Job like the backup CronJob's, but restoring STAMP: the database container runs restore-db.sh,
# the objects container uploads the objects. Same images, volumes and network rules; the database container
# gets the schema owner's address of the migration Job (the backup role only reads, P0-3).
restore_job() { # stamp, job name
	local migrate
	migrate=$(migrate_job_json) || return 1
	k get cronjob "$REL-backup" -o json | python3 -c '
import json, sys
stamp, name, migrate = sys.argv[1], sys.argv[2], json.loads(sys.argv[3])
owner = next(e for e in migrate["spec"]["template"]["spec"]["containers"][0]["env"] if e["name"] == "DATABASE_URL")
cj = json.load(sys.stdin)
job = {"apiVersion": "batch/v1", "kind": "Job",
       "metadata": {"name": name, "labels": cj["spec"]["jobTemplate"]["metadata"]["labels"]},
       "spec": cj["spec"]["jobTemplate"]["spec"]}
job["spec"]["backoffLimit"] = 0
pod = job["spec"]["template"]["spec"]
pod["initContainers"][0]["args"] = [f"bash /scripts/restore-db.sh /backups/{stamp}"]
pod["initContainers"][0]["env"] = [owner if e["name"] == "DATABASE_URL" else e for e in pod["initContainers"][0]["env"]]
pod["containers"][0]["args"] = [f"python /scripts/objects.py restore /backups/{stamp}"]
print(json.dumps(job))' "$1" "$2" "$migrate" | k apply -f - >/dev/null
	wait_job "$2" || return 1
	regrant_job "$2-roles"
}

# The restore leaves the tables without grants: the migration Job, run again, gives the services' roles theirs.
regrant_job() { # job name
	migrate_job_json | python3 -c '
import json, sys
name, m = sys.argv[1], json.load(sys.stdin)
tpl = m["spec"]["template"]
for k in ("controller-uid", "batch.kubernetes.io/controller-uid", "job-name", "batch.kubernetes.io/job-name"):
    tpl["metadata"].get("labels", {}).pop(k, None)
job = {"apiVersion": "batch/v1", "kind": "Job",
       "metadata": {"name": name, "labels": m["metadata"].get("labels", {})},
       "spec": {"backoffLimit": 3, "activeDeadlineSeconds": 900, "template": tpl}}
print(json.dumps(job))' "$1" | k apply -f - >/dev/null
	wait_job "$1"
}

case ${1:-} in
now)
	name=backup-manual-$(date -u +%Y%m%d-%H%M%S)
	run_cronjob "$REL-backup" "$name"
	log "backup $(latest_stamp "$name") finished"
	;;
check)
	run_cronjob "$REL-restore-check" "restore-check-manual-$(date -u +%Y%m%d-%H%M%S)"
	;;
restore)
	stamp=${2:?usage: backup.sh restore STAMP --yes-replace-data}
	[ "${3:-}" = --yes-replace-data ] || { echo "this replaces all data in $KCTX/$NS with backup $stamp; add --yes-replace-data" >&2; exit 2; }
	stop_apps
	restore_job "$stamp" "restore-$(date -u +%Y%m%d-%H%M%S)" ||
		{ log "restore failed; the applications stay stopped. Fix the cause and run the restore again, or run: $0 start"; exit 1; }
	start_apps
	;;
start) start_apps ;;
drill)
	[ "$KCTX" = colima-streamscale-k8s ] || { echo "the drill destroys data: local test cluster only" >&2; exit 2; }
	python3 "$ROOT/infrastructure/k8s/drill.py" "$0" "$KCTX" "$NS" "$REL" "$RESULTS"
	;;
_stop) stop_apps ;;
_backup) run_cronjob "$REL-backup" "$2"; latest_stamp "$2" ;;
_restore) restore_job "$2" "$3" ;;
*)
	sed -n '2,19p' "$0"
	exit 2
	;;
esac

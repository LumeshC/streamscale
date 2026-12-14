#!/usr/bin/env bash
# Phase 12.4 load and failure tests against the LOCAL TEST CLUSTER only (infrastructure/k8s/local.sh).
# Never point this at the Compose stack or a real deployment: it stops databases and kills pods.
#
#   infrastructure/k8s/tests.sh setup            test user for the loadtest pod (random password, never printed)
#   infrastructure/k8s/tests.sh load [NAME...]   events api extraction renderer           (default: all)
#   infrastructure/k8s/tests.sh failure [NAME...] kafka postgres redis objectstore kill-worker
#                                                 kill-processor kill-renderer network duplicates (default: all)
#
# Results: one JSON object per test, appended to docs/benchmarks/phase-12-load.jsonl or
# phase-12-failure.jsonl (override with RESULTS=...). Each line holds the measured values, the
# environment and the resources used; nothing is estimated. The event generator is stopped while
# the tests run and started again at the end; autoscaling is pinned where a test needs fixed copies.
set -euo pipefail

PROFILE=${K8S_PROFILE:-streamscale-k8s}
KCTX=colima-$PROFILE
NS=${K8S_NAMESPACE:-streamscale}
RNS=${K8S_RENDERER_NAMESPACE:-streamscale-renderer}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
TMP=$(mktemp -d)
HOLD=${HOLD_S:-30} # how long each dependency stays down

k() { kubectl --context "$KCTX" -n "$NS" "$@"; }
kr() { kubectl --context "$KCTX" -n "$RNS" "$@"; }
lt() { k exec deploy/ss-loadtest -- loadtest "$@"; }
now() { python3 -c 'import datetime;print(datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds").replace("+00:00","Z"))'; }
log() { echo "$(date -u +%H:%M:%S) $*" >&2; }
psql() { k exec ss-postgres-0 -- psql -U streamscale -d streamscale -Atc "$1"; }

# ---- environment and resources ----

environment() {
	python3 - "$KCTX" <<'EOF'
import json, subprocess, sys, platform
ctx = sys.argv[1]
def sh(*a):
    try: return subprocess.run(a, capture_output=True, text=True, timeout=30).stdout.strip()
    except Exception: return ""
node = json.loads(sh("kubectl", "--context", ctx, "get", "nodes", "-o", "json") or '{"items":[]}')["items"]
cap = node[0]["status"]["capacity"] if node else {}
print(json.dumps({
    "host": sh("sysctl", "-n", "machdep.cpu.brand_string") + f", {sh('sysctl', '-n', 'hw.ncpu')} CPUs, {int(sh('sysctl', '-n', 'hw.memsize') or 0) // 2**30} GiB",
    "cluster": f"Colima VM {ctx.removeprefix('colima-')}: k3s {node[0]['status']['nodeInfo']['kubeletVersion'] if node else '?'}, {cap.get('cpu')} CPUs, {cap.get('memory')} memory",
    "commit": sh("git", "rev-parse", "--short", "HEAD") + (" + uncommitted changes" if sh("git", "status", "--porcelain") else ""),
    "other_load": "the Compose stack runs in a separate 2-CPU VM on the same Mac",
}))
EOF
}

# Samples CPU and memory of every pod every 5 s (metrics-server) until stopped.
sample_start() {
	: >"$TMP/top"
	(while :; do
		ts=$(date +%s)
		{ k top pods --no-headers 2>/dev/null; kr top pods --no-headers 2>/dev/null; } | sed "s/^/$ts /" >>"$TMP/top"
		sleep 5
	done) &
	SAMPLER=$!
}
sample_stop() {
	kill "$SAMPLER" 2>/dev/null || true
	wait "$SAMPLER" 2>/dev/null || true
	python3 - "$TMP/top" <<'EOF'
import json, re, sys, collections
peak_cpu, peak_mem = collections.defaultdict(int), collections.defaultdict(int)
per_ts = collections.defaultdict(lambda: collections.defaultdict(int))
for line in open(sys.argv[1]):
    p = line.split()
    if len(p) < 4: continue
    ts, pod, cpu, mem = p[0], p[1], int(p[2].rstrip("m")), p[3]
    comp = re.sub(r"(-[0-9a-f]{8,10})?-[a-z0-9]{5}$|-\d+$", "", pod)
    mi = int(mem[:-2]) if mem.endswith("Mi") else int(mem[:-2]) * 1024 if mem.endswith("Gi") else 0
    per_ts[ts][comp] += cpu
    peak_mem[comp] = max(peak_mem[comp], mi)
for ts, comps in per_ts.items():
    for c, v in comps.items(): peak_cpu[c] = max(peak_cpu[c], v)
total = max((sum(c.values()) for c in per_ts.values()), default=0)
print(json.dumps({"samples": len(per_ts), "peak_total_cpu_m": total,
    "peak_cpu_m": dict(sorted(peak_cpu.items())), "peak_memory_mi": dict(sorted(peak_mem.items()))}))
EOF
}

# ---- cluster controls ----

generator() { k scale deploy/ss-event-generator --replicas="$1" >/dev/null 2>&1 || true; }
pin() { # pin a KEDA-scaled deployment to N copies, or unpin with "-"
	if [ "$2" = - ]; then
		k annotate scaledobject "$1" autoscaling.keda.sh/paused-replicas- >/dev/null 2>&1 || true
	else
		k annotate --overwrite scaledobject "$1" autoscaling.keda.sh/paused-replicas="$2" >/dev/null
		wait_replicas "deploy/$1" "$2"
	fi
}
wait_replicas() { # resource, ready count; at most 5 minutes
	local i
	for i in $(seq 150); do
		local ready total
		ready=$(k get "$1" -o jsonpath='{.status.readyReplicas}' 2>/dev/null || true)
		total=$(k get "$1" -o jsonpath='{.status.replicas}' 2>/dev/null || true)
		[ "${ready:-0}" = "$2" ] && [ "${total:-0}" = "$2" ] && return 0
		sleep 2
	done
	log "timeout waiting for $1 to have $2 ready copies"
	return 1
}
renderers() { # fix the renderer's copies (HPA) or restore the chart's values
	local lo hi
	if [ "$1" = - ]; then lo=$RENDER_MIN hi=$RENDER_MAX; else lo=$1 hi=$1; fi
	kr patch hpa ss-extraction-renderer --type merge -p "{\"spec\":{\"minReplicas\":$lo,\"maxReplicas\":$hi}}" >/dev/null
	[ "$1" = - ] || for i in $(seq 150); do
		[ "$(kr get deploy/ss-extraction-renderer -o jsonpath='{.status.readyReplicas}')" = "$1" ] &&
			[ "$(kr get deploy/ss-extraction-renderer -o jsonpath='{.status.replicas}')" = "$1" ] && break
		sleep 2
	done
}
processor_lag() { # total lag of the processor's consumer group on events
	k exec ss-kafka-0 -- /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server 127.0.0.1:9092 \
		--describe --group streamscale-processor 2>/dev/null | awk '$2=="events" && $6 ~ /^[0-9]+$/ {s+=$6} END {print s+0}'
}
wait_lag_zero() { # seconds until the processor's lag is 0 (polled every 2 s), at most 10 minutes
	local t0=$(date +%s) i
	for i in $(seq 300); do
		[ "$(processor_lag 2>/dev/null || echo x)" = 0 ] && { echo $(($(date +%s) - t0)); return 0; }
		sleep 2
	done
	echo -1
}

cleanup() {
	log "restoring: autoscaling, renderer copies, event generator"
	for so in ss-stream-processor ss-extraction-pages ss-extraction-documents; do pin "$so" -; done
	[ -n "${RENDER_MIN:-}" ] && renderers - || true
	generator 1
	[ -n "${SAMPLER:-}" ] && kill "$SAMPLER" 2>/dev/null || true
	rm -rf "$TMP"
}

record() { # file, then JSON fragments as name=file pairs; prints a one-line summary
	local out=$1; shift
	python3 - "$out" "$@" <<'EOF'
import json, sys
out, parts = sys.argv[1], sys.argv[2:]
rec = {}
for p in parts:
    k, _, v = p.partition("=")
    if v.startswith("@"):
        txt = open(v[1:]).read().strip()
        try: rec[k] = json.loads(txt.splitlines()[-1]) if txt else None
        except Exception: rec[k] = {"error": txt[-500:]}
    else:
        try: rec[k] = json.loads(v)
        except Exception: rec[k] = v
with open(out, "a") as f: f.write(json.dumps(rec, sort_keys=False) + "\n")
print(json.dumps({k: rec[k] for k in ("test", "pass") if k in rec}))
EOF
}

# ---- setup ----

setup() {
	if k get secret streamscale-loadtest >/dev/null 2>&1; then
		log "test user already set up"
	else
		local email=loadtest@example.com pw
		pw=$(openssl rand -hex 16)
		printf '%s' "$pw" | k exec -i deploy/ss-analytics-api -- streamscale-admin create-user --email "$email" --role user >/dev/null
		k create secret generic streamscale-loadtest --from-literal=email="$email" --from-file=password=<(printf '%s' "$pw") >/dev/null
		k label secret streamscale-loadtest streamscale.io/local-only=true >/dev/null
		unset pw
		log "created $email; password stored only in Secret streamscale-loadtest"
	fi
	k rollout restart deploy/ss-loadtest >/dev/null
	k rollout status deploy/ss-loadtest --timeout=120s >/dev/null
	k rollout status deploy/ss-fixtures --timeout=120s >/dev/null
}

# ---- load tests ----

load_events() {
	local p run t0 out
	for p in 1 3; do
		run=load-events-p$p-$(date +%s)
		log "events: 100,000 as fast as Kafka accepts them, $p processor(s)"
		pin ss-stream-processor "$p"
		sample_start
		lt events -run "$run" -count 100000 >"$TMP/ev" || true
		t0=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["started"])' "$TMP/ev")
		lt stored -run "$run" -expect 100000 -since "$t0" >"$TMP/st" || true
		sample_stop >"$TMP/res"
		lt windows -from "$t0" -to "$(now)" >"$TMP/win" || true
		out=$(python3 -c 'import json,sys;s=json.load(open(sys.argv[1]));w=json.load(open(sys.argv[2]));print(str(s.get("complete") is True and not w.get("mismatched_minutes")).lower())' "$TMP/st" "$TMP/win" 2>/dev/null || echo false)
		record "$RESULTS" test="events-burst-$p-processors" pass="$out" processors="$p" events=@"$TMP/ev" stored=@"$TMP/st" windows=@"$TMP/win" resources=@"$TMP/res" env="$ENVJSON"
	done
	run=load-steady-$(date +%s)
	log "events: steady 1,000/s for 120 s, 1 processor"
	pin ss-stream-processor 1
	sample_start
	lt events -run "$run" -count 120000 -rate 1000 >"$TMP/ev" || true
	t0=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["started"])' "$TMP/ev")
	lt stored -run "$run" -expect 120000 -since "$t0" >"$TMP/st" || true
	sample_stop >"$TMP/res"
	out=$(python3 -c 'import json,sys;print(str(json.load(open(sys.argv[1])).get("complete") is True).lower())' "$TMP/st" 2>/dev/null || echo false)
	record "$RESULTS" test="events-steady-1000-per-s" pass="$out" processors=1 events=@"$TMP/ev" stored=@"$TMP/st" resources=@"$TMP/res" env="$ENVJSON"
	pin ss-stream-processor -
}

load_api() {
	local c
	for c in 8 32; do
		log "api: $c clients for 60 s"
		sample_start
		lt api -concurrency "$c" -duration 60s >"$TMP/api" || true
		sample_stop >"$TMP/res"
		record "$RESULTS" test="api-$c-clients" pass="$(python3 -c 'import json,sys;print(str(json.load(open(sys.argv[1]))["errors"]==0).lower())' "$TMP/api" 2>/dev/null || echo false)" \
			api=@"$TMP/api" api_copies="$(k get deploy ss-analytics-api -o jsonpath='{.status.readyReplicas}')" resources=@"$TMP/res" env="$ENVJSON"
	done
}

load_extraction() {
	local w
	log "extraction: warm-up (not recorded)"
	pin ss-extraction-pages 1
	lt extract -run "warm-$(date +%s)" -sources 50 -per-job 50 -render never >/dev/null || true
	for w in 1 3 6; do
		log "extraction: 300 fixture pages, $w worker(s)"
		pin ss-extraction-pages "$w"
		sample_start
		lt extract -run "load-ext-w$w-$(date +%s)" -sources 300 -per-job 100 -render never >"$TMP/ex" || true
		sample_stop >"$TMP/res"
		record "$RESULTS" test="extraction-$w-workers" pass="$(python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));print(str(d.get("finished") is True and d["sources_succeeded"]==d["sources_total"]).lower())' "$TMP/ex" 2>/dev/null || echo false)" \
			workers="$w" extraction=@"$TMP/ex" resources=@"$TMP/res" env="$ENVJSON"
	done
	pin ss-extraction-pages -
}

load_renderer() {
	local r
	pin ss-extraction-pages 3
	for r in 1 2; do
		log "renderer: 40 browser-rendered pages, $r renderer(s), 3 workers"
		renderers "$r"
		sample_start
		lt extract -run "load-render-r$r-$(date +%s)" -sources 40 -per-job 40 -render always \
			-url 'http://fixtures.test/fixtures/spa.html?lt=%s-%d' >"$TMP/ex" || true
		sample_stop >"$TMP/res"
		record "$RESULTS" test="renderer-$r-copies" pass="$(python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));print(str(d.get("finished") is True and d["sources_succeeded"]==d["sources_total"]).lower())' "$TMP/ex" 2>/dev/null || echo false)" \
			renderers="$r" workers=3 extraction=@"$TMP/ex" resources=@"$TMP/res" env="$ENVJSON"
	done
	renderers -
	pin ss-extraction-pages -
}

# ---- failure tests ----
# Each: events at 200/s for 100 s (20,000) and, where relevant, extraction jobs big enough to still be
# running when the failure starts (2,000 pages, or 120 browser-rendered pages); the failure starts
# 10 s in and lasts $HOLD s. Afterwards every accepted event must be stored exactly once, the windows
# must equal the stored events, and every job must finish with each result stored once. A test whose
# extraction work had already finished when the failure started counts as failed (not exercised).

failure_run() { # name, inject-command, restore-command, ready-command, extraction: none|pages|render
	local name=$1 inject=$2 restore=$3 ready=$4 ext=$5 run t_inj t_res t_ready rec_lag t0 pass
	run=fail-$name-$(date +%s)
	log "failure: $name"
	sample_start
	lt events -run "$run" -count 20000 -rate 200 >"$TMP/ev" 2>&1 &
	local sender=$!
	: >"$TMP/ex"
	case $ext in
	pages) lt extract -run "$run" -sources 2000 -per-job 100 -render never -no-wait >"$TMP/ex" || true ;;
	render) lt extract -run "$run" -sources 120 -per-job 100 -render always -no-wait \
		-url 'http://fixtures.test/fixtures/spa.html?lt=%s-%d' >"$TMP/ex" || true ;;
	esac
	sleep 10
	t_inj=$(now); done_inj=$(sources_done "$run" "$ext"); eval "$inject"
	sleep "$HOLD"
	t_res=$(now); done_res=$(sources_done "$run" "$ext"); eval "$restore"
	eval "$ready"; t_ready=$(now)
	rec_lag=$(wait_lag_zero)
	wait "$sender" || true
	t0=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["started"])' "$TMP/ev" 2>/dev/null || now)
	lt stored -run "$run" -expect 20000 -since "$t0" >"$TMP/st" || true
	lt windows -from "$t0" -to "$(now)" >"$TMP/win" || true
	: >"$TMP/jobs"
	if [ -s "$TMP/ex" ]; then
		lt jobs -ids "$(python3 -c 'import json,sys;print(",".join(json.load(open(sys.argv[1]))["job_ids"]))' "$TMP/ex")" >"$TMP/jobs" || true
	fi
	sample_stop >"$TMP/res"
	pass=$(python3 - "$TMP/ev" "$TMP/st" "$TMP/win" "$TMP/jobs" <<'EOF'
import json, sys
def j(p):
    try: return json.loads(open(p).read().strip().splitlines()[-1])
    except Exception: return None
ev, st, win, jobs = map(j, sys.argv[1:])
ok = bool(ev and st and win) and ev.get("messages_not_accepted") == 0 and st.get("complete") is True \
    and st.get("dead_letters") == 0 and not win.get("mismatched_minutes")
if jobs is not None and open(sys.argv[4]).read().strip():
    ok = ok and jobs.get("finished") is True and jobs.get("result_rows") == jobs.get("sources_succeeded") \
        and jobs.get("results_with_missing_object") == 0
print(str(ok).lower())
EOF
)
	if [ "$ext" != none ] && ! [ "${done_inj%/*}" -lt "${done_inj#*/}" ] 2>/dev/null; then pass=false; fi
	record "$RESULTS" test="failure-$name" pass="$pass" injected="$t_inj" restored="$t_res" ready="$t_ready" \
		sources_done_at_failure="\"$done_inj\"" sources_done_at_restore="\"$done_res\"" \
		down_s="$HOLD" lag_zero_after_ready_s="$rec_lag" events=@"$TMP/ev" stored=@"$TMP/st" windows=@"$TMP/win" \
		jobs=@"$TMP/jobs" resources=@"$TMP/res" env="$ENVJSON"
}

# "finished/total" sources of a run's extraction jobs (from the database), or "-" without extraction.
sources_done() {
	[ "$2" = none ] && { echo -; return; }
	k exec ss-postgres-0 -- psql -U streamscale -d streamscale -Atc \
		"SELECT count(*) FILTER (WHERE status IN ('succeeded','failed')) || '/' || count(*) FROM extraction_sources WHERE normalized_url LIKE '%lt=$1-%'" 2>/dev/null || echo "?/?"
}

ready_sts() { echo "k rollout status statefulset/$1 --timeout=300s >/dev/null; k wait --for=condition=Ready pod/$1-0 --timeout=300s >/dev/null"; }
ready_deploy() { echo "k rollout status deploy/$1 --timeout=300s >/dev/null"; }

# Network cut: remove the policies that let the processor and page workers out (default-deny then
# refuses new connections), and end their PostgreSQL sessions so they must reconnect; restore after.
cut_network() {
	k get networkpolicy ss-stream-processor ss-extraction-pages -o json |
		python3 -c 'import json,sys;d=json.load(sys.stdin)
for i in d["items"]:
    m=i["metadata"]; [m.pop(x,None) for x in ("resourceVersion","uid","creationTimestamp","generation","managedFields")]
    m.get("annotations",{}).pop("kubectl.kubernetes.io/last-applied-configuration",None)
json.dump(d,sys.stdout)' >"$TMP/netpol.json"
	k delete networkpolicy ss-stream-processor ss-extraction-pages >/dev/null
	local ips
	ips=$(k get pods -l 'app.kubernetes.io/component in (stream-processor,extraction-pages)' -o jsonpath='{range .items[*]}{.status.podIP}{","}{end}' | sed 's/,$//; s/[^,]*/'"'&'"'/g')
	psql "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE host(client_addr) IN ($ips)" >/dev/null
}
restore_network() { k apply -f "$TMP/netpol.json" >/dev/null; }

failure_dupes() {
	local run t0 pass
	run=fail-duplicates-$(date +%s)
	log "failure: duplicate and late messages (20% sent twice, 10% 20 s late; allowed lateness 30 s)"
	sample_start
	lt events -run "$run" -count 20000 -rate 400 -dup 0.2 -late 0.1 -late-sec 20 >"$TMP/ev" || true
	t0=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["started"])' "$TMP/ev")
	lt stored -run "$run" -expect 20000 -since "$t0" >"$TMP/st" || true
	lt windows -from "$(python3 -c 'import datetime,sys;print((datetime.datetime.fromisoformat(sys.argv[1].replace("Z","+00:00"))-datetime.timedelta(seconds=30)).isoformat())' "$t0")" -to "$(now)" >"$TMP/win" || true
	sample_stop >"$TMP/res"
	pass=$(python3 -c 'import json,sys;s=json.load(open(sys.argv[1]));w=json.load(open(sys.argv[2]));print(str(s.get("complete") is True and not w.get("mismatched_minutes")).lower())' "$TMP/st" "$TMP/win" 2>/dev/null || echo false)
	record "$RESULTS" test="failure-duplicates-and-late" pass="$pass" events=@"$TMP/ev" stored=@"$TMP/st" windows=@"$TMP/win" resources=@"$TMP/res" env="$ENVJSON"
}

failure() {
	case $1 in
	kafka) failure_run kafka "k scale statefulset/ss-kafka --replicas=0 >/dev/null" "k scale statefulset/ss-kafka --replicas=1 >/dev/null" "$(ready_sts ss-kafka)" pages ;;
	postgres) failure_run postgres "k scale statefulset/ss-postgres --replicas=0 >/dev/null" "k scale statefulset/ss-postgres --replicas=1 >/dev/null" "$(ready_sts ss-postgres)" pages ;;
	redis) failure_run redis "k scale deploy/ss-redis --replicas=0 >/dev/null" "k scale deploy/ss-redis --replicas=1 >/dev/null" "$(ready_deploy ss-redis)" pages ;;
	objectstore) failure_run objectstore "k scale statefulset/ss-objectstore --replicas=0 >/dev/null" "k scale statefulset/ss-objectstore --replicas=1 >/dev/null" "$(ready_sts ss-objectstore)" pages ;;
	kill-worker) failure_run kill-worker "k delete pod -l app.kubernetes.io/component=extraction-pages --grace-period=0 --force >/dev/null 2>&1" true "$(ready_deploy ss-extraction-pages)" pages ;;
	kill-processor) failure_run kill-processor "k delete pod -l app.kubernetes.io/component=stream-processor --grace-period=0 --force >/dev/null 2>&1" true "$(ready_deploy ss-stream-processor)" none ;;
	kill-renderer) failure_run kill-renderer "kr delete pod -l app.kubernetes.io/component=extraction-renderer --grace-period=0 --force >/dev/null 2>&1" true "kr rollout status deploy/ss-extraction-renderer --timeout=300s >/dev/null" render ;;
	network) failure_run network cut_network restore_network true pages ;;
	duplicates) failure_dupes ;;
	*) echo "unknown failure test $1" >&2; exit 2 ;;
	esac
}

# ---- main ----

cmd=${1:-}; shift || true
[ "$(kubectl config get-contexts -o name | grep -cx "$KCTX")" = 1 ] || { echo "no context $KCTX: start the test cluster first" >&2; exit 1; }
case $cmd in
setup) setup; exit 0 ;;
load | failure) ;;
*) sed -n '2,14p' "$0"; exit 2 ;;
esac
k get secret streamscale-loadtest >/dev/null 2>&1 || setup
RESULTS=${RESULTS:-$ROOT/docs/benchmarks/phase-12-$cmd.jsonl}
RENDER_MIN=$(kr get hpa ss-extraction-renderer -o jsonpath='{.spec.minReplicas}')
RENDER_MAX=$(kr get hpa ss-extraction-renderer -o jsonpath='{.spec.maxReplicas}')
trap cleanup EXIT
ENVJSON=$(environment)
generator 0
wait_replicas deploy/ss-event-generator 0 2>/dev/null || true
if [ "$cmd" = load ]; then
	[ $# -gt 0 ] || set -- events api extraction renderer
	for t in "$@"; do "load_$t"; done
else
	[ $# -gt 0 ] || set -- kafka postgres redis objectstore kill-worker kill-processor kill-renderer network duplicates
	for t in "$@"; do failure "$t"; done
fi
log "results appended to $RESULTS"

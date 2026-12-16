"""Phase 12.5 restore drill on the LOCAL TEST CLUSTER (run by `infrastructure/k8s/backup.sh drill`).

1. Reads 20 extraction results through the API, as the load-test user.
2. Stops the applications, takes a backup, and fingerprints every table (row count and an
   order-independent hash of all rows).
3. Disaster: deletes the PostgreSQL and object-store pods and their volumes; they come back empty.
4. Restores the backup (database, then objects) and starts the applications.
5. Checks every table's fingerprint (before the applications start, as they add rows at once), the
   same 20 results through the API, and that new events are processed again. Records the times as one JSON line.

Nothing is estimated: every duration is measured here, and the drill fails on any difference.
"""

from __future__ import annotations

import datetime as dt
import hashlib
import http.cookiejar
import json
import os
import subprocess
import sys
import tempfile
import time
import urllib.request

SCRIPT, CTX, NS, REL, RESULTS = sys.argv[1:6]
RNS = os.environ.get("K8S_RENDERER_NAMESPACE", "streamscale-renderer")
PORT = 18082


def log(msg: str) -> None:
    print(time.strftime("%H:%M:%S", time.gmtime()), msg, file=sys.stderr, flush=True)


def kubectl(*args: str, inp: str | None = None, check: bool = True) -> str:
    r = subprocess.run(["kubectl", "--context", CTX, "-n", NS, *args], input=inp, capture_output=True, text=True)
    if check and r.returncode:
        raise SystemExit(f"kubectl {' '.join(args)}: {r.stderr.strip()}")
    return r.stdout


def psql(sql: str) -> str:
    return kubectl("exec", f"{REL}-postgres-0", "--", "psql", "-U", "streamscale", "-d", "streamscale", "-XAtqc", sql).strip()


def backup_sh(*args: str) -> str:
    r = subprocess.run(["bash", SCRIPT, *args], capture_output=True, text=True)
    sys.stderr.write(r.stderr)
    if r.returncode:
        raise SystemExit(f"backup.sh {' '.join(args)} failed")
    return r.stdout.strip()


def fingerprints() -> dict[str, list]:
    tables = psql("SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY 1").split()
    out = {}
    for t in tables:
        row = psql(f'SELECT count(*), coalesce(sum(hashtextextended(x::text, 0)::numeric), 0) FROM public."{t}" x')
        n, h = row.split("|")
        out[t] = [int(n), h]
    return out


class API:
    def __init__(self) -> None:
        self.pf = None
        sec = json.loads(kubectl("get", "secret", "streamscale-loadtest", "-o", "json"))["data"]
        import base64
        creds = {k: base64.b64decode(sec[k]).decode() for k in ("email", "password")}
        self.jar = http.cookiejar.CookieJar()
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        for _ in range(90):
            # A port-forward ends when its pod goes away or is not ready yet; start it again.
            if self.pf is None or self.pf.poll() is not None:
                self.pf = subprocess.Popen(
                    ["kubectl", "--context", CTX, "-n", NS, "port-forward", f"svc/{REL}-analytics-api", f"{PORT}:8082"],
                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                time.sleep(1)
            try:
                self.req("POST", "/v1/auth/login", creds)
                return
            except Exception:
                time.sleep(1)
        raise SystemExit("could not sign in to the API through the port-forward")

    def req(self, method: str, path: str, body: dict | None = None) -> bytes:
        r = urllib.request.Request(f"http://127.0.0.1:{PORT}{path}", method=method,
                                   data=json.dumps(body).encode() if body else None,
                                   headers={"Content-Type": "application/json"})
        with self.op.open(r, timeout=30) as resp:
            return resp.read()

    def close(self) -> None:
        self.pf.terminate()
        self.pf.wait()


def results(api: API, samples: list[tuple[str, str]]) -> dict[str, str]:
    return {f"{j}/{s}": hashlib.sha256(api.req("GET", f"/v1/extractions/{j}/sources/{s}/result")).hexdigest()
            for j, s in samples}


def wait_ready(pod: str, start: float) -> float:
    for _ in range(200):
        st = kubectl("get", "pod", pod, "-o", "jsonpath={.status.containerStatuses[0].ready}", check=False)
        if st == "true":
            return time.time() - start
        time.sleep(3)
    raise SystemExit(f"{pod} did not come back")


def main() -> None:
    rec: dict = {"test": "restore-drill", "objects": None, "started": dt.datetime.now(dt.UTC).isoformat(timespec="seconds")}
    owner = "user:" + psql("SELECT user_id FROM users WHERE email = 'loadtest@example.com'")
    samples = [tuple(r.split("|")) for r in psql(
        "SELECT s.job_id, s.source_id FROM extraction_sources s JOIN extraction_jobs j USING (job_id) "
        f"WHERE s.status = 'succeeded' AND j.owner = '{owner}' ORDER BY s.source_id LIMIT 20").splitlines()]
    if len(samples) < 20:
        raise SystemExit("the drill needs 20 succeeded results of the load-test user (run tests.sh load first)")

    api = API()
    before_api = results(api, samples)
    api.close()
    log(f"read {len(before_api)} results through the API")

    # Not deleted: if the drill fails half-way, it still says how many copies each application had.
    replicas = os.path.join(tempfile.mkdtemp(prefix="drill-"), "replicas")
    t = time.time()
    backup_sh("_stop", replicas)
    rec["stop_apps_s"] = round(time.time() - t, 1)

    t = time.time()
    stamp = backup_sh("_backup", f"drill-backup-{int(t)}")
    rec["backup_s"] = round(time.time() - t, 1)
    rec["backup"] = stamp
    before = fingerprints()
    rec["tables"] = len(before)
    rec["rows"] = sum(v[0] for v in before.values())
    log(f"backup {stamp}: {rec['tables']} tables, {rec['rows']} rows fingerprinted")

    # ---- disaster: both data volumes lost ----
    t_disaster = time.time()
    for comp in ("postgres", "objectstore"):
        kubectl("delete", "pvc", f"data-{REL}-{comp}-0", "--wait=false")
        kubectl("delete", "pod", f"{REL}-{comp}-0", "--wait=true")
    pg = wait_ready(f"{REL}-postgres-0", t_disaster)
    os_ = wait_ready(f"{REL}-objectstore-0", t_disaster)
    rec["empty_dependencies_ready_s"] = round(max(pg, os_), 1)
    tables_left = psql("SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")
    if tables_left != "0":
        raise SystemExit(f"the new PostgreSQL volume is not empty ({tables_left} tables)")
    log(f"data volumes destroyed; empty PostgreSQL and object store ready after {rec['empty_dependencies_ready_s']} s")

    # ---- restore ----
    t = time.time()
    r = subprocess.run(["bash", SCRIPT, "_restore", stamp, f"drill-restore-{int(t)}"], capture_output=True, text=True)
    sys.stderr.write(r.stderr)
    if r.returncode:
        raise SystemExit("restore failed")
    rec["restore_s"] = round(time.time() - t, 1)
    for line in r.stderr.splitlines():
        if line.startswith("restore-check: database restored in"):
            rec["restore_database_s"] = int(line.split()[-2])
        if line.startswith("restore: ") and "objects uploaded" in line:
            rec["objects"] = int(line.split()[1])
            rec["restore_objects_s"] = float(line.split(" in ")[1].split()[0])

    # Fingerprints before the applications start again (they add events and windows at once).
    after = fingerprints()
    diff = sorted(t for t in set(before) | set(after) if before.get(t) != after.get(t))
    rec["tables_equal"] = not diff
    if diff:
        rec["tables_differing"] = {t: [before.get(t), after.get(t)] for t in diff}
    log(f"restored: {len(after)} tables, {'all equal' if not diff else 'DIFFERENT: ' + ', '.join(diff)}")

    t = time.time()
    backup_sh("_start", replicas)
    rec["start_apps_s"] = round(time.time() - t, 1)
    rec["disaster_to_service_s"] = round(time.time() - t_disaster, 1)

    # ---- verification after the start ----

    api = API()
    after_api = results(api, samples)
    api.close()
    rec["api_results_checked"] = len(after_api)
    rec["api_results_equal"] = after_api == before_api

    # New events stored after the applications started (the generator runs on the test cluster).
    started_at = psql("SELECT now()")
    t = time.time()
    new = False
    while time.time() - t < 180 and not new:
        new = psql(f"SELECT EXISTS (SELECT 1 FROM events WHERE ingested_at > '{started_at}')") == "t"
        if not new:
            time.sleep(3)
    rec["new_events_stored_after_s"] = round(time.time() - t, 1) if new else None

    rec["pass"] = bool(rec["tables_equal"] and rec["api_results_equal"] and rec["new_events_stored_after_s"] is not None)
    rec["finished"] = dt.datetime.now(dt.UTC).isoformat(timespec="seconds")
    with open(RESULTS, "a") as f:
        f.write(json.dumps(rec) + "\n")
    print(json.dumps(rec, indent=1))
    if not rec["pass"]:
        raise SystemExit("restore drill FAILED")


if __name__ == "__main__":
    main()

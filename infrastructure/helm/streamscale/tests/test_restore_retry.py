"""Tests of infrastructure/k8s/backup.sh against a simulated cluster: how many copies of each
application run after a failed restore, a repeated one, and `start`.

    python3 -m unittest discover -s infrastructure/helm/streamscale/tests
"""

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[3] / "k8s" / "backup.sh"
STAMP = "20261214-011012Z"
BEFORE = {"ss-stream-processor": 1, "ss-analytics-api": 2, "ss-analytics-api-background": 1, "ss-dashboard": 2, "ss-egress-proxy": 2,
          "ss-extraction-pages": 1, "ss-extraction-documents": 0, "ss-extraction-renderer": 1}

# kubectl, as far as backup.sh uses it; the state is one JSON file.
FAKE = r'''#!%s
import json, os, sys
path = os.environ["FAKE_STATE"]
s = json.load(open(path))
a = sys.argv[1:]
while a and a[0] in ("--context", "-n"):
    a = a[2:]
out = next((a[i + 1] for i, x in enumerate(a) if x == "-o"), "")
verb, kind = a[0], a[1] if len(a) > 1 else ""
if verb == "get" and kind == "deploy":
    print(s["deploy"].get(a[2], ""), end="")
elif verb == "get" and kind == "configmap":
    print(s["configmaps"].get(a[2], ""), end="")
elif verb == "get" and kind == "cronjob":
    c = {"initContainers": [{"env": [{"name": "DATABASE_URL", "value": "backup-role"}, {"name": "TZ", "value": "UTC"}]}],
         "containers": [{}]}
    print(json.dumps({"spec": {"jobTemplate": {"metadata": {"labels": {}}, "spec": {"template": {"spec": c}}}}}))
elif verb == "get" and kind == "jobs":
    def migrate(url, created):
        return {"metadata": {"labels": {"app": "setup"}, "creationTimestamp": created},
                "spec": {"template": {"metadata": {"labels": {"streamscale.io/setup-job": "migrate", "job-name": "old"}},
                                      "spec": {"containers": [{"env": [{"name": "DATABASE_URL", "value": url}]}]}}}}
    other = {"metadata": {"creationTimestamp": "2026-12-18T00:00:00Z"},
             "spec": {"template": {"metadata": {"labels": {}}, "spec": {"containers": [{"env": []}]}}}}
    items = [migrate("old-owner", "2026-12-01T00:00:00Z"), migrate("owner", "2026-12-10T00:00:00Z"), other]
    print(json.dumps({"items": items if s.get("migrate_job", True) else [other]}))
elif verb == "get" and kind == "job":
    print("0" if "backoffLimit" in out else "/1" if s["restore_fails"] else "1/", end="")
elif verb == "create" and kind == "configmap":
    f = next(x for x in a if x.startswith("--from-file=replicas=")).split("=", 2)[2]
    print(json.dumps({"kind": "ConfigMap", "name": a[2], "replicas": open(f).read()}))
elif verb == "apply":
    d = json.load(sys.stdin)
    if d["kind"] == "ConfigMap":
        s["configmaps"][d["name"]] = d["replicas"]
    elif d["metadata"]["name"].endswith("-roles"):
        tpl = d["spec"]["template"]
        s["regrants"] = s.get("regrants", 0) + 1
        s["regrant_url"] = tpl["spec"]["containers"][0]["env"][0]["value"]
        s["regrant_labels"] = tpl["metadata"]["labels"]
        s["copies_during_regrant"] = sum(s["deploy"].values())
    else:
        s["restores"] += 1
        s["restore_env"] = d["spec"]["template"]["spec"]["initContainers"][0]["env"]
        s["copies_during_restore"] = sum(s["deploy"].values())
elif verb == "delete" and kind == "configmap":
    del s["configmaps"][a[2]]
elif verb == "scale":
    s["deploy"][a[2]] = int(next(x for x in a if x.startswith("--replicas=")).split("=")[1])
elif verb not in ("annotate", "rollout", "logs", "get"):
    sys.exit("unexpected kubectl call: " + " ".join(sys.argv[1:]))
if verb in ("scale", "delete", "apply"):  # only these: piped calls run at the same time
    json.dump(s, open(path, "w"))
''' % sys.executable


class RestoreRetry(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        (root / "kubectl").write_text(FAKE)
        (root / "kubectl").chmod(0o755)
        self.state = root / "state.json"
        self.save({"deploy": dict(BEFORE), "configmaps": {}, "restore_fails": False, "restores": 0})
        self.env = {**os.environ, "PATH": f"{root}:{os.environ['PATH']}", "FAKE_STATE": str(self.state)}

    def tearDown(self):
        self.tmp.cleanup()

    def load(self):
        return json.loads(self.state.read_text())

    def save(self, s):
        self.state.write_text(json.dumps(s))

    def run_sh(self, *args):
        return subprocess.run(["bash", str(SCRIPT), *args], env=self.env, capture_output=True, text=True, timeout=60)

    def restore(self, fails=False):
        self.save({**self.load(), "restore_fails": fails})
        return self.run_sh("restore", STAMP, "--yes-replace-data")

    def assert_back(self):
        s = self.load()
        self.assertEqual(s["deploy"], BEFORE)
        self.assertEqual(s["configmaps"], {})

    def test_restore(self):
        r = self.restore()
        self.assertEqual(r.returncode, 0, r.stderr)
        s = self.load()
        self.assertEqual(s["copies_during_restore"], 0)
        # The backup role only reads: the restore writes as the schema owner of the newest migration Job.
        self.assertEqual(s["restore_env"], [{"name": "DATABASE_URL", "value": "owner"}, {"name": "TZ", "value": "UTC"}])
        # Afterwards the migration Job runs again, before the applications start, to grant the roles.
        self.assertEqual(s["regrants"], 1)
        self.assertEqual(s["regrant_url"], "owner")
        self.assertEqual(s["regrant_labels"], {"streamscale.io/setup-job": "migrate"})
        self.assertEqual(s["copies_during_regrant"], 0)
        self.assert_back()

    def test_no_migration_job(self):
        self.save({**self.load(), "migrate_job": False})
        r = self.restore()
        self.assertEqual(r.returncode, 1)
        self.assertIn("no migration job", r.stderr)
        self.assertEqual(self.load()["restores"], 0)
        self.assertEqual(sum(self.load()["deploy"].values()), 0)

    def test_repeated_after_failures(self):
        for _ in range(2):
            r = self.restore(fails=True)
            self.assertEqual(r.returncode, 1)
            self.assertNotIn("regrants", self.load())
            self.assertIn("stay stopped", r.stderr)
            self.assertEqual(sum(self.load()["deploy"].values()), 0)
        r = self.restore()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assert_back()

    def test_start_after_failure(self):
        self.restore(fails=True)
        r = self.run_sh("start")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.load()["restores"], 1)
        self.assert_back()

    def test_copies_changed_by_hand_after_a_failure(self):
        self.restore(fails=True)
        s = self.load()
        s["deploy"]["ss-analytics-api"] = 3
        self.save(s)
        self.assertEqual(self.restore().returncode, 0)
        self.assertEqual(self.load()["deploy"], {**BEFORE, "ss-analytics-api": 3})

    def test_start_with_nothing_stopped(self):
        r = self.run_sh("start")
        self.assertEqual(r.returncode, 1)
        self.assertEqual(self.load()["deploy"], BEFORE)

    def test_needs_confirmation(self):
        self.assertEqual(self.run_sh("restore", STAMP).returncode, 2)
        self.assertEqual(self.load()["deploy"], BEFORE)


if __name__ == "__main__":
    unittest.main()

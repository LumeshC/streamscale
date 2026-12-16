"""Tests of files/backup/objects.py that need no object store: retention, checksums, finish.

    python3 -m unittest discover -s infrastructure/helm/streamscale/tests
"""

import json
import sys
import tempfile
import unittest
from datetime import UTC, datetime, timedelta
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "files" / "backup"))
import objects  # noqa: E402

NOW = datetime(2026, 12, 14, 3, 0, tzinfo=UTC)


def stamp(t: datetime) -> str:
    return t.strftime("%Y%m%d-%H%M%SZ")


class Prune(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def names(self):
        return sorted(p.name for p in self.root.iterdir())

    def test_keeps_seven_days_and_four_weeks(self):
        for i in range(60):
            (self.root / stamp(NOW - timedelta(days=i))).mkdir()
        objects.prune(self.root, 7, 4, NOW)
        kept = self.names()
        days = sorted(n[:8] for n in kept)
        self.assertEqual(days[-7:], [(NOW - timedelta(days=i)).strftime("%Y%m%d") for i in range(6, -1, -1)])
        weeks = {datetime.strptime(n, "%Y%m%d-%H%M%SZ").isocalendar()[:2] for n in kept}
        self.assertEqual(len(weeks), 4)
        self.assertEqual(len(kept), 9)  # 7 days, and 2 older weeks

    def test_newest_of_a_day_wins_and_unrelated_folders_stay(self):
        (self.root / "20261214-010000Z").mkdir()
        (self.root / "20261214-030000Z").mkdir()
        (self.root / "notes").mkdir()
        objects.prune(self.root, 7, 4, NOW)
        self.assertEqual(self.names(), ["20261214-030000Z", "notes"])

    def test_unfinished_backups_removed_after_a_day(self):
        (self.root / ".incomplete-20261212-000000Z").mkdir()
        (self.root / ".incomplete-20261214-020000Z").mkdir()
        objects.prune(self.root, 7, 4, NOW)
        self.assertEqual(self.names(), [".incomplete-20261214-020000Z"])

    def test_idempotent(self):
        for i in range(40):
            (self.root / stamp(NOW - timedelta(days=i, hours=i % 5))).mkdir()
        objects.prune(self.root, 7, 4, NOW)
        first = self.names()
        self.assertEqual(objects.prune(self.root, 7, 4, NOW), [])
        self.assertEqual(self.names(), first)


class FinishAndVerify(unittest.TestCase):
    def test_finish_writes_checksums_and_verify_detects_changes(self):
        with tempfile.TemporaryDirectory() as t:
            d = Path(t) / ".incomplete-20261214-030000Z"
            (d / "objects" / "a").mkdir(parents=True)
            (d / "db.dump").write_bytes(b"dump")
            (d / "db-counts.txt").write_text("events 3\nusers 1\n")
            (d / "objects" / "a" / "x").write_bytes(b"hello")
            (d / "objects.tsv").write_text("a/x\t5\t" + objects.sha256_file(d / "objects" / "a" / "x") + "\n")
            final = objects.finish(d)
            self.assertEqual(final.name, "20261214-030000Z")
            meta = json.loads((final / "meta.json").read_text())
            self.assertEqual((meta["objects"], meta["object_bytes"], meta["rows"]), (1, 5, {"events": 3, "users": 1}))
            objects.verify(final)
            (final / "objects" / "a" / "x").write_bytes(b"hellp")
            with self.assertRaises(SystemExit):
                objects.verify(final)

    def test_keys_cannot_escape_the_backup(self):
        with tempfile.TemporaryDirectory() as t:
            for key in ("../x", "/etc/passwd", "a/../../x"):
                with self.assertRaises(SystemExit):
                    objects.safe_path(Path(t), key)
            self.assertEqual(objects.safe_path(Path(t), "a/b"), (Path(t) / "a/b").resolve())


if __name__ == "__main__":
    unittest.main()

"""Phase 12.5: the object-store part of a backup, checksums, pruning and object restore.

    objects.py dump DIR      copy every object of the bucket to DIR/objects/, list them in DIR/objects.tsv
    objects.py finish DIR    write DIR/meta.json and DIR/SHA256SUMS, then rename .incomplete-STAMP to STAMP
    objects.py restore DIR   check the checksums, upload DIR/objects/ to the bucket, check the bucket
    objects.py verify DIR    check the checksums only
    objects.py prune ROOT [--daily 7] [--weekly 4]

dump and restore need boto3 and S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY_ID, S3_SECRET_ACCESS_KEY (the
extraction worker image has both). finish and prune need only Python 3. Backups are folders named
YYYYMMDD-HHMMSSZ (UTC); a folder still being written is named .incomplete-YYYYMMDD-HHMMSSZ.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

NAME = re.compile(r"^\d{8}-\d{6}Z$")


def sha256_file(p: Path) -> str:
    h = hashlib.sha256()
    with p.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def s3():
    import boto3  # only dump and restore need it
    from botocore.config import Config

    return boto3.client(
        "s3",
        endpoint_url=os.environ["S3_ENDPOINT"],
        region_name=os.environ.get("S3_REGION", "us-east-1"),
        aws_access_key_id=os.environ["S3_ACCESS_KEY_ID"],
        aws_secret_access_key=os.environ["S3_SECRET_ACCESS_KEY"],
        config=Config(s3={"addressing_style": "path"}, retries={"max_attempts": 5, "mode": "standard"}),
    )


def safe_path(root: Path, key: str) -> Path:
    p = (root / key).resolve()
    if not str(p).startswith(str(root.resolve()) + os.sep) or key.startswith("/"):
        raise SystemExit(f"refusing object key outside the backup: {key!r}")
    return p


def dump(d: Path) -> None:
    bucket = os.environ["S3_BUCKET"]
    c = s3()
    root = d / "objects"
    root.mkdir(parents=True, exist_ok=True)
    rows, total = [], 0
    t0 = time.monotonic()
    for page in c.get_paginator("list_objects_v2").paginate(Bucket=bucket):
        for o in page.get("Contents", []):
            key = o["Key"]
            dest = safe_path(root, key)
            dest.parent.mkdir(parents=True, exist_ok=True)
            c.download_file(bucket, key, str(dest))
            size = dest.stat().st_size
            rows.append((key, size, sha256_file(dest)))
            total += size
    rows.sort()
    with (d / "objects.tsv").open("w") as f:
        for key, size, digest in rows:
            f.write(f"{key}\t{size}\t{digest}\n")
    # Every object the database referenced at the snapshot must be in the backup.
    referenced = d / "db-objects.txt"
    if referenced.exists():
        have = {r[0] for r in rows}
        missing = [k for k in referenced.read_text().split() if k not in have]
        if missing:
            raise SystemExit(f"objects: {len(missing)} objects the database references are not in the bucket, e.g. {missing[0]}")
    print(f"objects: {len(rows)} objects, {total} bytes in {time.monotonic() - t0:.1f} s")


def finish(d: Path) -> Path:
    files = sorted(p for p in d.rglob("*") if p.is_file() and p.name not in ("SHA256SUMS", "meta.json"))
    with (d / "SHA256SUMS").open("w") as f:
        for p in files:
            f.write(f"{sha256_file(p)}  {p.relative_to(d).as_posix()}\n")
    counts = {}
    if (d / "db-counts.txt").exists():
        for line in (d / "db-counts.txt").read_text().splitlines():
            t, _, n = line.rpartition(" ")
            counts[t] = int(n)
    objs = (d / "objects.tsv").read_text().splitlines() if (d / "objects.tsv").exists() else []
    stamp = d.name.removeprefix(".incomplete-")
    meta = {
        "created": datetime.strptime(stamp, "%Y%m%d-%H%M%SZ").replace(tzinfo=UTC).isoformat(),
        "db_dump_bytes": (d / "db.dump").stat().st_size if (d / "db.dump").exists() else 0,
        "objects": len(objs),
        "object_bytes": sum(int(r.split("\t")[1]) for r in objs),
        "tables": len(counts),
        "rows": counts,
    }
    (d / "meta.json").write_text(json.dumps(meta, indent=1) + "\n")
    final = d.with_name(stamp)
    d.rename(final)
    print(f"finish: {final} ({len(files)} files, checksums written)")
    return final


def verify(d: Path) -> None:
    bad = 0
    for line in (d / "SHA256SUMS").read_text().splitlines():
        digest, _, rel = line.partition("  ")
        if sha256_file(safe_path(d, rel)) != digest:
            print(f"checksum mismatch: {rel}", file=sys.stderr)
            bad += 1
    if bad:
        raise SystemExit(f"{bad} files do not match SHA256SUMS")


def restore(d: Path) -> None:
    verify(d)
    bucket = os.environ["S3_BUCKET"]
    c = s3()
    try:
        c.head_bucket(Bucket=bucket)
    except Exception:  # an empty object store after a disaster
        c.create_bucket(Bucket=bucket)
    n = 0
    t0 = time.monotonic()
    for line in (d / "objects.tsv").read_text().splitlines():
        key = line.split("\t")[0]
        c.upload_file(str(safe_path(d / "objects", key)), bucket, key)
        n += 1
    # Every object of the backup must now be in the bucket with its size.
    want = {r.split("\t")[0]: int(r.split("\t")[1]) for r in (d / "objects.tsv").read_text().splitlines()}
    have = {}
    for page in c.get_paginator("list_objects_v2").paginate(Bucket=bucket):
        for o in page.get("Contents", []):
            have[o["Key"]] = o["Size"]
    wrong = [k for k, size in want.items() if have.get(k) != size]
    if wrong:
        raise SystemExit(f"restore: {len(wrong)} objects missing or of the wrong size after upload, e.g. {wrong[0]}")
    print(f"restore: {n} objects uploaded in {time.monotonic() - t0:.1f} s; all {len(want)} in the bucket with their sizes")


def prune(root: Path, daily: int, weekly: int, now: datetime | None = None) -> list[str]:
    """Keep the newest backup of each of the last `daily` days that have one, and the newest of each of
    the last `weekly` ISO weeks; delete the rest, and unfinished folders older than a day."""
    now = now or datetime.now(UTC)
    names = sorted((p.name for p in root.iterdir() if p.is_dir() and NAME.match(p.name)), reverse=True)
    keep: set[str] = set()
    days: list[str] = []
    weeks: list[tuple[int, int]] = []
    for n in names:  # newest first
        t = datetime.strptime(n, "%Y%m%d-%H%M%SZ")
        day, week = n[:8], t.isocalendar()[:2]
        if day not in days and len(days) < daily:
            days.append(day)
            keep.add(n)
        if week not in weeks and len(weeks) < weekly:
            weeks.append(week)
            keep.add(n)
    removed = [n for n in names if n not in keep]
    for n in removed:
        shutil.rmtree(root / n)
    for p in root.glob(".incomplete-*"):
        stamp = p.name.removeprefix(".incomplete-")
        if NAME.match(stamp) and datetime.strptime(stamp, "%Y%m%d-%H%M%SZ").replace(tzinfo=UTC) < now - timedelta(days=1):
            shutil.rmtree(p)
            removed.append(p.name)
    print(f"prune: kept {len(keep)}, removed {len(removed)}")
    return removed


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("cmd", choices=["dump", "finish", "restore", "verify", "prune"])
    ap.add_argument("dir", type=Path)
    ap.add_argument("--daily", type=int, default=7)
    ap.add_argument("--weekly", type=int, default=4)
    a = ap.parse_args()
    {"dump": dump, "finish": finish, "restore": restore, "verify": verify}.get(a.cmd, lambda d: prune(d, a.daily, a.weekly))(a.dir)


if __name__ == "__main__":
    main()

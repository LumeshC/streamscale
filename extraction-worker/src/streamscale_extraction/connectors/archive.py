"""Safe archive handling (spec J6) for ZIP and OOXML containers, and the ZIP connector.

Everything is checked from the central directory BEFORE any entry is read, then
entries are read through a size-enforcing reader (declared sizes can lie). Entry
names are never used as file-system paths: nothing is written to disk."""

from __future__ import annotations

import io
import re
import stat
import zipfile
from dataclasses import dataclass
from typing import Any

from ..classify import Classification, classify
from ..errors import ExtractionError
from ..fetch import FetchedPayload
from .base import ConnectorOutput, ExtractContext, Link

MIB = 1024 * 1024


@dataclass(frozen=True)
class ArchiveLimits:
    max_entries: int = 1000
    max_total_uncompressed: int = 100 * MIB
    max_entry_size: int = 25 * MIB
    max_ratio: int = 100
    ratio_min_size: int = 64 * 1024  # tiny entries can legitimately compress >100:1


def _unsafe(rule: str, detail: str = "") -> ExtractionError:
    return ExtractionError("archive_unsafe", f"archive rejected: {rule}" + (f" ({detail})" if detail else ""))


_DRIVE = re.compile(r"^[A-Za-z]:")


def _bad_name(name: str) -> str | None:
    if "\x00" in name:
        return "nul_in_name"
    if "\\" in name:
        return "backslash_in_name"
    if name.startswith("/") or _DRIVE.match(name):
        return "absolute_path"
    if any(part == ".." for part in name.split("/")):
        return "path_traversal"
    return None


def open_checked(body: bytes, limits: ArchiveLimits) -> tuple[zipfile.ZipFile, list[zipfile.ZipInfo]]:
    """Open and validate an archive's central directory. Returns file entries (dirs excluded)."""
    try:
        zf = zipfile.ZipFile(io.BytesIO(body))
        infos = zf.infolist()
    except (zipfile.BadZipFile, ValueError, OSError) as exc:
        raise ExtractionError("parse_error", "invalid ZIP container") from exc
    if len(infos) > limits.max_entries:
        raise _unsafe("too_many_entries", f"{len(infos)} > {limits.max_entries}")
    total = 0
    files: list[zipfile.ZipInfo] = []
    for info in infos:
        bad = _bad_name(info.filename)
        if bad:
            raise _unsafe(bad)
        if stat.S_ISLNK(info.external_attr >> 16):
            raise _unsafe("symlink_entry")
        if info.flag_bits & 0x1:
            raise _unsafe("encrypted_entry")
        if info.is_dir():
            continue
        if info.file_size > limits.max_entry_size:
            raise _unsafe("entry_too_large", f"{info.file_size} bytes")
        if info.file_size >= limits.ratio_min_size and info.file_size > limits.max_ratio * max(info.compress_size, 1):
            raise _unsafe("compression_ratio", f"{info.file_size // max(info.compress_size, 1)}:1")
        total += info.file_size
        if total > limits.max_total_uncompressed:
            raise _unsafe("total_too_large", f"> {limits.max_total_uncompressed} bytes")
        files.append(info)
    return zf, files


class Budget:
    """Tracks ACTUAL decompressed bytes across entries (declared sizes can lie)."""

    def __init__(self, limits: ArchiveLimits) -> None:
        self.limits = limits
        self.used = 0

    def read(self, zf: zipfile.ZipFile, info: zipfile.ZipInfo) -> bytes:
        cap = min(self.limits.max_entry_size, self.limits.max_total_uncompressed - self.used)
        try:
            with zf.open(info) as f:
                data = f.read(cap + 1)
        except (zipfile.BadZipFile, OSError, ValueError, NotImplementedError) as exc:
            raise ExtractionError("parse_error", f"ZIP entry could not be read ({type(exc).__name__})") from exc
        if len(data) > cap:
            raise _unsafe("actual_size_exceeds_limit")
        self.used += len(data)
        return data


_DTD = re.compile(rb"<!\s*(DOCTYPE|ENTITY)", re.I)


def check_ooxml(body: bytes, limits: ArchiveLimits) -> zipfile.ZipFile:
    """Archive rules plus: no DTD/entity declarations in any XML part (XXE / billion laughs)."""
    zf, files = open_checked(body, limits)
    budget = Budget(limits)
    for info in files:
        if info.filename.endswith((".xml", ".rels", ".vml")):
            if _DTD.search(budget.read(zf, info)):
                raise _unsafe("dtd_in_xml_part", info.filename)
    return zf


_REL = re.compile(rb"<Relationship\b[^>]*>", re.I)
_ATTR = re.compile(rb'(\w+)="([^"]*)"')


def external_links(zf: zipfile.ZipFile, max_links: int) -> list[Link]:
    """External hyperlinks declared in OOXML relationship parts (docx/xlsx)."""
    out: list[Link] = []
    seen: set[str] = set()
    for name in zf.namelist():
        if not name.endswith(".rels"):
            continue
        for m in _REL.finditer(zf.read(name)):
            attrs = {k.decode(): v.decode("utf-8", "replace") for k, v in _ATTR.findall(m.group(0))}
            if attrs.get("TargetMode") != "External" or not attrs.get("Type", "").endswith("/hyperlink"):
                continue
            url = attrs.get("Target", "").replace("&amp;", "&")
            if url.startswith(("http://", "https://")) and len(url) <= 2048 and url not in seen:
                seen.add(url)
                out.append(Link(url, None, None, "anchor"))
                if len(out) >= max_links:
                    return out
    return out


class ZipConnector:
    """Lists entries and extracts each supported non-archive entry (depth 1) with its connector."""

    name = "zip"
    version = "1.0.0"
    source_types = frozenset({"zip"})
    MAX_ENTRY_TEXT = 100_000

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        from . import registry  # local import: registry imports this module

        limits = ctx.archive_limits
        zf, files = open_checked(payload.body, limits)
        budget = Budget(limits)
        reg = registry()
        out = ConnectorOutput()
        entries: list[dict[str, Any]] = []
        texts: list[str] = []
        for info in files:
            ctx.check_deadline()
            entry: dict[str, Any] = {
                "name": info.filename,
                "size": info.file_size,
                "compressed_size": info.compress_size,
            }
            data = budget.read(zf, info)
            try:
                ec = classify(data, None, "zip:///" + info.filename)
            except ExtractionError as exc:
                entry.update(status="skipped", error=exc.code)
                entries.append(entry)
                continue
            entry["source_type"] = ec.source_type
            if ec.source_type == "zip":
                entry.update(status="skipped", error="nested_archive_not_extracted")
                out.warn("nested_archive", f"{info.filename}: nested archives are listed, not extracted")
                entries.append(entry)
                continue
            conn = reg.get(ec.source_type)
            if conn is None or ec.source_type == "rest_api":
                entry.update(status="skipped", error="unsupported_content_type")
                entries.append(entry)
                continue
            sub = FetchedPayload(
                url=payload.url,
                final_url=payload.final_url,
                status=payload.status,
                headers={},
                content_disposition=None,
                body=data,
            )
            try:
                res = conn.extract(sub, ec, ctx)
            except ExtractionError as exc:
                entry.update(status="failed", error=exc.code)
                entries.append(entry)
                continue
            entry.update(
                status="partial" if res.partial else "succeeded",
                title=res.title,
                text_length=len(res.text or ""),
                connector=conn.name,
            )
            if res.structured_data is not None:
                entry["structured_keys"] = sorted(res.structured_data)[:20]
            if res.text:
                texts.append(f"=== {info.filename} ===\n{res.text[: self.MAX_ENTRY_TEXT]}")
            for w in res.warnings:
                out.warn(w["code"], f"{info.filename}: {w['message']}")
            entries.append(entry)
        text = "\n\n".join(texts)
        if len(text.encode()) > ctx.limits.max_text_bytes:
            text = text.encode()[: ctx.limits.max_text_bytes].decode(errors="ignore")
            out.warn("text_truncated", "combined entry text exceeded the size limit")
            out.partial = True
        out.text = text or None
        out.structured_data = {
            "entry_count": len(files),
            "entries": entries,
            "total_uncompressed": budget.used,
        }
        out.metadata = {"entry_count": len(files)}
        return out

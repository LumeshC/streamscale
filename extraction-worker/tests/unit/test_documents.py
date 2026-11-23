from __future__ import annotations

import io
import struct
import time
import zipfile
import zlib
from typing import Any

import pytest

from streamscale_extraction import sandbox
from streamscale_extraction.classify import classify
from streamscale_extraction.connectors import connector_for, extract_sandboxed
from streamscale_extraction.connectors.archive import ArchiveLimits
from streamscale_extraction.connectors.base import ExtractContext
from streamscale_extraction.errors import ExtractionError
from streamscale_extraction.fetch import FetchedPayload
from streamscale_extraction.sandbox import SandboxLimits
from tests.conftest import fixture_bytes
from tests.unit import sandbox_targets as targets


def run(body: bytes, ctype: str | None = None, name: str = "doc", **ctx_kw: Any):
    url = f"https://site.example/{name}"
    c = classify(body, ctype, url)
    p = FetchedPayload(url=url, final_url=url, status=200, headers={}, content_disposition=None, body=body)
    ctx = ExtractContext(deadline=time.monotonic() + 30, **ctx_kw)
    return c, connector_for(c.source_type).extract(p, c, ctx)


def zip_of(entries: dict[str, bytes], compression: int = zipfile.ZIP_DEFLATED) -> bytes:
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", compression) as z:
        for n, d in entries.items():
            z.writestr(n, d)
    return buf.getvalue()


# ---------------- PDF ----------------


def test_pdf() -> None:
    c, out = run(fixture_bytes("sample.pdf"), "application/pdf")
    assert c.source_type == "pdf"
    assert out.title == "StreamScale PDF Fixture" and out.metadata["page_count"] == 2
    assert out.metadata["author"] == "Ada Example" and out.metadata["created_at"].startswith("2026-11-01")
    assert out.text and "StreamScale PDF fixture page one" in out.text and "Second page" in out.text
    assert [ln.url for ln in out.links] == ["https://example.org/pdf-link"]


def test_pdf_mislabeled_still_extracts() -> None:
    c, out = run(fixture_bytes("mislabeled.pdf"), "text/html")
    assert c.source_type == "pdf" and c.warnings[0]["code"] == "content_type_mismatch"
    assert out.text and "page one" in out.text


def test_pdf_encrypted_and_garbage() -> None:
    with pytest.raises(ExtractionError) as ei:
        run(fixture_bytes("encrypted.pdf"), "application/pdf")
    assert ei.value.code == "encrypted_document" and ei.value.error_class == "permanent"
    with pytest.raises(ExtractionError) as ei:
        run(b"%PDF-1.4\n garbage without objects", "application/pdf")
    assert ei.value.code == "parse_error"


# ---------------- DOCX ----------------


def test_docx() -> None:
    c, out = run(fixture_bytes("sample.docx"), "application/octet-stream")
    assert c.source_type == "docx"
    assert out.title == "StreamScale DOCX Fixture" and out.metadata["author"] == "Ada Example"
    assert out.text and "# Quarterly Report" in out.text and "## Details" in out.text
    assert "eu-west-1 | 1200 | 99.50" in out.text
    sd = out.structured_data
    assert sd is not None and sd["tables"][0][0] == ["Region", "Events", "Revenue"]
    assert [h["text"] for h in sd["headings"]] == ["Quarterly Report", "Details"]
    assert [ln.url for ln in out.links] == ["https://example.org/docx-link"]


def test_docx_with_dtd_rejected() -> None:
    with pytest.raises(ExtractionError) as ei:
        run(fixture_bytes("dtd.docx"))
    assert ei.value.code == "archive_unsafe" and "dtd_in_xml_part" in ei.value.message


# ---------------- XLSX ----------------


def test_xlsx() -> None:
    c, out = run(fixture_bytes("sample.xlsx"), "application/octet-stream")
    assert c.source_type == "xlsx"
    sd = out.structured_data
    assert sd is not None
    sales, notes = sd["sheets"]
    assert sales["name"] == "Sales" and sales["header"] == ["region", "events", "revenue", "day"]
    assert sales["row_count"] == 2 and sales["rows"][1] == ["us-east-1", 3400, 250.25, "2026-11-02"]
    assert notes["rows"] == [["second sheet"]]
    assert out.metadata["sheet_names"] == ["Sales", "Notes"] and out.metadata["formulas_evaluated"] is False
    assert out.title == "StreamScale XLSX Fixture"
    assert [ln.url for ln in out.links] == ["https://example.org/xlsx-link"]


# ---------------- images ----------------


def test_image_metadata_strips_gps() -> None:
    c, out = run(fixture_bytes("photo.jpg"), "image/jpeg")
    assert c.source_type == "image"
    img = out.structured_data["image"]  # type: ignore[index]
    assert (img["format"], img["width"], img["height"]) == ("JPEG", 64, 48)
    assert img["exif"]["Make"] == "StreamScaleCam" and "GPSInfo" not in img["exif"]
    assert out.text is None and out.warnings == []


def test_image_ocr_requested_but_disabled() -> None:
    _, out = run(fixture_bytes("ocr.png"), "image/png", options={"ocr": True})
    assert out.text is None and out.warnings[0]["code"] == "ocr_disabled"


def test_image_ocr_enabled() -> None:
    _, out = run(fixture_bytes("ocr.png"), "image/png", options={"ocr": True}, ocr_enabled=True)
    assert out.text is not None and "STREAMSCALE OCR 42" in out.text


def _png_header(width: int, height: int) -> bytes:
    def chunk(kind: bytes, data: bytes) -> bytes:
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", zlib.compress(b"\0" * 16)) + chunk(b"IEND", b"")


@pytest.mark.parametrize("w,h", [(60000, 60000), (8000, 7000)])
def test_image_pixel_bomb_rejected(w: int, h: int) -> None:
    with pytest.raises(ExtractionError) as ei:
        run(_png_header(w, h), "image/png")
    assert ei.value.code == "parse_resource_limit"


def test_image_corrupt() -> None:
    with pytest.raises(ExtractionError) as ei:
        run(b"\x89PNG\r\n\x1a\n" + b"\0" * 50, "image/png")
    assert ei.value.code == "parse_error"


# ---------------- ZIP ----------------


def test_zip_bundle() -> None:
    c, out = run(fixture_bytes("bundle.zip"), "application/zip")
    assert c.source_type == "zip"
    entries = {e["name"]: e for e in out.structured_data["entries"]}  # type: ignore[index]
    assert entries["data/table.csv"]["source_type"] == "csv" and entries["data/table.csv"]["status"] == "succeeded"
    assert entries["data/data.json"]["status"] == "succeeded"
    assert entries["page.html"]["title"] == "StreamScale Fixture Article"
    assert entries["report.docx"]["source_type"] == "docx" and entries["report.docx"]["status"] == "succeeded"
    assert entries["nested.zip"]["error"] == "nested_archive_not_extracted"
    assert entries["blob.bin"]["status"] == "skipped"
    assert out.text and "=== page.html ===" in out.text and "Quarterly Report" in out.text
    assert any(w["code"] == "nested_archive" for w in out.warnings)


def _symlink_zip() -> bytes:
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        info = zipfile.ZipInfo("link")
        info.external_attr = 0o120777 << 16
        z.writestr(info, "/etc/passwd")
    return buf.getvalue()


def _encrypted_flag_zip() -> bytes:
    data = bytearray(zip_of({"secret.txt": b"x"}, zipfile.ZIP_STORED))
    # Set the "encrypted" general-purpose flag in both local and central headers.
    for sig, off in ((b"PK\x03\x04", 6), (b"PK\x01\x02", 8)):
        i = data.find(sig)
        data[i + off] |= 0x1
    return bytes(data)


@pytest.mark.parametrize(
    "name,body,rule",
    [
        ("zipslip", fixture_bytes("zipslip.zip"), "path_traversal"),
        ("absolute", zip_of({"/etc/cron.d/x": b"x"}), "absolute_path"),
        ("drive", zip_of({"C:/x.txt": b"x"}), "absolute_path"),
        ("backslash", zip_of({"..\\x.txt": b"x"}), "backslash_in_name"),
        ("symlink", _symlink_zip(), "symlink_entry"),
        ("encrypted", _encrypted_flag_zip(), "encrypted_entry"),
        ("ratio", zip_of({"zeros.bin": b"\0" * (5 * 1024 * 1024)}), "compression_ratio"),
        ("entries", zip_of({f"f{i}.txt": b"x" for i in range(1001)}), "too_many_entries"),
    ],
)
def test_zip_unsafe_archives_rejected(name: str, body: bytes, rule: str) -> None:
    with pytest.raises(ExtractionError) as ei:
        run(body, "application/zip")
    assert ei.value.code == "archive_unsafe" and rule in ei.value.message


def test_zip_total_and_entry_size_limits() -> None:
    # Stored (uncompressed) so the compression-ratio rule does not fire first.
    body = zip_of({f"f{i}.csv": b"a,b\n" + b"1,2\n" * 200_000 for i in range(3)}, zipfile.ZIP_STORED)
    with pytest.raises(ExtractionError) as ei:
        run(body, "application/zip", archive_limits=ArchiveLimits(max_total_uncompressed=1_000_000))
    assert "total_too_large" in ei.value.message
    with pytest.raises(ExtractionError) as ei:
        run(body, "application/zip", archive_limits=ArchiveLimits(max_entry_size=500_000))
    assert "entry_too_large" in ei.value.message


def test_zip_lying_declared_size_caught_by_actual_read() -> None:
    real = zip_of({"a.csv": b"x,y\n" + b"1,2\n" * 50_000}, zipfile.ZIP_STORED)
    data = bytearray(real)
    # Shrink the declared uncompressed size in the central directory only.
    i = data.find(b"PK\x01\x02")
    struct.pack_into("<I", data, i + 24, 10)
    with pytest.raises(ExtractionError) as ei:
        run(bytes(data), "application/zip", archive_limits=ArchiveLimits(max_entry_size=100_000))
    assert ei.value.code in ("archive_unsafe", "parse_error")


# ---------------- sandbox ----------------


def test_sandbox_runs_connector_and_returns_output() -> None:
    body = fixture_bytes("sample.pdf")
    url = "https://site.example/x.pdf"
    c = classify(body, "application/pdf", url)
    p = FetchedPayload(url=url, final_url=url, status=200, headers={}, content_disposition=None, body=body)
    out = sandbox.run(
        extract_sandboxed,
        ("pdf", p, c, ExtractContext(deadline=time.monotonic() + 30)),
        SandboxLimits(timeout_s=30, memory_mb=512),
    )
    assert out.title == "StreamScale PDF Fixture"
    assert sandbox.run(targets.ok, (21,), SandboxLimits()) == 42


def test_sandbox_kills_hanging_parser() -> None:
    t0 = time.monotonic()
    with pytest.raises(ExtractionError) as ei:
        sandbox.run(targets.hang, (), SandboxLimits(timeout_s=1))
    assert ei.value.code == "parse_timeout" and time.monotonic() - t0 < 10


def test_sandbox_memory_limit() -> None:
    with pytest.raises(ExtractionError) as ei:
        sandbox.run(targets.burn_memory, (), SandboxLimits(timeout_s=20, memory_mb=256))
    assert ei.value.code == "parse_resource_limit"


def test_sandbox_propagates_errors_without_payload() -> None:
    with pytest.raises(ExtractionError) as ei:
        sandbox.run(targets.raise_extraction, (), SandboxLimits())
    assert (ei.value.code, ei.value.message) == ("parse_error", "bad document")
    with pytest.raises(ExtractionError) as ei:
        sandbox.run(targets.crash, (), SandboxLimits())
    assert ei.value.code == "connector_crash" and "KeyError" in ei.value.message

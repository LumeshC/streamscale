"""Source classification (spec "Classification"): magic bytes, then declared
Content-Type, then content inspection; the extension is only a tie-breaker."""

from __future__ import annotations

import csv
import io
import json
import re
import zipfile
from dataclasses import dataclass, field
from urllib.parse import urlsplit

from .errors import ExtractionError

SNIFF_BYTES = 8192


@dataclass
class Classification:
    source_type: str
    content_type: str  # detected MIME
    declared_content_type: str | None
    charset: str | None = None
    warnings: list[dict[str, str]] = field(default_factory=list)


_MAGIC: list[tuple[bytes, str, str]] = [
    (b"%PDF-", "pdf", "application/pdf"),
    (b"\x89PNG\r\n\x1a\n", "image", "image/png"),
    (b"\xff\xd8\xff", "image", "image/jpeg"),
    (b"GIF87a", "image", "image/gif"),
    (b"GIF89a", "image", "image/gif"),
    (b"II*\x00", "image", "image/tiff"),
    (b"MM\x00*", "image", "image/tiff"),
]

_MIME_TYPES = {
    "text/html": "html",
    "application/xhtml+xml": "html",
    "application/json": "json",
    "text/json": "json",
    "application/xml": "xml",
    "text/xml": "xml",
    "text/csv": "csv",
    "application/csv": "csv",
    "application/pdf": "pdf",
    "application/zip": "zip",
    "application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
    "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": "xlsx",
}
_CANON_MIME = {
    "html": "text/html",
    "json": "application/json",
    "rest_api": "application/json",
    "xml": "application/xml",
    "csv": "text/csv",
    "pdf": "application/pdf",
    "zip": "application/zip",
    "docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    "xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
}
_EXTENSIONS = {
    ".html": "html",
    ".htm": "html",
    ".json": "json",
    ".xml": "xml",
    ".rss": "xml",
    ".atom": "xml",
    ".csv": "csv",
    ".pdf": "pdf",
    ".zip": "zip",
    ".docx": "docx",
    ".xlsx": "xlsx",
    ".png": "image",
    ".jpg": "image",
    ".jpeg": "image",
    ".gif": "image",
    ".webp": "image",
}


def _parse_ct(value: str | None) -> tuple[str | None, str | None]:
    if not value:
        return None, None
    parts = [p.strip() for p in value.split(";")]
    mime = parts[0].lower() or None
    charset = None
    for p in parts[1:]:
        if p.lower().startswith("charset="):
            charset = p.split("=", 1)[1].strip().strip('"').lower() or None
    return mime, charset


def _magic(body: bytes) -> tuple[str, str] | None:
    head = body[:SNIFF_BYTES]
    for sig, st, mime in _MAGIC:
        if head.startswith(sig):
            return st, mime
    if head[:4] == b"RIFF" and head[8:12] == b"WEBP":
        return "image", "image/webp"
    if head.startswith(b"PK\x03\x04") or head.startswith(b"PK\x05\x06"):
        return _zip_kind(body)
    return None


def _zip_kind(body: bytes) -> tuple[str, str]:
    """Inspect the central directory only (no extraction) to tell OOXML from plain ZIP."""
    try:
        with zipfile.ZipFile(io.BytesIO(body)) as zf:
            names = set(zf.namelist()[:5000])
    except (zipfile.BadZipFile, OSError, ValueError):
        return "zip", "application/zip"
    if "word/document.xml" in names:
        return "docx", _CANON_MIME["docx"]
    if "xl/workbook.xml" in names:
        return "xlsx", _CANON_MIME["xlsx"]
    return "zip", "application/zip"


def _text_head(body: bytes, charset: str | None) -> str:
    head = body[:SNIFF_BYTES]
    for bom, enc in ((b"\xef\xbb\xbf", "utf-8"), (b"\xff\xfe", "utf-16-le"), (b"\xfe\xff", "utf-16-be")):
        if head.startswith(bom):
            return head[len(bom) :].decode(enc, errors="replace")
    try:
        return head.decode(charset or "utf-8", errors="replace")
    except LookupError:
        return head.decode("utf-8", errors="replace")


_SPACE_RE = re.compile(r"\s*")
_HTML_RE = re.compile(r"<!doctype\s+html|<html[\s>]|<head[\s>]|<body[\s>]", re.I)
_XML_RE = re.compile(r"^\s*(<\?xml\s|<[A-Za-z_][\w:.-]*[\s>/])", re.S)


def _looks_html(text: str) -> bool:
    """True if an HTML start tag or doctype follows any leading whitespace and comments.

    The comments are skipped by hand, in linear time: one pattern for all of them backtracks
    exponentially on a page that repeats "--><!--", which any website could send.
    """
    pos = 0
    while True:
        space = _SPACE_RE.match(text, pos)
        pos = space.end() if space else pos
        if not text.startswith("<!--", pos):
            return _HTML_RE.match(text, pos) is not None
        end = text.find("-->", pos + 4)
        if end < 0:
            return False
        pos = end + 3


def _looks_json(text: str) -> bool:
    s = text.lstrip()
    if not s or s[0] not in "[{":
        return False
    try:
        json.loads(s)
        return True
    except ValueError:
        # Truncated sample: accept if it starts like a JSON object/array of strings/numbers.
        return bool(re.match(r'^[\[{]\s*("|\[|\{|-?\d|true|false|null|\]|\})', s))


def _looks_csv(text: str) -> bool:
    lines = [ln for ln in text.splitlines() if ln.strip()][:50]
    if len(lines) < 2:
        return False
    if len(lines) == 50 or len(text) >= SNIFF_BYTES - 1:
        lines = lines[:-1]  # last sampled line may be cut
    try:
        dialect = csv.Sniffer().sniff("\n".join(lines), delimiters=",;\t|")
    except csv.Error:
        return False
    counts = {len(r) for r in csv.reader(lines, dialect)}
    return len(counts) == 1 and next(iter(counts)) >= 2


def _extension(url: str, disposition: str | None) -> str | None:
    name = urlsplit(url).path
    if disposition:
        m = re.search(r'filename\*?=(?:UTF-8\'\')?"?([^";]+)', disposition, re.I)
        if m:
            name = m.group(1)
    dot = name.rfind(".")
    return _EXTENSIONS.get(name[dot:].lower()) if dot >= 0 else None


def has_next_page(doc: object, link_header: str | None) -> bool:
    if link_header and re.search(r'rel="?next"?', link_header, re.I):
        return True
    if not isinstance(doc, dict):
        return False
    if any(isinstance(v, list) for v in doc.values()):
        for key in ("next", "next_url"):
            if isinstance(doc.get(key), str) and doc[key]:
                return True
        links = doc.get("links")
        if isinstance(links, dict) and links.get("next"):
            return True
    return False


def classify(
    body: bytes, declared: str | None, final_url: str, disposition: str | None = None, link_header: str | None = None
) -> Classification:
    mime, charset = _parse_ct(declared)
    declared_type = None
    if mime:
        declared_type = _MIME_TYPES.get(mime)
        if declared_type is None and mime.endswith("+json"):
            declared_type = "json"
        elif declared_type is None and mime.endswith("+xml"):
            declared_type = "xml"
        elif declared_type is None and mime.startswith("image/"):
            declared_type = "image"

    warnings: list[dict[str, str]] = []
    magic = _magic(body)
    if magic is not None:
        magic_type, detected = magic
        if declared_type is not None and declared_type != magic_type:
            warnings.append({"code": "content_type_mismatch", "message": f"declared {mime} but content is {detected}"})
        return Classification(magic_type, detected, declared, charset, warnings)

    text = _text_head(body, charset)
    by_content: str | None = None
    if _looks_html(text):
        by_content = "html"
    elif _looks_json(text):
        by_content = "json"
    elif _XML_RE.match(text):
        by_content = "xml"

    # Text formats: trust a declared text type when the content agrees or is inconclusive.
    st: str | None = declared_type if declared_type in ("html", "json", "xml", "csv") else None
    if st is not None and by_content is not None and by_content != st:
        warnings.append(
            {"code": "content_type_mismatch", "message": f"declared {mime} but content looks like {by_content}"}
        )
        st = by_content
    if st is None:
        st = by_content
    if st is None and (
        declared_type == "csv"
        or mime in ("text/plain", None, "application/octet-stream")
        or _extension(final_url, disposition) == "csv"
    ):
        if _looks_csv(text):
            st = "csv"
    if st is None:
        ext = _extension(final_url, disposition)
        if ext in ("html", "json", "xml", "csv"):
            st = ext
            warnings.append(
                {"code": "classified_by_extension", "message": "content was inconclusive; classified by file extension"}
            )
    if st is None:
        raise ExtractionError("unsupported_content_type", f"could not classify content (declared {mime or 'none'})")
    if st == "json":
        try:
            doc = json.loads(body)
        except ValueError:
            doc = None
        if has_next_page(doc, link_header):
            st = "rest_api"
    detected_mime = _CANON_MIME.get(st, mime or "application/octet-stream")
    if st == "html" and mime == "application/xhtml+xml":
        detected_mime = mime
    return Classification(st, detected_mime, declared, charset, warnings)

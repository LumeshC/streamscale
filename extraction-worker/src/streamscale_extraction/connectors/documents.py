"""PDF, DOCX, XLSX and image connectors (milestone 7.2). Each runs inside the
sandbox (sandbox.py); the size/count caps here keep outputs bounded."""

from __future__ import annotations

import datetime as dt
import io
import re
import warnings
from decimal import Decimal
from typing import Any

from ..classify import Classification
from ..errors import ExtractionError
from ..fetch import FetchedPayload
from .archive import check_ooxml, external_links
from .base import ConnectorOutput, ExtractContext, Link

MAX_PDF_PAGES = 500
MAX_DOCX_TABLES = 100
MAX_TABLE_ROWS = 1000
MAX_XLSX_CELLS = 1_000_000
XLSX_INLINE_ROWS = 1000
MAX_IMAGE_PIXELS = 50_000_000


def _cap_text(out: ConnectorOutput, text: str, ctx: ExtractContext) -> str | None:
    if len(text.encode()) > ctx.limits.max_text_bytes:
        text = text.encode()[: ctx.limits.max_text_bytes].decode(errors="ignore")
        out.warn("text_truncated", "extracted text exceeded the size limit")
        out.partial = True
    return text or None


def _json_safe(v: Any) -> Any:
    if v is None or isinstance(v, bool | int | str):
        return v
    if isinstance(v, float):
        return v if v == v and v not in (float("inf"), float("-inf")) else None
    if isinstance(v, Decimal):
        return float(v)
    if isinstance(v, dt.datetime | dt.date | dt.time):
        return v.isoformat()
    if isinstance(v, dt.timedelta):
        return v.total_seconds()
    return str(v)[:1000]


def _date(v: Any) -> str | None:
    return v.isoformat() if isinstance(v, dt.datetime | dt.date) else None


# ---------------------------------------------------------------- PDF


class PdfConnector:
    name = "pdf"
    version = "1.0.0"
    source_types = frozenset({"pdf"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        from pypdf import PdfReader
        from pypdf.errors import PdfReadError

        out = ConnectorOutput()
        try:
            reader = PdfReader(io.BytesIO(payload.body), strict=False)
            if reader.is_encrypted:
                try:
                    ok = reader.decrypt("")
                except Exception as exc:
                    raise ExtractionError("encrypted_document", "PDF is encrypted") from exc
                if not ok:
                    raise ExtractionError("encrypted_document", "PDF is password-protected")
                out.metadata["encrypted"] = True
            n_pages = len(reader.pages)
        except ExtractionError:
            raise
        except (PdfReadError, ValueError, KeyError, TypeError, OSError) as exc:
            raise ExtractionError("parse_error", f"PDF could not be parsed ({type(exc).__name__})") from exc

        pages: list[dict[str, Any]] = []
        texts: list[str] = []
        links: dict[str, Link] = {}
        for i in range(min(n_pages, MAX_PDF_PAGES)):
            ctx.check_deadline()
            try:
                page = reader.pages[i]
                t = page.extract_text() or ""
            except Exception as exc:  # noqa: BLE001 - one broken page must not lose the rest
                out.warn("page_failed", f"page {i + 1} could not be extracted ({type(exc).__name__})")
                out.partial = True
                pages.append({"number": i + 1, "text_length": 0, "error": True})
                continue
            texts.append(t.strip())
            pages.append({"number": i + 1, "text_length": len(t)})
            for annot in page.get("/Annots") or []:
                try:
                    a = annot.get_object()
                    uri = a.get("/A", {}).get("/URI")
                except Exception:  # noqa: BLE001, S112 - malformed annotations are skipped
                    continue
                if isinstance(uri, str) and uri.startswith(("http://", "https://")) and len(uri) <= 2048:
                    if len(links) < ctx.limits.max_links:
                        links.setdefault(uri, Link(uri, None, None, "anchor"))
        if n_pages > MAX_PDF_PAGES:
            out.warn("pages_capped", f"only the first {MAX_PDF_PAGES} of {n_pages} pages were extracted")
            out.partial = True

        info: Any = {}
        try:
            info = reader.metadata or {}
        except Exception:  # noqa: BLE001 - metadata is optional
            out.warn("metadata_unreadable", "PDF document info could not be read")
        title = getattr(info, "title", None)
        out.title = (str(title).strip() or None) if title else None
        meta: dict[str, Any] = {"page_count": n_pages}
        for key, attr in (
            ("author", "author"),
            ("subject", "subject"),
            ("creator", "creator"),
            ("producer", "producer"),
        ):
            v = getattr(info, attr, None)
            if v:
                meta[key] = str(v)[:500]
        for key, attr in (("created_at", "creation_date"), ("modified_at", "modification_date")):
            try:
                v = getattr(info, attr, None)
            except Exception:  # noqa: BLE001 - bad date strings are common
                v = None
            if v is not None:
                meta[key] = _date(v)
        out.metadata.update(meta)
        out.text = _cap_text(out, "\n\n".join(t for t in texts if t), ctx)
        out.links = list(links.values())
        out.structured_data = {"page_count": n_pages, "pages": pages}
        if not out.text:
            out.warn("no_text_layer", "no extractable text (scanned PDF?); OCR of PDFs is not supported")
        return out


# ---------------------------------------------------------------- DOCX


class DocxConnector:
    name = "docx"
    version = "1.0.0"
    source_types = frozenset({"docx"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        import docx

        zf = check_ooxml(payload.body, ctx.archive_limits)
        out = ConnectorOutput()
        try:
            d = docx.Document(io.BytesIO(payload.body))
        except Exception as exc:
            raise ExtractionError("parse_error", f"DOCX could not be parsed ({type(exc).__name__})") from exc

        lines: list[str] = []
        headings: list[dict[str, Any]] = []
        for p in d.paragraphs:
            text = p.text.strip()
            if not text:
                continue
            style = (p.style.name if p.style is not None else "") or ""
            m = re.match(r"Heading (\d)", style)
            if m:
                level = int(m.group(1))
                headings.append({"level": level, "text": text[:500]})
                lines.append("#" * level + " " + text)
            elif style == "Title":
                headings.append({"level": 0, "text": text[:500]})
                lines.append(text)
            else:
                lines.append(text)
        ctx.check_deadline()

        tables: list[list[list[str]]] = []
        for t in d.tables[:MAX_DOCX_TABLES]:
            rows = [[cell.text.strip() for cell in row.cells] for row in t.rows[:MAX_TABLE_ROWS]]
            tables.append(rows)
            for r in rows:
                lines.append(" | ".join(r))
        if len(d.tables) > MAX_DOCX_TABLES:
            out.warn("tables_capped", f"only the first {MAX_DOCX_TABLES} tables were extracted")
            out.partial = True

        cp = d.core_properties
        out.title = (cp.title or "").strip() or (headings[0]["text"] if headings else None)
        out.metadata = {
            k: v
            for k, v in {
                "author": cp.author or None,
                "last_modified_by": cp.last_modified_by or None,
                "created_at": _date(cp.created),
                "modified_at": _date(cp.modified),
                "paragraph_count": len(d.paragraphs),
                "table_count": len(d.tables),
            }.items()
            if v is not None
        }
        out.text = _cap_text(out, "\n".join(lines), ctx)
        out.links = external_links(zf, ctx.limits.max_links)
        out.structured_data = {"headings": headings, "tables": tables}
        return out


# ---------------------------------------------------------------- XLSX


class XlsxConnector:
    name = "xlsx"
    version = "1.0.0"
    source_types = frozenset({"xlsx"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        import openpyxl

        zf = check_ooxml(payload.body, ctx.archive_limits)
        out = ConnectorOutput()
        if any(n.lower().endswith("vbaproject.bin") for n in zf.namelist()):
            out.warn("macros_present", "workbook contains macros; they are never executed")
        try:
            wb = openpyxl.load_workbook(io.BytesIO(payload.body), read_only=True, data_only=True)
        except Exception as exc:
            raise ExtractionError("parse_error", f"XLSX could not be parsed ({type(exc).__name__})") from exc
        sheets: list[dict[str, Any]] = []
        lines: list[str] = []
        cells = 0
        try:
            for ws in wb.worksheets:
                rows_inline: list[list[Any]] = []
                header: list[Any] | None = None
                row_count = 0
                for row in ws.iter_rows(values_only=True):
                    cells += len(row)
                    if cells > MAX_XLSX_CELLS:
                        out.warn("cells_capped", f"stopped after {MAX_XLSX_CELLS} cells")
                        out.partial = True
                        break
                    vals = [_json_safe(v) for v in row]
                    if header is None:
                        header = vals
                        continue
                    row_count += 1
                    if len(rows_inline) < XLSX_INLINE_ROWS:
                        rows_inline.append(vals)
                        lines.append("\t".join("" if v is None else str(v) for v in vals))
                    if row_count % 10000 == 0:
                        ctx.check_deadline()
                sheets.append(
                    {
                        "name": ws.title,
                        "dimensions": ws.calculate_dimension(force=True)
                        if hasattr(ws, "calculate_dimension")
                        else None,
                        "header": header or [],
                        "row_count": row_count,
                        "rows": rows_inline,
                        "rows_inline": len(rows_inline),
                    }
                )
                if out.partial:
                    break
        finally:
            wb.close()
        out.title = None
        props = wb.properties
        if props is not None and props.title:
            out.title = str(props.title)[:500]
        out.metadata = {
            "sheet_count": len(sheets),
            "sheet_names": [s["name"] for s in sheets],
            "formulas_evaluated": False,
        }
        if props is not None and props.creator:
            out.metadata["author"] = str(props.creator)[:500]
        out.text = _cap_text(out, "\n".join(lines), ctx)
        out.links = external_links(zf, ctx.limits.max_links)
        out.structured_data = {"sheets": sheets}
        return out


# ---------------------------------------------------------------- images

_EXIF_KEEP = {
    "Make",
    "Model",
    "Software",
    "DateTime",
    "DateTimeOriginal",
    "Orientation",
    "ImageDescription",
    "Artist",
    "Copyright",
    "XResolution",
    "YResolution",
    "ExifImageWidth",
    "ExifImageHeight",
    "LensModel",
}


class ImageConnector:
    name = "image"
    version = "1.0.0"
    source_types = frozenset({"image"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        from PIL import ExifTags, Image, UnidentifiedImageError

        Image.MAX_IMAGE_PIXELS = MAX_IMAGE_PIXELS
        out = ConnectorOutput()
        with warnings.catch_warnings():
            # Pillow warns between 1x and 2x the pixel limit and errors above 2x; treat both as unsafe.
            warnings.simplefilter("error", Image.DecompressionBombWarning)
            try:
                img = Image.open(io.BytesIO(payload.body))
                w, h = img.size
                if w * h > MAX_IMAGE_PIXELS:
                    raise ExtractionError("parse_resource_limit", f"image is {w}x{h} pixels (limit {MAX_IMAGE_PIXELS})")
                img.load()
            except ExtractionError:
                raise
            except (Image.DecompressionBombError, Image.DecompressionBombWarning) as exc:
                raise ExtractionError("parse_resource_limit", "image exceeds the pixel limit") from exc
            except (UnidentifiedImageError, OSError, SyntaxError, ValueError) as exc:
                raise ExtractionError("parse_error", f"image could not be decoded ({type(exc).__name__})") from exc

        exif: dict[str, Any] = {}
        try:
            raw = img.getexif()
            for tag_id, value in raw.items():
                name = ExifTags.TAGS.get(tag_id, "")
                if name in _EXIF_KEEP:  # GPSInfo, MakerNote, etc. are never kept
                    exif[name] = _json_safe(value) if not isinstance(value, bytes) else None
        except Exception:  # noqa: BLE001 - EXIF is optional and often malformed
            out.warn("exif_unreadable", "EXIF metadata could not be read")
        out.metadata = {
            "format": img.format,
            "width": w,
            "height": h,
            "mode": img.mode,
            "frames": getattr(img, "n_frames", 1),
        }
        out.structured_data = {"image": {**out.metadata, "exif": exif}}
        if ctx.options.get("ocr"):
            if not ctx.ocr_enabled:
                out.warn("ocr_disabled", "OCR was requested but is disabled on this deployment")
            else:
                import pytesseract

                try:
                    remaining = max(1.0, ctx.remaining())
                    text = pytesseract.image_to_string(img.convert("RGB"), timeout=remaining)
                except RuntimeError as exc:  # pytesseract raises RuntimeError on timeout
                    raise ExtractionError("parse_timeout", "OCR exceeded the time budget") from exc
                except pytesseract.TesseractError as exc:
                    raise ExtractionError("parse_error", "OCR failed") from exc
                out.text = _cap_text(out, text.strip(), ctx)
                out.metadata["ocr"] = True
        return out

# Extraction connectors and classification

## Classification (`extraction-worker/.../classify.py`)

The first conclusive signal wins:

1. **Magic bytes** (first 8 KiB): `%PDF-` → pdf; PNG/JPEG/GIF/TIFF/WEBP → image;
   `PK\x03\x04` → inspect the ZIP central directory without extracting:
   `word/document.xml` → docx, `xl/workbook.xml` → xlsx, otherwise zip.
2. **Declared Content-Type**: html, json (`+json`), xml (`+xml`), csv.
3. **Content inspection**: HTML prologue, strict JSON, XML prologue/root, CSV sniffing
   (≥ 2 consistent columns).
4. **File extension** (URL path or `Content-Disposition`): tie-breaker only, with the
   warning `classified_by_extension`.

When magic bytes or content contradict the header, the content wins and the
`content_type_mismatch` warning is added. Unknown content → permanent
`unsupported_content_type`. JSON becomes `rest_api` when there is a `Link: rel="next"`
header or a top-level `next` / `next_url` / `links.next` alongside an array.

## Interface

Each connector has `name`, `version` (semver), `source_types`, `supports(classification)`
and `extract(payload, classification, ctx) -> ConnectorOutput`:

- Connectors raise only `ExtractionError(code)`. Anything else becomes
  `connector_crash` (exception type name only).
- Their output is cleaned before saving (NUL, broken Unicode, `NaN`): see
  [phase-7.md](../phase-7.md#retries).
- They check `ctx.deadline`.
- They do no network I/O, except `rest_api`, which calls `ctx.fetch_page` (same fetch
  layer, robots and proxy).

There is exactly one connector per source type (a test enforces this).

## Milestone 7.1 connectors

| Connector | Output | Limits / safety |
|---|---|---|
| `html` 1.0.0 | title (`<title>` / `og:title`); visible text (script/style/nav/noscript/template/svg/iframe removed, block-aware line breaks); meta (description, author, language, canonical, OpenGraph, `detected_profile`, word count); JSON-LD blocks; links (anchors, canonical, alternate, next, prev; http(s) only, resolved against `<base>`/final URL, deduplicated) | lxml with `no_network`; ≤ 1000 links (`partial` + warning); text ≤ 10 MiB; ≤ 20 JSON-LD blocks of ≤ 1 MiB |
| `json` 1.0.0 | `document` (inline ≤ 256 KiB, otherwise the `structured` artifact) and `schema_summary` | nesting depth ≤ 64, pre-scanned before parsing |
| `rest_api` 1.0.0 | `pages[]`, `page_count`, `record_count`, `schema_summary`; `api_next` links | ≤ 5 pages (`EXTRACTION_API_MAX_PAGES`); **same origin only**; robots and proxy apply to every page; no custom headers or credentials |
| `xml` 1.0.0 | `root`, `namespaces`, `document` (elements → dicts, attributes as `@name`), text; RSS/Atom → `feed.items[]` + links | `defusedxml` (no DTD, entities or external access); ≤ 200k nodes, depth ≤ 64 |
| `csv` 1.0.0 | dialect, header detection, `columns[]` with inferred types (integer/number/boolean/date/string), `row_count`, first 1000 rows inline, all rows as JSONL in the `structured` artifact | ≤ 1,000,000 rows; field size ≤ 1 MiB |

## Milestone 7.2 connectors (run in the sandbox)

| Connector | Output | Limits / safety |
|---|---|---|
| `pdf` 1.0.0 (pypdf) | text by page, title/author/subject/creator/producer, created and modified dates, `page_count`, `pages[]`, URI link annotations | ≤ 500 pages (`partial` + warning); a broken page is skipped with a warning; encrypted without an empty password → `encrypted_document`; no text layer → `no_text_layer` warning (PDF OCR is not supported) |
| `docx` 1.0.0 (python-docx) | paragraphs with headings as `#`/`##`; tables (also flattened into text as `a \| b \| c`); `headings[]`, `tables[]`; core properties; external hyperlinks | archive rules plus **no DTD/ENTITY in any XML part**; ≤ 100 tables × 1000 rows |
| `xlsx` 1.0.0 (openpyxl, `read_only`, `data_only`) | per sheet: name, dimensions, header row, first 1000 rows, row count; title/author; external hyperlinks | archive rules plus the DTD check; ≤ 1,000,000 cells; formulas never evaluated; macros never run (`macros_present` warning) |
| `image` 1.0.0 (Pillow; optional pytesseract) | format, width, height, mode, frames; EXIF subset (Make, Model, dates, orientation…). **GPS and MakerNote are never kept**. OCR text when `options.ocr` **and** `EXTRACTION_OCR_ENABLED` | ≤ 50 megapixels (decompression bomb → `parse_resource_limit`); OCR bounded by the parse deadline; OCR requested but disabled → `ocr_disabled` warning |
| `zip` 1.0.0 | `entries[]` (name, sizes, detected type, status, title, text length); each supported non-archive entry extracted with its connector; combined text with `=== name ===` headers | J6 rules below; nested archives are listed, not extracted; `rest_api` entries are not followed |

### Archive rules (zip, docx, xlsx)

Checked from the central directory before reading anything:
- ≤ 1000 entries; ≤ 100 MiB total and ≤ 25 MiB per entry, enforced on **actual** decompressed bytes, not the declared sizes;
- compression ratio ≤ 100:1 for entries ≥ 64 KiB (small files legitimately compress better);
- names that are absolute or have a drive letter, contain `..`, backslashes or NUL are rejected;
- symlink and encrypted entries are rejected.

Violations → `archive_unsafe` with the rule name. Entries are never written to disk.

### Sandbox

Every connector except `rest_api` runs in a child process (`multiprocessing` forkserver),
limited to `RLIMIT_AS` = `EXTRACTION_PARSE_MEMORY_MB` (1024) and `RLIMIT_CPU`, with a
wall-clock limit of `EXTRACTION_PARSE_TIMEOUT_S` (60). After that the child is
terminated, then killed:
- Timeout → `parse_timeout`.
- Memory or CPU limit, or the child dying → `parse_resource_limit`.
- Unexpected exceptions → `connector_crash` with the exception type only.

`rest_api` stays in process because it pages through the worker's fetch layer (robots
and proxy). Its parsing is depth-checked and size-capped.

## Milestone 7.3: rendering and profiles

### `html_rendered` 1.0.0

Same output as `html`, extracted from the DOM after JavaScript ran in the isolated
renderer, plus `metadata.rendered`, `render_ms`, `blocked_requests` and
`static_content_hash` (hash of the page as first fetched). The `raw` artifact is the
rendered DOM.

| `render` | Behavior |
|---|---|
| `never` | static HTML only |
| `auto` (default) | static first. Render when the static text is under 200 characters **and** the page has `<script src>` **and** a client-side mount point (an empty `#root`/`#app`/`#__next`/`#__nuxt`, or a `<noscript>` asking for JavaScript). If rendering fails, keep the static result with a `render_failed` warning. |
| `always` | render every HTML page. A render failure is an error for the attempt (`render_timeout` / `render_failed` are transient and retried). |

The worker always fetches statically first (robots, proxy, classification). Only HTML
is ever rendered.

### Profiles (applied to `html` and `html_rendered`)

`auto` picks `news` for JSON-LD `NewsArticle`/`Article`/`BlogPosting`/`ReportageNewsArticle`
or `og:type=article`, and `ecommerce` for a schema.org `Product` (JSON-LD or microdata)
or `og:type=product`. Otherwise it uses `generic`. `metadata.detected_profile` always
records the detection; `profile` is what was applied.

| Profile | Output |
|---|---|
| `generic` | all visible text (7.1 behavior) |
| `news` | `extracted_text` = main article text (trafilatura, precision-oriented, without navigation, teasers or footers). `structured_data.article` = `{headline, author[], published_at, modified_at, section, publisher, language, description, word_count}`, taken from JSON-LD first, then `article:*`/OpenGraph meta, then trafilatura's metadata. `metadata.visible_text_length` keeps the full-page size. |
| `ecommerce` | `structured_data.product` = `{name, sku, gtin, mpn, brand, description, images[], offers[{price, currency, availability, url, seller}], aggregate_rating{value, count}}`, from JSON-LD, then microdata, then OpenGraph `product:*` tags. Only what the page serves in its markup. |

A requested profile with nothing to extract adds a `profile_no_data` warning.
`structured_data.jsonld` and `structured_data.microdata` (≤ 20 items) are kept for every
profile.

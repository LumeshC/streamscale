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

Planned: `pdf`, `docx`, `xlsx`, `image` (+ optional OCR) and `zip` in 7.2, with
subprocess sandboxing and archive rules; `html_rendered` and the `news` / `ecommerce`
profiles in 7.3. Requesting `profile=news|ecommerce` or `render=always` today adds a
warning and runs generic static extraction.

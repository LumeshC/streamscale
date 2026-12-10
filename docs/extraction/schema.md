# Result schema `extraction-result/1`

JSON Schema: `pkg/extraction/contract/schemas/v1/result.schema.json`. The worker
validates every result before storing it.

Storage:
- `result.json` in the object store holds the full document.
- PostgreSQL `extraction_results` holds the queryable fields, a 4096-character text
  excerpt and inline `structured_data` (≤ 256 KiB).
- `GET /v1/extractions/{job}/sources/{source}/result` serves the document plus an
  `artifacts` list.

| Field | Notes |
|---|---|
| `job_id`, `source_id`, `attempt` | identity |
| `source_url`, `final_url`, `redirect_chain[]` | the submitted URL and every hop (`url`, `status`) |
| `source_type`, `content_type`, `declared_content_type` | classification result vs. what the server said |
| `status` | `succeeded` or `partial` (a cap was hit; a warning names it) |
| `profile` | `generic` in 7.1 |
| `title`, `extracted_text`, `text_length`, `text_truncated` | text is inline when ≤ 64 KiB; the full text is always the `text` artifact |
| `structured_data` | connector-specific (see connectors.md); `{"external": true}` when it was stored as the `structured` artifact |
| `metadata` | `http_status`, allowlisted `headers` (content-type, content-length, last-modified, etag, content-language) and connector metadata |
| `discovered_links[]` | `url`, `text`, `rel`, `kind`; ≤ 1000; never followed |
| `content_hash` | `sha256:` of the raw bytes after content decoding |
| `bytes_fetched`, `extraction_timestamp`, `connector_name`, `connector_version`, `warnings[]`, `error`, `timings` | |

Artifacts: `raw` (always `application/octet-stream`), `result`, `text`, `structured`.
Downloads are always attachments with `X-Content-Type-Options: nosniff` and
`Content-Security-Policy: sandbox`.

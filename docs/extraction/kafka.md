# Extraction Kafka topics and contracts

The topics share the existing Kafka cluster but use their own consumer group
(`streamscale-extraction-worker`). The `events` topics and the `streamscale-processor`
group are untouched. Topics are created by `kafka-init` (Compose) and, in the
background, by analytics-api.

| Topic | Partitions | Key | Producer | Meaning |
|---|---|---|---|---|
| `extraction.jobs` | 6 | `source_id` | analytics-api | one message per source to extract |
| `extraction.retry` | 6 | `source_id` | worker, sweeper | delayed re-attempt; not processed before `not_before` |
| `extraction.documents` | 6 | `source_id` | analytics-api | like `jobs`, for URLs that look like documents (Phase 12.1) |
| `extraction.documents.retry` | 6 | `source_id` | worker, sweeper | like `retry`, for those |
| `extraction.completed` | 3 | `source_id` | worker | one per successful **attempt** |
| `extraction.failed` | 3 | `source_id` | worker, sweeper | one per failed **attempt** (`will_retry` says what happens next) |
| `extraction.processed` | 3 | `source_id` | worker, sweeper | one logical **terminal** event per source (contract for Phase 9) |
| `extraction.dlq` | 3 | original key | worker, sweeper | malformed or unknown-version messages; transient failures with attempts exhausted |

**Documents.** The API sends a source to `extraction.documents` when OCR was asked for or the URL's path ends
in `.pdf`, `.docx`, `.xlsx`, `.zip` or an image extension. It is a guess made before fetching: every
worker can process every type. `EXTRACTION_WORKLOADS` (`web,documents` by default) selects which topics a
worker reads. Workers with different workloads need different `EXTRACTION_CONSUMER_GROUP`s. Retries stay
with the kind of worker that had the source.

Every message is JSON with `schema_version: 1`, `message_type`, `message_id`,
`produced_at`, `job_id`, `source_id`, `attempt` and `request_id`. Headers repeat
`schema_version`, `message_type` and `request_id`. Schemas:
`pkg/extraction/contract/schemas/v1/*.schema.json` (draft 2020-12). Both Go and Python
tests validate every produced message against them.

- **References, not content.** `result_ref` is `s3://bucket/key` of `result.json`.
  Messages are < 64 KiB, which both producers enforce.
- **Deterministic IDs.** `message_id = UUIDv5(6f3c1d52-8a0e-4b7e-9a35-1c2d7e0f9b44,
  "{source_id}:{attempt}:{message_type}")`, so redeliveries and re-dispatches carry the
  same ID.
- **Delivery** is at-least-once. Consumers deduplicate on `message_id`.
- **Producers** use acks=all and are idempotent. The worker commits offsets only after
  the database transaction and every produce have succeeded.
- **DLQ headers** reuse the Phase 2 set (`dlq.reason`, `dlq.kind`, `dlq.failure_class`,
  `dlq.original_topic`, `dlq.partition`, `dlq.offset`, `dlq.attempts`, `dlq.error`)
  plus `dlq.job_id` and `dlq.source_id`. Reasons: `malformed_message`,
  `unsupported_schema_version`, `retries_exhausted`.

## Versioning

Additive, optional fields keep version 1. Removing or renaming a field, or changing its
meaning, needs `schema_version: 2`, published in parallel until all consumers migrate.
Consumers send unknown versions to the DLQ.

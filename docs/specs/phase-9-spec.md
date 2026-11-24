# Phase 9 — AI Content Intelligence: specification

Status: **approved decisions; implementation milestone by milestone** · Base: branch
`phase-8-dashboard-integration` (`0d0f6ab`)
Implementer: Claude Code, milestone by milestone (9.1 → 9.2 → 9.3), each reviewed before the next.

## 0. Decisions (user-approved 2026-11-23)

| # | Decision | Consequence |
|---|---|---|
| D1 | **Free, local models.** Ollama serves an open LLM and an embedding model. | No API keys, no per-token cost, extracted content never leaves the machine. Quality and speed are those of a small local model (see §8). Default models: `llama3.2:3b` (Llama 3.2 Community License) for text tasks, `nomic-embed-text` (Apache-2.0, 768 dimensions) for embeddings. Both are configuration, not code. |
| D2 | **Ollama runs on the Mac** (installed by the user), using the GPU. | Containers reach it at `http://host.docker.internal:11434` (`AI_OLLAMA_URL`). Ollama is not part of `make up`; when it is unreachable, AI work fails as `provider_unavailable` and retries, and extraction is unaffected. |
| D3 | **Embeddings from the local model** (through Ollama). | No PyTorch in our images; one runtime for both model kinds. |
| D4 | **Opt-in per job.** | `POST /v1/extractions` accepts an optional `ai` object; `POST /v1/extractions/{id}/ai` runs features on an existing job. Nothing is sent to a model unless asked. |
| D5 | **API plus minimal UI.** | Milestone 9.3 adds an AI panel on the result page, AI choices on the submit form and a semantic mode in Search. No redesign. |

Defaults (not user decisions; recorded for review):
- **New service, `intelligence-worker` (Python 3.12),** with its own consumer group
  (`streamscale-intelligence`). It consumes `extraction.processed`, the terminal per-source
  event that Phase 7 defined for this purpose, so the extraction worker is never blocked or
  modified for AI work.
- **pgvector in the existing PostgreSQL** (extension 0.8.0). Vectors live next to the
  rows they describe, so ownership scoping, deletes and backups need no second system.
  The image is built from `postgres:16-alpine` with pgvector compiled in, rather than
  switching to the Debian `pgvector/pgvector` image: the existing database uses
  `en_US.utf8` on musl, and a glibc image would change text sort order and require
  reindexing every text index.
- **Keywords are statistical, not model-generated** (a deterministic YAKE-style scorer):
  free, fast, reproducible and testable. Topics, classification, entities and summaries use
  the LLM.
- **Query embeddings for semantic search** are computed by the intelligence service over an
  internal HTTP endpoint (`POST /internal/embed`, internal network only), so provider logic
  exists only in Python. The API calls it with a short timeout.

## 1. Features and how each is produced

| Feature | Interface | Output (stored per source) |
|---|---|---|
| `summary` | `Summarizer` | `{text, truncated_input}`; map-reduce over chunks for long text |
| `entities` | `EntityExtractor` | `[{text, type: person\|organization\|location\|date\|product\|money\|other, mentions, evidence[]}]` |
| `classification` | `Classifier` | `{label, confidence: high\|medium\|low}` from a versioned taxonomy (`taxonomy/v1`: news, blog, product, documentation, reference, forum, legal, financial, scientific, government, other) |
| `topics` | `Classifier` (open labels) | up to 5 short topic labels |
| `keywords` | `KeywordExtractor` (statistical) | up to 15 `{term, score}` |
| `structured` | `StructuredExtractor` | user JSON Schema → `{data, fields{path → status found\|missing\|uncertain, evidence[]}}` |
| `embeddings` | `Embedder` | chunks in `ai_chunks` (see §4) |

Every provider sits behind these interfaces; business logic never imports a provider. Two
implementations ship: `OllamaProvider` (real) and `FakeProvider` (deterministic, used by
all tests). Selecting a provider and model is configuration (§6).

## 2. Flow

1. A job is submitted with `ai: {features: [...]}`, or later via `POST /v1/extractions/{id}/ai`.
   The options are stored on the job (`extraction_jobs.ai_options`).
2. When a source finishes (`extraction.processed`, `final_status = succeeded`), the
   intelligence worker loads the job's options. Without options it commits and does nothing.
   `POST …/ai` first stores the options, then publishes one `intelligence.requests` message
   per already-succeeded source (sources still running are covered by step 2 when they finish).
3. For each requested feature the worker inserts an `ai_runs` row keyed by
   `(source_id, feature, config_hash, content_hash)` with `ON CONFLICT DO NOTHING`, then
   commits the Kafka offset. Duplicate events, redeliveries and repeated requests therefore
   create no duplicate runs and no duplicate model calls.
4. **The database is the work queue.** Executor threads claim due runs with
   `FOR UPDATE SKIP LOCKED` and a lease, run the feature, validate the output (§3), and store
   the result, usage and status in one transaction. Transient failures set
   `next_attempt_at` with exponential backoff, bounded by `max_attempts`; an expired lease
   (a crashed worker) makes the run claimable again. Each terminal run publishes an
   `intelligence.events` message (`intelligence.run_succeeded` / `intelligence.run_failed`)
   for observers. Malformed or unknown-version input messages go to `intelligence.dlq`.

AI status is separate from extraction status: a job can be `succeeded` while its AI runs are
`queued`, `running`, `failed` or `skipped`. Deleting a job deletes its AI rows (cascade).

## 3. Validation and "never invent facts"

- Models are called with JSON-schema constrained output (Ollama `format`) where the feature
  returns JSON, and the response is validated again with `jsonschema` in the worker.
  Invalid output gets **one** repair request quoting the validation errors, then fails
  with `invalid_model_output` (permanent).
- **Evidence is verified, not trusted.** An entity must itself occur in the source text, or it
  is dropped. Its evidence is exact source text with offsets: the model's quote when it occurs
  in the text and contains the entity, otherwise the sentence around the entity found by the
  worker (amended after the 9.1 live check: the 3B model rarely quotes correctly). Structured
  values must cite a quote that occurs in the text, or they are marked `uncertain`. Values the model reports
  as absent are `missing` and `null`.
- Summaries are checked for length bounds and non-empty text; they carry no evidence.
- **User schemas** (Draft 2020-12 subset: object, array, string, number, integer, boolean,
  enum, required, description): at most 16 KiB, depth 5, 50 properties. `$ref` and remote
  references are rejected. Invalid schemas are rejected at submission with `400`.

## 4. Semantic search

- Text is split into chunks of about 2000 characters (~650 tokens) with 250 characters of overlap (amended in 9.2: nomic-embed-text's context), on paragraph
  boundaries where possible. Each chunk is stored in `ai_chunks` with: `chunk_id`
  (`{source_id}:{content_hash}:{index}`), owner, job and source IDs, character offsets,
  `content_hash`, `embedding_model`, `embedding_version`, `embedding vector(768)`.
- HNSW index with cosine distance. Queries embed the text once and filter by owner, by
  `embedding_model` and `embedding_version` (vectors from different models are never
  compared) and by optional `source_type` or `job_id`.
- `GET /v1/search?mode=semantic&q=…` returns the best chunk per source with its text
  (snippet), cosine similarity (`rank`) and offsets. `mode=text` (default) is the Phase 8 full-text search,
  unchanged.

## 5. Data model (migration `0007_intelligence.sql`, additive)

- `CREATE EXTENSION vector`.
- `extraction_jobs.ai_options jsonb` (null = no AI).
- `ai_runs(run_id uuid pk, job_id fk cascade, source_id fk cascade, feature, config_hash,
  content_hash, status (queued|running|succeeded|failed|skipped), attempts, max_attempts,
  provider, model, prompt_version, output jsonb, error jsonb, input_tokens, output_tokens,
  duration_ms, created_at, updated_at, completed_at)`; unique `(source_id, feature,
  config_hash, content_hash)`.
- `ai_chunks` as in §4; unique `chunk_id`; HNSW index.
- `ai_usage(day date, provider, model, requests, input_tokens, output_tokens)`, primary
  key `(day, provider, model)`, for usage tracking and daily limits.

## 6. Configuration

| Variable | Default |
|---|---|
| `AI_PROVIDER` | `ollama` (`fake` for tests and demos) |
| `AI_OLLAMA_URL` | `http://host.docker.internal:11434` |
| `AI_TEXT_MODEL` / `AI_EMBED_MODEL` | `llama3.2:3b` / `nomic-embed-text` |
| `AI_EMBED_DIM` | `768` (must match the column) |
| `AI_MAX_INPUT_TOKENS` / `AI_MAX_OUTPUT_TOKENS` | `6000` / `1024` |
| `AI_REQUEST_TIMEOUT_S` | `120` |
| `AI_MAX_ATTEMPTS` / `AI_RETRY_BASE_S` | `3` / `10` (backoff 10 s, 20 s, … with jitter) |
| `AI_LEASE_S` | `600` (must exceed the longest model call) |
| `AI_PROVIDER_RPS` / `AI_CONCURRENCY` | `2` / `1` |
| `AI_DAILY_TOKEN_LIMIT` | `2000000` (0 = unlimited); over the limit, runs fail as `usage_limit` until the next UTC day |

## 7. API (OpenAPI 1.3.0)

| Route | Purpose |
|---|---|
| `POST /v1/extractions` | + optional `ai: {features, schema}` |
| `POST /v1/extractions/{id}/ai` | run features on an existing job (202); idempotent |
| `GET /v1/extractions/{id}/ai` | per-source, per-feature AI status, outputs, errors, usage |
| `GET /v1/extractions/{id}/sources/{sid}/ai` | AI outputs for one source |
| `GET /v1/search?mode=semantic` | semantic search |
| `GET /v1/ai/usage` | the caller's AI usage by day (admin: everyone's) |

All are owner-scoped like the Phase 8 routes.

## 8. Milestones

| Milestone | Scope |
|---|---|
| **9.1 Foundation and text features** | pgvector image, migration 0007, Kafka topics and JSON Schemas, `intelligence-worker` (interfaces, Ollama and fake providers, retries, rate limit, timeouts, usage tracking and limits, idempotency, structured logs, health), summary, entities, classification, topics, keywords; API submit options, `POST`/`GET …/ai`, source AI route; OpenAPI; tests |
| **9.2 Structured extraction and semantic search** | schema-constrained extraction with verified evidence, chunking, embeddings, `/internal/embed`, semantic search API, relevance tests with controlled fixtures |
| **9.3 UI, evaluation and acceptance** | minimal dashboard UI, evaluation harness run against the real local models (measured numbers only), docs (architecture, providers, limitations, cost, privacy, prompt and schema versioning, evaluation), full regression, acceptance review |

## 9. Acceptance criteria

1. Extraction is unaffected: Phase 7 and 8 suites pass; with AI not requested, or with Ollama
   down, extraction results, statuses and timings do not change.
2. AI work is asynchronous: submission returns immediately; AI runs on its own service and
   consumer group and never blocks the extraction worker.
3. AI status is observable separately (API, `ai_runs`, structured logs, health endpoint).
4. Each feature's output is validated; invalid model output is repaired once, then failed with
   `invalid_model_output` (test).
5. Entities and structured values cite verified quotes; unverifiable values are dropped
   (entities) or marked `uncertain` (structured); absent values are `missing` (tests).
6. User schemas are validated at submission; generated output is validated against them.
7. Provider timeouts, unavailability and rate limits are handled with bounded retries and
   backoff (tests with the fake provider simulating each).
8. Duplicate events, redeliveries and repeated `POST …/ai` calls do not create duplicate
   runs or duplicate model calls (test).
9. Token usage is recorded per run and per day; the daily limit is enforced (test).
10. Semantic search returns the expected sources first on a controlled fixture set (test);
    results are owner-scoped and filtered by embedding model and version.
11. Long documents are chunked; inputs over the limit are reduced, and the run says so.
12. Provider and model are configuration; business logic depends only on interfaces.
13. Deleting a job removes its AI rows and chunks.
14. OpenAPI documents every new route and field; the sync test passes.
15. Tests: Python unit and integration (real PostgreSQL with pgvector), Go unit and e2e, frontend.
16. Docs cover architecture, provider configuration, model limitations, cost, data privacy,
    prompt and schema versioning, and evaluation methodology with measured results.
17. No secrets in the repo; prompts and model outputs are not logged at info level.
18. Nothing from the exclusions is implemented.

## 10. Exclusions

Kubernetes, production autoscaling, unrelated dashboard redesign, paid model providers
(the interface allows adding one later), fine-tuning, model hosting inside `make up`, chat
or question-answering over documents, re-ranking models.

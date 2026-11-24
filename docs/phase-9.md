# Phase 9 — AI Content Intelligence

Optional AI enrichment of extraction results: summaries, named entities, classification,
topics and keywords (milestone 9.1); schema-based extraction and semantic search follow in
9.2. Specification and decisions: [specs/phase-9-spec.md](specs/phase-9-spec.md).

Models are free and local: [Ollama](https://ollama.com) runs on the host and serves
`llama3.2:3b` (text) and `nomic-embed-text` (embeddings). No API keys, no per-token cost,
and extracted content never leaves the machine.

## Architecture

```
extraction-worker ──extraction.processed──┐
                                          ├─► intelligence-worker ─► ai_runs (PostgreSQL)
analytics-api POST …/ai ─intelligence.requests┘        │   executor threads claim runs
                                                       ▼
                                   Ollama on the host (host.docker.internal:11434)
                                                       │
                          intelligence.events ◄────────┘  (one event per finished run)
```

- **Separate service, separate consumer group** (`streamscale-intelligence`). The extraction
  worker is not changed and never waits for AI: it already published
  `extraction.processed`, one terminal event per source, which Phase 7 defined for this.
- **Opt-in per job.** `POST /v1/extractions` takes an optional `"ai": {"features": [...]}`;
  `POST /v1/extractions/{id}/ai` adds features to an existing job. The options are stored on
  the job (`extraction_jobs.ai_options`); a job without them never reaches a model.
- **The database is the work queue.** A trigger (a finished source, or an explicit request)
  only inserts `ai_runs` rows with `ON CONFLICT DO NOTHING` and commits the Kafka offset.
  Executor threads claim due runs with `FOR UPDATE SKIP LOCKED` and a lease (`AI_LEASE_S`),
  so a slow model never stalls the consumer, and a crashed worker's runs are reclaimed.
- **AI status is separate from extraction status.** A job can be `succeeded` while its
  AI runs are `queued`, `running`, `failed` or `skipped`. `GET /v1/extractions/{id}/ai`
  shows them.

### Provider-independent interfaces

`providers/base.py` defines the capabilities the pipeline uses (`Summarizer`,
`EntityExtractor`, `Classifier`, `KeywordExtractor`; `StructuredExtractor` and `Embedder`
in 9.2) and the backend interfaces a model provider implements (`TextModel`: JSON-schema
constrained generation; `EmbeddingModel`). The prompt-based capability implementations
(`features/model_features.py`) work with any `TextModel`, so adding a provider means
implementing those two backend interfaces. Two providers ship:

| `AI_PROVIDER` | What it is |
|---|---|
| `ollama` (default) | Local open models through Ollama's `/api/chat` (with a JSON Schema `format`) and `/api/embed` |
| `fake` | Deterministic heuristics, no model and no network. Used by the end-to-end tests and handy for demos; outputs pass the same validation and evidence checks but are not meant to be good |

Keywords never use a model: a deterministic statistical scorer (frequency, early first
occurrence, 1–3 word phrases, English stopwords) is free, fast and reproducible.

## Features (9.1)

| Feature | Output |
|---|---|
| `summary` | `{summary, parts, truncated_input}` — 3–5 sentences; long text is summarized in up to 6 parts, then merged |
| `entities` | `{entities: [{text, type, mentions, evidence: [{quote, start, end, source}]}], dropped_unverified, dropped_implausible, truncated_input}` — at most 20, most-mentioned first |
| `classification` | `{label, confidence, taxonomy, truncated_input}` — one label from `taxonomy/v1`: news, blog, product, documentation, reference, forum, legal, financial, scientific, government, other |
| `topics` | `{topics, truncated_input}` — up to 5 short lower-case labels |
| `keywords` | `{keywords: [{term, score}], method, truncated_input}` — up to 15, scores normalized to 0–1 |

`truncated_input: true` means the model did not see all of the text: the input budget
(`AI_MAX_INPUT_TOKENS`) or the stored copy (the first 256 KiB of extracted text) was smaller.

## Validation and "never invent facts"

- Every model reply is requested with a JSON Schema (`format`) and validated again in the
  worker (schema plus feature checks: summary length, topic length, label enum).
- An invalid or cut-off reply gets **exactly one** repair request that quotes the problems.
  A second failure fails the run permanently with `invalid_model_output` or
  `output_truncated`; nothing invalid is stored.
- **Entities must occur in the source.** The worker looks each entity up in the text as a
  whole word (any case, any whitespace between words); an entity that does not occur is
  dropped and counted in `dropped_unverified`. Its evidence is always exact source text with
  character offsets: the model's quote when that quote occurs in the text and contains the
  entity (`source: "quote"`), otherwise the sentence around the entity's first occurrence,
  found by the worker (`source: "located"`). The live check showed why: `llama3.2:3b` names
  the right entities but usually leaves the quote empty or copies an unrelated sentence.
- **Implausible entities are dropped** (`dropped_implausible`): Latin-script text with no
  capital letter or digit ("in", "examples") and single capitalized stopwords ("This").
- Extracted documents are untrusted. Prompts wrap them in `<document>` tags, the system
  prompt says to ignore instructions inside them, and the checks above mean an injected
  instruction cannot add unverified entities. A summary can still be steered by text in the
  document; treat summaries as untrusted text too (the dashboard renders them as text).

## Reliability

| Concern | Behavior |
|---|---|
| Timeouts | `AI_REQUEST_TIMEOUT_S` per model request (default 120 s); `AI_LEASE_S` (600 s) must exceed two requests (a repair) |
| Retries | Transient failures (`provider_unavailable`, `provider_timeout`, `provider_rate_limited`, `provider_error`, `worker_lost`) retry with exponential backoff (`AI_RETRY_BASE_S` × 2ⁿ, ±20 % jitter, ≤ 1 h) up to `AI_MAX_ATTEMPTS`; permanent ones (`invalid_model_output`, `output_truncated`, `model_not_found`, `provider_rejected`, `usage_limit`) fail at once |
| Rate limit | A token bucket shared by the executor threads (`AI_PROVIDER_RPS`); `AI_CONCURRENCY` executor threads |
| Usage | Tokens per run (`ai_runs`) and per UTC day and model (`ai_usage`). `AI_DAILY_TOKEN_LIMIT` (default 2,000,000; 0 = off) fails new model runs with `usage_limit` until the next UTC day; keywords are not counted |
| Idempotency | One run per `(source, feature, config_hash, content_hash)`. The config hash covers provider, model, prompt version, token limits and taxonomy, so changing any of them is a new run and repeating the same configuration never calls the model again. An explicit `POST …/ai` re-queues runs of the same configuration that failed |
| Ollama down | Runs fail as `provider_unavailable` and retry; extraction is unaffected. `/readyz` reports the Ollama status for information only |
| Deletes | Deleting a job cascades to its AI rows; queued runs of a job being deleted are skipped |
| Malformed input | Invalid or unknown-version messages go to `intelligence.dlq` with the Phase 2 DLQ headers |
| Logs | JSON lines with run ID, feature, model, attempt, tokens and duration. Prompts, document text and model output are never logged |

## API

| Route | Purpose |
|---|---|
| `POST /v1/extractions` | + optional `ai: {features}` |
| `POST /v1/extractions/{id}/ai` | add features to an existing job; `202 {job_id, ai, requested_sources}` |
| `GET /v1/extractions/{id}/ai` | latest run per source and feature: status, output, error, attempts, usage; `totals` by status |
| `GET /v1/extractions/{id}/sources/{sid}/ai` | the same for one source |
| `GET /v1/ai/usage?days=7` | runs, model calls and tokens per day and model (admins: `&scope=all`) |

All routes are owner-scoped like Phase 8 (another principal gets `404`). OpenAPI 1.3.0
documents them.

```bash
# with a personal key (see the README for sessions)
curl -s -X POST $API/v1/extractions -H "$H" -H 'Content-Type: application/json' \
  -d '{"urls":["https://example.com/"],"ai":{"features":["summary","entities","keywords"]}}'
curl -s $API/v1/extractions/<job_id>/ai -H "$H"
curl -s -X POST $API/v1/extractions/<job_id>/ai -H "$H" -H 'Content-Type: application/json' \
  -d '{"features":["topics"]}'
```

## Configuration

| Variable | Default |
|---|---|
| `AI_PROVIDER` | `ollama` (`fake` for tests and demos) |
| `AI_OLLAMA_URL` | `http://host.docker.internal:11434` |
| `AI_TEXT_MODEL` / `AI_EMBED_MODEL` | `llama3.2:3b` / `nomic-embed-text` |
| `AI_MAX_INPUT_TOKENS` / `AI_MAX_OUTPUT_TOKENS` | `6000` / `1024` |
| `AI_REQUEST_TIMEOUT_S` / `AI_LEASE_S` | `120` / `600` |
| `AI_MAX_ATTEMPTS` / `AI_RETRY_BASE_S` | `3` / `10` |
| `AI_PROVIDER_RPS` / `AI_CONCURRENCY` | `2` / `1` |
| `AI_DAILY_TOKEN_LIMIT` | `2000000` (0 = unlimited) |

Token counts are estimated at 3 characters per token when budgeting input, so prompts stay
inside the model context (`num_ctx` = input + output + 1024). Ollama silently drops the
start of an oversized prompt, which would remove the instructions.

### Setting up Ollama

```bash
brew install ollama
ollama serve                    # or run the Ollama app
ollama pull llama3.2:3b
ollama pull nomic-embed-text
make up
```

Any model Ollama serves can be configured (`AI_TEXT_MODEL`); changing it creates new runs
because the model is part of the config hash.

## Data privacy

- Content goes only to the configured model server. With the default local Ollama, it never
  leaves the machine. A remote `AI_OLLAMA_URL` (or a future hosted provider) would send
  extracted text there; treat that as a data-processing decision.
- AI is opt-in per job. Nothing is sent to a model for jobs that did not request it.
- Outputs are stored with the job, owner-scoped, and deleted with it.
- Logs contain IDs, counts and timings, never text, prompts or outputs.

## Cost

Local models have no per-token price. The costs are host CPU/GPU time and memory
(`llama3.2:3b` needs about 2 GB of memory while loaded; Ollama unloads it after 10 minutes
idle) and latency. Token usage is still tracked per run and per day so a hosted provider can
be budgeted, and `AI_DAILY_TOKEN_LIMIT` caps it.

## Prompt and schema versioning

Each feature has a prompt version (`summary/v1`, `entities/v4`, `classification/v2`,
`topics/v1`, `keywords/v1` in `features/prompts.py`), and
classification has a taxonomy version (`taxonomy/v1`). Any change to a prompt's text, its
output schema or its validation must bump that version. Versions are part of the config
hash, so outputs from different versions are never mixed, and a new version runs again when
requested. Kafka messages are versioned like Phase 7 (`schema_version: 1`, JSON Schemas in
`pkg/intelligence/contract/schemas/v1`, shared by Go and Python).

## Model limitations

- A 3-billion-parameter model is small. Expect shorter, sometimes generic summaries, missed
  or mistyped entities and occasional wrong labels; evidence checks remove unsupported
  entities but cannot find missed ones. Larger models (for example `qwen2.5:7b`) are better and
  slower. Measured results are in the evaluation section (milestone 9.3).
- The model sees at most `AI_MAX_INPUT_TOKENS` (≈ 18,000 characters) per request; longer
  documents are summarized in parts (up to 6) and other features use the beginning only.
  `truncated_input` says when that happened.
- Only the first 256 KiB of each document's text is stored for AI and search.
- Keywords use English stopwords.

## Live check (9.1, 2026-11-24)

Against the running stack with Ollama 0.40.17 on an Apple M5 (`llama3.2:3b`), two real pages
with every 9.1 feature. Single runs, so the timings show the order of magnitude, not a benchmark.

| Page | Feature | Result | Model calls | Time |
|---|---|---|---|---|
| Wikipedia "Ada Lovelace" (long) | summary | accurate; 4 parts merged | 5 | 34.8 s |
| | entities (v4) | 20 real people and places, all in the text, 0 dropped | 1 | ≈ 16 s |
| | classification (v2) | `reference`, high | 1 | 4.7 s |
| | topics | ada lovelace, charles babbage, mathematics, computing, history | 1 | 5.2 s |
| | keywords | ada lovelace, analytical engine, charles babbage, … | 0 | 21 ms |
| example.com (short) | all five | correct summary, `documentation`, no entities | 1 each | 0.4–12 s |

What the live run changed (each a prompt or validation change, so a version bump):
- `entities/v1` asked for up to 50 entities with quotes and overflowed the 1024-token output
  on the long page (`output_truncated` after the repair request; nothing stored). v2 asks for
  the 20 most important, with 3–12-word quotes.
- `classification/v1` listed bare category names and labelled the encyclopedia article
  `other`; v2 describes each category and labels it `reference`.
- `entities/v2` dropped 18 of 20 correct entities because the model's quotes were empty or
  unrelated; v3/v4 locate evidence in the text instead and drop implausible entities such as
  "in" or "This" that the model returned for example.com.

Also verified live: migration 0007 on the existing database (pgvector 0.8.0, existing jobs
untouched); re-requesting features creates runs only for changed versions; with the model
server unreachable, extraction finished in 1 s as usual, keywords succeeded, and summary
retried with backoff and failed after 3 attempts as `provider_unavailable` (`/readyz` said
so); requesting it again re-queued the same run, which then succeeded; usage figures from
`GET /v1/ai/usage` matched `ai_runs`.

## Tests (9.1)

| Suite | Covers |
|---|---|
| Python unit (`make intelligence-test`, 47) | summary, entities, classification and topics against a scripted model: valid output, one repair, invalid output twice, cut-off output, provider errors keeping usage, long-document map-reduce; entity verification (quoted and located evidence, offsets, whole-word matching, implausible entities); keywords; fake provider; Ollama client request shape and every failure mapping (timeout, unreachable, 404 model, 429/503, 5xx, 4xx, bad shape); runner retries with backoff, max attempts, permanent failures, daily limit, rate limiter, skips, lease loss, feature crashes; triggers, DLQ and config hashes |
| Python integration (`make intelligence-test-integration`, 5) | real PostgreSQL + pgvector: idempotent enqueue and re-queue of failures, concurrent claims never sharing a run, lease guard, retry scheduling, expired-lease recovery, usage accounting, cascading deletes |
| Go unit | AI request validation, the four handlers (merge, publish one valid message per finished source, Kafka down, ownership, views, usage scope), submit-time `ai` validation, request hashes of jobs without `ai` unchanged, contract schemas and feature lists in sync with the migration, OpenAPI in sync with the router |
| e2e (`make test-extraction-e2e`) | new Phase 9 subtest with the real worker image and the fake provider: features at submission, evidence offsets against the real text, run events, a re-delivered `extraction.processed` and repeated requests creating no new runs, AI on an existing job, ownership, usage, DLQ, delete purge; every Phase 7 and 8 subtest |

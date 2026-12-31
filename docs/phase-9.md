# Phase 9 — AI Content Intelligence

Optional AI enrichment of extraction results: summaries, named entities, classification,
topics and keywords (milestone 9.1), extraction against a user-supplied JSON Schema with
grounded fields, and semantic search over embeddings in PostgreSQL with pgvector (9.2). Specification and decisions: [specs/phase-9-spec.md](specs/phase-9-spec.md).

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
`EntityExtractor`, `Classifier`, `KeywordExtractor`, `StructuredExtractor`,
`DocumentEmbedder`) and the backend interfaces a model provider implements (`TextModel`: JSON-schema
constrained generation; `EmbeddingModel`). The prompt-based capability implementations
(`features/model_features.py`) work with any `TextModel`, so adding a provider means
implementing those two backend interfaces. Two providers ship:

| `AI_PROVIDER` | What it is |
|---|---|
| `ollama` (default) | Local open models through Ollama's `/api/chat` (with a JSON Schema `format`) and `/api/embed` |
| `fake` | Deterministic heuristics, no model and no network: "Label: value" lines for structured extraction and a hashed bag-of-words embedder (lexical, not semantic). Used by the end-to-end tests and handy for demos; outputs pass the same validation and evidence checks but are not meant to be good |

Keywords never use a model: a deterministic statistical scorer (frequency, early first
occurrence, 1–3 word phrases, English stopwords) is free, fast and reproducible.

## Features

| Feature | Output |
|---|---|
| `summary` | `{summary, parts, truncated_input}` — 3–5 sentences; long text is summarized in up to 6 parts, then merged |
| `entities` | `{entities: [{text, type, mentions, evidence: [{quote, start, end, source}]}], dropped_unverified, dropped_implausible, truncated_input}` — at most 20, most-mentioned first |
| `classification` | `{label, confidence, taxonomy, truncated_input}` — one label from `taxonomy/v1`: news, blog, product, documentation, reference, forum, legal, financial, scientific, government, other |
| `topics` | `{topics, truncated_input}` — up to 5 short lower-case labels |
| `keywords` | `{keywords: [{term, score}], method, truncated_input}` — up to 15, scores normalized to 0–1 |
| `structured` (9.2) | `{data, fields: {name: {status, value, evidence}}, missing, uncertain, schema_valid, truncated_input}` — see below |
| `embeddings` (9.2) | `{chunks, model, version, dim, truncated_input}` — chunks stored in `ai_chunks` for semantic search |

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

## Structured extraction (9.2)

Request it with a JSON Schema; the API rejects schemas outside the supported subset at
submission (`400`, every problem listed):

```json
{"urls": ["https://en.wikipedia.org/wiki/Ada_Lovelace"],
 "ai": {"features": ["structured"], "schema": {"type": "object", "required": ["full_name"],
   "properties": {"full_name": {"type": "string"}, "birth_year": {"type": "integer"},
                  "spouse": {"type": "string"}, "known_for": {"type": "array", "items": {"type": "string"}},
                  "nobel_prize": {"type": "boolean"}}}}}
```

- **Supported subset:** root `type: object`; keywords `type`, `properties`, `required`,
  `items`, `enum`, `description`, `title`, `format`, `minItems`, `maxItems`,
  `additionalProperties` (false only); types object, array, string, number, integer,
  boolean; at most 16 KiB, 5 levels, 50 properties, 50 enum values; property names
  `[A-Za-z_][A-Za-z0-9_]*`. No `$ref`, `anyOf`, patterns or remote references.
- **Each top-level property is a field.** The model returns a value (or null) and a short
  quote for each, constrained by a JSON Schema built from the user's; wrong types get the
  single repair request.
- **The worker decides what to trust, per field:**
  - `found`: every scalar in the value occurs in the source text: strings as whole words
    (any case and spacing), numbers by value whatever the formatting (`1,250.50` matches
    `1250.5`). Booleans and enum labels cannot be located, so they need the model's quote to
    occur in the text. Evidence is the model's quote when it occurs in the text and mentions
    the value, otherwise the sentence around the value (`source: "located"`).
  - `uncertain`: the model proposed a value the text does not support (an invented name, a
    wrong number, a boolean without a verifiable quote). The proposal is shown in `fields`
    but **not** put into `data`.
  - `missing`: the model said the document does not state it.
- `data` holds only found values (others null) and always validates against the schema with
  nullable fields; `schema_valid` says whether the found values also satisfy the strict
  schema (every required field found).
- Nested objects and arrays are grounded as a whole: every scalar inside must be found.
- The schema is part of the run's config hash: a new schema is a new run; the same one is
  never run twice.

## Semantic search (9.2)

**Why pgvector:** vectors live next to the rows they describe in the PostgreSQL the stack
already runs, so owner scoping, job deletion (cascade) and backups need no second system.
At this project's scale (thousands of documents) an HNSW index in PostgreSQL is fast; a
dedicated vector database would add a service to secure, back up and keep consistent.

- **Chunks:** about 2000 characters (~650 tokens) with 250 characters of overlap, split on
  paragraph or sentence boundaries, at most 160 per document (the stored 256 KiB needs about
  150). Each row in `ai_chunks` stores the chunk ID
  (`{source_id}:{content hash}:{model}@{version}:{index}`), owner, job and source IDs,
  character offsets, text, content hash, `embedding_model`, `embedding_version`
  (`chunks-2000-250/v1`) and the 768-dimensional vector. New content or another
  configuration replaces a source's old chunks in the same transaction.
- **Query:** `GET /v1/search?mode=semantic&q=…` (also `source_type`, `job_id`, `limit`,
  `cursor`). analytics-api asks the intelligence worker to embed the query
  (`POST /internal/embed`, internal networks only, sharing the model rate limiter), then
  takes the 1000 nearest chunks of the caller's documents from the HNSW index (cosine;
  `hnsw.iterative_scan = relaxed_order` so filters do not starve the result), keeps the best
  chunk per source and ranks sources by similarity. Each hit has the chunk as `snippet`
  (≤ 300 characters), `match` offsets into the extracted text, and `rank` = cosine
  similarity. Only vectors with the current model and version are compared. Since P1-4 passages
  below the measured cut-off of the model are left out ([p1-4-ai-quality.md](p1-4-ai-quality.md)).
- **Failure:** if the worker or Ollama cannot embed the query, the search returns `503`;
  `mode=text` (Phase 8) keeps working. Semantic searches have their own 20 s budget
  (`API_AI_EMBED_TIMEOUT_MS`) instead of the API's global 5 s, because the first query after
  the embedding model was unloaded waits for it to load.
- **Relevance:** results are ranked, not filtered: an unrelated query still returns the
  closest documents, with low scores (see the live check).

## Dashboard (9.3)

- **Submit form:** an optional "AI features" group with one checkbox per feature; choosing
  "Fields from a schema" shows a JSON Schema box (checked for valid JSON with a root object
  before submitting; the API checks the rest and its field errors are shown).
- **Job page:** an "AI features" card with what was requested and how many runs are done,
  in progress or failed, and a form to add features to the job (already requested features
  are shown checked; a new schema replaces the old one).
- **Result page:** an "AI analysis" panel with every feature's status (queued, running,
  retrying n/3, succeeded, failed with the reason, skipped), its output, and the model,
  prompt version, tokens and time. Entities and schema fields show their evidence; schema
  fields show Found / Uncertain / Missing, and uncertain values are labelled as proposals.
  The panel refreshes every 3 s while something is running (then every 10 s) and stops when
  nothing is.
- **Search:** "Words" (full-text, Phase 8) or "Meaning" (semantic); the choice is in the URL.
  Meaning results show a match percentage and the best passage as plain text; when the AI
  service cannot embed the query the page says so and that search by words still works.
- **Safety:** model output and quotes are untrusted and rendered as React text only (a test
  renders a summary containing an `<img onerror>` tag as text). No HTML from models.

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
| `POST /v1/extractions` | + optional `ai: {features, schema}` |
| `POST /v1/extractions/{id}/ai` | add features to an existing job; `202 {job_id, ai, requested_sources}` |
| `GET /v1/extractions/{id}/ai` | latest run per source and feature: status, output, error, attempts, usage; `totals` by status |
| `GET /v1/extractions/{id}/sources/{sid}/ai` | the same for one source |
| `GET /v1/ai/usage?days=7` | runs, model calls and tokens per day and model (admins: `&scope=all`) |
| `GET /v1/search?mode=semantic&q=…` | semantic search over sources that ran `embeddings` (9.2) |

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
| `API_AI_EMBED_URL` (analytics-api) | empty = semantic search off; Compose sets `http://intelligence-worker:8086` |
| `API_AI_EMBED_TIMEOUT_MS` (analytics-api) | `20000` |
| `AI_EMBED_DIM` | `768`; must match the `ai_chunks.embedding` column (another width needs a migration) |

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
`topics/v1`, `keywords/v1`, `structured/v3` in `features/prompts.py`), classification has a
taxonomy version (`taxonomy/v1`), and embeddings a chunking version
(`chunks-2000-250/v1`, stored with every vector). User schemas are versioned by their hash. Any change to a prompt's text, its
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
- Structured extraction reads the extracted text only (not JSON-LD or other structured data
  the connector found), and only the first ≈ 18,000 characters; fields stated later are
  reported missing with `truncated_input: true`.
- Booleans and enum labels are only as reliable as the quote the model gives for them; the
  worker can check that the quote is real, not that it implies the value.
- Semantic quality depends on the embedding model; `nomic-embed-text` is English-centric.
- Measured weak spots (see Evaluation): classification confuses documentation and
  government pages with product pages; entities include quantities and common nouns.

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

## Live check (9.2, 2026-11-24)

Same setup (Ollama 0.40.17, Apple M5). Single runs; the times are orders of magnitude.

**Structured extraction** on the Wikipedia "Ada Lovelace" page with an 8-field schema that
includes two fields the page does not state (`nobel_prize`, `favourite_food`):

| Field | Result | Evidence |
|---|---|---|
| full_name | found: "Augusta Ada King, Countess of Lovelace" | located |
| birth_year / death_year | found: 1815 / 1852 | quote / located |
| father | found: "Lord Byron" | located: "…only legitimate child of poet Lord Byron…" |
| spouse | found: "William King" | located: "She married William King in 1835." |
| known_for | found: ["Mathematics", "computing"] | quote |
| nobel_prize, favourite_food | missing (not invented) | — |

One model call, 4,030 input and 320 output tokens, 7.6–18 s. `structured/v1` attached the
model's quote even when it did not mention the value (for `father` it quoted a sentence
about Byron's half-sister); `structured/v2` uses the quote only when it mentions the value
and otherwise locates the value's own sentence.

**Semantic search** over four Wikipedia pages (Sourdough, Refracting telescope,
Tacking (sailing), Ada Lovelace), embedded in 0.2–1.5 s each, with paraphrased queries that
avoid the pages' wording:

| Query | First result | Similarity (first / best other) |
|---|---|---|
| fermented bread made with wild yeast and lactobacilli | Sourdough | 0.758 / 0.505 |
| lens-based instrument for looking at stars | Refracting telescope | 0.760 / 0.532 |
| turning a boat through the wind to go upwind | Tacking (sailing) | 0.774 / 0.575 |
| first computer program written by a woman | Ada Lovelace | 0.741 / 0.517 |
| zebra migration across the savanna (unrelated) | — | 0.530 best |

4 of 4 correct, with search latency 70–390 ms. The unrelated query's best score (0.53) is
below every correct match and close to the "other" scores, which is why results are ranked
but not filtered: choosing a cut-off needs the larger evaluation in 9.3.

## Evaluation

**Method.** `make ai-eval` runs the worker's own capability classes (prompts, validation,
the repair request and the evidence checks) against the configured models, without Kafka
or PostgreSQL, and writes every prediction and score to
[benchmarks/phase-9-eval.json](benchmarks/phase-9-eval.json). The dataset
(`intelligence-worker/eval/dataset.py`) is **12 short synthetic documents written for this
project** (fictional people, companies and places; 10 categories), each labelled with its
category, its named entities, a schema with gold values (including 16 fields the documents
do not state, to measure invention), and two paraphrased search queries; plus 4 unrelated
queries. Scoring:

- classification: exact label match;
- entities: a prediction matches a gold entity when the lower-cased names are equal or one
  contains the other; precision, recall, and type accuracy among matches;
- schema fields: stated in the text → correct / wrong / uncertain / missed; not stated →
  abstained (correct) / flagged (proposed but kept out of `data`) / invented (in `data`).
  Strings match case-insensitively by equality or containment, numbers within 10⁻⁶;
- summaries: success and length only. There is no automatic quality score; quality was
  judged by reading them in the live checks;
- semantic search: rank of the right document for each query (best chunk per document,
  cosine); recall@1, recall@3, MRR, and the best scores of unrelated queries.

**Results** (2026-11-24, `llama3.2:3b` + `nomic-embed-text` on Ollama 0.40.17, Apple M5;
prompt versions in the JSON; two runs gave identical predictions, so the outputs are
reproducible at temperature 0):

| Feature | Result |
|---|---|
| Classification | 83.3 % (10/12). The CLI installation guide and the parking-permit page were both labelled `product` |
| Entities | recall 98.0 %, precision 61.2 %, type accuracy 73.1 % among matches |
| Schema fields, stated (50) | 98.0 % correct (49); 1 value judged wrong: `tidewater-cli` (the package name, which does occur in the text) instead of "Tidewater CLI" |
| Schema fields, not stated (16) | 16 abstained; **0 invented**, 0 flagged |
| Summaries | 12/12 valid, 50 words on average |
| Semantic search (24 queries) | recall@1 100 %, recall@3 100 %, MRR 1.000 |
| Unrelated queries (4) | best score 0.557; the weakest correct match scored 0.548 |
| Median time per document | classification 0.5 s, summary 2.1 s, schema fields 4.2 s, entities 19.1 s, embeddings 0.05 s |
| Tokens (whole run) | 15,402 input, 9,875 output |

**What the numbers say, and their limits.**

- Schema extraction is the strongest feature: almost every stated value is right, and
  nothing absent was invented. On this dataset the model itself never proposed a value for an
  absent field, so the grounding step did not have to remove one here. The unit tests, the
  e2e test and the Ada Lovelace live check exercise that path instead.
- The first run (`structured/v2`) scored 96.0 %: "processed within **ten** working days"
  could not be grounded, because numbers were matched only as digits. `structured/v3` also
  matches English number words up to twenty and round tens.
- Entity recall is high and precision is low, mostly because of quantities and common nouns
  the model lists as entities ("1.7 litres", "120 mm", "green tea", weekdays, bare years).
  The gold labels exclude those, which makes the precision figure strict. Every listed entity
  does occur in the text; they are just not all useful.
- Semantic search found the right document first for every paraphrased query. A
  fixed relevance cut-off is **not** safe: an unrelated query (0.557) outscored the weakest
  correct match (0.548). So results are ranked, not filtered.
- Twelve short synthetic documents are a small sample: the figures show behaviour and
  catch regressions; they are not a benchmark of the models. Re-run `make ai-eval` after
  changing a model, prompt or validation rule, and compare the JSON.

## Tests

| Suite | Covers |
|---|---|
| Python unit (`make intelligence-test`, 66) | 9.3: the evaluation harness end to end (fake provider) and its matching rules; numbers written as words. 9.2: schema subset rules; grounding (found by string, by number value across formats, by quote for booleans and enums; uncertain for invented values, wrong numbers, unverifiable booleans and invented list items; missing); `data` excludes uncertain values; `schema_valid`; wrong types repaired once then `invalid_model_output`; invalid schemas fail without a model call; quotes that do not mention the value replaced by located evidence; fake structured on the baking fixture; chunking and batching; dimension mismatch; hashing-embedder relevance on the three topic fixtures; `/internal/embed` (success, bad input, provider errors). 9.1: summary, entities, classification and topics against a scripted model: valid output, one repair, invalid output twice, cut-off output, provider errors keeping usage, long-document map-reduce; entity verification (quoted and located evidence, offsets, whole-word matching, implausible entities); keywords; fake provider; Ollama client request shape and every failure mapping (timeout, unreachable, 404 model, 429/503, 5xx, 4xx, bad shape); runner retries with backoff, max attempts, permanent failures, daily limit, rate limiter, skips, lease loss, feature crashes; triggers, DLQ and config hashes |
| Python integration (`make intelligence-test-integration`, 6) | real PostgreSQL + pgvector: chunk storage under the lease guard, idempotent chunk inserts, replacement on new content, cosine ranking of the topic fixtures in SQL; idempotent enqueue and re-queue of failures, concurrent claims never sharing a run, lease guard, retry scheduling, expired-lease recovery, usage accounting, cascading deletes |
| Go unit | schema subset (15 rejected shapes), structured/schema request rules, embed client (timeouts, errors, bad responses), semantic search (snippets, unavailable embedder, `mode` validation, paging, timeout exemption); AI request validation, the four handlers (merge, publish one valid message per finished source, Kafka down, ownership, views, usage scope), submit-time `ai` validation, request hashes of jobs without `ai` unchanged, contract schemas and feature lists in sync with the migration, OpenAPI in sync with the router |
| Dashboard (`make dashboard-test`, 67) | 9.3: AI choices and schema validation on submit (body sent), AI panel (outputs as text, `<img onerror>` stays text, entity and field evidence, Found/Uncertain/Missing, failed runs, polling stops when nothing runs), adding features to a job, search by meaning (mode in the URL, match %, plain snippets, unavailable message) |
| e2e (`make test-extraction-e2e`) | 9.2 subtest: invalid schema rejected; structured on the baking page (found fields with evidence, `cuisine` missing) and on the astronomy page (no invented author); semantic search ranks each topic page first for its query; another user sees nothing; chunks purged on delete. 9.1 subtest with the real worker image and the fake provider: features at submission, evidence offsets against the real text, run events, a re-delivered `extraction.processed` and repeated requests creating no new runs, AI on an existing job, ownership, usage, DLQ, delete purge; every Phase 7 and 8 subtest |

## Regression (9.3, 2026-11-24)

All suites run one after another on the 2-vCPU Colima VM; every one exited 0.

| Suite | Result |
|---|---|
| `make test-unit` | 27 Go packages ok |
| `make lint` | ruff + `mypy --strict` clean for the extraction worker, renderer and intelligence worker (incl. `eval/`); gofmt and go vet clean |
| `make intelligence-test` / `intelligence-test-integration` | 66 passed / 6 passed (PostgreSQL + pgvector) |
| `make worker-test` / `worker-test-integration` / `renderer-test` | 159 / 6 / 15 passed |
| `make dashboard-test` | typecheck + 67 passed |
| `make test-e2e` | stream-processor e2e ok (83.4 s), analytics-api e2e ok (55.1 s) |
| `make test-extraction-e2e` | 10/10 subtests, including Phase 9 and 9.2 (85.1 s) |
| `make ai-eval` | measured results above (275 s) |

## Acceptance review (spec §9)

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | Extraction unaffected; with AI off or Ollama down, extraction results and timings unchanged | Met | Phase 7 and 8 suites pass; jobs without `ai` create no runs (e2e); live: with the model server unreachable a job extracted in 1 s as usual |
| 2 | AI is asynchronous, on its own service and consumer group | Met | `intelligence-worker`, group `streamscale-intelligence`, triggered by `extraction.processed`; the extraction worker is unchanged; submission returns 202 at once |
| 3 | AI status observable separately | Met | `GET …/ai` per job and source (status, attempts, errors, usage), `ai_runs`, `intelligence.events`, JSON logs, `/readyz` with Ollama status; dashboard AI card and panel |
| 4 | Outputs validated; invalid output repaired once, then `invalid_model_output` | Met | unit tests (scripted model) for every feature; live: `entities/v1` overflow failed cleanly as `output_truncated` |
| 5 | Entities and fields cite verified evidence; unverifiable values dropped or `uncertain`; absent `missing` | Met | unit tests; e2e (offsets checked against the real text); live checks; evaluation: 0 of 16 absent fields invented |
| 6 | User schemas validated at submission; output validated against them | Met | Go and Python schema-subset tests; e2e `400` for a `$ref` schema; `data` validated against the nullable schema, `schema_valid` against the strict one |
| 7 | Timeouts, unavailability and rate limits handled with bounded retries and backoff | Met | Ollama client failure-mapping tests; runner retry/backoff/max-attempt tests; live outage: 3 attempts with backoff, then `provider_unavailable`; re-request recovered |
| 8 | Duplicate events, redeliveries and repeated requests create no duplicate runs or model calls | Met | e2e (re-delivered `extraction.processed`, repeated `POST …/ai`); integration (idempotent enqueue, concurrent claims never share a run); live: re-requests created runs only for changed prompt versions |
| 9 | Token usage per run and per day; daily limit enforced | Met | `ai_runs` / `ai_usage`; `GET /v1/ai/usage` matched the database live; unit test: limit blocks model runs, not keywords |
| 10 | Semantic search returns the expected sources first on controlled fixtures; owner-scoped; filtered by model and version | Met | e2e (hashing embedder, three topic pages, another user sees nothing); integration (pgvector ranking); evaluation with the real model: recall@1 100 % on 24 queries; live Wikipedia check 4/4 |
| 11 | Long documents chunked; oversized input reduced and reported | Met | map-reduce summaries (≤ 6 parts) and chunking tests; `truncated_input` on every output; live long page summarized in 4 parts |
| 12 | Provider and model are configuration; logic depends only on interfaces | Met | `providers/base.py` interfaces, `toolkit.py` selection (`ollama`, `fake`); the same features ran with both providers |
| 13 | Deleting a job removes its AI rows and chunks | Met | e2e (runs and chunks purged with the job); integration (cascades) |
| 14 | OpenAPI documents every new route and field; sync test passes | Met | OpenAPI 1.3.0; router/spec sync test in `make test-unit` |
| 15 | Tests: Python unit and integration (pgvector), Go unit and e2e, frontend | Met | regression table above |
| 16 | Docs: architecture, providers, limitations, cost, privacy, versioning, evaluation with measured results | Met | this document; `docs/benchmarks/phase-9-eval.json` |
| 17 | No secrets in the repo; prompts and outputs not logged at info | Met | tracked-file scan found no passwords, tokens or keys; logs carry IDs, counts and timings only |
| 18 | Nothing from the exclusions | Met | no Kubernetes, autoscaling, paid provider, fine-tuning, chat/Q&A, re-ranking or dashboard redesign; Ollama is not part of `make up` |

### Carried forward

- Classification confuses documentation and government pages with product pages (83 %);
  entity precision is low because of quantities and common nouns. Both are prompt or model
  choices to revisit with `make ai-eval` (for example a larger model such as `qwen2.5:7b`).
- Semantic results are ranked, not filtered (no safe fixed cut-off on the evaluation set).
- Ollama runs on the host and is started by the user (`ollama serve`); it is not supervised
  by the stack.

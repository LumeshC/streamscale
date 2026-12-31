# P1-4: AI quality

From the audit of 2026-12-18: nobody knew how often the AI guide is wrong, search by meaning showed results for any
question, and failed AI runs showed messages for engineers. Decision (2026-12-19): the evaluation uses made-up websites
only, no data of the live site.

## What changed

| | |
|---|---|
| Evaluation | 32 made-up websites with planted faults, 218 cases, scores in [benchmarks/p1-4-guide-eval.json](benchmarks/p1-4-guide-eval.json) |
| CI gate | A score more than 5 points below the committed baseline, or a prompt changed without a new recording, fails the Python unit tests |
| Answers | The model chooses the finding or fact that fits the question; the text is StreamScale's: what was found, where, what to do. Before, the model wrote the text |
| Plans | A step that claims something outside the report is left out; StreamScale puts problems first and removes repeated findings instead of refusing the plan |
| Suggestions | A description that is too long loses its last sentences instead of being refused |
| Search by meaning | Passages less similar than 0.56 are left out (`nomic-embed-text`; other models have no cut-off) |
| AI errors | Plain sentences that say what to do; administrators also see code and message |

## The evaluation

1. `make guide-reports` serves the websites of `analytics-api/e2e/testdata/fixture-server/guide_sites.json` from the
   fixture server, reads them with the real pipeline, compares the findings with the planted faults and writes the guide's
   inputs to `intelligence-worker/eval/guide/reports.json`. All 32 reports have exactly the planted faults.
2. `make guide-eval-record` asks the local model (Ollama) and keeps its raw replies in `recording.json`.
3. `make guide-eval`, and the unit test `test_guide_eval.py` in CI, replay the replies through today's code and score them.
   CI has no model, so it cannot notice a changed model, only changed code.
4. `make guide-eval-accept` makes the scores of the recording the new baseline (`baseline.json`). Do this only after reading what
   got worse.

After a change of a prompt, a schema or the questions, run 2, read the output, then 4. The expected answers come from the
planted faults and the report's own numbers, never from a model (`eval/guide_questions.py`).

| Score | Meaning | llama3.2:3b, 2026-12-30 |
|---|---|---:|
| `answers_right` | the report tells, and the right finding or fact with the right value is given | 95.6 % (108 of 113) |
| `answers_refused` | the report does not tell, and the answer says so | 93.8 % (60 of 64) |
| `answers_made` | the model's reply could be used | 100 % |
| `plan_made` | the same for plans | 100 % (31) |
| `plan_problems_named` | findings of severity "problem" that are in the plan | 95.8 % |
| `claims_in_report` | plans whose first reply claimed nothing outside the report | 90.3 % (28 of 31) |
| `suggestions_made` | the same as `plan_made` for suggestions | 100 % (10) |
| `suggestions_on_topic` | the new title shares a word with the page's title, heading or first words | 94.7 % |
| `suggestions_nothing_to_check` | no name or number that is not on the page | 52.6 % |

The prompts were improved while looking at results, the last wording on every other website. On the 16 websites that did not
take part in that last choice, 55 of 59 answers were right and 32 of 32 questions were refused.

| Those 16 websites | Before (`guide/v1`) | Now (`guide/v2`) |
|---|---:|---:|
| Plans made | 2 of 16 | 16 of 16 |
| Answers right | 34 of 59 | 55 of 59 |
| Questions refused that the report cannot answer | 17 of 32 | 32 of 32 |

What went wrong in the pilots, and why answers are no longer written by the model:

- It invented names for its sources (`customers.not_found.hours`), so right answers were refused.
- It misread nested lists and numbers without units. It now gets the facts in sentences, one for each thing.
- It turned a finding into its opposite ("Yes, a Content-Security-Policy is set"). No check of words finds that.
- With "something else" among the choices it refused every fifth question the report answers. Now it names the closest section, and
  a second, short question decides whether that section fits.

The price: an answer no longer explains in free words. "Why is this a problem?" gets what was found and what to do; the reasons are in the
plan.

Ollama 0.40 keeps finished prompts in memory: during a recording its model process grew to 11 GB on a 16 GB Mac. Start it with
`LLAMA_ARG_CACHE_RAM=0 ollama serve` for a recording; it then stays at 3 GB and takes about 10 minutes.

## Claims outside the report

`features/claims.py` finds in a plan, without a second model: numbers (digits and words), addresses, subjects (sitemap, certificate,
redirects, ...) and names that the report does not have. In the recording it caught the same false sentence in 3 of 31 plans
("Visitors may be redirected to a different website"). It cannot find a wrong statement made only of words the report also uses.

## Search by meaning

`make search-eval` ([results](benchmarks/p1-4-search-eval.json)): 103 passages of 44 sources, 68 queries with a known answer, 40 about something
else. The cut-off is the highest that keeps the right passage for 97 % of every other query; it was then judged on the rest.

| | Queries that chose it | Other queries |
|---|---:|---:|
| Right passage kept | 97.1 % | 94.1 % |
| Unrelated query without any result | 80 % | 60 % |
| Wrong results removed | 94.0 % | 92.1 % |

The two groups overlap, so no cut-off separates them completely: about 1 in 17 right passages is lost, and 4 of 10 unrelated queries still show
something. The value belongs to the model: `MIN_SCORES` in `features/embeddings.py`; a unit test compares it with the measurement.

## Not done

- Only the local model was measured, on English websites made up by us. Real websites are messier; expect lower scores.
- "What is my telephone number?" gets "Yes, customers can find a telephone number": reports do not store the number.
- On the live site since 2026-12-31 ([update](p1-live-update.md)).

## Tests

| Where | What |
|---|---|
| Intelligence worker unit | the gate itself: a worse recording fails, a drop of up to 5 points passes, a changed prompt is stale; claims; facts in sentences; steps left out; every error code has a plain text |
| Go unit, e2e | the embed reply without a cut-off; the store leaves out passages below one (`phase 9.2`) |
| Dashboard | plain error texts; the technical reason for administrators only |

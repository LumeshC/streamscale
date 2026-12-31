# P1-3: product shell

From the audit of 2026-12-18 (P-1, §3.6): somebody who signed up found an extraction tool with a list of websites, no
explanation of what to do next, account functions spread over three places, and a page of invented events. Decision
(2026-12-19): the demo is for development only.

## What changed

| | |
|---|---|
| Start page | Signed out, `/` says what StreamScale does, next to the sign-in form; *Get started* only where sign-up is open. Other addresses show only the form |
| Navigation | Websites, Data extraction (jobs, search), Account; admins also Operations |
| Websites | The list names the next setup step of each website; an account without websites gets the first steps and the form |
| Website | Overview, Report, Reliability, Visitors, Settings. Adding a website leads to its overview |
| Setup steps | Add, first report, count visitors, verify, watch for outages. Worked out from the website itself, nothing is stored; without a collector the visitor step is left out (`counts_visitors` in `GET /v1/sites`); *Hide* is remembered in the browser |
| Overview | What to fix first: the first three steps of the AI guide's plan if there is one, otherwise the three most serious findings. Then report, reachability over 7 days, visitors over 7 days |
| Settings | Verification, name, business line, deletion (before: on the report page) |
| Account | Email, password, sign-ins, API keys, deletion |
| Sign-ins | `GET /v1/auth/sessions` lists them, `DELETE /v1/auth/sessions` ends all others. Only for a session, not for an API key |

There is no health score: any formula would be invented. The overview shows counts of problems and warnings instead.

Old addresses still work: `/keys` opens Account at the API keys, `/websites/<id>?report=<id>` opens the report.

## Demo analytics

| Where | Now |
|---|---|
| Dashboard | Only in the development server. `npm run build` fails if the page is in the build |
| API | `/v1/demo/*` (until [P2-2](p2-2-migrations-demo.md): `/metrics/*`, `/anomalies`, `/errors`) answers 404 unless `DEMO_ANALYTICS=true` |
| Compose | The event generator is in the profile `demo`; `make demo` starts it with the routes on, `make demo-stop` ends both |
| Chart | `demoAnalytics: false`; a production render with `true` is refused. On in `values-local.yaml` |
| Prometheus | Finds the generator by DNS, so there is no alert where it does not run |

An event generator that already runs keeps running when a stack is updated, because Compose does not stop services of a
profile that is off. `make demo-stop` removes it.

## Checked on the local cluster

The k3s smoke test passed on 2026-12-23 with images built from this code. `local.sh deploy` (and `up`) now restarts
the workloads whose local image was rebuilt: the tag stays the same, so their pods used to keep the old image.

## Not done

- **The usability test**: five people without technical knowledge go from *add website* to *first report* to *the line of
  code* without help. This is the acceptance test of P1-3 and needs people. The [script](guides/usability-test.md) is ready.
- Browser tests of these pages and focus handling came with [P1-5](p1-5-browser-tests.md), tables that fit on phones with
  [P2-4](p2-4-phone-tables.md).
- On the live stack since 2026-12-31 ([update](p1-live-update.md)).

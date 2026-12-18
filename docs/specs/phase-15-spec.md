# Phase 15 — A website's guide: specification

Status: **plan approved 2026-12-17; 15.1 done ([result](../phase-15.md)), 15.2 done, 15.3 done 2026-12-18**
Implementer: Claude Code, milestone by milestone (15.1 → 15.3), each reviewed before the next.
Needs: the reports of [Phase 13](phase-13-spec.md).

**Goal:** the owner of a website learns more about it (how fast it is for visitors, what customers do not find),
sees whether it stays reachable, and gets plain advice on what to do first.

## 0. Decisions

| # | Question | Decision | Consequence |
|---|---|---|---|
| A1 | Which AI model? | **The free local one** (Ollama, as in Phase 9) | No cost and no data leaves the machine. Small model: it may only choose, order and explain (A2). |
| A2 | What may the model do? | **Choose, order and explain. Repair steps, numbers and severities come from StreamScale** | Every piece of advice links to a finding. A wrong answer of the model cannot invent a fault or a number. |
| A3 | How are outages announced? | **In the dashboard only** | No e-mail yet; that needs a mail provider. |
| A4 | Who gets advice, and when? | **The website's owner, on request** | No hidden AI runs. |
| A5 | How many pages are measured in a browser? | **3 per report: the start page and the pages most pages link to** | A report takes about a minute longer. `SITE_REPORT_MEASURED_PAGES`, 0 switches it off. |
| A6 | How does a browser load a page if StreamScale allows two connections per website? | **A second entrance to the egress proxy with the limits of one browser**, used only for measurements, one at a time | The same address checks apply. Without it, waiting for our own limit would be reported as a slow website. |

## 1. Milestones

### 15.1 More information about the website

**Load time.** After the last page was read, up to 3 pages are opened in Chromium, as a phone and as a desktop
computer, each with an empty cache and a simulated connection:

| | Phone | Desktop |
|---|---|---|
| Screen | 412 × 823 | 1350 × 940 |
| Connection | 150 ms, 1.6 Mbit/s down, 0.75 up | 40 ms, 10 Mbit/s |

Recorded: time to the first byte, first and largest content visible (FCP, LCP), end of loading, layout shift (CLS),
transferred bytes by type, the largest files, failed files, script errors, page wider than the phone's screen.
It is **one simulated measurement**, not what real visitors experienced, and is shown as such. A page that could not be
measured is listed with the reason; it never fails a report.

**What customers look for.** From the HTML of the pages that were read: telephone, e-mail, contact form, address, map,
opening hours, prices, and links to contact, about, privacy policy, terms and legal notice; social profiles; kinds of structured data.

- Only *whether* something is there and on which page is stored, never the number or address itself.
- Three answers: found, **not found on the pages read**, unknown. Unknown applies to what is recognised by words if the website is in a
  language StreamScale has no words for (it has English, German, French, Spanish, Italian, Portuguese, Dutch and Polish).

**Search results and sharing.** How the start page appears in search results (title, description) and when somebody shares it.

**New checks.** The limits are Google's (LCP 2.5 s, CLS 0.1) or named as ours.

| Check | Severity | Found when |
|---|---|---|
| `phone_slow`, `desktop_slow` | warning | largest content visible after more than 2.5 s |
| `layout_shift` | warning | CLS above 0.1 on either device |
| `page_heavy` | warning | more than 5 MB transferred (ours) |
| `files_missing` | warning | files of the website itself answer 404, 410 or 5xx |
| `script_errors` | info | scripts stop with an error |
| `phone_overflow` | warning | the page is wider than the phone's screen |
| `contact_missing` | warning | no telephone, e-mail, form or contact page on any page read |
| `privacy_missing` | warning | no link to a privacy policy on any page read |
| `text_thin` | info | fewer than 50 words (ours) |
| `share_image_missing` | info | no image declared for shared links |

Not checked means not checked: a comparison with an older report that did not look at these things says
"checked for the first time", never "new".

### 15.2 Reliability

Plain words: StreamScale opens the start page every 5 minutes, remembers the result, and sums it up every week.

| # | Question | Decision | Consequence |
|---|---|---|---|
| B1 | Which websites are watched? | **Only those whose owner switches it on** (per website, off by default) | No website gets 288 requests a day because somebody once made a report of it. |
| B2 | Who checks, and how? | **The API process, through the egress proxy's entrance for visits** | One ordinary request per check, with certificate check, up to 5 redirects. Address checks as everywhere. No extraction job, no AI. `robots.txt` is for crawlers and is not asked: the owner ordered exactly this one page. |
| B3 | When is a website down? | **A failed check is repeated after 20 s; only two failures count** | Short hiccups are no outage. |
| B4 | What is neither up nor down? | **"Cannot tell"**: the website refuses StreamScale (401, 403, 407, 429), the certificate's issuer is unknown, StreamScale's own limits or connection | Never counted as outage nor as uptime. If a check fails at the network, reference addresses are asked; if none answers, StreamScale itself is offline. |
| B5 | What about times without checks (computer asleep, StreamScale stopped)? | **Gaps, shown as "not checked"** | An outage is not extended over a gap of more than three checks: its end is then unknown and shown as such. |
| B6 | What is the weekly report? | **An ordinary website report, started every Monday between 3 and 5 in the website's time zone, plus a summary of the week before** | Better and worse are judged by fixed limits (below). It uses the page limit of the last report. |
| B7 | How long is it kept? | **Checks 35 days, outages and weekly summaries 13 months** | |

A check is *up* if the last address answers below 400, *down* for 404, 410, 5xx and other errors, no answer within 20 s, an unknown
host, a refused connection, an endless redirect, or an expired or wrong certificate.

**Shown:** state now, share of successful checks over 24 hours, 7 and 30 days (up / (up + down), with the number of checks made and possible),
median answer time, a strip over time, outages with begin, duration and cause, the certificate's end. The list of websites shows the state too.

**The week:** uptime (better or worse from 0.1 percentage points), median answer time (20 % and 100 ms), time until the start page's main
content is visible on a phone (20 % and 500 ms), new and resolved findings. The limits are StreamScale's own.

### 15.3 AI guide

A short list of what to do first, why it matters to customers and how, each linked to its finding; suggestions for titles and descriptions;
questions about the own website, answered from its report.

| # | Question | Decision (2026-12-18) | Consequence |
|---|---|---|---|
| C1 | What may answers to the owner's questions use? | **The report only**: its findings and numbers | Every answer names the findings or facts it rests on; otherwise it says "the report does not say". Page text is not given to the model. |
| C2 | How free are suggested titles and descriptions? | **Free wording** | Only the length is enforced (title 10 to 60, description 70 to 160 characters). Names and numbers that are on none of the facts StreamScale has of the page are marked "check this"; the owner decides. |
| C3 | Language | **English** | Like the dashboard. |
| C4 | Business | **An optional line per website** ("bakery in Leeds, orders by phone"), at most 120 characters | Stored with the website, deleted with it. Without it the advice is general. |

**Three kinds of guidance, each made on request (A4), for one ended report:**

| Kind | The model | StreamScale |
|---|---|---|
| `plan` — what to do first | chooses up to 5 findings, orders them, and writes for each why it matters to customers (one or two sentences) | gives the findings; writes the repair steps (`how`), severities, counts and example pages; rejects a choice that names an unknown finding, puts a warning before a problem, or uses a number that is not in the report |
| `suggestions` — titles and descriptions | writes a title and a description for up to 5 pages whose title or description is missing, too long or used twice | picks the pages, checks the lengths, marks words to check |
| `answer` — a question of the owner (at most 300 characters) | answers from the report's facts, naming them, or says it cannot | rejects an answer that names nothing, names something unknown or uses a number that is not in the report |

- **Queue:** the API stores a run in `site_guide_runs` with everything the model may see (`input`): website name, business line,
  the report's findings by check with counts and up to 3 example addresses, its summary numbers (pages, speed, customers, sharing), and for
  suggestions the pages' title, description, main heading and first 300 characters of text (recorded by the worker from 15.3 on).
  The intelligence worker claims runs like its `ai_runs` (lease, retries, daily token limit, rate limit, usage per day).
- **One plan and one set of suggestions per report and business line;** asking again returns it, a failed one is made again.
  Questions: one at a time per report, at most 30 per user per UTC day (`SITE_GUIDE_QUESTIONS_PER_DAY`). Plans and suggestions: at most 20
  made per user per UTC day (`SITE_GUIDE_RUNS_PER_DAY`, added with the review of 2026-12-18); one already made is returned without counting.
- **Validation:** every reply is checked against a schema and the rules above; one repair request, then the run fails with
  `invalid_model_output`. Nothing unchecked is stored. Website text is untrusted: it is wrapped in tags and the dashboard shows all model
  text as plain text.
- **Kept and deleted** with the report (and the website, the account).
- **Without the AI service** runs stay queued; the dashboard says the AI service is not answering after a minute. Reports are unaffected.
- **Not:** advice nobody asked for, page text in prompts for questions, other languages, changes to the website.

## 2. Tests that must pass

- 15.1: a fixture website with every new fault, one without any; a page that cannot be measured does not fail the report;
  a cancelled report stops measuring; the measuring browser cannot reach private addresses; page phone numbers and e-mail addresses are
  not in the database; an old report compares without false "new" findings.
- 15.2: a website that goes down and comes back gives one outage with the right times; one failure alone gives none; a refusal, a gap or
  StreamScale's own lost connection is never an outage; two API processes check once; nobody sees or switches another user's checks; a check
  cannot reach private addresses, also after a redirect; the weekly report is made once per week, also after a restart, and names what got better and worse.
- 15.3: a plan names only findings of its report, problems first, with StreamScale's repair steps; an invented finding or number is
  rejected; suggestions keep the lengths and mark words to check; a question gets an answer naming its facts or "the report does not say";
  nobody sees or asks about another user's report; the question limit; runs survive a worker restart; deleting the report deletes its guidance;
  model text is shown as text.

## 3. Not in Phase 15

E-mail or SMS alerts, paid AI models, changes to the website itself, rankings in search engines, promises about revenue.

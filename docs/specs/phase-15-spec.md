# Phase 15 — A website's guide: specification

Status: **plan approved 2026-12-17; 15.1 done ([result](../phase-15.md)), 15.2 and 15.3 not started**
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

A check every 5 minutes: reachable, response time, certificate. Share of successful checks over 24 hours, 7 and 30 days, list of outages,
times without checks shown as gaps and never as outages. A weekly report by itself, with what got better or worse.

### 15.3 AI guide

A short list of what to do first, why it matters to customers and how, each linked to its finding; suggestions for titles and descriptions;
questions about the own website, answered from its report.

## 2. Tests that must pass

- 15.1: a fixture website with every new fault, one without any; a page that cannot be measured does not fail the report;
  a cancelled report stops measuring; the measuring browser cannot reach private addresses; page phone numbers and e-mail addresses are
  not in the database; an old report compares without false "new" findings.
- 15.2 and 15.3: specified in detail when they start.

## 3. Not in Phase 15

E-mail or SMS alerts, paid AI models, changes to the website itself, rankings in search engines, promises about revenue.

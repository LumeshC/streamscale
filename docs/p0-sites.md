# P0-2: websites are verified by their owners

From the audit of 2026-12-18 (finding S-2): anyone could add any website, have up to 500 of its pages read in every
report, and have it checked every 5 minutes. A checkbox ("I own this website or may have it scanned") was the only
safeguard. With open sign-up (P0-1) that is not enough. Decisions: **unverified websites get one report of at most 25
pages and no regular checks; websites added before get 14 days, with a notice.**

## How a website is verified

Each account gets its own code per website (32 hexadecimal digits, public). One of three ways is enough:

| Way | Where | What |
|---|---|---|
| DNS | a TXT record on the website's host without `www.` | `streamscale-verify=<code>` |
| Meta tag | the `<head>` of the start page | `<meta name="streamscale-verify" content="<code>">` |
| File | `/.well-known/streamscale-verify.txt` next to the start page | the code (or `streamscale-verify=<code>`) |

`POST /v1/sites/{id}/verify` (the dashboard's **Check now**) tries all three at once and answers with the website and what
each way found. Rules:

- Pages and files are fetched through the egress proxy, like the regular checks (`EGRESS_VISIT_PROXY_URL`), so the
  address rules and per-website limits apply. Without the proxy only DNS works.
- An answer counts only if it comes from the website's own host (`www.` aside). A redirect to another website proves
  nothing (`other_host`).
- A meta tag counts only in the `<head>`: visitors can sometimes put text into the body (reviews, comments).
- A code of another account does not count (`wrong_value`), nor an empty or short one.
- While unverified, a check counts as a submission for the rate limit. A verified website stays verified; there are no
  further checks, so the code may be removed.

## What a website may do

| State (`verification.status`) | Reports | Regular checks and weekly reports |
|---|---|---|
| `verified` (or `method: operator`) | up to `SITE_REPORT_MAX_PAGES` | yes |
| `grace`: added before P0-2, until `grace_until` | up to `SITE_REPORT_MAX_PAGES` | yes |
| `pending` | one report of at most 25 pages; more answer `403 site_unverified` | no (`403 site_unverified`) |

- Admins and service keys are trusted operators: their websites count as verified (`method: operator`).
- The one report is used when it starts, also if it is cancelled. Reports before P0-2 don't count.
- When the 14 days end without a verification, every API process switches the website's regular checks off within a
  minute (`setMonitoring` as if the owner did it: the outage and watch periods close). Weekly reports stop with them.
- Visitor statistics (Phase 14) are unchanged: they need a line on the website, which already shows control of it.

## Storage

Migration `0024_site_verification`: table `site_verifications` with one row per **owner and host**, not per website row.
So removing a website and adding it again keeps its code, its verification and its used report. The rows go with the
account. Existing websites get a row with `grace_until = now() + 14 days`; those of admins and service keys get
`method = operator`.

The metric `streamscale_site_verifications_total{result="verified|not_found"}` counts the checks.

## Dashboard

- The website page shows a card with the three ways, **Copy** buttons and **Check now**. It shows what each way found in
  plain words. During the 14 days the card warns until when. It disappears once the website is verified.
- **Pages to read** is limited to 25 for an unverified website. After its one report, **Start report** is disabled with
  an explanation.
- **Reliability** offers **Check regularly** only for verified websites, with a link to the card.
- The list of websites marks *Not verified* and *Verify by <date>*.

## Tests

| Test | Covers |
|---|---|
| `analytics-api/internal/sites/verify_test.go` | the three ways: found, missing, someone else's code, meta tag in the body, redirect to another host, DNS failure, host with port, no code |
| `analytics-api/e2e/p0_sites_test.go` | against PostgreSQL with all migrations: 14 days for websites added before, operators; 25 pages and one report; no checks; removing and adding again; another account's code; verification; checks stop after the 14 days, not for admins; account deletion |
| `dashboard/src/pages/p0sites.test.tsx` | the card, the results, the limits on the report form, the 14-day notice, the list label, the reliability page |
| Earlier e2e tests of websites | mark their websites verified in the database, since they test reports and checks |

## Not covered

- The extraction API (`POST /v1/extractions`) still reads any public address a user submits (100 per job, rate-limited).
  It reads single pages, not whole websites, and is outside this item.
- Verification is not repeated: a website that changes hands stays verified for its old owner.
- No email when the 14 days are about to end: the notice is in the dashboard only.

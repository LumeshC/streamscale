# P1-5: browser and accessibility tests

From the audit of 2026-12-18: no test opened the dashboard in a browser, nothing checked its accessibility, and a screen
reader was not told that the page had changed.

## What changed for people

| | |
|---|---|
| Page titles | Every page has one main heading (h1), and the browser tab names the page: "Report · Harbour museum · StreamScale" |
| Focus | After a page change, also with Back and Forward, the focus is on the new page's title. A filter or period keeps its focus, and nobody who is typing is interrupted |
| Skip link | The first Tab on a page offers "Skip to content" |
| Colors | Links and main buttons are a darker blue, because the old one had too little contrast (3.6 to 4.4 : 1; 4.5 : 1 is needed). Charts keep their colors |
| Tables | One that scrolls can be reached with Tab and scrolled with the arrow keys |
| Reliability | Another period no longer replaces the page with a loading box |
| Questions | After "Delete …?" or "Revoke …?" the focus goes back to the button that asked |
| Screen readers | Error lists are read as lists; switches such as Single URL / Batch are announced as what they are |

## The journeys

`make test-browser` starts the built images of the whole product (dashboard with its nginx and security headers, API,
workers, collector, processor, PostgreSQL, Kafka) with made-up websites and a mail catcher, and walks through it with
Chromium. The AI is the deterministic stand-in of the other end-to-end tests, not a model.

| # | Journey | File in `dashboard/e2e` |
|---|---|---|
| 1 | Sign up, confirm the address, sign in and out | `account.spec.ts` |
| 2 | Choose a new password after forgetting it | |
| 3 | Change the password, make and revoke an API key, delete the account | |
| 4 | Add a website and see the setup steps | `report.spec.ts` |
| 5 | Make the first report and read what to fix | |
| 6 | Ask the guide for a plan and a question | |
| 7 | Show that the website is yours | `website.spec.ts` |
| 8 | Have the website checked regularly | |
| 9 | Count a visitor | |
| 10 | Rename the website and delete it | |
| 11 | Extract a page and find it again by words and by meaning | `extraction.spec.ts` |
| 12 | An administrator replays a message that failed | |

The audit asked for "the 12 journeys" without naming them; these cover every page. `navigation.spec.ts` adds the keyboard:
skip link, titles, Back and Forward.

On the way, `accessible()` checks each page with [axe](https://github.com/dequelabs/axe-core) against WCAG 2.0 to 2.2, levels
A and AA, and axe's best practices, three times: light, dark, and 375 px wide. At 375 px, no table or page may scroll
sideways either ([P2-4](p2-4-phone-tables.md)). **Any** finding fails the test, not only a
serious one. An error in the page's own code fails it too, and nothing is retried.

CI runs the journeys on every pull request (`End to end (test-browser)`). After a failure, `.scans/browser-results.tgz` (in CI
the artifact `browser-results`) has screenshots and a trace:

```bash
npx playwright show-trace <folder>/trace.zip
```

## Limits

- axe finds only a part of all accessibility problems. That the pages make sense with a screen reader needs a person.
- One browser (Chromium). Firefox and Safari are not tested.
- The demo analytics page is not covered: it exists only in the development server.

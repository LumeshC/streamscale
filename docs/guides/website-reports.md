# Website reports: user guide

Enter the address of a website and StreamScale reads its pages and lists what is broken, missing or slow.
The website itself needs no change. Background: [phase-13](../phase-13.md).

## Make a report

1. Sign in and open **Websites**.
2. Enter the address, confirm that you own the website or may have it scanned, and choose **Add website**.
3. Set **Pages to read** (100 unless you change it, 500 at most) and choose **Start report**.

The report runs in the background; you can leave the page. It ends by itself, at the latest after one hour.
**Cancel report** keeps what was read until then. Each website has one running report at a time, each user three.

## Read the result

Start at **Overview**. The label at the top right tells how much of the website the report saw:

| Label | Meaning |
|---|---|
| Complete | every page that could be found was looked at |
| Page limit reached, Time limit reached | only part of the website was read; the pages nearest to the start page come first |
| Cancelled | only what was read before you stopped it |
| Start page failed | nothing was checked. The website may be down, or it may block automated visitors |

Then go through **Findings**, problems first. Open a line to see the affected pages; for a broken page you also see
which pages link to it, which is where to repair the link.

| Severity | Meaning |
|---|---|
| Problem | affects visitors now |
| Warning | should be fixed |
| Note | worth knowing; often intended |

What each check means: [list of checks](../phase-13.md#checks-132).

**Pages** lists every address with its state, response time and size. The **Export** buttons save the
findings or pages as a table (CSV) or everything as JSON.

## See what changed

Fix something, start another report, and look at **Changes**:

| Line | Meaning |
|---|---|
| New | was not there when the previous report checked the same place |
| Resolved | was checked again and is fixed, or the page is gone |
| Checked for the first time | the previous report had not looked there, so it may be an old fault |
| Not checked again | this report did not look there, so it may still exist |

For a clear comparison use the same number of pages both times. The last 10 reports are kept; pick an earlier one
under **Report**.

## What a report does not tell you

- **Load time in a browser.** The response time is one request per page from the StreamScale server. Images and
  scripts are not loaded.
- **Full accessibility or security.** These are basic checks, not an audit.
- **Visitor numbers.** They cannot be seen from outside a website.
- **Links to other websites.** They are counted, not checked.
- **Pages behind a sign-in**, and pages nothing links to and no sitemap lists.

## Common questions

**Pages are missing.** Only linked pages and those in a sitemap can be found. Pages that `robots.txt` forbids are listed
but not read. Subdomains such as `blog.example.com` are separate websites.

**"Page could not be read and was not checked".** The page refused the request, or did not answer in time. That does
not mean that it is broken for visitors. If it is your website, allow the StreamScale bot.

**A notice about endless addresses.** The website creates addresses without end, for example a calendar. Only some are followed.

**It takes long.** StreamScale sends a website few requests at a time so as not to burden it
([measured times](../benchmarks/phase-13-reports.md)). A `Crawl-delay` in `robots.txt` makes it slower still.

## For operators

Limits, settings and upgrading: [phase-13](../phase-13.md). If reports stop moving, see
[the runbook](../phase-11.md#sitereportsfailing).

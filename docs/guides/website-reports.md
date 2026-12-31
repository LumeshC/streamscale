# Website reports: user guide

Enter the address of a website and StreamScale reads its pages and lists what is broken, missing or slow.
The website itself needs no change. Background: [phase-13](../phase-13.md).

## Make a report

1. Sign in and open **Websites**.
2. Enter the address, confirm that you own the website or may have it scanned, and choose **Add website**.
3. The overview of the website shows what is left to set up. Choose **Start the report**.
4. **Verify that it is your website** (below). Until then you can run one report of up to 25 pages.

Later reports start under **Report**: set **Pages to read** (100 unless you change it, 500 at most) and choose
**Start report**. The overview always shows what to fix first.

### Verify that it is your website

StreamScale reads whole websites and watches them only for their owners. **Settings** of the website shows a code and three ways
to put it on the website; one is enough:

- **DNS record:** a TXT record on the domain with the value `streamscale-verify=<code>`. It can take up to an hour to be seen.
- **Meta tag:** `<meta name="streamscale-verify" content="<code>">` inside the `<head>` of the start page.
- **File:** `/.well-known/streamscale-verify.txt` next to the start page, containing only the code.

Then choose **Check now**. StreamScale says what it found for each way. A verified website stays verified; you can
remove the code afterwards. Websites added before verification existed keep everything for 14 days; their page shows
until when. After that, regular checks stop until the website is verified.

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

What each check means: [list of checks](../phase-13.md#checks-132), [load time and customers](../phase-15.md#new-checks).

**Load time** shows how long the start page and the most linked pages take until their main content is visible, on a phone with a slow
mobile connection and on a computer. Up to 2.5 seconds is good, more than 4 is slow. Open *Largest files* to see what to
make smaller first; it is often an image.

**What customers look for** lists contact details, opening hours, prices, the privacy policy and more. Not every website needs all of it.
"Not found" means not on the pages that were read, or only in an image.

**How the website appears** shows roughly what people see in search results and when somebody shares a link to the start page.

**Pages** lists every address with its state, response time and size. The **Export** buttons save the
findings or pages as a table (CSV) or everything as JSON.

## Ask the guide

Under the overview of an ended report, the **Guide** card helps you decide what to do. It uses a free AI model that runs on the StreamScale
computer; nothing is sent elsewhere, and it does nothing until you ask.

- **Your business, in one line** (optional), for example "bakery in Leeds, orders by phone". The guide then says why a fault matters to
  your customers.
- **Make a plan** lists up to five findings to fix first, the most serious first. "Why it matters" is written by the AI; "How to fix it" is
  StreamScale's own text.
- **Suggest titles and descriptions** for pages whose title or description is missing, too long or used twice. Words the AI used that are
  nowhere on the page are marked: check them before you copy a suggestion.
- **Ask about this report**, for example "why is my start page slow on phones?". Answers come only from the report and say what they are
  based on; if the report does not tell, the answer says so. 30 questions a day.

The AI can be wrong in its wording. Answers to questions are StreamScale's own sentences: the AI only picks what your question is about,
so it can pick the wrong part or say "The report does not say" too often, but it cannot change what the report says. A plan that names
a fault, number, address or subject the report does not contain is refused.
If the AI part of StreamScale is not running, the card says after a minute that it has not started yet.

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

If you switch on regular checks, a report is made every Monday by itself: [reliability](website-reliability.md).

## What a report does not tell you

- **What your visitors experienced.** The load time is one simulated visit per device; real connections and phones differ.
- **Legal advice.** A missing privacy policy or legal notice is pointed out; what your business needs depends on your country.
- **Full accessibility or security.** These are basic checks, not an audit.
- **Visitor numbers.** They cannot be seen from outside a website.
- **Links to other websites.** They are counted, not checked.
- **Pages behind a sign-in**, and pages nothing links to and no sitemap lists.

## Common questions

**Pages are missing.** Only linked pages and those in a sitemap can be found. Pages that `robots.txt` forbids are listed
but not read. Subdomains such as `blog.example.com` are separate websites.

**"Page could not be read and was not checked".** The page refused the request, or did not answer in time. That does
not mean that it is broken for visitors. If it is your website, allow the StreamScale bot.

**"Browsers warn visitors: the certificate is not valid".** The certificate has expired or belongs to another address. Ask your web host to renew or
correct it; until then most visitors will turn back.

**A notice about endless addresses.** The website creates addresses without end, for example a calendar. Only some are followed.

**It takes long.** StreamScale sends a website few requests at a time so as not to burden it
([measured times](../benchmarks/phase-13-reports.md)). A `Crawl-delay` in `robots.txt` makes it slower still. At the end, measuring the load time takes up to a few minutes.

## For operators

Limits, settings and upgrading: [phase-13](../phase-13.md) and [phase-15](../phase-15.md). If reports stop moving, see
[the runbook](../phase-11.md#sitereportsfailing).

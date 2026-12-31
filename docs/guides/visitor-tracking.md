# Visitor tracking: guide for website owners

What to do to count the visitors of your website, what StreamScale stores about them, and what you have to tell them.
Background: [phase-14](../phase-14.md). **This is not legal advice.** What the law asks of you depends on your country
and your website.

## Connect a website

1. Sign in, open **Websites**, add the website if it is not there yet, and open **Visitors**.
2. Copy the line shown there into the `<head>` of every page.
3. Decide about the cookie (next section).
4. Open the website. *Visitors* shows the first visit within a few seconds.

If the website sends a Content Security Policy, add the address in that line to `script-src` and `connect-src`.

## With or without the cookie

| | Before consent, or without it | After `streamscale.consent(true)` |
|---|---|---|
| Stored in the browser | nothing | one cookie, `_streamscale` |
| Page views, pages, referrers, countries, devices, actions | counted | counted |
| Visitors, returning visitors | not counted | counted |

- Your consent banner calls `streamscale.consent(true)` when somebody agrees, and `streamscale.consent(false)` when they
  withdraw. StreamScale has no banner of its own.
- `data-consent="granted"` in the line sets the cookie at once, for everybody. Use it only if your website needs no consent.
- Browsers that send *Do Not Track* or *Global Privacy Control* are not counted at all.

## What is stored

| Stored for each visit | Example |
|---|---|
| time | 2026-12-16 14:03:21 |
| path of the page, without parameters | `/prices` |
| `utm_source`, `utm_medium`, `utm_campaign` | `newsletter` |
| host of the referring website | `search.example` |
| country, device type, browser family | Germany, phone, Firefox |
| action, if your website reports one | `signed-up` |
| only with consent: a visitor code, and whether the cookie is new | a hash made from the cookie and your website's key |

**Never stored:** the IP address, the full browser description, the cookie's value, other page parameters, the rest of the
referring address, and anything typed on the page.

The IP address reaches the collector, as with every web request. There it is used for three things, in memory: to look up the country in
a local file, to limit the number of requests, and to notice when most visits come from one network. For the last, the shortened
address is remembered for up to an hour. It is not passed on to anybody.

### The cookie

| Name | `_streamscale` |
|---|---|
| Content | a random number |
| Valid for | your host only, 395 days, not renewed |
| Purpose | to count visitors once, and to tell new from returning ones |

It is set by your website, not by a third party. The same person has different visitor codes on two websites, so
StreamScale cannot follow anybody from one to the other.

## How long

| Data | Kept |
|---|---|
| Single visits, with the visitor codes | 7 days, today included |
| Daily totals (numbers only, no visitor codes) | 13 months |
| Copies on the way to the database | about 3 to 4 days; unreadable ones about 6 to 7 days |
| Backups | until they are deleted; normally the last 7 days and 4 weeks |

The operator of your StreamScale can change these periods. Ask which ones apply.

**Deleting.** *Settings* on the *Visitors* page deletes all visits and totals of the website. Deleting the website or your account
deletes them too. Backups made before still contain them.

**One person's data.** After `streamscale.consent(false)` the cookie is gone and the person is not recognised any more; their
earlier visits disappear after the 7 days. StreamScale cannot show or delete the visits of one person,
because it does not know who a visitor code belongs to.

## What to tell your visitors

Your privacy notice usually needs at least these points. Check them against your own law:

- that you count visits with StreamScale, who operates it, and in which country it runs;
- what is stored, for how long, and why (the tables above);
- the cookie, and how to withdraw consent;
- that browsers with *Do Not Track* or *Global Privacy Control* are not counted.

The operator processes these data for you. Many countries ask for a written agreement about that.

**Two things to check on your own website:**

- **Personal data in paths.** Paths are stored as they are. If an address looks like `/users/jane@example.com` or
  `/orders/4711`, it appears in the statistics. Use other addresses, or leave the line out of those pages.
- **Names of actions.** Report `signed-up`, never who signed up.

## How exact the numbers are

- *Visitors* are only those who agreed, so there are more people than that. *Page views* cover everybody who is not excluded.
- Ad blockers hide visits. Known bots are left out; unknown ones are not.
- Safari deletes cookies set by scripts after about 7 days, so its users then count as new.
- For more than 7 days there are visitors per day, not a total: it is no longer known who came on several days.
- **There is a daily limit.** At most 500,000 visits are stored per website and day (UTC); the operator can change that. If more arrive, the *Visitors* page
  says so and the rest of the day is missing.
- **Visits can be forged.** The key in the line is public, and somebody can send made-up visits with a program: pages, referring
  websites, campaigns, actions and visitors alike. Do not base payments, prices or bonuses on these numbers.
- **A notice about one network.** If at least half of an hour's visits, and at least 300, come from one network, the *Visitors* page says so for 7
  days. The reason can be harmless: a test, an office, a school. The visits are counted all the same. Made-up visits from many
  networks at once are not noticed. No notice is therefore no proof that all visits are real.
- **What to do about false visits.** Compare with your own sources, such as orders or the log of your web server. *Settings* can make a new key; the
  old one then stops counting, and you have to change the line on your pages. That stops programs that use the old key, not somebody who
  reads the new one from your page. Single false visits cannot be removed; you can only delete all statistics.
- If StreamScale cannot be reached, your website works as usual. Those visits are missing.

## For operators

- Setup on a public address: [deployment guide](deployment.md#visitor-tracking).
- **Access logs.** StreamScale logs no addresses, but your ingress controller, load balancer or content delivery network may
  log the IP address and browser of every request. Turn that off for the collector's host, or say so in the
  agreement with the website owners.
- After restoring a backup, statistics deleted since that backup are back. Delete them again.
- Every page that shows countries must keep the link to [DB-IP](https://db-ip.com) (CC BY 4.0).

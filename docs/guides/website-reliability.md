# Is my website reachable? User guide

StreamScale can open your start page every 5 minutes, remember when it could not be reached, and tell you every week what got
better or worse. Background: [phase-15](../phase-15.md#reliability-152).

## Switch it on

1. Sign in, open **Websites** and choose your website.
2. Open **Reliability** and choose **Check regularly**. The website must be verified first
   ([how](website-reports.md#verify-that-it-is-your-website)).

The first result appears within a few seconds. Do this only for websites that are yours. **Stop checking** ends it; what was recorded stays.

### An error page that looks fine

Some shops answer "Sorry, out of order" as if it were an ordinary page. To notice that, enter a text that is always on your start page, for example the name of your shop,
under **Text that must be on the start page**. Choose something that does not change; text that only appears through a script is not seen. Leave it empty to switch this off.

## Read the result

| Label | Meaning |
|---|---|
| Reachable | the last check got the page |
| Not reachable | two attempts in a row failed; the reason is next to it |
| Cannot tell | the website answered but refused StreamScale, or StreamScale itself had no connection. Visitors may see it all the same |
| Not checked lately | StreamScale was not running, so nothing is known about this moment |

**Reachable, 24 hours / 7 days / 30 days** is the share of successful checks. 100 % means that no check failed. Below it you see how many checks that rests on;
with many "not made", the number says little. In the strip below, the tall bars are times with a failed check and the empty places are
times without checks. The table button shows the same as numbers.

**Outages** lists when each one was noticed, how long it lasted and why. "At least" means that StreamScale did not run when it ended.

**Security certificate** counts the days until it expires. Most providers renew it by themselves; if it shows "Renew it soon", ask yours.

**Week by week** compares each week with the one before: reachability, answer time, load time on a phone, and new or repaired findings of the
weekly report. Small differences are left out.

## What to do about an outage

| Reason | Ask or check |
|---|---|
| The server reports an error (HTTP 5xx) | your web host or developer; the server's error log has the cause |
| The website did not answer, or the server does not accept connections | your web host: the server is down or overloaded |
| The address does not exist (DNS) | your domain provider: was the domain renewed, were its settings changed? |
| Security certificate expired or for another website | your web host: renew or correct it. Browsers warn visitors until then |
| The page answers, but your text is missing | open your website: is it an error page? If you changed the page yourself, change the text here, too |
| The website refuses StreamScale (HTTP 403 or 429) | no outage. Allow the StreamScale bot in your firewall if you want to be checked |

## What it cannot tell you

- Whether visitors in another country or network could reach the website: all checks come from one place.
- Anything about times when StreamScale was not running.
- Whether the shop or form behind the start page works.
- Nobody is called or written to. Outages are shown here, in the list of websites and on the report.

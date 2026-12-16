"""Visits http://visits.test with a real browser, as people would. Prints what the pages saw as JSON."""

import json

from playwright.sync_api import sync_playwright

CHROME = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
SITE = "http://visits.test"
out = {"errors": [], "cookies": {}}

with sync_playwright() as p:
    browser = p.chromium.launch(args=["--no-sandbox"])

    def person(name, **options):
        ctx = browser.new_context(**{"user_agent": CHROME, **options})
        page = ctx.new_page()
        page.on("pageerror", lambda e: out["errors"].append(f"{name}: {e}"))

        def note(when):
            page.wait_for_timeout(300)
            out["cookies"][f"{name} {when}"] = [
                {k: c[k] for k in ("name", "value", "domain", "sameSite")} for c in ctx.cookies()
            ]

        return page, note

    # A visitor who agrees later, and withdraws at the end.
    page, note = person("agrees")
    page.goto(f"{SITE}/?utm_source=news&utm_medium=email&token=secret", referer="http://search.test/find?q=secret")
    note("before")
    page.evaluate("history.pushState({}, '', '/app/one?token=secret')")
    page.evaluate("history.replaceState({}, '', '/app/one?tab=2')")  # the same page
    page.evaluate("streamscale('signed-up')")
    page.evaluate("streamscale.consent(true); streamscale.consent(true)")
    note("after")
    page.goto(f"{SITE}/about")
    page.evaluate("streamscale.consent(false)")
    note("withdrawn")
    page.goto(f"{SITE}/last")
    page.wait_for_timeout(500)

    page, note = person("granted")
    page.goto(f"{SITE}/granted")
    note("after")

    page, _ = person("no-referrer", user_agent="Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 "
                     "(KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1")
    page.goto(f"{SITE}/no-referrer")
    page.wait_for_timeout(500)

    page, note = person("opted-out", extra_http_headers={"Sec-GPC": "1"})
    page.add_init_script("Object.defineProperty(navigator, 'globalPrivacyControl', {value: true})")
    page.goto(f"{SITE}/private")
    page.evaluate("streamscale.consent(true)")
    note("after")

    page, _ = person("bot", user_agent="Mozilla/5.0 (compatible; Examplebot/1.0)")
    page.goto(f"{SITE}/crawled")
    page.wait_for_timeout(500)

    page, _ = person("unreachable")
    page.goto(f"{SITE}/unreachable")
    page.evaluate("streamscale('lost'); streamscale.consent(true)")
    out["unreachable_heading"] = page.inner_text("h1")

    browser.close()
print(json.dumps(out))

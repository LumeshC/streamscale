// P0-2: verifying a website in the dashboard, and what an unverified one can do.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { Site, SiteVerification } from "../api/sites";
import { reasonText, verificationLabel } from "../components/sites/Verification";
import { type ApiCall, mockApi } from "../test-utils";

const SITE = "11111111-1111-4111-8111-111111111111";
const TOKEN = "0123456789abcdef0123456789abcdef";
const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };

const verification = (v: Partial<SiteVerification>): SiteVerification => ({
  status: "pending", method: null, verified_at: null, grace_until: null, checked_at: null, check_error: null,
  report_pages: 25, free_report_used: false, token: TOKEN, dns_name: "shop.example", dns_value: `streamscale-verify=${TOKEN}`,
  meta_tag: `<meta name="streamscale-verify" content="${TOKEN}">`, file_url: "https://shop.example/.well-known/streamscale-verify.txt",
  file_content: TOKEN, ...v,
});

const site = (v: Partial<SiteVerification>): Site => ({
  site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: "2026-12-18T10:00:00Z",
  latest_report: null, page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "UTC", last_visit_at: null,
  verification: verification(v),
});

function show(path: string, initial: Partial<SiteVerification>, route?: (c: ApiCall) => { status?: number; body?: unknown } | undefined) {
  let now = site(initial);
  const api = mockApi((c) => {
    if (c.path === "/v1/auth/me") return { body: ME };
    const r = route?.(c);
    if (r) {
      if (c.path.endsWith("/verify") && (r.body as { site?: Site })?.site) now = (r.body as { site: Site }).site;
      return r;
    }
    if (c.path === "/v1/sites") return { body: { data: [now] } };
    if (c.path === `/v1/sites/${SITE}`) return { body: now };
    if (c.path === `/v1/sites/${SITE}/reports` || c.path === `/v1/sites/${SITE}/weeks`) return { body: { data: [] } };
    return undefined;
  });
  window.history.pushState(null, "", path);
  render(<App />);
  return api;
}

afterEach(() => vi.unstubAllGlobals());

describe("wording", () => {
  it("explains what each way found", () => {
    expect(reasonText("found")).toBe("Found.");
    expect(reasonText("http_404")).toMatch(/Not there yet/);
    expect(reasonText("http_500")).toBe("The address answers with HTTP 500.");
    expect(reasonText("wrong_value")).toMatch(/different code/);
    expect(reasonText("other_host")).toMatch(/another website/);
    expect(verificationLabel(verification({ status: "verified" }))).toBeNull();
    expect(verificationLabel(undefined)).toBeNull();
    expect(verificationLabel(verification({}))).toBe("Not verified");
    expect(verificationLabel(verification({ status: "grace", grace_until: "2027-01-01T00:00:00Z" }))).toMatch(/^Verify by /);
  });
});

describe("website page", () => {
  it("shows the three ways and checks", async () => {
    const user = userEvent.setup();
    const api = show(`/websites/${SITE}/settings`, {}, (c) =>
      c.path.endsWith("/verify")
        ? {
            body: {
              site: site({ checked_at: "2026-12-18T11:00:00Z", check_error: "dns: missing" }),
              attempts: [
                { method: "dns", found: false, reason: "missing" },
                { method: "meta", found: false, reason: "wrong_value" },
                { method: "file", found: false, reason: "http_404" },
              ],
            },
          }
        : undefined,
    );
    const card = within(await screen.findByRole("region", { name: "Verify that this is your website" }));
    expect(card.getByLabelText("Value of the TXT record")).toHaveTextContent(`streamscale-verify=${TOKEN}`);
    expect(card.getByLabelText("Meta tag for the start page")).toHaveTextContent(`content="${TOKEN}"`);
    expect(card.getByLabelText("Content of the file")).toHaveTextContent(TOKEN);
    expect(card.getByText(/at most 25 pages of it, in one report/)).toBeInTheDocument();
    await user.click(card.getByRole("button", { name: "Check now" }));
    const results = await screen.findByRole("status", { name: "What the check found" });
    expect(results).toHaveTextContent("DNS record: Not there yet.");
    expect(results).toHaveTextContent("Meta tag: Found a different code");
    expect(results).toHaveTextContent("File: Not there yet (the address answers 404).");
    expect(api.calls.filter((c) => c.path.endsWith("/verify")).map((c) => c.method)).toEqual(["POST"]);
  });

  it("follows the limits on the report page and leads to the verification", async () => {
    show(`/websites/${SITE}/report`, {});
    expect(await screen.findByLabelText("Pages to read")).toBeInTheDocument();
    expect(screen.getByLabelText("Pages to read")).toHaveValue(25);
    expect(screen.getByLabelText("Pages to read")).toHaveAttribute("max", "25");
    expect(screen.getByRole("link", { name: "Verify it" })).toHaveAttribute("href", `/websites/${SITE}/settings`);
  });

  it("says so when it is verified", async () => {
    const user = userEvent.setup();
    show(`/websites/${SITE}/settings`, {}, (c) =>
      c.path.endsWith("/verify")
        ? {
            body: {
              site: site({ status: "verified", method: "file", verified_at: "2026-12-18T11:00:00Z", report_pages: 500 }),
              attempts: [
                { method: "dns", found: false, reason: "missing" },
                { method: "meta", found: false, reason: "missing" },
                { method: "file", found: true, reason: "found" },
              ],
            },
          }
        : undefined,
    );
    await user.click(await screen.findByRole("button", { name: "Check now" }));
    expect(await screen.findByText(/Verified by file/)).toBeInTheDocument();
    expect(screen.getByText(/Reports can read up to 500 pages/)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Verify that this is your website" })).toBeNull();
  });

  it("blocks a second report of an unverified website", async () => {
    show(`/websites/${SITE}/report`, { free_report_used: true });
    expect(await screen.findByText(/An unverified website gets one report/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start report" })).toBeDisabled();
  });

  it("warns during the 14 days", async () => {
    show(`/websites/${SITE}/settings`, { status: "grace", grace_until: "2027-01-01T10:00:00Z", report_pages: 500 });
    const card = within(await screen.findByRole("region", { name: "Verify that this is your website" }));
    expect(card.getByText(/added before verification existed/)).toBeInTheDocument();
  });

  it("shows nothing for a verified website", async () => {
    show(`/websites/${SITE}/report`, { status: "verified", method: "dns", report_pages: 500 });
    expect(await screen.findByRole("button", { name: "Start report" })).toBeEnabled();
    expect(screen.queryByRole("region", { name: "Verify that this is your website" })).toBeNull();
  });
});

describe("elsewhere", () => {
  it("labels unverified websites in the list", async () => {
    show("/websites", {});
    expect(await screen.findByText("Not verified")).toBeInTheDocument();
  });

  it("offers regular checks only for verified websites", async () => {
    show(`/websites/${SITE}/reliability`, {}, (c) =>
      c.path.endsWith("/reliability")
        ? {
            body: {
              monitoring: { enabled: false, state: "off", down_since: null, watched_since: null, last_check_at: null, http_status: null,
                error_code: null, response_ms: null, certificate_expires_at: null, next_report_at: null },
              interval_seconds: 300, period: "24h", slots: [], outages: [],
              uptime: Object.fromEntries(["24h", "7d", "30d"].map((k) => [k, { up: 0, down: 0, unknown: 0, possible: 0, response_ms: null }])),
            },
          }
        : undefined,
    );
    expect(await screen.findByText(/Regular checks need a verified website/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Check regularly" })).toBeNull();
    expect(screen.getByRole("link", { name: "Verify it" })).toHaveAttribute("href", `/websites/${SITE}/settings`);
  });
});

import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { Monitoring, Outage, Reliability, Uptime, UptimeSlot, Week } from "../api/sites";
import { changeText, duration, outageLength, reason, slotState, uptimeText } from "../components/sites/reliability";
import { mockApi } from "../test-utils";

const SITE = "11111111-1111-4111-8111-111111111111";
const u = (up: number, down = 0, unknown = 0, possible = up + down + unknown): Uptime => ({ up, down, unknown, possible, response_ms: up ? 240 : null });
const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
const OFF: Monitoring = { enabled: false, state: "off", down_since: null, watched_since: null, last_check_at: null, http_status: null,
  error_code: null, response_ms: null, certificate_expires_at: null, next_report_at: null };
const UP: Monitoring = { ...OFF, enabled: true, state: "up", watched_since: ago(6000), last_check_at: ago(2), http_status: 200, response_ms: 240,
  certificate_expires_at: ago(-60 * 24 * 10 - 30), next_report_at: "2026-12-21T03:10:00Z" };
const DOWN: Monitoring = { ...UP, state: "down", http_status: 503, error_code: "http_503", down_since: ago(30) };
const slot = (i: number, v: Uptime): UptimeSlot => ({ ...v, from: new Date(Date.UTC(2026, 11, 17, i)).toISOString(), to: new Date(Date.UTC(2026, 11, 17, i + 1)).toISOString() });

function show(monitoring: Monitoring, extra: Partial<Reliability> = {}, weeks: Week[] = [], path = `/websites/${SITE}/reliability`) {
  let now = monitoring;
  const api = mockApi((c) => {
    if (c.path === "/v1/auth/me") return { body: { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" } };
    const site = () => ({ site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: ago(9000), latest_report: null,
      page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "UTC", last_visit_at: null, monitoring: now });
    if (c.path === "/v1/sites") return { body: { data: [site()] } };
    if (c.path === `/v1/sites/${SITE}`) {
      if (c.method === "PATCH") now = { ...OFF, enabled: true, state: "starting", watched_since: ago(0) };
      return { body: site() };
    }
    if (c.path.endsWith("/reports")) return { body: { data: [] } };
    if (c.path.endsWith("/weeks")) return { body: { data: weeks } };
    if (c.path.endsWith("/reliability")) {
      return { body: { monitoring: now, interval_seconds: 300, period: "24h", slots: [], outages: [], uptime: { "24h": u(0), "7d": u(0), "30d": u(0) }, ...extra } };
    }
    return undefined;
  });
  window.history.pushState(null, "", path);
  render(<App />);
  return api;
}

describe("wording", () => {
  it("never rounds a failure away and never invents an uptime", () => {
    expect(uptimeText(u(99_999, 1))).toBe("99.99%");
    expect(uptimeText(u(10))).toBe("100%");
    expect(uptimeText(u(0, 0, 5))).toBe("—");
    expect(changeText({ item: "uptime", change: "better", now: 99.999, before: 98 })).toBe("Reachable in 99.99% of the checks, before 98.00%");
  });
  it("tells slots, lengths and reasons apart", () => {
    expect([u(9, 1), u(9, 0, 1), u(0, 0, 1), u(0)].map((v) => slotState(slot(0, v)))).toEqual(["down", "up", "unknown", "none"]);
    expect([20, 300, 5400, 7200, 180_000].map(duration)).toEqual(["less than a minute", "5 min", "1 h 30 min", "2 h", "2 days 2 h"]);
    const o: Outage = { started_at: "2026-12-17T10:00:00Z", last_down_at: "2026-12-17T10:20:00Z", ended_at: "2026-12-17T10:25:00Z", end_known: true, checks: 5, http_status: 503, error_code: "http_503" };
    expect(outageLength(o, false)).toBe("25 min");
    expect(outageLength({ ...o, end_known: false }, false)).toBe("at least 20 min");
    expect(outageLength({ ...o, ended_at: null, end_known: false }, false)).toBe("at least 20 min");
    expect(reason("http_502")).toBe("The server reports an error (HTTP 502)");
    expect(reason("egress_rate_limited")).toMatch(/own limits/);
  });
});

describe("reliability page", () => {
  it("explains the checks and switches them on", async () => {
    const user = userEvent.setup();
    const api = show(OFF);
    expect(await screen.findByText(/opens the start page every 5 minutes/)).toBeInTheDocument();
    expect(screen.getByText("Nothing has been checked yet.")).toBeInTheDocument();
    expect(screen.queryByText("100%")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check regularly" }));
    expect(await screen.findByText("First check running")).toBeInTheDocument();
    expect(api.calls.filter((c) => c.method === "PATCH").map((c) => c.body)).toEqual([{ monitoring: true }]);
    expect(screen.getByRole("button", { name: "Stop checking" })).toBeInTheDocument();
  });

  it("looks for a text of the owner's", async () => {
    const user = userEvent.setup();
    const api = show({ ...DOWN, http_status: 200, error_code: "text_missing" });
    expect(await screen.findByText(/the text you expect is not on it/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    await user.type(screen.getByRole("textbox", { name: /must be on the start page/ }), " Harbour shop ");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(api.calls.filter((c) => c.method === "PATCH").map((c) => c.body)).toEqual([{ expected_text: "Harbour shop" }]);
  });

  it("shows an outage, gaps and the table behind the strip", async () => {
    const user = userEvent.setup();
    show(DOWN, {
      uptime: { "24h": u(20, 4, 0, 36), "7d": u(20, 4, 0, 36), "30d": u(20, 4, 0, 36) },
      slots: [slot(0, u(12)), slot(1, u(0)), slot(2, u(8, 4))],
      outages: [
        { started_at: ago(30), last_down_at: ago(2), ended_at: null, end_known: false, checks: 6, http_status: 503, error_code: "http_503" },
        { started_at: ago(900), last_down_at: ago(840), ended_at: ago(840), end_known: false, checks: 3, http_status: null, error_code: "dns_not_found" },
      ],
    });
    expect(await screen.findByText("Not reachable")).toBeInTheDocument();
    expect(screen.getAllByText("83.33%")).toHaveLength(3);
    expect(screen.getAllByText("24 checks, 12 not made")).toHaveLength(3);
    expect(screen.getByText("10 days")).toBeInTheDocument();
    expect(screen.getByText("Renew it soon")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: /reachable: 1, at least one failed check: 1, not checked: 1/ })).toBeInTheDocument();
    const rows = within(screen.getByRole("table", { name: "Outages" })).getAllByRole("row");
    expect(rows[1]).toHaveTextContent(/Not yet.*30 min so far.*HTTP 503/);
    expect(rows[2]).toHaveTextContent(/Not known: no checks.*at least 1 h.*DNS/);
    await user.click(screen.getByRole("button", { name: "Table" }));
    expect(within(screen.getByRole("table", { name: "Checks over time" })).getAllByRole("row")[2]).toHaveTextContent("Not checked");
  });

  it("does not call a website down while nobody checks", async () => {
    show({ ...UP, state: "not_checked", last_check_at: ago(300) });
    expect(await screen.findByText("Not checked lately")).toBeInTheDocument();
    expect(screen.getByText(/nothing is known about this moment/)).toBeInTheDocument();
  });

  it("sums up the weeks", async () => {
    const digest = { uptime: u(2000, 16), before: u(2016), outages: 2, down_seconds: 4800, changes: [],
      report: { status: "completed", checked_pages: 9, problems: 3, warnings: 5, compared_with: ago(1) } };
    show(UP, {}, [
      { from: "2026-12-14T00:00:00Z", to: "2026-12-21T00:00:00Z", report_id: "r3", digest: null },
      { from: "2026-12-07T00:00:00Z", to: "2026-12-14T00:00:00Z", report_id: "r2", digest: { ...digest,
        changes: [{ item: "uptime", change: "worse", now: 99.2, before: 100 }, { item: "findings", change: "better", now: 1, before: null }] } },
      { from: "2026-11-30T00:00:00Z", to: "2026-12-07T00:00:00Z", report_id: null, digest: { ...digest, before: null, report: null } },
    ]);
    const rows = within(await screen.findByRole("table", { name: "Weekly summaries" })).getAllByRole("row");
    expect(rows[1]).toHaveTextContent("The report is still running.");
    expect(rows[2]).toHaveTextContent(/7 Dec – 13 Dec.*Worse Reachable in 99\.20% of the checks, before 100%.*Better 1 finding resolved.*2, 1 h 20 min/);
    expect(within(rows[2]).getByRole("link")).toHaveAttribute("href", `/websites/${SITE}/report?report=r2`);
    expect(rows[3]).toHaveTextContent("Nothing to compare with yet");
    expect(screen.getByText(/Next report: Monday/)).toBeInTheDocument();
  });

  it("warns in the list and on the report page", async () => {
    show(DOWN, {}, [], "/websites");
    expect(await screen.findByRole("link", { name: "Reliability of Shop: Not reachable" })).toBeInTheDocument();
  });
  it("links from the report page", async () => {
    show(DOWN, {}, [], `/websites/${SITE}/report`);
    expect(await screen.findByRole("link", { name: "See its reliability" })).toBeInTheDocument();
  });
});

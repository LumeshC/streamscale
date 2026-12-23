// P1-3: start page, setup steps, website overview and settings, account.
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { Report, Site } from "../api/sites";
import { deviceName } from "../components/Sessions";
import { nextStep, progress, setupSteps } from "../components/sites/setup";
import { type ApiCall, mockApi } from "../test-utils";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const SITE = "11111111-1111-4111-8111-111111111111";
const R1 = "22222222-2222-4222-8222-222222222222";
const UNAUTH = { status: 401, body: { error: { code: "unauthorized", message: "x" } } };

const OFF: Site["monitoring"] = {
  enabled: false, state: "off", down_since: null, watched_since: null, last_check_at: null, http_status: null, error_code: null,
  response_ms: null, certificate_expires_at: null, next_report_at: null,
};
const verification = (status: "verified" | "grace" | "pending", used = false) =>
  ({ status, method: status === "verified" ? "dns" : null, verified_at: null, grace_until: null, checked_at: null, check_error: null,
    report_pages: status === "pending" ? 25 : 500, free_report_used: used, token: "t", dns_name: "d", dns_value: "v", meta_tag: "m",
    file_url: "f", file_content: "c" }) as NonNullable<Site["verification"]>;

const report = (extra: Partial<Report> = {}): Report => ({
  report_id: R1, site_id: SITE, status: "completed", end_reason: "all_pages_read", host: "shop.example", page_limit: 25, truncated: false,
  pages: { found: 9, read: 7, redirected: 0, external: 0, failed: 0, not_read: 0, waiting: 0, files: 0 },
  created_at: "2026-12-22T10:00:00Z", updated_at: "2026-12-22T10:01:00Z", completed_at: "2026-12-22T10:01:00Z",
  summary: {
    checked_pages: 7, severities: { problem: 5, warning: 2, info: 9 },
    checks: [
      { check: "note", group: "search", severity: "info", title: "Only a note", count: 9 },
      { check: "slow", group: "speed", severity: "warning", title: "Slow page", count: 2 },
      { check: "title", group: "search", severity: "problem", title: "Title missing", count: 1 },
      { check: "broken", group: "links", severity: "problem", title: "Broken link", count: 4 },
      { check: "alt", group: "accessibility", severity: "warning", title: "Image without description", count: 1 },
    ],
    response_ms: null, page_bytes: null, external_links: 0,
  },
  ...extra,
});
const running = report({ status: "running", summary: null, completed_at: null });

const site = (extra: Partial<Site> = {}): Site => ({
  site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: "2026-12-22T09:00:00Z",
  latest_report: null, page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "UTC", last_visit_at: null,
  monitoring: OFF, verification: verification("pending"), ...extra,
});
const complete = site({
  latest_report: report(), last_visit_at: "2026-12-22T11:00:00Z", verification: verification("verified"),
  monitoring: { ...OFF!, enabled: true, state: "up" },
});

function show(path: string, get: () => Site, extra: (c: ApiCall) => { status?: number; body?: unknown } | undefined = () => undefined) {
  const api = mockApi((c) => {
    const r = extra(c);
    if (r) return r;
    if (c.path === "/v1/auth/me") return { body: ME };
    if (c.path === "/v1/sites") return { body: { data: [get()] } };
    if (c.path === `/v1/sites/${SITE}`) return { body: get() };
    if (c.path === `/v1/sites/${SITE}/installation`) return { body: { tracking: true, key: "k", snippet: "<script>", call_snippet: "x", last_visit_at: null } };
    if (c.path.endsWith("/guide")) return { body: { plan: null, suggestions: null, questions: [], questions_left_today: 5 } };
    return undefined;
  });
  window.history.pushState(null, "", path);
  render(<App />);
  return api;
}

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("setup steps", () => {
  const states = (s: Site) => setupSteps(s).map((x) => `${x.id}:${x.state}`);

  it("follow the website", () => {
    expect(states(site())).toEqual(["report:open", "visitors:open", "verify:open", "checks:waiting"]);
    expect(states(site({ latest_report: running }))[0]).toBe("report:working");
    expect(states(site({ latest_report: report() }))[0]).toBe("report:done");
    expect(states(site({ verification: verification("grace") })).slice(2)).toEqual(["verify:open", "checks:open"]);
    expect(states(complete)).toEqual(["report:done", "visitors:done", "verify:done", "checks:done"]);
  });

  it("do not count a report that read nothing, and accept a cancelled one that did", () => {
    expect(states(site({ latest_report: report({ status: "failed", summary: null }) }))[0]).toBe("report:open");
    expect(states(site({ latest_report: report({ status: "cancelled" }) }))[0]).toBe("report:done");
    expect(states(site({ latest_report: report({ status: "cancelled", summary: null }) }))[0]).toBe("report:open");
  });

  it("take switched-off counting as a decision, and older APIs as they are", () => {
    expect(states(site({ tracking: false }))[1]).toBe("visitors:done");
    expect(states(site({ monitoring: undefined, verification: undefined }))).toEqual(["report:open", "visitors:open", "verify:done"]);
  });

  it("name the next one and count adding the website", () => {
    expect(nextStep(setupSteps(site()))?.id).toBe("report");
    expect(nextStep(setupSteps(site({ latest_report: running })))?.id).toBe("visitors");
    expect(nextStep(setupSteps(complete))).toBeNull();
    expect(progress(setupSteps(site()))).toEqual({ done: 1, all: 5 });
    expect(progress(setupSteps(complete))).toEqual({ done: 5, all: 5 });
  });
});

describe("start page", () => {
  const signedOut = (signup: boolean) => (c: ApiCall) =>
    c.path === "/v1/auth/me" ? UNAUTH : c.path === "/v1/auth/options" ? { body: { signup, password_reset: signup } } : undefined;

  it("says what StreamScale does next to the sign-in form", async () => {
    show("/", site, signedOut(true));
    expect(await screen.findByRole("heading", { name: "Find out what to fix on your website" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "Get started" })).toHaveAttribute("href", "/signup");
    expect(screen.getByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.queryByRole("navigation")).toBeNull();
  });

  it("offers no sign-up where there is none, and only the form at other addresses", async () => {
    const { calls } = show("/", site, signedOut(false));
    await waitFor(() => expect(calls.some((c) => c.path === "/v1/auth/options")).toBe(true));
    expect(await screen.findByText(/Ask an administrator if you need one/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Get started" })).toBeNull();
  });

  it("shows only the form at the address of a page", async () => {
    show("/extractions", site, signedOut(true));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Find out what to fix on your website" })).toBeNull();
  });
});

describe("websites", () => {
  it("welcomes an account without websites", async () => {
    show("/", site, (c) => (c.path === "/v1/sites" ? { body: { data: [] } } : undefined));
    expect(await screen.findByRole("region", { name: "Welcome to StreamScale" })).toHaveTextContent("Start the first report.");
    expect(screen.getByRole("form", { name: "Add a website" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Your websites" })).toBeNull();
  });

  it("names the next step of each website", async () => {
    show("/", site);
    const link = await screen.findByRole("link", { name: "Set up Shop: Get the first report" });
    expect(link).toHaveAttribute("href", `/websites/${SITE}`);
    expect(screen.getByText("1 of 5 steps done")).toBeInTheDocument();
  });

  it("says when everything is set up", async () => {
    show("/", () => complete);
    expect(await screen.findByText("complete")).toBeInTheDocument();
  });
});

describe("overview", () => {
  it("leads from the first report to the line of code", async () => {
    const user = userEvent.setup();
    let now = site();
    const { calls } = show(`/websites/${SITE}`, () => now, (c) => {
      if (c.path === `/v1/sites/${SITE}/reports` && c.method === "POST") {
        now = site({ latest_report: running });
        return { status: 202, body: running };
      }
      return undefined;
    });
    const card = within(await screen.findByRole("region", { name: "Finish setting up" }));
    expect(card.getByText("1 of 5 steps done")).toBeInTheDocument();
    await user.click(card.getByRole("button", { name: "Start the report" }));
    expect(await card.findByText(/Reading your pages: 7 so far/)).toBeInTheDocument();
    // Unverified: no more pages than allowed.
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({ page_limit: 25 });
    const line = card.getByRole("link", { name: "Get the line" });
    expect(line).toHaveAttribute("href", `/websites/${SITE}/visitors`);
    expect(line.closest("li")).toHaveAttribute("aria-current", "step");
    expect(card.queryByRole("button", { name: "Switch on" })).toBeNull(); // needs the verification
  });

  it("switches the outage checks on", async () => {
    const user = userEvent.setup();
    let now = site({ verification: verification("verified") });
    const { calls } = show(`/websites/${SITE}`, () => now, (c) => {
      if (c.method === "PATCH") {
        now = { ...now, monitoring: { ...OFF!, enabled: true, state: "starting" } };
        return { body: now };
      }
      return undefined;
    });
    await user.click(await screen.findByRole("button", { name: "Switch on" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Switch on" })).toBeNull());
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ monitoring: true });
  });

  it("leads to the verification when the only free report was used without a result", async () => {
    show(`/websites/${SITE}`, () => site({ latest_report: report({ status: "failed", summary: null }), verification: verification("pending", true) }));
    const card = within(await screen.findByRole("region", { name: "Finish setting up" }));
    expect(card.queryByRole("button", { name: "Try again" })).toBeNull();
    expect(card.getAllByRole("link", { name: "Verify" })[0]).toHaveAttribute("href", `/websites/${SITE}/settings`);
  });

  it("does not ask for the line of code where visitors cannot be counted", async () => {
    show(`/websites/${SITE}`, site, (c) =>
      c.path.endsWith("/installation") ? { body: { tracking: true, key: "k", snippet: null, call_snippet: "x", last_visit_at: null } } : undefined,
    );
    const card = within(await screen.findByRole("region", { name: "Finish setting up" }));
    expect(card.queryByText("Count your visitors")).toBeNull();
    expect(card.getByText("1 of 4 steps done")).toBeInTheDocument();
  });

  it("does not suggest it in the list either, nor on the welcome page", async () => {
    const list = (data: Site[]) => (c: ApiCall) => (c.path === "/v1/sites" ? { body: { data, counts_visitors: false } } : undefined);
    const s = site({ latest_report: report() });
    show("/websites", () => s, list([s]));
    expect(await screen.findByRole("link", { name: /^Set up .*: Show that the website is yours$/ })).toBeInTheDocument();
    expect(screen.getByText("2 of 4 steps done")).toBeInTheDocument();
    cleanup();
    show("/websites", () => s, list([]));
    const welcome = await screen.findByRole("region", { name: "Welcome to StreamScale" });
    expect(welcome).toHaveTextContent("Start the first report.");
    expect(welcome).not.toHaveTextContent("line of code");
  });

  it("hides the steps on request, keeps the limits visible, and brings the steps back", async () => {
    const user = userEvent.setup();
    show(`/websites/${SITE}`, site);
    await user.click(await screen.findByRole("button", { name: "Hide" }));
    expect(screen.queryByRole("region", { name: "Finish setting up" })).toBeNull();
    expect(screen.getByText(/Not verified yet/)).toBeInTheDocument();
    expect(JSON.parse(localStorage.getItem("ss.setup.hidden")!)).toEqual([SITE]);
    await user.click(screen.getByRole("button", { name: "Show the setup steps" }));
    expect(screen.getByRole("region", { name: "Finish setting up" })).toBeInTheDocument();
  });

  it("puts the most serious findings first, without notes", async () => {
    show(`/websites/${SITE}`, () => complete);
    const items = within(await screen.findByRole("region", { name: "What to fix first" })).getAllByRole("listitem");
    expect(items.map((i) => i.querySelector("strong")?.textContent)).toEqual(["Broken link", "Title missing", "Slow page"]);
    expect(items[0]).toHaveTextContent("in 4 places");
    expect(screen.queryByRole("region", { name: "Finish setting up" })).toBeNull();
  });

  it("prefers the plan of the AI guide, as text", async () => {
    const step = (n: number) => ({ check: `c${n}`, title: `Step ${n}`, severity: "warning", count: 1, examples: [], how: "<b>Do it</b>", why: "w" });
    show(`/websites/${SITE}`, () => complete, (c) =>
      c.path.endsWith("/guide")
        ? { body: { plan: { status: "succeeded", output: { steps: [1, 2, 3, 4].map(step), findings_total: 4, business: false } }, suggestions: null, questions: [], questions_left_today: 5 } }
        : undefined,
    );
    const card = await screen.findByRole("region", { name: "What to fix first" });
    expect(card).toHaveTextContent("From the plan of the AI guide");
    expect(within(card).getAllByRole("listitem")).toHaveLength(3);
    expect(within(card).getAllByText("<b>Do it</b>")).toHaveLength(3);
  });

  it("still opens an earlier report from an old link", async () => {
    show(`/websites/${SITE}?report=${R1}`, () => complete, (c) =>
      c.path === `/v1/sites/${SITE}/reports` ? { body: { data: [report()] } } : undefined,
    );
    expect(await screen.findByRole("region", { name: "Findings" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Report" })).toHaveAttribute("aria-current", "page");
  });
});

describe("website settings", () => {
  it("saves only what changed", async () => {
    const user = userEvent.setup();
    let now = complete;
    const { calls } = show(`/websites/${SITE}/settings`, () => now, (c) => {
      if (c.method !== "PATCH") return undefined;
      now = { ...now, ...(c.body as object) };
      return { body: now };
    });
    const name = await screen.findByLabelText("Name");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    await user.clear(name);
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Give the website a name.");
    await user.type(name, "Bakery");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(calls.filter((c) => c.method === "PATCH").map((c) => c.body)).toEqual([{ name: "Bakery" }]);
  });
});

describe("account", () => {
  const row = (current: boolean, user_agent: string) => ({
    current, user_agent, created_at: "2026-12-22T08:00:00Z", last_active_at: current ? null : "2026-12-22T09:00:00Z", expires_at: "2027-01-22T08:00:00Z",
  });

  it("names browsers", () => {
    expect(deviceName("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.1 Safari/605.1.15")).toBe("Safari on Mac");
    expect(deviceName("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/143.0 Safari/537.36 Edg/143.0")).toBe("Edge on Windows");
    expect(deviceName("Mozilla/5.0 (Linux; Android 16) AppleWebKit/537.36 Chrome/143.0 Mobile Safari/537.36")).toBe("Chrome on Android");
    expect(deviceName("curl/8.9")).toBe("Unknown program");
    expect(deviceName("")).toBe("Unknown program");
  });

  it("shows where it is signed in, and signs out elsewhere", async () => {
    const user = userEvent.setup();
    let list = [row(true, "Firefox Windows"), row(false, "iPhone Safari")];
    const { calls } = show("/account", site, (c) => {
      if (c.path === "/v1/auth/keys") return { body: { data: [] } };
      if (c.path !== "/v1/auth/sessions") return undefined;
      if (c.method === "DELETE") {
        list = list.slice(0, 1);
        return { body: { ended: 1 } };
      }
      return { body: { data: list } };
    });
    const table = await screen.findByRole("table", { name: "Sign-ins" });
    expect(within(table).getByText("Safari on iPhone")).toBeInTheDocument();
    expect(within(table).getByText("This browser")).toBeInTheDocument();
    const button = screen.getByRole("button", { name: "Sign out everywhere else" });
    await user.click(button);
    expect(await screen.findByText("1 other sign-in was ended.")).toBeInTheDocument();
    await waitFor(() => expect(button).toBeDisabled());
    expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual(["/v1/auth/sessions"]);
    for (const h of ["Change your password", "API keys", "Delete account"]) expect(screen.getByRole("heading", { name: h })).toBeInTheDocument();
  });
});

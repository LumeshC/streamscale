import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { Installation, Site, VisitDimension, VisitStats, VisitValues } from "../api/sites";
import { firstDay, formatDay, periodOf, timeZones, todayIn, valueLabel, visitorsNote } from "../components/sites/visits";
import { type ApiCall, mockApi } from "../test-utils";

const ID = "11111111-1111-4111-8111-111111111111";
const SNIPPET = '<script defer src="https://stats.example/s.js" data-site="abc"></script>';

const site = (extra: Partial<Site> = {}): Site => ({
  site_id: ID, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: "2026-12-16T09:00:00Z",
  latest_report: null, page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "Asia/Kolkata",
  last_visit_at: "2026-12-16T09:30:00Z", ...extra,
});
const installation = (extra: Partial<Installation> = {}): Installation => ({
  tracking: true, key: "abc", snippet: SNIPPET, call_snippet: "<script>window.streamscale=1</script>", last_visit_at: null, ...extra,
});

/** Statistics as the API gives them: no total of visitors beyond 7 days. */
function stats(from: string, to: string): VisitStats {
  const days: VisitStats["days"] = [];
  for (let t = Date.parse(from); t <= Date.parse(to); t += 86_400_000) {
    days.push({ day: new Date(t).toISOString().slice(0, 10), page_views: 20, visitors: 4, returning_visitors: 1 });
  }
  const short = days.length <= 7;
  return {
    site_id: ID, time_zone: "Asia/Kolkata", from, to, days, active_visitors: 3,
    totals: { page_views: 20 * days.length, visitors: short ? 17 : null, returning_visitors: short ? 6 : null, visitors_per_day: 4.5 },
  };
}
const VALUES: Partial<Record<VisitDimension, [string, number][]>> = {
  pages: [["/", 60], ["/prices", 20]],
  "entry-pages": [["/landing", 9]],
  referrers: [["", 30], ["search.example", 10]],
  countries: [["IN", 50], ["", 5]],
  devices: [["desktop", 70]],
  browsers: [["Firefox", 12]],
};

function api({ role = "user", current = () => site(), install = installation(), extra = () => undefined }: {
  role?: string;
  current?: () => Site;
  install?: Installation;
  extra?: (c: ApiCall) => { status?: number; body?: unknown } | undefined;
} = {}) {
  return mockApi((c) => {
    const r = extra(c);
    if (r) return r;
    if (c.path === "/v1/auth/me") return { body: { principal: "user:u1", user_id: "u1", email: "ada@example.com", role, via: "session" } };
    if (c.path === "/v1/sites" && c.method === "GET") return { body: { data: [current()] } };
    if (c.path === `/v1/sites/${ID}`) return { body: current() };
    if (c.path === `/v1/sites/${ID}/reports`) return { body: { data: [] } };
    if (c.path === `/v1/sites/${ID}/installation`) return { body: install };
    const q = (n: string) => c.url.searchParams.get(n) ?? "";
    if (c.path === `/v1/sites/${ID}/stats` && c.method === "GET") return { body: stats(q("from"), q("to")) };
    const m = c.path.match(/\/stats\/(.+)$/);
    if (m) {
      const all = VALUES[m[1] as VisitDimension] ?? [];
      const body: VisitValues = { from: q("from"), to: q("to"), other: m[1] === "pages" && q("limit") === "10" ? 7 : 0,
        data: all.map(([value, count]) => ({ value, count, visitors: 2 })) };
      if (m[1] === "pages") while (body.data.length < 10) body.data.push({ value: `/p${body.data.length}`, count: 1, visitors: 1 });
      return { body };
    }
    return undefined;
  });
}

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}
const tile = (label: string) => screen.getByText(label, { selector: ".tile-label" }).parentElement!;

describe("visit texts", () => {
  it("counts days as dates in the website's time zone", () => {
    const t = new Date("2026-12-16T20:00:00Z");
    expect(todayIn("Asia/Kolkata", t)).toBe("2026-12-17");
    expect(todayIn("America/New_York", t)).toBe("2026-12-16");
    expect(firstDay("2026-12-17", 1)).toBe("2026-12-17");
    expect(firstDay("2026-03-30", 7)).toBe("2026-03-24"); // over a clock change
    expect(formatDay("2026-12-17")).toBe("Thu 17 Dec");
    expect(formatDay("2026-12-17", true)).toBe("17 Dec 2026");
    expect(periodOf("30")).toBe(30);
    expect(periodOf("31")).toBe(7);
    expect(timeZones("Asia/Kolkata")).toEqual(expect.arrayContaining(["UTC", "Asia/Kolkata", "Europe/Berlin"]));
  });
  it("names values", () => {
    expect(valueLabel("countries", "IN")).toBe("India");
    expect(valueLabel("countries", "")).toBe("Unknown");
    expect(valueLabel("countries", "not a code")).toBe("not a code");
    expect(valueLabel("referrers", "")).toBe("Direct or unknown");
    expect(valueLabel("pages", "/a")).toBe("/a");
    expect(visitorsNote({ value: "", count: 1, visitors: 1 })).toBe("1 visitor");
    expect(visitorsNote({ value: "", count: 9, visitors: null, visitors_per_day: 2.25 })).toBe("2.3 visitors a day");
  });
});

describe("visitors page", () => {
  it("shows how to connect a website until the first visit arrives", async () => {
    const { calls } = api({ current: () => site({ last_visit_at: null }) });
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByText(SNIPPET)).toBeInTheDocument();
    expect(screen.getByText(/Waiting for the first visit/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Visitors" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Report" })).toHaveAttribute("href", `/websites/${ID}/report`);
    expect(calls.some((c) => c.path.includes("/stats"))).toBe(false);
  });

  it("says so if there is no address for websites", async () => {
    api({ current: () => site({ last_visit_at: null }), install: installation({ snippet: null }) });
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByText(/no public address for websites yet/)).toBeInTheDocument();
    expect(screen.queryByText(/Waiting for the first visit/)).not.toBeInTheDocument();
  });

  it("shows the numbers of 7 days, and no total of visitors for longer periods", async () => {
    const user = userEvent.setup();
    const { calls } = api();
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByRole("heading", { name: "Visitors of Shop" })).toBeInTheDocument();
    await waitFor(() => expect(tile("Page views")).toHaveTextContent("140"));
    expect(tile("Visitors")).toHaveTextContent("17");
    expect(tile("Returning visitors")).toHaveTextContent("6");
    expect(tile("Now")).toHaveTextContent("3");
    const countries = await screen.findByRole("list", { name: "Countries" });
    expect(within(countries).getByText("India")).toBeInTheDocument();
    expect(within(countries).getByText("Unknown")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "IP Geolocation by DB-IP" })).toHaveAttribute("href", "https://db-ip.com");
    expect(within(screen.getByRole("list", { name: "Referring websites" })).getByText("Direct or unknown")).toBeInTheDocument();
    expect(screen.getByText("No actions")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Table" }));
    expect(within(screen.getByRole("table", { name: "Visits per day" })).getAllByRole("row")).toHaveLength(8);

    await user.click(screen.getByRole("button", { name: "30 days" }));
    await waitFor(() => expect(tile("Page views")).toHaveTextContent("600"));
    expect(window.location.search).toBe("?days=30");
    expect(tile("Visitors per day")).toHaveTextContent("4.5");
    expect(screen.queryByText("Visitors", { selector: ".tile-label" })).not.toBeInTheDocument();
    expect(screen.getByText(/there is no total of visitors/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Today" }));
    await waitFor(() => expect(tile("Page views")).toHaveTextContent("20"));
    expect(screen.queryByRole("heading", { name: "Per day" })).not.toBeInTheDocument();

    // Only what the API knows is sent.
    for (const c of calls.filter((x) => x.path.includes("/stats"))) {
      const ok = c.path.endsWith("/stats") ? ["from", "to"] : ["from", "to", "limit"];
      for (const k of c.url.searchParams.keys()) expect(ok, c.url.href).toContain(k);
      expect(c.url.searchParams.get("to")).toMatch(/^\d{4}-\d\d-\d\d$/);
    }
  });

  it("switches between kinds and shows more values", async () => {
    const user = userEvent.setup();
    const { calls } = api();
    renderAt(`/websites/${ID}/visitors`);
    const pages = await screen.findByRole("list", { name: "Pages: All" });
    expect(within(pages).getByText("/prices")).toBeInTheDocument();
    expect(screen.getByText("All others: 7")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show more" }));
    await waitFor(() => expect(calls.some((c) => c.path.endsWith("/pages") && c.url.searchParams.get("limit") === "100")).toBe(true));
    await waitFor(() => expect(screen.queryByText("All others: 7")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Entry" }));
    expect(await screen.findByText("/landing")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Browsers" }));
    expect(await screen.findByText("Firefox")).toBeInTheDocument();
  });

  it("says when the daily limit left visits out, and stops saying so after a week", async () => {
    const ago = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
    api({ current: () => site({ visits_limited_at: ago(1) }) });
    const { unmount } = renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByText(/More visits arrived than StreamScale stores per day/)).toBeInTheDocument();
    unmount();
    api({ current: () => site({ visits_limited_at: ago(8) }) });
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByLabelText("Time zone of the days")).toBeInTheDocument();
    expect(screen.queryByText(/More visits arrived/)).not.toBeInTheDocument();
  });

  it("says when most visits came from one network, and stops saying so after a week", async () => {
    const ago = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
    api({ current: () => site({ visits_spike_at: ago(1) }) });
    const { unmount } = renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByText(/came from one network/)).toHaveTextContent("They are all counted.");
    unmount();
    api({ current: () => site({ visits_spike_at: ago(8) }) });
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByLabelText("Time zone of the days")).toBeInTheDocument();
    expect(screen.queryByText(/came from one network/)).not.toBeInTheDocument();
  });

  it("changes settings, and deletes only after a confirmation", async () => {
    const user = userEvent.setup();
    let now = site();
    const { calls } = api({
      current: () => now,
      extra: (c) => {
        if (c.method === "PATCH") {
          const { new_key: _, ...rest } = c.body as Partial<Site> & { new_key?: boolean };
          now = { ...now, ...rest };
          return { body: now };
        }
        return c.method === "DELETE" ? { status: 204 } : undefined;
      },
    });
    const sent = (m: string) => calls.filter((c) => c.method === m);
    renderAt(`/websites/${ID}/visitors`);
    await user.selectOptions(await screen.findByLabelText("Time zone of the days"), "Europe/Berlin");
    expect(await screen.findByText("The time zone was changed.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Stop counting" }));
    expect(await screen.findByText(/Counting is switched off/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New key" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(sent("PATCH").map((c) => c.body)).toEqual([{ time_zone: "Europe/Berlin" }, { tracking: false }]);
    await user.click(screen.getByRole("button", { name: "Delete statistics" }));
    expect(sent("DELETE")).toHaveLength(0);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete permanently" }));
    await waitFor(() => expect(sent("DELETE").map((c) => c.path)).toEqual([`/v1/sites/${ID}/stats`]));
    expect(await screen.findByText("All visitor statistics were deleted.")).toBeInTheDocument();
  });

  it("keeps the page usable when one card fails", async () => {
    api({ extra: (c) => (c.path.endsWith("/countries") ? { status: 503, body: { error: { code: "unavailable", message: "down" } } } : undefined) });
    renderAt(`/websites/${ID}/visitors`);
    const card = (await screen.findByRole("heading", { name: "Countries" })).closest("section")!;
    expect(await within(card).findByRole("alert")).toBeInTheDocument();
    expect(await screen.findByText("/prices")).toBeInTheDocument();
  });

  it("shows another user's website as not found", async () => {
    api({ extra: (c) => (c.path.startsWith(`/v1/sites/${ID}`) ? { status: 404, body: { error: { code: "not_found", message: "website or report not found" } } } : undefined) });
    renderAt(`/websites/${ID}/visitors`);
    expect(await screen.findByRole("alert")).toHaveTextContent("website or report not found");
    expect(screen.queryByRole("button", { name: "Delete statistics" })).not.toBeInTheDocument();
  });
});

describe("demo analytics", () => {
  it("starts with the websites; users neither see nor load the demo analytics", async () => {
    const { calls } = api();
    const { unmount } = renderAt("/");
    expect(await screen.findByRole("table", { name: "Websites" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Websites" })).toHaveAttribute("aria-current", "page");
    expect(screen.queryByRole("link", { name: "Demo analytics" })).not.toBeInTheDocument();
    unmount();
    renderAt("/demo-analytics");
    expect(await screen.findByText("Demo analytics are for administrators")).toBeInTheDocument();
    expect(calls.some((c) => c.path.startsWith("/metrics"))).toBe(false);
  });

  it("are there for admins, named as such", async () => {
    api({ role: "admin" });
    renderAt("/demo-analytics");
    expect(await screen.findByText(/generated test events, not visits of a website/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Demo analytics" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("heading", { name: "Event throughput" })).toBeInTheDocument();
  });
});

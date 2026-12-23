import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { Finding, Report, Site } from "../api/sites";
import { findingText, linkedFrom } from "../components/sites/findings";
import { type ApiCall, mockApi } from "../test-utils";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const SITE = "11111111-1111-4111-8111-111111111111";
const R1 = "22222222-2222-4222-8222-222222222222";
const R2 = "33333333-3333-4333-8333-333333333333";

const check = (id: string, group: string, severity: string, title: string) => ({ check: id, group, severity, title });
const BROKEN = check("broken_page", "links", "problem", "Page answers with an error");
const NO_TITLE = check("title_missing", "search", "problem", "Title missing");

function report(id: string, extra: Partial<Report> = {}): Report {
  return {
    report_id: id, site_id: SITE, status: "completed", end_reason: "all_pages_read", host: "shop.example", page_limit: 100,
    truncated: false, pages: { found: 12, read: 9, redirected: 1, external: 0, failed: 2, not_read: 0, waiting: 0, files: 1 },
    created_at: "2026-12-16T10:00:00Z", updated_at: "2026-12-16T10:01:30Z", completed_at: "2026-12-16T10:01:30Z",
    summary: {
      checked_pages: 9, severities: { problem: 3, warning: 0, info: 0 },
      checks: [{ ...BROKEN, count: 2 }, { ...NO_TITLE, count: 1 }] as NonNullable<Report["summary"]>["checks"],
      response_ms: { median: 120, p95: 480, max: 900, max_url: "https://shop.example/slow" },
      page_bytes: { median: 2048, p95: 4096, max: 8192, max_url: "https://shop.example/big" }, external_links: 3,
    },
    ...extra,
  };
}

const running = (id: string) =>
  report(id, { status: "running", end_reason: null, completed_at: null, summary: null,
    pages: { found: 40, read: 7, redirected: 0, external: 0, failed: 1, not_read: 2, waiting: 30, files: 2 } });

const site = (latest: Report | null): Site => ({
  site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: "2026-12-16T09:00:00Z",
  latest_report: latest, page_limit: { default: 100, max: 500 },
  tracking: true, time_zone: "UTC", last_visit_at: null,
});

/** The API of one website; `extra` answers first. */
function api(reports: () => Report[], extra: (c: ApiCall) => { status?: number; body?: unknown } | undefined = () => undefined) {
  return mockApi((c) => {
    const r = extra(c);
    if (r) return r;
    if (c.path === "/v1/auth/me") return { body: ME };
    if (c.path === "/v1/sites" && c.method === "GET") return { body: { data: [site(reports()[0] ?? null)] } };
    if (c.path === `/v1/sites/${SITE}`) return { body: site(reports()[0] ?? null) };
    if (c.path === `/v1/sites/${SITE}/reports` && c.method === "GET") return { body: { data: reports() } };
    if (c.path.endsWith("/compare")) {
      return { body: { report_id: R1, previous: null, unchanged: 0, added_pages: null, removed_pages: null } };
    }
    if (c.path.endsWith("/pages")) return { body: { data: [], page: { limit: 100 } } };
    return undefined;
  });
}

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}

describe("finding texts", () => {
  const f = (id: string, details: Record<string, unknown>): Finding => ({ ...check(id, "links", "info", "x"), url: null, details }) as Finding;
  it("describes what was found", () => {
    expect(findingText(f("broken_page", { http_status: 404 }))).toBe("HTTP 404");
    expect(findingText(f("not_checked", { http_status: null, error_code: "fetch_timeout" }))).toBe("Fetch timeout");
    expect(findingText(f("not_checked", { http_status: 429, error_code: "http_429" }))).toBe("HTTP 429");
    expect(findingText(f("redirect_chain", { redirects: 3, final_url: "https://a.b/" }))).toBe("3 redirects · ends at https://a.b/");
    expect(findingText(f("image_alt_missing", { images: 5, without_alt: 2 }))).toBe("2 of 5 images");
    expect(findingText(f("title_duplicate", { text: "Home", pages: 2, also_on: ["https://a.b/c"] }))).toBe("“Home” · on 2 pages, also https://a.b/c");
    expect(findingText(f("csp_missing", {}))).toBe("");
  });
  it("counts the linking pages that are not listed", () => {
    expect(linkedFrom(f("broken_page", { links_in: 12, linked_from: ["a", "b"] }))).toEqual({ urls: ["a", "b"], more: 10 });
    expect(linkedFrom(f("title_missing", {}))).toEqual({ urls: [], more: 0 });
  });
});

describe("websites page", () => {
  it("lists websites and adds one only after the confirmation", async () => {
    const user = userEvent.setup();
    const { calls } = api(
      () => [report(R1)],
      (c) => (c.path === "/v1/sites" && c.method === "POST" ? { status: 201, body: site(null) } : undefined),
    );
    renderAt("/websites");
    const table = await screen.findByRole("table", { name: "Websites" });
    expect(within(table).getByRole("link", { name: "Shop" })).toHaveAttribute("href", `/websites/${SITE}`);
    expect(within(table).getByText("Complete")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Websites" })).toHaveAttribute("aria-current", "page");

    await user.type(screen.getByLabelText("Address"), "localhost");
    await user.click(screen.getByRole("button", { name: "Add website" }));
    expect(screen.getByRole("alert")).toHaveTextContent("internal hostnames are not allowed");
    expect(screen.getByRole("alert")).toHaveTextContent("Confirm that you may have this website scanned.");
    expect(calls.some((c) => c.method === "POST")).toBe(false);

    await user.clear(screen.getByLabelText("Address"));
    await user.type(screen.getByLabelText("Address"), "shop.example");
    await user.click(screen.getByRole("checkbox", { name: /may have it scanned/ }));
    await user.click(screen.getByRole("button", { name: "Add website" }));
    await waitFor(() => expect(window.location.pathname).toBe(`/websites/${SITE}`));
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({ url: "shop.example", authorized: true });
  });

  it("says why a website was refused", async () => {
    const user = userEvent.setup();
    api(
      () => [],
      (c) => (c.method === "POST" ? { status: 409, body: { error: { code: "site_exists", message: "x" } } } : undefined),
    );
    renderAt("/websites");
    await user.type(await screen.findByLabelText("Address"), "https://shop.example");
    await user.click(screen.getByRole("checkbox", { name: /may have it scanned/ }));
    await user.click(screen.getByRole("button", { name: "Add website" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("already in your list");
  });
});

describe("website page", () => {
  it("starts the first report with the chosen number of pages, shows its progress and cancels it", async () => {
    const user = userEvent.setup();
    let reports: Report[] = [];
    const { calls } = api(() => reports, (c) => {
      if (c.path === `/v1/sites/${SITE}/reports` && c.method === "POST") {
        reports = [running(R1)];
        return { status: 202, body: reports[0] };
      }
      if (c.path === `/v1/reports/${R1}/cancel`) {
        reports = [report(R1, { status: "cancelled", end_reason: "cancelled" })];
        return { body: reports[0] };
      }
      return undefined;
    });
    renderAt(`/websites/${SITE}/report`);
    expect(await screen.findByText("Nothing has been checked yet")).toBeInTheDocument();
    const pages = screen.getByLabelText("Pages to read");
    expect(pages).toHaveValue(100);
    await user.clear(pages);
    await user.type(pages, "501");
    await user.click(screen.getByRole("button", { name: "Start report" }));
    expect(screen.getByRole("alert")).toHaveTextContent("from 1 to 500");
    await user.clear(pages);
    await user.type(pages, "50");
    await user.click(screen.getByRole("button", { name: "Start report" }));

    expect(await screen.findByText(/8 read · 40 found so far · limit 100/)).toBeInTheDocument();
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({ page_limit: 50 });
    expect(screen.getByRole("button", { name: "Report running" })).toBeDisabled();
    expect(calls.some((c) => c.path.endsWith("/compare"))).toBe(false); // nothing to read before the end

    await user.click(screen.getByRole("button", { name: "Cancel report" }));
    expect(await screen.findByText(/covers only the pages read until then/)).toBeInTheDocument();
  });

  it("shows findings by group with the affected pages, page by page", async () => {
    const user = userEvent.setup();
    const { calls } = api(
      () => [report(R1, { end_reason: "page_limit", truncated: true })],
      (c) => {
        if (!c.path.endsWith("/findings")) return undefined;
        return c.url.searchParams.get("cursor")
          ? { body: { data: [{ ...BROKEN, url: "javascript:alert(1)", details: { http_status: 500, links_in: 0, linked_from: [] } }], page: { limit: 50 } } }
          : {
              body: {
                data: [{ ...BROKEN, url: "https://shop.example/gone",
                  details: { http_status: 404, links_in: 12, linked_from: ["https://shop.example/a"] } }],
                page: { limit: 50, next_cursor: "c2" },
              },
            };
      },
    );
    const { container } = renderAt(`/websites/${SITE}/report`);
    expect(await screen.findByText(/stopped at its limit of 100 pages/)).toBeInTheDocument();
    expect(screen.getByText(/endless or very many similar addresses/)).toBeInTheDocument();
    expect(screen.getByText("95% within 480 ms")).toBeInTheDocument();
    const mobile = screen.getByRole("region", { name: /Mobile/ });
    expect(mobile).toHaveTextContent("Nothing found.");
    expect(calls.some((c) => c.path.endsWith("/findings"))).toBe(false); // loaded when opened

    await user.click(screen.getByRole("button", { name: /Page answers with an error/ }));
    const list = await screen.findByRole("list", { name: "Page answers with an error" });
    expect(list).toHaveTextContent("HTTP 404");
    expect(list).toHaveTextContent("Linked from https://shop.example/a and 11 more");
    await user.click(screen.getByRole("button", { name: "Load more" }));
    await waitFor(() => expect(list).toHaveTextContent("HTTP 500"));
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    expect(screen.getByRole("link", { name: "Findings CSV" })).toHaveAttribute("href", `/api/v1/reports/${R1}/download?format=csv&table=findings`);
  });

  it("tells resolved findings from places that were not checked again", async () => {
    const user = userEvent.setup();
    const none = { count: 0, findings: [] };
    api(
      () => [report(R2), report(R1, { created_at: "2026-12-15T10:00:00Z" })],
      (c) =>
        c.path === `/v1/reports/${R2}/compare`
          ? {
              body: {
                report_id: R2, previous: report(R1), unchanged: 4, removed_pages: null,
                added_pages: { count: 1, urls: ["https://shop.example/d"] },
                findings: { new: none, first_checked: none,
                  resolved: { count: 1, findings: [{ ...NO_TITLE, url: "https://shop.example/a" }] },
                  not_checked_again: { count: 250, findings: [{ ...NO_TITLE, url: "https://shop.example/b" }] } },
              },
            }
          : undefined,
    );
    renderAt(`/websites/${SITE}/report`);
    expect(await screen.findByText(/4 findings are the same as before/)).toBeInTheDocument();
    const card = screen.getByRole("region", { name: "Changes" });
    expect(within(card).queryByRole("button", { name: /^New not/ })).toBeNull(); // nothing new: no row
    await user.click(within(card).getByRole("button", { name: /Resolved/ }));
    expect(card).toHaveTextContent("Title missing: https://shop.example/a");
    await user.click(within(card).getByRole("button", { name: /Not checked again/ }));
    expect(card).toHaveTextContent("The first 1 of 250.");
    expect(within(card).getByRole("button", { name: /New pages/ })).toHaveTextContent("1");
    expect(card).toHaveTextContent("did not see the whole website");

    // An earlier report can be opened and has its own address.
    await user.selectOptions(screen.getByLabelText("Report"), R1);
    expect(window.location.search).toBe(`?report=${R1}`);
    expect(await screen.findByText(/no earlier completed report/)).toBeInTheDocument();
  });

  it("explains a start page that could not be read and claims nothing about the website", async () => {
    api(
      () => [report(R1, { status: "failed", end_reason: "start_page_failed",
        summary: { checked_pages: 0, severities: { problem: 0, warning: 0, info: 1 }, checks: [], response_ms: null, page_bytes: null, external_links: 0 } })],
      (c) =>
        c.path.endsWith("/pages")
          ? { body: { data: [{ url: "https://shop.example/", kind: "page", status: "failed", depth: 0, http_status: 403, final_url: null,
              title: null, fetch_ms: 20, bytes: null, error_code: "http_forbidden", links_in: 0 }], page: { limit: 1 } } }
          : undefined,
    );
    renderAt(`/websites/${SITE}/report`);
    expect(await screen.findByText(/\(HTTP 403\), so nothing was checked/)).toBeInTheDocument();
    expect(screen.queryByText("Nothing found.")).toBeNull();
    expect(screen.getAllByText("Not checked.")).toHaveLength(7);
    expect(screen.queryByText("Problems")).toBeNull(); // not "0 problems"
  });

  it("filters the page table", async () => {
    const user = userEvent.setup();
    const { calls } = api(() => [report(R1)]);
    renderAt(`/websites/${SITE}/report`);
    await user.selectOptions(await screen.findByLabelText("Show"), "Failed");
    await waitFor(() => {
      const q = calls.filter((c) => c.path.endsWith("/pages")).at(-1)!.url.searchParams;
      expect([q.get("kind"), q.get("status")]).toEqual(["page", "failed"]);
    });
  });

  it("deletes the website after a confirmation", async () => {
    const user = userEvent.setup();
    const { calls } = api(() => [report(R1)], (c) => (c.method === "DELETE" ? { status: 204 } : undefined));
    renderAt(`/websites/${SITE}/settings`);
    await user.click(await screen.findByRole("button", { name: "Delete website" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Delete permanently" }));
    expect(await screen.findByText("The website, its reports and its visitor statistics were deleted.")).toBeInTheDocument();
  });
});

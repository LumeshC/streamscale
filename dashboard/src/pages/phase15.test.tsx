import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { CheckGroup, Finding, Measurement, Report } from "../api/sites";
import { findingText } from "../components/sites/findings";
import { rating } from "../components/sites/Insights";
import { mockApi } from "../test-utils";

const SITE = "11111111-1111-4111-8111-111111111111";
const R1 = "22222222-2222-4222-8222-222222222222";

const m = (extra: Partial<Measurement> = {}): Measurement => ({
  ttfb_ms: 600, fcp_ms: 900, lcp_ms: 2100, lcp_image: null, cls: 0, load_ms: 3000, bytes: 2_097_152, requests: 31, missing_files: 0,
  script_errors: 0, incomplete: false, largest_files: [{ url: "https://shop.example/hero.jpg", type: "image", bytes: 1_048_576 }], ...extra,
});

function report(summary: Partial<NonNullable<Report["summary"]>>, extra: Partial<Report> = {}): Report {
  return {
    report_id: R1, site_id: SITE, status: "completed", end_reason: "all_pages_read", host: "shop.example", page_limit: 100,
    truncated: false, pages: { found: 4, read: 4, redirected: 0, external: 0, failed: 0, not_read: 0, waiting: 0, files: 0 },
    created_at: "2026-12-17T10:00:00Z", updated_at: "2026-12-17T10:01:30Z", completed_at: "2026-12-17T10:01:30Z",
    summary: { checked_pages: 4, severities: { problem: 0, warning: 0, info: 0 }, checks: [], response_ms: null, page_bytes: null,
      external_links: 0, ...summary },
    ...extra,
  };
}

function show(r: Report) {
  mockApi((c) => {
    if (c.path === "/v1/auth/me") return { body: { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" } };
    if (c.path === `/v1/sites/${SITE}`) {
      return { body: { site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: r.created_at,
        latest_report: r, page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "UTC", last_visit_at: null } };
    }
    if (c.path.endsWith("/reports")) return { body: { data: [r] } };
    if (c.path.endsWith("/compare")) return { body: { report_id: R1, previous: null, unchanged: 0, added_pages: null, removed_pages: null } };
    if (c.path.endsWith("/pages")) return { body: { data: [], page: { limit: 100 } } };
    return undefined;
  });
  window.history.pushState(null, "", `/websites/${SITE}/report`);
  return render(<App />);
}

describe("load time", () => {
  it("rates with Google's limits", () => {
    expect([2500, 2501, 4000, 4001].map((v) => rating(v).label)).toEqual(["Good", "Could be faster", "Could be faster", "Slow"]);
  });

  it("shows both devices, what failed and what was cut short, and never a rating for those", async () => {
    const user = userEvent.setup();
    show(report({ speed: [
      { url: "https://shop.example/", title: "Shop", phone: m({ lcp_ms: 5200 }), desktop: m({ load_ms: null }), error_code: null },
      { url: "https://shop.example/a", title: "Boats", phone: m({ incomplete: true, lcp_ms: 9000 }), desktop: { error_code: "render_timeout" } as Measurement, error_code: null },
      { url: "https://shop.example/b", title: null, phone: null, desktop: null, error_code: "render_failed" },
      { url: "https://shop.example/c", title: null, phone: null, desktop: null, error_code: "http_503" },
    ] }));
    const rows = within(await screen.findByRole("table", { name: "Load time" })).getAllByRole("row");
    expect(rows[1]).toHaveTextContent(/5\.20 sSlow.*2\.10 sGood.*did not finish.*2\.0 MiB in 31 files/);
    expect(rows[2]).toHaveTextContent(/Incomplete, not judged.*The page did not answer in time/);
    expect(rows[2]).not.toHaveTextContent("Slow");
    expect(rows[3]).toHaveTextContent("Could not be measured: The browser could not open the page");
    expect(rows[4]).toHaveTextContent("Could not be measured: HTTP 503");
    await user.click(screen.getByRole("button", { name: /Largest files of Shop/ }));
    expect(screen.getByText(/Image:/)).toHaveTextContent("1.0 MiB · Image: https://shop.example/hero.jpg");
    expect(screen.getByText(/One simulated visit per device/)).toBeInTheDocument();
  });
});

describe("customers and appearance", () => {
  it("says found, not found and cannot tell", async () => {
    show(report({
      customers: [
        { item: "phone", state: "found", url: "https://shop.example/contact" },
        { item: "hours", state: "unknown", url: null },
        { item: "prices", state: "not_found", url: null },
      ],
      profile: { url: "https://shop.example/", title: "Shop", description: null, share_title: null, share_description: null, share_image: false,
        languages: ["sv"], social: ["youtube"], structured_data: ["LocalBusiness"] },
    }));
    const rows = within(await screen.findByRole("table", { name: "What customers look for" })).getAllByRole("row");
    expect(rows[1]).toHaveTextContent("Telephone numberFoundhttps://shop.example/contact");
    expect(rows[2]).toHaveTextContent("Opening hoursCannot tell");
    expect(rows[3]).toHaveTextContent("PricesNot found");
    expect(screen.getByText(/whose words StreamScale does not know/)).toBeInTheDocument();
    const card = screen.getByRole("region", { name: "How the website appears" });
    expect(card).toHaveTextContent(/No description: the search engine picks/);
    expect(card).toHaveTextContent("No image declared");
    expect(card).toHaveTextContent("LanguagesSwedishSocial profilesYouTubeStructured dataLocal Business");
  });

  it("claims nothing for a report made before", async () => {
    show(report({ speed: null, customers: null, profile: null }));
    expect(await screen.findByRole("region", { name: /Load time/ })).toHaveTextContent("Not checked.");
    expect(screen.getByRole("region", { name: /^Customers/ })).toHaveTextContent("Not checked.");
    expect(screen.queryByRole("table", { name: "Load time" })).toBeNull();
    expect(screen.queryByText("How the website appears")).toBeNull();
  });

  it("tells when the pages are read and load times are measured", async () => {
    show(report({}, { status: "running", end_reason: null, completed_at: null, summary: null, measuring: true }));
    expect(await screen.findByText(/4 read · now measuring/)).toBeInTheDocument();
  });
});

describe("finding texts", () => {
  const text = (check: string, details: Record<string, unknown>) =>
    findingText({ check, group: "speed" as CheckGroup, severity: "warning", title: "x", url: null, details } as Finding);
  it("describes the new checks", () => {
    expect(text("phone_slow", { lcp_ms: 5200, good_ms: 2500, lcp_image: "https://a.b/c.jpg" })).toBe("after 5.20 s; good is up to 2.50 s · the image https://a.b/c.jpg");
    expect(text("layout_shift", { cls: 0.31, good: 0.1, device: "phone" })).toBe("shift 0.31; good is up to 0.1 · worst on a phone");
    expect(text("page_heavy", { bytes: 6_291_456, largest_files: [{ url: "https://a.b/v", type: "media", bytes: 1_048_576 }] })).toBe("6.0 MiB · largest: https://a.b/v (1.0 MiB)");
    expect(text("files_missing", { count: 2, files: [{ url: "https://a.b/c", http_status: 404 }] })).toBe("2 files · https://a.b/c (HTTP 404)");
    expect(text("script_errors", { count: 1, examples: ["x is null"] })).toBe("1 errors · x is null");
    expect(text("phone_overflow", { content_width: 900, screen_width: 412 })).toBe("900 pixels wide on a screen of 412");
    expect(text("text_thin", { words: 12 })).toBe("12 words");
  });
});

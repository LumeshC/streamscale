import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import { versionLabel } from "../components/extraction/badges";
import { type ApiCall, mockApi } from "../test-utils";
import { summaryText } from "./DocumentPage";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const DOC = "44444444-4444-4444-8444-444444444444";
const JOB = "11111111-1111-4111-8111-111111111111";
const SRC = "22222222-2222-4222-8222-222222222222";

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}

const version = (v: number, kind: "first" | "changed", extra: Record<string, unknown> = {}) => ({
  version: v, normalized_hash: "sha256:" + String(v).repeat(64), raw_hash: "sha256:" + "a".repeat(64),
  extracted_at: "2026-11-24T10:00:00Z", connector_name: "html", connector_version: "1.0.0",
  config_version: "extraction-config/1", normalizer_version: "normalizer/1", change_kind: kind,
  change_summary: kind === "first" ? {} : { previous_available: true, title_changed: false,
    text: { paragraphs_added: 1, paragraphs_removed: 0, paragraphs_changed: 1, similarity: 0.8 },
    metadata: { added: 0, removed: 0, changed: 1 }, structured: { added: 0, removed: 0, changed: 0 },
    links: { added: 1, removed: 0 } },
  checks: v === 1 ? 2 : 1, last_checked_at: "2026-11-24T10:00:00Z", source_id: SRC, job_id: JOB,
  content_available: true, ...extra,
});

describe("version labels and summaries", () => {
  it("describes versions in words", () => {
    expect(versionLabel({ version: 3, change_kind: "changed" })).toBe("v3 · changed");
    expect(versionLabel({ version: 1, change_kind: "reused" })).toBe("v1 · reused");
    expect(versionLabel({})).toBeNull();
    expect(summaryText("first", {})).toBe("First version");
    expect(summaryText("changed", { previous_available: false })).toMatch(/previous content was deleted/);
    expect(summaryText("changed", version(2, "changed").change_summary)).toBe(
      "text: +1 −0 ~1 paragraphs · metadata: +0 −0 ~1 · links: +1 −0",
    );
  });
});

describe("document history page", () => {
  it("lists versions and compares two of them, as text only", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/documents/${DOC}`) {
        return {
          body: {
            document: { document_id: DOC, canonical_url: "https://birds.example/count", profile: "auto", render: "auto",
              ocr: false, config_version: "extraction-config/1", latest_version: 3, created_at: "2026-11-24T09:00:00Z",
              updated_at: "2026-11-24T10:00:00Z", last_checked_at: "2026-11-24T10:00:00Z" },
            versions: [version(3, "changed"), version(2, "changed", { content_available: false, source_id: null, job_id: null }),
              version(1, "first")],
          },
        };
      }
      if (c.path === `/v1/documents/${DOC}/compare`) {
        return {
          body: {
            document_id: DOC, from: Number(c.url.searchParams.get("from")), to: Number(c.url.searchParams.get("to")),
            diff: {
              title: null, unchanged: false,
              text: { paragraphs_added: 1, paragraphs_removed: 1, truncated: false, hunks: [
                { op: "equal", from_start: 0, to_start: 0, count: 9 },
                { op: "delete", from_start: 9, to_start: 9, count: 1, paragraphs: ["Terns arrived in April."] },
                { op: "insert", from_start: 10, to_start: 9, count: 1, paragraphs: ["<script>x</script> Ospreys seen."] },
              ] },
              metadata: { added: 0, removed: 0, changed: 1 }, structured: { added: 0, removed: 0, changed: 0 },
              metadata_changes: [{ key: "description", from: "A survey", to: "A survey, revised" }],
              links: { added: ["https://birds.example/news"], removed: [] },
            },
          },
        };
      }
      return undefined;
    });
    const { container } = renderAt(`/documents/${DOC}`);
    expect(await screen.findByRole("heading", { name: "Document history" })).toBeInTheDocument();
    const table = screen.getByRole("table", { name: "Versions" });
    expect(within(table).getByText("First version")).toBeInTheDocument();
    expect(within(table).getByText("2×")).toBeInTheDocument();
    expect(within(table).getByText("deleted")).toBeInTheDocument();
    expect(within(table).getAllByRole("link", { name: "Open" })[0]).toHaveAttribute("href", `/extractions/${JOB}/sources/${SRC}`);

    // Defaults to the two newest versions that still have content: v1 → v3.
    await waitFor(() => expect(calls.find((c) => c.path.endsWith("/compare"))).toBeTruthy());
    const cmp = calls.find((c) => c.path.endsWith("/compare"))!;
    expect([cmp.url.searchParams.get("from"), cmp.url.searchParams.get("to")]).toEqual(["1", "3"]);
    expect(await screen.findByText("… 9 unchanged paragraphs …")).toBeInTheDocument();
    expect(screen.getByText("Terns arrived in April.").closest("li")).toHaveClass("hunk-delete");
    expect(screen.getByText(/Ospreys seen\./).closest("li")).toHaveClass("hunk-insert");
    expect(container.querySelector(".compare script")).toBeNull();
    expect(screen.getByRole("table", { name: "Metadata changes" })).toHaveTextContent("A survey, revised");
    expect(screen.getByText(/never count as changes/)).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("From"), "3");
    await waitFor(() => expect(calls.filter((c) => c.path.endsWith("/compare")).length).toBe(2));
  });
});

describe("submitting with refresh", () => {
  it("sends refresh only when asked", async () => {
    const user = userEvent.setup();
    const job = { job_id: JOB, status: "queued", profile: "auto", render: "auto", options: { ocr: false },
      source_count: 1, succeeded_count: 0, failed_count: 0, created_at: "2026-11-24T10:00:00Z",
      updated_at: "2026-11-24T10:00:00Z", completed_at: null, sources: [] };
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/extractions" && c.method === "POST") return { status: 202, body: job };
      if (c.path === "/v1/extractions") return { body: { data: [], page: { limit: 20 } } };
      return { body: c.path.endsWith("/ai") ? { job_id: JOB, ai: null, totals: { queued: 0, running: 0, succeeded: 0, failed: 0, skipped: 0 }, sources: [] } : c.path.endsWith("/result") ? { job_id: JOB, status: "queued", sources: [] } : job };
    });
    renderAt("/extractions");
    await user.type(await screen.findByLabelText("URL"), "https://a.example/");
    await user.click(screen.getByRole("checkbox", { name: /Fetch again/ }));
    await user.click(screen.getByRole("button", { name: "Extract" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(calls.find((c) => c.method === "POST")!.body).toMatchObject({ urls: ["https://a.example/"], refresh: true });
  });
});

describe("deleting the account", () => {
  it("needs the password and DELETE, then signs out", async () => {
    const user = userEvent.setup();
    let deleted = false;
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return deleted ? { status: 401, body: { error: { code: "unauthorized", message: "x" } } } : { body: ME };
      if (c.path === "/v1/auth/keys") return { body: { data: [] } };
      if (c.path === "/v1/me" && c.method === "DELETE") {
        const b = c.body as { password: string; confirm: string };
        if (b.password !== "right") return { status: 403, body: { error: { code: "forbidden", message: "wrong password" } } };
        deleted = true;
        return { body: { deleted: true, jobs_deleting: 2, documents_deleted: 1 } };
      }
      return undefined;
    });
    renderAt("/account"); // P0-1: account settings moved from the API keys page
    await user.click(await screen.findByRole("button", { name: "Delete my account…" }));
    const submit = screen.getByRole("button", { name: "Delete my account" });
    expect(submit).toBeDisabled();
    await user.type(screen.getByLabelText("Password"), "wrong");
    await user.type(screen.getByLabelText("Type DELETE to confirm"), "DELETE");
    await user.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent("Wrong password.");
    // A wrong password keeps the session (403, not 401).
    expect(screen.getByRole("heading", { name: "API keys" })).toBeInTheDocument();

    await user.clear(screen.getByLabelText("Password"));
    await user.type(screen.getByLabelText("Password"), "right");
    await user.click(submit);
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Delete account" })).toBeNull());
    expect(calls.filter((c) => c.path === "/v1/me")).toHaveLength(2);
    expect(calls.find((c) => c.path === "/v1/me")!.body).toEqual({ password: "wrong", confirm: "DELETE" });
  });

  it("is not offered to API-key principals", async () => {
    mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return { body: { ...ME, via: "api_key" } };
      if (c.path === "/v1/auth/keys") return { body: { data: [] } };
      return undefined;
    });
    renderAt("/keys");
    expect(await screen.findByRole("heading", { name: "API keys" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Delete account" })).toBeNull();
  });
});

const ADMIN = { ...ME, role: "admin", email: "ops@example.com" };

describe("operations page (admin)", () => {
  const dl = (id: number, status: "open" | "replayed", extra: Record<string, unknown> = {}) => ({
    id, topic: "extraction.dlq", partition: 0, offset: id, original_topic: "extraction.jobs", reason: "retries_exhausted",
    failure_class: "transient", error: "<b>http_503</b>", attempts: 3, job_id: JOB, source_id: SRC, payload_truncated: false,
    recorded_at: "2026-11-30T10:00:00Z", status, resolved_at: null, resolved_by: null, resolution: null, ...extra,
  });

  it("lists dead letters and replays one after confirmation", async () => {
    const user = userEvent.setup();
    let replayed = false;
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return { body: ADMIN };
      if (c.path === "/v1/admin/dead-letters") {
        return { body: { data: [replayed ? dl(7, "replayed", { resolution: "source re-queued" }) : dl(7, "open")],
          counts: [{ status: "open", reason: "retries_exhausted", count: replayed ? 0 : 1 }], page: { limit: 100, next_cursor: null } } };
      }
      if (c.path === "/v1/admin/dead-letters/7/replay") {
        replayed = true;
        return { body: { id: 7, status: "replayed", mode: "requeued", resolution: "source re-queued (attempt 4 of 6)" } };
      }
      if (c.path === "/v1/admin/stale") return { body: { stale_after_s: 3600, jobs: [], events: [
        { id: 1, kind: "stale_recovered", job_id: JOB, source_id: SRC, actor: "sweeper", detail: {}, created_at: "2026-11-30T10:00:00Z" }] } };
      if (c.path === "/v1/admin/storage") return { body: { storage: { objects: 4, bytes: 2048, pending_uploads: 0,
        being_deleted: 0, unreferenced: 1, unreferenced_bytes: 512, jobs_deleting: 0, raw_files_expired: 0, documents: 2,
        versions: 3 }, retention: { raw_days: 0, results_days: 0, versions_keep: 0, cleanup_interval_s: 3600, grace_s: 3600 },
        last_cleanup: null } };
      return undefined;
    });
    const { container } = renderAt("/operations");
    expect(await screen.findByRole("heading", { name: "Dead letters" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Operations" })).toHaveAttribute("aria-current", "page");
    const table = await screen.findByRole("table", { name: "Dead letters" });
    expect(within(table).getByText("<b>http_503</b>")).toBeInTheDocument(); // text, not markup
    expect(container.querySelector("td b")).toBeNull();
    expect(screen.getByText(/Open by reason: retries_exhausted 1/)).toBeInTheDocument();

    await user.click(within(table).getByRole("button", { name: "Replay" }));
    expect(calls.some((c) => c.path.endsWith("/replay"))).toBe(false); // needs confirmation
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Replay" }));
    expect(await screen.findByText(/re-queued \(attempt 4 of 6\)/)).toBeInTheDocument();
    expect(calls.filter((c) => c.path.endsWith("/replay") && c.method === "POST")).toHaveLength(1);
    expect(await screen.findByText("stale_recovered")).toBeInTheDocument();
    expect(screen.getByText("Unreferenced")).toBeInTheDocument();
  });

  it("is hidden from non-admins", async () => {
    mockApi((c: ApiCall) => (c.path === "/v1/auth/me" ? { body: ME } : undefined));
    renderAt("/operations");
    expect(await screen.findByText("Operations are for administrators")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  });
});

describe("fetching a job again", () => {
  it("creates a refresh job and opens it", async () => {
    const user = userEvent.setup();
    const NEW = "33333333-3333-4333-8333-333333333333";
    const job = (id: string) => ({ job_id: id, status: "succeeded", profile: "auto", render: "auto", options: { ocr: false },
      source_count: 1, succeeded_count: 1, failed_count: 0, created_at: "2026-11-30T10:00:00Z",
      updated_at: "2026-11-30T10:00:00Z", completed_at: "2026-11-30T10:00:01Z", sources: [] });
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/extractions/${JOB}/refresh`) return { status: 202, body: { ...job(NEW), status: "queued", refresh_of: JOB } };
      if (c.path.endsWith("/ai")) return { body: { job_id: JOB, ai: null, totals: { queued: 0, running: 0, succeeded: 0, failed: 0, skipped: 0 }, sources: [] } };
      if (c.path.endsWith("/result")) return { body: { job_id: JOB, status: "succeeded", sources: [] } };
      if (c.path === `/v1/extractions/${JOB}`) return { body: job(JOB) };
      if (c.path === `/v1/extractions/${NEW}`) return { body: job(NEW) };
      return undefined;
    });
    renderAt(`/extractions/${JOB}`);
    await user.click(await screen.findByRole("button", { name: "Fetch again" }));
    await waitFor(() => expect(window.location.pathname).toBe(`/extractions/${NEW}`));
    expect(calls.filter((c) => c.path.endsWith("/refresh") && c.method === "POST")).toHaveLength(1);
  });
});

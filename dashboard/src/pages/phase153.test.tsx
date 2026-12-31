import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { AnswerOutput, Guide, GuideRun, PlanOutput, Report, Suggestion } from "../api/sites";
import { mockApi } from "../test-utils";

const SITE = "11111111-1111-4111-8111-111111111111";
const R1 = "22222222-2222-4222-8222-222222222222";

const report: Report = {
  report_id: R1, site_id: SITE, status: "completed", end_reason: "all_pages_read", host: "shop.example", page_limit: 100,
  truncated: false, pages: { found: 4, read: 4, redirected: 0, external: 0, failed: 0, not_read: 0, waiting: 0, files: 0 },
  created_at: "2026-12-17T10:00:00Z", updated_at: "2026-12-17T10:01:30Z", completed_at: "2026-12-17T10:01:30Z",
  summary: { checked_pages: 4, severities: { problem: 1, warning: 0, info: 0 }, checks: [], response_ms: null, page_bytes: null, external_links: 0 },
};

function run<O>(kind: GuideRun["kind"], extra: Partial<GuideRun<O>> = {}): GuideRun<O> {
  return { run_id: `${kind}-1`, kind, question: null, status: "queued", attempts: 0, output: null, error: null, model: null,
    business: null, stale: false, created_at: new Date().toISOString(), completed_at: null, ...extra };
}

const PLAN: PlanOutput = {
  findings_total: 7,
  business: true,
  steps: [{ check: "broken_page", title: "Page answers with an error", severity: "problem", count: 2, examples: ["/old", "/menu"],
    how: "Restore each page, or redirect its address.", why: 'Customers see an error. <img src=x onerror="alert(1)">' }],
};

function show(start: Partial<Guide>, opts: { business?: string | null; guide404?: boolean; refuse?: boolean; role?: string } = {}) {
  let guide: Guide = { plan: null, suggestions: null, questions: [], questions_left_today: 30, ...start };
  let business = opts.business ?? null;
  const api = mockApi((c) => {
    if (c.path === "/v1/auth/me") return { body: { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: opts.role ?? "user", via: "session" } };
    if (c.path === `/v1/sites/${SITE}`) {
      if (c.method === "PATCH") {
        business = (c.body as { business: string }).business || null;
        if (guide.plan) guide = { ...guide, plan: { ...guide.plan, stale: true } };
      }
      return { body: { site_id: SITE, url: "https://shop.example/", host: "shop.example", name: "Shop", created_at: report.created_at,
        latest_report: report, page_limit: { default: 100, max: 500 }, tracking: true, time_zone: "UTC", last_visit_at: null, business } };
    }
    if (c.path.endsWith("/reports")) return { body: { data: [report] } };
    if (c.path.endsWith("/compare")) return { body: { report_id: R1, previous: null, unchanged: 0, added_pages: null, removed_pages: null } };
    if (c.path.endsWith("/pages")) return { body: { data: [], page: { limit: 100 } } };
    if (c.path === `/v1/reports/${R1}/guide`) {
      if (opts.guide404) return undefined;
      if (c.method === "POST") {
        const kind = (c.body as { kind: "plan" | "suggestions" }).kind;
        const r = run(kind);
        guide = { ...guide, [kind]: r };
        return { status: 202, body: r };
      }
      return { body: guide };
    }
    if (c.path === `/v1/reports/${R1}/questions`) {
      if (opts.refuse) return { status: 429, body: { error: { code: "question_limit", message: "you asked the most questions allowed today" } } };
      const r = run<AnswerOutput>("answer", { question: (c.body as { question: string }).question });
      guide = { ...guide, questions: [r, ...guide.questions], questions_left_today: guide.questions_left_today - 1 };
      return { status: 202, body: r };
    }
    return undefined;
  });
  window.history.pushState(null, "", `/websites/${SITE}/report`);
  render(<App />);
  return { api, set: (g: Partial<Guide>) => (guide = { ...guide, ...g }) };
}

const card = async () => within(await screen.findByRole("region", { name: "Guide" }));

describe("guide", () => {
  it("is made only on request and shows the AI's reasons next to StreamScale's repair steps, as text", async () => {
    const user = userEvent.setup();
    const { api } = show({});
    const g = await card();
    expect(g.getByText(/check before you use it/)).toBeInTheDocument();
    expect(api.calls.filter((c) => c.method === "POST")).toEqual([]);
    await user.click(await g.findByRole("button", { name: "Make a plan" }));
    expect(api.calls.filter((c) => c.method === "POST").map((c) => c.body)).toEqual([{ kind: "plan" }]);
    expect(await g.findByText(/The AI is working on it/)).toBeInTheDocument();
  });

  it("shows a finished plan; the AI's text is never HTML", async () => {
    show({ plan: run<PlanOutput>("plan", { status: "succeeded", output: PLAN, business: "bakery" }) });
    const g = await card();
    const step = (await g.findByText("Page answers with an error")).closest("li")!;
    expect(step).toHaveTextContent("2 pages, for example /old, /menu");
    expect(step).toHaveTextContent(/Why it matters \(AI\)\s*Customers see an error\. <img src=x onerror="alert\(1\)">/);
    expect(step).toHaveTextContent(/How to fix it\s*Restore each page/);
    expect(step.querySelector("img")).toBeNull();
    expect(g.getByText(/1 of 7 kinds of findings/)).toBeInTheDocument();
    expect(g.queryByRole("button", { name: /plan/ })).not.toBeInTheDocument();
  });

  it("offers a new plan when the business changed and a retry when the AI failed", async () => {
    show({
      plan: run<PlanOutput>("plan", { status: "succeeded", output: PLAN, stale: true }),
      suggestions: run<{ pages: Suggestion[] }>("suggestions", { status: "failed", error: { code: "invalid_model_output", message: "title must be 10 to 60 characters" } }),
    });
    const g = await card();
    expect(await g.findByRole("button", { name: "Make a new plan" })).toBeInTheDocument();
    expect(g.getByText(/Made before you changed your business line/)).toBeInTheDocument();
    expect(g.getByRole("button", { name: "Try again" })).toBeInTheDocument();
    expect(g.getByRole("alert")).toHaveTextContent("did not pass StreamScale's checks");
    expect(g.queryByText(/title must be/)).not.toBeInTheDocument();
  });

  it("shows the technical reason to administrators only", async () => {
    show({ plan: run<PlanOutput>("plan", { status: "failed", error: { code: "provider_unavailable", message: "cannot reach the model server" } }) }, { role: "admin" });
    const alert = await (await card()).findByRole("alert");
    expect(alert).toHaveTextContent("The AI is not reachable at the moment. Please try again later.");
    expect(alert).toHaveTextContent("provider_unavailable: cannot reach the model server");
  });

  it("says when the AI service does not answer", async () => {
    show({ plan: run<PlanOutput>("plan", { created_at: new Date(Date.now() - 5 * 60_000).toISOString() }) });
    expect(await (await card()).findByText(/The AI has not started yet/)).toBeInTheDocument();
  });

  it("marks words of suggestions that were not on the page", async () => {
    const s: Suggestion = { page: "/", problems: ["title_missing"], current_title: null, current_description: null,
      title: "Fresh sourdough | Shop", description: "Fresh sourdough every morning, baked by Anna since 1998.", check_words: ["Anna", "1998"] };
    show({ suggestions: run<{ pages: Suggestion[] }>("suggestions", { status: "succeeded", output: { pages: [s] } }) });
    const g = await card();
    const item = (await g.findByText("Fresh sourdough | Shop")).closest("li")!;
    expect(item).toHaveTextContent("now: no title");
    expect(item).toHaveTextContent("Check before using, not seen on the page: Anna, 1998");
  });

  it("asks questions, shows what an answer rests on, and stops at the daily limit", async () => {
    const user = userEvent.setup();
    const answered = run<AnswerOutput>("answer", { run_id: "a0", question: "Is anything broken?", status: "succeeded",
      output: { answerable: true, answer: "Two pages answer with an error.", based_on: [{ id: "broken_page", title: "Page answers with an error", kind: "finding" }] } });
    const { api } = show({ questions: [answered], questions_left_today: 1 });
    const g = await card();
    expect(await g.findByText("Two pages answer with an error.")).toBeInTheDocument();
    expect(g.getByText("Based on: Page answers with an error")).toBeInTheDocument();
    expect(g.getByText(/1 question left today/)).toBeInTheDocument();
    await user.type(g.getByLabelText("Your question"), "Why is it slow?{Enter}");
    expect(api.calls.filter((c) => c.path.endsWith("/questions")).map((c) => c.body)).toEqual([{ question: "Why is it slow?" }]);
    expect(await g.findByText(/No questions left today/)).toBeInTheDocument();
    expect(g.getByRole("button", { name: "Ask" })).toBeDisabled();
  });

  it("saves the business line in one line", async () => {
    const user = userEvent.setup();
    const { api } = show({});
    const g = await card();
    const field = g.getByLabelText(/Your business/);
    await user.type(field, " bakery in Leeds ");
    await user.click(g.getByRole("button", { name: "Save" }));
    expect(api.calls.filter((c) => c.method === "PATCH").map((c) => c.body)).toEqual([{ business: "bakery in Leeds" }]);
  });

  it("is not shown by an API without a guide", async () => {
    show({}, { guide404: true });
    expect(await screen.findByRole("region", { name: "Findings" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Guide" })).not.toBeInTheDocument();
  });

  it("offers a new plan as soon as the business line is saved", async () => {
    const user = userEvent.setup();
    show({ plan: run<PlanOutput>("plan", { status: "succeeded", output: PLAN }) });
    const g = await card();
    await g.findByText("Page answers with an error");
    expect(g.queryByRole("button", { name: "Make a new plan" })).not.toBeInTheDocument();
    await user.type(g.getByLabelText(/Your business/), "bakery");
    await user.click(g.getByRole("button", { name: "Save" }));
    expect(await g.findByRole("button", { name: "Make a new plan" })).toBeInTheDocument();
  });

  it("keeps a refused question so that it can be asked again", async () => {
    const user = userEvent.setup();
    show({}, { refuse: true });
    const g = await card();
    const field = await g.findByLabelText("Your question");
    await user.type(field, "Why is it slow?{Enter}");
    expect(await g.findByText(/most questions allowed today/)).toBeInTheDocument();
    expect(field).toHaveValue("Why is it slow?");
  });
});

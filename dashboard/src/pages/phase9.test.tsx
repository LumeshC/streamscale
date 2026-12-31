import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { AIRun, Job, SourceAI } from "../api/extraction";
import { aiRequestFrom, parseSchemaText } from "../components/extraction/ai";
import { type ApiCall, mockApi } from "../test-utils";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const JOB_ID = "11111111-1111-4111-8111-111111111111";
const SRC = "22222222-2222-4222-8222-222222222222";

const signedIn = (c: ApiCall) => (c.path === "/v1/auth/me" ? { body: ME } : undefined);

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}

afterEach(() => {
  vi.useRealTimers();
});

function run(status: AIRun["status"], output: Record<string, unknown> | null, extra: Partial<AIRun> = {}): AIRun {
  return {
    run_id: "r-" + status, status, attempts: 1, max_attempts: 3, provider: "ollama", model: "llama3.2:3b",
    prompt_version: "x/v1", output, error: null, usage: { model_calls: 1, input_tokens: 900, output_tokens: 80 },
    duration_ms: 4200, next_attempt_at: null, created_at: "2026-11-24T10:00:00Z", completed_at: null, ...extra,
  };
}

const RESULT = {
  schema_version: "extraction-result/1", job_id: JOB_ID, source_id: SRC, attempt: 1, source_url: "https://a.example/",
  final_url: "https://a.example/", redirect_chain: [], source_type: "html", content_type: "text/html",
  status: "succeeded", profile: "auto", title: "Ada Lovelace", extracted_text: "Ada Lovelace married William King.",
  text_length: 34, text_truncated: false, structured_data: null, metadata: {}, discovered_links: [],
  content_hash: "sha256:" + "a".repeat(64), bytes_fetched: 10, extraction_timestamp: "2026-11-24T10:00:00Z",
  connector_name: "html", connector_version: "1", warnings: [], artifacts: [],
};

describe("AI choices", () => {
  it("parses and validates schemas", () => {
    expect(parseSchemaText("").problem).toMatch(/Enter the JSON Schema/);
    expect(parseSchemaText("{nope").problem).toMatch(/not valid JSON/);
    expect(parseSchemaText("[1]").problem).toMatch(/JSON object/);
    expect(parseSchemaText('{"type":"string"}').problem).toMatch(/"type": "object"/);
    expect(parseSchemaText('{"type":"object","properties":{"a":{"type":"string"}}}').schema).toBeTruthy();
    expect(aiRequestFrom({ features: [], schemaText: "" })).toEqual({});
    expect(aiRequestFrom({ features: ["summary"], schemaText: "ignored" }).request).toEqual({ features: ["summary"] });
  });

  it("sends AI features and the schema with a submission", async () => {
    const user = userEvent.setup();
    const job: Job = {
      job_id: JOB_ID, status: "queued", profile: "auto", render: "auto", options: { ocr: false }, source_count: 1,
      succeeded_count: 0, failed_count: 0, created_at: "2026-11-24T10:00:00Z", updated_at: "2026-11-24T10:00:00Z",
      completed_at: null, sources: [],
    };
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/extractions" && c.method === "POST") return { status: 202, body: job };
      if (c.path === "/v1/extractions") return { body: { data: [], page: { limit: 20 } } };
      if (c.path === `/v1/extractions/${JOB_ID}`) return { body: job };
      if (c.path === `/v1/extractions/${JOB_ID}/result`) return { body: { job_id: JOB_ID, status: "queued", sources: [] } };
      if (c.path === `/v1/extractions/${JOB_ID}/ai`) return { body: { job_id: JOB_ID, ai: null, totals: { queued: 0, running: 0, succeeded: 0, failed: 0, skipped: 0 }, sources: [] } };
      return undefined;
    });
    renderAt("/extractions");
    await user.type(await screen.findByLabelText("URL"), "https://a.example/");
    const form = screen.getByRole("form", { name: "Submit URLs for extraction" });
    await user.click(within(form).getByRole("checkbox", { name: /Summary/ }));
    await user.click(within(form).getByRole("checkbox", { name: /Fields from a schema/ }));
    await user.click(within(form).getByRole("button", { name: "Extract" }));
    expect(within(form).getByRole("alert")).toHaveTextContent("Enter the JSON Schema");
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);

    const schema = within(form).getByRole("textbox", { name: /^JSON Schema/ });
    await user.click(schema);
    await user.paste('{"type":"object","properties":{"author":{"type":"string"}}}');
    await user.click(within(form).getByRole("button", { name: "Extract" }));
    await waitFor(() => expect(window.location.pathname).toBe(`/extractions/${JOB_ID}`));
    expect(calls.find((c) => c.method === "POST")!.body).toMatchObject({
      urls: ["https://a.example/"],
      ai: { features: ["summary", "structured"], schema: { type: "object", properties: { author: { type: "string" } } } },
    });
  });
});

describe("AI panel on the result page", () => {
  it("renders outputs as text with evidence, field statuses and errors, and stops polling when done", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let polls = 0;
    const done: SourceAI = {
      job_id: JOB_ID, source_id: SRC, url: "https://a.example/", status: "succeeded",
      ai: { version: 1, features: ["summary", "entities", "structured", "topics"] },
      features: {
        summary: run("succeeded", { summary: "<img src=x onerror=alert(1)> Ada wrote notes.", parts: 1, truncated_input: false }),
        entities: run("succeeded", {
          entities: [{ text: "William King", type: "person", mentions: 1, evidence: [{ quote: "Ada Lovelace married William King.", start: 0, end: 34, source: "located" }] }],
          dropped_unverified: 2, truncated_input: false,
        }),
        structured: run("succeeded", {
          data: { spouse: "William King", nobel_prize: null, father: null },
          fields: {
            spouse: { status: "found", value: "William King", evidence: [{ quote: "married William King", start: 13, end: 34, source: "quote" }] },
            father: { status: "uncertain", value: "Isaac Newton", evidence: [] },
            nobel_prize: { status: "missing", value: null, evidence: [] },
          },
          missing: ["nobel_prize"], uncertain: ["father"], schema_valid: false, truncated_input: false,
        }),
        topics: run("failed", null, { attempts: 3, error: { code: "provider_unavailable", class: "transient", message: "cannot reach the model server" } }),
      },
    };
    const running: SourceAI = { ...done, features: { ...done.features, summary: run("running", null) } };
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/extractions/${JOB_ID}/sources/${SRC}/result`) return { body: RESULT };
      if (c.path === `/v1/extractions/${JOB_ID}/sources/${SRC}/ai`) {
        polls++;
        return { body: polls < 2 ? running : done };
      }
      return undefined;
    });
    const { container } = renderAt(`/extractions/${JOB_ID}/sources/${SRC}`);
    expect(await screen.findByText("Running…")).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3100);
    });
    const panel = await screen.findByRole("region", { name: "Summary" });
    expect(panel).toHaveTextContent("<img src=x onerror=alert(1)> Ada wrote notes.");
    expect(container.querySelector(".ai-panel img")).toBeNull();
    const ents = screen.getByLabelText("Named entities");
    expect(within(ents).getByText("William King")).toBeInTheDocument();
    expect(within(ents).getByText("Ada Lovelace married William King.")).toBeInTheDocument();
    expect(within(ents).getByText(/2 proposed entities were dropped/)).toBeInTheDocument();
    const fields = screen.getByRole("table", { name: "Extracted fields" });
    expect(within(fields).getByText("Found")).toBeInTheDocument();
    expect(within(fields).getByText("Uncertain")).toBeInTheDocument();
    expect(within(fields).getByText("Isaac Newton")).toBeInTheDocument(); // shown as a proposal, labelled uncertain
    expect(within(fields).getByText("not stated")).toBeInTheDocument();
    expect(screen.getByText(/Some required fields were not found/)).toBeInTheDocument();
    expect(screen.getByText("The AI is not reachable at the moment. Please try again later.")).toBeInTheDocument();
    expect(screen.queryByText(/model server/)).not.toBeInTheDocument(); // for administrators only
    const before = polls;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(polls).toBe(before); // nothing active: no more polling
    expect(screen.queryByText("Updating automatically…")).toBeNull();
  });
});

describe("AI on a job", () => {
  it("requests more features for an existing job", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/extractions/${JOB_ID}/ai` && c.method === "POST") {
        return { status: 202, body: { job_id: JOB_ID, ai: { version: 1, features: ["summary", "keywords"] }, requested_sources: 2, message: "x" } };
      }
      if (c.path === `/v1/extractions/${JOB_ID}/ai`) {
        return { body: { job_id: JOB_ID, ai: { version: 1, features: ["summary"] }, totals: { queued: 0, running: 0, succeeded: 2, failed: 0, skipped: 0 }, sources: [] } };
      }
      if (c.path === `/v1/extractions/${JOB_ID}`) {
        return { body: { job_id: JOB_ID, status: "succeeded", profile: "auto", render: "auto", options: { ocr: false }, source_count: 2, succeeded_count: 2, failed_count: 0, created_at: "2026-11-24T10:00:00Z", updated_at: "2026-11-24T10:00:00Z", completed_at: null, sources: [] } };
      }
      if (c.path === `/v1/extractions/${JOB_ID}/result`) return { body: { job_id: JOB_ID, status: "succeeded", sources: [] } };
      return undefined;
    });
    renderAt(`/extractions/${JOB_ID}`);
    expect(await screen.findByText(/Requested: Summary\./)).toBeInTheDocument();
    expect(screen.getByText(/2 done · 0 in progress · 0 failed/)).toBeInTheDocument();
    await user.click(screen.getByText("Add AI features"));
    const form = screen.getByRole("form", { name: "Run AI features" });
    expect(within(form).getByRole("checkbox", { name: /Summary/ })).toBeDisabled(); // already requested
    await user.click(within(form).getByRole("button", { name: "Run AI features" }));
    expect(within(form).getByRole("alert")).toHaveTextContent("Choose at least one feature");
    await user.click(within(form).getByRole("checkbox", { name: /Keywords/ }));
    await user.click(within(form).getByRole("button", { name: "Run AI features" }));
    expect(await screen.findByText("AI features queued for 2 URLs.")).toBeInTheDocument();
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({ features: ["keywords"] });
  });
});

describe("search by meaning", () => {
  it("passes mode=semantic, shows match percentages and plain snippets", async () => {
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/search") {
        return {
          body: {
            query: "bread", mode: "semantic", page: { limit: 20 },
            data: [{ job_id: JOB_ID, source_id: SRC, url: "https://a.example/", title: "Sourdough", source_type: "html",
              snippet: "a [[fermented]] bread", rank: 0.758, extracted_at: "2026-11-24T10:00:00Z", match: { char_start: 0, char_end: 300 } }],
          },
        };
      }
      return undefined;
    });
    const { container } = renderAt("/search?q=wild+yeast+bread&mode=semantic");
    expect(await screen.findByRole("link", { name: "Sourdough" })).toBeInTheDocument();
    expect(screen.getByText("76% match")).toBeInTheDocument();
    expect(container.querySelector("mark")).toBeNull(); // semantic snippets are plain text
    expect(screen.getByText("a [[fermented]] bread")).toBeInTheDocument();
    expect(calls.find((c) => c.path === "/v1/search")!.url.searchParams.get("mode")).toBe("semantic");
    expect(screen.getByRole("button", { name: "Meaning" })).toHaveAttribute("aria-pressed", "true");
  });

  it("explains when the AI service cannot embed the query", async () => {
    mockApi((c) => signedIn(c) ?? (c.path === "/v1/search"
      ? { status: 503, body: { error: { code: "unavailable", message: "semantic search is unavailable" } } }
      : undefined));
    renderAt("/search?q=bread&mode=semantic");
    expect(await screen.findByText("Search by meaning is unavailable right now.")).toBeInTheDocument();
    expect(screen.getByText(/Search by words still works/)).toBeInTheDocument();
  });
});

import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import type { ExtractionResult, Job, JobResult } from "../api/extraction";
import { ResultView } from "../components/extraction/ResultView";
import { type ApiCall, mockApi } from "../test-utils";
import { Highlighted } from "./SearchPage";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const JOB_ID = "11111111-1111-4111-8111-111111111111";
const SRC_OK = "22222222-2222-4222-8222-222222222222";
const SRC_BAD = "33333333-3333-4333-8333-333333333333";

function job(status: Job["status"], ok = 1, failed = 1): Job {
  return {
    job_id: JOB_ID, status, profile: "auto", render: "auto", options: { ocr: false }, source_count: 2,
    succeeded_count: ok, failed_count: failed, created_at: "2026-11-22T10:00:00Z", updated_at: "2026-11-22T10:00:05Z",
    completed_at: null, sources: [],
  };
}

const RESULT: JobResult = {
  job_id: JOB_ID,
  status: "partially_succeeded",
  sources: [
    { source_id: SRC_OK, position: 0, url: "https://news.example/a", status: "succeeded", source_type: "html",
      content_type: "text/html", final_url: "https://news.example/a", attempts: 1, title: "Rivers rise",
      text_excerpt: "Record rainfall", text_length: 1200, link_count: 4, warnings_count: 0, error: null,
      result_href: `/v1/extractions/${JOB_ID}/sources/${SRC_OK}/result`, artifacts: [] },
    { source_id: SRC_BAD, position: 1, url: "https://gone.example/x", status: "failed", source_type: null,
      content_type: null, final_url: null, attempts: 1, title: null, text_excerpt: null, text_length: 0,
      link_count: 0, warnings_count: 0, error: { code: "not_found", class: "permanent", message: "origin returned HTTP 404" },
      result_href: null, artifacts: [] },
  ],
};

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}

const signedIn = (c: ApiCall) => (c.path === "/v1/auth/me" ? { body: ME } : undefined);

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("routing and sign-in", () => {
  const signedOut = (c: ApiCall) =>
    c.path === "/v1/auth/me" ? { status: 401, body: { error: { code: "unauthorized", message: "x" } } } : undefined;

  it.each(["/", "/demo-analytics", "/websites/x/visitors", "/extractions", "/search", "/keys", "/operations", `/extractions/${JOB_ID}`, "/login", "/no-such-page"])(
    "shows only the sign-in form at %s until signed in",
    async (path) => {
      const { calls } = mockApi(signedOut);
      renderAt(path);
      expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
      expect(screen.getAllByRole("button", { name: "Sign in" })).toHaveLength(1);
      expect(screen.queryByRole("navigation")).toBeNull();
      expect(screen.queryByRole("link", { name: "Sign in" })).toBeNull();
      // No page asked for data; the sign-in form asks only what it may offer (P0-1), which holds no data. That
      // request can follow the heading, so wait for it rather than racing it.
      await waitFor(() => expect(calls.map((c) => c.path).sort()).toEqual(["/v1/auth/me", "/v1/auth/options"]));
    },
  );

  it("opens the websites after one sign-in, and closes them on sign-out", async () => {
    const user = userEvent.setup();
    let session = false;
    mockApi((c) => {
      if (c.path === "/v1/auth/login") {
        session = true;
        return { body: { user: { user_id: "u1", email: ME.email, role: "user" }, csrf_token: "t", expires_at: "x" } };
      }
      if (c.path === "/v1/auth/logout") return { status: 204 };
      return session && c.path === "/v1/auth/me" ? { body: ME } : signedOut(c);
    });
    renderAt("/");
    await user.type(await screen.findByLabelText("Email"), "ada@example.com");
    await user.type(screen.getByLabelText("Password"), "correct horse battery");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("heading", { name: "Add a website" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/");
    expect(screen.getByRole("link", { name: "Data extraction" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Add a website" })).toBeNull();
  });

  it("returns to sign-in when the session ends while analytics is open", async () => {
    mockApi((c) =>
      c.path === "/v1/auth/me" ? { body: { ...ME, role: "admin" } }
        : c.path.startsWith("/v1/demo/") ? { status: 401, body: { error: { code: "unauthorized", message: "x" } } }
          : undefined,
    );
    renderAt("/demo-analytics");
    expect(await screen.findByText("Your session ended. Sign in again to continue.")).toBeInTheDocument();
  });

  it.each([["//evil.example/x", "/"], ["/\\evil.example", "/"], ["https://evil.example", "/"], ["/login", "/"], ["/keys", "/keys"]])(
    "a signed-in visit to /login?next=%s goes to %s",
    async (next, want) => {
      mockApi((c) => (c.path === "/v1/auth/keys" ? { body: { data: [] } } : signedIn(c)));
      renderAt(`/login?next=${encodeURIComponent(next)}`);
      await waitFor(() => expect(window.location.pathname).toBe(want));
    },
  );

  it("keeps what was typed into the sign-in form while the page sits idle", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    mockApi((c) =>
      c.path === "/v1/auth/me" ? { status: 401, body: { error: { code: "unauthorized", message: "x" } } } : undefined,
    );
    renderAt("/extractions");
    await user.type(await screen.findByLabelText("Email"), "ada@example.com");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(screen.getByLabelText("Email")).toHaveValue("ada@example.com");
  });

  it("validates the sign-in form and reports wrong credentials generically", async () => {
    const user = userEvent.setup();
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return { status: 401, body: { error: { code: "unauthorized", message: "x" } } };
      if (c.path === "/v1/auth/login") return { status: 401, body: { error: { code: "unauthorized", message: "invalid email or password" } } };
      return undefined;
    });
    renderAt("/login");
    await user.click(await screen.findByRole("button", { name: "Sign in" }));
    expect(screen.getByText("Enter your email address.")).toBeInTheDocument();
    expect(screen.getByText("Enter your password.")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Email"), "ada@example.com");
    await user.type(screen.getByLabelText("Password"), "wrong-password-123");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Invalid email or password.");
    expect(screen.getByLabelText("Password")).toHaveValue(""); // never kept after a failure
  });

  it("tells a busy server apart from a locked account", async () => {
    const user = userEvent.setup();
    let code = "busy";
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return { status: 401, body: { error: { code: "unauthorized", message: "x" } } };
      if (c.path === "/v1/auth/login") return { status: 429, body: { error: { code, message: "x" } } };
      return undefined;
    });
    renderAt("/login");
    const attempt = async () => {
      await user.type(await screen.findByLabelText("Password"), "some-password-123");
      await user.click(screen.getByRole("button", { name: "Sign in" }));
    };
    await user.type(await screen.findByLabelText("Email"), "ada@example.com");
    await attempt();
    expect(await screen.findByRole("alert")).toHaveTextContent("Try again in a few seconds.");
    code = "rate_limited";
    await attempt();
    expect(await screen.findByText("Too many failed attempts. Try again in 15 minutes.")).toBeInTheDocument();
  });

  it("signs in and goes to the requested page", async () => {
    const user = userEvent.setup();
    let signedInNow = false;
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return signedInNow ? { body: ME } : { status: 401, body: { error: { code: "unauthorized", message: "x" } } };
      if (c.path === "/v1/auth/login") {
        signedInNow = true;
        return { body: { user: { user_id: "u1", email: ME.email, role: "user" }, csrf_token: "t", expires_at: "x" } };
      }
      if (c.path === "/v1/auth/keys") return { body: { data: [] } };
      return undefined;
    });
    renderAt("/login?next=%2Fkeys");
    await user.type(await screen.findByLabelText("Email"), "ada@example.com");
    await user.type(screen.getByLabelText("Password"), "correct horse battery");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("heading", { name: "API keys" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/keys");
    expect(screen.getAllByText("ada@example.com")[0]).toBeInTheDocument();
  });

  it("returns to sign-in with a notice when the session expires", async () => {
    let expired = false;
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/extractions") {
        return expired
          ? { status: 401, body: { error: { code: "unauthorized", message: "x" } } }
          : { body: { data: [], page: { limit: 20 } } };
      }
      return undefined;
    });
    expired = true;
    renderAt("/extractions");
    expect(await screen.findByText("Your session ended. Sign in again to continue.")).toBeInTheDocument();
  });
});

describe("submitting URLs", () => {
  it("validates single and batch input before calling the API", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => signedIn(c) ?? (c.path === "/v1/extractions" ? { body: { data: [], page: { limit: 20 } } } : undefined));
    renderAt("/extractions");
    const url = await screen.findByLabelText("URL");
    await user.type(url, "ftp://example.com/file");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    expect(screen.getByRole("alert")).toHaveTextContent("only http and https URLs are allowed");
    expect(url).toHaveAttribute("aria-invalid", "true");

    await user.click(screen.getByRole("button", { name: "Batch" }));
    await user.type(screen.getByLabelText(/^URLs/), "https://a.example/1\nhttps://user:pw@b.example/\nhttps://a.example/1");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Line 2: credentials in URLs are not allowed");
    expect(alert).toHaveTextContent("Line 3: duplicate of line 1");
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);
  });

  it("maps server field errors to lines and opens the job on success", async () => {
    const user = userEvent.setup();
    let reject = true;
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/extractions" && c.method === "POST") {
        if (reject) {
          reject = false;
          return { status: 400, body: { error: { code: "invalid_parameter", message: "bad", details: [{ field: "urls[1]", reason: "destination address is not allowed" }] } } };
        }
        return { status: 202, body: job("queued", 0, 0) };
      }
      if (c.path === "/v1/extractions") return { body: { data: [], page: { limit: 20 } } };
      if (c.path === `/v1/extractions/${JOB_ID}`) return { body: job("queued", 0, 0) };
      if (c.path === `/v1/extractions/${JOB_ID}/result`) return { body: { ...RESULT, status: "queued" } };
      return undefined;
    });
    renderAt("/extractions");
    await user.click(await screen.findByRole("button", { name: "Batch" }));
    await user.type(screen.getByLabelText(/^URLs/), "https://a.example/1\nhttps://internal-thing.example/");
    await user.selectOptions(screen.getByLabelText("Profile"), "news");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Line 2: destination address is not allowed");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    await waitFor(() => expect(window.location.pathname).toBe(`/extractions/${JOB_ID}`));
    const post = calls.filter((c) => c.method === "POST").at(-1)!;
    expect(post.body).toMatchObject({ urls: ["https://a.example/1", "https://internal-thing.example/"], profile: "news" });
    expect(await screen.findByRole("heading", { name: "Extraction job" })).toBeInTheDocument();
  });
});

describe("job page", () => {
  it("polls while running and stops at a terminal status", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let n = 0;
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/extractions/${JOB_ID}`) {
        n++;
        return { body: n < 3 ? job("running", 1, 0) : job("partially_succeeded") };
      }
      if (c.path === `/v1/extractions/${JOB_ID}/result`) return { body: RESULT };
      return undefined;
    });
    renderAt(`/extractions/${JOB_ID}`);
    expect(await screen.findByText("Updating automatically…")).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
      await vi.advanceTimersByTimeAsync(2100);
    });
    await waitFor(() => expect(screen.getByText("Partly succeeded")).toBeInTheDocument());
    const polls = calls.filter((c) => c.path === `/v1/extractions/${JOB_ID}`).length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(calls.filter((c) => c.path === `/v1/extractions/${JOB_ID}`).length).toBe(polls);
    expect(screen.queryByText("Updating automatically…")).not.toBeInTheDocument();
  });

  it("shows error details, retries failed URLs and deletes after confirmation", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === `/v1/extractions/${JOB_ID}` && c.method === "DELETE") return { status: 202, body: { job_id: JOB_ID, status: "deleting", message: "ok" } };
      if (c.path === `/v1/extractions/${JOB_ID}/retry`) return { status: 202, body: job("queued", 1, 0) };
      if (c.path === `/v1/extractions/${JOB_ID}`) return { body: job("partially_succeeded") };
      if (c.path === `/v1/extractions/${JOB_ID}/result`) return { body: RESULT };
      if (c.path === "/v1/extractions") return { body: { data: [], page: { limit: 20 } } };
      return undefined;
    });
    renderAt(`/extractions/${JOB_ID}`);
    const table = await screen.findByRole("table", { name: "URLs in this job" });
    expect(within(table).getByText("Not found")).toBeInTheDocument();
    expect(within(table).getByText("origin returned HTTP 404")).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "Rivers rise" })).toHaveAttribute("href", `/extractions/${JOB_ID}/sources/${SRC_OK}`);
    expect(screen.getByRole("link", { name: "Export CSV" })).toHaveAttribute("href", `/api/v1/extractions/${JOB_ID}/download?format=csv`);

    await user.click(screen.getByRole("button", { name: "Retry 1 failed" }));
    expect(await screen.findByText("Failed URLs were queued again.")).toBeInTheDocument();
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/retry"))).toBe(true);

    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("alertdialog");
    expect(dialog).toHaveTextContent("cannot be undone");
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toHaveFocus();
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    await user.click(within(dialog).getByRole("button", { name: "Delete permanently" }));
    await waitFor(() => expect(window.location.pathname).toBe("/extractions"));
    expect(await screen.findByText("The job was cancelled and is being permanently deleted.")).toBeInTheDocument();
  });

  it("shows an error state when the job cannot be loaded", async () => {
    mockApi((c) => signedIn(c) ?? { status: 404, body: { error: { code: "not_found", message: "extraction job not found" }, request_id: "rid-9" } });
    renderAt(`/extractions/${JOB_ID}`);
    expect(await screen.findByText("Not found. It may have been deleted.")).toBeInTheDocument();
    expect(screen.getByText("request rid-9")).toBeInTheDocument();
  });
});

const BASE_RESULT: ExtractionResult = {
  schema_version: "extraction-result/1", job_id: JOB_ID, source_id: SRC_OK, attempt: 1,
  source_url: "https://news.example/a", final_url: "https://news.example/a", redirect_chain: [],
  source_type: "html", content_type: "text/html", status: "succeeded", profile: "news",
  title: "Rivers rise", extracted_text: "<script>alert('x')</script> Record rainfall", text_length: 44,
  text_truncated: false, structured_data: null, metadata: { http_status: 200, language: "en" },
  discovered_links: [
    { url: "https://news.example/b", text: "Next story", rel: null, kind: "anchor" },
    { url: "javascript:alert(1)", text: "evil", rel: null, kind: "anchor" },
  ],
  content_hash: "sha256:" + "a".repeat(64), bytes_fetched: 2048, extraction_timestamp: "2026-11-22T10:00:00Z",
  connector_name: "html", connector_version: "1.0.0", warnings: [{ code: "content_type_mismatch", message: "declared x" }],
  artifacts: [{ name: "raw", href: `/v1/extractions/${JOB_ID}/sources/${SRC_OK}/artifacts/raw`, size_bytes: 2048 }],
};

describe("result preview", () => {
  it("renders untrusted text as text and only safe links", () => {
    const { container } = render(<ResultView r={BASE_RESULT} />);
    expect(screen.getByText(/<script>alert\('x'\)<\/script> Record rainfall/)).toBeInTheDocument();
    expect(container.querySelector("script")).toBeNull();
    const next = screen.getByRole("link", { name: "Next story" });
    expect(next).toHaveAttribute("rel", "noopener noreferrer nofollow");
    expect(screen.queryByRole("link", { name: "evil" })).toBeNull(); // javascript: is not a link
    expect(screen.getByText("evil")).toBeInTheDocument();
    expect(screen.getByText("Content type mismatch")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Original file/ })).toHaveAttribute("href", `/api/v1/extractions/${JOB_ID}/sources/${SRC_OK}/artifacts/raw`);
  });

  it("renders article, product and table data", () => {
    const r: ExtractionResult = {
      ...BASE_RESULT,
      structured_data: {
        article: { headline: "Rivers Rise", author: ["Grace", "Alan"], published_at: "2026-11-03" },
        product: { name: "Trail Runner 2", brand: "FixtureFeet", offers: [{ price: "119.99", currency: "EUR", availability: "InStock" }], images: ["https://shop.example/i.jpg"] },
      },
    };
    const { container } = render(<ResultView r={r} />);
    expect(screen.getByText("Grace, Alan")).toBeInTheDocument();
    expect(screen.getByText("Trail Runner 2")).toBeInTheDocument();
    expect(screen.getByText("119.99")).toBeInTheDocument();
    expect(container.querySelector("img")).toBeNull(); // remote images are linked, not loaded
    expect(screen.getByRole("link", { name: "image 1" })).toHaveAttribute("href", "https://shop.example/i.jpg");

    render(
      <ResultView
        r={{ ...BASE_RESULT, source_type: "csv", structured_data: { row_count: 2, columns: [{ name: "id", type: "integer" }, { name: "name", type: "string" }], rows: [["1", "Widget"], ["2", "Gadget"]] } }}
      />,
    );
    const table = screen.getByRole("table", { name: "CSV rows" });
    expect(within(table).getByText("id (integer)")).toBeInTheDocument();
    expect(within(table).getByText("Gadget")).toBeInTheDocument();
  });

  it("explains missing or truncated text", () => {
    render(<ResultView r={{ ...BASE_RESULT, extracted_text: null, text_length: 900_000, text_truncated: true }} />);
    expect(screen.getByText(/too long to preview here/)).toBeInTheDocument();
  });
});

describe("search", () => {
  it("highlights matches without interpreting HTML", () => {
    const { container } = render(<Highlighted text={'the [[river]] <img src=x onerror="alert(1)"> [[rose]]'} />);
    expect(container.querySelectorAll("mark")).toHaveLength(2);
    expect(container.querySelector("img")).toBeNull();
    expect(container.textContent).toContain('<img src=x onerror="alert(1)">');
  });

  it("searches from the URL, shows hits, empty and validation states", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/search") {
        const q = c.url.searchParams.get("q");
        return q === "rainfall"
          ? { body: { query: q, data: [{ job_id: JOB_ID, source_id: SRC_OK, url: "https://news.example/a", title: "Rivers rise", source_type: "html", snippet: "record [[rainfall]] fell", rank: 0.5, extracted_at: "2026-11-22T10:00:00Z" }], page: { limit: 20 } } }
          : { body: { query: q, data: [], page: { limit: 20 } } };
      }
      return undefined;
    });
    renderAt("/search?q=rainfall&type=html");
    const hit = await screen.findByRole("link", { name: "Rivers rise" });
    expect(hit).toHaveAttribute("href", `/extractions/${JOB_ID}/sources/${SRC_OK}`);
    expect(screen.getByText("rainfall", { selector: "mark" })).toBeInTheDocument();
    expect(calls.find((c) => c.path === "/v1/search")!.url.searchParams.get("source_type")).toBe("html");

    const box = screen.getByRole("searchbox");
    await user.clear(box);
    await user.type(box, "x");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Enter 2 to 200 characters.");
    await user.clear(box);
    await user.type(box, "nothing here");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(await screen.findByText("No results for “nothing here”")).toBeInTheDocument();
  });
});

describe("API keys", () => {
  it("shows a new key once, lists prefixes only and revokes after confirmation", async () => {
    const user = userEvent.setup();
    const keys = [{ key_id: "key_1", name: "ci", prefix: "ssk_abcdefgh", created_at: "2026-11-22T10:00:00Z", last_used_at: null, revoked_at: null as string | null }];
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/auth/keys" && c.method === "POST") {
        keys.push({ key_id: "key_2", name: "nightly", prefix: "ssk_SECRETPF", created_at: "2026-11-22T11:00:00Z", last_used_at: null, revoked_at: null });
        return { status: 201, body: { key: keys[1], token: "ssk_SECRETPF_full_token_value", note: "x" } };
      }
      if (c.path === "/v1/auth/keys") return { body: { data: keys } };
      if (c.path === "/v1/auth/keys/key_1" && c.method === "DELETE") {
        keys[0].revoked_at = "2026-11-22T12:00:00Z";
        return { status: 204 };
      }
      return undefined;
    });
    renderAt("/keys");
    expect(await screen.findByText("ssk_abcdefgh…")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Give the key a name");
    await user.type(screen.getByLabelText("Key name"), "nightly");
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(await screen.findByTestId("new-key")).toHaveTextContent("ssk_SECRETPF_full_token_value");
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByText("ssk_SECRETPF_full_token_value")).toBeNull();

    await user.click(screen.getAllByRole("button", { name: "Revoke" })[0]);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Revoke key" }));
    expect(await screen.findByText("Revoked")).toBeInTheDocument();
  });
});

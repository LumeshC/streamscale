// Test helper: route fetch() by API path to canned JSON responses.
type Handler = (url: URL) => { status?: number; body: unknown; headers?: Record<string, string> } | undefined;

export function mockFetch(handler: Handler) {
  const calls: URL[] = [];
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    calls.push(url);
    if (init?.signal?.aborted) throw new DOMException("aborted", "AbortError");
    const r = handler(url);
    if (!r) return new Response(JSON.stringify({ error: { code: "not_found", message: "no route" } }), { status: 404 });
    return new Response(JSON.stringify(r.body), {
      status: r.status ?? 200,
      headers: { "Content-Type": "application/json", "X-Request-ID": "req-test", ...(r.headers ?? {}) },
    });
  });
  vi.stubGlobal("fetch", fn);
  return { fn, calls };
}

export interface ApiCall {
  method: string;
  path: string; // API path without /api
  url: URL;
  body: unknown;
  headers: Record<string, string>;
}
type Route = (call: ApiCall) => { status?: number; body?: unknown } | undefined;

/** Like mockFetch but routes on method + API path and records bodies/headers. */
export function mockApi(route: Route) {
  const calls: ApiCall[] = [];
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    if (init?.signal?.aborted) throw new DOMException("aborted", "AbortError");
    const call: ApiCall = {
      method: init?.method ?? "GET",
      path: url.pathname.replace(/^\/api/, ""),
      url,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
      headers: (init?.headers as Record<string, string>) ?? {},
    };
    calls.push(call);
    const r = route(call) ?? { status: 404, body: { error: { code: "not_found", message: "no route" } } };
    if (r.status === 204) return new Response(null, { status: 204 });
    return new Response(JSON.stringify(r.body ?? {}), {
      status: r.status ?? 200,
      headers: { "Content-Type": "application/json", "X-Request-ID": "req-test" },
    });
  });
  vi.stubGlobal("fetch", fn);
  return { fn, calls };
}

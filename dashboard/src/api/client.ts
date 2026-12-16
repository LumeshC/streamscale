import type { ApiErrorBody, Page } from "./types";

// All requests go through /api, which the dev server (Vite) and the production
// image (nginx) proxy to analytics-api. Override with VITE_API_BASE if needed.
export const API_BASE: string = import.meta.env.VITE_API_BASE ?? "/api";

/** Client-side cap per request; the API's own budget is 5 s. */
export const REQUEST_TIMEOUT_MS = 8000;

/** An analytics-api error (or a network/timeout failure) in one shape. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number, // 0 = network error / timeout
    readonly code: string,
    readonly requestId?: string,
    readonly details?: { field: string; reason: string }[],
  ) {
    super(message);
    this.name = "ApiError";
  }

  /** Short, user-facing explanation. */
  get userMessage(): string {
    switch (this.code) {
      case "unavailable":
        return "A backend dependency is unavailable.";
      case "timeout":
        return "The request took too long.";
      case "network":
        return "Cannot reach the analytics API.";
      case "invalid_parameter":
        return "The request was rejected as invalid.";
      case "unauthorized":
        return "Please sign in again.";
      case "csrf_failed":
        return "Your session token is out of date. Reload the page and try again.";
      case "rate_limited":
        return "Too many requests. Wait a moment and try again.";
      case "busy":
        return "Too many sign-ins right now. Try again in a few seconds.";
      case "not_found":
        return "Not found. It may have been deleted.";
      case "nothing_to_retry":
        return "There are no failed sources to retry.";
      case "retry_limit":
        return "The failed sources already used the maximum number of attempts.";
      case "site_exists":
        return "This website is already in your list.";
      case "site_limit":
        return "You have reached the maximum number of websites. Delete one first.";
      case "report_running":
        return "A report for this website is still running.";
      case "report_limit":
        return "Too many of your reports are running. Wait until one has finished.";
      case "idempotency_conflict":
        return "This request conflicts with an earlier one.";
      default:
        return "Something went wrong loading this data.";
    }
  }
}

export type Query = Record<string, string | number | undefined>;

export function buildUrl(path: string, query: Query = {}): string {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== "") params.set(k, String(v));
  }
  const qs = params.toString();
  return `${API_BASE}${path}${qs ? `?${qs}` : ""}`;
}

/** Name of the readable CSRF cookie set at sign-in (Phase 8). */
export const CSRF_COOKIE = "ss_csrf";

export function readCookie(name: string): string | undefined {
  if (typeof document === "undefined") return undefined;
  for (const part of document.cookie.split(";")) {
    const [k, ...v] = part.trim().split("=");
    if (k === name) return decodeURIComponent(v.join("="));
  }
  return undefined;
}

/** Fired when the API answers 401: the session is missing or expired. */
export const UNAUTHORIZED_EVENT = "streamscale:unauthorized";

interface RequestOptions {
  method?: string;
  query?: Query;
  body?: unknown;
  signal?: AbortSignal;
  timeoutMs?: number;
}

/**
 * Call analytics-api and parse JSON. Combines the caller's abort signal
 * (unmount / superseded refresh) with a timeout, and turns every failure into
 * an ApiError carrying the API's error envelope when there is one.
 * State-changing requests send the CSRF token from the ss_csrf cookie.
 */
export async function request<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const { method = "GET", query = {}, body, signal, timeoutMs = REQUEST_TIMEOUT_MS } = opts;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(new DOMException("timeout", "TimeoutError")), timeoutMs);
  const onAbort = () => ctrl.abort(signal?.reason);
  signal?.addEventListener("abort", onAbort);
  const headers: Record<string, string> = { Accept: "application/json" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (method !== "GET" && method !== "HEAD") {
    const csrf = readCookie(CSRF_COOKIE);
    if (csrf) headers["X-CSRF-Token"] = csrf;
  }
  try {
    let res: Response;
    try {
      res = await fetch(buildUrl(path, query), {
        method,
        signal: ctrl.signal,
        headers,
        credentials: "same-origin",
        body: body === undefined ? undefined : JSON.stringify(body),
      });
    } catch (e) {
      if (signal?.aborted) throw e; // caller cancelled: propagate AbortError untouched
      const timedOut = ctrl.signal.reason instanceof DOMException && ctrl.signal.reason.name === "TimeoutError";
      throw timedOut
        ? new ApiError("Request timed out", 0, "timeout")
        : new ApiError("Network error", 0, "network");
    }
    const requestId = res.headers.get("X-Request-ID") ?? undefined;
    if (res.status === 204) return undefined as T;
    let parsed: unknown = null;
    try {
      parsed = await res.json();
    } catch {
      /* non-JSON body (e.g. proxy error page) */
    }
    if (!res.ok) {
      if (res.status === 401 && typeof window !== "undefined") {
        window.dispatchEvent(new CustomEvent(UNAUTHORIZED_EVENT));
      }
      const env = parsed as ApiErrorBody | null;
      if (env?.error) {
        throw new ApiError(env.error.message, res.status, env.error.code, env.request_id ?? requestId, env.error.details);
      }
      // 502/504 from the proxy when analytics-api itself is down.
      const code = res.status === 502 || res.status === 503 || res.status === 504 ? "network" : "internal";
      throw new ApiError(`HTTP ${res.status}`, res.status, code, requestId);
    }
    return parsed as T;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", onAbort);
  }
}

/** GET a JSON resource from analytics-api (analytics sections). */
export function getJSON<T>(path: string, query: Query = {}, signal?: AbortSignal): Promise<T> {
  return request<T>(path, { query, signal });
}

/**
 * Follow keyset pagination (page.next_cursor) and concatenate `data`.
 * `maxPages` bounds the work for very long ranges.
 */
export async function getAllPages<T, R extends { data: T[]; page: Page }>(
  path: string,
  query: Query,
  signal?: AbortSignal,
  maxPages = 5,
): Promise<{ first: R; data: T[]; truncated: boolean }> {
  const first = await getJSON<R>(path, query, signal);
  const data = [...first.data];
  let cursor = first.page.next_cursor;
  let pages = 1;
  while (cursor && pages < maxPages) {
    const next = await getJSON<R>(path, { ...query, cursor }, signal);
    data.push(...next.data);
    cursor = next.page.next_cursor;
    pages++;
  }
  return { first, data, truncated: Boolean(cursor) };
}

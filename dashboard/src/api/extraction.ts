// Typed client for the Phase 7/8 extraction, search and auth endpoints.
// Paths are the API's (/v1/...); the client prefixes /api (nginx/Vite strip it).
import { API_BASE, type Query, request } from "./client";
import type { Page } from "./types";

export type JobStatus = "queued" | "running" | "succeeded" | "partially_succeeded" | "failed";
export type SourceStatus =
  | "pending_dispatch"
  | "queued"
  | "running"
  | "retry_scheduled"
  | "succeeded"
  | "failed"
  | "cancelled";
export type Profile = "auto" | "generic" | "news" | "ecommerce";
export type RenderMode = "auto" | "never" | "always";

export const TERMINAL_JOB: ReadonlySet<string> = new Set(["succeeded", "partially_succeeded", "failed"]);

export const SOURCE_TYPES = [
  "html",
  "html_rendered",
  "rest_api",
  "json",
  "xml",
  "pdf",
  "csv",
  "xlsx",
  "docx",
  "image",
  "zip",
] as const;

export interface User {
  user_id: string;
  email: string;
  role: "admin" | "user";
}

export interface Me {
  principal: string;
  user_id: string | null;
  email: string | null;
  role: string;
  via: "session" | "api_key" | "env_key";
}

export interface SourceError {
  code: string;
  class: "malformed" | "permanent" | "transient" | null;
  message: string | null;
}

export interface Source {
  source_id: string;
  position: number;
  url: string;
  normalized_url: string;
  status: SourceStatus;
  attempts: number;
  max_attempts: number;
  source_type: string | null;
  content_type: string | null;
  final_url: string | null;
  last_error: SourceError | null;
  next_attempt_at: string | null;
  completed_at: string | null;
  result_available: boolean;
}

export interface Job {
  job_id: string;
  status: JobStatus;
  profile: Profile;
  render: RenderMode;
  options: { ocr: boolean };
  source_count: number;
  succeeded_count: number;
  failed_count: number;
  created_at: string;
  updated_at: string;
  completed_at: string | null;
  sources?: Source[];
}

export interface JobList {
  data: Job[];
  page: Page;
}

export interface Artifact {
  name: "raw" | "result" | "text" | "structured";
  size_bytes?: number | null;
  href: string;
}

export interface SourceSummary {
  source_id: string;
  position: number;
  url: string;
  status: SourceStatus;
  source_type: string | null;
  content_type: string | null;
  final_url: string | null;
  attempts: number;
  title: string | null;
  text_excerpt: string | null;
  text_length: number;
  link_count: number;
  warnings_count: number;
  error: SourceError | null;
  result_href: string | null;
  artifacts: Artifact[];
}

export interface JobResult {
  job_id: string;
  status: string;
  sources: SourceSummary[];
}

export interface Link {
  url: string;
  text: string | null;
  rel: string | null;
  kind: string;
}

export interface ExtractionResult {
  schema_version: string;
  job_id: string;
  source_id: string;
  attempt: number;
  source_url: string | null;
  final_url: string | null;
  redirect_chain: { url: string; status: number }[];
  source_type: string;
  content_type: string;
  status: "succeeded" | "partial";
  profile: string;
  title: string | null;
  extracted_text: string | null;
  text_length: number;
  text_truncated: boolean;
  structured_data: Record<string, unknown> | null;
  metadata: Record<string, unknown>;
  discovered_links: Link[];
  content_hash: string;
  bytes_fetched: number;
  extraction_timestamp: string;
  connector_name: string;
  connector_version: string;
  warnings: { code: string; message: string }[];
  artifacts: Artifact[];
}

export interface SearchHit {
  job_id: string;
  source_id: string;
  url: string;
  title: string | null;
  source_type: string;
  snippet: string;
  rank: number;
  extracted_at: string;
}

export interface SearchResponse {
  query: string;
  data: SearchHit[];
  page: Page;
}

export interface ApiKey {
  key_id: string;
  name: string;
  prefix: string;
  created_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
}

export interface SubmitRequest {
  urls: string[];
  profile: Profile;
  render: RenderMode;
  options: { ocr: boolean };
}

/** Browser URL for an API href (artifact/export downloads ride the session cookie). */
export function apiHref(path: string): string {
  return `${API_BASE}${path}`;
}

export const api = {
  me: (signal?: AbortSignal) => request<Me>("/v1/auth/me", { signal }),
  login: (email: string, password: string) =>
    request<{ user: User; csrf_token: string; expires_at: string }>("/v1/auth/login", {
      method: "POST",
      body: { email, password },
    }),
  logout: () => request<void>("/v1/auth/logout", { method: "POST" }),

  listJobs: (query: Query, signal?: AbortSignal) => request<JobList>("/v1/extractions", { query, signal }),
  submit: (body: SubmitRequest) => request<Job>("/v1/extractions", { method: "POST", body }),
  getJob: (id: string, signal?: AbortSignal) => request<Job>(`/v1/extractions/${id}`, { signal }),
  jobResult: (id: string, signal?: AbortSignal) => request<JobResult>(`/v1/extractions/${id}/result`, { signal }),
  sourceResult: (jobId: string, sourceId: string, signal?: AbortSignal) =>
    request<ExtractionResult>(`/v1/extractions/${jobId}/sources/${sourceId}/result`, { signal }),
  retry: (id: string, sourceIds?: string[]) =>
    request<Job>(`/v1/extractions/${id}/retry`, {
      method: "POST",
      body: sourceIds ? { source_ids: sourceIds } : undefined,
    }),
  remove: (id: string) =>
    request<{ job_id: string; status: string; message: string }>(`/v1/extractions/${id}`, { method: "DELETE" }),
  exportHref: (id: string, format: "json" | "csv") => apiHref(`/v1/extractions/${id}/download?format=${format}`),

  search: (query: Query, signal?: AbortSignal) => request<SearchResponse>("/v1/search", { query, signal }),

  listKeys: (signal?: AbortSignal) => request<{ data: ApiKey[] }>("/v1/auth/keys", { signal }),
  createKey: (name: string) =>
    request<{ key: ApiKey; token: string; note: string }>("/v1/auth/keys", { method: "POST", body: { name } }),
  revokeKey: (id: string) => request<void>(`/v1/auth/keys/${id}`, { method: "DELETE" }),
};

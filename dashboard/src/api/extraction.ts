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
  | "cancelled"
  | "waiting";

export type ChangeKind = "first" | "changed" | "unchanged" | "reused";

/** Phase 10 document/version fields of a source. */
export interface VersionInfo {
  document_id?: string | null;
  version?: number | null;
  change_kind?: ChangeKind | null;
  reused_from_source_id?: string | null;
  joined_source_id?: string | null;
}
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

// ---- Phase 9: AI content intelligence ----

export const AI_FEATURES = [
  "summary",
  "entities",
  "classification",
  "topics",
  "keywords",
  "structured",
  "embeddings",
] as const;
export type AIFeature = (typeof AI_FEATURES)[number];
export type RunStatus = "queued" | "running" | "succeeded" | "failed" | "skipped";
export const ACTIVE_RUN: ReadonlySet<string> = new Set(["queued", "running"]);

export interface AIOptions {
  version: number;
  features: AIFeature[];
  schema?: Record<string, unknown>;
  schema_hash?: string;
}

export interface AIRequest {
  features: AIFeature[];
  schema?: Record<string, unknown>;
}

export interface AIRun {
  run_id: string;
  status: RunStatus;
  attempts: number;
  max_attempts: number;
  provider: string;
  model: string;
  prompt_version: string;
  output: Record<string, unknown> | null;
  error: { code: string; class: string | null; message: string | null } | null;
  usage: { model_calls: number; input_tokens: number; output_tokens: number };
  duration_ms: number | null;
  next_attempt_at: string | null;
  created_at: string;
  completed_at: string | null;
}

export type FeatureRuns = Partial<Record<AIFeature, AIRun>>;

export interface SourceAI {
  job_id: string;
  source_id: string;
  url: string;
  status: SourceStatus;
  ai: AIOptions | null;
  features: FeatureRuns;
}

export interface JobAI {
  job_id: string;
  ai: AIOptions | null;
  totals: Record<RunStatus, number>;
  sources: { source_id: string; position: number; url: string; status: SourceStatus; features: FeatureRuns }[];
}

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

export interface Source extends VersionInfo {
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
  ai?: AIOptions | null;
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

export interface SourceSummary extends VersionInfo {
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
  match?: { char_start: number; char_end: number }; // semantic mode only
}

export type SearchMode = "text" | "semantic";

export interface SearchResponse {
  query: string;
  mode?: SearchMode;
  data: SearchHit[];
  page: Page;
}

/** One sign-in of the account (P1-3). */
export interface SignIn {
  current: boolean;
  created_at: string;
  last_active_at: string | null; // to about a minute; null: unknown
  expires_at: string;
  user_agent: string;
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
  ai?: AIRequest;
  refresh?: boolean;
}

export interface DocumentInfo {
  document_id: string;
  canonical_url: string;
  profile: string;
  render: string;
  ocr: boolean;
  config_version: string;
  latest_version: number;
  created_at: string;
  updated_at: string;
  last_checked_at: string | null;
}

export interface ChangeSummary {
  previous_available?: boolean;
  title_changed?: boolean;
  text?: { paragraphs_added: number; paragraphs_removed: number; paragraphs_changed: number; similarity: number };
  metadata?: { added: number; removed: number; changed: number };
  structured?: { added: number; removed: number; changed: number };
  links?: { added: number; removed: number };
}

export interface DocumentVersion {
  version: number;
  normalized_hash: string;
  raw_hash: string;
  extracted_at: string;
  connector_name: string;
  connector_version: string;
  config_version: string;
  normalizer_version: string;
  change_kind: "first" | "changed";
  change_summary: ChangeSummary;
  checks: number;
  last_checked_at: string;
  source_id: string | null;
  job_id: string | null;
  content_available: boolean;
}

export interface Hunk {
  op: "equal" | "delete" | "insert";
  from_start: number;
  to_start: number;
  count: number;
  paragraphs?: string[];
}

export interface KeyedChange {
  key: string;
  from: unknown;
  to: unknown;
}

export interface VersionDiff {
  title: [string | null, string | null] | null;
  unchanged: boolean;
  text: { paragraphs_added: number; paragraphs_removed: number; truncated: boolean; hunks: Hunk[] };
  metadata: { added: number; removed: number; changed: number };
  structured: { added: number; removed: number; changed: number };
  metadata_changes?: KeyedChange[];
  structured_changes?: KeyedChange[];
  links: { added: string[]; removed: string[] };
}

/** Browser URL for an API href (artifact/export downloads ride the session cookie). */
export function apiHref(path: string): string {
  return `${API_BASE}${path}`;
}

// ---- Phase 10.3: operations (admin) ----

export interface DeadLetter {
  id: number;
  topic: string;
  partition: number;
  offset: number;
  original_topic: string | null;
  reason: string;
  failure_class: string | null;
  error: string | null;
  attempts: number | null;
  job_id: string | null;
  source_id: string | null;
  payload_truncated: boolean;
  recorded_at: string;
  status: "open" | "replayed" | "discarded";
  resolved_at: string | null;
  resolved_by: string | null;
  resolution: string | null;
  payload?: unknown;
}

export interface DeadLetterList {
  data: DeadLetter[];
  counts: { status: string; reason: string; count: number }[];
  page: { limit: number; next_cursor: string | null };
}

export interface StaleReport {
  stale_after_s: number;
  jobs: { job_id: string; owner: string; status: string; updated_at: string; sources: Record<string, number> }[];
  events: {
    id: number;
    kind: string;
    job_id: string | null;
    source_id: string | null;
    actor: string;
    detail: Record<string, unknown>;
    created_at: string;
  }[];
}

export interface StorageReport {
  storage: {
    objects: number;
    bytes: number;
    pending_uploads: number;
    being_deleted: number;
    unreferenced: number;
    unreferenced_bytes: number;
    jobs_deleting: number;
    raw_files_expired: number;
    documents: number;
    versions: number;
  };
  retention: { raw_days: number; results_days: number; versions_keep: number; cleanup_interval_s: number; grace_s: number };
  last_cleanup: { at: string; objects_deleted: number; bytes_freed: number; error?: string } | null;
}

/** What the sign-in page may offer (P0-1). */
export interface AuthOptions {
  signup: boolean;
  password_reset: boolean;
}

export const api = {
  me: (signal?: AbortSignal) => request<Me>("/v1/auth/me", { signal }),
  login: (email: string, password: string) =>
    request<{ user: User; csrf_token: string; expires_at: string }>("/v1/auth/login", {
      method: "POST",
      body: { email, password },
    }),
  logout: () => request<void>("/v1/auth/logout", { method: "POST" }),
  // P0-1: account lifecycle.
  authOptions: (signal?: AbortSignal) => request<AuthOptions>("/v1/auth/options", { signal }),
  signup: (email: string, password: string) =>
    request<{ message: string }>("/v1/auth/signup", { method: "POST", body: { email, password } }),
  verifyEmail: (token: string) =>
    request<{ verified: boolean; email: string }>("/v1/auth/verify", { method: "POST", body: { token } }),
  resendVerification: (email: string) =>
    request<{ message: string }>("/v1/auth/verify/resend", { method: "POST", body: { email } }),
  forgotPassword: (email: string) =>
    request<{ message: string }>("/v1/auth/password/forgot", { method: "POST", body: { email } }),
  resetPassword: (token: string, password: string) =>
    request<{ reset: boolean }>("/v1/auth/password/reset", { method: "POST", body: { token, password } }),
  changePassword: (current: string, next: string) =>
    request<void>("/v1/auth/password", { method: "POST", body: { current_password: current, new_password: next } }),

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

  jobAI: (id: string, signal?: AbortSignal) => request<JobAI>(`/v1/extractions/${id}/ai`, { signal }),
  sourceAI: (jobId: string, sourceId: string, signal?: AbortSignal) =>
    request<SourceAI>(`/v1/extractions/${jobId}/sources/${sourceId}/ai`, { signal }),
  requestAI: (id: string, body: AIRequest) =>
    request<{ job_id: string; ai: AIOptions; requested_sources: number; message: string }>(
      `/v1/extractions/${id}/ai`,
      { method: "POST", body },
    ),

  getDocument: (id: string, signal?: AbortSignal) =>
    request<{ document: DocumentInfo; versions: DocumentVersion[] }>(`/v1/documents/${id}`, { signal }),
  compareVersions: (id: string, from: number, to: number, signal?: AbortSignal) =>
    request<{ document_id: string; from: number; to: number; diff: VersionDiff }>(`/v1/documents/${id}/compare`, {
      query: { from, to },
      signal,
    }),

  sessions: (signal?: AbortSignal) => request<{ data: SignIn[] }>("/v1/auth/sessions", { signal }),
  endOtherSessions: () => request<{ ended: number }>("/v1/auth/sessions", { method: "DELETE" }),
  listKeys: (signal?: AbortSignal) => request<{ data: ApiKey[] }>("/v1/auth/keys", { signal }),
  createKey: (name: string) =>
    request<{ key: ApiKey; token: string; note: string }>("/v1/auth/keys", { method: "POST", body: { name } }),
  revokeKey: (id: string) => request<void>(`/v1/auth/keys/${id}`, { method: "DELETE" }),
  refresh: (id: string) => request<Job & { refresh_of: string }>(`/v1/extractions/${id}/refresh`, { method: "POST" }),

  deadLetters: (query: Query, signal?: AbortSignal) => request<DeadLetterList>("/v1/admin/dead-letters", { query, signal }),
  deadLetter: (id: number, signal?: AbortSignal) => request<DeadLetter>(`/v1/admin/dead-letters/${id}`, { signal }),
  replayDeadLetter: (id: number) =>
    request<{ id: number; status: string; mode: string; resolution: string }>(`/v1/admin/dead-letters/${id}/replay`, {
      method: "POST",
    }),
  discardDeadLetter: (id: number, note: string) =>
    request<{ id: number; status: string }>(`/v1/admin/dead-letters/${id}/discard`, {
      method: "POST",
      body: note ? { note } : {},
    }),
  stale: (signal?: AbortSignal) => request<StaleReport>("/v1/admin/stale", { signal }),
  storage: (signal?: AbortSignal) => request<StorageReport>("/v1/admin/storage", { signal }),

  deleteAccount: (password: string, confirm: string) =>
    request<{ deleted: boolean; jobs_deleting: number; documents_deleted: number }>("/v1/me", {
      method: "DELETE",
      body: { password, confirm },
    }),
};

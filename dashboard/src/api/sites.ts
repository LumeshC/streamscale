// Typed client for websites: their reports (Phase 13), visitors (Phase 14) and regular checks (Phase 15.2).
import { type Query, request } from "./client";
import { apiHref } from "./extraction";
import type { Page } from "./types";

export type ReportStatus = "running" | "completed" | "cancelled" | "failed";
export type EndReason = "all_pages_read" | "page_limit" | "time_limit" | "cancelled" | "start_page_failed";
export type Severity = "problem" | "warning" | "info";
export type CheckGroup = "links" | "speed" | "customers" | "search" | "accessibility" | "mobile" | "security";

export interface Check {
  check: string;
  group: CheckGroup;
  severity: Severity;
  title: string;
}

export interface Stats {
  median: number;
  p95: number;
  max: number;
  max_url: string;
}

export interface ReportSummary {
  checked_pages: number;
  severities: Record<Severity, number>;
  checks: (Check & { count: number })[]; // only checks that found something
  response_ms: Stats | null;
  page_bytes: Stats | null;
  external_links: number;
  // Phase 15.1; null or missing in older reports.
  speed?: SpeedPage[] | null;
  customers?: CustomerItem[] | null;
  profile?: Profile | null;
}

/** One simulated visit; null: could not be measured. */
export interface Measurement {
  error_code?: string;
  ttfb_ms: number | null;
  fcp_ms: number | null;
  lcp_ms: number | null;
  lcp_image: string | null;
  cls: number | null;
  load_ms: number | null; // null: did not finish in time
  bytes: number | null;
  requests: number | null;
  bytes_by_type?: Record<string, number>;
  largest_files?: { url: string; type: string; bytes: number }[];
  missing_files: number;
  script_errors: number;
  incomplete: boolean; // StreamScale's own limits kept files away
}

export interface SpeedPage {
  url: string;
  title: string | null;
  phone: Measurement | null;
  desktop: Measurement | null;
  error_code: string | null;
}

export interface CustomerItem {
  item: string;
  state: "found" | "not_found" | "unknown";
  url: string | null;
}

export interface Profile {
  url: string;
  title: string | null;
  description: string | null;
  share_title: string | null;
  share_description: string | null;
  share_image: boolean;
  languages: string[];
  social: string[];
  structured_data: string[];
}

export interface Report {
  report_id: string;
  site_id: string;
  status: ReportStatus;
  end_reason: EndReason | null;
  host: string;
  page_limit: number;
  truncated: boolean;
  pages: {
    found: number;
    read: number;
    redirected: number;
    external: number;
    failed: number;
    not_read: number;
    waiting: number;
    files: number;
  };
  measuring?: boolean; // all pages were read, load times are being measured
  created_at: string;
  updated_at: string;
  completed_at: string | null;
  summary: ReportSummary | null;
}

export interface Site {
  site_id: string;
  url: string;
  host: string;
  name: string;
  created_at: string;
  latest_report: Report | null;
  page_limit: { default: number; max: number };
  tracking: boolean;
  time_zone: string;
  last_visit_at: string | null;
  monitoring?: Monitoring; // missing from an older API
  expected_text?: string | null; // what regular checks look for on the start page
  visits_limited_at?: string | null; // when the daily limit last left out a visit
  visits_spike_at?: string | null; // when one network last sent most of the visits
  business?: string | null; // what the business is, in the owner's words (Phase 15.3)
  verification?: SiteVerification; // P0-2; missing from an older API
}

/** P0-2: whether the user has shown that they control the website. */
export interface SiteVerification {
  status: "verified" | "grace" | "pending";
  method: "dns" | "meta" | "file" | "operator" | null;
  verified_at: string | null;
  grace_until: string | null;
  checked_at: string | null;
  check_error: string | null;
  report_pages: number;
  free_report_used: boolean;
  token: string;
  dns_name: string;
  dns_value: string;
  meta_tag: string;
  file_url: string;
  file_content: string;
}

export interface VerifyAttempt {
  method: "dns" | "meta" | "file";
  found: boolean;
  reason: string;
}

/** Whether the website has every feature (older APIs know no verification). */
export const fullRights = (s: Site) => !s.verification || s.verification.status !== "pending";

export interface Monitoring {
  enabled: boolean;
  state: "off" | "starting" | "up" | "down" | "unknown" | "not_checked";
  down_since: string | null;
  watched_since: string | null;
  last_check_at: string | null;
  http_status: number | null;
  error_code: string | null;
  response_ms: number | null;
  certificate_expires_at: string | null;
  next_report_at: string | null;
}

/** Numbers of checks. Unknown ones say nothing about visitors; those missing up to `possible` were not made. */
export interface Uptime {
  up: number;
  down: number;
  unknown: number;
  possible: number;
  response_ms: number | null;
}

export type UptimePeriod = "24h" | "7d" | "30d";
export type UptimeSlot = Uptime & { from: string; to: string };

export interface Outage {
  started_at: string;
  last_down_at: string;
  ended_at: string | null;
  end_known: boolean;
  checks: number;
  http_status: number | null;
  error_code: string | null;
}

export interface Reliability {
  monitoring: Monitoring;
  interval_seconds: number;
  uptime: Record<UptimePeriod, Uptime>;
  period: UptimePeriod;
  slots: UptimeSlot[];
  outages: Outage[];
}

export interface WeekChange {
  item: "uptime" | "response" | "load_time" | "findings";
  change: "better" | "worse";
  now: number;
  before: number | null;
}

export interface Week {
  from: string;
  to: string;
  report_id: string | null;
  digest: {
    uptime: Uptime;
    before: Uptime | null;
    outages: number;
    down_seconds: number;
    report: { status: string; checked_pages: number; problems: number; warnings: number; compared_with: string | null } | null;
    changes: WeekChange[];
  } | null; // null: its report is still running
}

export interface SiteChange {
  name?: string;
  monitoring?: boolean;
  expected_text?: string;
  time_zone?: string;
  tracking?: boolean;
  new_key?: boolean;
  business?: string;
}

// ---- Phase 15.3: the AI guide of a report ----

export type GuideKind = "plan" | "suggestions" | "answer";
export type GuideStatus = "queued" | "running" | "succeeded" | "failed";

export interface PlanStep {
  check: string;
  title: string;
  severity: Severity;
  count: number;
  examples: string[];
  how: string; // StreamScale's repair steps
  why: string; // written by the AI
}

export interface PlanOutput {
  steps: PlanStep[];
  findings_total: number;
  business: boolean;
}

export interface Suggestion {
  page: string;
  problems: string[];
  current_title: string | null;
  current_description: string | null;
  title: string;
  description: string;
  check_words: string[]; // names and numbers that were seen nowhere on the page
}

export interface AnswerOutput {
  answerable: boolean;
  answer: string;
  based_on: { id: string; title: string; kind: "finding" | "fact" }[];
}

export interface GuideRun<O = unknown> {
  run_id: string;
  kind: GuideKind;
  question: string | null;
  status: GuideStatus;
  attempts: number;
  output: O | null;
  error: { code: string; message: string } | null;
  model: string | null;
  business: string | null;
  stale: boolean; // the business line changed since
  created_at: string;
  completed_at: string | null;
}

export interface Guide {
  plan: GuideRun<PlanOutput> | null;
  suggestions: GuideRun<{ pages: Suggestion[] }> | null;
  questions: GuideRun<AnswerOutput>[];
  questions_left_today: number;
}

export interface Installation {
  tracking: boolean;
  key: string;
  snippet: string | null; // null: this StreamScale has no address for websites
  call_snippet: string;
  last_visit_at: string | null;
}

export interface VisitNumbers {
  page_views: number;
  visitors: number | null; // null: several days that are kept only as daily totals
  returning_visitors: number | null;
}

export interface VisitStats {
  site_id: string;
  time_zone: string;
  from: string; // dates in the website's time zone, both included
  to: string;
  totals: VisitNumbers & { visitors_per_day: number };
  days: (VisitNumbers & { day: string })[];
  active_visitors: number; // last 5 minutes
}

export type VisitDimension =
  | "pages"
  | "entry-pages"
  | "referrers"
  | "sources"
  | "mediums"
  | "campaigns"
  | "countries"
  | "devices"
  | "browsers"
  | "actions";

export interface VisitValue {
  value: string;
  count: number;
  visitors: number | null;
  visitors_per_day?: number;
}

export interface VisitValues {
  from: string;
  to: string;
  data: VisitValue[];
  other: number;
}

export interface Finding extends Check {
  url: string | null; // null: the website as a whole
  details: Record<string, unknown>;
}

export type PageStatus = "pending" | "reading" | "read" | "redirect" | "external" | "failed" | "not_read";

export interface ReportPage {
  url: string;
  kind: "page" | "file" | "sitemap";
  status: PageStatus;
  depth: number | null;
  http_status: number | null;
  final_url: string | null;
  title: string | null;
  fetch_ms: number | null;
  bytes: number | null;
  error_code: string | null;
  links_in: number;
}

export type ChangeKind = "new" | "resolved" | "first_checked" | "not_checked_again";

export interface PageChanges {
  count: number;
  urls: string[];
}

export interface Comparison {
  report_id: string;
  previous: Report | null;
  findings?: Record<ChangeKind, { count: number; findings: (Check & { url: string | null })[] }>;
  unchanged: number;
  added_pages: PageChanges | null; // null: cannot be told
  removed_pages: PageChanges | null;
}

export interface Paged<T> {
  data: T[];
  page: Page;
}

export interface SiteList {
  data: Site[];
  counts_visitors?: boolean; // false: this StreamScale has no address for websites; missing in an older API
}

export const sitesApi = {
  list: (signal?: AbortSignal) => request<SiteList>("/v1/sites", { signal }),
  add: (url: string, name: string, authorized: boolean) =>
    request<Site>("/v1/sites", { method: "POST", body: { url, authorized, ...(name ? { name } : {}) } }),
  get: (id: string, signal?: AbortSignal) => request<Site>(`/v1/sites/${id}`, { signal }),
  change: (id: string, change: SiteChange) => request<Site>(`/v1/sites/${id}`, { method: "PATCH", body: change }),
  installation: (id: string, signal?: AbortSignal) => request<Installation>(`/v1/sites/${id}/installation`, { signal }),
  verify: (id: string) =>
    request<{ site: Site; attempts: VerifyAttempt[] | null }>(`/v1/sites/${id}/verify`, { method: "POST" }),
  stats: (id: string, query: Query, signal?: AbortSignal) => request<VisitStats>(`/v1/sites/${id}/stats`, { query, signal }),
  values: (id: string, dimension: VisitDimension, query: Query, signal?: AbortSignal) =>
    request<VisitValues>(`/v1/sites/${id}/stats/${dimension}`, { query, signal }),
  reliability: (id: string, period: UptimePeriod, signal?: AbortSignal) =>
    request<Reliability>(`/v1/sites/${id}/reliability`, { query: { period }, signal }),
  weeks: (id: string, signal?: AbortSignal) => request<{ data: Week[] }>(`/v1/sites/${id}/weeks`, { signal }),
  removeStats: (id: string) => request<void>(`/v1/sites/${id}/stats`, { method: "DELETE" }),
  remove: (id: string) => request<void>(`/v1/sites/${id}`, { method: "DELETE" }),
  reports: (id: string, signal?: AbortSignal) => request<{ data: Report[] }>(`/v1/sites/${id}/reports`, { signal }),
  start: (id: string, pageLimit: number) =>
    request<Report>(`/v1/sites/${id}/reports`, { method: "POST", body: { page_limit: pageLimit } }),
  cancel: (id: string) => request<Report>(`/v1/reports/${id}/cancel`, { method: "POST" }),
  pages: (id: string, query: Query, signal?: AbortSignal) =>
    request<Paged<ReportPage>>(`/v1/reports/${id}/pages`, { query, signal }),
  findings: (id: string, query: Query, signal?: AbortSignal) =>
    request<Paged<Finding>>(`/v1/reports/${id}/findings`, { query, signal }),
  compare: (id: string, signal?: AbortSignal) => request<Comparison>(`/v1/reports/${id}/compare`, { signal }),
  exportHref: (id: string, query: string) => apiHref(`/v1/reports/${id}/download?${query}`),
  guide: (id: string, signal?: AbortSignal) => request<Guide>(`/v1/reports/${id}/guide`, { signal }),
  askGuide: (id: string, kind: "plan" | "suggestions") =>
    request<GuideRun>(`/v1/reports/${id}/guide`, { method: "POST", body: { kind } }),
  ask: (id: string, question: string) =>
    request<GuideRun<AnswerOutput>>(`/v1/reports/${id}/questions`, { method: "POST", body: { question } }),
};

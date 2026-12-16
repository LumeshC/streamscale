// Typed client for websites: their reports (Phase 13) and visitors (Phase 14).
import { type Query, request } from "./client";
import { apiHref } from "./extraction";
import type { Page } from "./types";

export type ReportStatus = "running" | "completed" | "cancelled" | "failed";
export type EndReason = "all_pages_read" | "page_limit" | "time_limit" | "cancelled" | "start_page_failed";
export type Severity = "problem" | "warning" | "info";
export type CheckGroup = "links" | "search" | "accessibility" | "mobile" | "security";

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
}

export interface SiteChange {
  time_zone?: string;
  tracking?: boolean;
  new_key?: boolean;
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

export const sitesApi = {
  list: (signal?: AbortSignal) => request<{ data: Site[] }>("/v1/sites", { signal }),
  add: (url: string, name: string, authorized: boolean) =>
    request<Site>("/v1/sites", { method: "POST", body: { url, authorized, ...(name ? { name } : {}) } }),
  get: (id: string, signal?: AbortSignal) => request<Site>(`/v1/sites/${id}`, { signal }),
  change: (id: string, change: SiteChange) => request<Site>(`/v1/sites/${id}`, { method: "PATCH", body: change }),
  installation: (id: string, signal?: AbortSignal) => request<Installation>(`/v1/sites/${id}/installation`, { signal }),
  stats: (id: string, query: Query, signal?: AbortSignal) => request<VisitStats>(`/v1/sites/${id}/stats`, { query, signal }),
  values: (id: string, dimension: VisitDimension, query: Query, signal?: AbortSignal) =>
    request<VisitValues>(`/v1/sites/${id}/stats/${dimension}`, { query, signal }),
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
};

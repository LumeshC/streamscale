import { StatusBadge, type Tone } from "../StatusBadge";
import { humanize } from "../../lib/format";

const JOB_TONE: Record<string, Tone> = {
  succeeded: "good",
  partially_succeeded: "warning",
  failed: "critical",
};

const SOURCE_TONE: Record<string, Tone> = {
  succeeded: "good",
  failed: "critical",
  retry_scheduled: "warning",
};

const LABELS: Record<string, string> = {
  partially_succeeded: "Partly succeeded",
  pending_dispatch: "Waiting to dispatch",
  retry_scheduled: "Retry scheduled",
  waiting: "Joined",
};

const CHANGE_LABEL: Record<string, string> = {
  first: "first version",
  changed: "changed",
  unchanged: "unchanged",
  reused: "reused",
};

/** "v3 · changed" for a source with version information, else null. */
export function versionLabel(s: { version?: number | null; change_kind?: string | null }): string | null {
  if (s.version == null && !s.change_kind) return null;
  const v = s.version != null ? `v${s.version}` : "";
  const k = s.change_kind ? (CHANGE_LABEL[s.change_kind] ?? s.change_kind) : "";
  return [v, k].filter(Boolean).join(" · ");
}

export function statusLabel(s: string): string {
  return LABELS[s] ?? humanize(s);
}

export function JobStatusBadge({ status }: { status: string }) {
  return <StatusBadge tone={JOB_TONE[status] ?? "muted"} label={statusLabel(status)} />;
}

export function SourceStatusBadge({ status }: { status: string }) {
  return <StatusBadge tone={SOURCE_TONE[status] ?? "muted"} label={statusLabel(status)} />;
}

export const SOURCE_TYPE_LABEL: Record<string, string> = {
  html: "HTML",
  html_rendered: "HTML (rendered)",
  rest_api: "REST API",
  json: "JSON",
  xml: "XML",
  pdf: "PDF",
  csv: "CSV",
  xlsx: "Excel",
  docx: "Word",
  image: "Image",
  zip: "ZIP",
};

export function typeLabel(t: string | null | undefined): string {
  return t ? (SOURCE_TYPE_LABEL[t] ?? t) : "—";
}

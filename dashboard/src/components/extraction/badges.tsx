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
};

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

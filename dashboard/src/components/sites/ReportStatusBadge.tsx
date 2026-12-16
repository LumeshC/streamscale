import type { Report } from "../../api/sites";
import { StatusBadge, type Tone } from "../StatusBadge";

const ENDED: Record<string, { tone: Tone; label: string }> = {
  all_pages_read: { tone: "good", label: "Complete" },
  page_limit: { tone: "warning", label: "Page limit reached" },
  time_limit: { tone: "warning", label: "Time limit reached" },
  cancelled: { tone: "muted", label: "Cancelled" },
  start_page_failed: { tone: "critical", label: "Start page failed" },
};

/** How far a report got. It says nothing about what the report found. */
export function ReportStatusBadge({ report }: { report: Report }) {
  const s = ENDED[report.end_reason ?? ""] ?? { tone: "muted" as Tone, label: "Running" };
  return <StatusBadge tone={s.tone} label={s.label} />;
}

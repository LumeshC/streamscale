import type { Finding, Severity } from "../../api/sites";
import { formatDateTime, humanize } from "../../lib/format";
import type { Tone } from "../StatusBadge";

export const SEVERITY: Record<Severity, { tone: Tone; label: string }> = {
  problem: { tone: "critical", label: "Problem" },
  warning: { tone: "warning", label: "Warning" },
  info: { tone: "muted", label: "Note" },
};

const ERRORS: Record<string, string> = {
  robots_disallowed: "Blocked by robots.txt",
  robots_unavailable: "robots.txt could not be read",
  redirect_loop: "Redirects never end",
  too_many_redirects: "Too many redirects",
};

/** Why a page was not read, in words; null if the HTTP status already says it. */
export function errorText(code: string | null, httpStatus: number | null): string | null {
  if (!code || (httpStatus !== null && /^http_/.test(code))) return null;
  return ERRORS[code] ?? humanize(code);
}

/** What a finding says beyond its check and page, in words. Unknown details are left out, never guessed. */
export function findingText(f: Finding): string {
  const d = f.details;
  const n = (k: string) => (typeof d[k] === "number" ? (d[k] as number) : null);
  const s = (k: string) => (typeof d[k] === "string" && d[k] !== "" ? (d[k] as string) : null);
  const list = (k: string) => (Array.isArray(d[k]) ? (d[k] as unknown[]).filter((v) => typeof v === "string") : []);
  const parts: (string | null)[] = [];
  switch (f.check) {
    case "broken_page":
      parts.push(n("http_status") !== null ? `HTTP ${n("http_status")}` : null);
      break;
    case "not_checked":
    case "redirect_loop":
      parts.push(n("http_status") !== null ? `HTTP ${n("http_status")}` : null, errorText(s("error_code"), n("http_status")));
      break;
    case "redirect_chain":
      parts.push(`${n("redirects")} redirects`, s("final_url") ? `ends at ${s("final_url")}` : null);
      break;
    case "title_long":
      parts.push(`${n("characters")} characters`, s("title"));
      break;
    case "title_duplicate":
    case "description_duplicate":
      parts.push(`“${s("text") ?? ""}”`, `on ${n("pages")} pages, also ${list("also_on").join(", ")}`);
      break;
    case "heading_multiple":
      parts.push(`${n("headings")} main headings`);
      break;
    case "canonical_elsewhere":
      parts.push(s("canonical"));
      break;
    case "image_alt_missing":
      parts.push(`${n("without_alt")} of ${n("images")} images`);
      break;
    case "insecure_content":
      parts.push(`${n("count")} files, e.g. ${list("examples").join(", ")}`);
      break;
    case "certificate_expiring":
      parts.push(s("expires_at") ? `valid until ${formatDateTime(s("expires_at")!)}` : null);
      break;
    case "http_not_redirected":
      parts.push(s("url"));
      break;
  }
  return parts.filter(Boolean).join(" · ");
}

/** The pages that link to the affected page, and how many more there are. */
export function linkedFrom(f: Finding): { urls: string[]; more: number } {
  const urls = Array.isArray(f.details.linked_from) ? f.details.linked_from.filter((u): u is string => typeof u === "string") : [];
  const total = typeof f.details.links_in === "number" ? f.details.links_in : urls.length;
  return { urls, more: Math.max(0, total - urls.length) };
}

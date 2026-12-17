import type { Finding, Severity } from "../../api/sites";
import { formatBytes, formatDateTime, formatMs, humanize } from "../../lib/format";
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
  render_timeout: "The page did not answer in time",
  render_failed: "The browser could not open the page",
  certificate_expired: "The security certificate has expired",
  certificate_wrong_host: "The security certificate is for another website",
  certificate_unknown: "The issuer of the security certificate is not known to StreamScale",
  tls_failed: "No secure connection was possible",
};

/** Why a page was not read, in words; null if the HTTP status already says it. */
export function errorText(code: string | null, httpStatus: number | null): string | null {
  if (!code || (httpStatus !== null && /^http_/.test(code))) return null;
  return ERRORS[code] ?? (/^http_\d+$/.test(code) ? `HTTP ${code.slice(5)}` : humanize(code));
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
    case "certificate_invalid":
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
    case "phone_slow":
    case "desktop_slow":
      parts.push(
        n("lcp_ms") !== null ? `after ${formatMs(n("lcp_ms"))}; good is up to ${formatMs(n("good_ms"))}` : null,
        s("lcp_image") ? `the image ${s("lcp_image")}` : null,
      );
      break;
    case "layout_shift":
      parts.push(`shift ${n("cls")}; good is up to ${n("good")}`, s("device") === "phone" ? "worst on a phone" : "worst on a computer");
      break;
    case "page_heavy": {
      const f = Array.isArray(d.largest_files) ? (d.largest_files[0] as { url?: unknown; bytes?: unknown } | undefined) : undefined;
      parts.push(
        n("bytes") !== null ? formatBytes(n("bytes")!) : null,
        typeof f?.url === "string" && typeof f.bytes === "number" ? `largest: ${f.url} (${formatBytes(f.bytes)})` : null,
      );
      break;
    }
    case "files_missing": {
      const files = Array.isArray(d.files) ? (d.files as { url?: unknown; http_status?: unknown }[]) : [];
      parts.push(`${n("count")} files`, files.map((f) => `${f.url} (HTTP ${f.http_status})`).join(", "));
      break;
    }
    case "script_errors":
      parts.push(`${n("count")} errors`, list("examples").join("; "));
      break;
    case "phone_overflow":
      parts.push(`${n("content_width")} pixels wide on a screen of ${n("screen_width")}`);
      break;
    case "contact_missing":
      parts.push(`no telephone number, e-mail address, form or contact page on ${n("pages")} pages read`);
      break;
    case "privacy_missing":
      parts.push(`no link to one on ${n("pages")} pages read`);
      break;
    case "text_thin":
      parts.push(`${n("words")} words`);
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

// Client-side URL checks that mirror the API's rules (pkg/netguard), so users
// get immediate feedback. The server stays authoritative.
export const MAX_URLS = 100;
export const MAX_URL_LENGTH = 2048;

export interface UrlProblem {
  index: number; // position in the submitted list
  reason: string;
}

const PRIVATE_V4 = [
  /^0\./, /^10\./, /^127\./, /^169\.254\./, /^192\.168\./, /^172\.(1[6-9]|2\d|3[01])\./, /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./,
];
const INTERNAL_SUFFIX = [".localhost", ".local", ".internal", ".home.arpa", ".localdomain"];

/** Reason the URL would be rejected, or null when it looks acceptable. */
export function urlProblem(raw: string): string | null {
  if (raw.length > MAX_URL_LENGTH) return "URL is too long";
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return "not a valid URL (include http:// or https://)";
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return "only http and https URLs are allowed";
  if (u.username || u.password) return "credentials in URLs are not allowed";
  if (u.port && u.port !== "80" && u.port !== "443") return "only ports 80 and 443 are allowed";
  const host = u.hostname.toLowerCase().replace(/\.$/, "");
  if (host.startsWith("[")) {
    if (host === "[::1]" || /^\[(fc|fd|fe8|fe9|fea|feb)/.test(host) || host.startsWith("[::ffff:")) {
      return "private or loopback addresses are not allowed";
    }
    return null;
  }
  if (/^[\d.]+$/.test(host)) {
    if (!/^\d+\.\d+\.\d+\.\d+$/.test(host)) return "numeric host is not a canonical IP address";
    if (PRIVATE_V4.some((r) => r.test(host)) || host.startsWith("224.") || host === "255.255.255.255") {
      return "private, loopback or reserved addresses are not allowed";
    }
    return null;
  }
  if (host === "localhost" || !host.includes(".") || INTERNAL_SUFFIX.some((s) => host.endsWith(s))) {
    return "internal hostnames are not allowed";
  }
  return null;
}

/** Split a textarea into URLs (one per line), validating each and detecting duplicates. */
export function parseUrlList(text: string): { urls: string[]; problems: UrlProblem[] } {
  const urls = text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
  const problems: UrlProblem[] = [];
  const seen = new Map<string, number>();
  urls.forEach((u, i) => {
    const p = urlProblem(u);
    if (p) {
      problems.push({ index: i, reason: p });
      return;
    }
    const norm = normalizeForDedup(u);
    const prev = seen.get(norm);
    if (prev !== undefined) problems.push({ index: i, reason: `duplicate of line ${prev + 1}` });
    else seen.set(norm, i);
  });
  if (urls.length > MAX_URLS) problems.push({ index: MAX_URLS, reason: `at most ${MAX_URLS} URLs per job` });
  return { urls, problems };
}

function normalizeForDedup(raw: string): string {
  const u = new URL(raw);
  u.hash = "";
  return u.toString();
}

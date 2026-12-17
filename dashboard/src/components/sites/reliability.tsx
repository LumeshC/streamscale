import type { Monitoring, Outage, Site, Uptime, UptimeSlot, WeekChange } from "../../api/sites";
import { formatMs } from "../../lib/format";
import { Link } from "../../lib/router";
import { StatusBadge, type Tone } from "../StatusBadge";
import { errorText } from "./findings";

const STATES: Record<Monitoring["state"], { tone: Tone; label: string }> = {
  off: { tone: "muted", label: "Not watched" },
  starting: { tone: "muted", label: "First check running" },
  up: { tone: "good", label: "Reachable" },
  down: { tone: "critical", label: "Not reachable" },
  unknown: { tone: "warning", label: "Cannot tell" },
  not_checked: { tone: "muted", label: "Not checked lately" },
};

export const monitorLabel = (m: Monitoring | undefined) => STATES[m?.state ?? "off"].label;

export function MonitorBadge({ monitoring }: { monitoring: Monitoring }) {
  return <StatusBadge {...STATES[monitoring.state]} />;
}

const REASONS: Record<string, string> = {
  dns_not_found: "The address of the website does not exist (DNS)",
  upstream_connect_failed: "The server does not accept connections",
  upstream_timeout: "The website did not answer within 20 seconds",
  connection_lost: "The server ended the connection without an answer",
  certificate_expired: "The security certificate has expired",
  certificate_wrong_host: "The security certificate is for another website",
  text_missing: "The page answers, but the text you expect is not on it",
  response_too_large: "The page is too long to look for your text",
  tls_failed: "No secure connection was possible",
  certificate_unknown: "StreamScale does not know the issuer of the security certificate; visitors may see the website all the same",
  no_connection: "StreamScale itself had no connection to the internet",
  checker_unavailable: "StreamScale’s own network access was not ready",
  blocked_destination: "The website leads to an address that StreamScale does not open",
  http_401: "The website asks for a password (HTTP 401)",
  http_403: "The website answers, but refuses StreamScale (HTTP 403)",
  http_407: "The website asks for a sign-in to a proxy (HTTP 407)",
  http_429: "The website answers, but limits StreamScale’s requests (HTTP 429)",
  http_404: "The start page does not exist (HTTP 404)",
};

/** Why a check failed or said nothing, in words. */
export function reason(code: string | null): string | null {
  if (!code) return null;
  if (REASONS[code]) return REASONS[code];
  if (/^http_5\d\d$/.test(code)) return `The server reports an error (HTTP ${code.slice(5)})`;
  if (code.startsWith("egress_") || code.startsWith("proxy_")) return "StreamScale’s own limits stopped the check";
  return errorText(code, null);
}

/** Uptime in percent of the checks that could tell. Rounded down, so that 100 % means no failure at all. */
export function uptimeText(u: Uptime): string {
  const known = u.up + u.down;
  if (known === 0) return "—";
  return u.down === 0 ? "100%" : `${(Math.floor((u.up * 10_000) / known) / 100).toFixed(2)}%`;
}

/** What the percentage rests on. */
export function basis(u: Uptime): string {
  const known = u.up + u.down;
  if (known + u.unknown === 0) return "no checks";
  const parts = [`${known} check${known === 1 ? "" : "s"}`];
  if (u.unknown) parts.push(`${u.unknown} could not tell`);
  const missing = u.possible - known - u.unknown;
  if (missing > 0) parts.push(`${missing} not made`);
  return parts.join(", ");
}

export type SlotState = "up" | "down" | "unknown" | "none";

export const SLOTS: Record<SlotState, string> = {
  up: "Reachable",
  down: "At least one failed check",
  unknown: "Cannot tell",
  none: "Not checked",
};

export function slotState(s: UptimeSlot): SlotState {
  if (s.down) return "down";
  if (s.up) return "up";
  return s.unknown ? "unknown" : "none";
}

export function duration(seconds: number): string {
  const m = Math.round(seconds / 60);
  if (m < 1) return "less than a minute";
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  if (h < 48) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`;
  return h % 24 ? `${Math.floor(h / 24)} days ${h % 24} h` : `${h / 24} days`;
}

export function outageLength(o: Outage, ongoing: boolean): string {
  const until = (end: string) => (Date.parse(end) - Date.parse(o.started_at)) / 1000;
  if (o.ended_at && o.end_known) return duration(until(o.ended_at));
  if (o.ended_at || !ongoing) return `at least ${duration(until(o.last_down_at))}`;
  return `${duration((Date.now() - Date.parse(o.started_at)) / 1000)} so far`;
}

/** Date and time in the website's time zone. */
export function inZone(iso: string, zone: string, options: Intl.DateTimeFormatOptions = {}): string {
  return new Intl.DateTimeFormat("en-GB", {
    day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", timeZone: zone, ...options,
  }).format(new Date(iso));
}

/** One change of a week as a sentence. */
export function changeText(c: WeekChange): string {
  const from = (f: (v: number) => string) => (c.before === null ? "" : `, before ${f(c.before)}`);
  const percent = (v: number) => (v === 100 ? "100%" : `${(Math.floor(v * 100) / 100).toFixed(2)}%`);
  switch (c.item) {
    case "uptime":
      return `Reachable in ${percent(c.now)} of the checks${from(percent)}`;
    case "response":
      return `The server answers in ${formatMs(c.now)}${from(formatMs)}`;
    case "load_time":
      return `The start page shows its main content on a phone after ${formatMs(c.now)}${from(formatMs)}`;
    case "findings":
      return c.change === "worse" ? `${c.now} new finding${c.now === 1 ? "" : "s"}` : `${c.now} finding${c.now === 1 ? "" : "s"} resolved`;
  }
}

/** On the report page: the website cannot be reached right now. */
export function DownNotice({ site }: { site: Site }) {
  const m = site.monitoring;
  if (m?.state !== "down") return null;
  return (
    <div className="notice" role="status">
      <MonitorBadge monitoring={m} /> {m.down_since ? `Since ${inZone(m.down_since, site.time_zone)}. ` : ""}
      {reason(m.error_code)}. <Link to={`/websites/${site.site_id}/reliability`}>See its reliability</Link>
    </div>
  );
}

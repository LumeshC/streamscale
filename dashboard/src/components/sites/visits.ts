// Texts and periods of the visitor statistics.
import type { VisitDimension, VisitValue } from "../../api/sites";

/** Days up to today in the website's time zone. The longest is what daily totals are kept for. */
export const PERIODS = [
  { days: 1, label: "Today" },
  { days: 7, label: "7 days" },
  { days: 30, label: "30 days" },
  { days: 90, label: "90 days" },
  { days: 395, label: "13 months" },
];

export function periodOf(param: string | null): number {
  return PERIODS.find((p) => String(p.days) === param)?.days ?? 7;
}

/** Today's date in a time zone, as YYYY-MM-DD. */
export function todayIn(zone: string, now = new Date()): string {
  const parts = new Intl.DateTimeFormat("en-US", { timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit" }).formatToParts(now);
  const get = (t: string) => parts.find((p) => p.type === t)?.value ?? "";
  return `${get("year")}-${get("month")}-${get("day")}`;
}

/** First day of a period of `days` days that ends on `to`. Dates only, so clock changes do not matter. */
export function firstDay(to: string, days: number): string {
  return new Date(Date.parse(`${to}T00:00:00Z`) - (days - 1) * 86_400_000).toISOString().slice(0, 10);
}

export function formatDay(t: number | string, year = false): string {
  const d = new Date(typeof t === "string" ? `${t}T00:00:00Z` : t);
  return d.toLocaleDateString("en-GB", {
    timeZone: "UTC", day: "numeric", month: "short", ...(year ? { year: "numeric" } : { weekday: "short" }),
  });
}

const countries = new Intl.DisplayNames(["en"], { type: "region" });

export function valueLabel(dimension: VisitDimension, value: string): string {
  if (value === "") return dimension === "countries" ? "Unknown" : dimension === "referrers" ? "Direct or unknown" : "(empty)";
  if (dimension === "countries") {
    try {
      return countries.of(value) ?? value;
    } catch {
      return value; // not a country code
    }
  }
  if (dimension === "devices") return value.charAt(0).toUpperCase() + value.slice(1);
  return value;
}

const plural = (n: number, one: string) => `${n.toLocaleString("en-US", { maximumFractionDigits: 1 })} ${n === 1 ? one : `${one}s`}`;

/** Visitors next to a count; several older days have only an average. */
export function visitorsNote(v: VisitValue): string {
  if (v.visitors !== null) return plural(v.visitors, "visitor");
  return `${plural(v.visitors_per_day ?? 0, "visitor")} a day`;
}

/** All time zones the browser knows, and the website's own. */
export function timeZones(current: string): string[] {
  const all = typeof Intl.supportedValuesOf === "function" ? Intl.supportedValuesOf("timeZone") : [];
  return [...new Set(["UTC", current, ...all])].sort();
}

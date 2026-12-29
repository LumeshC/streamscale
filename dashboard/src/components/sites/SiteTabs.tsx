import { Link } from "../../lib/router";

export function BackLink() {
  return (
    <p className="back">
      <Link to="/websites">← All websites</Link>
    </p>
  );
}

const TABS = [
  { id: "overview", path: "", label: "Overview" },
  { id: "report", path: "/report", label: "Report" },
  { id: "reliability", path: "/reliability", label: "Reliability" },
  { id: "visitors", path: "/visitors", label: "Visitors" },
  { id: "settings", path: "/settings", label: "Settings" },
] as const;

/** The sides of a website: what matters now, what a report found, whether it can be reached, who visits it, its settings. */
export function SiteTabs({ siteId, current }: { siteId: string; current: (typeof TABS)[number]["id"] }) {
  return (
    <nav className="nav site-tabs" aria-label="Website">
      {TABS.map((t) => (
        <Link key={t.id} to={`/websites/${siteId}${t.path}`} aria-current={current === t.id ? "page" : undefined}>
          {t.label}
        </Link>
      ))}
    </nav>
  );
}

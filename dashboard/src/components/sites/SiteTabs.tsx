import { Link } from "../../lib/router";
import { PageTitle } from "../PageTitle";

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

/**
 * The sides of a website: what matters now, what a report found, whether it can be reached, who visits it, its settings.
 * With the page's title, except on the overview, whose title is the website's name.
 */
export function SiteTabs({ siteId, current, name }: { siteId: string; current: (typeof TABS)[number]["id"]; name?: string }) {
  const title = TABS.find((t) => t.id === current)!.label;
  return (
    <>
    <nav className="nav site-tabs" aria-label="Website">
      {TABS.map((t) => (
        <Link key={t.id} to={`/websites/${siteId}${t.path}`} aria-current={current === t.id ? "page" : undefined}>
          {t.label}
        </Link>
      ))}
    </nav>
    {current === "overview" ? null : <PageTitle title={title} of={name} />}
    </>
  );
}

import { Link } from "../../lib/router";

export function BackLink() {
  return (
    <p className="back">
      <Link to="/websites">← All websites</Link>
    </p>
  );
}

/** The two sides of a website: what a report found, and who visits it. */
export function SiteTabs({ siteId, current }: { siteId: string; current: "report" | "visitors" }) {
  return (
    <nav className="nav site-tabs" aria-label="Website">
      <Link to={`/websites/${siteId}`} aria-current={current === "report" ? "page" : undefined}>
        Report
      </Link>
      <Link to={`/websites/${siteId}/visitors`} aria-current={current === "visitors" ? "page" : undefined}>
        Visitors
      </Link>
    </nav>
  );
}

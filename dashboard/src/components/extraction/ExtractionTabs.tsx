import { Link } from "../../lib/router";

/** The two pages of data extraction (P1-3). */
export function ExtractionTabs({ current }: { current: "jobs" | "search" }) {
  return (
    <nav className="nav site-tabs" aria-label="Data extraction">
      <Link to="/extractions" aria-current={current === "jobs" ? "page" : undefined}>
        Jobs
      </Link>
      <Link to="/search" aria-current={current === "search" ? "page" : undefined}>
        Search documents
      </Link>
    </nav>
  );
}

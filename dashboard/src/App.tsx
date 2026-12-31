import { lazy, Suspense } from "react";
import { AuthProvider } from "./auth/AuthContext";
import { PageTitle } from "./components/PageTitle";
import { Shell } from "./components/Shell";
import { matchPath, RouterProvider, useRouter } from "./lib/router";
import { SignInGate } from "./pages/LoginPage";
import { AccountPage } from "./pages/AccountPages";

// Code-split: the pages with charts carry the chart library, the others load
// separately; none loads until it is opened.
// The demo analytics exist only in the development server: Vite leaves this import out of a production build (P1-3).
const AnalyticsPage = import.meta.env.DEV ? lazy(() => import("./pages/AnalyticsPage")) : null;
const VisitorsPage = lazy(() => import("./pages/VisitorsPage"));
const ReliabilityPage = lazy(() => import("./pages/ReliabilityPage"));
const pages = () => import("./pages/extractionRoutes");
const ExtractionsPage = lazy(() => pages().then((m) => ({ default: m.ExtractionsPage })));
const JobPage = lazy(() => pages().then((m) => ({ default: m.JobPage })));
const SearchPage = lazy(() => pages().then((m) => ({ default: m.SearchPage })));
const SourcePage = lazy(() => pages().then((m) => ({ default: m.SourcePage })));
const DocumentPage = lazy(() => pages().then((m) => ({ default: m.DocumentPage })));
const OperationsPage = lazy(() => pages().then((m) => ({ default: m.OperationsPage })));
const WebsitesPage = lazy(() => pages().then((m) => ({ default: m.WebsitesPage })));
const SiteOverviewPage = lazy(() => pages().then((m) => ({ default: m.SiteOverviewPage })));
const SiteSettingsPage = lazy(() => pages().then((m) => ({ default: m.SiteSettingsPage })));
const WebsitePage = lazy(() => pages().then((m) => ({ default: m.WebsitePage })));

function NotFound() {
  return (
    <main className="narrow">
      <div className="state">
        <PageTitle title="Page not found" />
        <small>Use the navigation above.</small>
      </div>
    </main>
  );
}

function PageLoading() {
  return (
    <main className="narrow">
      <div role="status" aria-live="polite">
        <span className="sr-only">Loading page…</span>
      </div>
      <div className="skeleton" style={{ height: 180 }} aria-hidden />
    </main>
  );
}

/** Route table. Rendered for signed-in users only: SignInGate covers every page. */
export function Routes() {
  const { location } = useRouter();
  const path = location.path.replace(/\/+$/, "") || "/";
  if (path === "/" || path === "/websites") return <WebsitesPage />;
  if (AnalyticsPage && path === "/demo-analytics") return <AnalyticsPage />;
  if (path === "/extractions") return <ExtractionsPage />;
  if (path === "/search") return <SearchPage />;
  if (path === "/account" || path === "/keys") return <AccountPage at={path === "/keys" ? "keys" : undefined} />;
  if (path === "/operations") return <OperationsPage />;
  let m = matchPath("/extractions/:jobId/sources/:sourceId", path);
  if (m) return <SourcePage jobId={m.jobId} sourceId={m.sourceId} />;
  m = matchPath("/documents/:documentId", path);
  if (m) return <DocumentPage documentId={m.documentId} />;
  m = matchPath("/websites/:siteId", path);
  // Links to a report from before P1-3 had its ID here.
  if (m) return location.search.get("report") ? <WebsitePage siteId={m.siteId} /> : <SiteOverviewPage siteId={m.siteId} />;
  m = matchPath("/websites/:siteId/report", path);
  if (m) return <WebsitePage siteId={m.siteId} />;
  m = matchPath("/websites/:siteId/settings", path);
  if (m) return <SiteSettingsPage siteId={m.siteId} />;
  m = matchPath("/websites/:siteId/visitors", path);
  if (m) return <VisitorsPage siteId={m.siteId} />;
  m = matchPath("/websites/:siteId/reliability", path);
  if (m) return <ReliabilityPage siteId={m.siteId} />;
  m = matchPath("/extractions/:jobId", path);
  if (m) return <JobPage jobId={m.jobId} />;
  return <NotFound />;
}

export default function App() {
  return (
    <RouterProvider>
      <AuthProvider>
        <Shell>
          <SignInGate>
            <Suspense fallback={<PageLoading />}>
              <Routes />
            </Suspense>
          </SignInGate>
        </Shell>
      </AuthProvider>
    </RouterProvider>
  );
}

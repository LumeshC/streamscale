import { lazy, Suspense } from "react";
import { AuthProvider } from "./auth/AuthContext";
import { Shell } from "./components/Shell";
import { matchPath, RouterProvider, useRouter } from "./lib/router";
import { SignInGate } from "./pages/LoginPage";
import { AccountPage } from "./pages/AccountPages";

// Code-split: the pages with charts carry the chart library, the others load
// separately; none loads until it is opened.
const AnalyticsPage = lazy(() => import("./pages/AnalyticsPage"));
const VisitorsPage = lazy(() => import("./pages/VisitorsPage"));
const ReliabilityPage = lazy(() => import("./pages/ReliabilityPage"));
const pages = () => import("./pages/extractionRoutes");
const ExtractionsPage = lazy(() => pages().then((m) => ({ default: m.ExtractionsPage })));
const JobPage = lazy(() => pages().then((m) => ({ default: m.JobPage })));
const KeysPage = lazy(() => pages().then((m) => ({ default: m.KeysPage })));
const SearchPage = lazy(() => pages().then((m) => ({ default: m.SearchPage })));
const SourcePage = lazy(() => pages().then((m) => ({ default: m.SourcePage })));
const DocumentPage = lazy(() => pages().then((m) => ({ default: m.DocumentPage })));
const OperationsPage = lazy(() => pages().then((m) => ({ default: m.OperationsPage })));
const WebsitesPage = lazy(() => pages().then((m) => ({ default: m.WebsitesPage })));
const WebsitePage = lazy(() => pages().then((m) => ({ default: m.WebsitePage })));

function NotFound() {
  return (
    <main className="narrow">
      <div className="state">
        <strong>Page not found</strong>
        <small>Use the navigation above.</small>
      </div>
    </main>
  );
}

function PageLoading() {
  return (
    <main className="narrow" role="status" aria-live="polite">
      <span className="sr-only">Loading page…</span>
      <div className="skeleton" style={{ height: 180 }} aria-hidden />
    </main>
  );
}

/** Route table. Rendered for signed-in users only: SignInGate covers every page. */
export function Routes() {
  const { location } = useRouter();
  const path = location.path.replace(/\/+$/, "") || "/";
  if (path === "/" || path === "/websites") return <WebsitesPage />;
  if (path === "/demo-analytics") return <AnalyticsPage />;
  if (path === "/extractions") return <ExtractionsPage />;
  if (path === "/search") return <SearchPage />;
  if (path === "/keys") return <KeysPage />;
  if (path === "/account") return <AccountPage />;
  if (path === "/operations") return <OperationsPage />;
  let m = matchPath("/extractions/:jobId/sources/:sourceId", path);
  if (m) return <SourcePage jobId={m.jobId} sourceId={m.sourceId} />;
  m = matchPath("/documents/:documentId", path);
  if (m) return <DocumentPage documentId={m.documentId} />;
  m = matchPath("/websites/:siteId", path);
  if (m) return <WebsitePage siteId={m.siteId} />;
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

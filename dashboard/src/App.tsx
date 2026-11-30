import { lazy, type ReactElement, Suspense } from "react";
import { AuthProvider } from "./auth/AuthContext";
import { Shell } from "./components/Shell";
import { matchPath, RouterProvider, useRouter } from "./lib/router";
import { LoginPage, RequireAuth } from "./pages/LoginPage";

// Code-split: the analytics page carries the chart library, the extraction pages
// are only for signed-in users; neither loads until it is opened.
const AnalyticsPage = lazy(() => import("./pages/AnalyticsPage"));
const pages = () => import("./pages/extractionRoutes");
const ExtractionsPage = lazy(() => pages().then((m) => ({ default: m.ExtractionsPage })));
const JobPage = lazy(() => pages().then((m) => ({ default: m.JobPage })));
const KeysPage = lazy(() => pages().then((m) => ({ default: m.KeysPage })));
const SearchPage = lazy(() => pages().then((m) => ({ default: m.SearchPage })));
const SourcePage = lazy(() => pages().then((m) => ({ default: m.SourcePage })));
const DocumentPage = lazy(() => pages().then((m) => ({ default: m.DocumentPage })));
const OperationsPage = lazy(() => pages().then((m) => ({ default: m.OperationsPage })));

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

/** Route table. Extraction pages require sign-in (decision D2); analytics stays open. */
export function Routes() {
  const { location } = useRouter();
  const path = location.path.replace(/\/+$/, "") || "/";
  if (path === "/") return <AnalyticsPage />;
  if (path === "/login") return <LoginPage next={location.search.get("next") ?? "/extractions"} />;
  const qs = location.search.toString();
  const guarded = (el: ReactElement) => <RequireAuth path={location.path + (qs ? `?${qs}` : "")}>{el}</RequireAuth>;
  if (path === "/extractions") return guarded(<ExtractionsPage />);
  if (path === "/search") return guarded(<SearchPage />);
  if (path === "/keys") return guarded(<KeysPage />);
  if (path === "/operations") return guarded(<OperationsPage />);
  let m = matchPath("/extractions/:jobId/sources/:sourceId", path);
  if (m) return guarded(<SourcePage jobId={m.jobId} sourceId={m.sourceId} />);
  m = matchPath("/documents/:documentId", path);
  if (m) return guarded(<DocumentPage documentId={m.documentId} />);
  m = matchPath("/extractions/:jobId", path);
  if (m) return guarded(<JobPage jobId={m.jobId} />);
  return <NotFound />;
}

export default function App() {
  return (
    <RouterProvider>
      <AuthProvider>
        <Shell>
          <Suspense fallback={<PageLoading />}>
            <Routes />
          </Suspense>
        </Shell>
      </AuthProvider>
    </RouterProvider>
  );
}

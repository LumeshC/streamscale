import type { ReactElement } from "react";
import { AuthProvider } from "./auth/AuthContext";
import { Shell } from "./components/Shell";
import { Toolbar } from "./components/Toolbar";
import { DashboardProvider } from "./hooks/useDashboard";
import { ActiveUsers } from "./sections/ActiveUsers";
import { ConsumerLag } from "./sections/ConsumerLag";
import { EventTypes, Regions } from "./sections/Distribution";
import { Latency } from "./sections/Latency";
import { Payments } from "./sections/Payments";
import { RecentErrors } from "./sections/RecentErrors";
import { Revenue } from "./sections/Revenue";
import { SystemOverview } from "./sections/SystemOverview";
import { Throughput } from "./sections/Throughput";
import { ExtractionsPage } from "./pages/ExtractionsPage";
import { JobPage } from "./pages/JobPage";
import { KeysPage } from "./pages/KeysPage";
import { LoginPage, RequireAuth } from "./pages/LoginPage";
import { SearchPage } from "./pages/SearchPage";
import { SourcePage } from "./pages/SourcePage";
import { matchPath, RouterProvider, useRouter } from "./lib/router";

/** The Phase 6 analytics dashboard (unchanged content; open, no sign-in). */
export function Dashboard() {
  return (
    <>
      <div className="topbar">
        <p className="page-intro">Real-time event analytics</p>
        <Toolbar />
      </div>
      <main className="grid">
        <div className="span-12"><SystemOverview /></div>
        <div className="span-8"><Throughput /></div>
        <div className="span-4"><ConsumerLag /></div>
        <div className="span-6"><Latency /></div>
        <div className="span-6"><ActiveUsers /></div>
        <div className="span-6"><Revenue /></div>
        <div className="span-6"><Payments /></div>
        <div className="span-6"><Regions /></div>
        <div className="span-6"><EventTypes /></div>
        <div className="span-12"><RecentErrors /></div>
      </main>
    </>
  );
}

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

/** Route table. Extraction pages require sign-in (decision D2); analytics stays open. */
export function Routes() {
  const { location } = useRouter();
  const path = location.path.replace(/\/+$/, "") || "/";
  if (path === "/") {
    return (
      <DashboardProvider>
        <Dashboard />
      </DashboardProvider>
    );
  }
  if (path === "/login") return <LoginPage next={location.search.get("next") ?? "/extractions"} />;
  const qs = location.search.toString();
  const guarded = (el: ReactElement) => <RequireAuth path={location.path + (qs ? `?${qs}` : "")}>{el}</RequireAuth>;
  if (path === "/extractions") return guarded(<ExtractionsPage />);
  if (path === "/search") return guarded(<SearchPage />);
  if (path === "/keys") return guarded(<KeysPage />);
  let m = matchPath("/extractions/:jobId/sources/:sourceId", path);
  if (m) return guarded(<SourcePage jobId={m.jobId} sourceId={m.sourceId} />);
  m = matchPath("/extractions/:jobId", path);
  if (m) return guarded(<JobPage jobId={m.jobId} />);
  return <NotFound />;
}

export default function App() {
  return (
    <RouterProvider>
      <AuthProvider>
        <Shell>
          <Routes />
        </Shell>
      </AuthProvider>
    </RouterProvider>
  );
}

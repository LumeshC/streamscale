import { PageTitle } from "../components/PageTitle";
import { useAuth } from "../auth/AuthContext";
import { Toolbar } from "../components/Toolbar";
import { DashboardProvider } from "../hooks/useDashboard";
import { ActiveUsers } from "../sections/ActiveUsers";
import { ConsumerLag } from "../sections/ConsumerLag";
import { EventTypes, Regions } from "../sections/Distribution";
import { Latency } from "../sections/Latency";
import { Payments } from "../sections/Payments";
import { RecentErrors } from "../sections/RecentErrors";
import { Revenue } from "../sections/Revenue";
import { SystemOverview } from "../sections/SystemOverview";
import { Throughput } from "../sections/Throughput";

/** The Phase 6 analytics dashboard (unchanged content). */
export function Dashboard() {
  return (
    <>
      <div className="topbar">
        <p className="page-intro">Demo analytics: generated test events, not visits of a website</p>
        <Toolbar />
      </div>
      <main className="grid">
        <div className="span-12"><PageTitle title="Demo analytics" /></div>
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

/** Admins only (Phase 14.3); the API refuses everybody else as well. */
export default function AnalyticsPage() {
  const { me } = useAuth();
  if (me?.role !== "admin") {
    return (
      <main className="narrow">
        <div className="state">
          <PageTitle title="Demo analytics are for administrators" />
          <small>The visitors of your own websites are under Websites.</small>
        </div>
      </main>
    );
  }
  return (
    <DashboardProvider>
      <Dashboard />
    </DashboardProvider>
  );
}

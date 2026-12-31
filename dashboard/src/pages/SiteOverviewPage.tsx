import { useState } from "react";
import { fullRights, type Report, type Site, sitesApi } from "../api/sites";
import { Card } from "../components/Card";
import { ExternalLink } from "../components/extraction/ResultView";
import { SEVERITY } from "../components/sites/findings";
import { basis, DownNotice, MonitorBadge, uptimeText } from "../components/sites/reliability";
import { ReportStatusBadge } from "../components/sites/ReportStatusBadge";
import { hideSetup, setupHidden, setupSteps } from "../components/sites/setup";
import { SetupChecklist } from "../components/sites/SetupChecklist";
import { BackLink, SiteTabs } from "../components/sites/SiteTabs";
import { VerifyNotice } from "../components/sites/Verification";
import { firstDay, todayIn } from "../components/sites/visits";
import { PageTitle } from "../components/PageTitle";
import { ErrorState, LoadingState } from "../components/States";
import { StatTile } from "../components/StatTile";
import { StatusBadge } from "../components/StatusBadge";
import { backoffDelay, useResource } from "../hooks/useResource";
import { formatAgo, formatCount, formatDateTime } from "../lib/format";
import { Link } from "../lib/router";

/** P1-3: a website at a glance: what is left to set up, what to fix first, and the latest numbers. */
export function SiteOverviewPage({ siteId }: { siteId: string }) {
  const [hidden, setHidden] = useState(() => setupHidden(siteId));
  const state = useResource(
    async (signal) => {
      const [site, installation] = await Promise.all([
        sitesApi.get(siteId, signal),
        // Only tells whether visitors can be counted here; the page works without it.
        sitesApi.installation(siteId, signal).catch(() => null),
      ]);
      return { site, collector: installation === null || installation.snippet !== null };
    },
    siteId,
    (d, polls) => {
      if (!d) return null;
      if (d.site.latest_report?.status === "running") return backoffDelay(polls);
      return d.site.last_visit_at ? 60_000 : 15_000;
    },
  );
  if (state.loading) {
    return (
      <main>
        <LoadingState height={320} label="Loading website" />
      </main>
    );
  }
  if (!state.data) {
    return (
      <main>
        <BackLink />
        <PageTitle title="Website" />
        {state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      </main>
    );
  }
  const { site, collector } = state.data;
  const steps = setupSteps(site, collector);
  const left = steps.some((s) => s.state === "open" || s.state === "waiting");
  const hide = (h: boolean) => {
    hideSetup(siteId, h);
    setHidden(h);
  };
  const report = site.latest_report;
  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <SiteTabs siteId={siteId} current="overview" />
        <DownNotice site={site} />
        {hidden || !left ? <VerifyNotice site={site} /> : null}
        <div className="page-head">
          <PageTitle title={site.name} />
          <ExternalLink href={site.url} />
          {left && hidden ? (
            <button className="btn btn-ghost" onClick={() => hide(false)}>
              Show the setup steps
            </button>
          ) : null}
        </div>
        {state.error ? (
          <div className="stale-note" role="status">
            Showing last good data: {state.error.userMessage}
          </div>
        ) : null}
        {left && !hidden ? (
          <SetupChecklist site={site} steps={steps} onChanged={state.reload} onHide={() => hide(true)} />
        ) : null}
      </div>
      {report?.summary?.checked_pages ? (
        <div className="span-12">
          <FixFirst key={report.report_id} report={report} />
        </div>
      ) : null}
      <div className="span-4">
        <ReportCard site={site} />
      </div>
      <div className="span-4">
        <ReliabilityCard site={site} />
      </div>
      <div className="span-4">
        <VisitorsCard site={site} collector={collector} />
      </div>
    </main>
  );
}

const TOP = 3;
const RANK = { problem: 0, warning: 1, info: 2 };

/** The first steps of the AI plan if the owner had one made, otherwise the most serious findings. */
function FixFirst({ report }: { report: Report }) {
  const base = `/websites/${report.site_id}/report`;
  const guide = useResource((signal) => sitesApi.guide(report.report_id, signal), report.report_id);
  const plan = guide.data?.plan?.status === "succeeded" ? guide.data.plan.output : null;
  const found = [...(report.summary?.checks ?? [])]
    .filter((c) => c.severity !== "info")
    .sort((a, b) => RANK[a.severity] - RANK[b.severity] || b.count - a.count);
  if (guide.loading) return <LoadingState height={160} label="Loading what to fix first" />;
  const items = plan
    ? plan.steps.slice(0, TOP).map((s) => ({ id: s.check, severity: s.severity, title: s.title, count: s.count, text: s.how }))
    : found.slice(0, TOP).map((c) => ({ id: c.check, severity: c.severity, title: c.title, count: c.count, text: null }));
  return (
    <Card
      title="What to fix first"
      subtitle={
        plan
          ? "From the plan of the AI guide"
          : `The most serious findings of the report of ${formatDateTime(report.completed_at ?? report.updated_at)}`
      }
      id="fix-first"
    >
      {items.length === 0 ? (
        <p>The report found no problems and no warnings.</p>
      ) : (
        <ol className="fix-first">
          {items.map((i) => (
            <li key={i.id}>
              <StatusBadge {...SEVERITY[i.severity]} />
              <div>
                <strong>{i.title}</strong>{" "}
                <span className="muted">{i.count === 1 ? "in 1 place" : `in ${formatCount(i.count)} places`}</span>
                {i.text ? <p>{i.text}</p> : null}
              </div>
            </li>
          ))}
        </ol>
      )}
      <div className="row wrap actions">
        <Link to={base} className="btn">
          See the affected pages
        </Link>
        {!plan && items.length > 0 && guide.data ? (
          <span className="muted">The report also has an AI guide that explains how to fix them.</span>
        ) : null}
      </div>
    </Card>
  );
}

function ReportCard({ site }: { site: Site }) {
  const r = site.latest_report;
  const s = r?.summary?.checked_pages ? r.summary : null;
  return (
    <Card
      title="Report"
      subtitle={r ? formatDateTime(r.created_at) : undefined}
      id="ov-report"
      className="fill"
      actions={r ? <ReportStatusBadge report={r} /> : undefined}
    >
      {s ? (
        <div className="tiles">
          <StatTile label="Problems" value={formatCount(s.severities.problem)} />
          <StatTile label="Warnings" value={formatCount(s.severities.warning)} />
          <StatTile label="Pages checked" value={formatCount(s.checked_pages)} />
        </div>
      ) : (
        <p className="muted">{!r ? "None yet." : r.status === "running" ? "Being made now." : "Nothing could be checked."}</p>
      )}
      <p className="card-link">
        <Link to={`/websites/${site.site_id}/report`}>{r ? "Open the report" : "Go to reports"}</Link>
      </p>
    </Card>
  );
}

function ReliabilityCard({ site }: { site: Site }) {
  const m = site.monitoring;
  const on = Boolean(m?.enabled);
  const state = useResource(async (signal) => (on ? sitesApi.reliability(site.site_id, "7d", signal) : null), `${site.site_id} ${on}`, () =>
    on ? 60_000 : null,
  );
  const u = state.data?.uptime["7d"];
  return (
    <Card
      title="Reliability"
      subtitle={m?.last_check_at ? `Last check ${formatAgo(new Date(m.last_check_at))}` : undefined}
      id="ov-reliability"
      className="fill"
      actions={m && on ? <MonitorBadge monitoring={m} /> : undefined}
    >
      {!on ? (
        <p className="muted">
          {fullRights(site) ? "Nobody is watching for outages yet." : "Outages are watched once the website is verified."}
        </p>
      ) : u ? (
        <div className="tiles">
          <StatTile label="Reachable, 7 days" value={uptimeText(u)} sub={basis(u)} />
        </div>
      ) : state.error ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : (
        <LoadingState height={80} label="Loading reliability" />
      )}
      <p className="card-link">
        <Link to={`/websites/${site.site_id}/reliability`}>{on ? "See outages" : "About outage checks"}</Link>
      </p>
    </Card>
  );
}

function VisitorsCard({ site, collector }: { site: Site; collector: boolean }) {
  const on = site.last_visit_at !== null;
  const state = useResource(
    async (signal) => {
      if (!on) return null;
      const to = todayIn(site.time_zone);
      return sitesApi.stats(site.site_id, { from: firstDay(to, 7), to }, signal);
    },
    `${site.site_id} ${site.time_zone} ${on}`,
    () => (on ? 60_000 : null),
  );
  const t = state.data?.totals;
  return (
    <Card
      title="Visitors"
      subtitle={site.last_visit_at ? `Last visit ${formatAgo(new Date(site.last_visit_at))}` : undefined}
      id="ov-visitors"
      className="fill"
    >
      {!on ? (
        <p className="muted">{collector ? "No visits counted yet." : "This StreamScale cannot count visitors yet."}</p>
      ) : t ? (
        <div className="tiles">
          <StatTile label="Page views, 7 days" value={formatCount(t.page_views)} />
          {t.visitors !== null ? <StatTile label="Visitors, 7 days" value={formatCount(t.visitors)} sub="who agreed to the cookie" /> : null}
        </div>
      ) : state.error ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : (
        <LoadingState height={80} label="Loading visitors" />
      )}
      <p className="card-link">
        <Link to={`/websites/${site.site_id}/visitors`}>{on ? "See where they come from" : "How to count visitors"}</Link>
      </p>
    </Card>
  );
}

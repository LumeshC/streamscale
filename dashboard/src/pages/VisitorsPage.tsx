import { useState } from "react";
import { type Installation, type Site, sitesApi, type VisitDimension, type VisitStats } from "../api/sites";
import { Card } from "../components/Card";
import { BarList } from "../components/charts/BarList";
import { TimeSeriesChart } from "../components/charts/TimeSeriesChart";
import { DataTable } from "../components/DataTable";
import { ExternalLink } from "../components/extraction/ResultView";
import { InstallSteps } from "../components/sites/Installation";
import { BackLink, SiteTabs } from "../components/sites/SiteTabs";
import { firstDay, formatDay, PERIODS, periodOf, todayIn, valueLabel, visitorsNote } from "../components/sites/visits";
import { VisitSettings } from "../components/sites/VisitSettings";
import { PageTitle } from "../components/PageTitle";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { StatTile } from "../components/StatTile";
import { type View, ViewToggle } from "../components/ViewToggle";
import { useResource } from "../hooks/useResource";
import { formatAgo, formatCount, formatRate } from "../lib/format";
import { useRouter } from "../lib/router";

const STATS_EVERY = 30_000;

/** Who visits a website (Phase 14.3); until the first visit, how to connect it. ?days= selects the period. */
export default function VisitorsPage({ siteId }: { siteId: string }) {
  const state = useResource(
    async (signal) => {
      const [site, installation] = await Promise.all([sitesApi.get(siteId, signal), sitesApi.installation(siteId, signal)]);
      return { site, installation };
    },
    siteId,
    (d) => (d && !d.site.last_visit_at ? 5000 : STATS_EVERY),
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
        <PageTitle title="Visitors" />
        {state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      </main>
    );
  }
  const { site, installation } = state.data;
  const visited = site.last_visit_at !== null;
  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <SiteTabs siteId={siteId} current="visitors" name={site.name} />
        {!site.tracking ? (
          <div className="notice" role="note">
            Counting is switched off: new visits are ignored. You can switch it on again under Settings.
          </div>
        ) : null}
        {site.visits_limited_at && Date.now() - Date.parse(site.visits_limited_at) < 7 * 86_400_000 ? (
          <div className="notice" role="note">
            More visits arrived than StreamScale stores per day, last {formatAgo(new Date(site.visits_limited_at))}. The others are missing
            from the statistics. If that is far more than you expect, somebody may be sending false visits; a new key under Settings may stop it.
          </div>
        ) : null}
        {site.visits_spike_at && Date.now() - Date.parse(site.visits_spike_at) < 7 * 86_400_000 ? (
          <div className="notice" role="note">
            At least half of the visits within an hour came from one network, last {formatAgo(new Date(site.visits_spike_at))}. That can be a
            test, an office or school, or somebody sending false visits. They are all counted. If you do not know the reason, treat these
            days with care; a new key under Settings stops programs that use the old one.
          </div>
        ) : null}
        {visited ? null : <Connect site={site} installation={installation} />}
      </div>
      {visited ? <Statistics site={site} /> : null}
      <div className="span-12">
        <VisitSettings site={site} installation={installation} showInstall={visited} onChanged={state.reload} />
      </div>
    </main>
  );
}

function Connect({ site, installation }: { site: Site; installation: Installation }) {
  return (
    <Card title={`Count the visitors of ${site.name}`} subtitle={<ExternalLink href={site.url} />} id="connect">
      <InstallSteps installation={installation} host={site.host} />
      {installation.snippet && site.tracking ? (
        <p className="muted" role="status">
          Waiting for the first visit. This page updates by itself; open your website to try it. A browser that sends “Do Not
          Track” is not counted.
        </p>
      ) : null}
    </Card>
  );
}

function Statistics({ site }: { site: Site }) {
  const { location, navigate } = useRouter();
  const days = periodOf(location.search.get("days"));
  const state = useResource(
    (signal) => {
      const to = todayIn(site.time_zone);
      return sitesApi.stats(site.site_id, { from: firstDay(to, days), to }, signal);
    },
    `${site.site_id} ${site.time_zone} ${days}`,
    () => STATS_EVERY,
  );
  const cards: { title: string; options: { dimension: VisitDimension; label: string }[]; empty: string }[] = [
    {
      title: "Pages",
      options: [
        { dimension: "pages", label: "All" },
        { dimension: "entry-pages", label: "Entry" },
      ],
      empty: "No page views",
    },
    { title: "Referring websites", options: [{ dimension: "referrers", label: "" }], empty: "No visits from outside" },
    { title: "Countries", options: [{ dimension: "countries", label: "" }], empty: "No page views" },
    {
      title: "Technology",
      options: [
        { dimension: "devices", label: "Devices" },
        { dimension: "browsers", label: "Browsers" },
      ],
      empty: "No page views",
    },
    {
      title: "Campaigns",
      options: [
        { dimension: "sources", label: "Source" },
        { dimension: "mediums", label: "Medium" },
        { dimension: "campaigns", label: "Campaign" },
      ],
      empty: "No visits with utm_ parameters",
    },
    { title: "Actions", options: [{ dimension: "actions", label: "" }], empty: "No actions" },
  ];
  return (
    <>
      <div className="span-12">
        <Card
          title={`Visitors of ${site.name}`}
          subtitle={`Days in ${site.time_zone} · last visit ${formatAgo(new Date(site.last_visit_at ?? 0))}`}
          id="visitors"
          actions={
            <div className="segmented" role="group" aria-label="Period">
              {PERIODS.map((p) => (
                <button
                  key={p.days}
                  aria-pressed={p.days === days}
                  onClick={() => navigate(`/websites/${site.site_id}/visitors?days=${p.days}`, { replace: true })}
                >
                  {p.label}
                </button>
              ))}
            </div>
          }
        >
          {state.loading ? (
            <LoadingState height={340} label="Loading statistics" />
          ) : !state.data ? (
            state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null
          ) : (
            <>
              {state.error ? (
                <div className="stale-note" role="status">
                  Showing last good data: {state.error.userMessage}
                </div>
              ) : null}
              <Summary stats={state.data} />
            </>
          )}
        </Card>
      </div>
      {cards.map((c) => (
        <div className="span-6" key={c.title}>
          <Values site={site} days={days} {...c} />
        </div>
      ))}
    </>
  );
}

function Summary({ stats }: { stats: VisitStats }) {
  const [view, setView] = useState<View>("chart");
  const t = stats.totals;
  const several = stats.days.length > 1;
  const day = (d: number | string) => formatDay(d, stats.from.slice(0, 4) !== stats.to.slice(0, 4));
  return (
    <>
      <div className="tiles">
        <StatTile label="Page views" value={formatCount(t.page_views)} sub="everybody" />
        {t.visitors !== null ? (
          <>
            <StatTile label="Visitors" value={formatCount(t.visitors)} sub="who agreed to the cookie" />
            <StatTile label="Returning visitors" value={formatCount(t.returning_visitors)} sub="had been there before" />
          </>
        ) : (
          <StatTile label="Visitors per day" value={formatRate(t.visitors_per_day)} sub="average; who agreed to the cookie" />
        )}
        <StatTile label="Now" value={formatCount(stats.active_visitors)} sub="visitors in the last 5 minutes" />
      </div>
      {several ? (
        <>
          <div className="row actions visits-head">
            <h3 className="subhead">Per day</h3>
            <ViewToggle view={view} onChange={setView} label="Visits per day" />
          </div>
          {view === "chart" ? (
            <TimeSeriesChart
              ariaLabel={`Page views and visitors per day from ${day(stats.from)} to ${day(stats.to)}`}
              data={stats.days.map((d) => ({ t: Date.parse(`${d.day}T00:00:00Z`), views: d.page_views, visitors: d.visitors }))}
              series={[
                { key: "views", label: "Page views", color: "var(--series-1)", format: formatCount },
                { key: "visitors", label: "Visitors", color: "var(--series-2)", format: formatCount },
              ]}
              yTick={formatCount}
              xLabel={day}
            />
          ) : (
            <DataTable
              caption="Visits per day"
              cards={false}
              rows={[...stats.days].reverse()}
              rowKey={(d) => d.day}
              columns={[
                { key: "day", header: "Day", render: (d) => day(d.day) },
                { key: "views", header: "Page views", numeric: true, render: (d) => formatCount(d.page_views) },
                { key: "visitors", header: "Visitors", numeric: true, render: (d) => formatCount(d.visitors) },
                { key: "returning", header: "Returning", numeric: true, render: (d) => formatCount(d.returning_visitors) },
              ]}
            />
          )}
        </>
      ) : null}
      {t.visitors === null ? (
        <p className="footnote">
          For more than the last 7 days there is no total of visitors: their identifiers are deleted after 7 days, and adding up
          the days would count the same person several times. Today’s numbers are up to a minute
          old here.
        </p>
      ) : null}
    </>
  );
}

const LIMITS = [10, 100, 1000];

/** The most frequent values of one kind; some cards switch between kinds. */
function Values({
  site,
  days,
  title,
  options,
  empty,
}: {
  site: Site;
  days: number;
  title: string;
  options: { dimension: VisitDimension; label: string }[];
  empty: string;
}) {
  const [dimension, setDimension] = useState(options[0].dimension);
  const [limit, setLimit] = useState(LIMITS[0]);
  const state = useResource(
    (signal) => {
      const to = todayIn(site.time_zone);
      return sitesApi.values(site.site_id, dimension, { from: firstDay(to, days), to, limit }, signal);
    },
    `${site.site_id} ${site.time_zone} ${days} ${dimension} ${limit}`,
    () => 2 * STATS_EVERY,
  );
  const id = `visits-${options[0].dimension}`;
  const v = state.data;
  const total = v ? v.data.reduce((n, x) => n + x.count, v.other) : 0;
  const next = LIMITS.find((l) => l > limit);
  const name = options.find((o) => o.dimension === dimension)?.label;
  return (
    <Card
      title={title}
      id={id}
      className="fill"
      actions={
        options.length > 1 ? (
          <div className="segmented" role="group" aria-label={title}>
            {options.map((o) => (
              <button
                key={o.dimension}
                aria-pressed={o.dimension === dimension}
                onClick={() => {
                  setDimension(o.dimension);
                  setLimit(LIMITS[0]);
                }}
              >
                {o.label}
              </button>
            ))}
          </div>
        ) : undefined
      }
    >
      {state.loading ? (
        <LoadingState height={200} label={`Loading ${title.toLowerCase()}`} />
      ) : !v ? (
        state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null
      ) : v.data.length === 0 ? (
        <EmptyState title={empty} hint="In this period" />
      ) : (
        <>
          {state.error ? (
            <div className="stale-note" role="status">
              Showing last good data: {state.error.userMessage}
            </div>
          ) : null}
          <div className="values">
            <BarList
              ariaLabel={name ? `${title}: ${name}` : title}
              unit={dimension === "actions" ? "times" : "page views"}
              items={v.data.map((x) => ({
                key: x.value,
                label: valueLabel(dimension, x.value),
                value: x.count,
                share: total ? x.count / total : 0,
                note: visitorsNote(x),
              }))}
            />
          </div>
          {v.other > 0 ? <p className="footnote">All others: {formatCount(v.other)}</p> : null}
          {v.data.length === limit && v.other > 0 && next ? (
            <div className="load-more">
              <button className="btn" onClick={() => setLimit(next)}>
                Show more
              </button>
            </div>
          ) : null}
        </>
      )}
      {dimension === "countries" ? (
        <p className="footnote">
          <a href="https://db-ip.com" target="_blank" rel="noreferrer">
            IP Geolocation by DB-IP
          </a>
        </p>
      ) : null}
    </Card>
  );
}

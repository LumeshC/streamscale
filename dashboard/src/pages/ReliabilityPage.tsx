import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { fullRights, type Reliability, type Site, sitesApi, type UptimePeriod, type UptimeSlot, type Week } from "../api/sites";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { ExternalLink } from "../components/extraction/ResultView";
import {
  basis, changeText, duration, inZone, MonitorBadge, outageLength, reason, SLOTS, type SlotState, slotState, uptimeText,
} from "../components/sites/reliability";
import { BackLink, SiteTabs } from "../components/sites/SiteTabs";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { StatTile } from "../components/StatTile";
import { StatusBadge } from "../components/StatusBadge";
import { type View, ViewToggle } from "../components/ViewToggle";
import { useResource } from "../hooks/useResource";
import { formatAgo, formatMs } from "../lib/format";
import { Link, useRouter } from "../lib/router";

const PERIODS: { key: UptimePeriod; label: string }[] = [
  { key: "24h", label: "24 hours" },
  { key: "7d", label: "7 days" },
  { key: "30d", label: "30 days" },
];
const CERT_WARNING_DAYS = 14;

/** Whether a website can be reached (Phase 15.2). ?period= selects the period of the strip. */
export default function ReliabilityPage({ siteId }: { siteId: string }) {
  const { location } = useRouter();
  const period = PERIODS.find((p) => p.key === location.search.get("period"))?.key ?? "24h";
  const state = useResource(
    async (signal) => {
      const [site, reliability, weeks] = await Promise.all([
        sitesApi.get(siteId, signal),
        sitesApi.reliability(siteId, period, signal),
        sitesApi.weeks(siteId, signal),
      ]);
      return { site, reliability, weeks: weeks.data };
    },
    siteId,
    (d) => {
      const m = d?.reliability.monitoring;
      if (!d || m?.state === "starting" || d.weeks.some((w) => !w.digest)) return 5000;
      return m?.enabled ? 60_000 : null;
    },
    period,
  );
  const d = state.data;
  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <SiteTabs siteId={siteId} current="reliability" name={d?.site.name} />
        {state.loading ? <LoadingState height={320} label="Loading reliability" /> : null}
        {state.error && !d ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
        {state.error && d ? (
          <div className="stale-note" role="status">
            Showing last good data: {state.error.userMessage}
          </div>
        ) : null}
        {d ? <Overview site={d.site} data={d.reliability} onChanged={state.reload} /> : null}
      </div>
      {d ? (
        <>
          <div className="span-12">
            <Outages site={d.site} data={d.reliability} />
          </div>
          <div className="span-12">
            <Weeks site={d.site} data={d.reliability} weeks={d.weeks} />
          </div>
        </>
      ) : null}
    </main>
  );
}

function Overview({ site, data, onChanged }: { site: Site; data: Reliability; onChanged: () => void }) {
  const m = data.monitoring;
  const minutes = Math.round(data.interval_seconds / 60);
  const checked = data.uptime["30d"].possible > 0;
  return (
    <Card title={`Reliability of ${site.name}`} subtitle={<ExternalLink href={site.url} />} id="reliability" actions={<Switch site={site} on={m.enabled} onChanged={onChanged} />}>
      {m.enabled ? (
        <p>
          <MonitorBadge monitoring={m} />{" "}
          <span className="muted">
            {m.down_since ? `Since ${inZone(m.down_since, site.time_zone)}. ` : ""}
            {m.state === "down" || m.state === "unknown" ? `${reason(m.error_code)}. ` : ""}
            {m.last_check_at ? `Last check ${formatAgo(new Date(m.last_check_at))}. ` : ""}
            {m.state === "not_checked" ? "StreamScale is not checking right now, so nothing is known about this moment." : ""}
          </span>
        </p>
      ) : (
        <p className="muted">
          Switch the checks on and StreamScale opens the start page every {minutes} minutes, notes when it cannot be reached, and makes a
          report every Monday night that says what got better or worse. Only for websites that are yours.
        </p>
      )}
      {m.enabled ? <ExpectedText key={site.expected_text ?? ""} site={site} onChanged={onChanged} /> : null}
      {checked ? <Numbers site={site} data={data} /> : null}
      <p className="muted">
        Checks run only while StreamScale runs: the time in between stays “not checked” and never counts as an outage. Each check
        comes from this one place, so a problem of only some visitors can go unseen. A failed check is repeated after 20 seconds and
        counts only if it fails again.
      </p>
    </Card>
  );
}

function Switch({ site, on, onChanged }: { site: Site; on: boolean; onChanged: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const change = async () => {
    setBusy(true);
    setError(null);
    try {
      await sitesApi.change(site.site_id, { monitoring: !on });
      onChanged();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };
  if (!on && !fullRights(site)) {
    return (
      <span className="muted">
        Regular checks need a verified website. <Link to={`/websites/${site.site_id}/settings`}>Verify it</Link>
      </span>
    );
  }
  return (
    <>
      <button className={`btn${on ? "" : " btn-primary"}`} disabled={busy} onClick={() => void change()}>
        {on ? "Stop checking" : "Check regularly"}
      </button>
      {error ? (
        <span className="field-error" role="alert">
          {error.userMessage}
        </span>
      ) : null}
    </>
  );
}

/** An error page can answer like a good one. A text that only the good page has tells them apart. */
function ExpectedText({ site, onChanged }: { site: Site; onChanged: () => void }) {
  const saved = site.expected_text ?? "";
  const [text, setText] = useState(saved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const save = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await sitesApi.change(site.site_id, { expected_text: text.trim() });
      onChanged();
    } catch (err) {
      setError(err instanceof ApiError ? err : new ApiError(String(err), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="row wrap expected-text" onSubmit={(e) => void save(e)}>
      <label className="field inline grow">
        <span>Text that must be on the start page (optional)</span>
        <input value={text} maxLength={200} placeholder="e.g. the name of your shop" onChange={(e) => setText(e.target.value)} />
      </label>
      <button type="submit" className="btn" disabled={busy || text.trim() === saved}>
        Save
      </button>
      {error ? (
        <span className="field-error" role="alert">
          {error.userMessage}
        </span>
      ) : null}
    </form>
  );
}

function Numbers({ site, data }: { site: Site; data: Reliability }) {
  const { navigate } = useRouter();
  const [view, setView] = useState<View>("chart");
  const cert = data.monitoring.certificate_expires_at;
  const days = cert ? Math.floor((Date.parse(cert) - Date.now()) / 86_400_000) : null;
  const label = PERIODS.find((p) => p.key === data.period)?.label ?? data.period;
  return (
    <>
      <div className="tiles">
        {PERIODS.map((p) => (
          <StatTile key={p.key} label={`Reachable, ${p.label}`} value={uptimeText(data.uptime[p.key])} sub={basis(data.uptime[p.key])} />
        ))}
        <StatTile label={`Answer time, ${label}`} value={formatMs(data.uptime[data.period].response_ms)} sub="Median until the answer begins" />
        {cert && days !== null ? (
          <StatTile
            label="Security certificate"
            value={days < 0 ? "Expired" : `${days} day${days === 1 ? "" : "s"}`}
            sub={
              days < CERT_WARNING_DAYS ? (
                <StatusBadge tone={days < 0 ? "critical" : "warning"} label={days < 0 ? "Renew it now" : "Renew it soon"} />
              ) : (
                `valid until ${inZone(cert, site.time_zone, { year: "numeric", hour: undefined, minute: undefined })}`
              )
            }
          />
        ) : null}
      </div>
      <div className="row wrap" style={{ marginTop: 16, justifyContent: "space-between" }}>
        <div className="segmented" role="group" aria-label="Period">
          {PERIODS.map((p) => (
            <button
              key={p.key}
              aria-pressed={p.key === data.period}
              onClick={() => navigate(`/websites/${site.site_id}/reliability?period=${p.key}`, { replace: true })}
            >
              {p.label}
            </button>
          ))}
        </div>
        <ViewToggle view={view} onChange={setView} label="Checks over time" />
      </div>
      {view === "chart" ? <Strip slots={data.slots} zone={site.time_zone} label={label} /> : <SlotTable slots={data.slots} zone={site.time_zone} />}
    </>
  );
}

function Strip({ slots, zone, label }: { slots: UptimeSlot[]; zone: string; label: string }) {
  const count = (s: SlotState) => slots.filter((x) => slotState(x) === s).length;
  const states: SlotState[] = ["up", "down", "unknown", "none"];
  const summary = states
    .filter((s) => count(s) > 0)
    .map((s) => `${SLOTS[s].toLowerCase()}: ${count(s)}`)
    .join(", ");
  return (
    <>
      <div className="uptime-strip" role="img" aria-label={`Last ${label} in ${slots.length} parts. ${summary}. The table view lists them.`}>
        {slots.map((s) => {
          const state = slotState(s);
          return (
            <span key={s.from} title={`${inZone(s.from, zone)} – ${inZone(s.to, zone)}\n${SLOTS[state]}: ${counts(s)}`}>
              <i className={`slot-${state}`} />
            </span>
          );
        })}
      </div>
      <div className="strip-axis" aria-hidden>
        <span>{slots[0] ? inZone(slots[0].from, zone) : ""}</span>
        <span>now ({zone})</span>
      </div>
      <ul className="strip-legend">
        {states.map((s) => (
          <li key={s}>
            <span aria-hidden>
              <i className={`slot-${s}`} />
            </span>
            {SLOTS[s]}
          </li>
        ))}
      </ul>
    </>
  );
}

const counts = (s: UptimeSlot) =>
  s.up + s.down + s.unknown === 0 ? "no checks" : `${s.up} succeeded, ${s.down} failed${s.unknown ? `, ${s.unknown} could not tell` : ""}`;

function SlotTable({ slots, zone }: { slots: UptimeSlot[]; zone: string }) {
  return (
    <DataTable
      caption="Checks over time"
      rows={[...slots].reverse()}
      rowKey={(s) => s.from}
      columns={[
        { key: "from", header: "From", render: (s) => inZone(s.from, zone) },
        { key: "state", header: "Result", render: (s) => SLOTS[slotState(s)] },
        { key: "up", header: "Succeeded", numeric: true, render: (s) => s.up },
        { key: "down", header: "Failed", numeric: true, render: (s) => s.down },
        { key: "unknown", header: "Cannot tell", numeric: true, render: (s) => s.unknown },
        { key: "ms", header: "Answer time", numeric: true, render: (s) => formatMs(s.response_ms) },
      ]}
    />
  );
}

function Outages({ site, data }: { site: Site; data: Reliability }) {
  const down = data.monitoring.state === "down";
  return (
    <Card title="Outages" subtitle={`Newest first, times in ${site.time_zone}. Kept 13 months.`} id="outages">
      {data.outages.length === 0 ? (
        <EmptyState
          title="No outages"
          hint={data.uptime["30d"].possible > 0 ? "No check has failed twice in a row." : "Nothing has been checked yet."}
        />
      ) : (
        <DataTable
          caption="Outages"
          rows={data.outages}
          rowKey={(o) => o.started_at}
          columns={[
            { key: "start", header: "Noticed", render: (o) => inZone(o.started_at, site.time_zone, { year: "numeric" }) },
            {
              key: "end",
              header: "Reachable again",
              render: (o) => (o.ended_at && o.end_known ? inZone(o.ended_at, site.time_zone) : o.ended_at || !down ? "Not known: no checks" : "Not yet"),
            },
            { key: "length", header: "Length", render: (o) => outageLength(o, down) },
            { key: "why", header: "Reason", render: (o) => reason(o.error_code) ?? "—" },
            { key: "checks", header: "Failed checks", numeric: true, render: (o) => o.checks },
          ]}
        />
      )}
    </Card>
  );
}

function Weeks({ site, data, weeks }: { site: Site; data: Reliability; weeks: Week[] }) {
  const zone = site.time_zone;
  const next = data.monitoring.next_report_at;
  const day = (iso: string) => inZone(iso, zone, { hour: undefined, minute: undefined });
  return (
    <Card title="Week by week" subtitle={next ? `Next report: ${inZone(next, zone, { weekday: "long" })} (${zone})` : "Weekly reports are off"} id="weeks">
      {weeks.length === 0 ? (
        <EmptyState title="No weekly report yet" hint={next ? "The first one comes with the date above." : "They come with the regular checks."} />
      ) : (
        <DataTable
          caption="Weekly summaries"
          maxHeight={560}
          rows={weeks}
          rowKey={(w) => w.from}
          columns={[
            // The last day of the week, not the Monday after it.
            { key: "week", header: "Week", render: (w) => `${day(w.from)} – ${day(new Date(Date.parse(w.to) - 1000).toISOString())}` },
            { key: "changes", header: "What changed", render: (w) => <Changes week={w} /> },
            {
              key: "uptime",
              header: "Reachable",
              render: (w) => (w.digest ? `${uptimeText(w.digest.uptime)} (${basis(w.digest.uptime)})` : "—"),
            },
            {
              key: "outages",
              header: "Outages",
              render: (w) => (!w.digest ? "—" : w.digest.outages ? `${w.digest.outages}, ${duration(w.digest.down_seconds)}` : "none"),
            },
            {
              key: "report",
              header: "Report",
              render: (w) => {
                const r = w.digest?.report;
                const text = r ? `${r.problems} problems, ${r.warnings} warnings` : w.digest ? "none" : "running";
                return w.report_id ? <Link to={`/websites/${site.site_id}/report?report=${w.report_id}`}>{text}</Link> : text;
              },
            },
          ]}
        />
      )}
    </Card>
  );
}

function Changes({ week }: { week: Week }) {
  const d = week.digest;
  if (!d) return <span className="muted">The report is still running.</span>;
  if (d.changes.length === 0) {
    const first = !d.before && !d.report?.compared_with;
    return <span className="muted">{first ? "Nothing to compare with yet" : "Nothing worth mentioning"}</span>;
  }
  return (
    <ul className="week-changes">
      {d.changes.map((c) => (
        <li key={`${c.item} ${c.change}`}>
          <StatusBadge tone={c.change === "better" ? "good" : "warning"} label={c.change === "better" ? "Better" : "Worse"} /> {changeText(c)}
        </li>
      ))}
    </ul>
  );
}

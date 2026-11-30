// Phase 10.3: admin operations: dead letters (replay / discard), stale jobs and recent
// recoveries, storage. Payloads and errors are untrusted text: rendered as React text only.
import { useState } from "react";
import { ApiError } from "../api/client";
import { api, type DeadLetter } from "../api/extraction";
import { useAuth } from "../auth/AuthContext";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { Confirm } from "../components/extraction/Confirm";
import { StatTile } from "../components/StatTile";
import { StatusBadge } from "../components/StatusBadge";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatCount, formatDateTime } from "../lib/format";
import { Link } from "../lib/router";

const STATUSES = ["open", "replayed", "discarded", "all"] as const;

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(v < 10 ? 1 : 0)} ${units[i]}`;
}

function DeadLetters() {
  const [status, setStatus] = useState<(typeof STATUSES)[number]>("open");
  const state = useResource((signal) => api.deadLetters({ status, limit: 100 }, signal), status);
  const [acting, setActing] = useState<{ dl: DeadLetter; action: "replay" | "discard" } | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [error, setError] = useState<ApiError | null>(null);

  const run = async () => {
    if (!acting) return;
    setBusy(true);
    setError(null);
    try {
      if (acting.action === "replay") {
        const r = await api.replayDeadLetter(acting.dl.id);
        setNotice(`Dead letter ${r.id} replayed: ${r.resolution}`);
      } else {
        await api.discardDeadLetter(acting.dl.id, "");
        setNotice(`Dead letter ${acting.dl.id} discarded.`);
      }
      setActing(null);
      state.reload();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
      setActing(null);
    } finally {
      setBusy(false);
    }
  };

  const open = state.data?.counts.filter((c) => c.status === "open") ?? [];
  return (
    <Card
      title="Dead letters"
      subtitle="Messages that could not be processed (extraction.dlq, intelligence.dlq)"
      id="dead-letters"
      actions={
        <label className="field inline">
          <span>Show</span>
          <select className="select" value={status} onChange={(e) => setStatus(e.target.value as typeof status)}>
            {STATUSES.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
      }
    >
      {open.length ? (
        <p className="hint">
          Open by reason: {open.map((c) => `${c.reason} ${formatCount(c.count)}`).join(" · ")}
        </p>
      ) : null}
      {notice ? (
        <div className="notice" role="status">
          {notice}
        </div>
      ) : null}
      {error ? <ErrorState error={error} /> : null}
      {acting ? (
        <Confirm
          title={acting.action === "replay" ? `Replay dead letter ${acting.dl.id}?` : `Discard dead letter ${acting.dl.id}?`}
          body={
            acting.action === "replay"
              ? acting.dl.source_id
                ? "The failed URL is queued again with a fresh attempt budget. Fix the cause first."
                : "The original message is published again to its topic."
              : "The dead letter is marked as discarded and kept for the record. Nothing is retried."
          }
          confirmLabel={acting.action === "replay" ? "Replay" : "Discard"}
          busy={busy}
          onConfirm={() => void run()}
          onCancel={() => setActing(null)}
        />
      ) : null}
      {state.loading ? (
        <LoadingState height={120} />
      ) : !state.data ? (
        state.error ? (
          <ErrorState error={state.error} onRetry={state.reload} />
        ) : null
      ) : !state.data.data.length ? (
        <EmptyState title={status === "open" ? "No open dead letters" : "Nothing here"} />
      ) : (
        <DataTable<DeadLetter>
          caption="Dead letters"
          maxHeight={480}
          rows={state.data.data}
          rowKey={(d) => d.id}
          columns={[
            { key: "id", header: "ID", numeric: true, render: (d) => d.id },
            { key: "at", header: "Recorded", render: (d) => formatDateTime(d.recorded_at) },
            { key: "reason", header: "Reason", render: (d) => <code>{d.reason}</code> },
            { key: "error", header: "Error", render: (d) => d.error ?? "—" },
            {
              key: "job",
              header: "Job",
              render: (d) =>
                d.job_id && d.source_id ? (
                  <Link to={`/extractions/${d.job_id}/sources/${d.source_id}`}>source</Link>
                ) : (
                  <span className="muted">{d.topic}</span>
                ),
            },
            {
              key: "status",
              header: "Status",
              render: (d) =>
                d.status === "open" ? (
                  <div className="row">
                    <button className="btn" onClick={() => setActing({ dl: d, action: "replay" })}>
                      Replay
                    </button>
                    <button className="btn btn-ghost" onClick={() => setActing({ dl: d, action: "discard" })}>
                      Discard
                    </button>
                  </div>
                ) : (
                  <StatusBadge
                    tone={d.status === "replayed" ? "good" : "muted"}
                    label={d.status}
                    detail={[d.resolution, d.resolved_by].filter(Boolean).join(" · ")}
                  />
                ),
            },
          ]}
        />
      )}
    </Card>
  );
}

function Stale() {
  const state = useResource((signal) => api.stale(signal), "stale");
  if (state.loading) return <LoadingState height={120} />;
  if (!state.data) return state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null;
  const { jobs, events, stale_after_s } = state.data;
  return (
    <Card
      title="Stale jobs"
      subtitle={`Queued or running with no change for ${Math.round(stale_after_s / 60)} minutes`}
      id="stale"
    >
      <p className="hint">
        The sweeper re-dispatches URLs whose message was lost; jobs listed here still need attention.
      </p>
      {!jobs.length ? (
        <EmptyState title="No stale jobs" />
      ) : (
        <DataTable
          caption="Stale jobs"
          rows={jobs}
          rowKey={(j) => j.job_id}
          columns={[
            { key: "job", header: "Job", render: (j) => <code>{j.job_id}</code> },
            { key: "status", header: "Status", render: (j) => j.status },
            { key: "since", header: "Unchanged since", render: (j) => formatDateTime(j.updated_at) },
            {
              key: "sources",
              header: "URLs",
              render: (j) =>
                Object.entries(j.sources)
                  .map(([k, v]) => `${k} ${v}`)
                  .join(" · "),
            },
          ]}
        />
      )}
      <h3 className="subhead">Recent recoveries and actions</h3>
      {!events.length ? (
        <p className="muted">None yet.</p>
      ) : (
        <DataTable
          caption="Recent reliability events"
          rows={events}
          rowKey={(e) => e.id}
          columns={[
            { key: "at", header: "When", render: (e) => formatDateTime(e.created_at) },
            { key: "kind", header: "What", render: (e) => <code>{e.kind}</code> },
            { key: "actor", header: "By", render: (e) => e.actor },
            {
              key: "job",
              header: "Job",
              render: (e) => (e.job_id ? <Link to={`/extractions/${e.job_id}`}>open</Link> : "—"),
            },
          ]}
        />
      )}
    </Card>
  );
}

function Storage() {
  const state = useResource((signal) => api.storage(signal), "storage");
  if (state.loading) return <LoadingState height={120} />;
  if (!state.data) return state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null;
  const { storage: s, retention: r, last_cleanup: c } = state.data;
  const keep = (n: number, unit: string) => (n > 0 ? `${n} ${unit}` : "keep");
  return (
    <Card title="Storage" subtitle="Stored files and the cleanup job" id="storage">
      <div className="tiles">
        <StatTile label="Stored files" value={formatCount(s.objects)} sub={formatBytes(s.bytes)} />
        <StatTile
          label="Unreferenced"
          value={formatCount(s.unreferenced)}
          sub={`${formatBytes(s.unreferenced_bytes)} · deleted after the grace period`}
        />
        <StatTile label="Documents" value={formatCount(s.documents)} sub={`${formatCount(s.versions)} versions`} />
        <StatTile label="Jobs being deleted" value={formatCount(s.jobs_deleting)} />
      </div>
      <p className="hint">
        Retention: raw files {keep(r.raw_days, "days")} · results {keep(r.results_days, "days")} · versions{" "}
        {r.versions_keep > 0 ? `newest ${r.versions_keep}` : "keep"}. Cleanup every {Math.round(r.cleanup_interval_s / 60)}{" "}
        min, grace {Math.round(r.grace_s / 60)} min.{" "}
        {c
          ? c.error
            ? `Last cleanup ${formatDateTime(c.at)} failed: ${c.error}`
            : `Last cleanup ${formatDateTime(c.at)}: ${c.objects_deleted} files, ${formatBytes(c.bytes_freed)} freed.`
          : "No cleanup has run in this API process yet."}
      </p>
    </Card>
  );
}

/** Admin-only operations view. */
export function OperationsPage() {
  const { me } = useAuth();
  if (me?.role !== "admin") {
    return (
      <main className="narrow">
        <div className="state">
          <strong>Operations are for administrators</strong>
          <small>Ask an administrator if you need something replayed.</small>
        </div>
      </main>
    );
  }
  return (
    <main className="grid">
      <div className="span-12">
        <DeadLetters />
      </div>
      <div className="span-12">
        <Stale />
      </div>
      <div className="span-12">
        <Storage />
      </div>
    </main>
  );
}

import { useEffect, useState } from "react";
import { ApiError } from "../api/client";
import { api, type Job, type JobList, TERMINAL_JOB } from "../api/extraction";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { JobStatusBadge } from "../components/extraction/badges";
import { ExtractionTabs } from "../components/extraction/ExtractionTabs";
import { SubmitForm } from "../components/extraction/SubmitForm";
import { PageTitle } from "../components/PageTitle";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatCount, formatDateTime } from "../lib/format";
import { Link, useRouter } from "../lib/router";

const STATUS_FILTERS = [
  { value: "", label: "All statuses" },
  { value: "queued", label: "Queued" },
  { value: "running", label: "Running" },
  { value: "succeeded", label: "Succeeded" },
  { value: "partially_succeeded", label: "Partly succeeded" },
  { value: "failed", label: "Failed" },
];

const anyActive = (jobs: Job[] | undefined) => Boolean(jobs?.some((j) => !TERMINAL_JOB.has(j.status)));

function Overview() {
  // The 100 most recent jobs; refreshed every 10 s while any is still running.
  const state = useResource(
    (signal) => api.listJobs({ limit: 100 }, signal),
    "overview",
    (d) => (anyActive(d?.data) ? 10_000 : null),
  );
  const jobs = state.data?.data ?? [];
  const sources = jobs.reduce((n, j) => n + j.source_count, 0);
  const ok = jobs.reduce((n, j) => n + j.succeeded_count, 0);
  const failed = jobs.reduce((n, j) => n + j.failed_count, 0);
  const active = jobs.filter((j) => !TERMINAL_JOB.has(j.status)).length;
  return (
    <Card title="Overview" subtitle="Your 100 most recent jobs" id="ext-overview">
      {state.loading ? (
        <LoadingState height={88} />
      ) : state.error && !state.data ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : (
        <div className="tiles">
          <Tile label="Jobs" value={formatCount(jobs.length)} sub={active ? `${active} in progress` : "none in progress"} />
          <Tile label="URLs" value={formatCount(sources)} />
          <Tile label="Succeeded" value={formatCount(ok)} sub={sources ? `${Math.round((ok / sources) * 100)}%` : undefined} />
          <Tile label="Failed" value={formatCount(failed)} />
        </div>
      )}
    </Card>
  );
}

function Tile({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div className="tile">
      <div className="tile-label">{label}</div>
      <div className="tile-value">{value}</div>
      {sub ? <div className="tile-sub">{sub}</div> : null}
    </div>
  );
}

function toIso(date: string, endOfDay: boolean): string | undefined {
  if (!date) return undefined;
  const d = new Date(`${date}T00:00:00`);
  if (Number.isNaN(d.getTime())) return undefined;
  if (endOfDay) d.setDate(d.getDate() + 1);
  return d.toISOString();
}

function History() {
  const [status, setStatus] = useState("");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const [more, setMore] = useState<Job[]>([]);
  // Cursor after the extra pages; undefined = continue from the first page's cursor.
  const [moreCursor, setMoreCursor] = useState<string | null | undefined>(undefined);
  const [moreError, setMoreError] = useState<ApiError | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const query = { limit: 20, status: status || undefined, created_from: toIso(from, false), created_to: toIso(to, true) };
  const key = JSON.stringify(query);
  const state = useResource<JobList>(
    (signal) => api.listJobs(query, signal),
    key,
    (d) => (anyActive(d?.data) ? 5000 : null),
  );
  // New filters start over; background refreshes only update the first page.
  useEffect(() => {
    setMore([]);
    setMoreCursor(undefined);
  }, [key]);
  const cursor = moreCursor === undefined ? state.data?.page.next_cursor : (moreCursor ?? undefined);
  const seen = new Set((state.data?.data ?? []).map((j) => j.job_id));
  const rows = [...(state.data?.data ?? []), ...more.filter((j) => !seen.has(j.job_id))];

  const loadMore = async () => {
    if (!cursor) return;
    setLoadingMore(true);
    setMoreError(null);
    try {
      const next = await api.listJobs({ ...query, cursor });
      setMore((m) => [...m, ...next.data]);
      setMoreCursor(next.page.next_cursor ?? null);
    } catch (e) {
      setMoreError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setLoadingMore(false);
    }
  };

  return (
    <Card title="History" subtitle="Updates automatically while jobs are running" id="ext-history">
      <div className="row wrap filters">
        <label className="field inline">
          <span>Status</span>
          <select className="select" value={status} onChange={(e) => setStatus(e.target.value)}>
            {STATUS_FILTERS.map((f) => (
              <option key={f.value} value={f.value}>
                {f.label}
              </option>
            ))}
          </select>
        </label>
        <label className="field inline">
          <span>From</span>
          <input type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
        </label>
        <label className="field inline">
          <span>To</span>
          <input type="date" value={to} onChange={(e) => setTo(e.target.value)} />
        </label>
      </div>
      {state.loading ? (
        <LoadingState height={160} />
      ) : state.error && !state.data ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : rows.length === 0 ? (
        <EmptyState
          title={status || from || to ? "No jobs match these filters" : "No extraction jobs yet"}
          hint={status || from || to ? "Clear the filters to see all jobs." : "Submit a URL above to start."}
        />
      ) : (
        <div className={state.refreshing ? "is-refreshing" : undefined} aria-busy={state.refreshing}>
          <DataTable
            caption="Extraction jobs"
            maxHeight={520}
            rows={rows}
            rowKey={(j) => j.job_id}
            columns={[
              {
                key: "created",
                header: "Created",
                render: (j) => <Link to={`/extractions/${j.job_id}`}>{formatDateTime(j.created_at)}</Link>,
              },
              { key: "status", header: "Status", render: (j) => <JobStatusBadge status={j.status} /> },
              {
                key: "urls",
                header: "URLs (ok / failed / total)",
                numeric: true,
                render: (j) => `${j.succeeded_count} / ${j.failed_count} / ${j.source_count}`,
              },
              { key: "profile", header: "Profile", render: (j) => j.profile },
            ]}
          />
          {moreError ? <ErrorState error={moreError} onRetry={() => void loadMore()} /> : null}
          {cursor ? (
            <button className="btn load-more" onClick={() => void loadMore()} disabled={loadingMore}>
              {loadingMore ? "Loading…" : "Load more"}
            </button>
          ) : null}
        </div>
      )}
    </Card>
  );
}

export function ExtractionsPage() {
  const { location } = useRouter();
  const deleted = location.search.get("deleted") === "1";
  return (
    <main className="grid">
      {deleted ? (
        <div className="span-12 notice" role="status">
          The job was cancelled and is being permanently deleted.
        </div>
      ) : null}
      <div className="span-12">
        <ExtractionTabs current="jobs" />
        <PageTitle title="Data extraction" />
        <Overview />
      </div>
      <div className="span-12">
        <Card title="New extraction" subtitle="Webpages, APIs, documents and images. Results appear below." id="ext-submit">
          <SubmitForm />
        </Card>
      </div>
      <div className="span-12">
        <History />
      </div>
    </main>
  );
}

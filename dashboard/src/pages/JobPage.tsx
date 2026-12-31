import { useState } from "react";
import { ApiError } from "../api/client";
import { api, type Job, type JobResult, TERMINAL_JOB } from "../api/extraction";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { Confirm } from "../components/extraction/Confirm";
import { JobAICard } from "../components/extraction/ai";
import { JobStatusBadge, SourceStatusBadge, typeLabel, versionLabel } from "../components/extraction/badges";
import { PageTitle } from "../components/PageTitle";
import { ErrorState, LoadingState } from "../components/States";
import { backoffDelay, useResource } from "../hooks/useResource";
import { formatDateTime, humanize } from "../lib/format";
import { Link, useRouter } from "../lib/router";

interface JobView {
  job: Job;
  result: JobResult;
}

/** Job status with every URL; polls until the job is finished, then stops. */
export function JobPage({ jobId }: { jobId: string }) {
  const { navigate } = useRouter();
  const state = useResource<JobView>(
    async (signal) => {
      const [job, result] = await Promise.all([api.getJob(jobId, signal), api.jobResult(jobId, signal)]);
      return { job, result };
    },
    jobId,
    (d, polls) => (d && TERMINAL_JOB.has(d.job.status) ? null : backoffDelay(polls)),
  );
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState<"retry" | "delete" | "refresh" | null>(null);
  const [actionError, setActionError] = useState<ApiError | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  if (state.loading) {
    return (
      <main>
        <LoadingState height={320} label="Loading job" />
      </main>
    );
  }
  if (!state.data) {
    return (
      <main>
        <BackLink />
        <PageTitle title="Extraction job" />
        {state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      </main>
    );
  }
  const { job, result } = state.data;
  const done = job.succeeded_count + job.failed_count;
  const terminal = TERMINAL_JOB.has(job.status);
  const pct = job.source_count ? Math.round((done / job.source_count) * 100) : 0;

  const retry = async () => {
    setBusy("retry");
    setActionError(null);
    try {
      await api.retry(jobId);
      setNotice("Failed URLs were queued again.");
      state.reload();
    } catch (e) {
      setActionError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(null);
    }
  };
  const refresh = async () => {
    setBusy("refresh");
    setActionError(null);
    try {
      const next = await api.refresh(jobId);
      navigate(`/extractions/${next.job_id}`);
    } catch (e) {
      setActionError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(null);
    }
  };
  const remove = async () => {
    setBusy("delete");
    setActionError(null);
    try {
      await api.remove(jobId);
      navigate("/extractions?deleted=1", { replace: true });
    } catch (e) {
      setActionError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
      setBusy(null);
      setConfirming(false);
    }
  };

  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <Card
          title="Extraction job"
          page
          subtitle={
            <>
              Created {formatDateTime(job.created_at)} · profile {job.profile} · JavaScript {job.render}
              {job.options.ocr ? " · OCR" : ""}
            </>
          }
          id="job"
          actions={<JobStatusBadge status={job.status} />}
        >
          <div className="card-body" aria-busy={state.refreshing}>
            <div className="progress-row">
              <div
                className="progress"
                role="progressbar"
                aria-label="URLs finished"
                aria-valuemin={0}
                aria-valuemax={job.source_count}
                aria-valuenow={done}
              >
                <span style={{ width: `${pct}%` }} />
              </div>
              <span className="progress-label">
                {done} of {job.source_count} finished · {job.succeeded_count} succeeded · {job.failed_count} failed
              </span>
            </div>
            {!terminal ? (
              <p className="muted" role="status">
                Updating automatically…
              </p>
            ) : null}
            {state.error ? (
              <div className="stale-note" role="status">
                Showing last good data: {state.error.userMessage}
              </div>
            ) : null}
            {notice ? (
              <div className="notice" role="status">
                {notice}
              </div>
            ) : null}
            {actionError ? <ErrorState error={actionError} /> : null}
            <div className="row wrap actions">
              {job.failed_count > 0 ? (
                <button className="btn" onClick={() => void retry()} disabled={busy !== null}>
                  {busy === "retry" ? "Retrying…" : `Retry ${job.failed_count} failed`}
                </button>
              ) : null}
              {terminal ? (
                <button
                  className="btn"
                  onClick={() => void refresh()}
                  disabled={busy !== null}
                  title="Extract every URL again as a new job; a new version is recorded only where the page changed"
                >
                  {busy === "refresh" ? "Starting…" : "Fetch again"}
                </button>
              ) : null}
              <a className="btn" href={api.exportHref(jobId, "json")} download>
                Export JSON
              </a>
              <a className="btn" href={api.exportHref(jobId, "csv")} download>
                Export CSV
              </a>
              <button className="btn btn-danger-outline" onClick={() => setConfirming(true)} disabled={busy !== null}>
                {terminal ? "Delete" : "Cancel & delete"}
              </button>
            </div>
            {confirming ? (
              <Confirm
                title="Delete this job permanently?"
                body="Pending work is cancelled and the job's results and stored files are permanently deleted. This cannot be undone."
                confirmLabel="Delete permanently"
                busy={busy === "delete"}
                onConfirm={() => void remove()}
                onCancel={() => setConfirming(false)}
              />
            ) : null}
          </div>
        </Card>
      </div>
      <div className="span-12">
        <JobAICard jobId={jobId} />
      </div>
      <div className="span-12">
        <Card title="URLs" subtitle="Open a URL to preview its extracted content" id="job-sources">
          <DataTable
            caption="URLs in this job"
            maxHeight={640}
            rows={result.sources}
            rowKey={(s) => s.source_id}
            columns={[
              {
                key: "url",
                header: "URL",
                render: (s) => (
                  <div className="url-cell">
                    {s.result_href ? (
                      <Link to={`/extractions/${jobId}/sources/${s.source_id}`} title={s.url}>
                        {s.title ?? s.url}
                      </Link>
                    ) : (
                      <span title={s.url}>{s.url}</span>
                    )}
                    {s.title ? <small title={s.url}>{s.url}</small> : null}
                  </div>
                ),
              },
              {
                key: "status",
                header: "Status",
                render: (s) => (
                  <div className="url-cell">
                    <SourceStatusBadge status={s.status} />
                    {versionLabel(s) ? (
                      s.document_id ? (
                        <Link to={`/documents/${s.document_id}`}>
                          <small>{versionLabel(s)}</small>
                        </Link>
                      ) : (
                        <small>{versionLabel(s)}</small>
                      )
                    ) : null}
                  </div>
                ),
              },
              { key: "type", header: "Type", render: (s) => typeLabel(s.source_type) },
              { key: "attempts", header: "Attempts", numeric: true, render: (s) => s.attempts },
              {
                key: "detail",
                header: "Details",
                render: (s) =>
                  s.error ? (
                    <div className="err-cell">
                      <strong>{humanize(s.error.code)}</strong>
                      {s.error.message ? <small>{s.error.message}</small> : null}
                      {s.error.class ? <span className="pill">{s.error.class}</span> : null}
                    </div>
                  ) : s.result_href ? (
                    <span className="muted">
                      {s.text_length.toLocaleString()} chars · {s.link_count} links
                      {s.warnings_count ? ` · ${s.warnings_count} warnings` : ""}
                    </span>
                  ) : (
                    <span className="muted">—</span>
                  ),
              },
            ]}
          />
        </Card>
      </div>
    </main>
  );
}

function BackLink() {
  return (
    <p className="back">
      <Link to="/extractions">← All extractions</Link>
    </p>
  );
}

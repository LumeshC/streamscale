import { api } from "../api/extraction";
import { Card } from "../components/Card";
import { ResultView } from "../components/extraction/ResultView";
import { AIPanel } from "../components/extraction/ai";
import { ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { Link } from "../lib/router";
import { versionLabel } from "../components/extraction/badges";

export function SourcePage({ jobId, sourceId }: { jobId: string; sourceId: string }) {
  const state = useResource((signal) => api.sourceResult(jobId, sourceId, signal), `${jobId}/${sourceId}`);
  return (
    <main>
      <p className="back">
        <Link to={`/extractions/${jobId}`}>← Back to the job</Link>
      </p>
      <VersionNote jobId={jobId} sourceId={sourceId} />
      <Card title={state.data?.title ?? "Extraction result"} subtitle={state.data?.source_url ?? undefined} id="result" page>
        {state.loading ? (
          <LoadingState height={320} label="Loading result" />
        ) : state.data ? (
          <ResultView r={state.data} />
        ) : state.error ? (
          <ErrorState error={state.error} onRetry={state.reload} />
        ) : null}
      </Card>
      <AIPanel jobId={jobId} sourceId={sourceId} />
    </main>
  );
}

/** "Version 3 · changed — history" for sources with document versioning (Phase 10). */
function VersionNote({ jobId, sourceId }: { jobId: string; sourceId: string }) {
  const state = useResource((signal) => api.getJob(jobId, signal), `vn/${jobId}`);
  const src = state.data?.sources?.find((s) => s.source_id === sourceId);
  if (!src?.document_id) return null;
  const label = versionLabel(src);
  return (
    <p className="version-note">
      {label ? <span className="pill">{label}</span> : null}{" "}
      {src.change_kind === "reused" ? "This result was reused from a recent extraction of the same page. " : ""}
      <Link to={`/documents/${src.document_id}`}>Version history</Link>
    </p>
  );
}

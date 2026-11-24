import { api } from "../api/extraction";
import { Card } from "../components/Card";
import { ResultView } from "../components/extraction/ResultView";
import { AIPanel } from "../components/extraction/ai";
import { ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { Link } from "../lib/router";

export function SourcePage({ jobId, sourceId }: { jobId: string; sourceId: string }) {
  const state = useResource((signal) => api.sourceResult(jobId, sourceId, signal), `${jobId}/${sourceId}`);
  return (
    <main>
      <p className="back">
        <Link to={`/extractions/${jobId}`}>← Back to the job</Link>
      </p>
      <Card title={state.data?.title ?? "Extraction result"} subtitle={state.data?.source_url ?? undefined} id="result">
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

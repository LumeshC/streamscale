// Phase 9 AI UI: feature choices (submit form and "Run AI" on a job), the per-source AI
// panel and the job AI card. Model output is untrusted: it is rendered as React text only.
import { type FormEvent, useState } from "react";
import { ApiError } from "../../api/client";
import {
  ACTIVE_RUN,
  AI_FEATURES,
  type AIFeature,
  type AIOptions,
  type AIRequest,
  type AIRun,
  api,
  type FeatureRuns,
} from "../../api/extraction";
import { useResource } from "../../hooks/useResource";
import { formatDateTime, humanize } from "../../lib/format";
import { AIFailure } from "../AIFailure";
import { Card } from "../Card";
import { ScrollArea } from "../ScrollArea";
import { ErrorState, LoadingState } from "../States";
import { StatusBadge, type Tone } from "../StatusBadge";

export const FEATURE_LABEL: Record<AIFeature, string> = {
  summary: "Summary",
  entities: "Named entities",
  classification: "Classification",
  topics: "Topics",
  keywords: "Keywords",
  structured: "Fields from a schema",
  embeddings: "Searchable by meaning",
};

const FEATURE_HINT: Record<AIFeature, string> = {
  summary: "3–5 sentences",
  entities: "people, places, organizations…",
  classification: "news, product, reference…",
  topics: "up to 5 labels",
  keywords: "statistical, no model",
  structured: "you provide a JSON Schema",
  embeddings: "enables semantic search",
};

// ---- choices ----

export interface AIChoiceState {
  features: AIFeature[];
  schemaText: string;
}

export const emptyChoices = (): AIChoiceState => ({ features: [], schemaText: "" });

/** Parse the schema textarea: JSON with a root object schema (the API checks the rest). */
export function parseSchemaText(text: string): { schema?: Record<string, unknown>; problem?: string } {
  if (!text.trim()) return { problem: "Enter the JSON Schema of the fields to extract." };
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    return { problem: "The schema is not valid JSON." };
  }
  if (typeof v !== "object" || v === null || Array.isArray(v)) return { problem: "The schema must be a JSON object." };
  const o = v as Record<string, unknown>;
  if (o.type !== "object" || typeof o.properties !== "object" || o.properties === null) {
    return { problem: 'The schema needs "type": "object" and "properties".' };
  }
  return { schema: o };
}

/** The API request for the chosen features, or a problem to show. Empty choice: no request. */
export function aiRequestFrom(c: AIChoiceState): { request?: AIRequest; problem?: string } {
  if (!c.features.length) return {};
  if (!c.features.includes("structured")) return { request: { features: c.features } };
  const { schema, problem } = parseSchemaText(c.schemaText);
  return problem ? { problem } : { request: { features: c.features, schema } };
}

const SCHEMA_EXAMPLE = `{
  "type": "object",
  "required": ["author"],
  "properties": {
    "author": { "type": "string" },
    "published_year": { "type": "integer" }
  }
}`;

export function AIChoices({
  value,
  onChange,
  idPrefix,
  locked = [],
}: {
  value: AIChoiceState;
  onChange: (v: AIChoiceState) => void;
  idPrefix: string;
  locked?: AIFeature[]; // already requested (shown checked, disabled)
}) {
  const toggle = (f: AIFeature, on: boolean) =>
    onChange({ ...value, features: on ? [...value.features, f] : value.features.filter((x) => x !== f) });
  return (
    <fieldset className="ai-choices">
      <legend>
        AI features <span className="hint">optional · run by a local model after extraction</span>
      </legend>
      <div className="ai-grid">
        {AI_FEATURES.map((f) => {
          const isLocked = locked.includes(f) && f !== "structured";
          return (
            <label key={f} className="check">
              <input
                type="checkbox"
                checked={isLocked || value.features.includes(f)}
                disabled={isLocked}
                onChange={(e) => toggle(f, e.target.checked)}
              />
              <span>
                {FEATURE_LABEL[f]} <span className="hint">· {FEATURE_HINT[f]}</span>
              </span>
            </label>
          );
        })}
      </div>
      {value.features.includes("structured") ? (
        <div className="field">
          <label htmlFor={`${idPrefix}-schema`}>
            JSON Schema <span className="hint">types: string, number, integer, boolean, array, object, enum</span>
          </label>
          <textarea
            id={`${idPrefix}-schema`}
            rows={8}
            spellCheck={false}
            className="mono"
            placeholder={SCHEMA_EXAMPLE}
            value={value.schemaText}
            onChange={(e) => onChange({ ...value, schemaText: e.target.value })}
          />
        </div>
      ) : null}
    </fieldset>
  );
}

// ---- status ----

const RUN_TONE: Record<string, Tone> = { succeeded: "good", failed: "critical", skipped: "muted" };

export function RunStatusBadge({ run }: { run: AIRun }) {
  const label =
    run.status === "queued" && run.attempts > 0 ? `Retrying (${run.attempts}/${run.max_attempts})` : humanize(run.status);
  return <StatusBadge tone={RUN_TONE[run.status] ?? "muted"} label={label} />;
}

const anyActive = (runs: FeatureRuns) => Object.values(runs).some((r) => r && ACTIVE_RUN.has(r.status));

// ---- outputs (untrusted: text only) ----

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const asArray = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const show = (v: unknown): string =>
  v == null
    ? "—"
    : typeof v === "string"
      ? v
      : Array.isArray(v) && v.every((x) => typeof x !== "object" || x === null)
        ? v.map((x) => String(x)).join(", ")
        : JSON.stringify(v);

function Evidence({ ev }: { ev: unknown }) {
  if (!isObj(ev) || typeof ev.quote !== "string") return null;
  return (
    <q className="evidence" title={ev.source === "located" ? "found in the text by the worker" : "quoted by the model"}>
      {ev.quote}
    </q>
  );
}

function Truncated({ out }: { out: Obj }) {
  return out.truncated_input ? (
    <p className="muted small">The model saw only the beginning of a long text.</p>
  ) : null;
}

export function FeatureOutput({ feature, out }: { feature: AIFeature; out: Obj }) {
  if (typeof out.skipped === "string") return <p className="muted">Skipped: {out.skipped}</p>;
  switch (feature) {
    case "summary":
      return (
        <>
          <p className="ai-summary">{show(out.summary)}</p>
          <Truncated out={out} />
        </>
      );
    case "classification":
      return (
        <p>
          <strong>{humanize(show(out.label))}</strong> <span className="hint">confidence {show(out.confidence)}</span>
        </p>
      );
    case "topics":
    case "keywords": {
      const items = asArray(feature === "topics" ? out.topics : out.keywords).map((x) =>
        isObj(x) ? show(x.term) : show(x),
      );
      return items.length ? (
        <ul className="pills" aria-label={FEATURE_LABEL[feature]}>
          {items.map((t, i) => (
            <li key={i} className="pill">
              {t}
            </li>
          ))}
        </ul>
      ) : (
        <p className="muted">None found.</p>
      );
    }
    case "entities": {
      const ents = asArray(out.entities).filter(isObj);
      return (
        <>
          {ents.length ? (
            <ScrollArea label="Named entities">
              <table className="data">
                <caption className="sr-only">Named entities</caption>
                <thead>
                  <tr>
                    <th scope="col">Entity</th>
                    <th scope="col">Type</th>
                    <th scope="col" className="num">
                      Mentions
                    </th>
                    <th scope="col">Evidence</th>
                  </tr>
                </thead>
                <tbody>
                  {ents.map((e, i) => (
                    <tr key={i}>
                      <td>{show(e.text)}</td>
                      <td>{humanize(show(e.type))}</td>
                      <td className="num">{show(e.mentions)}</td>
                      <td>
                        <Evidence ev={asArray(e.evidence)[0]} />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </ScrollArea>
          ) : (
            <p className="muted">No named entities found.</p>
          )}
          {Number(out.dropped_unverified) > 0 ? (
            <p className="muted small">
              {String(out.dropped_unverified)} proposed entities were dropped: they do not occur in the text.
            </p>
          ) : null}
          <Truncated out={out} />
        </>
      );
    }
    case "structured": {
      const fields = isObj(out.fields) ? Object.entries(out.fields) : [];
      return (
        <>
          <p className="small">
            {out.schema_valid ? "All required fields were found." : "Some required fields were not found."}{" "}
            Only <strong>found</strong> values are in the extracted data; uncertain values are proposals the text does
            not support.
          </p>
          <ScrollArea label="Extracted fields">
            <table className="data">
              <caption className="sr-only">Extracted fields</caption>
              <thead>
                <tr>
                  <th scope="col">Field</th>
                  <th scope="col">Status</th>
                  <th scope="col">Value</th>
                  <th scope="col">Evidence</th>
                </tr>
              </thead>
              <tbody>
                {fields.map(([name, f]) =>
                  isObj(f) ? (
                    <tr key={name} className={`field-${show(f.status)}`}>
                      <td>
                        <code>{name}</code>
                      </td>
                      <td>
                        <StatusBadge
                          tone={f.status === "found" ? "good" : f.status === "uncertain" ? "warning" : "muted"}
                          label={humanize(show(f.status))}
                        />
                      </td>
                      <td>{f.status === "missing" ? <span className="muted">not stated</span> : show(f.value)}</td>
                      <td>
                        <Evidence ev={asArray(f.evidence)[0]} />
                      </td>
                    </tr>
                  ) : null,
                )}
              </tbody>
            </table>
          </ScrollArea>
          <Truncated out={out} />
        </>
      );
    }
    case "embeddings":
      return (
        <p>
          {show(out.chunks)} passages indexed with <code>{show(out.model)}</code> — this page can be found with search
          by meaning.
        </p>
      );
  }
  return null;
}

function RunView({ feature, run }: { feature: AIFeature; run: AIRun }) {
  return (
    <section className="ai-feature" aria-label={FEATURE_LABEL[feature]}>
      <header className="row wrap ai-feature-head">
        <h3>{FEATURE_LABEL[feature]}</h3>
        <RunStatusBadge run={run} />
      </header>
      {run.status === "succeeded" || run.status === "skipped" ? (
        run.output ? (
          <FeatureOutput feature={feature} out={run.output} />
        ) : null
      ) : run.status === "queued" && run.error ? (
        <p className="muted">
          The first try did not work. StreamScale tries again by itself
          {run.next_attempt_at ? ` at ${formatDateTime(run.next_attempt_at)}` : ""}.
        </p>
      ) : run.error ? (
        <AIFailure error={run.error} className={run.status === "failed" ? "form-error" : "muted"} />
      ) : (
        <p className="muted">{run.status === "running" ? "Running…" : "Waiting for the model…"}</p>
      )}
      <p className="hint ai-meta">
        {run.model === run.prompt_version ? run.model : `${run.model} · ${run.prompt_version}`}
        {run.usage.model_calls ? ` · ${run.usage.input_tokens + run.usage.output_tokens} tokens` : ""}
        {run.duration_ms != null ? ` · ${(run.duration_ms / 1000).toFixed(1)} s` : ""}
      </p>
    </section>
  );
}

// ---- request AI on an existing job ----

export function AIRequestForm({
  jobId,
  current,
  onDone,
}: {
  jobId: string;
  current: AIOptions | null | undefined;
  onDone: (message: string) => void;
}) {
  const [choices, setChoices] = useState<AIChoiceState>(emptyChoices);
  const [problem, setProblem] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const { request, problem: p } = aiRequestFrom(choices);
    if (p || !request) {
      setProblem(p ?? "Choose at least one feature.");
      return;
    }
    setProblem(null);
    setBusy(true);
    try {
      const r = await api.requestAI(jobId, request);
      setChoices(emptyChoices());
      onDone(
        r.requested_sources
          ? `AI features queued for ${r.requested_sources} URL${r.requested_sources === 1 ? "" : "s"}.`
          : "AI features saved; they run as URLs finish.",
      );
    } catch (err) {
      const ae = err instanceof ApiError ? err : null;
      setProblem(
        ae?.details?.length
          ? ae.details.map((d) => `${d.field}: ${d.reason}`).join(" · ")
          : (ae?.userMessage ?? "Request failed."),
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="form" onSubmit={(e) => void submit(e)} noValidate aria-label="Run AI features">
      <AIChoices value={choices} onChange={setChoices} idPrefix={`ai-${jobId}`} locked={current?.features ?? []} />
      {problem ? (
        <div className="form-error" role="alert">
          {problem}
        </div>
      ) : null}
      <div>
        <button type="submit" className="btn" disabled={busy}>
          {busy ? "Requesting…" : "Run AI features"}
        </button>
      </div>
    </form>
  );
}

// ---- per-source panel (result page) ----

export function AIPanel({ jobId, sourceId }: { jobId: string; sourceId: string }) {
  const state = useResource(
    (signal) => api.sourceAI(jobId, sourceId, signal),
    `ai/${jobId}/${sourceId}`,
    (d, polls) => (d && anyActive(d.features) ? (polls < 20 ? 3000 : 10_000) : null),
  );
  const [notice, setNotice] = useState<string | null>(null);
  const runs = state.data?.features ?? {};
  const requested = AI_FEATURES.filter((f) => runs[f]);
  return (
    <Card
      title="AI analysis"
      subtitle="Local model · runs after extraction · may be incomplete or wrong; evidence links answers to the text"
      id="ai"
    >
      {state.loading ? (
        <LoadingState height={120} label="Loading AI results" />
      ) : state.error && !state.data ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : (
        <div className="ai-panel">
          {requested.length === 0 ? (
            <p className="muted">No AI features have run for this URL yet.</p>
          ) : (
            requested.map((f) => <RunView key={f} feature={f} run={runs[f] as AIRun} />)
          )}
          {anyActive(runs) ? (
            <p className="muted" role="status">
              Updating automatically…
            </p>
          ) : null}
          {notice ? (
            <div className="notice" role="status">
              {notice}
            </div>
          ) : null}
          <details className="ai-request">
            <summary>Run more AI features on this job</summary>
            <AIRequestForm
              jobId={jobId}
              current={state.data?.ai}
              onDone={(m) => {
                setNotice(m);
                state.reload();
              }}
            />
          </details>
        </div>
      )}
    </Card>
  );
}

// ---- job card (job page) ----

export function JobAICard({ jobId }: { jobId: string }) {
  const state = useResource(
    (signal) => api.jobAI(jobId, signal),
    `jobai/${jobId}`,
    (d, polls) => (d && (d.totals.queued > 0 || d.totals.running > 0) ? (polls < 20 ? 3000 : 10_000) : null),
  );
  const [notice, setNotice] = useState<string | null>(null);
  const t = state.data?.totals;
  const features = state.data?.ai?.features ?? [];
  return (
    <Card title="AI features" subtitle="Open a URL to see its AI results" id="job-ai">
      {state.loading ? (
        <LoadingState height={80} label="Loading AI status" />
      ) : state.error && !state.data ? (
        <ErrorState error={state.error} onRetry={state.reload} />
      ) : (
        <div className="card-body">
          {features.length ? (
            <p>
              Requested: {features.map((f) => FEATURE_LABEL[f] ?? f).join(", ")}.{" "}
              {t ? (
                <span className="hint" role="status">
                  {t.succeeded} done · {t.queued + t.running} in progress · {t.failed} failed
                  {t.skipped ? ` · ${t.skipped} skipped` : ""}
                </span>
              ) : null}
            </p>
          ) : (
            <p className="muted">No AI features requested for this job.</p>
          )}
          {notice ? (
            <div className="notice" role="status">
              {notice}
            </div>
          ) : null}
          <details className="ai-request" open={!features.length}>
            <summary>{features.length ? "Add AI features" : "Run AI features"}</summary>
            <AIRequestForm
              jobId={jobId}
              current={state.data?.ai}
              onDone={(m) => {
                setNotice(m);
                state.reload();
              }}
            />
          </details>
        </div>
      )}
    </Card>
  );
}

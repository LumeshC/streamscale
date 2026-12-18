import { useState } from "react";
import { ApiError } from "../../api/client";
import {
  type AnswerOutput,
  type Guide as GuideData,
  type GuideRun,
  type PlanOutput,
  type Report,
  type Site,
  type Suggestion,
  sitesApi,
} from "../../api/sites";
import { Card } from "../Card";
import { ErrorState, LoadingState } from "../States";
import { StatusBadge } from "../StatusBadge";
import { useResource } from "../../hooks/useResource";
import { formatDateTime } from "../../lib/format";
import { SEVERITY } from "./findings";

/** After this long in the queue, the AI service is probably not running. */
const SLOW_MS = 60_000;
const MAX_QUESTION = 300;
const MAX_BUSINESS = 120;

const toApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
const open = (r: GuideRun | null | undefined) => r != null && (r.status === "queued" || r.status === "running");

/**
 * Phase 15.3: AI guidance on an ended report, made only when the owner asks. The AI chooses, orders and explains;
 * repair steps, counts and pages are StreamScale's. All AI text is shown as plain text.
 */
export function Guide({ report, site, onSiteChanged }: { report: Report; site: Site; onSiteChanged: () => void }) {
  const state = useResource(
    (signal) => sitesApi.guide(report.report_id, signal),
    report.report_id,
    (g) => (g && (open(g.plan) || open(g.suggestions) || g.questions.some(open)) ? 2000 : null),
  );
  const [error, setError] = useState<ApiError | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  // An API from before Phase 15.3 has no guide: then there is nothing to show.
  const missing = state.error?.status === 404 && state.error.code === "not_found" && !state.data;

  /** True if it worked; a failure is shown. */
  const act = async (name: string, fn: () => Promise<unknown>) => {
    setError(null);
    setBusy(name);
    try {
      await fn();
      state.reload();
      return true;
    } catch (e) {
      setError(toApiError(e));
      return false;
    } finally {
      setBusy(null);
    }
  };

  if (missing) return null;
  return (
    <Card
      title="Guide"
      subtitle="What to do first, better titles, and answers about this report. Written by a local AI model from the report's findings; check before you use it."
      id="guide"
    >
      <Business
        site={site}
        onSaved={() => {
          onSiteChanged();
          state.reload(); // a plan made for the old line is now stale
        }}
      />
      {state.loading ? <LoadingState height={120} label="Loading the guide" /> : null}
      {state.error && !state.data ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      {error ? <ErrorState error={error} /> : null}
      {state.data ? (
        <GuideBody
          data={state.data}
          busy={busy}
          onAsk={(kind) => void act(kind, () => sitesApi.askGuide(report.report_id, kind))}
          onQuestion={(q) => act("answer", () => sitesApi.ask(report.report_id, q))}
        />
      ) : null}
    </Card>
  );
}

function Business({ site, onSaved }: { site: Site; onSaved: () => void }) {
  const [text, setText] = useState(site.business ?? "");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const changed = text.trim() !== (site.business ?? "");
  const save = async () => {
    setSaving(true);
    setError(null);
    try {
      await sitesApi.change(site.site_id, { business: text.trim() });
      onSaved();
    } catch (e) {
      setError(toApiError(e));
    } finally {
      setSaving(false);
    }
  };
  return (
    <div className="guide-business">
      <label className="field">
        <span>Your business, in one line (optional)</span>
        <input
          value={text}
          maxLength={MAX_BUSINESS}
          placeholder="for example: bakery in Leeds, orders by phone"
          onChange={(e) => setText(e.target.value.replace(/[\r\n\t]/g, " "))}
        />
      </label>
      <button className="btn" onClick={() => void save()} disabled={saving || !changed}>
        {saving ? "Saving…" : "Save"}
      </button>
      <p className="hint">The guide uses it to say why something matters to your customers.</p>
      {error ? <ErrorState error={error} /> : null}
    </div>
  );
}

function GuideBody({
  data,
  busy,
  onAsk,
  onQuestion,
}: {
  data: GuideData;
  busy: string | null;
  onAsk: (kind: "plan" | "suggestions") => void;
  onQuestion: (q: string) => Promise<boolean>;
}) {
  return (
    <>
      <section className="guide-part" aria-labelledby="guide-plan">
        <h3 id="guide-plan">What to do first</h3>
        <RunState
          run={data.plan}
          busy={busy === "plan"}
          ask={() => onAsk("plan")}
          first="Make a plan"
          again="Make a new plan"
        />
        {data.plan?.output ? <Plan out={data.plan.output} /> : null}
      </section>
      <section className="guide-part" aria-labelledby="guide-suggestions">
        <h3 id="guide-suggestions">Titles and descriptions</h3>
        <RunState
          run={data.suggestions}
          busy={busy === "suggestions"}
          ask={() => onAsk("suggestions")}
          first="Suggest titles and descriptions"
          again="Suggest again"
        />
        {data.suggestions?.output ? <Suggestions pages={data.suggestions.output.pages} /> : null}
      </section>
      <Questions data={data} busy={busy === "answer"} onQuestion={onQuestion} />
    </>
  );
}

/** The button, and what happens to the newest run. */
function RunState({
  run,
  busy,
  ask,
  first,
  again,
}: {
  run: GuideRun | null;
  busy: boolean;
  ask: () => void;
  first: string;
  again: string;
}) {
  const working = open(run);
  const label = run === null ? first : run.status === "failed" ? "Try again" : run.stale ? again : null;
  return (
    <div className="row wrap">
      {label ? (
        <button className="btn btn-primary" onClick={ask} disabled={busy || working}>
          {busy ? "Asking…" : label}
        </button>
      ) : null}
      {working && run ? <Working run={run} /> : null}
      {run?.status === "failed" && run.error ? (
        <p className="field-error" role="alert">
          The AI could not make it: {run.error.message}
        </p>
      ) : null}
      {run?.stale && run.status === "succeeded" ? (
        <p className="muted">Made before you changed your business line.</p>
      ) : null}
    </div>
  );
}

function Working({ run }: { run: GuideRun }) {
  const waited = Date.now() - new Date(run.created_at).getTime();
  return (
    <p className="muted" role="status">
      {waited > SLOW_MS && run.status === "queued"
        ? "Still waiting: the AI service is not answering. Is the local AI model (Ollama) running?"
        : run.attempts > 1
          ? `The AI is working on it (try ${run.attempts}).`
          : "The AI is working on it. A local model can take a minute."}
    </p>
  );
}

function Plan({ out }: { out: PlanOutput }) {
  return (
    <>
      <ol className="guide-steps">
        {out.steps.map((s) => (
          <li key={s.check}>
            <div className="row wrap">
              <StatusBadge {...SEVERITY[s.severity]} />
              <strong>{s.title}</strong>
              <span className="muted">
                {s.examples.length ? `${s.count} page${s.count === 1 ? "" : "s"}, for example ${s.examples.join(", ")}` : "whole website"}
              </span>
            </div>
            <p>
              <span className="guide-label">Why it matters (AI)</span> {s.why}
            </p>
            <p>
              <span className="guide-label">How to fix it</span> {s.how}
            </p>
          </li>
        ))}
      </ol>
      {out.findings_total > out.steps.length ? (
        <p className="muted">
          {out.steps.length} of {out.findings_total} kinds of findings; all of them are listed under Findings.
        </p>
      ) : null}
    </>
  );
}

function Suggestions({ pages }: { pages: Suggestion[] }) {
  return (
    <ul className="guide-suggestions">
      {pages.map((p) => (
        <li key={p.page}>
          <p>
            <strong>{p.page}</strong>{" "}
            <span className="muted">now: {p.current_title ? `“${p.current_title}”` : "no title"}</span>
          </p>
          <p>
            <span className="guide-label">Title ({p.title.length})</span> {p.title}
          </p>
          <p>
            <span className="guide-label">Description ({p.description.length})</span> {p.description}
          </p>
          {p.check_words.length ? (
            <p className="field-error">Check before using, not seen on the page: {p.check_words.join(", ")}</p>
          ) : null}
        </li>
      ))}
    </ul>
  );
}

function Questions({
  data,
  busy,
  onQuestion,
}: {
  data: GuideData;
  busy: boolean;
  onQuestion: (q: string) => Promise<boolean>;
}) {
  const [q, setQ] = useState("");
  const waiting = data.questions.some(open);
  const left = data.questions_left_today;
  const ask = async () => {
    if (await onQuestion(q.trim())) setQ(""); // a refused question stays, to be asked again
  };
  return (
    <section className="guide-part" aria-labelledby="guide-questions">
      <h3 id="guide-questions">Ask about this report</h3>
      <div className="row wrap">
        <label className="field grow">
          <span>Your question</span>
          <input
            value={q}
            maxLength={MAX_QUESTION}
            placeholder="for example: why is my start page slow on phones?"
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && q.trim() && !busy && !waiting && left > 0) void ask();
            }}
          />
        </label>
        <button className="btn btn-primary" onClick={() => void ask()} disabled={!q.trim() || busy || waiting || left <= 0}>
          {busy ? "Asking…" : "Ask"}
        </button>
      </div>
      <p className="hint">
        Answers come only from this report. {left > 0 ? `${left} question${left === 1 ? "" : "s"} left today.` : "No questions left today."}
      </p>
      <ul className="guide-answers">
        {data.questions.map((r) => (
          <li key={r.run_id}>
            <p>
              <strong>{r.question}</strong> <span className="muted">{formatDateTime(r.created_at)}</span>
            </p>
            {open(r) ? <Working run={r} /> : null}
            {r.status === "failed" ? (
              <p className="field-error">The AI could not answer: {r.error?.message ?? "unknown error"}</p>
            ) : null}
            {r.output ? <Answer a={r.output} /> : null}
          </li>
        ))}
      </ul>
    </section>
  );
}

function Answer({ a }: { a: AnswerOutput }) {
  return (
    <>
      <p>{a.answer}</p>
      {a.based_on.length ? <p className="muted">Based on: {a.based_on.map((b) => b.title).join("; ")}</p> : null}
    </>
  );
}

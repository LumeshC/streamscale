import { type ReactNode, useState } from "react";
import { ApiError } from "../../api/client";
import { type Site, sitesApi } from "../../api/sites";
import { Link } from "../../lib/router";
import { Card } from "../Card";
import { CheckCircle, Circle } from "../Icons";
import { nextStep, progress, type Step, type StepState } from "./setup";

const STATE_TEXT: Record<StepState, string> = { done: "Done", working: "In progress", open: "To do", waiting: "Later" };

/** P1-3: the way from "website added" to everything set up. The next step has the main button. */
export function SetupChecklist({
  site,
  steps,
  onChanged,
  onHide,
}: {
  site: Site;
  steps: Step[];
  onChanged: () => void;
  onHide: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const next = nextStep(steps);
  const { done, all } = progress(steps);
  const base = `/websites/${site.site_id}`;
  const v = site.verification;
  const pages = v?.status === "pending" ? Math.min(site.page_limit.default, v.report_pages) : site.page_limit.default;

  const act = async (what: () => Promise<unknown>) => {
    setBusy(true);
    setError(null);
    try {
      await what();
      onChanged();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };

  const text = (s: Step): string => {
    const r = site.latest_report;
    switch (s.id) {
      case "report":
        if (s.state === "done") return "Your website was checked.";
        if (s.state === "working") return `Reading your pages: ${r?.pages.read ?? 0} so far. This page updates by itself; you can also leave it.`;
        if (r?.status === "failed") return "The last try could not read the start page. The report says why.";
        if (v?.status === "pending" && v.free_report_used) return "The report before verification is used up. Verify the website to make another.";
        return `StreamScale reads up to ${pages} pages and lists what to fix. It changes nothing on your website.`;
      case "visitors":
        if (s.state === "done") return site.tracking ? "Visits are arriving." : "Switched off.";
        return "Copy one line of code into your website. If somebody else looks after it, send them the line.";
      case "verify":
        if (s.state === "done") return "Verified.";
        return "Put a short code on the website, so that nobody else can have it watched. Bigger reports and outage checks need this.";
      case "checks":
        if (s.state === "done") return "StreamScale opens the website regularly and notes when it cannot be reached.";
        return s.state === "waiting"
          ? "Available once the website is verified."
          : "StreamScale opens the website every few minutes, notes when it cannot be reached, and makes a report every week.";
    }
  };

  const action = (s: Step): ReactNode => {
    if (s.state !== "open") return null;
    const cls = `btn${s === next ? " btn-primary" : ""}`;
    const go = (to: string, label: string) => (
      <Link to={to} className={cls}>
        {label}
      </Link>
    );
    switch (s.id) {
      case "report":
        if (v?.status === "pending" && v.free_report_used) return go(`${base}/settings`, "Verify");
        return (
          <>
            <button className={cls} disabled={busy} onClick={() => void act(() => sitesApi.start(site.site_id, pages))}>
              {busy ? "Starting…" : site.latest_report ? "Try again" : "Start the report"}
            </button>
            {site.latest_report ? (
              <Link to={`${base}/report`} className="btn">
                See what happened
              </Link>
            ) : null}
          </>
        );
      case "visitors":
        return go(`${base}/visitors`, "Get the line");
      case "verify":
        return go(`${base}/settings`, "Verify");
      case "checks":
        return (
          <button className={cls} disabled={busy} onClick={() => void act(() => sitesApi.change(site.site_id, { monitoring: true }))}>
            Switch on
          </button>
        );
    }
  };

  return (
    <Card
      title="Finish setting up"
      subtitle={`${done} of ${all} steps done`}
      id="setup"
      actions={
        <button className="btn btn-ghost" onClick={onHide}>
          Hide
        </button>
      }
    >
      <ol className="setup">
        <li className="setup-done">
          <span className="setup-mark">
            <CheckCircle size={18} />
          </span>
          <div>
            <strong>Add the website</strong> <span className="sr-only">(Done)</span>
          </div>
        </li>
        {steps.map((s) => (
          <li key={s.id} className={`setup-${s.state}`} aria-current={s === next ? "step" : undefined}>
            <span className="setup-mark">{s.state === "done" ? <CheckCircle size={18} /> : <Circle size={18} />}</span>
            <div>
              <strong>{s.title}</strong> <span className="sr-only">({STATE_TEXT[s.state]})</span>
              <p role={s.state === "working" ? "status" : undefined}>{text(s)}</p>
            </div>
            <div className="setup-action">{action(s)}</div>
          </li>
        ))}
      </ol>
      {error ? (
        <p className="field-error" role="alert">
          {error.userMessage}
        </p>
      ) : null}
    </Card>
  );
}

import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { type Site, sitesApi } from "../api/sites";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { MonitorBadge, monitorLabel } from "../components/sites/reliability";
import { ReportStatusBadge } from "../components/sites/ReportStatusBadge";
import { nextStep, progress, setupHidden, setupSteps } from "../components/sites/setup";
import { verificationLabel } from "../components/sites/Verification";
import { PageTitle } from "../components/PageTitle";
import { ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatAgo, formatCount, formatDateTime } from "../lib/format";
import { Link, useRouter } from "../lib/router";
import { urlProblem } from "../lib/urls";

/** The user's websites, each with its latest report. */
export function WebsitesPage() {
  const { location } = useRouter();
  const state = useResource(
    (signal) => sitesApi.list(signal),
    "sites",
    (d) => {
      if (d?.data.some((s) => s.latest_report?.status === "running" || s.monitoring?.state === "starting")) return 5000;
      return d?.data.some((s) => s.monitoring?.enabled) ? 60_000 : null;
    },
  );
  const sites = state.data?.data ?? [];
  const collector = state.data?.counts_visitors ?? true;
  const add = (
    <Card
      title="Add a website"
      subtitle="Afterwards you can start its first report. StreamScale only reads the website; it changes nothing on it."
      id="site-add"
    >
      <AddSite />
    </Card>
  );
  return (
    <main className="grid">
      <div className="span-12">
        <PageTitle title="Websites" />
      </div>
      {location.search.get("deleted") === "1" ? (
        <div className="span-12 notice" role="status">
          The website, its reports and its visitor statistics were deleted.
        </div>
      ) : null}
      {state.data && sites.length === 0 ? (
        <>
          <div className="span-12">
            <Welcome collector={collector} />
          </div>
          <div className="span-12">{add}</div>
        </>
      ) : (
        <>
          <div className="span-12">
            <Card title="Your websites" subtitle="With the latest report and visit of each" id="sites">
              {state.loading ? (
                <LoadingState height={160} label="Loading websites" />
              ) : state.error && !state.data ? (
                <ErrorState error={state.error} onRetry={state.reload} />
              ) : (
                <DataTable
                  caption="Websites"
                  maxHeight={640}
                  rows={sites}
                  rowKey={(s) => s.site_id}
                  columns={[
                    {
                      key: "site",
                      header: "Website",
                      render: (s) => (
                        <div className="url-cell">
                          <Link to={`/websites/${s.site_id}`}>{s.name}</Link>
                          <small title={s.url}>{s.url}</small>
                          {verificationLabel(s.verification) ? (
                            <small className={s.verification?.status === "grace" ? "verify-tag warning" : "verify-tag"}>
                              {verificationLabel(s.verification)}
                            </small>
                          ) : null}
                        </div>
                      ),
                    },
                    { key: "setup", header: "Setup", render: (s) => <Setup site={s} collector={collector} /> },
                    {
                      key: "status",
                      header: "Latest report",
                      render: (s) =>
                        s.latest_report ? (
                          <Link to={`/websites/${s.site_id}/report`} className="plain">
                            <span className="sr-only">Latest report of {s.name}: </span>
                            <ReportStatusBadge report={s.latest_report} /> <small>{formatDateTime(s.latest_report.created_at)}</small>
                          </Link>
                        ) : (
                          <span className="muted">none yet</span>
                        ),
                    },
                    { key: "problems", header: "Problems", numeric: true, render: (s) => formatCount(summary(s)?.severities.problem) },
                    { key: "warnings", header: "Warnings", numeric: true, render: (s) => formatCount(summary(s)?.severities.warning) },
                    {
                      key: "reliability",
                      header: "Reachable",
                      render: (s) =>
                        s.monitoring?.enabled ? (
                          <Link
                            to={`/websites/${s.site_id}/reliability`}
                            aria-label={`Reliability of ${s.name}: ${monitorLabel(s.monitoring)}`}
                            className="plain"
                          >
                            <MonitorBadge monitoring={s.monitoring} />
                          </Link>
                        ) : (
                          <span className="muted">not watched</span>
                        ),
                    },
                    {
                      key: "visitors",
                      header: "Last visit",
                      render: (s) =>
                        s.last_visit_at ? (
                          <Link to={`/websites/${s.site_id}/visitors`} aria-label={`Visitors of ${s.name}`}>
                            {formatAgo(new Date(s.last_visit_at))}
                          </Link>
                        ) : (
                          <span className="muted">none yet</span>
                        ),
                    },
                  ]}
                />
              )}
            </Card>
          </div>
          <div className="span-12">{add}</div>
        </>
      )}
    </main>
  );
}

/** The next thing to do for a website, or that everything is set up (P1-3). */
function Setup({ site, collector }: { site: Site; collector: boolean }) {
  const steps = setupSteps(site, collector);
  const next = nextStep(steps);
  if (!next || setupHidden(site.site_id)) {
    return <span className="muted">{next ? "steps hidden" : steps.some((s) => s.state === "working") ? "in progress" : "complete"}</span>;
  }
  const { done, all } = progress(steps);
  return (
    <div className="url-cell">
      <Link to={`/websites/${site.site_id}`} aria-label={`Set up ${site.name}: ${next.title}`}>
        {next.title}
      </Link>
      <small>
        {done} of {all} steps done
      </small>
    </div>
  );
}

/** For an account without websites. */
function Welcome({ collector }: { collector: boolean }) {
  return (
    <Card title="Welcome to StreamScale" subtitle="The first steps to know how your website is doing" id="welcome">
      <ol className="next-steps">
        <li>
          <strong>Add your website</strong> with its address, below.
        </li>
        <li>
          <strong>Start the first report.</strong> It lists broken links, slow pages and what search engines miss.
        </li>
        {collector ? (
          <li>
            <strong>Copy one line of code into the website</strong> to count its visitors.
          </li>
        ) : null}
      </ol>
    </Card>
  );
}

/** Null also if nothing could be checked: "0 problems" would sound like a good result. */
const summary = (s: Site) => (s.latest_report?.summary?.checked_pages ? s.latest_report.summary : null);

function AddSite() {
  const { navigate } = useRouter();
  const [url, setUrl] = useState("");
  const [name, setName] = useState("");
  const [authorized, setAuthorized] = useState(false);
  const [problems, setProblems] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    // Like the API: an address without a scheme gets https.
    const u = url.trim();
    const reason = u ? urlProblem(u.includes("://") ? u : `https://${u}`) : "Enter the address of the website.";
    const found = [
      ...(reason ? [reason] : []),
      ...(name.trim().length > 100 ? ["The name can have at most 100 characters."] : []),
      ...(authorized ? [] : ["Confirm that you may have this website scanned."]),
    ];
    setProblems(found);
    if (found.length) return;
    setBusy(true);
    try {
      const site = await sitesApi.add(u, name.trim(), authorized);
      navigate(`/websites/${site.site_id}`);
    } catch (err) {
      const ae = err instanceof ApiError ? err : new ApiError(String(err), 0, "internal");
      setProblems(ae.details?.length ? ae.details.map((d) => `${d.field}: ${d.reason}`) : [ae.userMessage]);
      setBusy(false);
    }
  };

  return (
    <form className="form" onSubmit={(e) => void submit(e)} noValidate aria-label="Add a website">
      <div className="row wrap">
        <label className="field grow">
          <span>Address</span>
          <input
            type="url"
            inputMode="url"
            placeholder="https://example.com"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            aria-invalid={problems.length > 0}
            aria-describedby={problems.length ? "site-problems" : undefined}
          />
        </label>
        <label className="field grow">
          <span>
            Name <span className="hint">optional</span>
          </span>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Company website" />
        </label>
      </div>
      <label className="check">
        <input type="checkbox" checked={authorized} onChange={(e) => setAuthorized(e.target.checked)} />I own this website or may
        have it scanned
      </label>
      {problems.length ? (
        <div role="alert">
          <ul id="site-problems" className="field-errors">
            {problems.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </div>
      ) : null}
      <div>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Adding…" : "Add website"}
        </button>
      </div>
    </form>
  );
}

import { useState } from "react";
import { ApiError } from "../api/client";
import {
  type ChangeKind,
  type CheckGroup,
  type Comparison,
  fullRights,
  type PageChanges,
  type Report,
  type ReportSummary,
  type Site,
  sitesApi,
} from "../api/sites";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { Confirm } from "../components/extraction/Confirm";
import { ExternalLink } from "../components/extraction/ResultView";
import { Expander } from "../components/sites/Expander";
import { Guide } from "../components/sites/Guide";
import { errorText, findingText, linkedFrom, SEVERITY } from "../components/sites/findings";
import { Appearance, Customers, LoadTime } from "../components/sites/Insights";
import { BackLink, SiteTabs } from "../components/sites/SiteTabs";
import { DownNotice } from "../components/sites/reliability";
import { ReportStatusBadge } from "../components/sites/ReportStatusBadge";
import { VerifyCard } from "../components/sites/Verification";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { StatTile } from "../components/StatTile";
import { StatusBadge } from "../components/StatusBadge";
import { usePaged } from "../hooks/usePaged";
import { backoffDelay, useResource } from "../hooks/useResource";
import { formatBytes, formatCount, formatDateTime, formatMs, humanize } from "../lib/format";
import { useRouter } from "../lib/router";

const toApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));

/** One website: start a report, follow it, and read its results. ?report= selects an earlier one. */
export function WebsitePage({ siteId }: { siteId: string }) {
  const { location, navigate } = useRouter();
  const [verifiedBy, setVerifiedBy] = useState<string | null>(null);
  const state = useResource(
    async (signal) => {
      const [site, reports] = await Promise.all([sitesApi.get(siteId, signal), sitesApi.reports(siteId, signal)]);
      return { site, reports: reports.data };
    },
    siteId,
    (d, polls) => (d?.reports.some((r) => r.status === "running") ? backoffDelay(polls) : null),
  );
  if (state.loading) {
    return (
      <main>
        <LoadingState height={320} label="Loading website" />
      </main>
    );
  }
  if (!state.data) {
    return (
      <main>
        <BackLink />
        {state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      </main>
    );
  }
  const { site, reports } = state.data;
  const wanted = location.search.get("report");
  const report = reports.find((r) => r.report_id === wanted) ?? reports[0];
  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <SiteTabs siteId={siteId} current="report" />
        <DownNotice site={site} />
        {verifiedBy ? (
          <div className="notice" role="status">
            Verified by {verifiedBy}. Reports can read up to {site.page_limit.max} pages, and regular checks are available.
          </div>
        ) : null}
        <VerifyCard
          site={site}
          onVerified={(s) => {
            const m = s.verification?.method;
            if (s.verification?.status === "verified" && m) setVerifiedBy(m === "dns" ? "DNS record" : m === "meta" ? "meta tag" : "file");
            if (s.verification?.status !== site.verification?.status) state.reload();
          }}
        />
        <SiteCard
          site={site}
          reports={reports}
          report={report}
          onStarted={() => {
            navigate(`/websites/${siteId}`, { replace: true });
            state.reload();
          }}
        />
        {state.error ? (
          <div className="stale-note" role="status">
            Showing last good data: {state.error.userMessage}
          </div>
        ) : null}
      </div>
      {report ? (
        <ReportView key={report.report_id} report={report} site={site} onCancelled={state.reload} />
      ) : (
        <div className="span-12">
          <Card title="No report yet" id="site-empty">
            <EmptyState
              title="Nothing has been checked yet"
              hint="A report reads a few pages at a time and follows the website's robots.txt. It can take several minutes."
            />
          </Card>
        </div>
      )}
    </main>
  );
}

function SiteCard({
  site,
  reports,
  report,
  onStarted,
}: {
  site: Site;
  reports: Report[];
  report: Report | undefined;
  onStarted: () => void;
}) {
  const { navigate } = useRouter();
  const v = site.verification;
  const limited = !fullRights(site);
  const max = limited && v ? v.report_pages : site.page_limit.max;
  const used = limited && Boolean(v?.free_report_used);
  const [pages, setPages] = useState(String(Math.min(site.page_limit.default, max)));
  const [problem, setProblem] = useState<string | null>(null);
  const [busy, setBusy] = useState<"start" | "delete" | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const running = reports.some((r) => r.status === "running");

  const start = async () => {
    const n = Number(pages);
    if (!Number.isInteger(n) || n < 1 || n > max) {
      setProblem(`Enter a whole number from 1 to ${max}.`);
      return;
    }
    setProblem(null);
    setError(null);
    setBusy("start");
    try {
      await sitesApi.start(site.site_id, n);
      onStarted();
    } catch (e) {
      setError(toApiError(e));
    } finally {
      setBusy(null);
    }
  };
  const remove = async () => {
    setError(null);
    setBusy("delete");
    try {
      await sitesApi.remove(site.site_id);
      navigate("/websites?deleted=1", { replace: true });
    } catch (e) {
      setError(toApiError(e));
      setConfirming(false);
      setBusy(null);
    }
  };

  return (
    <Card title={site.name} subtitle={<ExternalLink href={site.url} />} id="site">
      <div className="row wrap">
        {reports.length > 1 && report ? (
          <label className="field inline">
            <span>Report</span>
            <select
              className="select"
              value={report.report_id}
              onChange={(e) => navigate(`/websites/${site.site_id}?report=${e.target.value}`)}
            >
              {reports.map((r, i) => (
                <option key={r.report_id} value={r.report_id}>
                  {formatDateTime(r.created_at)}
                  {i === 0 ? " (latest)" : ""}
                </option>
              ))}
            </select>
          </label>
        ) : null}
        <label className="field inline">
          <span>Pages to read</span>
          <input
            type="number"
            min={1}
            max={max}
            value={pages}
            onChange={(e) => setPages(e.target.value)}
            aria-invalid={problem !== null}
            aria-describedby={problem ? "pages-problem" : undefined}
          />
        </label>
        <button className="btn btn-primary" onClick={() => void start()} disabled={busy !== null || running || used}>
          {busy === "start" ? "Starting…" : running ? "Report running" : "Start report"}
        </button>
        <button className="btn btn-danger-outline" onClick={() => setConfirming(true)} disabled={busy !== null}>
          Delete website
        </button>
      </div>
      {limited ? (
        <p className="muted">
          {used
            ? "An unverified website gets one report. Verify it above to run more."
            : `Not verified yet: one report of at most ${max} pages.`}
        </p>
      ) : null}
      {problem ? (
        <p id="pages-problem" className="field-error" role="alert">
          {problem}
        </p>
      ) : null}
      {error ? <ErrorState error={error} /> : null}
      {confirming ? (
        <Confirm
          title={`Delete “${site.name}”?`}
          body="The website is removed from StreamScale with all of its reports and visitor statistics. This cannot be undone. The website itself is not touched."
          confirmLabel="Delete permanently"
          busy={busy === "delete"}
          onConfirm={() => void remove()}
          onCancel={() => setConfirming(false)}
        />
      ) : null}
    </Card>
  );
}

function ReportView({ report, site, onCancelled }: { report: Report; site: Site; onCancelled: () => void }) {
  if (report.status === "running") {
    return (
      <div className="span-12">
        <Progress report={report} onCancelled={onCancelled} />
      </div>
    );
  }
  return (
    <>
      <div className="span-12">
        <Overview report={report} />
      </div>
      {report.summary ? (
        <div className="span-12">
          <Guide report={report} site={site} onSiteChanged={onCancelled} />
        </div>
      ) : null}
      {report.summary?.speed?.length ? (
        <div className="span-12">
          <LoadTime pages={report.summary.speed} />
        </div>
      ) : null}
      {report.summary?.customers ? (
        <div className="span-12">
          <Customers items={report.summary.customers} pages={report.summary.checked_pages} />
        </div>
      ) : null}
      {report.summary?.profile ? (
        <div className="span-12">
          <Appearance profile={report.summary.profile} />
        </div>
      ) : null}
      <div className="span-12">
        <Changes report={report} />
      </div>
      <div className="span-12">
        <Findings report={report} />
      </div>
      <div className="span-12">
        <Pages report={report} />
      </div>
    </>
  );
}

function Progress({ report, onCancelled }: { report: Report; onCancelled: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const p = report.pages;
  const done = p.found - p.waiting - p.not_read;
  // More pages turn up while reading, so this is the most the report can still read, not a forecast.
  const total = Math.max(1, Math.min(report.page_limit, p.found));
  const cancel = async () => {
    setBusy(true);
    setError(null);
    try {
      await sitesApi.cancel(report.report_id);
      onCancelled();
    } catch (e) {
      setError(toApiError(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Card title="Report running" subtitle={`Started ${formatDateTime(report.created_at)}`} id="report" actions={<ReportStatusBadge report={report} />}>
      <div className="progress-row">
        <div
          className="progress"
          role="progressbar"
          aria-label="Pages read"
          aria-valuemin={0}
          aria-valuemax={total}
          aria-valuenow={Math.min(done, total)}
        >
          <span style={{ width: `${Math.min(100, (done / total) * 100)}%` }} />
        </div>
        <span className="progress-label">
          {report.measuring
            ? `${done} read · now measuring how long the most important pages take to load`
            : `${done} read · ${p.found} found so far · limit ${report.page_limit}`}
        </span>
      </div>
      <p className="muted" role="status">
        Updating automatically. You can leave this page; the report continues.
      </p>
      {error ? <ErrorState error={error} /> : null}
      <div className="row actions">
        <button className="btn" onClick={() => void cancel()} disabled={busy}>
          {busy ? "Cancelling…" : "Cancel report"}
        </button>
      </div>
    </Card>
  );
}

/** What the reader has to know before trusting the numbers. */
function notices(r: Report): string[] {
  const out: string[] = [];
  if (r.end_reason === "page_limit") {
    out.push(
      `The report stopped at its limit of ${r.page_limit} pages; ${r.pages.not_read} known pages were not read. Start a report with a higher limit to cover more.`,
    );
  }
  if (r.end_reason === "time_limit") out.push(`The report ran out of time; ${r.pages.not_read} known pages were not read.`);
  if (r.end_reason === "cancelled") out.push("The report was cancelled. It covers only the pages read until then.");
  if (r.truncated) {
    out.push("The website has endless or very many similar addresses, for example a calendar. Only some of them were followed.");
  }
  return out;
}

function Overview({ report }: { report: Report }) {
  const s = report.summary;
  const p = report.pages;
  const ended = report.completed_at ?? report.updated_at;
  return (
    <Card
      title="Overview"
      subtitle={`${formatDateTime(report.created_at)}, took ${duration(report.created_at, ended)}`}
      id="report"
      actions={<ReportStatusBadge report={report} />}
    >
      {notices(report).map((n) => (
        <div key={n} className="notice" role="note">
          {n}
        </div>
      ))}
      {report.status === "failed" ? <StartFailure report={report} /> : null}
      {s?.checked_pages ? (
        <div className="tiles">
          <StatTile label="Pages checked" value={formatCount(s.checked_pages)} sub={`${formatCount(p.found)} addresses found`} />
          <StatTile label="Problems" value={formatCount(s.severities.problem)} sub="fix these first" />
          <StatTile label="Warnings" value={formatCount(s.severities.warning)} />
          <StatTile label="Notes" value={formatCount(s.severities.info)} />
          {s.response_ms ? (
            <StatTile
              label="Response time, median"
              value={formatMs(s.response_ms.median)}
              sub={`95% within ${formatMs(s.response_ms.p95)}`}
            />
          ) : null}
          {s.page_bytes ? (
            <StatTile
              label="HTML size, median"
              value={formatBytes(s.page_bytes.median)}
              sub={`largest ${formatBytes(s.page_bytes.max)}`}
            />
          ) : null}
        </div>
      ) : null}
      {s?.response_ms ? (
        <p className="footnote">
          Slowest page: <ExternalLink href={s.response_ms.max_url} /> ({formatMs(s.response_ms.max)}). Response times are measured once
          per page from the StreamScale server, without images and scripts.
        </p>
      ) : null}
      <div className="row wrap actions">
        <a className="btn" href={sitesApi.exportHref(report.report_id, "format=json")} download>
          Export JSON
        </a>
        <a className="btn" href={sitesApi.exportHref(report.report_id, "format=csv&table=findings")} download>
          Findings CSV
        </a>
        <a className="btn" href={sitesApi.exportHref(report.report_id, "format=csv&table=pages")} download>
          Pages CSV
        </a>
      </div>
    </Card>
  );
}

function duration(from: string, to: string): string {
  const s = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000));
  return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${s % 60} s`;
}

/** Why the first page could not be read: without it there is nothing to check. */
function StartFailure({ report }: { report: Report }) {
  // The start page is the first address of every report.
  const state = useResource((signal) => sitesApi.pages(report.report_id, { limit: 1 }, signal), report.report_id);
  const page = state.data?.data[0];
  const why = page
    ? [page.http_status ? `HTTP ${page.http_status}` : null, errorText(page.error_code, page.http_status)].filter(Boolean).join(", ")
    : "";
  return (
    <div className="notice" role="note">
      The start page could not be read{why ? ` (${why})` : ""}, so nothing was checked. Open the address in your browser: if it works
      there, the website may be blocking automated visitors.
    </div>
  );
}

// ---- changes ----

const CHANGE_TEXT: Record<ChangeKind, { title: string; hint: string }> = {
  new: { title: "New", hint: "not there the last time these places were checked" },
  resolved: { title: "Resolved", hint: "checked again and fixed, or the page is gone" },
  first_checked: { title: "Checked for the first time", hint: "the previous report had not looked there" },
  not_checked_again: { title: "Not checked again", hint: "this report did not look there, so they may still exist" },
};

function Changes({ report }: { report: Report }) {
  const state = useResource((signal) => sitesApi.compare(report.report_id, signal), report.report_id);
  const c = state.data;
  return (
    <Card
      title="Changes"
      subtitle={c?.previous ? `Since the report of ${formatDateTime(c.previous.created_at)}` : undefined}
      id="changes"
    >
      {state.loading ? <LoadingState height={80} label="Loading changes" /> : null}
      {state.error && !c ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      {c && (!c.previous || !c.findings) ? (
        <p className="muted">There is no earlier completed report of this website to compare with.</p>
      ) : null}
      {c?.previous && c.findings ? <ChangeLists c={c} findings={c.findings} /> : null}
    </Card>
  );
}

function ChangeLists({ c, findings }: { c: Comparison; findings: NonNullable<Comparison["findings"]> }) {
  const kinds = (Object.keys(CHANGE_TEXT) as ChangeKind[]).filter((k) => findings[k].count > 0);
  return (
    <>
      <p className="muted">
        {kinds.length === 0 ? "No finding has changed. " : ""}
        {formatCount(c.unchanged)} findings are the same as before.
      </p>
      {kinds.map((k) => (
        <Expander
          key={k}
          title={CHANGE_TEXT[k].title}
          hint={CHANGE_TEXT[k].hint}
          count={findings[k].count}
        >
          <ul className="links">
            {findings[k].findings.map((f) => (
              <li key={`${f.check} ${f.url}`}>
                <StatusBadge {...SEVERITY[f.severity]} /> {f.title}: {f.url ? <ExternalLink href={f.url} /> : "whole website"}
              </li>
            ))}
          </ul>
          <Cut shown={findings[k].findings.length} total={findings[k].count} />
        </Expander>
      ))}
      <PageList title="New pages" hint="found for the first time" pages={c.added_pages} />
      <PageList title="Pages that are gone" hint="no longer linked or listed anywhere" pages={c.removed_pages} />
      {c.added_pages === null || c.removed_pages === null ? (
        <p className="footnote">
          At least one of the two reports did not see the whole website, so new or missing pages cannot all be told.
        </p>
      ) : null}
    </>
  );
}

function PageList({ title, hint, pages }: { title: string; hint: string; pages: PageChanges | null }) {
  if (!pages?.count) return null;
  return (
    <Expander title={title} hint={hint} count={pages.count}>
      <ul className="links">
        {pages.urls.map((u) => (
          <li key={u}>
            <ExternalLink href={u} />
          </li>
        ))}
      </ul>
      <Cut shown={pages.urls.length} total={pages.count} />
    </Expander>
  );
}

function Cut({ shown, total }: { shown: number; total: number }) {
  return shown < total ? (
    <p className="footnote">
      The first {shown} of {total}.
    </p>
  ) : null;
}

// ---- findings ----

// speed and customers were not looked at in older reports, or if nothing could be measured.
function looked(group: CheckGroup, s: ReportSummary): boolean {
  if (group === "speed") return !!s.speed?.some((p) => !p.error_code);
  if (group === "customers") return !!s.customers;
  return s.checked_pages > 0;
}

const GROUPS: { id: CheckGroup; title: string; about: string }[] = [
  { id: "links", title: "Links", about: "broken pages and redirects" },
  { id: "speed", title: "Load time", about: "measured in a browser, most important pages only" },
  { id: "customers", title: "Customers", about: "contact and privacy; the table above shows everything looked for" },
  { id: "search", title: "Search engines", about: "titles, descriptions, headings, text, indexing, sitemap, shared links" },
  { id: "accessibility", title: "Accessibility basics", about: "image descriptions and page language; not a full accessibility test" },
  { id: "mobile", title: "Mobile", about: "viewport tag, page width" },
  { id: "security", title: "Security basics", about: "HTTPS, certificate, security headers; not a security audit" },
];

function Findings({ report }: { report: Report }) {
  const s = report.summary;
  if (!s) return null;
  return (
    <Card title="Findings" subtitle="Open a line to see the affected pages" id="findings">
      {GROUPS.map((g) => (
        <Group key={g.id} group={g} summary={s} reportId={report.report_id} />
      ))}
    </Card>
  );
}

function Group({ group, summary, reportId }: { group: (typeof GROUPS)[number]; summary: ReportSummary; reportId: string }) {
  const checks = summary.checks.filter((c) => c.group === group.id);
  return (
    <section className="check-group" aria-labelledby={`group-${group.id}`}>
      <h3 id={`group-${group.id}`} className="subhead">
        {group.title} <span className="hint">{group.about}</span>
      </h3>
      {checks.length === 0 ? (
        <p className="muted">{looked(group.id, summary) ? "Nothing found." : "Not checked."}</p>
      ) : (
        checks.map((c) => (
          <Expander key={c.check} title={c.title} count={c.count} badge={<StatusBadge {...SEVERITY[c.severity]} />}>
            <CheckFindings reportId={reportId} check={c.check} title={c.title} />
          </Expander>
        ))
      )}
    </section>
  );
}

function CheckFindings({ reportId, check, title }: { reportId: string; check: string; title: string }) {
  const list = usePaged((cursor, signal) => sitesApi.findings(reportId, { check, limit: 50, cursor }, signal), `${reportId} ${check}`);
  if (list.loading) return <LoadingState height={60} label="Loading findings" />;
  if (list.error && !list.data) return <ErrorState error={list.error} onRetry={list.reload} />;
  return (
    <>
      <ul className="links" aria-label={title}>
        {list.rows.map((f, i) => {
          const from = linkedFrom(f);
          const text = findingText(f);
          return (
            <li key={i}>
              {f.url ? <ExternalLink href={f.url} /> : "Whole website"}
              {text ? <span className="finding-text"> · {text}</span> : null}
              {from.urls.length ? (
                <div className="finding-from">
                  Linked from{" "}
                  {from.urls.map((u, j) => (
                    <span key={u}>
                      {j ? ", " : ""}
                      <ExternalLink href={u} />
                    </span>
                  ))}
                  {from.more ? ` and ${from.more} more` : ""}
                </div>
              ) : null}
            </li>
          );
        })}
      </ul>
      <More list={list} />
    </>
  );
}

function More({ list }: { list: { hasMore: boolean; loadMore: () => Promise<void>; loadingMore: boolean; moreError: ApiError | null } }) {
  return (
    <>
      {list.moreError ? <ErrorState error={list.moreError} onRetry={() => void list.loadMore()} /> : null}
      {list.hasMore ? (
        <button className="btn load-more" onClick={() => void list.loadMore()} disabled={list.loadingMore}>
          {list.loadingMore ? "Loading…" : "Load more"}
        </button>
      ) : null}
    </>
  );
}

// ---- pages ----

const PAGE_FILTERS = [
  { value: "page", label: "All pages" },
  { value: "page read", label: "Read" },
  { value: "page failed", label: "Failed" },
  { value: "page redirect", label: "Redirects" },
  { value: "page external", label: "Lead to another website" },
  { value: "page not_read", label: "Not read" },
  { value: "file", label: "Files" },
];
const PAGE_STATUS: Record<string, string> = {
  read: "Read",
  redirect: "Redirect",
  external: "Leads elsewhere",
  failed: "Failed",
  not_read: "Not read",
  pending: "Waiting",
  reading: "Reading",
};

function Pages({ report }: { report: Report }) {
  const [filter, setFilter] = useState("page");
  const [kind, status] = filter.split(" ");
  const list = usePaged(
    (cursor, signal) => sitesApi.pages(report.report_id, { kind, status, limit: 100, cursor }, signal),
    `${report.report_id} ${filter}`,
  );
  return (
    <Card title="Pages" subtitle="In the order they were found" id="pages">
      <div className="row wrap filters">
        <label className="field inline">
          <span>Show</span>
          <select className="select" value={filter} onChange={(e) => setFilter(e.target.value)}>
            {PAGE_FILTERS.map((f) => (
              <option key={f.value} value={f.value}>
                {f.label}
              </option>
            ))}
          </select>
        </label>
      </div>
      {list.loading ? (
        <LoadingState height={160} label="Loading pages" />
      ) : list.error && !list.data ? (
        <ErrorState error={list.error} onRetry={list.reload} />
      ) : list.rows.length === 0 ? (
        <EmptyState title="No pages of this kind" />
      ) : (
        <>
          <DataTable
            caption="Pages"
            maxHeight={560}
            rows={list.rows}
            rowKey={(p) => `${p.kind} ${p.url}`}
            columns={[
              {
                key: "url",
                header: "Page",
                render: (p) => (
                  <div className="url-cell">
                    <ExternalLink href={p.url}>{p.title ?? p.url}</ExternalLink>
                    {p.title ? <small title={p.url}>{p.url}</small> : null}
                  </div>
                ),
              },
              {
                key: "status",
                header: "Status",
                render: (p) => (
                  <div className="url-cell">
                    <span>
                      {PAGE_STATUS[p.status] ?? humanize(p.status)}
                      {p.http_status && (p.status === "read" || p.status === "failed") ? ` · HTTP ${p.http_status}` : ""}
                    </span>
                    {errorText(p.error_code, p.http_status) ? <small>{errorText(p.error_code, p.http_status)}</small> : null}
                    {p.final_url && (p.status === "redirect" || p.status === "external") ? <small title={p.final_url}>→ {p.final_url}</small> : null}
                  </div>
                ),
              },
              { key: "depth", header: "Clicks from start", numeric: true, render: (p) => p.depth ?? "sitemap only" },
              { key: "in", header: "Pages linking here", numeric: true, render: (p) => formatCount(p.links_in) },
              { key: "ms", header: "Response", numeric: true, render: (p) => formatMs(p.fetch_ms) },
              { key: "size", header: "Size", numeric: true, render: (p) => (p.bytes === null ? "—" : formatBytes(p.bytes)) },
            ]}
          />
          <More list={list} />
        </>
      )}
    </Card>
  );
}

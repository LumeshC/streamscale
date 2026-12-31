// P0-2: the owner shows that they control the website. Until then: one report of at most 25 pages, no regular checks.
import { useState } from "react";
import { ApiError } from "../../api/client";
import { type Site, type SiteVerification, sitesApi, type VerifyAttempt } from "../../api/sites";
import { formatDateTime } from "../../lib/format";
import { Link } from "../../lib/router";
import { Card } from "../Card";
import { Snippet } from "./Installation";

const WAYS: Record<VerifyAttempt["method"], string> = { dns: "DNS record", meta: "Meta tag", file: "File" };

/** What a way found, in plain words. */
export function reasonText(reason: string): string {
  switch (reason) {
    case "found":
      return "Found.";
    case "missing":
      return "Not there yet.";
    case "wrong_value":
      return "Found a different code. Each account has its own; copy the one shown here.";
    case "other_host":
      return "The address leads to another website, which proves nothing about this one.";
    case "dns_failed":
      return "The DNS could not be asked. Try again in a minute.";
    case "unreachable":
    case "upstream_connect_failed":
    case "upstream_timeout":
    case "dns_not_found":
      return "The website could not be reached.";
    case "blocked_destination":
      return "StreamScale may not open this address.";
    case "no_code":
      return "This website has no code yet. Reload the page.";
  }
  const http = /^http_(\d{3})$/.exec(reason);
  if (http) return http[1] === "404" ? "Not there yet (the address answers 404)." : `The address answers with HTTP ${http[1]}.`;
  return `Not found (${reason}).`;
}

/** One line for lists and notices. */
export function verificationLabel(v: SiteVerification | undefined): string | null {
  if (!v || v.status === "verified") return null;
  if (v.status === "grace" && v.grace_until) return `Verify by ${formatDateTime(v.grace_until)}`;
  return "Not verified";
}

/** One line with the way to the verification, for pages that do not show the steps themselves (P1-3). */
export function VerifyNotice({ site }: { site: Site }) {
  const v = site.verification;
  if (!v || v.status === "verified") return null;
  return (
    <div className={v.status === "grace" ? "notice warning" : "notice"} role="note">
      {v.status === "grace" && v.grace_until
        ? `Verify this website by ${formatDateTime(v.grace_until)}; after that, outage checks stop and reports get smaller. `
        : `Not verified yet: one report of at most ${v.report_pages} pages, and no outage checks. `}
      <Link to={`/websites/${site.site_id}/settings`}>Verify it</Link>
    </div>
  );
}

/** The steps, the check and its results. Shown until the website is verified. */
export function VerifyCard({ site, onVerified }: { site: Site; onVerified: (site: Site) => void }) {
  const v = site.verification;
  const [busy, setBusy] = useState(false);
  const [attempts, setAttempts] = useState<VerifyAttempt[] | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  if (!v || v.status === "verified") return null;

  const check = async () => {
    setBusy(true);
    setError(null);
    try {
      const r = await sitesApi.verify(site.site_id);
      setAttempts(r.attempts);
      onVerified(r.site);
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };

  const limits =
    v.status === "grace" ? (
      <>
        This website was added before verification existed. It keeps everything until{" "}
        <strong>{v.grace_until ? formatDateTime(v.grace_until) : "soon"}</strong>. After that, regular checks stop and a report reads
        at most 25 pages until it is verified.
      </>
    ) : (
      <>
        Until then StreamScale reads at most {v.report_pages} pages of it, in one report
        {v.free_report_used ? " (already used)" : ""}, and does not check it regularly.
      </>
    );

  return (
    <Card title="Verify that this is your website" subtitle="One of the three ways is enough" id="verify">
      <div className={v.status === "grace" ? "notice warning" : "notice"} role="note">
        StreamScale reads and watches only websites whose owners have shown that they control them. {limits}
      </div>
      <ol className="steps">
        <li>
          <strong>DNS record</strong>, if you manage the domain: add a TXT record named <code>{v.dns_name}</code> (often written{" "}
          <code>@</code>) with this value. It can take up to an hour to be seen.
          <Snippet label="Value of the TXT record" code={v.dns_value} />
        </li>
        <li>
          <strong>Meta tag</strong>, if you can edit the start page: put this line inside its <code>&lt;head&gt;</code>.
          <Snippet label="Meta tag for the start page" code={v.meta_tag} />
        </li>
        <li>
          <strong>File</strong>, if you can upload files: make <code>{v.file_url}</code> a text file with only this code.
          <Snippet label="Content of the file" code={v.file_content} />
        </li>
      </ol>
      <div className="row wrap">
        <button className="btn btn-primary" onClick={() => void check()} disabled={busy}>
          {busy ? "Checking…" : "Check now"}
        </button>
        {v.checked_at && !attempts ? <span className="muted">Last checked {formatDateTime(v.checked_at)}: not found.</span> : null}
      </div>
      {attempts ? (
        <div role="status">
          <ul className="verify-results" aria-label="What the check found">
            {attempts.map((a) => (
              <li key={a.method} className={a.found ? "ok" : undefined}>
                <strong>{WAYS[a.method]}:</strong> {reasonText(a.reason)}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {error ? (
        <p className="field-error" role="alert">
          {error.userMessage}
        </p>
      ) : null}
      <p className="muted">The code is not secret: anyone can see it on your website. Once verified, you can remove it.</p>
    </Card>
  );
}

import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { type Site, sitesApi } from "../api/sites";
import { Card } from "../components/Card";
import { Confirm } from "../components/extraction/Confirm";
import { BackLink, SiteTabs } from "../components/sites/SiteTabs";
import { VerifyCard } from "../components/sites/Verification";
import { ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatDateTime } from "../lib/format";
import { Link, useRouter } from "../lib/router";

const toApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
const METHOD = { dns: "DNS record", meta: "meta tag", file: "file", operator: "an administrator" };

/** P1-3: name, business line, verification and deletion of a website. */
export function SiteSettingsPage({ siteId }: { siteId: string }) {
  const [justVerified, setJustVerified] = useState(false);
  const state = useResource((signal) => sitesApi.get(siteId, signal), siteId);
  const site = state.data;
  const v = site?.verification;
  return (
    <main className="grid">
      <div className="span-12">
        <BackLink />
        <SiteTabs siteId={siteId} current="settings" name={site?.name} />
        {state.loading ? <LoadingState height={320} label="Loading website" /> : null}
        {state.error && !site ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
        {site && justVerified ? (
          <div className="notice" role="status">
            Verified{v?.method ? ` by ${METHOD[v.method]}` : ""}. Reports can read up to {site.page_limit.max} pages, and{" "}
            <Link to={`/websites/${siteId}/reliability`}>regular checks</Link> are available.{" "}
            <Link to={`/websites/${siteId}`}>Back to the overview</Link>
          </div>
        ) : null}
        {site ? (
          <VerifyCard
            site={site}
            onVerified={(s) => {
              if (s.verification?.status === "verified") setJustVerified(true);
              if (s.verification?.status !== v?.status) state.reload();
            }}
          />
        ) : null}
      </div>
      {site ? (
        <>
          <div className="span-12">
            <Details site={site} onSaved={state.reload} />
          </div>
          <div className="span-12">
            <Remove site={site} />
          </div>
        </>
      ) : null}
    </main>
  );
}

function Details({ site, onSaved }: { site: Site; onSaved: () => void }) {
  const [name, setName] = useState(site.name);
  const [business, setBusiness] = useState(site.business ?? "");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const newName = name.trim() !== site.name;
  const newBusiness = business.trim() !== (site.business ?? "");
  const v = site.verification;

  const save = async (e: FormEvent) => {
    e.preventDefault();
    setSaved(false);
    setError(null);
    if (!name.trim()) {
      setProblem("Give the website a name.");
      return;
    }
    setProblem(null);
    setBusy(true);
    try {
      await sitesApi.change(site.site_id, {
        ...(newName ? { name: name.trim() } : {}),
        ...(newBusiness ? { business: business.trim() } : {}),
      });
      setSaved(true);
      onSaved();
    } catch (err) {
      setError(toApiError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card title="About the website" subtitle={site.url} id="site-details">
      <form className="form" onSubmit={(e) => void save(e)} noValidate aria-label="About the website">
        <label className="field">
          <span>Name</span>
          <input
            value={name}
            maxLength={100}
            onChange={(e) => setName(e.target.value)}
            aria-invalid={problem !== null}
            aria-describedby={problem ? "site-name-err" : undefined}
          />
        </label>
        {problem ? (
          <p id="site-name-err" className="field-error" role="alert">
            {problem}
          </p>
        ) : null}
        <label className="field">
          <span>Your business, in one line (optional)</span>
          <input
            value={business}
            maxLength={120}
            placeholder="for example: bakery in Leeds, orders by phone"
            onChange={(e) => setBusiness(e.target.value.replace(/[\r\n\t]/g, " "))}
          />
          <small className="hint">The AI guide uses it to say why something matters to your customers.</small>
        </label>
        {error ? <ErrorState error={error} /> : null}
        <div className="row wrap">
          <button type="submit" className="btn btn-primary" disabled={busy || (!newName && !newBusiness)}>
            {busy ? "Saving…" : "Save"}
          </button>
          {saved && !newName && !newBusiness ? (
            <span className="muted" role="status">
              Saved.
            </span>
          ) : null}
        </div>
      </form>
      <p className="footnote">
        {v?.status === "verified" && v.verified_at
          ? `Verified on ${formatDateTime(v.verified_at)}. `
          : ""}
        The time zone, the code for counting visitors and their statistics are under{" "}
        <Link to={`/websites/${site.site_id}/visitors`}>Visitors</Link>; outage checks are under{" "}
        <Link to={`/websites/${site.site_id}/reliability`}>Reliability</Link>.
      </p>
    </Card>
  );
}

function Remove({ site }: { site: Site }) {
  const { navigate } = useRouter();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const remove = async () => {
    setError(null);
    setBusy(true);
    try {
      await sitesApi.remove(site.site_id);
      navigate("/websites?deleted=1", { replace: true });
    } catch (e) {
      setError(toApiError(e));
      setAsking(false);
      setBusy(false);
    }
  };
  return (
    <Card title="Delete the website" subtitle="Removes it from StreamScale; the website itself is not touched" id="site-delete">
      <div>
        <button className="btn btn-danger-outline" onClick={() => setAsking(true)} disabled={busy}>
          Delete website
        </button>
      </div>
      {error ? <ErrorState error={error} /> : null}
      {asking ? (
        <Confirm
          title={`Delete “${site.name}”?`}
          body="The website is removed from StreamScale with all of its reports and visitor statistics. This cannot be undone. The website itself is not touched."
          confirmLabel="Delete permanently"
          busy={busy}
          onConfirm={() => void remove()}
          onCancel={() => setAsking(false)}
        />
      ) : null}
    </Card>
  );
}

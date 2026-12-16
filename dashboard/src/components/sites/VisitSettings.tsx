import { useState } from "react";
import { ApiError } from "../../api/client";
import { type Installation, type Site, type SiteChange, sitesApi } from "../../api/sites";
import { Card } from "../Card";
import { Confirm } from "../extraction/Confirm";
import { ErrorState } from "../States";
import { InstallSteps } from "./Installation";
import { timeZones } from "./visits";

type Question = "key" | "delete";

const QUESTIONS: Record<Question, { title: string; body: string; label: string }> = {
  key: {
    title: "Replace the key?",
    body: "Visits stop being counted until the new line is on the website. Everybody then counts as a new visitor. Statistics so far stay.",
    label: "Replace the key",
  },
  delete: {
    title: "Delete all visitor statistics?",
    body: "All visits and daily totals of this website are deleted. This cannot be undone. The website and its reports stay, and new visits are counted.",
    label: "Delete permanently",
  },
};

/** Time zone, switching off, a new key, deletion, and the installation again. */
export function VisitSettings({
  site,
  installation,
  showInstall,
  onChanged,
}: {
  site: Site;
  installation: Installation;
  showInstall: boolean;
  onChanged: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState<Question | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const [done, setDone] = useState("");
  const own = Intl.DateTimeFormat().resolvedOptions().timeZone;

  const act = async (what: () => Promise<unknown>, message: string) => {
    setBusy(true);
    setError(null);
    setDone("");
    try {
      await what();
      setDone(message);
      onChanged();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(false);
      setAsking(null);
    }
  };
  const change = (c: SiteChange, message: string) => act(() => sitesApi.change(site.site_id, c), message);

  return (
    <Card title="Settings" id="visit-settings">
      <div className="row wrap">
        <label className="field inline">
          <span>Time zone of the days</span>
          <select
            className="select"
            value={site.time_zone}
            disabled={busy}
            onChange={(e) => void change({ time_zone: e.target.value }, "The time zone was changed.")}
          >
            {timeZones(site.time_zone).map((z) => (
              <option key={z}>{z}</option>
            ))}
          </select>
        </label>
        {own && own !== site.time_zone ? (
          <button className="btn" disabled={busy} onClick={() => void change({ time_zone: own }, "The time zone was changed.")}>
            Use {own}
          </button>
        ) : null}
        <button
          className="btn"
          disabled={busy}
          onClick={() =>
            void change({ tracking: !site.tracking }, site.tracking ? "Visits are no longer counted." : "Visits are counted again.")
          }
        >
          {site.tracking ? "Stop counting" : "Start counting"}
        </button>
        <button className="btn" disabled={busy} onClick={() => setAsking("key")}>
          New key
        </button>
        <button className="btn btn-danger-outline" disabled={busy} onClick={() => setAsking("delete")}>
          Delete statistics
        </button>
      </div>
      <p className="footnote">A new time zone applies to the last 6 days and from now on; older days stay as they were.</p>
      {done ? (
        <p className="muted" role="status">
          {done}
        </p>
      ) : null}
      {error ? <ErrorState error={error} /> : null}
      {asking ? (
        <Confirm
          key={asking}
          title={QUESTIONS[asking].title}
          body={QUESTIONS[asking].body}
          confirmLabel={QUESTIONS[asking].label}
          busy={busy}
          onConfirm={() =>
            void (asking === "key"
              ? change({ new_key: true }, "The key was replaced. Put the new line on the website.")
              : act(() => sitesApi.removeStats(site.site_id), "All visitor statistics were deleted."))
          }
          onCancel={() => setAsking(null)}
        />
      ) : null}
      {showInstall ? (
        <details className="json">
          <summary>Code for the website</summary>
          <InstallSteps installation={installation} host={site.host} />
        </details>
      ) : null}
    </Card>
  );
}

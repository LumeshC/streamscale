import { type FormEvent, useState } from "react";
import { ApiError } from "../../api/client";
import { api, type Profile, type RenderMode } from "../../api/extraction";
import { MAX_URLS, parseUrlList, urlProblem } from "../../lib/urls";
import { AIChoices, aiRequestFrom, emptyChoices } from "./ai";
import { useRouter } from "../../lib/router";

type Mode = "single" | "batch";

/** Single-URL and batch submission (one API endpoint, 1–100 URLs). */
export function SubmitForm() {
  const { navigate } = useRouter();
  const [mode, setMode] = useState<Mode>("single");
  const [single, setSingle] = useState("");
  const [batch, setBatch] = useState("");
  const [profile, setProfile] = useState<Profile>("auto");
  const [render, setRender] = useState<RenderMode>("auto");
  const [ocr, setOcr] = useState(false);
  const [refresh, setRefresh] = useState(false);
  const [ai, setAi] = useState(emptyChoices);
  const [problems, setProblems] = useState<string[]>([]);
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setFormError(null);
    let urls: string[];
    if (mode === "single") {
      const u = single.trim();
      const p = u ? urlProblem(u) : "Enter a URL.";
      if (p) {
        setProblems([p]);
        return;
      }
      urls = [u];
    } else {
      const parsed = parseUrlList(batch);
      if (parsed.urls.length === 0) {
        setProblems(["Enter at least one URL (one per line)."]);
        return;
      }
      if (parsed.problems.length) {
        setProblems(parsed.problems.map((p) => (p.index >= MAX_URLS ? p.reason : `Line ${p.index + 1}: ${p.reason}`)));
        return;
      }
      urls = parsed.urls;
    }
    const { request: aiRequest, problem: aiProblem } = aiRequestFrom(ai);
    if (aiProblem) {
      setProblems([aiProblem]);
      return;
    }
    setProblems([]);
    setBusy(true);
    try {
      const job = await api.submit({
        urls,
        profile,
        render,
        options: { ocr },
        ...(aiRequest ? { ai: aiRequest } : {}),
        ...(refresh ? { refresh: true } : {}),
      });
      navigate(`/extractions/${job.job_id}`);
    } catch (err) {
      const ae = err instanceof ApiError ? err : null;
      if (ae?.code === "invalid_parameter" && ae.details?.length) {
        // Map urls[i] back to what the user typed.
        setProblems(
          ae.details.map((d) => {
            const m = /^urls\[(\d+)\]$/.exec(d.field);
            if (m) return mode === "single" ? d.reason : `Line ${Number(m[1]) + 1}: ${d.reason}`;
            return `${d.field}: ${d.reason}`;
          }),
        );
      } else {
        setFormError(ae ? `${ae.userMessage}${ae.requestId ? ` (request ${ae.requestId})` : ""}` : "Submission failed.");
      }
    } finally {
      setBusy(false);
    }
  };

  const errId = problems.length ? "submit-problems" : undefined;
  const lines = parseUrlList(batch).urls.length;

  return (
    <form className="form" onSubmit={(e) => void submit(e)} noValidate aria-label="Submit URLs for extraction">
      <div className="segmented" role="tablist" aria-label="Submission type">
        {(["single", "batch"] as const).map((m) => (
          <button
            key={m}
            type="button"
            role="tab"
            aria-selected={mode === m}
            aria-pressed={mode === m}
            onClick={() => {
              setMode(m);
              setProblems([]);
            }}
          >
            {m === "single" ? "Single URL" : "Batch"}
          </button>
        ))}
      </div>
      {mode === "single" ? (
        <div className="field">
          <label htmlFor="url">URL</label>
          <input
            id="url"
            type="url"
            inputMode="url"
            placeholder="https://example.com/article"
            value={single}
            onChange={(e) => setSingle(e.target.value)}
            aria-invalid={problems.length > 0}
            aria-describedby={errId}
          />
        </div>
      ) : (
        <div className="field">
          <label htmlFor="urls">
            URLs <span className="hint">one per line, up to {MAX_URLS} ({lines} entered)</span>
          </label>
          <textarea
            id="urls"
            rows={6}
            placeholder={"https://example.com/a\nhttps://example.org/report.pdf"}
            value={batch}
            onChange={(e) => setBatch(e.target.value)}
            aria-invalid={problems.length > 0}
            aria-describedby={errId}
            spellCheck={false}
          />
        </div>
      )}
      <div className="row wrap">
        <div className="field inline">
          <label htmlFor="profile">Profile</label>
          <select id="profile" className="select" value={profile} onChange={(e) => setProfile(e.target.value as Profile)}>
            <option value="auto">Auto-detect</option>
            <option value="generic">Generic</option>
            <option value="news">News article</option>
            <option value="ecommerce">Product page</option>
          </select>
        </div>
        <div className="field inline">
          <label htmlFor="render">JavaScript</label>
          <select id="render" className="select" value={render} onChange={(e) => setRender(e.target.value as RenderMode)}>
            <option value="auto">Render when needed</option>
            <option value="never">Never render</option>
            <option value="always">Always render</option>
          </select>
        </div>
        <label className="check">
          <input type="checkbox" checked={ocr} onChange={(e) => setOcr(e.target.checked)} /> OCR images
        </label>
        <label className="check" title="Without this, a page fetched in the last hour is reused">
          <input type="checkbox" checked={refresh} onChange={(e) => setRefresh(e.target.checked)} /> Fetch again
        </label>
      </div>
      <AIChoices value={ai} onChange={setAi} idPrefix="submit" />
      {problems.length ? (
        <ul id="submit-problems" className="field-errors" role="alert">
          {problems.map((p, i) => (
            <li key={i}>{p}</li>
          ))}
        </ul>
      ) : null}
      {formError ? (
        <div className="form-error" role="alert">
          {formError}
        </div>
      ) : null}
      <div>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Submitting…" : "Extract"}
        </button>
      </div>
    </form>
  );
}

// Phase 10: a document's version history and a comparison of two versions.
// Page text is untrusted: rendered as React text only.
import { useState } from "react";
import { api, type ChangeSummary, type DocumentVersion, type Hunk, type KeyedChange } from "../api/extraction";
import { Card } from "../components/Card";
import { DataTable } from "../components/DataTable";
import { PageTitle } from "../components/PageTitle";
import { ScrollArea } from "../components/ScrollArea";
import { ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatDateTime } from "../lib/format";
import { Link } from "../lib/router";

/** One line describing what changed in a version. */
export function summaryText(kind: string, s: ChangeSummary): string {
  if (kind === "first") return "First version";
  if (s.previous_available === false) return "Changed (the previous content was deleted)";
  const parts: string[] = [];
  if (s.title_changed) parts.push("title changed");
  const t = s.text;
  if (t && (t.paragraphs_added || t.paragraphs_removed || t.paragraphs_changed)) {
    parts.push(`text: +${t.paragraphs_added} −${t.paragraphs_removed} ~${t.paragraphs_changed} paragraphs`);
  }
  const keyed = (label: string, d?: { added: number; removed: number; changed: number }) => {
    if (d && d.added + d.removed + d.changed > 0) parts.push(`${label}: +${d.added} −${d.removed} ~${d.changed}`);
  };
  keyed("metadata", s.metadata);
  keyed("structured data", s.structured);
  if (s.links && s.links.added + s.links.removed > 0) parts.push(`links: +${s.links.added} −${s.links.removed}`);
  return parts.length ? parts.join(" · ") : "Changed";
}

function HunkView({ h }: { h: Hunk }) {
  if (h.op === "equal" && !h.paragraphs) {
    return <li className="hunk hunk-skip">… {h.count} unchanged paragraphs …</li>;
  }
  return (
    <>
      {(h.paragraphs ?? []).map((p, i) => (
        <li key={i} className={`hunk hunk-${h.op}`}>
          <span className="hunk-mark" aria-hidden>
            {h.op === "insert" ? "+" : h.op === "delete" ? "−" : " "}
          </span>
          <span className="sr-only">{h.op === "insert" ? "Added: " : h.op === "delete" ? "Removed: " : ""}</span>
          {p}
        </li>
      ))}
    </>
  );
}

const show = (v: unknown) => (v == null ? "—" : typeof v === "string" ? v : JSON.stringify(v));

function Changes({ title, rows }: { title: string; rows?: KeyedChange[] }) {
  if (!rows?.length) return null;
  return (
    <ScrollArea label={title}>
      <table className="data">
        <caption>{title}</caption>
        <thead>
          <tr>
            <th scope="col">Key</th>
            <th scope="col">Before</th>
            <th scope="col">After</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.key}>
              <td>
                <code>{r.key}</code>
              </td>
              <td>{show(r.from)}</td>
              <td>{show(r.to)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </ScrollArea>
  );
}

function Compare({ documentId, from, to }: { documentId: string; from: number; to: number }) {
  const state = useResource(
    (signal) => api.compareVersions(documentId, from, to, signal),
    `${documentId}/${from}/${to}`,
  );
  if (state.loading) return <LoadingState height={160} label="Comparing" />;
  if (!state.data) return state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null;
  const d = state.data.diff;
  return (
    <div className="compare" aria-label={`Changes from version ${from} to ${to}`}>
      {d.unchanged ? <p className="muted">No differences in the normalized content.</p> : null}
      {d.title ? (
        <p>
          Title: <del>{d.title[0] ?? "—"}</del> → <ins>{d.title[1] ?? "—"}</ins>
        </p>
      ) : null}
      <p className="hint">
        Text: {d.text.paragraphs_added} paragraphs added, {d.text.paragraphs_removed} removed. Clock times and relative
        times (“5 minutes ago”) are masked and never count as changes.
        {d.text.truncated ? " The diff was shortened." : ""}
      </p>
      {d.text.hunks.some((h) => h.op !== "equal") ? (
        <ol className="hunks" aria-label="Text changes">
          {d.text.hunks.map((h, i) => (
            <HunkView key={i} h={h} />
          ))}
        </ol>
      ) : null}
      <Changes title="Metadata changes" rows={d.metadata_changes} />
      <Changes title="Structured data changes" rows={d.structured_changes} />
      {d.links.added.length || d.links.removed.length ? (
        <div className="small">
          <strong>Links</strong>: {d.links.added.length} added, {d.links.removed.length} removed
          <ul className="links">
            {d.links.added.slice(0, 20).map((l) => (
              <li key={"+" + l}>+ {l}</li>
            ))}
            {d.links.removed.slice(0, 20).map((l) => (
              <li key={"-" + l}>− {l}</li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}

export function DocumentPage({ documentId }: { documentId: string }) {
  const state = useResource((signal) => api.getDocument(documentId, signal), documentId);
  const [pair, setPair] = useState<[number, number] | null>(null);
  if (state.loading) {
    return (
      <main>
        <LoadingState height={240} label="Loading document" />
      </main>
    );
  }
  if (!state.data) {
    return (
      <main>
        <PageTitle title="Document history" />
        {state.error ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      </main>
    );
  }
  const { document: doc, versions } = state.data;
  const available = versions.filter((v) => v.content_available).map((v) => v.version);
  const current: [number, number] | null =
    pair ?? (available.length >= 2 ? [available[1], available[0]] : null);
  return (
    <main className="grid">
      <div className="span-12">
        <p className="back">
          <Link to="/extractions">← All extractions</Link>
        </p>
        <Card
          title="Document history"
          page
          subtitle={doc.canonical_url}
          id="document"
          actions={<span className="pill">{versions.length === 1 ? "1 version" : `${versions.length} versions`}</span>}
        >
          <p className="hint">
            Profile {doc.profile} · JavaScript {doc.render}
            {doc.ocr ? " · OCR" : ""} · {doc.config_version}
            {doc.last_checked_at ? ` · last fetched ${formatDateTime(doc.last_checked_at)}` : ""}. A new version is
            recorded only when the normalized content changes.
          </p>
          <DataTable<DocumentVersion>
            caption="Versions"
            rows={versions}
            rowKey={(v) => String(v.version)}
            columns={[
              { key: "v", header: "Version", numeric: true, render: (v) => `v${v.version}` },
              { key: "at", header: "Extracted", render: (v) => formatDateTime(v.extracted_at) },
              { key: "what", header: "What changed", render: (v) => summaryText(v.change_kind, v.change_summary) },
              {
                key: "checks",
                header: "Seen",
                numeric: true,
                render: (v) => `${v.checks}×`,
              },
              {
                key: "content",
                header: "Content",
                render: (v) =>
                  v.content_available && v.job_id && v.source_id ? (
                    <Link to={`/extractions/${v.job_id}/sources/${v.source_id}`}>Open</Link>
                  ) : (
                    <span className="muted">deleted</span>
                  ),
              },
            ]}
          />
        </Card>
      </div>
      <div className="span-12">
        <Card title="Compare versions" subtitle="Differences in the normalized content" id="compare">
          {available.length < 2 ? (
            <p className="muted">Two versions with stored content are needed to compare.</p>
          ) : (
            <>
              <div className="row wrap">
                {(["from", "to"] as const).map((which, idx) => (
                  <label key={which} className="field inline">
                    <span>{which === "from" ? "From" : "To"}</span>
                    <select
                      className="select"
                      value={current?.[idx]}
                      onChange={(e) => {
                        const next: [number, number] = [...(current as [number, number])];
                        next[idx] = Number(e.target.value);
                        setPair(next);
                      }}
                    >
                      {available.map((n) => (
                        <option key={n} value={n}>
                          v{n}
                        </option>
                      ))}
                    </select>
                  </label>
                ))}
              </div>
              {current ? <Compare documentId={documentId} from={current[0]} to={current[1]} /> : null}
            </>
          )}
        </Card>
      </div>
    </main>
  );
}

import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { api, type SearchHit, SOURCE_TYPES } from "../api/extraction";
import { Card } from "../components/Card";
import { typeLabel } from "../components/extraction/badges";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatDateTime } from "../lib/format";
import { Link, useRouter } from "../lib/router";

/** Split an API snippet on [[ ]] markers into text and <mark> — never parsed as HTML. */
export function Highlighted({ text }: { text: string }) {
  const parts = text.split(/(\[\[.*?\]\])/g);
  return (
    <>
      {parts.map((p, i) =>
        p.startsWith("[[") && p.endsWith("]]") ? <mark key={i}>{p.slice(2, -2)}</mark> : <span key={i}>{p}</span>,
      )}
    </>
  );
}

export function SearchPage() {
  const { location, navigate } = useRouter();
  const q = location.search.get("q") ?? "";
  const type = location.search.get("type") ?? "";
  const [draft, setDraft] = useState(q);
  const [draftType, setDraftType] = useState(type);
  const [inputError, setInputError] = useState<string | null>(null);
  const [more, setMore] = useState<SearchHit[]>([]);
  const [cursor, setCursor] = useState<string | undefined>();
  const [moreError, setMoreError] = useState<ApiError | null>(null);

  const active = q.trim().length >= 2;
  const state = useResource(
    async (signal) => {
      if (!active) return null;
      const r = await api.search({ q, source_type: type || undefined, limit: 20 }, signal);
      setMore([]);
      setCursor(r.page.next_cursor);
      return r;
    },
    `${q}|${type}`,
  );

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const t = draft.trim();
    if (t.length < 2 || t.length > 200) {
      setInputError("Enter 2 to 200 characters.");
      return;
    }
    setInputError(null);
    const params = new URLSearchParams({ q: t });
    if (draftType) params.set("type", draftType);
    navigate(`/search?${params.toString()}`);
  };

  const loadMore = async () => {
    if (!cursor) return;
    try {
      const r = await api.search({ q, source_type: type || undefined, limit: 20, cursor });
      setMore((m) => [...m, ...r.data]);
      setCursor(r.page.next_cursor);
      setMoreError(null);
    } catch (e) {
      setMoreError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    }
  };

  const hits = [...(state.data?.data ?? []), ...more];
  return (
    <main>
      <Card title="Search" subtitle="Full-text search over your extracted titles and text" id="search">
        <form className="row wrap search-form" onSubmit={submit} role="search" noValidate>
          <label className="field grow">
            <span className="sr-only">Search terms</span>
            <input
              type="search"
              placeholder={'e.g. flood warning   "exact phrase"   -excluded'}
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              aria-invalid={Boolean(inputError)}
              aria-describedby={inputError ? "search-err" : undefined}
            />
          </label>
          <label className="field inline">
            <span className="sr-only">Source type</span>
            <select className="select" value={draftType} onChange={(e) => setDraftType(e.target.value)}>
              <option value="">All types</option>
              {SOURCE_TYPES.map((t) => (
                <option key={t} value={t}>
                  {typeLabel(t)}
                </option>
              ))}
            </select>
          </label>
          <button className="btn btn-primary" type="submit">
            Search
          </button>
        </form>
        {inputError ? (
          <p id="search-err" className="field-error" role="alert">
            {inputError}
          </p>
        ) : null}
        {!active ? (
          <EmptyState title="Search your extraction results" hint="Words, “quoted phrases”, or -excluded terms." />
        ) : state.loading ? (
          <LoadingState height={160} label="Searching" />
        ) : state.error && !state.data ? (
          <ErrorState error={state.error} onRetry={state.reload} />
        ) : hits.length === 0 ? (
          <EmptyState title={`No results for “${q}”`} hint="Try fewer or different words." />
        ) : (
          <>
            <ol className="hits" aria-label="Search results">
              {hits.map((h) => (
                <li key={`${h.source_id}`}>
                  <Link to={`/extractions/${h.job_id}/sources/${h.source_id}`} className="hit-title">
                    {h.title || h.url}
                  </Link>
                  <div className="hit-meta">
                    <span className="pill">{typeLabel(h.source_type)}</span> <span title={h.url}>{h.url}</span> ·{" "}
                    {formatDateTime(h.extracted_at)}
                  </div>
                  <p className="snippet">
                    <Highlighted text={h.snippet} />
                  </p>
                </li>
              ))}
            </ol>
            {moreError ? <ErrorState error={moreError} onRetry={() => void loadMore()} /> : null}
            {cursor ? (
              <button className="btn load-more" onClick={() => void loadMore()}>
                More results
              </button>
            ) : null}
          </>
        )}
      </Card>
    </main>
  );
}

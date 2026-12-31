// Result preview for every source type. All extracted content is untrusted:
// it is rendered as React text (never innerHTML), external links are limited
// to http(s) with noopener/noreferrer, and remote images are linked, not loaded
// (loading them would contact third-party servers from the viewer's browser).
import type { ReactNode } from "react";
import { ScrollArea } from "../ScrollArea";
import { apiHref, type ExtractionResult } from "../../api/extraction";
import { humanize } from "../../lib/format";
import { typeLabel } from "./badges";

const MAX_JSON_CHARS = 60_000;
const MAX_TABLE_ROWS = 50;

type Obj = Record<string, unknown>;
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const str = (v: unknown): string => (v == null ? "" : typeof v === "string" ? v : JSON.stringify(v));

export function safeHref(u: unknown): string | null {
  if (typeof u !== "string") return null;
  try {
    const p = new URL(u);
    return p.protocol === "http:" || p.protocol === "https:" ? p.toString() : null;
  } catch {
    return null;
  }
}

export function ExternalLink({ href, children }: { href: unknown; children?: ReactNode }) {
  const safe = safeHref(href);
  if (!safe) return <span>{children ?? str(href)}</span>;
  return (
    <a href={safe} target="_blank" rel="noopener noreferrer nofollow">
      {children ?? safe}
    </a>
  );
}

function bytes(n: number | null | undefined): string {
  if (n == null) return "";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

function KV({ rows }: { rows: [string, ReactNode][] }) {
  const shown = rows.filter(([, v]) => v !== null && v !== undefined && v !== "");
  if (!shown.length) return null;
  return (
    <dl className="kv">
      {shown.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function Rows({ header, rows, caption }: { header: unknown[]; rows: unknown[][]; caption: string }) {
  const width = Math.max(header.length, ...rows.map((r) => r.length), 0);
  return (
    <ScrollArea label={caption} style={{ maxHeight: 360, overflow: "auto" }}>
      <table className="data">
        <caption className="sr-only">{caption}</caption>
        {header.length ? (
          <thead>
            <tr>
              {Array.from({ length: width }, (_, i) => (
                <th key={i} scope="col">
                  {str(header[i])}
                </th>
              ))}
            </tr>
          </thead>
        ) : null}
        <tbody>
          {rows.slice(0, MAX_TABLE_ROWS).map((r, i) => (
            <tr key={i}>
              {Array.from({ length: width }, (_, j) => (
                <td key={j}>{str(r[j])}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </ScrollArea>
  );
}

function JsonBlock({ value, label }: { value: unknown; label: string }) {
  let text = JSON.stringify(value, null, 2) ?? "";
  const cut = text.length > MAX_JSON_CHARS;
  if (cut) text = text.slice(0, MAX_JSON_CHARS);
  return (
    <details className="json">
      <summary>{label}</summary>
      <pre>{text}</pre>
      {cut ? <p className="muted">Preview cut at {MAX_JSON_CHARS.toLocaleString()} characters; download the result for everything.</p> : null}
    </details>
  );
}

/** Profile- and type-specific structured views. */
function Structured({ r }: { r: ExtractionResult }) {
  const sd = r.structured_data;
  if (!sd) return null;
  const parts: ReactNode[] = [];

  if (isObj(sd.article)) {
    const a = sd.article;
    parts.push(
      <section key="article" aria-label="Article">
        <h2>Article</h2>
        <KV
          rows={[
            ["Headline", str(a.headline)],
            ["Author", Array.isArray(a.author) ? a.author.join(", ") : str(a.author)],
            ["Published", str(a.published_at)],
            ["Modified", str(a.modified_at)],
            ["Section", str(a.section)],
            ["Publisher", str(a.publisher)],
            ["Words", str(a.word_count)],
          ]}
        />
      </section>,
    );
  }
  if (isObj(sd.product)) {
    const p = sd.product;
    const offers = Array.isArray(p.offers) ? (p.offers as Obj[]) : [];
    const rating = isObj(p.aggregate_rating) ? p.aggregate_rating : null;
    parts.push(
      <section key="product" aria-label="Product">
        <h2>Product</h2>
        <KV
          rows={[
            ["Name", str(p.name)],
            ["Brand", str(p.brand)],
            ["SKU", str(p.sku)],
            ["GTIN", str(p.gtin)],
            ["Rating", rating ? `${str(rating.value)} (${str(rating.count)} reviews)` : ""],
            ["Description", str(p.description)],
          ]}
        />
        {offers.length ? (
          <Rows
            caption="Offers"
            header={["Price", "Currency", "Availability", "Seller"]}
            rows={offers.map((o) => [o.price, o.currency, o.availability, o.seller])}
          />
        ) : null}
        {Array.isArray(p.images) && p.images.length ? (
          <p className="muted">
            Images:{" "}
            {(p.images as unknown[]).slice(0, 5).map((u, i) => (
              <span key={i}>
                <ExternalLink href={u}>image {i + 1}</ExternalLink>{" "}
              </span>
            ))}
          </p>
        ) : null}
      </section>,
    );
  }
  if (r.source_type === "csv" && Array.isArray(sd.rows)) {
    const cols = Array.isArray(sd.columns) ? (sd.columns as Obj[]) : [];
    parts.push(
      <section key="csv" aria-label="Table preview">
        <h2>
          Table <span className="hint">{str(sd.row_count)} rows · first {Math.min(MAX_TABLE_ROWS, (sd.rows as unknown[]).length)} shown</span>
        </h2>
        <Rows caption="CSV rows" header={cols.map((c) => `${str(c.name)} (${str(c.type)})`)} rows={sd.rows as unknown[][]} />
      </section>,
    );
  }
  if (r.source_type === "xlsx" && Array.isArray(sd.sheets)) {
    for (const [i, sh] of (sd.sheets as Obj[]).entries()) {
      parts.push(
        <section key={`sheet-${i}`} aria-label={`Sheet ${str(sh.name)}`}>
          <h2>
            Sheet “{str(sh.name)}” <span className="hint">{str(sh.row_count)} rows</span>
          </h2>
          <Rows caption={`Sheet ${str(sh.name)}`} header={(sh.header as unknown[]) ?? []} rows={(sh.rows as unknown[][]) ?? []} />
        </section>,
      );
    }
  }
  if (r.source_type === "zip" && Array.isArray(sd.entries)) {
    parts.push(
      <section key="zip" aria-label="Archive entries">
        <h2>Archive entries</h2>
        <Rows
          caption="ZIP entries"
          header={["Name", "Type", "Status", "Size", "Note"]}
          rows={(sd.entries as Obj[]).map((e) => [e.name, typeLabel(e.source_type as string), e.status, bytes(e.size as number), e.error ?? e.title ?? ""])}
        />
      </section>,
    );
  }
  if (r.source_type === "image" && isObj(sd.image)) {
    const im = sd.image;
    parts.push(
      <section key="image" aria-label="Image">
        <h2>Image</h2>
        <KV
          rows={[
            ["Format", str(im.format)],
            ["Size", `${str(im.width)} × ${str(im.height)}`],
            ["Mode", str(im.mode)],
            ...Object.entries(isObj(im.exif) ? im.exif : {}).map(([k, v]) => [k, str(v)] as [string, ReactNode]),
          ]}
        />
      </section>,
    );
  }
  if (r.source_type === "pdf" && Array.isArray(sd.pages)) {
    parts.push(
      <section key="pdf" aria-label="Pages">
        <h2>
          Pages <span className="hint">{str(sd.page_count)}</span>
        </h2>
      </section>,
    );
  }
  if (r.source_type === "rest_api") {
    parts.push(
      <section key="api" aria-label="API pages">
        <h2>API response</h2>
        <KV rows={[["Pages fetched", str(sd.page_count)], ["Records", str(sd.record_count)]]} />
      </section>,
    );
  }
  return (
    <>
      {parts}
      <JsonBlock value={sd} label="All structured data (JSON)" />
    </>
  );
}

export function ResultView({ r }: { r: ExtractionResult }) {
  const meta = r.metadata ?? {};
  const simpleMeta = Object.entries(meta).filter(([, v]) => v !== null && typeof v !== "object");
  return (
    <div className="result">
      <KV
        rows={[
          ["Type", `${typeLabel(r.source_type)} (${r.content_type})`],
          ["Final URL", <ExternalLink key="u" href={r.final_url} />],
          ["Status", r.status === "partial" ? "Partial (a size limit was reached)" : "Complete"],
          ["Profile", r.profile],
          ["Extracted", new Date(r.extraction_timestamp).toLocaleString()],
          ["Connector", `${r.connector_name} ${r.connector_version}`],
          ["Size", bytes(r.bytes_fetched)],
          ["Content hash", <code key="h">{r.content_hash}</code>],
        ]}
      />
      {r.redirect_chain?.length ? (
        <p className="muted">
          Redirects: {r.redirect_chain.map((h) => `${h.status} ${h.url}`).join(" → ")} → {r.final_url}
        </p>
      ) : null}
      {r.warnings.length ? (
        <section aria-label="Warnings" className="warnings">
          <h2>Warnings</h2>
          <ul>
            {r.warnings.map((w, i) => (
              <li key={i}>
                <strong>{humanize(w.code)}</strong>: {w.message}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      <Structured r={r} />
      <section aria-label="Extracted text">
        <h2>
          Text <span className="hint">{r.text_length.toLocaleString()} characters</span>
        </h2>
        {r.extracted_text ? (
          <pre className="text">{r.extracted_text}</pre>
        ) : r.text_length ? (
          <p className="muted">The text is too long to preview here; download the text artifact below.</p>
        ) : (
          <p className="muted">No text was extracted from this source.</p>
        )}
      </section>
      {r.discovered_links.length ? (
        <section aria-label="Links">
          <h2>
            Links <span className="hint">{r.discovered_links.length} found (not followed)</span>
          </h2>
          <ul className="links">
            {r.discovered_links.slice(0, 100).map((l, i) => (
              <li key={i}>
                <span className="pill">{l.kind}</span> <ExternalLink href={l.url}>{l.text || l.url}</ExternalLink>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {simpleMeta.length ? (
        <details className="json">
          <summary>Metadata</summary>
          <KV rows={simpleMeta.map(([k, v]) => [humanize(k), str(v)] as [string, ReactNode])} />
        </details>
      ) : null}
      <section aria-label="Downloads">
        <h2>Downloads</h2>
        <div className="row wrap">
          {r.artifacts.map((a) => (
            <a key={a.name} className="btn" href={apiHref(a.href)} download>
              {{ raw: "Original file", text: "Text", result: "Result JSON", structured: "Structured data" }[a.name] ?? a.name}
              {a.size_bytes != null ? <span className="hint"> {bytes(a.size_bytes)}</span> : null}
            </a>
          ))}
        </div>
      </section>
    </div>
  );
}

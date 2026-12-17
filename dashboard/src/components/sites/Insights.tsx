// Phase 15.1: load time, what customers look for, and how the website appears elsewhere.
import type { CustomerItem, Measurement, Profile, SpeedPage } from "../../api/sites";
import { formatBytes, formatCount, formatMs, humanize } from "../../lib/format";
import { Card } from "../Card";
import { DataTable } from "../DataTable";
import { ExternalLink } from "../extraction/ResultView";
import { StatusBadge, type Tone } from "../StatusBadge";
import { Expander } from "./Expander";
import { errorText } from "./findings";

const GOOD_MS = 2500;
const POOR_MS = 4000;

/** Google's rating of the time until the largest content is visible. */
export function rating(lcp: number): { tone: Tone; label: string } {
  if (lcp <= GOOD_MS) return { tone: "good", label: "Good" };
  return lcp <= POOR_MS ? { tone: "warning", label: "Could be faster" } : { tone: "critical", label: "Slow" };
}

function Visible({ m }: { m: Measurement | null }) {
  if (!m || m.error_code) return <small>{m?.error_code ? errorText(m.error_code, null) ?? "Not measured" : "Not measured"}</small>;
  if (m.lcp_ms === null) return <small>Not measured</small>;
  return (
    <div className="url-cell">
      <span>{formatMs(m.lcp_ms)}</span>
      <small>{m.incomplete ? "Incomplete, not judged" : <StatusBadge {...rating(m.lcp_ms)} />}</small>
    </div>
  );
}

const loaded = (m: Measurement | null) =>
  !m || m.error_code ? "—" : m.load_ms === null ? "did not finish" : formatMs(m.load_ms);

const FILE_TYPES: Record<string, string> = {
  document: "Page", script: "Script", stylesheet: "Style sheet", image: "Image", font: "Font", media: "Audio or video", other: "Other",
};

export function LoadTime({ pages }: { pages: SpeedPage[] }) {
  const measured = (p: SpeedPage) => [p.phone, p.desktop].find((m) => m && !m.error_code) ?? null;
  return (
    <Card title="Load time" subtitle="The start page and the pages most pages link to, opened in a browser" id="speed">
      <DataTable
        caption="Load time"
        rows={pages}
        rowKey={(p) => p.url}
        columns={[
          {
            key: "page",
            header: "Page",
            render: (p) => (
              <div className="url-cell">
                <ExternalLink href={p.url}>{p.title ?? p.url}</ExternalLink>
                {p.error_code ? <small>Could not be measured: {errorText(p.error_code, null) ?? humanize(p.error_code)}</small> : null}
              </div>
            ),
          },
          { key: "phone", header: "Phone: main content visible", numeric: true, render: (p) => <Visible m={p.phone} /> },
          { key: "phone-load", header: "Phone: all loaded", numeric: true, render: (p) => loaded(p.phone) },
          { key: "desktop", header: "Computer: main content visible", numeric: true, render: (p) => <Visible m={p.desktop} /> },
          { key: "desktop-load", header: "Computer: all loaded", numeric: true, render: (p) => loaded(p.desktop) },
          {
            key: "size",
            header: "Transferred",
            numeric: true,
            render: (p) => {
              const m = measured(p);
              return m?.bytes == null ? "—" : `${formatBytes(m.bytes)} in ${formatCount(m.requests ?? 0)} files`;
            },
          },
        ]}
      />
      {pages.map((p) => {
        const files = measured(p)?.largest_files ?? [];
        return files.length ? (
          <Expander key={p.url} title={`Largest files of ${p.title ?? p.url}`} count={files.length}>
            <ul className="links">
              {files.map((f, i) => (
                <li key={i}>
                  {formatBytes(f.bytes)} · {FILE_TYPES[f.type] ?? humanize(f.type)}: <ExternalLink href={f.url} />
                </li>
              ))}
            </ul>
          </Expander>
        ) : null;
      })}
      <p className="footnote">
        One simulated visit per device with an empty cache: a phone with a slow mobile connection (1.6 Mbit/s) and a computer with
        10 Mbit/s. Your visitors' times differ. Up to 2.5 s is good, more than 4 s is slow (Google's limits).
      </p>
    </Card>
  );
}

const ITEMS: Record<string, string> = {
  phone: "Telephone number",
  email: "E-mail address",
  form: "Contact form",
  contact: "Contact page",
  address: "Postal address",
  map: "Map or directions",
  hours: "Opening hours",
  prices: "Prices",
  about: "About the business",
  privacy: "Privacy policy",
  terms: "Terms and conditions",
  legal: "Legal notice (imprint)",
};
const STATES: Record<CustomerItem["state"], { tone: Tone; label: string }> = {
  found: { tone: "good", label: "Found" },
  not_found: { tone: "muted", label: "Not found" },
  unknown: { tone: "muted", label: "Cannot tell" },
};

export function Customers({ items, pages }: { items: CustomerItem[]; pages: number }) {
  const unknown = items.some((i) => i.state === "unknown");
  return (
    <Card title="What customers look for" subtitle={`On the ${formatCount(pages)} pages that were read`} id="customers">
      <DataTable
        caption="What customers look for"
        rows={items}
        rowKey={(i) => i.item}
        columns={[
          { key: "item", header: "Information", render: (i) => ITEMS[i.item] ?? humanize(i.item) },
          { key: "state", header: "Result", render: (i) => <StatusBadge {...STATES[i.state]} /> },
          { key: "where", header: "Where, for example", render: (i) => (i.url ? <ExternalLink href={i.url} /> : "—") },
        ]}
      />
      <p className="footnote">
        Not every website needs all of this. "Not found" means: not on the pages that were read, or only in an image or a form that
        StreamScale cannot recognise.
        {unknown ? " \"Cannot tell\": the website is in a language whose words StreamScale does not know." : ""}
      </p>
    </Card>
  );
}

function languageName(code: string): string {
  try {
    return new Intl.DisplayNames(["en"], { type: "language" }).of(code) ?? code;
  } catch {
    return code;
  }
}

const NETWORKS: Record<string, string> = {
  linkedin: "LinkedIn", youtube: "YouTube", x: "X", tiktok: "TikTok", whatsapp: "WhatsApp",
};
const spaced = (type: string) => type.replace(/([a-z])([A-Z])/g, "$1 $2");

export function Appearance({ profile: p }: { profile: Profile }) {
  const host = p.url.replace(/^https?:\/\//, "").replace(/\/$/, "");
  const list = (v: string[], name: (s: string) => string) => (v.length ? v.map(name).join(", ") : "None found");
  return (
    <Card title="How the website appears" subtitle="Its start page in search results and in shared links" id="appearance">
      <div className="previews">
        <figure>
          <figcaption className="subhead">In search results</figcaption>
          <div className="preview">
            <div className="hit-meta">{host}</div>
            <div className="hit-title">{p.title ?? "No title"}</div>
            <p className="snippet">{p.description ?? "No description: the search engine picks a sentence from the page."}</p>
          </div>
        </figure>
        <figure>
          <figcaption className="subhead">When somebody shares the link</figcaption>
          <div className="preview">
            <div className="preview-image">{p.share_image ? "Your image appears here" : "No image declared"}</div>
            <div className="hit-title">{p.share_title ?? p.title ?? host}</div>
            <p className="snippet">{p.share_description ?? p.description ?? ""}</p>
          </div>
        </figure>
      </div>
      <dl className="facts">
        <dt>Languages</dt>
        <dd>{list(p.languages, languageName)}</dd>
        <dt>Social profiles</dt>
        <dd>{list(p.social, (s) => NETWORKS[s] ?? humanize(s))}</dd>
        <dt>Structured data</dt>
        <dd>{list(p.structured_data, spaced)}</dd>
      </dl>
      <p className="footnote">
        An approximation: search engines and apps decide themselves what they show. Structured data tells search engines what a page is about, for
        example a shop with its opening hours.
      </p>
    </Card>
  );
}

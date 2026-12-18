import { useState } from "react";
import type { Installation } from "../../api/sites";

/** Code to copy into the website. */
export function Snippet({ label, code }: { label: string; code: string }) {
  const [copied, setCopied] = useState<boolean | null>(null);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  };
  return (
    <div className="code-copy">
      <pre className="text" aria-label={label} tabIndex={0}>
        {code}
      </pre>
      <button className="btn" onClick={() => void copy()} aria-label={`Copy: ${label}`}>
        {copied ? "Copied" : "Copy"}
      </button>
      {copied === false ? (
        <span className="field-error" role="alert">
          Copying is not possible here; select the text instead.
        </span>
      ) : null}
    </div>
  );
}

/** How the owner connects the website. */
export function InstallSteps({ installation, host }: { installation: Installation; host: string }) {
  if (!installation.snippet) {
    return (
      <div className="notice" role="note">
        This StreamScale has no public address for websites yet, so visits cannot be counted. An administrator sets{" "}
        <code>COLLECTOR_PUBLIC_URL</code>.
      </div>
    );
  }
  return (
    <ol className="steps">
      <li>
        <strong>Add this line to every page of {host}</strong>, inside <code>&lt;head&gt;</code>. Most website systems have one
        template or a setting for that.
        <Snippet label="Line for the website" code={installation.snippet} />
      </li>
      <li>
        <strong>Decide about the cookie.</strong> Page views are counted without one. To count visitors, the website tells
        StreamScale that somebody agreed, usually from its cookie banner:
        <Snippet label="Call after the visitor agreed" code="streamscale.consent(true)" />
        <span className="muted">
          <code>streamscale.consent(false)</code> deletes the cookie again. If your website needs no consent, add{" "}
          <code>data-consent=&quot;granted&quot;</code> to the line instead. Whether it does depends on your country; ask for
          legal advice if you are not sure.
        </span>
      </li>
      <li>
        <strong>Optional: count actions</strong>, such as a sign-up:
        <Snippet label="Call for an action" code={'streamscale("signed-up")'} />
      </li>
      <li>
        <strong>If the website makes such calls</strong>, put this line before the first one. It keeps the page working even if
        StreamScale cannot be reached:
        <Snippet label="Line before the first call" code={installation.call_snippet} />
      </li>
    </ol>
  );
}

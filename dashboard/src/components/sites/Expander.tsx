import { type ReactNode, useState } from "react";
import { formatCount } from "../../lib/format";

/** A row that opens to show its content; the content is only created once it is opened. */
export function Expander({
  title,
  hint,
  count,
  badge,
  children,
}: {
  title: string;
  hint?: string;
  count: number;
  badge?: ReactNode;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  return (
    <div className="expander">
      <button className="expander-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="expander-mark" aria-hidden>
          {open ? "▾" : "▸"}
        </span>
        {badge}
        <span className="expander-title">
          {title}
          {hint ? <span className="hint">{hint}</span> : null}
        </span>
        <span className="expander-count">{formatCount(count)}</span>
      </button>
      {open ? <div className="expander-body">{children}</div> : null}
    </div>
  );
}

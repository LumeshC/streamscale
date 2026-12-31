import { type CSSProperties, type ReactNode, useEffect, useRef, useState } from "react";

/** The frame of a wide or long table. While it scrolls, the keyboard can reach it: Tab, then the arrow keys (P1-5). */
export function ScrollArea({
  label,
  maxHeight,
  sideways = false,
  children,
}: {
  label: string;
  /** In pixels; left out, the area is as long as its content. Phones show more at once (styles/table.css). */
  maxHeight?: number;
  /** For content of unknown width, such as a table from a file: the only kind that may scroll sideways on phones. */
  sideways?: boolean;
  children: ReactNode;
}) {
  const area = useRef<HTMLDivElement>(null);
  const [scrolls, setScrolls] = useState(false);
  useEffect(() => {
    const el = area.current;
    if (!el) return;
    const measure = () => setScrolls(el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight);
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    if (el.firstElementChild) observer.observe(el.firstElementChild); // more rows change the table, not its frame
    measure();
    return () => observer.disconnect();
  }, []);
  return (
    <div
      ref={area}
      className="table-wrap"
      style={maxHeight ? ({ "--table-height": `${maxHeight}px` } as CSSProperties) : undefined}
      data-sideways={sideways || undefined}
      {...(scrolls ? { tabIndex: 0, role: "group", "aria-label": label } : {})}
    >
      {children}
    </div>
  );
}

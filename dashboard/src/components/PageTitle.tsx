import { useEffect, useRef } from "react";
import { useRouter } from "../lib/router";

interface PageTitleProps {
  title: string;
  /** What the page is about, e.g. the website's name. */
  of?: string;
  id?: string;
  /** Focus it whenever it appears, not only after a page change (steps of a form on one address). */
  always?: boolean;
}

/**
 * The page's one h1 (P1-5). It names the browser tab, and takes the focus after a page change, so that a screen reader
 * says which page this is and the Tab key goes on from its top.
 */
export function PageTitle({ title, of, id, always = false }: PageTitleProps) {
  const heading = useRef<HTMLHeadingElement>(null);
  const { location, takeFocus } = useRouter();
  useEffect(() => {
    document.title = [title, of, "StreamScale"].filter(Boolean).join(" · ");
  }, [title, of]);
  useEffect(() => {
    // A page can appear late: whoever is typing by then is not interrupted.
    const typing = document.activeElement?.matches("#content :is(input, select, textarea)");
    if ((takeFocus() || always) && !typing) heading.current?.focus({ preventScroll: true });
  }, [location.path, always, takeFocus]);
  return (
    <h1 ref={heading} id={id} tabIndex={-1} className="page-title">
      {of ? `${title}: ${of}` : title}
    </h1>
  );
}

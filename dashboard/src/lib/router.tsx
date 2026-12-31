// A small History-API router (no dependency). nginx and Vite already fall
// back to index.html for unknown paths, so deep links work on reload.
import {
  createContext,
  type AnchorHTMLAttributes,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

export interface Location {
  path: string;
  search: URLSearchParams;
}

interface RouterState {
  location: Location;
  navigate: (to: string, opts?: { replace?: boolean }) => void;
  /** The next page title that appears gets the focus: for a new page on the same address (signing in or out). */
  wantFocus: () => void;
  /** Whether the page changed since the last call; PageTitle then takes the focus. */
  takeFocus: () => boolean;
}

const RouterContext = createContext<RouterState | null>(null);

function current(): Location {
  return { path: window.location.pathname, search: new URLSearchParams(window.location.search) };
}

export function RouterProvider({ children }: { children: ReactNode }) {
  const [location, setLocation] = useState<Location>(current);
  const path = useRef(location.path);
  const focusWanted = useRef(false);
  const update = useCallback(() => {
    const next = current();
    // Only another page moves the focus; a changed filter or period (?…) leaves it on its control.
    if (next.path !== path.current) focusWanted.current = true;
    path.current = next.path;
    setLocation(next);
  }, []);
  const wantFocus = useCallback(() => {
    focusWanted.current = true;
  }, []);
  const takeFocus = useCallback(() => {
    const wanted = focusWanted.current;
    focusWanted.current = false;
    return wanted;
  }, []);
  useEffect(() => {
    window.addEventListener("popstate", update);
    return () => window.removeEventListener("popstate", update);
  }, [update]);
  const navigate = useCallback((to: string, opts?: { replace?: boolean }) => {
    if (opts?.replace) window.history.replaceState(null, "", to);
    else window.history.pushState(null, "", to);
    update();
    window.scrollTo?.(0, 0);
  }, [update]);
  const value = useMemo(() => ({ location, navigate, wantFocus, takeFocus }), [location, navigate, wantFocus, takeFocus]);
  return <RouterContext.Provider value={value}>{children}</RouterContext.Provider>;
}

export function useRouter(): RouterState {
  const r = useContext(RouterContext);
  if (!r) throw new Error("useRouter outside RouterProvider");
  return r;
}

/** Match "/extractions/:jobId" against a path; returns params or null. */
export function matchPath(pattern: string, path: string): Record<string, string> | null {
  const ps = pattern.split("/").filter(Boolean);
  const xs = path.split("/").filter(Boolean);
  if (ps.length !== xs.length) return null;
  const params: Record<string, string> = {};
  for (let i = 0; i < ps.length; i++) {
    if (ps[i].startsWith(":")) params[ps[i].slice(1)] = decodeURIComponent(xs[i]);
    else if (ps[i] !== xs[i]) return null;
  }
  return params;
}

/** Client-side link: plain clicks navigate in-app; modified clicks keep browser behavior. */
export function Link({ to, children, ...rest }: { to: string; children: ReactNode } & AnchorHTMLAttributes<HTMLAnchorElement>) {
  const { navigate } = useRouter();
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    rest.onClick?.(e);
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(to);
  };
  return (
    <a href={to} {...rest} onClick={onClick}>
      {children}
    </a>
  );
}

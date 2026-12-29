import type { ReactNode } from "react";
import { useAuth } from "../auth/AuthContext";
import { Link, useRouter } from "../lib/router";

const NAV = [
  { to: "/websites", label: "Websites", match: (p: string) => p === "/" || p.startsWith("/websites") },
  { to: "/extractions", label: "Data extraction", match: (p: string) => /^\/(extractions|documents|search)(\/|$)/.test(p) },
  { to: "/account", label: "Account", match: (p: string) => p === "/account" || p === "/keys" },
];
const ADMIN_NAV = [
  { to: "/operations", label: "Operations", match: (p: string) => p === "/operations" },
  // In the development server only (P1-3).
  ...(import.meta.env.DEV ? [{ to: "/demo-analytics", label: "Demo analytics", match: (p: string) => p === "/demo-analytics" }] : []),
];

/** App frame: brand and, once signed in, the primary navigation and the user. */
export function Shell({ children }: { children: ReactNode }) {
  const { location } = useRouter();
  const { status, me, logout } = useAuth();
  return (
    <div className="app">
      <header className="shell">
        <Link to="/" className="brand" aria-label="StreamScale home">
          <img src="/favicon.svg" width={28} height={28} alt="" />
          <div>
            <h1>StreamScale</h1>
            <p>Website health and visitors</p>
          </div>
        </Link>
        {status === "authenticated" ? (
          <nav aria-label="Primary" className="nav">
            {(me?.role === "admin" ? [...NAV, ...ADMIN_NAV] : NAV).map((n) => (
              <Link key={n.to} to={n.to} aria-current={n.match(location.path) ? "page" : undefined}>
                {n.label}
              </Link>
            ))}
          </nav>
        ) : null}
        <div className="who">
          {status === "authenticated" && me ? (
            <>
              <span className="who-email" title={me.email ?? me.principal}>
                {me.email ?? me.principal}
              </span>
              <button className="btn btn-ghost" onClick={() => void logout()}>
                Sign out
              </button>
            </>
          ) : null}
        </div>
      </header>
      {children}
    </div>
  );
}

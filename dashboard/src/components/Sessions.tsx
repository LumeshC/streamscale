// P1-3: where the account is signed in.
import { useState } from "react";
import { ApiError } from "../api/client";
import { api } from "../api/extraction";
import { useResource } from "../hooks/useResource";
import { formatAgo, formatDateTime } from "../lib/format";
import { Card } from "./Card";
import { DataTable } from "./DataTable";
import { ErrorState, LoadingState } from "./States";

/** "Firefox on Windows" from what the browser calls itself. A help for memory, not proof: anybody can send any text. */
export function deviceName(ua: string): string {
  const pick = (names: [RegExp, string][]) => names.find(([re]) => re.test(ua))?.[1];
  // The order matters: Edge and Opera also say Chrome, Chrome also says Safari, Android also says Linux.
  const browser = pick([
    [/Edg/, "Edge"],
    [/OPR|Opera/, "Opera"],
    [/Firefox|FxiOS/, "Firefox"],
    [/Chrome|CriOS/, "Chrome"],
    [/Safari/, "Safari"],
  ]);
  const system = pick([
    [/iPhone/, "iPhone"],
    [/iPad/, "iPad"],
    [/Android/, "Android"],
    [/Windows/, "Windows"],
    [/Macintosh|Mac OS/, "Mac"],
    [/CrOS/, "ChromeOS"],
    [/Linux/, "Linux"],
  ]);
  if (browser && system) return `${browser} on ${system}`;
  return browser ?? system ?? "Unknown program";
}

export function Sessions() {
  const state = useResource((signal) => api.sessions(signal), "sessions");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const [ended, setEnded] = useState<number | null>(null);
  if (state.error?.status === 404 && !state.data) return null; // an API from before P1-3
  const list = state.data?.data ?? [];
  const others = list.filter((s) => !s.current).length;

  const endOthers = async () => {
    setBusy(true);
    setError(null);
    try {
      setEnded((await api.endOtherSessions()).ended);
      state.reload();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card title="Where you are signed in" subtitle="If you do not know one of these, sign out everywhere else and change your password" id="sessions">
      {state.loading ? <LoadingState height={80} label="Loading sign-ins" /> : null}
      {state.error && !state.data ? <ErrorState error={state.error} onRetry={state.reload} /> : null}
      {state.data ? (
        <>
          <DataTable
            caption="Sign-ins"
            rows={list}
            rowKey={(s) => `${s.created_at} ${s.expires_at} ${s.current}`}
            columns={[
              {
                key: "device",
                header: "Browser",
                render: (s) => (
                  <>
                    {deviceName(s.user_agent)} {s.current ? <span className="pill">This browser</span> : null}
                  </>
                ),
              },
              { key: "since", header: "Signed in", render: (s) => formatDateTime(s.created_at) },
              {
                key: "active",
                header: "Last used",
                render: (s) => (s.current ? "now" : s.last_active_at ? formatAgo(new Date(s.last_active_at)) : "—"),
              },
            ]}
          />
          <div className="row wrap actions">
            <button className="btn" onClick={() => void endOthers()} disabled={busy || others === 0}>
              {busy ? "Signing out…" : "Sign out everywhere else"}
            </button>
            {ended !== null ? (
              <span className="muted" role="status">
                {ended === 1 ? "1 other sign-in was ended." : `${ended} other sign-ins were ended.`}
              </span>
            ) : null}
          </div>
        </>
      ) : null}
      {error ? (
        <p className="field-error" role="alert">
          {error.userMessage}
        </p>
      ) : null}
    </Card>
  );
}

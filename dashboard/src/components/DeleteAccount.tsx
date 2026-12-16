// Phase 10.2: self-service account deletion (password and typed confirmation required).
import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { api } from "../api/extraction";
import { useAuth } from "../auth/AuthContext";
import { Card } from "./Card";

const WORD = "DELETE";

export function DeleteAccount() {
  const { me, forget } = useAuth();
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  if (me?.via !== "session") return null;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (confirm !== WORD || !password) return;
    setBusy(true);
    setError(null);
    try {
      await api.deleteAccount(password, confirm);
      forget();
      window.history.pushState(null, "", "/");
      window.dispatchEvent(new PopStateEvent("popstate"));
    } catch (err) {
      setError(
        err instanceof ApiError && err.status === 403
          ? "Wrong password."
          : err instanceof ApiError && err.status === 429
            ? "Too many attempts. Try again later."
            : "The account could not be deleted. Nothing was changed; try again.",
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card title="Delete account" subtitle={me.email ? `Signed in as ${me.email}` : undefined} id="delete-account">
      <p className="hint">
        Permanently deletes your account, API keys, websites with their reports and visitor statistics, extraction jobs, results, version history, AI outputs and
        stored files. This cannot be undone.
      </p>
      {!open ? (
        <button className="btn btn-danger" onClick={() => setOpen(true)}>
          Delete my account…
        </button>
      ) : (
        <form className="stack" onSubmit={(e) => void submit(e)} noValidate aria-label="Delete account">
          <label className="field">
            <span>Password</span>
            <input
              type="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </label>
          <label className="field">
            <span>Type {WORD} to confirm</span>
            <input value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" />
          </label>
          {error ? (
            <p className="field-error" role="alert">
              {error}
            </p>
          ) : null}
          <div className="row">
            <button type="button" className="btn" onClick={() => setOpen(false)} disabled={busy}>
              Cancel
            </button>
            <button type="submit" className="btn btn-danger" disabled={busy || confirm !== WORD || !password}>
              {busy ? "Deleting…" : "Delete my account"}
            </button>
          </div>
        </form>
      )}
    </Card>
  );
}

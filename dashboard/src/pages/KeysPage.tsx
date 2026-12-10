import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { api, type ApiKey } from "../api/extraction";
import { Card } from "../components/Card";
import { DeleteAccount } from "../components/DeleteAccount";
import { DataTable } from "../components/DataTable";
import { Confirm } from "../components/extraction/Confirm";
import { StatusBadge } from "../components/StatusBadge";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { useResource } from "../hooks/useResource";
import { formatDateTime } from "../lib/format";

/** Per-user API keys for scripts. The token is shown once, at creation. */
export function KeysPage() {
  const state = useResource((signal) => api.listKeys(signal), "keys");
  const [name, setName] = useState("");
  const [nameError, setNameError] = useState<string | null>(null);
  const [created, setCreated] = useState<{ key: ApiKey; token: string } | null>(null);
  const [revoking, setRevoking] = useState<ApiKey | null>(null);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<ApiError | null>(null);
  const [copied, setCopied] = useState(false);

  const create = async (e: FormEvent) => {
    e.preventDefault();
    const n = name.trim();
    if (!n || n.length > 100) {
      setNameError("Give the key a name (1–100 characters).");
      return;
    }
    setNameError(null);
    setBusy(true);
    setActionError(null);
    try {
      const r = await api.createKey(n);
      setCreated({ key: r.key, token: r.token });
      setCopied(false);
      setName("");
      state.reload();
    } catch (err) {
      setActionError(err instanceof ApiError ? err : new ApiError(String(err), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (k: ApiKey) => {
    setBusy(true);
    setActionError(null);
    try {
      await api.revokeKey(k.key_id);
      setRevoking(null);
      if (created?.key.key_id === k.key_id) setCreated(null);
      state.reload();
    } catch (err) {
      setActionError(err instanceof ApiError ? err : new ApiError(String(err), 0, "internal"));
    } finally {
      setBusy(false);
    }
  };

  const copy = async () => {
    if (!created) return;
    try {
      await navigator.clipboard.writeText(created.token);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  };

  return (
    <main className="grid">
      <div className="span-12">
        <Card title="API keys" subtitle="Use a key from scripts: Authorization: Bearer <key>. Keys act as you." id="keys">
          <form className="row wrap" onSubmit={(e) => void create(e)} noValidate>
            <label className="field inline grow">
              <span>Key name</span>
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="e.g. nightly import"
                aria-invalid={Boolean(nameError)}
                aria-describedby={nameError ? "key-name-err" : undefined}
              />
            </label>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              Create key
            </button>
          </form>
          {nameError ? (
            <p id="key-name-err" className="field-error" role="alert">
              {nameError}
            </p>
          ) : null}
          {created ? (
            <div className="secret" role="status">
              <strong>Copy this key now. It will not be shown again.</strong>
              <code data-testid="new-key">{created.token}</code>
              <button className="btn" onClick={() => void copy()}>
                {copied ? "Copied" : "Copy"}
              </button>
              <button className="btn btn-ghost" onClick={() => setCreated(null)}>
                Done
              </button>
            </div>
          ) : null}
          {actionError ? <ErrorState error={actionError} /> : null}
          {revoking ? (
            <Confirm
              title={`Revoke “${revoking.name}”?`}
              body="Scripts using this key will stop working immediately. This cannot be undone."
              confirmLabel="Revoke key"
              busy={busy}
              onConfirm={() => void revoke(revoking)}
              onCancel={() => setRevoking(null)}
            />
          ) : null}
          {state.loading ? (
            <LoadingState height={120} />
          ) : state.error && !state.data ? (
            <ErrorState error={state.error} onRetry={state.reload} />
          ) : !state.data?.data.length ? (
            <EmptyState title="No API keys yet" hint="Create one for scripts and integrations." />
          ) : (
            <DataTable
              caption="API keys"
              rows={state.data.data}
              rowKey={(k) => k.key_id}
              columns={[
                { key: "name", header: "Name", render: (k) => k.name },
                { key: "prefix", header: "Key", render: (k) => <code>{k.prefix}…</code> },
                { key: "created", header: "Created", render: (k) => formatDateTime(k.created_at) },
                {
                  key: "used",
                  header: "Last used",
                  render: (k) => (k.last_used_at ? formatDateTime(k.last_used_at) : "never"),
                },
                {
                  key: "state",
                  header: "Status",
                  render: (k) =>
                    k.revoked_at ? (
                      <StatusBadge tone="muted" label="Revoked" />
                    ) : (
                      <button className="btn btn-ghost" onClick={() => setRevoking(k)}>
                        Revoke
                      </button>
                    ),
                },
              ]}
            />
          )}
        </Card>
      </div>
      <div className="span-12">
        <DeleteAccount />
      </div>
    </main>
  );
}

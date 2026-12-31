import { useAuth } from "../auth/AuthContext";
import { aiErrorText } from "../lib/aiErrors";

/** P1-4: why the AI did not manage something, in plain words. Administrators also see the technical detail. */
export function AIFailure({ error, className = "field-error" }: { error: { code: string; message?: string | null }; className?: string }) {
  const { me } = useAuth();
  return (
    <div className={className} role="alert">
      {aiErrorText(error.code)}
      {me?.role === "admin" ? (
        <small className="ai-error-detail">
          <code>{error.code}</code>
          {error.message ? `: ${error.message}` : ""}
        </small>
      ) : null}
    </div>
  );
}

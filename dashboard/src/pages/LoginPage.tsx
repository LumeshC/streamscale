import { type FormEvent, useState } from "react";
import { ApiError } from "../api/client";
import { useAuth } from "../auth/AuthContext";
import { useRouter } from "../lib/router";

/** Sign-in for extraction features. Accounts are created by an admin (make create-user). */
export function LoginPage({ next = "/extractions" }: { next?: string }) {
  const { login, expired } = useAuth();
  const { navigate } = useRouter();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [errors, setErrors] = useState<{ email?: string; password?: string; form?: string }>({});
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const errs: typeof errors = {};
    if (!/^[^\s@]+@[^\s@]+$/.test(email.trim())) errs.email = "Enter your email address.";
    if (!password) errs.password = "Enter your password.";
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    try {
      await login(email.trim(), password);
      navigate(next.startsWith("/") && !next.startsWith("//") ? next : "/extractions", { replace: true });
    } catch (err) {
      const ae = err instanceof ApiError ? err : null;
      setErrors({
        form:
          ae?.code === "unauthorized"
            ? "Invalid email or password."
            : ae?.code === "rate_limited"
              ? "Too many failed attempts. Try again in 15 minutes."
              : (ae?.userMessage ?? "Sign-in failed."),
      });
    } finally {
      setBusy(false);
      setPassword("");
    }
  };

  return (
    <main className="narrow">
      <section className="card" aria-labelledby="login-title">
        <header className="card-head">
          <div>
            <h2 id="login-title">Sign in</h2>
            <p>Extraction is available to signed-in users. Ask an administrator for an account.</p>
          </div>
        </header>
        {expired ? (
          <div className="notice" role="status">
            Your session ended. Sign in again to continue.
          </div>
        ) : null}
        <form onSubmit={(e) => void submit(e)} noValidate className="form">
          <div className="field">
            <label htmlFor="email">Email</label>
            <input
              id="email"
              type="email"
              autoComplete="username"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              aria-invalid={Boolean(errors.email)}
              aria-describedby={errors.email ? "email-err" : undefined}
            />
            {errors.email ? <span id="email-err" className="field-error">{errors.email}</span> : null}
          </div>
          <div className="field">
            <label htmlFor="password">Password</label>
            <input
              id="password"
              type="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              aria-invalid={Boolean(errors.password)}
              aria-describedby={errors.password ? "password-err" : undefined}
            />
            {errors.password ? <span id="password-err" className="field-error">{errors.password}</span> : null}
          </div>
          {errors.form ? (
            <div className="form-error" role="alert">
              {errors.form}
            </div>
          ) : null}
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? "Signing in…" : "Sign in"}
          </button>
        </form>
      </section>
    </main>
  );
}

/** Renders children for signed-in users; otherwise the sign-in form (or the API's error). */
export function RequireAuth({ children, path }: { children: React.ReactNode; path: string }) {
  const { status, checkError, recheck } = useAuth();
  if (status === "loading") {
    return (
      <main className="narrow" role="status" aria-live="polite">
        <span className="sr-only">Checking your session…</span>
        <div className="skeleton" style={{ height: 180 }} aria-hidden />
      </main>
    );
  }
  if (status === "anonymous") {
    if (checkError) {
      return (
        <main className="narrow">
          <div className="state" role="alert">
            <strong>{checkError.userMessage}</strong>
            <small>Could not check your session.</small>
            <button className="btn" onClick={recheck}>
              Retry
            </button>
          </div>
        </main>
      );
    }
    return <LoginPage next={path} />;
  }
  return <>{children}</>;
}

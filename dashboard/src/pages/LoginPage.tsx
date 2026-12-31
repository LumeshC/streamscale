import { type FormEvent, type ReactNode, useEffect, useState } from "react";
import { ApiError } from "../api/client";
import { api, type AuthOptions } from "../api/extraction";
import { PageTitle } from "../components/PageTitle";
import { useAuth } from "../auth/AuthContext";
import { Link, useRouter } from "../lib/router";
import { ForgotPage, ResetPage, SignupPage, useAuthOptions, VerifyPage } from "./AccountPages";

/** Asks for a new confirmation link (the answer is the same for every address). */
function Resend({ email }: { email: string }) {
  const [state, setState] = useState<"idle" | "busy" | "sent" | "failed">("idle");
  const send = async () => {
    setState("busy");
    try {
      await api.resendVerification(email);
      setState("sent");
    } catch {
      setState("failed");
    }
  };
  if (state === "sent") {
    return (
      <div className="notice" role="status">
        A new link is on its way to <strong>{email}</strong>. It works once, for 24 hours.
      </div>
    );
  }
  return (
    <div className="notice" role="alert">
      Confirm your email address first: open the link we sent to <strong>{email}</strong>.{" "}
      <button type="button" className="btn btn-ghost" onClick={() => void send()} disabled={state === "busy"}>
        {state === "busy" ? "Sending…" : "Send a new link"}
      </button>
      {state === "failed" ? <span className="field-error"> Sending failed; try again later.</span> : null}
    </div>
  );
}

const OFFERS = [
  {
    title: "A report of your website",
    text: "Broken links, slow pages, missing titles, trouble on phones: each finding names the pages, and an AI guide explains what to fix first.",
  },
  {
    title: "Outages",
    text: "StreamScale opens your website every few minutes and shows when it could not be reached, and for how long.",
  },
  {
    title: "Visitors",
    text: "How many people come, from where, and what they read. One line of code, and no cookie unless the visitor agrees.",
  },
];

/** P1-3: the start page for people who are not signed in: what StreamScale does, next to the sign-in form. */
function StartPage() {
  const opts = useAuthOptions();
  return (
    <main className="start">
      <section aria-labelledby="start-title">
        <PageTitle id="start-title" title="Find out what to fix on your website" />
        <p className="start-lead">
          Enter the address of your website. StreamScale reads its pages like a visitor would and tells you in plain words what is
          wrong, whether it can be reached, and who visits it.
        </p>
        {opts?.signup ? (
          <p>
            <Link to="/signup" className="btn btn-primary btn-large">
              Get started
            </Link>
          </p>
        ) : null}
        <dl className="offers">
          {OFFERS.map((o) => (
            <div key={o.title}>
              <dt>{o.title}</dt>
              <dd>{o.text}</dd>
            </div>
          ))}
        </dl>
        <p className="muted">For websites that are yours: before StreamScale watches a website, you show that you control it.</p>
      </section>
      <LoginForm opts={opts} />
    </main>
  );
}

/** Any other address, signed out: only the form. */
function LoginPage() {
  return (
    <main className="narrow">
      <LoginForm opts={useAuthOptions()} page />
    </main>
  );
}

/** The site's only sign-in form, with links to create an account and reset a password (P0-1). */
function LoginForm({ opts, page = false }: { opts: AuthOptions | null; page?: boolean }) {
  const { login, expired } = useAuth();
  const { location, wantFocus } = useRouter();
  const resendFor = location.search.get("resend") ?? "";
  const [email, setEmail] = useState(resendFor);
  const [password, setPassword] = useState("");
  const [errors, setErrors] = useState<{ email?: string; password?: string; form?: string }>({});
  const [busy, setBusy] = useState(false);
  const [unverified, setUnverified] = useState<string | null>(resendFor || null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const errs: typeof errors = {};
    if (!/^[^\s@]+@[^\s@]+$/.test(email.trim())) errs.email = "Enter your email address.";
    if (!password) errs.password = "Enter your password.";
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    setUnverified(null);
    wantFocus(); // for the page that replaces this form, on the same address
    try {
      await login(email.trim(), password);
    } catch (err) {
      const ae = err instanceof ApiError ? err : null;
      if (ae?.code === "email_not_verified") {
        setUnverified(email.trim());
        setErrors({});
        setBusy(false);
        setPassword("");
        return;
      }
      setErrors({
        form:
          ae?.code === "unauthorized"
            ? "Invalid email or password."
            : ae?.code === "rate_limited"
              ? "Too many failed attempts. Try again in 15 minutes."
              : (ae?.userMessage ?? "Sign-in failed."),
      });
      setBusy(false);
      setPassword("");
    }
  };

  return (
    <section className="card" aria-labelledby="login-title">
      <header className="card-head">
        <div>
          {page ? <PageTitle id="login-title" title="Sign in" /> : <h2 id="login-title">Sign in</h2>}
          <p>
            {opts?.signup ? (
              <>
                New here? <Link to="/signup">Create an account</Link>.
              </>
            ) : (
              "Use your StreamScale account. Ask an administrator if you need one."
            )}
          </p>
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
        {unverified ? <Resend email={unverified} /> : null}
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Signing in…" : "Sign in"}
        </button>
        {opts?.password_reset ? (
          <p className="muted">
            <Link to="/forgot">Forgot your password?</Link>
          </p>
        ) : null}
      </form>
    </section>
  );
}

/**
 * One sign-in for the whole site: until there is a session, every address shows the sign-in form
 * and no page is loaded. Signing in then shows the page that was asked for. /login (old links and
 * bookmarks) leads to its ?next= page, or to the start page.
 */
export function SignInGate({ children }: { children: ReactNode }) {
  const { location } = useRouter();
  const path = location.path.replace(/\/+$/, "");
  // Links from emails work signed in or not.
  if (path === "/verify") return <VerifyPage />;
  if (path === "/reset") return <ResetPage />;
  return <Gate path={path}>{children}</Gate>;
}

function Gate({ children, path }: { children: ReactNode; path: string }) {
  const { status, checkError, recheck } = useAuth();
  const { location, navigate } = useRouter();
  // Sign-up and "forgot" make no sense when signed in: like /login, they lead on.
  const leaveLogin = status === "authenticated" && /^\/(login|signup|forgot)$/.test(path);
  const next = location.search.get("next") ?? "/";
  useEffect(() => {
    if (leaveLogin) navigate(/^\/(?![/\\])/.test(next) && !next.startsWith("/login") ? next : "/", { replace: true });
  }, [leaveLogin, next, navigate]);

  if (status === "loading" || leaveLogin) {
    return (
      <main className="narrow">
        <div role="status" aria-live="polite">
          <span className="sr-only">Checking your session…</span>
        </div>
        <div className="skeleton" style={{ height: 180 }} aria-hidden />
      </main>
    );
  }
  if (status === "anonymous") {
    if (checkError) {
      return (
        <main className="narrow">
          <div className="state" role="alert">
            <PageTitle title={checkError.userMessage} />
            <small>Could not check your session.</small>
            <button className="btn" onClick={recheck}>
              Retry
            </button>
          </div>
        </main>
      );
    }
    if (path === "/signup") return <SignupPage />;
    if (path === "/forgot") return <ForgotPage />;
    return path === "" ? <StartPage /> : <LoginPage />;
  }
  return <>{children}</>;
}

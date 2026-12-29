// P0-1: create an account, confirm the address, reset a forgotten password, change it when signed in.
import { type FormEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { ApiError } from "../api/client";
import { api, type AuthOptions } from "../api/extraction";
import { useAuth } from "../auth/AuthContext";
import { ApiKeys } from "../components/ApiKeys";
import { Card } from "../components/Card";
import { DeleteAccount } from "../components/DeleteAccount";
import { Sessions } from "../components/Sessions";
import { Link, useRouter } from "../lib/router";

export const MIN_PASSWORD = 12;
const EMAIL = /^[^\s@]+@[^\s@]+$/;

/** What the server offers; null while loading or when it can't be asked (then links stay hidden). */
export function useAuthOptions(): AuthOptions | null {
  const [opts, setOpts] = useState<AuthOptions | null>(null);
  useEffect(() => {
    const ctrl = new AbortController();
    api
      .authOptions(ctrl.signal)
      .then(setOpts)
      .catch(() => {
        if (!ctrl.signal.aborted) setOpts({ signup: false, password_reset: false });
      });
    return () => ctrl.abort();
  }, []);
  return opts;
}

function messageOf(err: unknown, fallback: string): string {
  if (!(err instanceof ApiError)) return fallback;
  if (err.code === "invalid_token") return "This link is invalid, already used or expired. Ask for a new one.";
  if (err.code === "signup_closed") return "Sign-up is not available right now. Try again later.";
  if (err.code === "rate_limited") return "Too many failed attempts. Try again in 15 minutes.";
  if (err.details?.length) return err.details.map((d) => `${d.field.replace("_", " ")}: ${d.reason}`).join("; ");
  return err.userMessage;
}

/** A narrow card for the signed-out pages. */
function Panel({ title, lead, children }: { title: string; lead?: ReactNode; children: ReactNode }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => heading.current?.focus(), []);
  return (
    <main className="narrow">
      <section className="card" aria-labelledby="panel-title">
        <header className="card-head">
          <div>
            <h2 id="panel-title" ref={heading} tabIndex={-1}>
              {title}
            </h2>
            {lead ? <p>{lead}</p> : null}
          </div>
        </header>
        {children}
      </section>
    </main>
  );
}

function Field({
  id,
  label,
  type = "text",
  value,
  onChange,
  error,
  hint,
  autoComplete,
}: {
  id: string;
  label: string;
  type?: string;
  value: string;
  onChange: (v: string) => void;
  error?: string;
  hint?: string;
  autoComplete?: string;
}) {
  const describedBy = [hint ? `${id}-hint` : "", error ? `${id}-err` : ""].filter(Boolean).join(" ") || undefined;
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        type={type}
        autoComplete={autoComplete}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={Boolean(error)}
        aria-describedby={describedBy}
      />
      {hint ? (
        <small id={`${id}-hint`} className="hint">
          {hint}
        </small>
      ) : null}
      {error ? (
        <span id={`${id}-err`} className="field-error">
          {error}
        </span>
      ) : null}
    </div>
  );
}

const passwordHint = `At least ${MIN_PASSWORD} characters. A few unrelated words are easy to remember and hard to guess.`;

function passwordProblem(p: string): string | undefined {
  return [...p].length < MIN_PASSWORD ? `Use at least ${MIN_PASSWORD} characters.` : undefined;
}

function Done({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Panel title={title}>
      <div className="notice" role="status">
        {children}
      </div>
    </Panel>
  );
}

/** /signup */
export function SignupPage() {
  const opts = useAuthOptions();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [errors, setErrors] = useState<{ email?: string; password?: string; form?: string }>({});
  const [busy, setBusy] = useState(false);
  const [sentTo, setSentTo] = useState<string | null>(null);

  if (opts && !opts.signup) {
    return (
      <Panel title="Create an account">
        <div className="notice" role="status">
          Accounts can't be created here. Ask an administrator for one.
        </div>
        <p>
          <Link to="/">Back to sign-in</Link>
        </p>
      </Panel>
    );
  }
  if (sentTo) {
    return (
      <Done title="Check your email">
        We sent a link to <strong>{sentTo}</strong>. Open it within 24 hours to confirm your address, then sign in. No
        email? Look in your spam folder, or <Link to={`/?resend=${encodeURIComponent(sentTo)}`}>ask for a new link</Link>.
      </Done>
    );
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const errs: typeof errors = {};
    if (!EMAIL.test(email.trim())) errs.email = "Enter your email address.";
    errs.password = passwordProblem(password);
    if (!errs.password) delete errs.password;
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    try {
      await api.signup(email.trim(), password);
      setSentTo(email.trim());
    } catch (err) {
      setErrors({ form: messageOf(err, "Sign-up failed.") });
    } finally {
      setBusy(false);
    }
  };
  return (
    <Panel
      title="Create an account"
      lead="StreamScale checks your websites: broken links, slow pages, outages and visitors, explained in plain words."
    >
      <form onSubmit={(e) => void submit(e)} noValidate className="form">
        <Field id="su-email" label="Email" type="email" autoComplete="email" value={email} onChange={setEmail} error={errors.email} />
        <Field
          id="su-password"
          label="Password"
          type="password"
          autoComplete="new-password"
          value={password}
          onChange={setPassword}
          error={errors.password}
          hint={passwordHint}
        />
        {errors.form ? (
          <div className="form-error" role="alert">
            {errors.form}
          </div>
        ) : null}
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Creating…" : "Create account"}
        </button>
        <p className="muted">
          Already have an account? <Link to="/">Sign in</Link>
        </p>
      </form>
      <h3 className="subhead">What happens next</h3>
      <ol className="next-steps">
        <li>We send you an email. Open its link to confirm the address.</li>
        <li>Sign in and enter the address of your website.</li>
        <li>Start the first report. It lists what to fix, and where.</li>
      </ol>
    </Panel>
  );
}

/** /verify?token=… */
export function VerifyPage() {
  const { location } = useRouter();
  const token = location.search.get("token") ?? "";
  const [state, setState] = useState<{ status: "working" | "done" | "failed"; email?: string; error?: string }>({
    status: "working",
  });
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return; // a token works once: never send it twice
    started.current = true;
    if (!token) {
      setState({ status: "failed", error: "This link has no token. Open the link from the email again." });
      return;
    }
    api
      .verifyEmail(token)
      .then((r) => setState({ status: "done", email: r.email }))
      .catch((err: unknown) => setState({ status: "failed", error: messageOf(err, "Confirmation failed.") }));
  }, [token]);
  if (state.status === "working") {
    return (
      <Panel title="Confirming your address">
        <div role="status" aria-live="polite">
          Confirming…
        </div>
      </Panel>
    );
  }
  if (state.status === "done") {
    return (
      <Done title="Address confirmed">
        <strong>{state.email}</strong> is confirmed. <Link to="/">Sign in</Link> to add your first website.
      </Done>
    );
  }
  return (
    <Panel title="Confirmation failed">
      <div className="form-error" role="alert">
        {state.error}
      </div>
      <p>
        <Link to="/">Sign in</Link> to ask for a new link.
      </p>
    </Panel>
  );
}

/** /forgot */
export function ForgotPage() {
  const opts = useAuthOptions();
  const [email, setEmail] = useState("");
  const [error, setError] = useState<string | undefined>();
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState(false);
  if (opts && !opts.password_reset) {
    return (
      <Panel title="Reset your password">
        <div className="notice" role="status">
          Passwords can't be reset by email here. Ask an administrator.
        </div>
        <p>
          <Link to="/">Back to sign-in</Link>
        </p>
      </Panel>
    );
  }
  if (sent) {
    return (
      <Done title="Check your email">
        If <strong>{email.trim()}</strong> has an account, a link to choose a new password is on its way. It works once, for
        30 minutes. <Link to="/">Back to sign-in</Link>
      </Done>
    );
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!EMAIL.test(email.trim())) {
      setError("Enter your email address.");
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.forgotPassword(email.trim());
      setSent(true);
    } catch (err) {
      setError(messageOf(err, "Sending failed."));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Panel title="Reset your password" lead="We'll email you a link to choose a new one.">
      <form onSubmit={(e) => void submit(e)} noValidate className="form">
        <Field id="fg-email" label="Email" type="email" autoComplete="email" value={email} onChange={setEmail} error={error} />
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Sending…" : "Send link"}
        </button>
        <p className="muted">
          <Link to="/">Back to sign-in</Link>
        </p>
      </form>
    </Panel>
  );
}

/** /reset?token=… */
export function ResetPage() {
  const { location } = useRouter();
  const { forget } = useAuth();
  const token = location.search.get("token") ?? "";
  const [password, setPassword] = useState("");
  const [again, setAgain] = useState("");
  const [errors, setErrors] = useState<{ password?: string; again?: string; form?: string }>({});
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  if (done) {
    return (
      <Done title="Password changed">
        Your new password is set, and every sign-in was ended. <Link to="/">Sign in</Link> with the new password.
      </Done>
    );
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const errs: typeof errors = {};
    const p = passwordProblem(password);
    if (p) errs.password = p;
    if (again !== password) errs.again = "The two passwords differ.";
    if (!token) errs.form = "This link has no token. Open the link from the email again.";
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    try {
      await api.resetPassword(token, password);
      forget(); // the server ended this browser's session too
      setDone(true);
    } catch (err) {
      setErrors({ form: messageOf(err, "The password could not be changed.") });
    } finally {
      setBusy(false);
    }
  };
  return (
    <Panel title="Choose a new password">
      <form onSubmit={(e) => void submit(e)} noValidate className="form">
        <Field
          id="rs-password"
          label="New password"
          type="password"
          autoComplete="new-password"
          value={password}
          onChange={setPassword}
          error={errors.password}
          hint={passwordHint}
        />
        <Field
          id="rs-again"
          label="New password again"
          type="password"
          autoComplete="new-password"
          value={again}
          onChange={setAgain}
          error={errors.again}
        />
        {errors.form ? (
          <div className="form-error" role="alert">
            {errors.form} {errors.form.includes("expired") ? <Link to="/forgot">Ask for a new link</Link> : null}
          </div>
        ) : null}
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Saving…" : "Set password"}
        </button>
      </form>
    </Panel>
  );
}

function ChangePassword() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [again, setAgain] = useState("");
  const [errors, setErrors] = useState<{ current?: string; next?: string; again?: string; form?: string }>({});
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setSaved(false);
    const errs: typeof errors = {};
    if (!current) errs.current = "Enter your current password.";
    const p = passwordProblem(next);
    if (p) errs.next = p;
    else if (next === current) errs.next = "Choose a password different from the current one.";
    if (again !== next) errs.again = "The two passwords differ.";
    setErrors(errs);
    if (Object.keys(errs).length) return;
    setBusy(true);
    try {
      await api.changePassword(current, next);
      setCurrent("");
      setNext("");
      setAgain("");
      setSaved(true);
    } catch (err) {
      const ae = err instanceof ApiError ? err : null;
      setErrors(
        ae?.code === "forbidden" ? { current: "The current password is wrong." } : { form: messageOf(err, "Saving failed.") },
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <form onSubmit={(e) => void submit(e)} noValidate className="form" aria-label="Change password">
      <Field
        id="cp-current"
        label="Current password"
        type="password"
        autoComplete="current-password"
        value={current}
        onChange={setCurrent}
        error={errors.current}
      />
      <Field
        id="cp-next"
        label="New password"
        type="password"
        autoComplete="new-password"
        value={next}
        onChange={setNext}
        error={errors.next}
        hint={passwordHint}
      />
      <Field
        id="cp-again"
        label="New password again"
        type="password"
        autoComplete="new-password"
        value={again}
        onChange={setAgain}
        error={errors.again}
      />
      {errors.form ? (
        <div className="form-error" role="alert">
          {errors.form}
        </div>
      ) : null}
      {saved ? (
        <div className="notice" role="status">
          Password changed. You stay signed in here; every other sign-in was ended. API keys keep working.
        </div>
      ) : null}
      <div>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? "Saving…" : "Change password"}
        </button>
      </div>
    </form>
  );
}

/** /account: the signed-in person's own settings. /keys, the address of the API keys before P1-3, opens it there. */
export function AccountPage({ at }: { at?: "keys" }) {
  const { me } = useAuth();
  const keys = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (at === "keys") keys.current?.scrollIntoView?.();
  }, [at]);
  const session = me?.via === "session";
  return (
    <main className="grid">
      <div className="span-12">
        <Card title="Account" subtitle="You are signed in as" id="account">
          <p className="account-email">
            {me?.email ?? me?.principal} {me?.role === "admin" ? <span className="pill">Administrator</span> : null}
          </p>
        </Card>
      </div>
      <div className="span-12">
        <Card title="Change your password" subtitle="Changing it ends every other sign-in" id="password">
          {session ? (
            <ChangePassword />
          ) : (
            <p className="muted">Signed in with an API key: the password can only be changed after signing in.</p>
          )}
        </Card>
      </div>
      {session ? (
        <div className="span-12">
          <Sessions />
        </div>
      ) : null}
      <div className="span-12" ref={keys}>
        <ApiKeys />
      </div>
      <div className="span-12">
        <DeleteAccount />
      </div>
    </main>
  );
}

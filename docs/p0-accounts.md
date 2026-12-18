# P0-1: accounts people create and recover themselves

From the audit of 2026-12-18 (finding S-1): until now an admin created every account (`make create-user`),
and a forgotten password needed an admin too. Decisions: **open sign-up**, confirmed by email;
**two-factor sign-in later**.

## What a person can do

| Action | Where | What happens |
|---|---|---|
| Create an account | `/signup` | email and password (12–256 characters); a link to confirm the address is emailed. The account can't sign in until then. |
| Confirm the address | `/verify?token=…` (from the email) | the link works once, for 24 hours. |
| Ask for a new link | the sign-in form, after "confirm your address first" | the old link stops working. |
| Reset a forgotten password | `/forgot`, then `/reset?token=…` | the link works once, for 30 minutes; every session of the account ends; the address counts as confirmed. |
| Change the password | Account (`/account`, the address at the top right) | needs the current password; every other session ends; the owner gets a notice. API keys keep working. |
| Delete the account | Account | as before ([phase-10](phase-10.md)); moved here from the API keys page. |

Nothing tells a stranger whether an address has an account: sign-up, "forgot" and "new link" give the same
answer (202) for every address. If the address already has an account, its owner gets an email saying so,
with a link to reset the password.

## API

| Route | Signed in | Answer |
|---|---|---|
| `GET /v1/auth/options` | no | `{signup, password_reset}`: what the sign-in form may offer |
| `POST /v1/auth/signup` `{email, password}` | no | 202; 400 for a weak password; 503 `signup_closed` (too many sign-ups this hour, or turned off) |
| `POST /v1/auth/verify` `{token}` | no | `{verified, email}`; 400 `invalid_token` |
| `POST /v1/auth/verify/resend` `{email}` | no | 202 |
| `POST /v1/auth/password/forgot` `{email}` | no | 202 |
| `POST /v1/auth/password/reset` `{token, password}` | no | `{reset: true}`, sign-in cookies cleared; 400 `invalid_token` |
| `POST /v1/auth/password` `{current_password, new_password}` | session | 204; 403 for a wrong current password; 429 after 5 wrong ones |
| `POST /v1/auth/login` | no | new: 403 `email_not_verified` (only after the right password) |

Without a mail server the five email routes answer 503 `unavailable`, and `options` says `false` for both.
[openapi.yaml](../analytics-api/api/openapi.yaml) (1.16.0) has the details.

## Storage

Migration `0023_account_lifecycle`: `users.email_verified_at` and `users.password_changed_at`, and
`account_tokens` (SHA-256 hash of the link's token, user, purpose `verify` or `reset`, expiry).
**Existing users count as confirmed** (`email_verified_at = created_at`); admins' new users too.
Using a link deletes it in the same transaction that changes the account, so it can't be used twice.
Every 10 minutes the API deletes expired links and accounts never confirmed for 7 days.

## Email

The API sends plain-text emails through SMTP from a queue (1,000 emails; 3 attempts, 5 s then 10 s apart).
The metric `streamscale_account_emails_total{result="sent|failed"}` counts them; an email that finds the queue full is logged as dropped. Logs
name the kind of email only, never the address, the text or the link.

| Setting | Default | |
|---|---|---|
| `API_PUBLIC_URL` | `http://localhost:3000` | the dashboard's address, for the links |
| `API_SMTP_ADDR` | empty: no emails, no sign-up, no reset | `host:port` |
| `API_SMTP_TLS` | `starttls` | or `tls` (port 465); `none` only for a local mail catcher. A login needs TLS. |
| `API_SMTP_USERNAME` / `API_SMTP_PASSWORD` | empty | from `.env` or a Secret, never the repository |
| `API_SMTP_FROM` | `StreamScale <no-reply@localhost>` | |
| `API_SIGNUP_ENABLED` | `true` | |
| `API_SIGNUPS_PER_HOUR` | `60` | all sign-ups together |
| `API_EMAILS_PER_ADDRESS_PER_HOUR` | `5` | notices of a changed password are always sent |

**Compose** sends everything to Mailpit, a local mail catcher that delivers nothing: read the emails at
http://localhost:8025. For real email set the `API_SMTP_*` values in `.env`.
**Kubernetes:** `config.accounts` in the values and `networkPolicy.mailServer.cidr`
([deployment guide](guides/deployment.md#one-time-setup)). Production refuses a public URL without
`https://` and `smtp.tls: none`. The local test cluster has no mail server, so admins create its accounts.

## Tests

| Test | Covers |
|---|---|
| `analytics-api/internal/auth/accounts_test.go` | sign-up, confirmation, sign-in; no account enumeration; input checks and limits; per-address limit; reset ends sessions; link expiry and replacement; change keeps only the current session; mail off; nothing secret in logs |
| `analytics-api/internal/mail/mail_test.go` | SMTP against a test server: dot-stuffing, no header injection, STARTTLS required, retries, full queue |
| `analytics-api/e2e/p0_accounts_test.go` | the same flows against PostgreSQL with all migrations and a test SMTP server; existing users stay able to sign in after 0023; clean-up |
| `dashboard/src/pages/p0accounts.test.tsx` | the pages: links on the sign-in form, sign-up, confirmation once, expired link, reset, "forgot", password change |
| `infrastructure/helm/check.sh` | SMTP settings and Secret in the API, the mail server's network rule, production refusals |

## Not done

- Two-factor sign-in (decided: later).
- Changing the email address of an account (admins can't either; delete and sign up again).

# Security guide

What protects StreamScale, where it is configured, and what remains. The extraction pipeline's
threat model (SSRF, hostile documents, browser isolation) is in
[extraction/security.md](../extraction/security.md); this guide covers the system as a whole.

## Accounts and access

- **Users** sign in with email and password (argon2id hashes) and get a session cookie plus a CSRF
  token for every write ([phase-8](../phase-8.md)). Set `config.cookieSecure: true` behind HTTPS;
  production refuses otherwise. Admins can disable or delete users; users can delete themselves
  ([phase-10](../phase-10.md#deleting-a-user-decision-d3)).
- **Accounts** ([p0-accounts](../p0-accounts.md)): anyone may sign up; the account can't sign in until
  the address is confirmed by a single-use link (24 hours). Unconfirmed accounts go after 7 days.
  A forgotten password is reset by a single-use link (30 minutes), which ends every session. A
  password change ends every other session and sends the owner a notice. Passwords are 12–256
  characters. Links are stored as SHA-256 hashes only. The answers never tell whether an address has
  an account (the owner gets an email instead). Limits: sign-ups per hour in total, emails per address
  and hour, and the sign-in limit for the current password. Without a mail server there is no sign-up
  and no reset; admins create accounts. Emails, addresses and links are never logged.
- **Websites** ([p0-sites](../p0-sites.md)): StreamScale reads a whole website and watches it only after its owner has shown
  control of it: a DNS TXT record, a meta tag in the start page's head, or a file at `/.well-known/`, each with a code
  of their own. Pages and files are fetched through the egress proxy and count only if they come from the website's own
  host. An unverified website gets one report of at most 25 pages and no regular checks. Admins and service keys are trusted.
- **Service clients** use API keys (`EXTRACTION_API_KEYS`, stored as SHA-256 hashes, compared in
  constant time). Every job belongs to its owner; others get 404.
- **Limits:** 60 submissions per minute per owner, 100 URLs per job, 256 KiB per request body.
- **One sign-in for everything:** the dashboard shows nothing before sign-in, and the analytics routes
  (`/v1/demo/...`) need a session or API key as well. Only
  `/health` and `/openapi.yaml` are public. The analytics show generated demo data, exist only with
  `DEMO_ANALYTICS=true` (never in production, [p1-3](../p1-3-product-shell.md)) and are for admins and service keys; users see their own websites only ([phase-14](../phase-14.md#dashboard-143)).

- **The collector** ([phase-14](../phase-14.md#the-collector)) is the only service besides the dashboard that is open to everyone. It has
  no database, no Redis, no accounts and no secrets but Kafka's login, its own host name, limits per address and website, and a CPU limit.
  Its answers reveal nothing. Visits can be forged, because the key is public by nature.

## Secrets

- No secret is in an image, the chart, a values file or the repository. CI scans every image and the
  whole git history (`make scan-secrets`, gitleaks); `.gitleaksignore` lists one made-up key in a
  unit test.
- Kubernetes: every password comes from an existing Secret ([deployment guide](deployment.md#one-time-setup)).
  `local.sh` creates random ones for the test cluster, never printed and labelled `local-only`, which
  the production guard refuses.
- Every service logs in to PostgreSQL with a role of its own, granted only the tables it needs; only the setup step
  has the schema owner's password ([P0-3](../p0-roles.md)).
- Compose: `.env` is git-ignored; the credentials in `docker-compose.yml` are development values.
  Account emails go to the local Mailpit (http://localhost:8025), which delivers nothing.
- The SMTP login comes from `.env` (Compose) or the Secret in `config.accounts.smtp.secret` (Kubernetes).
  A login is refused without TLS, and production refuses `smtp.tls: none`.
- Logs never contain passwords, API keys, cookies, URL queries or page content: URLs are logged as
  `scheme://host/path?<redacted>` and keys by ID. The access logs have the path and at most the names of parameters
  ([P2-5](../p2-5-logs-ports.md)). An ingress controller in front usually logs full addresses, with the secrets of emailed links: change its format.
- The local stack answers only the computer it runs on, unless `.env` opens it (`DASHBOARD_BIND_ADDR`, `API_BIND_ADDR`).

## Connections

- **TLS** for PostgreSQL (`sslmode=verify-full`), Kafka (TLS and SCRAM) and Redis (TLS and password)
  in every service ([phase-12](../phase-12.md#secure-connections)). Off in Compose and on the local
  cluster; turn it on for production. Wrong or incomplete settings stop a service at start.
- **HTTPS** at the ingress (`ingress.tlsSecret`, required in production).
- **Network policies** on Kubernetes: everything is denied unless the chart lists the connection
  (from, to, port). Only the egress proxy reaches the internet, and never private ranges; renderers
  reach only the proxy; backup pods reach only PostgreSQL and the object store; the restore check has
  no network at all; the public collector reaches only Kafka and the proxy. Checked on the local cluster ([phase-12](../phase-12.md#checked-on-the-local-cluster-2026-12-11)).

## Workloads

- Every container runs as a non-root numeric user, with a read-only root filesystem, no Linux
  capabilities, no privilege escalation, a seccomp profile, and CPU and memory limits. Exceptions:
  the renderer keeps `CAP_SYS_CHROOT` for Chromium's sandbox (its own *baseline* namespace and a
  Localhost seccomp profile), and Kafka's image writes its configuration at start. In Compose,
  PostgreSQL and the object store still start as root.
- Each workload has its own service account without an API token; none calls the Kubernetes API.
- Pod security: *restricted* in `streamscale`, *baseline* in `streamscale-renderer`.

## Supply chain

- Base images and infrastructure images are pinned by digest; GitHub Actions by commit.
- Builds fail on fixable critical or high vulnerabilities in images and npm packages, on Go
  vulnerabilities our code reaches, and on any fixable Python vulnerability. Exceptions need a reason
  and an expiry within 90 days (`infrastructure/security/exceptions.yaml`; none now).
- Released images carry an SBOM and build provenance and are signed keylessly by `release.yml` on
  `main`; `deploy.yml` refuses anything else ([phase-12](../phase-12.md#cicd)).
- Dependabot proposes updates weekly. The optional monitoring images have known vulnerabilities in
  Grafana, Prometheus, Alertmanager, Tempo and two exporters ([phase-12](../phase-12.md#cicd)); they
  listen on 127.0.0.1 only.

## Data protection

- Extraction results can contain personal data from fetched pages. Retention policies (off by
  default) and user deletion remove results and their files ([phase-10](../phase-10.md#data-lifecycle-102)).
- **Backups** contain everything: accounts with password hashes, jobs, results, files. Encrypt them
  before they leave the machine or cluster, and restrict who can read them ([backup guide](backup.md#protecting-backups)).
- Visits of websites: no IP address, browser string, cookie value or page parameter is stored, sent to Kafka or logged; visitor hashes are
  deleted after 7 days ([what is stored](visitor-tracking.md#what-is-stored)). An ingress controller in front may log addresses.
- Raw events are deleted after `EVENTS_RETENTION_DAYS` when set ([event retention](../event-retention.md)).

## Known gaps

| Gap | Effect | Mitigation now |
|---|---|---|
| Parser sandbox has rlimits but no seccomp filter | a parser exploit runs as the worker user | the worker container (non-root, no internet except via the proxy) is the outer boundary |
| `EGRESS_ALLOW_CIDRS` re-opens addresses | meant for tests only | the proxy logs it at ERROR; the production guard refuses `testing.enabled` |
| Kafka has one login for all services | a taken-over collector could read and write other topics | network policies; access rules per service are future work |
| Monitoring images with known vulnerabilities | local only | bound to 127.0.0.1 |
| No two-factor sign-in | a guessed or leaked password is enough | sign-in limits, 12-character passwords, notices of changes; two-factor is planned (P0 decision) |
| Sign-up is open | automated accounts | sign-ups per hour, confirmation by email, unconfirmed accounts deleted after 7 days |
| One small report of any website | each account may read 25 pages of a website it does not own | one per account and website; sign-up limits; the per-website request limits of the egress proxy |
| Verification is not repeated | a website that changes hands stays verified for its old owner | the new owner can verify it for their own account; the old owner's checks see only what any visitor sees |

## Reporting a problem

Report suspected vulnerabilities privately to the maintainer (GitHub security advisories on the
repository), not in public issues.

# Security guide

What protects StreamScale, where it is configured, and what remains. The extraction pipeline's
threat model (SSRF, hostile documents, browser isolation) is in
[extraction/security.md](../extraction/security.md); this guide covers the system as a whole.

## Accounts and access

- **Users** sign in with email and password (argon2id hashes) and get a session cookie plus a CSRF
  token for every write ([phase-8](../phase-8.md)). Set `config.cookieSecure: true` behind HTTPS;
  production refuses otherwise. Admins can disable or delete users; users can delete themselves
  ([phase-10](../phase-10.md#deleting-a-user-decision-d3)).
- **Service clients** use API keys (`EXTRACTION_API_KEYS`, stored as SHA-256 hashes, compared in
  constant time). Every job belongs to its owner; others get 404.
- **Limits:** 60 submissions per minute per owner, 100 URLs per job, 256 KiB per request body.
- **One sign-in for everything:** the dashboard shows nothing before sign-in, and the analytics routes
  (`/metrics/...`, `/errors`, `/anomalies`) need the same session or API key as the rest. Only
  `/health` and `/openapi.yaml` are public. Every signed-in user sees the same analytics.

## Secrets

- No secret is in an image, the chart, a values file or the repository. CI scans every image and the
  whole git history (`make scan-secrets`, gitleaks); `.gitleaksignore` lists one made-up key in a
  unit test.
- Kubernetes: every password comes from an existing Secret ([deployment guide](deployment.md#one-time-setup)).
  `local.sh` creates random ones for the test cluster, never printed and labelled `local-only`, which
  the production guard refuses.
- Compose: `.env` is git-ignored; the credentials in `docker-compose.yml` are development values.
- Logs never contain passwords, API keys, cookies, URL queries or page content: URLs are logged as
  `scheme://host/path?<redacted>` and keys by ID.

## Connections

- **TLS** for PostgreSQL (`sslmode=verify-full`), Kafka (TLS and SCRAM) and Redis (TLS and password)
  in every service ([phase-12](../phase-12.md#secure-connections)). Off in Compose and on the local
  cluster; turn it on for production. Wrong or incomplete settings stop a service at start.
- **HTTPS** at the ingress (`ingress.tlsSecret`, required in production).
- **Network policies** on Kubernetes: everything is denied unless the chart lists the connection
  (from, to, port). Only the egress proxy reaches the internet, and never private ranges; renderers
  reach only the proxy; backup pods reach only PostgreSQL and the object store; the restore check has
  no network at all. Checked on the local cluster ([phase-12](../phase-12.md#checked-on-the-local-cluster-2026-12-11)).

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
- Raw events are deleted after `EVENTS_RETENTION_DAYS` when set ([event retention](../event-retention.md)).

## Known gaps

| Gap | Effect | Mitigation now |
|---|---|---|
| Analytics routes without authentication | anyone reaching the API reads aggregates | keep the API internal |
| One database user for all services | a compromised service can read all tables | network policies; least-privilege roles are future work |
| Parser sandbox has rlimits but no seccomp filter | a parser exploit runs as the worker user | the worker container (non-root, no internet except via the proxy) is the outer boundary |
| `EGRESS_ALLOW_CIDRS` re-opens addresses | meant for tests only | the proxy logs it at ERROR; the production guard refuses `testing.enabled` |
| Monitoring images with known vulnerabilities | local only | bound to 127.0.0.1 |

## Reporting a problem

Report suspected vulnerabilities privately to the maintainer (GitHub security advisories on the
repository), not in public issues.

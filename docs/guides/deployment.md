# Deployment guide

Three ways to run StreamScale, all from the same images:

| Where | For | Command |
|---|---|---|
| Compose on a Mac | development, the live demo stack | `make up` |
| Local Kubernetes test cluster | testing the chart, load, failure and restore tests | `infrastructure/k8s/local.sh up` |
| A real Kubernetes cluster | production | Helm with `values-production.yaml`, via `deploy.yml` |

## Compose

Needs Docker (Colima's default VM with 2 CPUs and 4 GB is enough) and a `.env` file, which is
git-ignored. See the [README](../../README.md#run-frontend--backend) for the variables.

```bash
make up                          # build and start everything; migrations run at start
make status                      # health of every service
make up-monitoring               # optional: Prometheus, Grafana, Alertmanager, Tempo on 127.0.0.1
```

Credentials in `docker-compose.yml` are development values; never expose this stack to a network.
Back it up with `make backup` ([backup guide](backup.md)).

**Upgrading.** `make up` rebuilds the changed images and recreates their containers. The stream
processor applies new database migrations when it starts (under a lock, so several copies are safe).
Read the upgrade notes in the phase document of the version first, for example: update the services
before Kafka 4 ([phase-12](../phase-12.md#images-and-compose)), and the workers together with the API
([phase-12](../phase-12.md#document-workers)). Before a risky upgrade, `make backup`, and tag the
current images so you can return to them:

```bash
docker tag docker-stream-processor rollback:docker-stream-processor
```

## Local Kubernetes test cluster

A Colima VM of its own (`streamscale-k8s`: k3s, 4 CPUs, 6 GB) with KEDA. Nothing is shared with the
Compose VM. Needs `colima`, `kubectl` and `helm` (Homebrew).

```bash
infrastructure/k8s/local.sh up       # start the VM and KEDA, build the images inside it, deploy
infrastructure/k8s/local.sh status
kubectl --context colima-streamscale-k8s -n streamscale port-forward svc/ss-dashboard 3000:8080
infrastructure/k8s/local.sh stop     # data stays on the VM's disk
```

`deploy` creates the namespaces, random secrets (once, never printed, labelled `local-only`) and the
renderer's seccomp profile, then `helm upgrade --install --wait`. A second deploy with the same values
changes nothing. The setup jobs (migrations, topics, bucket) are named after a hash of their pod
template, so they run again only when they change.

### Staging

Staging is this cluster running a published version (P0-4, [docs/p0-release.md](../p0-release.md)) instead of
local builds. Needs `cosign` (Homebrew) and internet access from the VM to `ghcr.io`.

```bash
infrastructure/k8s/local.sh staging 0.12.34   # check every image's signature, deploy the version by digest
infrastructure/k8s/tests.sh smoke              # events, visits, extraction, policies, backup and restore
```

It checks each image of `images.json` with `cosign verify` against `release.yml` on `main`, exactly as the
**deploy** workflow does, and deploys nothing if one fails. Only the test images (`fixture-server`,
`loadtest`) are local builds; they are never released. `infrastructure/k8s/local.sh up` returns the cluster
to local builds.

## Production

### What you need

- A Kubernetes cluster (1.30 or newer) with an ingress controller, a default storage class, and KEDA
  2.21 or newer.
- Managed **PostgreSQL 16** with the `pgvector` extension available, **Kafka** (3.8 or 4.x), **Redis 7**
  and an **S3-compatible** object store with a bucket. Production refuses the chart's built-in copies.
- The published, signed images (`ghcr.io/lumeshc/streamscale/<name>:<version>`), deployed by digest.

### One-time setup

1. Create the namespaces `streamscale` (label `pod-security.kubernetes.io/enforce=restricted`) and
   `streamscale-renderer` (`baseline`), and install the renderer's seccomp profile on every node that
   may run renderers (`infrastructure/k8s/local.sh` shows how it is done locally).
2. Create the Secrets named in `values.yaml`. Values files never hold passwords.

   | Secret | Keys | Contents |
   |---|---|---|
   | `streamscale-database` | `url` | the schema owner (`CREATEROLE`): `postgres://user:password@host:5432/db?sslmode=verify-full&sslrootcert=…`; only the migration Job gets it |
   | `streamscale-database-roles` | `processor`, `api`, `worker`, `intelligence`, `backup` | one URL per service, each with its own user and password ([P0-3](../p0-roles.md)); the migration Job creates the users |
   | `streamscale-redis` | `password` | Redis password |
   | `streamscale-s3` | `access-key`, `secret-key` | object-store credentials |
   | `kafka.saslSecret.name` (optional) | `username`, `password` | Kafka SASL login |
   | `apiKeysSecret.name` (optional) | `keys` | API keys for service clients |
   | `config.accounts.smtp.secret.name` (optional) | `username`, `password` | the mail server's login for account emails |
   | `ingress.tlsSecret` | `tls.crt`, `tls.key` | the site's certificate |

   The production guard refuses the secrets made by `local.sh` and the Compose development keys.
3. Copy `values-production.yaml` and fill in the addresses (`kafka.brokers`, `redis.addr`,
   `s3.endpoint`, `ingress.host`), the TLS settings of each service
   ([secure connections](../phase-12.md#secure-connections)), and `networkPolicy.externalBackends`
   (the CIDRs and ports of the managed services).
   For sign-up and password reset, set `config.accounts.publicUrl` (`https://<ingress.host>`),
   `config.accounts.smtp.addr` and `.from`, and `networkPolicy.mailServer.cidr` (the mail server's
   addresses). Without `smtp.addr` admins create every account ([p0-accounts](../p0-accounts.md)).
4. Turn on backups: `backup.enabled: true`, with a `storageClass` whose volumes are snapshotted or
   replicated, and copy the backups off the cluster ([backup guide](backup.md)).

### Visitor tracking

Off until you turn it on, because it is open to everyone. Website owners then get the line for their pages
([guide for them](visitor-tracking.md)).

1. Choose a host name of its own, for example `stats.example.com`, and create its certificate as a TLS Secret.
2. In your values file:

   ```yaml
   ingress:
     collectorHost: stats.example.com
     collectorTlsSecret: streamscale-collector-tls
   workloads:
     collector:
       enabled: true
       trustedProxies: [10.1.0.0/16]   # addresses of the ingress controller's pods
   ```
3. Check that the ingress controller passes the visitor's address on in `X-Forwarded-For`. Behind another load balancer, add
   that one to `trustedProxies`, and let the controller trust it. Otherwise all visitors share one address, one
   limit and one country. Do not list addresses that others can send from: they could then invent addresses.
4. Turn off the access log for this host, or tell the website owners about it: it contains IP addresses.
5. Open `https://stats.example.com/s.js`, then connect a website and look for the first visit.

- The ingress passes on `/s.js` and `/collect` only. The collector can reach Kafka and the egress proxy, nothing
  else: of `networkPolicy.externalBackends` it gets only the ports named in `kafka.brokers`.
- Each copy downloads the country database once a month from `download.db-ip.com` through the egress proxy. Without it
  countries are unknown and everything else works. `countryDbUrl: ""` turns it off.
- The limits (`addressRps`, `siteRps`) are per copy. The CPU limit keeps a flood away from the other services.

On the local test cluster it is on. To try it, forward its port:

```bash
kubectl --context colima-streamscale-k8s -n streamscale port-forward svc/ss-collector 8084
```

### Deploying a version

`release.yml` publishes signed images from `main` as `0.12.<run>`. Run **deploy** (GitHub → Actions →
deploy → Run workflow) with the environment and the version. It checks that every image is signed by
`release.yml` on `main`, writes their digests, and deploys them. *Until a cluster exists it stops after
the signature check with an error.* By hand, the same steps:

```bash
cosign verify ghcr.io/lumeshc/streamscale/analytics-api:0.12.34 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/LumeshC/streamscale/.github/workflows/release.yml@refs/heads/main
helm upgrade --install ss infrastructure/helm/streamscale -n streamscale \
  -f my-production-values.yaml -f digests.json --wait --timeout 15m
```

`digests.json` is a values file with the digest of every image of the version. Download it from the
`release` run (artifact `images-<version>`) or the `deploy` run (`deploy-images`). The chart accepts only
`sha256:…` digests, without the image name.

The guard (`ss.guard`) stops a production render that uses the built-in infrastructure, images
without digests, an insecure session cookie, the event generator, the demo analytics, a missing TLS secret, the testing
features, development credentials, or a collector without its own host, TLS secret and trusted proxies.

### Rolling back

```bash
helm -n streamscale history ss
helm -n streamscale rollback ss <revision> --wait
```

Rollback changes images and settings, not data. Migrations are additive (new tables, columns and
indexes), so an older version runs on a newer schema; a migration that is not is called out in its
phase document. If data itself must go back, restore a backup ([backup guide](backup.md#restoring)).

### Capacity, measured

Visits of websites: at least 42,500 a second by one collector ([results](../benchmarks/phase-14-visits.md)).

On the 4-CPU local cluster ([load results](../benchmarks/phase-12-load.md)): 1,885 events/s stored by
one processor and 3,921/s by three; the API at about 5,500 requests/s with p99 under 5 ms; 24 pages/s
by one extraction worker and 42/s by three; 3–4 browser renders/s. Size the cluster from these and
the autoscaling limits in `values.yaml`; the copies of a consumer never exceed its topic's partitions.

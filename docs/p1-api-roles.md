# P1-1: the API's background loops apart from its requests

From the audit of 2026-12-18: every analytics-api pod answered requests and also ran the background loops (website
reports, regular website checks, the extraction sweeper, account clean-up, the dead-letter recorder). Kubernetes
scaled the API on CPU, so more request traffic meant more copies of the loops, and a slow report or check shared a
process with the requests it slowed down.

## The setting

`API_ROLE` chooses what one analytics-api process does:

| `API_ROLE` | Answers requests (`:8082`) | Background loops | Used by |
|---|---|---|---|
| `all` (default) | yes | yes | Compose, unchanged: one `analytics-api` container |
| `serve` | yes | none | Kubernetes `ss-analytics-api`, 2–4 copies, scaled on CPU |
| `background` | no, only the ops port `:8092` (`/healthz`, `/readyz`, `/metrics`) | yes | Kubernetes `ss-analytics-api-background`, 1 copy |

Any other value is refused at start. `background` also needs `API_EXTRACTION_ENABLED` (the loops are part of
extraction). Every account email is sent while answering a request (sign-up, password reset, password changed), so the
mail queue runs in `serve` and `all`, and the background pod gets neither the SMTP settings, nor the service keys, nor
a way to the mail server. Which loops start still depends on the other settings: without Kafka there are no reports
and no dead-letter recorder, and without `EGRESS_VISIT_PROXY_URL` no website checks.

`streamscale_api_background_loops` (on the ops port) counts the loops a process runs: 0 in every serving pod. The
start log names them (`"API role" role=… background_loops=[…]`).

The loops were already safe in more than one process (they ran in every API copy before), so a rollout that briefly
runs two background pods is harmless. `workloads.analyticsApiBackground.replicas` and `.resources` set its size.

## Also fixed

The chart's monitoring rule opened the API's port 8082 to `networkPolicy.monitoringNamespace`, but its metrics are on
the ops port 8092 since Phase 11. Both API deployments now open 8092 to monitoring, and the chart sets
`API_OPS_ADDR=:8092` explicitly.

The restore (`infrastructure/k8s/backup.sh`) stops `ss-analytics-api-background` with the other applications, so no
loop writes while the database is replaced.

## Tests

- `analytics-api/internal/config`: `TestRole` (the three roles, refused values).
- `analytics-api`: `TestLoopsOnlyInTheirRole` (no loop starts in `serve`; the gauge follows the loops).
- `analytics-api/e2e`: `TestAPIRoles` builds the real binary and runs it in each role against PostgreSQL: `serve` shows
  0 loops and answers `/health`; `background` shows 3 (no Kafka in the test: sweeper, checks, clean-up) and nothing
  answers on its public port; `all` does both. It fails if a serving process starts a loop (checked by making it do
  so). The report and website-check suites (`phase13*`, `phase152`, `p0_sites`) still pass.
- `make chart-check`: the serving API is `serve`, the background API is `background`, has one copy, no HPA, no
  public port, no SMTP or service keys, no way to the mail server, reaches the egress proxy's check port, and uses the
  API's database role; monitoring may read port 8092 of both.
- `infrastructure/k8s/tests.sh smoke`: reads `streamscale_api_background_loops` from every API pod through its ops
  port (0 in each serving pod, 5 in the background pod), and checks that a restore stops and restarts both. The
  read uses `kubectl port-forward`, which needs `socat` on the k3s machine: the CI job installs it (the Colima VM
  has it).

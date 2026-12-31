# P2-2: the schema in its own package, the demo under /v1/demo

From the audit of 2026-12-18 (A-2): the database schema of all services was inside the stream processor, and the demo routes
had addresses without a version, next to those of the product.

## The schema

The SQL files and the code that applies them are now the Go package [migrations](../migrations/migrate.go). Nothing else about them
changed: the same 24 files with the same numbers, so an existing database has nothing to apply.

- They are still applied with the stream processor's image: by the setup step of Compose and the chart (`MIGRATE_ONLY`), or by the
  processor itself where there are no separate roles ([P0-3](p0-roles.md)).
- A new migration is the next number in `migrations/`. `go test ./migrations/` fails on a gap or a number used twice.
- It is a package of the one Go module, not a module with a version of its own: only this repository uses it.

## The demo routes

| Before | Now |
|---|---|
| `/metrics/overview`, `events`, `revenue`, `payments`, `regions`, `event-types`, `consumer-lag`, `latency` | `/v1/demo/metrics/…` |
| `/anomalies` | `/v1/demo/anomalies` |
| `/errors` | `/v1/demo/errors` |

They exist only with `DEMO_ANALYTICS=true` ([P1-3](p1-3-product-shell.md#demo-analytics)), so production answers 404 to the old and
the new addresses. Who may read them did not change. Where the demo is on, an old address answers `308` with the new
one (`curl` needs `-L`). The API description is version 1.19.0.

The audit left open whether to remove the demo. It stays: the load tests and the development dashboard use it.

`/metrics` on the internal port of each service, which Prometheus reads, is something else and did not change.

## Checks

- `make test-e2e` applies the migrations to a real PostgreSQL (all at once, twice, by several callers at the same time, and
  with the services' roles) and reads the demo routes at their new addresses.
- `make test-unit` checks the numbering, that the routes and `openapi.yaml` agree, that old addresses redirect with their query, and
  that nothing answers where the demo is off.

## Limits

- The load test and the update test on the local cluster use the new addresses, but were not run for this change.

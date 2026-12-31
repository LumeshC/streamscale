# P2-5: no query values in logs, local ports on this computer only

From the audit of 2026-12-18 (S-4, S-5): the API's access log had the full query of every request, with the words people searched
for. And in the local stack the dashboard and the API answered the whole network over plain HTTP.

## Logs

The dashboard's nginx is in front of the API and wrote the same addresses. There it mattered more: the links in emails for
a new password or a new account carry their secret as `?token=…`.

| Log | Before | Now |
|---|---|---|
| API, access log | `"query":"q=blue+kettle&limit=5"` | `"query":"q=*&limit=*"` |
| Dashboard, access log | `GET /reset?token=…` | `GET /reset`; the referring page without its query too |
| Dashboard, nginx's own messages about the API | the whole request line | off; the access log has `upstream_status` and `upstream_time` instead |

- The API keeps the names of parameters, because they help to understand a request. A name that does not look like one of ours is logged
  as `?`, and at most 20 are logged.
- A request has the same `request_id` in both logs.
- The workers, the egress proxy and the collector already logged no queries.

## Ports of the local stack

All published ports of the Compose stack, now also 3000 (dashboard) and 8082 (API), answer only the computer it runs on. To use the
dashboard from a phone or another computer, set this in `.env` and run `make up`:

```
DASHBOARD_BIND_ADDR=0.0.0.0
API_PUBLIC_URL=http://<this computer's address>:3000
```

The dashboard passes requests on to the API, so `API_BIND_ADDR` is needed only for programs that call port 8082 directly. This is plain
HTTP: anyone on the same network can read passwords on the way. For real users, use the chart with TLS
([deployment guide](guides/deployment.md)).

The development server of `make dashboard-dev` (5173) answers only this computer too.

## Checks

- `make test-unit`: the API's access log with ordinary, malformed and very long queries; every published port in the Compose file.
- `make test-browser`: the dashboard's real image with an API that does not answer; and after the journeys, which open
  emailed links and search, neither log contains the values.

## Limits

- Log lines written before the update stay until they are rotated (three files of 10 MB per container).
- nginx can still quote a request in a message of level `crit` or above, for example when its disk is full.
- An ingress controller or load balancer in front has a log of its own, usually with full addresses. Set its format to leave the query out.
- With Docker directly on Linux, a container cannot reach a port that is bound to 127.0.0.1. There, `make dashboard-dev` needs
  `API_BIND_ADDR` set to the address of Docker's bridge.

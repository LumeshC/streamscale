# ADR-001: All extraction egress goes through a Go SSRF-enforcing proxy

**Status:** accepted (Phase 7.1) · **Context:** the extraction workers are Python, and
Phase 7.3 adds a headless Chromium. Both fetch URLs that untrusted callers choose.

## Problem

The classic SSRF defense is "resolve the hostname, reject private IPs, then connect". It
has a race: the resolver can answer differently between the check and the connect (DNS
rebinding). Python's `httpx` gives no hook on the address actually being dialed, and
Chromium resolves names itself and loads arbitrary subresources.

## Decision

One small Go service, `egress-proxy`, is the only outbound path:

- `net.Dialer.Control` checks every connection against `pkg/netguard` **after
  resolution, on the IP the kernel connects to**. The dialer also resolves once,
  rejects the host if *any* answer is blocked, and dials the validated literal.
- HTTP forward proxy for `http://` URLs, and `CONNECT` tunnels (port 443 only) for
  HTTPS. TLS stays end to end.
- Per-registrable-domain token bucket (Redis, with an in-process fallback), byte caps,
  idle/lifetime timeouts, a concurrency limit.
- Logs host, port, IP and decision only. Never paths, query strings or headers.

The workers (and the 7.3 renderer) sit on **internal-only Docker networks** whose only
egress member is the proxy. A bug in a connector cannot bypass the policy.

## Consequences

- One more service, but small, stateless and stdlib-only (plus `golang.org/x/net` for
  IDNA and the public-suffix list).
- The worker still validates every redirect hop syntactically, as defense in depth and
  for clearer error codes. The proxy is authoritative.
- Tests use `EGRESS_ALLOW_CIDRS` with exact `/32`s for fixture servers. When it is set,
  the proxy logs at ERROR level every 5 minutes.

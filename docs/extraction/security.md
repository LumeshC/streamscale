# Extraction security model

## Threats and controls

| Threat | Control | Tested in |
|---|---|---|
| SSRF to loopback, private, link-local or metadata addresses | `pkg/netguard` blocks IPv4/IPv6 special ranges (incl. 169.254.169.254, CGNAT, IPv4-mapped, NAT64/6to4 handling). The API rejects IP literals; the proxy rejects at dial time | netguard, proxy, e2e |
| Alternate IP spellings (`0x7f000001`, `2130706433`, `127.1`) | numeric final labels rejected | netguard, e2e |
| Internal service names (`postgres`, `*.internal`, `*.local`) | single-label and internal suffixes rejected | netguard, e2e |
| DNS answers pointing at private IPs; **DNS rebinding** | proxy resolves once, rejects if *any* answer is blocked, dials the validated literal; `Dialer.Control` re-checks the dialed IP | proxy (`TestDNSRebindingBlocked`), e2e (`internal-db.test`) |
| Redirect to an internal target | the worker re-validates every hop; the proxy re-checks each new connection | Python fetch, e2e |
| Bypassing the proxy | worker (and the 7.3 renderer) only on internal Docker networks; the proxy is the only member with egress | e2e (`worker has no direct network path`) |
| Non-HTTP protocols, odd ports | `http`/`https` only; ports 80/443 (`EXTRACTION_ALLOWED_PORTS`) at the API, worker and proxy | all |
| Credentials in URLs | `user:pass@` rejected; URL values never echoed in errors | API, Python |
| Huge responses, gzip bombs | worker caps **decoded** bytes (25 MiB); proxy caps 50 MiB per request or tunnel; `Content-Length` pre-check | Python fetch, proxy, e2e |
| XXE, billion laughs | `defusedxml` with DTDs and entities forbidden | Python connectors |
| JSON depth bombs | depth pre-scan (≤ 64) before parsing | Python connectors |
| Slow origins | connect 5 s, read 15 s, total 30 s per fetch; proxy request 30 s, tunnel idle 15 s / lifetime 120 s | proxy, Python, e2e (`/slow`) |
| Hammering a site | per-registrable-domain token bucket (5 rps, burst 20) shared via Redis | proxy |
| Bypassing site restrictions | robots.txt for `StreamScaleBot`; honest User-Agent; no cookies, logins or CAPTCHA solving; 401/403 are final; `Retry-After` honored | Python robots, e2e |
| Unauthorized access to jobs or results | bearer API keys (SHA-256 hashes, constant-time compare); jobs scoped to their key (other keys get 404); 503 when no keys are configured | API |
| Stored XSS from fetched HTML | artifacts served as attachments: raw is `application/octet-stream`, plus `nosniff` and a sandbox CSP | API, e2e |
| Secrets in logs | logs carry `api_key_id` only; URLs redacted to `scheme://host/path?<redacted>`; httpx/httpcore URL logging silenced; the proxy logs no paths, queries or headers | API, Python, proxy |
| Hostile documents (hangs, memory blow-ups) | parsers run in a child process with `RLIMIT_AS`/`RLIMIT_CPU` and a wall-clock kill (7.2) | Python sandbox tests |
| Zip slip, symlinks, zip bombs, lying sizes | J6 archive rules checked before reading; actual-byte budget; nothing written to disk (7.2) | Python archive tests, e2e |
| XXE via Office files | any `<!DOCTYPE`/`<!ENTITY` in DOCX/XLSX XML parts → rejected (7.2) | Python, e2e (`dtd.docx`) |
| Image decompression bombs | ≤ 50 megapixels; Pillow bomb warnings treated as errors (7.2) | Python |
| Location privacy in photos | EXIF GPS and MakerNote never stored (7.2) | Python, e2e |
| Malicious JavaScript in rendered pages (7.3) | Chromium's own sandbox (on), non-root, zero effective capabilities, read-only root, Playwright seccomp profile, memory/PID limits; no credentials | e2e (renderer isolation) |
| Browser reaching internal services (7.3) | renderer only on `ss-egress`; all browser traffic via the proxy, with Chromium's loopback bypass disabled (`<-loopback>`) | e2e (SPA's loopback/internal fetches refused) |
| Browser measuring load times (15.1) | the proxy's second entrance (3129): same address checks, limits of one browser | e2e (`the measuring browser reaches no private address`) |
| Submission abuse | ≤ 100 URLs per job; body ≤ 256 KiB; per-key 60 submissions per minute | API |

## Residual risks (7.1)

- The parser sandbox uses rlimits and process isolation but no seccomp/syscall filter.
  The worker container (non-root, internal networks only) is the outer boundary.
- Kafka is plaintext, Compose credentials are development-only, and all services share
  one database user. TLS, SASL and least-privilege roles are Phase 12.
- `EGRESS_ALLOW_CIDRS` exists for tests. Setting it in a deployment re-opens the listed
  addresses, so the proxy logs it at ERROR level.

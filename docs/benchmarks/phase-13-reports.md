# Phase 13 — website reports: measured times

Measured 2026-12-16 on branch `phase-13-website-report` with `make test-report-perf`. **A fixture website on the same machine.**
Real websites answer more slowly and less evenly, so these are not forecasts.

## Environment

| | |
|---|---|
| Docker | Colima VM, 2 vCPUs, 4 GiB |
| Contention | the test's own services share the 2 vCPUs, and the Compose stack was running (its event generator included) |
| Website | 100 pages, small HTML; each takes 200 ms and links to 20 others |
| Limits | as in Compose: 5 requests per second (burst 20) and 2 connections per website; reports advance every 2 s |
| Differences from Compose | Redis off (one egress proxy, so the limits are the same); the sweeper runs every second |
| User job | 10 pages of *another* website, which answer at once, so only StreamScale itself is shared |

## Results

| | 1 worker | 3 workers |
|---|---:|---:|
| Report of 100 pages (3 runs) | 26.9, 26.9, 26.9 s | 20.7, 20.8, 20.9 s |
| Pages read | 100 of 100 each time | 100 of 100 each time |
| User job alone (5 runs) | 0.23–0.35 s | 0.23–0.35 s |
| User job during a report (3 runs) | **2.3, 2.9, 3.0 s** | **2.1, 0.6, 0.6 s** |
| Report with these jobs alongside | 26.5 s | 20.6 s |

Raw output: [phase-13-reports.json](phase-13-reports.json).

What this means:

- **The website's answer time and the limit decide how long a report takes.** One worker reads one page at a time: 100 pages
  of 200 ms take 20 s at least. More workers soon meet the limit of 5 requests per second, which is there to protect the website.
- **A report delays other jobs by a few seconds.** Pages wait in one queue, and a report has at most 20 pages in it. The slower the
  website, the longer this wait: with one worker it can reach 20 times the website's answer time.
  More workers shorten it.

## What the measurement found

The first run with 3 workers read only 85, 92 and 91 of the 100 pages, although the reports said they were complete. StreamScale's
own limit had refused the other requests, and after two refusals a page counted as failed. Such pages now go back into the
queue (`readAgain` in `internal/sites/store.go`); the table shows the runs after the correction.

## Reproduce

```bash
make test-report-perf   # about 5 minutes; writes docs/benchmarks/phase-13-reports.json
```

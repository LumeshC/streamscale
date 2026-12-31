# P0-4: the first release and staging

From the audit of 2026-12-18: no version of StreamScale had ever been published. `release.yml` stopped every time on
the image scan, so nothing could be deployed anywhere except from local builds.

## Why the release stopped

Every release image is built for amd64 and arm64 and scanned by Trivy; a high or critical finding with a published fix
stops the release. Two busybox flaws (CVE-2026-124747, wget's FTP resume; CVE-2026-38754, the shell's `ifsbreakup`)
have fixes in Alpine for amd64 but not yet for arm64, on every branch (checked 2026-12-18):

| Alpine | busybox, arm64 | busybox, amd64 |
|---|---|---|
| 3.22 | 1.37.0-r21 | 1.37.0-r24 (fixed) |
| 3.24 | 1.37.0-r32 | 1.37.0-r35 (fixed) |
| edge | 1.38.0-r9 | 1.38.0-r13 |

Eight of the 13 images are built on Alpine: the five Go services, the dashboard, PostgreSQL and Redis. Revisions are
numbered per branch, so moving to a newer Alpine does not help.

## Decision

The two findings are accepted until **2027-01-31** in [infrastructure/security/exceptions.yaml](../infrastructure/security/exceptions.yaml),
the repository's mechanism for this: every entry has a reason and an expiry, and the build fails again afterwards.
Neither flaw is reachable in StreamScale: busybox `wget` only fetches fixed `http://127.0.0.1` health-check addresses,
never FTP, and the shell only runs fixed commands. amd64 images already carry the fix through `apk upgrade`.

When Alpine's arm64 busybox reaches the fixed revision, remove both entries.

## Staging

Staging is the local k3s cluster (`streamscale-k8s`) running a published version: free, and the same chart, network
policies and Pod Security as production. It is not yet "outside a laptop"; a hosted cluster with managed PostgreSQL
is a later decision.

```bash
infrastructure/k8s/local.sh staging 0.12.34
infrastructure/k8s/tests.sh smoke
```

`staging` checks every image's signature with `cosign verify` against `release.yml` on `main` (the same identity as the
**deploy** workflow) and takes each digest from the verified signature itself, writes the digests with `infrastructure/image-values.sh` and deploys them with
`values-local.yaml` + [values-staging.yaml](../infrastructure/helm/streamscale/values-staging.yaml). If one signature
fails, nothing is deployed. `make chart-check` renders staging and checks that every released image is pulled by its
digest and only the never-released test images are local builds.

## Registry faults (2026-12-30)

Releases 0.12.8, 0.12.12 and 0.12.13 stopped because ghcr.io did not know an image or a layer that had just been uploaded
("manifest unknown", "blob unknown to registry"); 0.12.13 also once because an Ubuntu mirror timed out. The first two went
through on a rerun; 0.12.13 failed three times and was never published.

- Building and pushing, pulling for the scan, signing and tagging are tried up to 4 times, 15, 30 and 60 s apart
  (`infrastructure/retry.sh`). Each failed try is a warning on the run's page. A security finding is never retried.
- A failed image no longer cancels the other builds, so "Re-run failed jobs" repeats only that one.
- `docker buildx build` replaces `docker/build-push-action`, which cannot repeat itself, with the same options.

## First release and staging run (2026-12-18)

Version **0.12.7** (release run 50386973382) published all 13 images for amd64 and arm64, signed. On staging, every
signature checked out (a wrong signer identity is refused), and `tests.sh smoke` passed: 2,000 events stored once with
matching windows, 201 visits, 12 extraction sources (pages, a browser-rendered page, a PDF), the network policies, an
unchanged second deploy, backup, restore check (36 tables) and a failed then repeated restore, after which the migration
job granted the roles again (P0-3).

## Acceptance

- `cosign verify` passes for every image of the version on staging.
- `infrastructure/k8s/tests.sh smoke` passes on staging.

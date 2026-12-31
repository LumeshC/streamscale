# P2-1: one status table

From the audit of 2026-12-18: how far StreamScale is stood in several places, and they disagreed. The README's table of
phases had no row for 15.3, P0-1 to P0-4, P1-1 and P1-2; the document of phase 8 still said that 8.2 and 8.3 follow, that of
phase 12 that no release exists.

## What changed

- The README has one [status table](../README.md#status) with a row for every phase, milestone and audit item.
- The documents of the parts no longer state a status; outdated sentences about the live site and the first release
  are corrected.
- The README's list of documents and its phase summaries repeated the table and the documents, and are gone.

## The check

`infrastructure/status/status_test.go` runs with `make test-unit`, so also for every pull request. It fails when

- a document `docs/phase-*.md` or `docs/p*-*.md` has no row, or a heading such as `## Reliability (15.2)` names a milestone
  without one (a phase has one row, or one row per milestone);
- a row has another status than *Done*, *Partly* or *Planned*;
- *Done* has an open point, or *Partly* or *Planned* does not say what is open;
- a row does not name a check, or names a `make` target or file that does not exist;
- the introduction of such a document states a status of its own;
- another document directly in `docs/` is not linked in the README;
- a link in the README or in `docs/` leads to a file or heading that does not exist.

It cannot tell whether a status is true. Whoever finishes a part changes its row in the same pull request.

## A new part

Write its document with a title such as `# P2-5: …`, and add the row.

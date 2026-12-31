# P2-4: tables that fit on phones

From the audit of 2026-12-18: on a phone, every wide table scrolled sideways, so the end of each row was out of sight. And
all styles were in one file of 866 lines.

## What changed for people

On screens up to 720 px wide, each table row is a card. The first column is its title; below it, every other value has the
name of its column beside it. Addresses are shown whole, because on a phone nobody can point at a shortened one to read
the rest. On wider screens nothing changed.

Two kinds of table stay tables:

| Table | Why |
|---|---|
| Visits per day | Four short columns of numbers: they fit, and are easier to compare in rows |
| Tables from extracted files (CSV, web pages) | Nobody knows their columns beforehand; these alone may scroll sideways |

Screen readers still get a table with its header row. Browsers drop that meaning when rows are laid out as blocks, so
`DataTable` writes the roles out.

## For developers

- A new table uses `DataTable` ([DataTable.tsx](../dashboard/src/components/DataTable.tsx)) and gets the cards without more
  work. Put what names the row in the first column. `cards={false}` is for a table that fits in 375 px as it is.
- The styles are in [dashboard/src/styles](../dashboard/src/styles/index.css), one file per topic. The order in `index.css`
  counts. Before the cards were added, the 322 rules were compared with the old file: all were there, unchanged.

## Checks

- `make test-browser` opens the pages of the 12 journeys 375 px wide and fails if a table or the page itself scrolls
  sideways, and if axe finds a problem.
- `make dashboard-test` checks that every cell has its column's name and that the table roles are written out.

## Limits

- Chromium at 375 px only; not tried on a real phone or in Safari.
- The demo analytics page uses the same tables, but no browser test opens it.

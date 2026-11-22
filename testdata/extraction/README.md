# Extraction test fixtures

Local fixtures for the Phase 7 extraction tests (Python unit tests and the Go
end-to-end fixture server). No test may fetch external websites.

| File | Purpose |
|---|---|
| `article.html` | Static HTML: title, meta, OpenGraph, JSON-LD (NewsArticle), links of every kind, script/style/nav/noscript that must not appear in text |
| `data.json` | Plain JSON document |
| `page1.json` | JSON with a `next` link (classified as `rest_api`) |
| `feed.xml` | RSS 2.0 feed |
| `billion-laughs.xml` | Entity-expansion bomb; must be rejected |
| `xxe.xml` | External entity (file read); must be rejected |
| `table.csv` | CSV with header, quoted field, typed columns |
| `mislabeled.pdf` | Minimal PDF bytes, served as `text/html` in e2e (magic bytes must win) |

Bombs that would be large on disk (gzip/zip bombs, huge bodies) are generated
at test time, not committed.

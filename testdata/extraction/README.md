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
| `mislabeled.pdf` | Real PDF served as `text/html` by the e2e fixture server (magic bytes must win) |
| `sample.pdf` | 2-page PDF: title/author/date, text on each page, one URI link annotation |
| `encrypted.pdf` | `sample.pdf` with a user password; must fail `encrypted_document` |
| `sample.docx` | Title/author, Heading 1/2, paragraphs, a 2×3 table, one external hyperlink |
| `dtd.docx` | `sample.docx` with a DOCTYPE/ENTITY injected; must fail `archive_unsafe` |
| `sample.xlsx` | Sheets "Sales" (header + 2 typed rows, a hyperlink) and "Notes" |
| `photo.jpg` | 64×48 JPEG with EXIF Make/Model **and GPS** (GPS must be stripped) |
| `ocr.png` | Rendered text "STREAMSCALE OCR 42" for OCR tests |
| `bundle.zip` | csv, json, html, a docx, a nested zip (listed, not extracted) and a binary blob |
| `news.html` | NewsArticle in a JSON-LD `@graph`, article:* meta, plus header/nav/aside/footer boilerplate |
| `product.html` | JSON-LD Product with offers, brand, GTIN, rating |
| `product-microdata.html` | Microdata Product/Offer plus OpenGraph `product:*` price tags |
| `spa.html` + `spa.js` | Empty `#root` filled by JavaScript; the script also tries loopback and an internal host (must be blocked by the proxy) |
| `topic-baking.html`, `topic-astronomy.html`, `topic-sailing.html` | Phase 9: one topic each, for semantic-search relevance; the baking page has labelled facts (author, servings, oven temperature, vegan, ingredients) for schema extraction |
| `zipslip.zip` | Entry named `../evil.txt`; must fail `archive_unsafe` |

Binary fixtures are produced by `scripts/gen_fixtures.py` (see its docstring for the command).

Bombs that would be large on disk (gzip/zip bombs, huge bodies) are generated
at test time, not committed.

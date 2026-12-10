"""Regenerate the binary extraction fixtures (milestone 7.2).

Run inside the worker test image from the repo root:
  docker run --rm -v "$PWD":/repo streamscale-extraction-worker-test \
    python /repo/testdata/extraction/scripts/gen_fixtures.py
Bombs and other large/hostile inputs are generated at test time instead."""

from __future__ import annotations

import io
import zipfile
from pathlib import Path

import docx
import openpyxl
from docx.opc.constants import RELATIONSHIP_TYPE as RT
from docx.oxml import OxmlElement
from docx.oxml.ns import qn
from PIL import Image, ImageDraw, ImageFont
from pypdf import PdfReader, PdfWriter

OUT = Path(__file__).resolve().parents[1]


def make_pdf(pages: list[str], link: str, title: str, author: str) -> bytes:
    objs: list[bytes] = []

    def add(body: bytes) -> int:
        objs.append(body)
        return len(objs)

    catalog = add(b"")  # placeholder, filled below
    pages_id = add(b"")
    font = add(b"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
    annot = add(b"<< /Type /Annot /Subtype /Link /Rect [72 690 400 715] /Border [0 0 0] "
                b"/A << /S /URI /URI (" + link.encode() + b") >> >>")
    kids = []
    for i, text in enumerate(pages):
        stream = f"BT /F1 18 Tf 72 720 Td ({text}) Tj ET".encode()
        content = add(b"<< /Length " + str(len(stream)).encode() + b" >>\nstream\n" + stream + b"\nendstream")
        annots = f" /Annots [{annot} 0 R]".encode() if i == 0 else b""
        kids.append(add(b"<< /Type /Page /Parent " + str(pages_id).encode() + b" 0 R /MediaBox [0 0 612 792] "
                        b"/Contents " + str(content).encode() + b" 0 R /Resources << /Font << /F1 "
                        + str(font).encode() + b" 0 R >> >>" + annots + b" >>"))
    objs[catalog - 1] = b"<< /Type /Catalog /Pages " + str(pages_id).encode() + b" 0 R >>"
    objs[pages_id - 1] = (b"<< /Type /Pages /Kids [" + b" ".join(f"{k} 0 R".encode() for k in kids)
                          + b"] /Count " + str(len(kids)).encode() + b" >>")
    info = add(f"<< /Title ({title}) /Author ({author}) /CreationDate (D:20261101090000Z) >>".encode())
    out = io.BytesIO()
    out.write(b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
    offsets = []
    for n, body in enumerate(objs, 1):
        offsets.append(out.tell())
        out.write(f"{n} 0 obj\n".encode() + body + b"\nendobj\n")
    xref = out.tell()
    out.write(f"xref\n0 {len(objs) + 1}\n0000000000 65535 f \n".encode())
    for off in offsets:
        out.write(f"{off:010d} 00000 n \n".encode())
    out.write(f"trailer\n<< /Size {len(objs) + 1} /Root {catalog} 0 R /Info {info} 0 R >>\n"
              f"startxref\n{xref}\n%%EOF\n".encode())
    return out.getvalue()


def add_hyperlink(paragraph: docx.text.paragraph.Paragraph, url: str, text: str) -> None:
    r_id = paragraph.part.relate_to(url, RT.HYPERLINK, is_external=True)
    link = OxmlElement("w:hyperlink")
    link.set(qn("r:id"), r_id)
    run = OxmlElement("w:r")
    t = OxmlElement("w:t")
    t.text = text
    run.append(t)
    link.append(run)
    paragraph._p.append(link)


def main() -> None:
    pdf = make_pdf(["StreamScale PDF fixture page one", "Second page about extraction"],
                   "https://example.org/pdf-link", "StreamScale PDF Fixture", "Ada Example")
    (OUT / "sample.pdf").write_bytes(pdf)
    (OUT / "mislabeled.pdf").write_bytes(pdf)  # served as text/html by the e2e fixture server
    w = PdfWriter(clone_from=PdfReader(io.BytesIO(pdf)))
    w.encrypt(user_password="secret", owner_password="owner-secret")
    buf = io.BytesIO()
    w.write(buf)
    (OUT / "encrypted.pdf").write_bytes(buf.getvalue())

    d = docx.Document()
    d.core_properties.title = "StreamScale DOCX Fixture"
    d.core_properties.author = "Ada Example"
    d.add_heading("Quarterly Report", level=1)
    d.add_paragraph("StreamScale extracts paragraphs from Word documents.")
    d.add_heading("Details", level=2)
    p = d.add_paragraph("See ")
    add_hyperlink(p, "https://example.org/docx-link", "the reference")
    table = d.add_table(rows=2, cols=3)
    for r, row in enumerate([["Region", "Events", "Revenue"], ["eu-west-1", "1200", "99.50"]]):
        for c, val in enumerate(row):
            table.cell(r, c).text = val
    buf = io.BytesIO()
    d.save(buf)
    docx_bytes = buf.getvalue()
    (OUT / "sample.docx").write_bytes(docx_bytes)

    # Same document with a DTD injected into word/document.xml (must be rejected).
    src = zipfile.ZipFile(io.BytesIO(docx_bytes))
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
        for info in src.infolist():
            data = src.read(info)
            if info.filename == "word/document.xml":
                data = data.replace(b"?>", b'?><!DOCTYPE w [<!ENTITY x "boom">]>', 1)
            z.writestr(info, data)
    (OUT / "dtd.docx").write_bytes(out.getvalue())

    wb = openpyxl.Workbook()
    wb.properties.title = "StreamScale XLSX Fixture"
    wb.properties.creator = "Ada Example"
    ws = wb.active
    ws.title = "Sales"
    ws.append(["region", "events", "revenue", "day"])
    ws.append(["eu-west-1", 1200, 99.5, "2026-11-01"])
    ws.append(["us-east-1", 3400, 250.25, "2026-11-02"])
    ws["A2"].hyperlink = "https://example.org/xlsx-link"
    ws2 = wb.create_sheet("Notes")
    ws2.append(["note"])
    ws2.append(["second sheet"])
    buf = io.BytesIO()
    wb.save(buf)
    (OUT / "sample.xlsx").write_bytes(buf.getvalue())

    img = Image.new("RGB", (64, 48), (30, 90, 200))
    exif = Image.Exif()
    exif[0x010F] = "StreamScaleCam"  # Make
    exif[0x0110] = "Model X"  # Model
    gps = exif.get_ifd(0x8825)
    gps[1] = "N"
    gps[2] = (48.0, 51.0, 24.0)
    buf = io.BytesIO()
    img.save(buf, "JPEG", exif=exif, quality=80)
    (OUT / "photo.jpg").write_bytes(buf.getvalue())

    ocr = Image.new("L", (900, 160), 255)
    ImageDraw.Draw(ocr).text((30, 40), "STREAMSCALE OCR 42", fill=0, font=ImageFont.load_default(size=72))
    buf = io.BytesIO()
    ocr.save(buf, "PNG")
    (OUT / "ocr.png").write_bytes(buf.getvalue())

    nested = io.BytesIO()
    with zipfile.ZipFile(nested, "w") as z:
        z.writestr("inner.txt", "inner")
    bundle = io.BytesIO()
    with zipfile.ZipFile(bundle, "w", zipfile.ZIP_DEFLATED) as z:
        z.write(OUT / "table.csv", "data/table.csv")
        z.write(OUT / "data.json", "data/data.json")
        z.write(OUT / "article.html", "page.html")
        z.writestr("nested.zip", nested.getvalue())
        z.writestr("report.docx", docx_bytes)
        z.writestr("blob.bin", bytes(range(256)) * 4)
    (OUT / "bundle.zip").write_bytes(bundle.getvalue())

    slip = io.BytesIO()
    with zipfile.ZipFile(slip, "w") as z:
        z.writestr("../evil.txt", "escape attempt")
    (OUT / "zipslip.zip").write_bytes(slip.getvalue())
    print("fixtures written to", OUT)


if __name__ == "__main__":
    main()

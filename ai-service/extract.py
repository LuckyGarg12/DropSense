import io
import os
import shutil
import subprocess
import tempfile
import zipfile
from functools import lru_cache
from pathlib import Path

from docx import Document
from pptx import Presentation
from pptx.enum.shapes import MSO_SHAPE_TYPE as Shape


@lru_cache(maxsize=1)
def engine():
    from rapidocr_onnxruntime import RapidOCR
    return RapidOCR()


def ocr(data):
    from PIL import Image
    import numpy as np
    with Image.open(io.BytesIO(data)) as image:
        if image.width * image.height > 25000000:
            raise ValueError("image too large")
        result, _ = engine()(np.asarray(image.convert("RGB"))[:, :, ::-1].copy())
        return "\n".join(row[1] for row in result or [])


def table_text(table):
    return "\n".join(" | ".join(c.text for c in row.cells) for row in table.rows)


def shapes(items):
    for item in items:
        if item.shape_type == Shape.GROUP:
            yield from shapes(item.shapes)
        elif item.has_text_frame:
            yield item.text
        elif item.has_table:
            yield table_text(item.table)
        elif item.has_chart:
            chart = item.chart
            if chart.has_title and chart.chart_title.has_text_frame:
                yield chart.chart_title.text_frame.text
            for series in chart.series:
                yield series.name or ""
            for plot in chart.plots:
                for category in getattr(plot, "categories", []):
                    yield str(category.label)
        elif item.shape_type == Shape.PICTURE:
            yield ocr(item.image.blob)


def convert(data):
    exe = os.getenv("SOFFICE") or shutil.which("soffice") or r"C:\Program Files\LibreOffice\program\soffice.exe"
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        profile = root / "profile"
        (profile / "user").mkdir(parents=True)
        (profile / "user/registrymodifications.xcu").write_text(
            '<oor:items xmlns:oor="http://openoffice.org/2001/registry">'
            '<item oor:path="/org.openoffice.Office.Common/Security/Scripting">'
            '<prop oor:name="MacroSecurityLevel" oor:op="fuse"><value>3</value></prop>'
            '</item></oor:items>')
        source = root / "deck.ppt"
        source.write_bytes(data)
        subprocess.run([exe, "-env:UserInstallation=" + profile.as_uri(),
                        "--headless", "--norestore", "--convert-to", "pptx",
                        "--outdir", directory, str(source)], timeout=60, check=True)
        return (root / "deck.pptx").read_bytes()


def sections(ext, data):
    if ext == ".ppt":
        data = convert(data)
        ext = ".pptx"
    stream = io.BytesIO(data)
    if ext in (".pptx", ".docx"):
        with zipfile.ZipFile(stream) as archive:
            if sum(x.file_size for x in archive.infolist()) > 200_000_000:
                raise ValueError("expanded document too large")
    if ext == ".pptx":
        for num, slide in enumerate(Presentation(stream).slides, 1):
            text = list(shapes(slide.shapes))
            if slide.has_notes_slide:
                notes = slide.notes_slide.notes_text_frame
                if notes and notes.text:
                    text.append("Notes: " + notes.text)
            yield f"Slide {num}", "\n".join(text)
    elif ext == ".docx":
        doc = Document(stream)
        yield "Document", "\n".join([p.text for p in doc.paragraphs] +
                                     [table_text(t) for t in doc.tables])
    elif ext == ".pdf":
        import pymupdf
        with pymupdf.open(stream=data, filetype="pdf") as doc:
            if doc.needs_pass:
                raise ValueError("encrypted PDF")
            for page in doc:
                text = page.get_text()
                # A tiled watermark can contain hundreds of characters on a scanned page.
                lines = [line.strip() for line in text.splitlines() if line.strip()]
                repeated = len(lines) >= 4 and len(set(lines)) * 4 <= len(lines)
                if len(text.strip()) < 30 or repeated:
                    scale = min(2, 3600 / max(page.rect.width, page.rect.height))
                    scanned = ocr(page.get_pixmap(matrix=pymupdf.Matrix(scale, scale)).tobytes())
                    if repeated and scanned.strip():
                        text = scanned
                    else:
                        text += "\n" + scanned
                yield f"Page {page.number+1}", text
    elif ext in (".png", ".jpg", ".jpeg", ".webp"):
        yield "Image", ocr(data)
    elif ext in (".txt", ".md", ".json", ".csv"):
        yield "Text", data.decode("utf-8-sig")
    else:
        raise ValueError("unsupported format")

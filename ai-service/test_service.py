import hashlib
import io
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest.mock import patch

import grpc
from pptx import Presentation
from pptx.util import Inches
from server import Service, pb, rpc
from extract import sections


class DeckTest(unittest.TestCase):
    def setUp(self):
        deck = Presentation()
        slide = deck.slides.add_slide(deck.slide_layouts[5])
        slide.shapes.title.text = "Networks"
        slide.notes_slide.notes_text_frame.text = "TCP"
        slide.shapes.add_table(1, 1, 0, 0, Inches(2), Inches(1)).table.cell(0, 0).text = "Protocol"
        deck.slides.add_slide(deck.slide_layouts[5]).shapes.title.text = "Routing"
        buf = io.BytesIO()
        deck.save(buf)
        self.data = buf.getvalue()

    def test_legacy(self):
        with patch("extract.convert", return_value=self.data):
            slides = list(sections(".ppt", b"test"))
        self.assertEqual(slides[1], ("Slide 2", "Routing"))
        self.assertIn("Protocol", slides[0][1])
        self.assertIn("TCP", slides[0][1])

    @patch("server.structured", return_value=dict(summary="Networks", tags=["TCP"]))
    @patch("server.vectors", side_effect=lambda texts: [pb.Vector(model="test", values=[1]*768) for _ in texts])
    def test_rpc(self, *_):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "demo.pptx"
            path.write_bytes(self.data)
            server = grpc.server(ThreadPoolExecutor(1))
            rpc.add_AIServiceServicer_to_server(Service(Path(root)), server)
            port = server.add_insecure_port("127.0.0.1:0")
            server.start()
            try:
                with grpc.insecure_channel(f"127.0.0.1:{port}") as channel:
                    result = rpc.AIServiceStub(channel).AnalyzeFile(
                        pb.File(path=str(path), sha=hashlib.sha256(self.data).hexdigest()), timeout=10)
                    self.assertEqual(result.chunks[1].location, "Slide 2")
                    self.assertIn("TCP", result.chunks[0].content)
            finally:
                server.stop(0).wait()

class PDFTest(unittest.TestCase):
    @patch("extract.ocr", return_value="Computer Networks")
    def test_watermark(self, read):
        import pymupdf
        with pymupdf.open() as doc:
            page = doc.new_page()
            page.insert_text((50, 50), "watermark.example\n" * 10)
            data = doc.tobytes()
        self.assertEqual(list(sections(".pdf", data)), [("Page 1", "Computer Networks")])
        read.assert_called_once()

class ProposalTest(unittest.TestCase):
    @patch("server.structured")
    def test_purpose_over_incidental_skills(self, generate):
        generate.return_value = dict(document_type="resume", purpose="employment",
                                     routes=[dict(parent="Academics", topic="Machine Learning")])
        proposals = Service(Path.cwd()).ProposeRoutes(pb.Query(text='{"title":"Resume"}'), None)
        self.assertEqual([(r.parent, r.topic) for r in proposals.routes], [("Career", "Resumes")])

    @patch("server.structured")
    def test_peer_and_course_candidates(self, generate):
        generate.side_effect = [dict(document_type="academic", purpose="study", routes=[]),
                                dict(subject="Physical Chemistry")]
        proposals = Service(Path.cwd()).ProposeRoutes(
            pb.Query(text='{"title":"Thermodynamics-unit3"}', passages=["Heat", "Entropy"]), None)
        self.assertTrue(proposals.routes[0].shared)
        self.assertEqual([r.topic for r in proposals.routes], ["Physical Chemistry", "Thermodynamics"])

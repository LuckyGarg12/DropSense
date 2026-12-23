"""Opt-in live check. Requires local Ollama, both models and a built CLI."""
import os
import subprocess
import tempfile
from pathlib import Path

import grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc
from pptx import Presentation
from server import Service, rpc
from concurrent.futures import ThreadPoolExecutor


def main():
    binary = Path(__file__).resolve().parents[1] / "build" / (
        "dropsense.exe" if os.name == "nt" else "dropsense")
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        source = root / "source"
        source.mkdir()
        folder = root / "DropSenseView/Documents/Academics/Computer Networks"
        folder.mkdir(parents=True)
        deck = Presentation()
        slide = deck.slides.add_slide(deck.slide_layouts[0])
        slide.shapes.title.text = "Computer Networks: TCP congestion control"
        slide.placeholders[1].text = "TCP slow start doubles the congestion window each round trip."
        slide.notes_slide.notes_text_frame.text = "For the network lab use port 47123."
        path = source / "lecture.pptx"
        deck.save(path)
        original = path.read_bytes()
        server = grpc.server(ThreadPoolExecutor(max_workers=2), options=[("grpc.so_reuseport", 0)])
        rpc.add_AIServiceServicer_to_server(Service(source), server)
        check = health.HealthServicer()
        health_pb2_grpc.add_HealthServicer_to_server(check, server)
        check.set("", health_pb2.HealthCheckResponse.SERVING)
        port = server.add_insecure_port("127.0.0.1:0")
        server.start()

        def run(*args):
            out = subprocess.check_output([binary, *args, "--ai-port", str(port)], cwd=root,
                                          timeout=450, encoding="utf8")
            print(out, flush=True)
            return out

        try:
            run("index", "--source", str(source))
            status = run("index", "--status")
            print([str(p.relative_to(root)) for p in root.rglob("*.pptx")], flush=True)
            hits = run("search", "transport layer throughput")
            answer = run("ask", "Which port should I use for the network lab?")
            assert "INDEXED 1" in status and path.read_bytes() == original
            assert str(path) in hits and "47123" not in hits and "Slide 1" not in hits
            assert "47123" in answer.split("Sources")[0] and "[1]" in answer.split("Sources")[0]
            assert "Slide 1" in answer
            assert (folder / path.name).is_symlink(), "existing topic folder was not reused"
        finally:
            server.stop(0).wait()


if __name__ == "__main__":
    main()

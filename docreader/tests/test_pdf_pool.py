"""Real spawn workers and local gRPC. No timing comparison between PDF jobs."""

import base64
import gc
import multiprocessing
import os
import tempfile
import time
import tracemalloc
import unittest
from dataclasses import replace
from pathlib import Path
from unittest.mock import patch

import grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc

from docreader import config, main
from docreader.parser import pdf_parser
from docreader.parser.pdf_parser import PDFParser, PDFScannedParser
from docreader.parser.pdf_pool import PDFPool
from docreader.parser.registry import registry
from docreader.proto import docreader_pb2 as pb, docreader_pb2_grpc as rpc
from docreader.tests.test_docreader_memory import _scanned_pdf as _padded_pdf
from docreader.tests.test_docreader_stream import _scanned_pdf


def _probe_large_inputs(path):
    # bytes are not GC-tracked. Trace live allocations in the same process
    # across multiple parses, without letting automatic GC hide a leak.
    size = os.path.getsize(path)
    parser = PDFParser(file_name="scan.pdf", pdf_force_scanned=False)
    parser.parse_into_text(_padded_pdf())
    gc.collect()
    gc.disable()
    tracemalloc.start()
    try:
        retained = []
        for parse in (parser.parse_into_text, parser._prepare_stream) * 3:
            pdf_parser._parse_from_path(parse, path)
            snapshot = tracemalloc.take_snapshot()
            retained.append(sum(t.size >= size for t in snapshot.traces))
        return os.getpid(), tracemalloc.get_traced_memory()[1], retained
    finally:
        tracemalloc.stop()
        gc.enable()


class _PausedParser(PDFParser):
    def __init__(self, gate, **kwargs):
        super().__init__(**kwargs)
        self.gate = Path(gate)

    def _route_locked(self, *args, **kwargs):
        # This is inside the PDFium critical section. Both markers must exist
        # before either worker is released, impossible with one shared lock.
        if multiprocessing.get_start_method() != "spawn":
            raise AssertionError("expected spawn")
        (self.gate / f"{os.getpid()}.ready").touch()
        deadline = time.monotonic() + 30
        while not (self.gate / "release").exists():
            if time.monotonic() > deadline:
                raise TimeoutError("PDF gate was not released")
            time.sleep(0.02)
        return super()._route_locked(*args, **kwargs)


class _CrashingParser(PDFParser):
    def _route_locked(self, *args, **kwargs):
        if multiprocessing.parent_process() is None:
            raise AssertionError("expected isolated worker")
        os._exit(7)


class PDFPoolTest(unittest.TestCase):
    def service(self):
        cfg = replace(main.CONFIG, grpc_max_workers=2, pdf_process_workers=2)
        with patch.object(main, "CONFIG", cfg):
            service = main.DocReaderServicer()
        self.addCleanup(service.close)
        return service

    def test_repeated_large_pdfs_release_raw_bytes_in_worker(self):
        service = self.service()
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "scan.pdf"
            path.write_bytes(_padded_pdf(8 << 20))
            pid, peak, retained = service._pdf_pool.run(_probe_large_inputs, path)
            self.assertNotEqual(pid, os.getpid())
            self.assertGreaterEqual(peak, path.stat().st_size)
            self.assertEqual(retained, [0] * 6)

    def test_worker_cleanup_on_failed_parse_and_render(self):
        def fail(data):
            raise ValueError("invalid input")

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "invalid.pdf"
            path.write_bytes(b"x" * (4 << 20))
            with (
                patch("docreader.utils.request_memory.gc.collect") as collect,
                patch("docreader.utils.request_memory._malloc_trim") as trim,
            ):
                with self.assertRaisesRegex(ValueError, "invalid input"):
                    pdf_parser._parse_from_path(fail, path)
                collect.assert_called_once_with()
                trim.assert_called_once_with(0)
                with patch.object(pdf_parser, "_iter_scanned_pages_serial_batch", side_effect=OSError):
                    with self.assertRaises(OSError):
                        pdf_parser._render_batch(str(path))
                self.assertEqual(collect.call_count, 2)
                self.assertEqual(trim.call_count, 2)

    def test_parallel_pdf_workers_leave_markdown_metadata_and_health_responsive(self):
        service = self.service()
        executor = main.RequestThreadPoolExecutor(max_workers=1)
        self.addCleanup(executor.shutdown)
        server = grpc.server(executor)
        rpc.add_DocReaderServicer_to_server(service, server)
        health_pb2_grpc.add_HealthServicer_to_server(health.HealthServicer(), server)
        port = server.add_insecure_port("127.0.0.1:0")
        server.start()
        self.addCleanup(lambda: server.stop(0).wait())
        channel = grpc.insecure_channel(f"127.0.0.1:{port}")
        self.addCleanup(channel.close)
        client = rpc.DocReaderStub(channel)
        with tempfile.TemporaryDirectory() as directory, patch.dict(
            registry._engines["builtin"], {"pdf": _PausedParser}
        ):
            gate = Path(directory)
            request = pb.ReadRequest(file_name="scan.PDF", file_content=_scanned_pdf())
            request.config.parser_engine_overrides.update(
                {"gate": directory, "pdf_force_scanned": "false"}
            )
            unary = client.Read.future(request, timeout=60)
            stream = client.ReadStream(request, timeout=60)
            try:
                deadline = time.monotonic() + 30
                while len(list(gate.glob("*.ready"))) < 2 and time.monotonic() < deadline:
                    time.sleep(0.05)
                pids = {int(p.stem) for p in gate.glob("*.ready")}
                self.assertEqual(len(pids), 2)
                self.assertNotIn(os.getpid(), pids)
                for method in ("Read", "ReadStream"):
                    with self.subTest(method=method):
                        with self.assertRaises(grpc.RpcError) as caught:
                            if method == "Read":
                                client.Read(request, timeout=3)
                            else:
                                # The very first recv must fail, before any metadata.
                                next(client.ReadStream(request, timeout=3))
                        self.assertEqual(caught.exception.code(), grpc.StatusCode.RESOURCE_EXHAUSTED)
                        self.assertIn(main._PDF_BUSY, caught.exception.details())
                markdown = pb.ReadRequest(file_name="note.md", file_content=b"# Hello")
                self.assertIn("Hello", client.Read(markdown, timeout=3).markdown_content)
                with (
                    patch("docreader.utils.request_memory.gc.collect") as collect,
                    patch("docreader.utils.request_memory._malloc_trim") as trim,
                ):
                    engines = client.ListEngines(pb.ListEnginesRequest(), timeout=3)
                    self.assertTrue(engines.engines)
                    client.GetInfo(pb.GetInfoRequest(), timeout=3)
                    status = health_pb2_grpc.HealthStub(channel).Check(
                        health_pb2.HealthCheckRequest(), timeout=3
                    )
                    self.assertEqual(status.status, health_pb2.HealthCheckResponse.SERVING)
                    collect.assert_not_called()
                    trim.assert_not_called()
                self.assertFalse(unary.done())
            finally:
                (gate / "release").touch()
            result = unary.result(timeout=20)
            frames = list(stream)
            self.assertFalse(result.error, result.error)
            self.assertEqual(frames[0].meta.image_count, 2)
            self.assertEqual(frames[0].meta.markdown_content, result.markdown_content)
            self.assertEqual(frames[0].meta.source_blocks, result.source_blocks)
            self.assertEqual([f.image for f in frames[1:]], list(result.image_refs))

        server.stop(0).wait()
        service.close()
        self.assertTrue(pids.isdisjoint(p.pid for p in multiprocessing.active_children()))
        with self.assertRaisesRegex(RuntimeError, "closed"):
            service._pdf_pool.run(os.getpid)

    def test_worker_death_fails_only_current_generation(self):
        service = self.service()
        request = pb.ReadRequest(file_name="example.pdf", file_content=_scanned_pdf(1))
        request.config.parser_engine_overrides["pdf_force_scanned"] = "false"
        with (
            patch.dict(registry._engines["builtin"], {"pdf": _CrashingParser}),
            patch.object(
                pdf_parser, "_unlink_pdf_temp_file", wraps=pdf_parser._unlink_pdf_temp_file
            ) as unlink,
        ):
            failed = service.Read(request, None)
        self.assertIn("PDF worker exited unexpectedly", failed.error)
        unlink.assert_called_once()
        self.assertFalse(Path(unlink.call_args.args[0]).exists())
        recovered = service.Read(request, None)
        self.assertFalse(recovered.error, recovered.error)
        self.assertEqual(len(recovered.image_refs), 1)

    def test_recycle_between_stream_batches_and_scanned_parser_parity(self):
        pool = PDFPool(replace(main.CONFIG, pdf_process_workers=2, pdf_max_tasks_per_child=2))
        self.addCleanup(pool.close)
        parser = PDFScannedParser(file_name="scan.pdf")
        data = _scanned_pdf(5)
        with pool.bind():
            before = pool.run(os.getpid)
            document = parser.parse_into_text(data)
            with parser.parse_stream(data) as stream:
                self.assertEqual(stream.document.content, document.content)
                self.assertEqual(stream.document.metadata, document.metadata)
                self.assertEqual(stream.image_count, 5)
                self.assertEqual(
                    [(img.ref_path, img.image_data) for img in stream.images],
                    [(path, base64.b64decode(data)) for path, data in document.images.items()],
                )
            self.assertNotEqual(before, pool.run(os.getpid))

    def test_configuration_and_disabled_pool(self):
        with patch.dict(os.environ, clear=True), patch("os.cpu_count", return_value=1):
            self.assertEqual(config.load_config().pdf_process_workers, 2)
            with patch("os.cpu_count", return_value=64):
                self.assertEqual(config.load_config().pdf_process_workers, 4)
            self.assertEqual(config.load_config().pdf_max_tasks_per_child, 32)
            os.environ["DOCREADER_PDF_MAX_TASKS_PER_CHILD"] = "7"
            self.assertEqual(config.load_config().pdf_max_tasks_per_child, 7)
            for workers in (0, 1):
                os.environ["DOCREADER_PDF_PROCESS_WORKERS"] = str(workers)
                os.environ["DOCREADER_PDF_MAX_TASKS_PER_CHILD"] = "0"
                cfg = config.load_config()
                self.assertEqual(cfg.pdf_process_workers, workers)
                self.assertEqual(cfg.pdf_max_tasks_per_child, 32)
                pool = PDFPool(cfg)
                with pool.bind(), patch("docreader.parser.pdf_pool.ProcessPoolExecutor") as ctor:
                    parser = PDFParser(file_name="scan.pdf", pdf_force_scanned=True)
                    self.assertEqual(len(parser.parse_into_text(_scanned_pdf()).images), 2)
                    with parser.parse_stream(_scanned_pdf()) as stream:
                        self.assertEqual(len(list(stream.images)), 2)
                    ctor.assert_not_called()
                pool.close()

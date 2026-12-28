"""Service-owned PDFium workers. Direct parser calls have no bound pool."""

import multiprocessing
import threading
from concurrent.futures import ProcessPoolExecutor
from concurrent.futures.process import BrokenProcessPool
from contextlib import contextmanager
from contextvars import ContextVar

from docreader.config import DocReaderConfig
from docreader.parser.concurrency import parser_worker_limit

current_pool = ContextVar("pdf_pool", default=None)
_in_worker = False
_render_slots = None


def _init_worker(render_slots):
    global _in_worker, _render_slots
    _in_worker = True
    _render_slots = render_slots


def allow_page_pool() -> bool:
    # Never multiply the service's worker budget by per-document parallelism.
    return not _in_worker and current_pool.get() is None


def render_limit(max_workers: int):
    # The old thread semaphore alone would allow max_workers *per process*.
    if _render_slots is not None:
        return _render_slots
    return parser_worker_limit("pdf_render", max_workers)


class PDFPool:
    def __init__(self, config: DocReaderConfig):
        self._config = config
        self._lock = threading.Lock()
        # Bound submitted work as well as process count. In particular, avoid
        # queuing more jobs in the 3.13 executor while its children recycle.
        self._capacity = threading.BoundedSemaphore(max(1, config.pdf_process_workers))
        self._executor = None
        self._closed = False

    @contextmanager
    def bind(self):
        # Keep the pool out of parser overrides (supplied by the client) and
        # out of pickled parser instances, including engine fallback calls.
        token = current_pool.set(self)
        try:
            yield
        finally:
            current_pool.reset(token)

    @property
    def enabled(self):
        return self._config.pdf_process_workers > 1 and not _in_worker

    def _create_executor(self):
        ctx = multiprocessing.get_context("spawn")
        limit = self._config.pdf_render_max_workers
        slots = ctx.BoundedSemaphore(limit) if limit > 0 else None
        return ProcessPoolExecutor(
            max_workers=self._config.pdf_process_workers,
            mp_context=ctx,
            max_tasks_per_child=self._config.pdf_max_tasks_per_child,
            initializer=_init_worker,
            initargs=(slots,),
        )

    def run(self, fn, *args):
        with self._capacity:
            executor = None
            try:
                with self._lock:
                    if self._closed:
                        raise RuntimeError("PDF process pool is closed")
                    if self._executor is None:
                        self._executor = self._create_executor()
                    executor = self._executor
                    future = executor.submit(fn, *args)
                return future.result()
            except BrokenProcessPool as exc:
                # Several callers may observe the same crash. Retire only their
                # generation, including any semaphore held by the crashed child.
                with self._lock:
                    if executor is not None and self._executor is executor:
                        self._executor = None
                        executor.shutdown(wait=True, cancel_futures=True)
                raise RuntimeError("PDF worker exited unexpectedly") from exc

    def close(self):
        with self._lock:
            self._closed = True
            if self._executor is not None:
                self._executor.shutdown(wait=True, cancel_futures=True)
                self._executor = None

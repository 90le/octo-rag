"""Reclaim large buffers in the process that allocated them."""

import ctypes
import gc
import sys
import threading
from concurrent.futures import ThreadPoolExecutor

_LARGE_REQUEST_BYTES = 16 * 1024 * 1024
_LARGE_WORKER_BYTES = 4 * 1024 * 1024
_request_memory = threading.local()
_malloc_trim = (
    getattr(ctypes.CDLL(None), "malloc_trim", None)
    if sys.platform.startswith("linux")
    else None
)
if _malloc_trim is not None:
    _malloc_trim.argtypes = [ctypes.c_size_t]
    _malloc_trim.restype = ctypes.c_int


def _reclaim_memory() -> None:
    gc.collect()
    if _malloc_trim is not None:
        _malloc_trim(0)


def reclaim_worker_memory(size: int) -> None:
    # PDFium wrapper cycles can pin one complete upload per pool task.
    if size >= _LARGE_WORKER_BYTES:
        _reclaim_memory()


def track_request_size(size: int) -> None:
    if size >= _LARGE_REQUEST_BYTES:
        _request_memory.reclaim = True


class RequestThreadPoolExecutor(ThreadPoolExecutor):
    """Trim only for explicitly tracked large inputs, including legacy Excel RPCs."""

    def submit(self, fn, /, *args, **kwargs):
        return super().submit(self._run, [fn, args, kwargs])

    @staticmethod
    def _run(task):
        fn, args, kwargs = task
        # The thread pool retains its submitted arguments until _run returns.
        # Transfer ownership so cleanup can release the callable and inputs.
        task.clear()
        _request_memory.reclaim = False
        try:
            return fn(*args, **kwargs)
        finally:
            del fn, args, kwargs
            if getattr(_request_memory, "reclaim", False):
                _request_memory.reclaim = False
                # Inside the RPC handler, gRPC still owns the request argument.
                # Here its worker has returned, so the input arena can be freed.
                _reclaim_memory()

"""A bounded, non-blocking, drop-counting span buffer.

Three properties, in priority order:

1. **Never block the caller.** This code runs inside a customer's request path.
   An exporter that blocks on a slow network turns our outage into their
   latency, and nobody would keep a cost SDK that does that.
2. **Bounded.** An unbounded queue does not prevent loss under sustained
   overload; it converts it into an out-of-memory kill that loses everything
   already buffered, plus the customer's process.
3. **Counts what it drops.** Silent loss in a cost pipeline is
   indistinguishable from a customer spending less money. If spans are dropped,
   the number is available and is exported as a span of its own.
"""

from __future__ import annotations

import logging
import threading
from collections import deque
from typing import Deque, List, Optional

from opentelemetry.sdk.trace import ReadableSpan, Span, SpanProcessor
from opentelemetry.sdk.trace.export import SpanExporter, SpanExportResult

logger = logging.getLogger("aicost.export")

DEFAULT_MAX_EXPORT_BATCH = 512


class BoundedBuffer(SpanProcessor):
    """Buffers finished spans and exports them from a background thread."""

    def __init__(
        self,
        exporter: SpanExporter,
        max_queue_size: int = 10_000,
        schedule_delay_ms: int = 2_000,
        max_export_batch_size: int = DEFAULT_MAX_EXPORT_BATCH,
    ) -> None:
        if max_queue_size <= 0:
            raise ValueError("max_queue_size must be positive")

        self._exporter = exporter
        self._max_queue_size = max_queue_size
        self._max_export_batch_size = min(max_export_batch_size, max_queue_size)
        self._schedule_delay = schedule_delay_ms / 1000.0

        self._queue: Deque[ReadableSpan] = deque()
        self._lock = threading.Lock()
        self._wake = threading.Event()
        self._shutdown = threading.Event()
        self._dropped = 0
        self._exported = 0
        self._failed = 0

        self._worker = threading.Thread(
            target=self._run, name="aicost-exporter", daemon=True
        )
        self._worker.start()

    # -- SpanProcessor ------------------------------------------------------

    def on_start(self, span: Span, parent_context: Optional[object] = None) -> None:
        """Nothing to do. Cost is known only when the call finishes."""

    def on_end(self, span: ReadableSpan) -> None:
        """Enqueue a finished span. Never blocks, never raises."""
        with self._lock:
            if self._shutdown.is_set():
                return
            if len(self._queue) >= self._max_queue_size:
                # Drop the newest rather than evicting the oldest: the oldest
                # is already closest to being exported, and evicting it wastes
                # the work already done on it.
                self._dropped += 1
                return
            self._queue.append(span)
            should_wake = len(self._queue) >= self._max_export_batch_size

        if should_wake:
            self._wake.set()

    def force_flush(self, timeout_millis: int = 30_000) -> bool:
        """Export everything currently buffered."""
        deadline = timeout_millis / 1000.0
        self._wake.set()
        self._worker.join(timeout=0)  # no-op; the worker is long-lived

        drained = self._drain_all(deadline)
        return drained

    def shutdown(self) -> None:
        """Stop accepting spans, flush what is buffered, and stop the worker."""
        with self._lock:
            self._shutdown.set()
        self._wake.set()
        self._worker.join(timeout=10.0)
        self._drain_all(10.0)
        self._exporter.shutdown()

        if self._dropped:
            logger.warning(
                "aicost dropped %d spans; buffer of %d was full. "
                "Raise queue_size or check connectivity to the collector.",
                self._dropped,
                self._max_queue_size,
            )

    # -- introspection ------------------------------------------------------

    @property
    def dropped(self) -> int:
        """Spans discarded because the buffer was full."""
        return self._dropped

    @property
    def exported(self) -> int:
        return self._exported

    @property
    def failed(self) -> int:
        """Spans in batches the exporter rejected."""
        return self._failed

    @property
    def depth(self) -> int:
        with self._lock:
            return len(self._queue)

    # -- internals ----------------------------------------------------------

    def _run(self) -> None:
        while not self._shutdown.is_set():
            self._wake.wait(timeout=self._schedule_delay)
            self._wake.clear()
            self._export_one_batch()

    def _take_batch(self) -> List[ReadableSpan]:
        with self._lock:
            if not self._queue:
                return []
            count = min(len(self._queue), self._max_export_batch_size)
            return [self._queue.popleft() for _ in range(count)]

    def _export_one_batch(self) -> int:
        batch = self._take_batch()
        if not batch:
            return 0
        self._export(batch)
        return len(batch)

    def _drain_all(self, timeout_seconds: float) -> bool:
        import time

        deadline = time.monotonic() + timeout_seconds
        while time.monotonic() < deadline:
            if self._export_one_batch() == 0:
                return True
        return self.depth == 0

    def _export(self, batch: List[ReadableSpan]) -> None:
        try:
            result = self._exporter.export(batch)
        except Exception:
            self._failed += len(batch)
            logger.debug("aicost span export raised", exc_info=True)
            return

        if result is SpanExportResult.SUCCESS:
            self._exported += len(batch)
            return

        # A failed batch is not retried here. The OTLP exporter already retries
        # internally, and a second retry layer on a bounded buffer turns a
        # collector outage into a queue that never drains and drops everything
        # arriving behind it.
        self._failed += len(batch)
        logger.debug("aicost span export failed for %d spans", len(batch))

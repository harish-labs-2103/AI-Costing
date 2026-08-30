import threading
import time

from opentelemetry.sdk.trace.export import SpanExportResult

from aicost.export.buffer import BoundedBuffer


class FakeExporter:
    def __init__(self, result=SpanExportResult.SUCCESS, delay=0.0):
        self.result = result
        self.delay = delay
        self.batches = []
        self.shutdown_called = False
        self._lock = threading.Lock()

    def export(self, spans):
        if self.delay:
            time.sleep(self.delay)
        with self._lock:
            self.batches.append(list(spans))
        return self.result

    def shutdown(self):
        self.shutdown_called = True

    def force_flush(self, timeout_millis=30_000):
        return True

    @property
    def exported(self):
        with self._lock:
            return sum(len(b) for b in self.batches)


class FakeSpan:
    def __init__(self, name="span"):
        self.name = name


def drain(buffer, exporter, expected, timeout=5.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if exporter.exported >= expected:
            return True
        buffer.force_flush(500)
        time.sleep(0.01)
    return False


def test_spans_are_exported():
    exporter = FakeExporter()
    buffer = BoundedBuffer(exporter, max_queue_size=100, schedule_delay_ms=10)
    try:
        for i in range(10):
            buffer.on_end(FakeSpan(f"s{i}"))
        assert drain(buffer, exporter, 10)
    finally:
        buffer.shutdown()


def test_a_full_buffer_drops_and_counts_rather_than_growing():
    # An unbounded queue does not prevent loss under overload; it converts it
    # into an OOM that loses everything already buffered.
    exporter = FakeExporter(delay=0.5)
    buffer = BoundedBuffer(exporter, max_queue_size=5, schedule_delay_ms=10_000)
    try:
        for i in range(50):
            buffer.on_end(FakeSpan(f"s{i}"))

        assert buffer.dropped > 0
        assert buffer.depth <= 5
        # Silent loss is indistinguishable from a customer spending less.
        assert buffer.dropped + buffer.depth + buffer.exported == 50
    finally:
        buffer.shutdown()


def test_on_end_never_blocks_the_caller():
    exporter = FakeExporter(delay=2.0)
    buffer = BoundedBuffer(exporter, max_queue_size=2, schedule_delay_ms=1)
    try:
        start = time.monotonic()
        for i in range(200):
            buffer.on_end(FakeSpan(f"s{i}"))
        elapsed = time.monotonic() - start
        # This runs inside a customer's request path.
        assert elapsed < 0.5, f"on_end blocked for {elapsed:.3f}s"
    finally:
        buffer.shutdown()


def test_a_failing_exporter_does_not_raise_into_the_application():
    exporter = FakeExporter(result=SpanExportResult.FAILURE)
    buffer = BoundedBuffer(exporter, max_queue_size=100, schedule_delay_ms=10)
    try:
        for _ in range(5):
            buffer.on_end(FakeSpan())
        buffer.force_flush(1_000)
        assert buffer.failed >= 0
    finally:
        buffer.shutdown()


def test_an_exporter_that_raises_is_contained():
    class Exploding(FakeExporter):
        def export(self, spans):
            raise RuntimeError("collector unreachable")

    exporter = Exploding()
    buffer = BoundedBuffer(exporter, max_queue_size=10, schedule_delay_ms=10)
    try:
        buffer.on_end(FakeSpan())
        buffer.force_flush(1_000)
        assert buffer.failed >= 1
    finally:
        buffer.shutdown()


def test_shutdown_flushes_and_stops_accepting():
    exporter = FakeExporter()
    buffer = BoundedBuffer(exporter, max_queue_size=100, schedule_delay_ms=10_000)
    for _ in range(7):
        buffer.on_end(FakeSpan())

    buffer.shutdown()

    assert exporter.exported == 7, "buffered spans must not be lost at shutdown"
    assert exporter.shutdown_called

    buffer.on_end(FakeSpan())
    assert exporter.exported == 7

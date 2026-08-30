"""Instrumentation against a stand-in provider client.

The real OpenAI and Anthropic packages are optional dependencies, and pointing
tests at a live API would make them slow, flaky and expensive. What matters
here is the wrapping machinery: that it produces exactly one span, that it does
not swallow the caller's exception, that a stream's span ends when the stream
does, and that uninstall really restores the original method.
"""

import sys
import types

import pytest
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from aicost import _wire, context
from aicost.instrumentation import _registry
from aicost.redaction import Redactor


class FakeUsage(dict):
    pass


class FakeCompletions:
    """Mimics openai.resources.chat.completions.Completions."""

    def create(self, **kwargs):
        if kwargs.get("fail"):
            raise ValueError("upstream refused")
        if kwargs.get("stream"):
            return FakeStream(kwargs["model"])
        return {
            "model": kwargs["model"] + "-2024-08-06",
            "usage": {
                "prompt_tokens": 1_000,
                "completion_tokens": 500,
                "prompt_tokens_details": {"cached_tokens": 200},
            },
        }


class FakeStream:
    def __init__(self, model):
        self._chunks = [
            {"model": model, "choices": [{"delta": {"content": "hi"}}], "usage": None},
            {"model": model, "choices": [{"finish_reason": "stop"}], "usage": None},
            {
                "model": model,
                "choices": [],
                "usage": {"prompt_tokens": 300, "completion_tokens": 40,
                          "prompt_tokens_details": {"cached_tokens": 0}},
            },
        ]

    def __iter__(self):
        return iter(self._chunks)

    def close(self):
        return None


@pytest.fixture
def instrumented(monkeypatch):
    """Install a fake provider module and instrument it."""
    module = types.ModuleType("openai.resources.chat.completions")
    module.Completions = FakeCompletions
    monkeypatch.setitem(sys.modules, "openai.resources.chat.completions", module)

    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    tracer = provider.get_tracer("test")

    adapter = _registry.Adapter(
        name="openai",
        module="openai.resources.chat.completions",
        classes=("Completions",),
        method="create",
        request_attributes=_registry.openai_adapter.request_attributes,
        response_attributes=_registry.openai_adapter.response_attributes,
        collector=_registry.openai_adapter.StreamCollector,
    )
    monkeypatch.setattr(_registry, "ADAPTERS", (adapter,))

    installed = _registry.install(tracer, Redactor("metadata"))
    assert installed == ["openai"]

    yield FakeCompletions(), exporter

    _registry.uninstall()


def test_one_call_produces_exactly_one_span(instrumented):
    client, exporter = instrumented
    client.create(model="gpt-4o", messages=[])

    spans = exporter.get_finished_spans()
    assert len(spans) == 1

    attrs = dict(spans[0].attributes)
    assert attrs[_wire.SYSTEM] == "openai"
    assert attrs[_wire.REQUEST_MODEL] == "gpt-4o"
    assert attrs[_wire.RESPONSE_MODEL] == "gpt-4o-2024-08-06"
    assert attrs[_wire.USAGE_INPUT_TOKENS] == 800   # 1000 prompt - 200 cached
    assert attrs[_wire.USAGE_CACHE_READ] == 200
    assert attrs[_wire.USAGE_OUTPUT_TOKENS] == 500


def test_installing_twice_does_not_double_instrument(instrumented):
    client, exporter = instrumented
    _registry.install(exporter, Redactor("metadata"))  # second init()

    client.create(model="gpt-4o", messages=[])
    assert len(exporter.get_finished_spans()) == 1, "two spans per call doubles every number"


def test_attribution_from_context_lands_on_the_span(instrumented):
    client, exporter = instrumented
    with context.scope(agent_id="research", customer_id="cust-42"):
        client.create(model="gpt-4o", messages=[])

    attrs = dict(exporter.get_finished_spans()[0].attributes)
    assert attrs[_wire.AGENT_ID] == "research"
    assert attrs[_wire.CUSTOMER_ID] == "cust-42"


def test_the_callers_exception_is_not_swallowed(instrumented):
    client, exporter = instrumented
    with pytest.raises(ValueError, match="upstream refused"):
        client.create(model="gpt-4o", messages=[], fail=True)

    span = exporter.get_finished_spans()[0]
    assert dict(span.attributes)["error.type"] == "ValueError"


def test_a_streaming_span_ends_when_the_stream_does(instrumented):
    client, exporter = instrumented
    stream = client.create(model="gpt-4o", messages=[], stream=True)

    # The call has returned but the response is not finished, and neither are
    # its token counts.
    assert exporter.get_finished_spans() == ()

    chunks = list(stream)
    assert len(chunks) == 3

    spans = exporter.get_finished_spans()
    assert len(spans) == 1
    attrs = dict(spans[0].attributes)
    assert attrs[_wire.STREAMING] is True
    assert attrs[_wire.USAGE_INPUT_TOKENS] == 300
    assert attrs[_wire.USAGE_OUTPUT_TOKENS] == 40


def test_an_abandoned_stream_still_records_what_it_cost(instrumented):
    client, exporter = instrumented
    stream = client.create(model="gpt-4o", messages=[], stream=True)
    iterator = iter(stream)
    next(iterator)
    stream.close()

    assert len(exporter.get_finished_spans()) == 1


def test_uninstall_restores_the_original_method(instrumented):
    _client, _exporter = instrumented
    _registry.uninstall()

    assert FakeCompletions.create.__qualname__.startswith("FakeCompletions")
    assert _registry.installed() == []

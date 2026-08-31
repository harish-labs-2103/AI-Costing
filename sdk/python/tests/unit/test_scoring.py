"""Scoring: the inline path and the asynchronous one."""

import pytest
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from aicost import _wire
from aicost.scoring import BOOLEAN, CATEGORICAL, NUMERIC, Score, _infer_kind, score


@pytest.fixture
def recorded():
    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    return provider.get_tracer("test"), exporter


def test_score_attaches_to_the_open_span(recorded):
    tracer, exporter = recorded
    with tracer.start_as_current_span("chat gpt-4o"):
        score("helpfulness", 0.82, source="model")

    attrs = dict(exporter.get_finished_spans()[0].attributes)
    assert attrs["aicost.score.helpfulness"] == "0.82"
    assert attrs["aicost.score.helpfulness.kind"] == NUMERIC
    assert attrs["aicost.score.helpfulness.source"] == "model"


def test_boolean_scores_carry_as_words_the_server_understands(recorded):
    tracer, exporter = recorded
    with tracer.start_as_current_span("chat"):
        score("schema_valid", True)
        score("refused", False)

    attrs = dict(exporter.get_finished_spans()[0].attributes)
    assert attrs["aicost.score.schema_valid"] == "true"
    assert attrs["aicost.score.schema_valid.kind"] == BOOLEAN
    assert attrs["aicost.score.refused"] == "false"


def test_bool_is_not_classified_as_numeric():
    # bool subclasses int in Python. Checking int first would make every
    # pass/fail a numeric score and lose the pass rate.
    assert _infer_kind(True) == BOOLEAN
    assert _infer_kind(1) == NUMERIC
    assert _infer_kind(0.5) == NUMERIC
    assert _infer_kind("refused") == CATEGORICAL


def test_score_outside_a_span_is_ignored_not_an_error():
    # A check that runs outside a model call has nothing to attach to, and
    # raising there turns a telemetry gap into an application error.
    score("orphan", 1.0)


def test_score_never_raises_into_the_caller(monkeypatch):

    class Hostile:
        def get_span_context(self):
            raise RuntimeError("boom")

    monkeypatch.setattr("opentelemetry.trace.get_current_span", lambda: Hostile())
    score("helpfulness", 0.5)  # must not raise


def test_async_score_payload_shapes():
    numeric = Score(trace_id="t1", span_id="s1", name="helpfulness", value=0.82).payload()
    assert numeric == {
        "trace_id": "t1", "span_id": "s1", "name": "helpfulness",
        "kind": NUMERIC, "source": "model", "value": 0.82,
    }

    boolean = Score(trace_id="t1", name="passed", value=True, source="heuristic").payload()
    assert boolean["kind"] == BOOLEAN and boolean["value"] == 1.0

    categorical = Score(trace_id="t1", name="verdict", value="refused").payload()
    assert categorical["kind"] == CATEGORICAL and categorical["category"] == "refused"
    assert "value" not in categorical


def test_a_run_level_score_omits_the_span():
    # A human rating a five-step agent outcome cannot name the span.
    body = Score(trace_id="run-1", name="user_rating", value=4, source="human").payload()
    assert "span_id" not in body
    assert body["trace_id"] == "run-1"


def test_wire_prefix_is_the_one_the_server_reads():
    assert _wire.SCORE_PREFIX == "aicost.score."
    assert _wire.SCORE_KIND_SUFFIX == ".kind"
    assert _wire.SCORE_SOURCE_SUFFIX == ".source"


def test_build_provider_installs_itself_when_nothing_is_configured():
    # Without this, spans a customer creates with their own tracer resolve
    # against the no-op default provider and are never exported. The SDK looks
    # like it is working — no errors, no drops — and no data arrives.
    from opentelemetry import trace as otel
    from opentelemetry.sdk.trace import TracerProvider

    from aicost.config import Config
    from aicost.export.otlp import build_provider

    otel._TRACER_PROVIDER = None  # a process that has not configured OTel
    otel._TRACER_PROVIDER_SET_ONCE._done = False

    provider, buffer = build_provider(Config(endpoint="http://localhost:1"))
    try:
        assert isinstance(otel.get_tracer_provider(), TracerProvider)
        assert otel.get_tracer_provider() is provider
    finally:
        buffer.shutdown()


def test_build_provider_attaches_to_an_existing_one_rather_than_replacing_it():
    # Replacing a provider the application already configured would silently
    # break its tracing. A cost library must not do that.
    from opentelemetry import trace as otel
    from opentelemetry.sdk.trace import TracerProvider

    from aicost.config import Config
    from aicost.export.otlp import build_provider

    theirs = TracerProvider()
    otel._TRACER_PROVIDER = None
    otel._TRACER_PROVIDER_SET_ONCE._done = False
    otel.set_tracer_provider(theirs)

    provider, buffer = build_provider(Config(endpoint="http://localhost:1"))
    try:
        assert provider is theirs, "the application's own provider must survive"
        assert otel.get_tracer_provider() is theirs
    finally:
        buffer.shutdown()


def test_attribution_reaches_spans_the_customer_created_themselves():
    # @aicost.agent must work for any span, not only the ones our own
    # instrumentation makes. A customer who wraps their provider call in their
    # own span, or relies on LangChain's instrumentation, would otherwise get
    # spans with no agent on them and conclude the decorators do nothing.
    from opentelemetry.sdk.trace import TracerProvider
    from opentelemetry.sdk.trace.export import SimpleSpanProcessor
    from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

    from aicost import _wire, context
    from aicost._attribution import AttributionProcessor

    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(AttributionProcessor(tenant_id="acme", environment="production"))
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    tracer = provider.get_tracer("their-own-code")

    with context.scope(agent_id="contract-reviewer", customer_id="cust-99"):
        with tracer.start_as_current_span("their span"):
            pass

    attrs = dict(exporter.get_finished_spans()[0].attributes)
    assert attrs[_wire.AGENT_ID] == "contract-reviewer"
    assert attrs[_wire.CUSTOMER_ID] == "cust-99"
    assert attrs[_wire.ENVIRONMENT] == "production"


def test_attribution_is_applied_at_start_not_end():
    # The baggage is a contextvar. By the time a span ends, the `with` block
    # that set it may already have exited and restored the previous value.
    from opentelemetry.sdk.trace import TracerProvider
    from opentelemetry.sdk.trace.export import SimpleSpanProcessor
    from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

    from aicost import _wire, context
    from aicost._attribution import AttributionProcessor

    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(AttributionProcessor())
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    tracer = provider.get_tracer("t")

    with context.scope(agent_id="inside"):
        span = tracer.start_span("started inside the scope")
    # Scope has exited; the span ends outside it.
    span.end()

    attrs = dict(exporter.get_finished_spans()[0].attributes)
    assert attrs[_wire.AGENT_ID] == "inside"

"""OTLP export wiring.

The SDK emits standard OTLP over HTTP. Customers already run collectors, and a
proprietary protocol would mean asking them to route our traffic separately
from every other trace they have.
"""

from __future__ import annotations

from typing import Optional

from opentelemetry import trace
from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider

from .. import _version
from .._attribution import AttributionProcessor
from ..config import Config
from .buffer import BoundedBuffer


def build_provider(config: Config, resource: Optional[Resource] = None) -> "tuple[TracerProvider, BoundedBuffer]":
    """Build a tracer provider that exports to the aicost endpoint.

    Returns the provider and the buffer, because the buffer's drop counter is
    the one number an operator needs when spend looks lower than expected.
    """
    resource = resource or Resource.create(
        {
            "service.name": config.service_name,
            "deployment.environment.name": config.environment,
            "telemetry.sdk.name": "aicost",
            "telemetry.sdk.version": _version.__version__,
        }
    )

    exporter = OTLPSpanExporter(
        endpoint=config.traces_endpoint,
        headers=config.headers(),
        timeout=max(1, config.export_timeout_ms // 1000),
    )

    buffer = BoundedBuffer(
        exporter=exporter,
        max_queue_size=config.queue_size,
        schedule_delay_ms=config.schedule_delay_ms,
    )

    # Attach to whatever OpenTelemetry the application already has, and only
    # install our own when it has none.
    #
    # Replacing a configured provider would silently break the customer's
    # existing tracing — their exporters, their sampler, their processors —
    # which is a catastrophic thing for a cost library to do. Adding a
    # processor instead means their spans reach us and theirs keep flowing
    # where they already went.
    #
    # And when nothing is configured, ours has to become the global provider:
    # otherwise spans the customer creates with their own tracer, or any
    # third-party instrumentation, resolve against the no-op default and are
    # never exported at all.
    # Attribution first, so it is applied on_start before anything reads the
    # span. Order matters: a processor added after the buffer would still run,
    # but keeping the stamping ahead of the exporter makes the sequence obvious
    # to anyone reading this.
    attribution = AttributionProcessor(
        tenant_id=config.tenant_id, environment=config.environment
    )

    existing = trace.get_tracer_provider()
    if isinstance(existing, TracerProvider):
        existing.add_span_processor(attribution)
        existing.add_span_processor(buffer)
        return existing, buffer

    provider = TracerProvider(resource=resource)
    provider.add_span_processor(attribution)
    provider.add_span_processor(buffer)
    trace.set_tracer_provider(provider)
    return provider, buffer

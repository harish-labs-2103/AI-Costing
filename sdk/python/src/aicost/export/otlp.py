"""OTLP export wiring.

The SDK emits standard OTLP over HTTP. Customers already run collectors, and a
proprietary protocol would mean asking them to route our traffic separately
from every other trace they have.
"""

from __future__ import annotations

from typing import Optional

from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider

from .. import _version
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

    provider = TracerProvider(resource=resource)
    provider.add_span_processor(buffer)
    return provider, buffer

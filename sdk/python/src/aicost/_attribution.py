"""A span processor that stamps attribution onto every span as it starts.

Without this, ``@aicost.agent`` and ``aicost.scope`` only reach spans our own
instrumentation creates. A customer who wraps their provider call in their own
span — or who relies on LangChain, LlamaIndex or any other library's
instrumentation — gets spans with no agent, no workflow and no customer on
them, and the attribution decorators appear to do nothing.

Applying it in ``on_start`` rather than ``on_end`` is deliberate: the baggage
is a contextvar, and by the time a span ends the surrounding ``with`` block may
already have exited and restored the previous value. Start is the only moment
the span and the context that created it are reliably together.
"""

from __future__ import annotations

import logging
from typing import Dict, Optional

from opentelemetry.context import Context
from opentelemetry.sdk.trace import ReadableSpan, Span, SpanProcessor

from . import _wire
from . import context as baggage_context

logger = logging.getLogger("aicost.attribution")


class AttributionProcessor(SpanProcessor):
    """Copies the active attribution onto each span as it begins."""

    def __init__(self, tenant_id: str = "", environment: str = "") -> None:
        # Set once at init and applied to every span, unlike the contextvars
        # which change per request.
        self._constant: Dict[str, str] = {}
        if tenant_id:
            self._constant[_wire.TENANT_ID] = tenant_id
        if environment:
            self._constant[_wire.ENVIRONMENT] = environment

    def on_start(self, span: Span, parent_context: Optional[Context] = None) -> None:
        try:
            attrs = dict(self._constant)
            attrs.update(baggage_context.current().attributes())
            if attrs:
                span.set_attributes(attrs)
        except Exception:
            logger.debug("aicost could not attach attribution to a span", exc_info=True)

    def on_end(self, span: ReadableSpan) -> None:
        """Nothing to do; export is the buffer's job."""

    def shutdown(self) -> None:
        """Nothing to release."""

    def force_flush(self, timeout_millis: int = 30_000) -> bool:
        return True

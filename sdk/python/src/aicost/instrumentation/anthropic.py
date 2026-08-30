"""Anthropic instrumentation."""

from __future__ import annotations

import logging
from typing import Any, Dict, Optional

from .. import _wire
from .._wire import Usage, coerce_int

logger = logging.getLogger("aicost.instrumentation.anthropic")

SYSTEM = "anthropic"


def extract_usage(usage: Any) -> Usage:
    """Normalise an Anthropic usage object.

    Anthropic's ``input_tokens`` *excludes* both ``cache_creation_input_tokens``
    and ``cache_read_input_tokens`` — the opposite of OpenAI. Subtracting cache
    tokens here, the instinct carried over from the OpenAI adapter, under-bills
    every cached call.
    """
    if usage is None:
        return Usage(source=_wire.SOURCE_ABSENT)

    return Usage(
        input_tokens=coerce_int(_get(usage, "input_tokens")),
        output_tokens=coerce_int(_get(usage, "output_tokens")),
        cache_read_tokens=coerce_int(_get(usage, "cache_read_input_tokens")),
        cache_write_tokens=coerce_int(_get(usage, "cache_creation_input_tokens")),
        source=_wire.SOURCE_REPORTED,
    )


def merge_stream_usage(message_start: Any, message_delta: Any) -> Usage:
    """Fold a streamed message's two usage reports into one.

    ``message_start`` carries the input and cache counts plus a placeholder
    output count, usually 1. ``message_delta`` carries the *final cumulative*
    output count, not an increment.

    Taking output from ``message_start`` bills a token; summing every
    ``message_delta`` bills the response several times over. Both are easy
    mistakes and neither is visible without comparing against an invoice.
    """
    base = extract_usage(message_start)
    if message_delta is None:
        return base

    delta_output = coerce_int(_get(message_delta, "output_tokens"))
    if delta_output <= 0:
        return base

    return Usage(
        input_tokens=base.input_tokens,
        output_tokens=delta_output,
        cache_read_tokens=base.cache_read_tokens,
        cache_write_tokens=base.cache_write_tokens,
        source=_wire.SOURCE_REPORTED,
    )


def request_attributes(kwargs: Dict[str, Any]) -> Dict[str, object]:
    attrs: Dict[str, object] = {
        _wire.SYSTEM: SYSTEM,
        _wire.OPERATION_NAME: "chat",
        _wire.STREAMING: bool(kwargs.get("stream", False)),
    }
    model = kwargs.get("model")
    if model:
        attrs[_wire.REQUEST_MODEL] = str(model)
    return attrs


def response_attributes(response: Any) -> Dict[str, object]:
    attrs: Dict[str, object] = {}
    model = _get(response, "model")
    if model:
        attrs[_wire.RESPONSE_MODEL] = str(model)
    attrs.update(extract_usage(_get(response, "usage")).attributes())
    return attrs


def _get(obj: Any, name: str) -> Any:
    if obj is None:
        return None
    if isinstance(obj, dict):
        return obj.get(name)
    return getattr(obj, name, None)


def _resolve_target() -> Optional[Any]:
    try:
        from anthropic.resources import messages  # type: ignore[import-not-found]
    except Exception:  # noqa: BLE001 - anthropic is an optional dependency
        return None
    return messages


class StreamCollector:
    """Accumulates usage across a streamed Anthropic message."""

    def __init__(self) -> None:
        self._start: Any = None
        self._delta: Any = None
        self.response_model: Optional[str] = None

    def feed(self, event: Any) -> None:
        kind = _get(event, "type")
        if kind == "message_start":
            message = _get(event, "message")
            self._start = _get(message, "usage")
            model = _get(message, "model")
            if model:
                self.response_model = str(model)
        elif kind == "message_delta":
            self._delta = _get(event, "usage")

    def usage(self) -> Usage:
        if self._start is None and self._delta is None:
            return Usage(source=_wire.SOURCE_ABSENT)
        return merge_stream_usage(self._start, self._delta)

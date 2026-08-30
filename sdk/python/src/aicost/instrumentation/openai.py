"""OpenAI and Azure OpenAI instrumentation."""

from __future__ import annotations

import logging
from typing import Any, Dict, Optional

from .. import _wire
from .._wire import Usage, coerce_int

logger = logging.getLogger("aicost.instrumentation.openai")

SYSTEM = "openai"
_warned_about_streaming = False


def extract_usage(usage: Any) -> Usage:
    """Normalise an OpenAI usage object.

    Two provider quirks are handled here and nowhere else:

    ``prompt_tokens`` is the *whole* prompt, cached tokens included. The
    portion that bills at the full input rate is ``prompt_tokens`` minus
    ``cached_tokens``; charging the full prompt at input rate *and* the cached
    portion at cache rate bills the customer twice for the same tokens.

    ``completion_tokens`` already includes ``reasoning_tokens``. Reasoning is
    reported separately for visibility, never added to the total.
    """
    if usage is None:
        return Usage(source=_wire.SOURCE_ABSENT)

    prompt = coerce_int(_get(usage, "prompt_tokens"))
    completion = coerce_int(_get(usage, "completion_tokens"))

    cached = coerce_int(_get(_get(usage, "prompt_tokens_details"), "cached_tokens"))
    reasoning = coerce_int(_get(_get(usage, "completion_tokens_details"), "reasoning_tokens"))

    uncached = prompt - cached
    if uncached < 0:
        # A provider inconsistency would otherwise produce a negative charge.
        # Report what we can and mark it estimated rather than inventing a credit.
        logger.debug("cached_tokens (%d) exceeded prompt_tokens (%d)", cached, prompt)
        return Usage(
            input_tokens=prompt,
            output_tokens=completion,
            reasoning_tokens=reasoning,
            source=_wire.SOURCE_ESTIMATED,
        )

    return Usage(
        input_tokens=uncached,
        output_tokens=completion,
        cache_read_tokens=cached,
        reasoning_tokens=reasoning,
        source=_wire.SOURCE_REPORTED,
    )


def request_attributes(kwargs: Dict[str, Any]) -> Dict[str, object]:
    """Attributes known before the call returns."""
    streaming = bool(kwargs.get("stream", False))
    attrs: Dict[str, object] = {
        _wire.SYSTEM: SYSTEM,
        _wire.OPERATION_NAME: "chat",
        _wire.STREAMING: streaming,
    }
    model = kwargs.get("model")
    if model:
        attrs[_wire.REQUEST_MODEL] = str(model)

    if streaming and not _include_usage(kwargs):
        _warn_streaming_once()
    return attrs


def response_attributes(response: Any) -> Dict[str, object]:
    """Attributes read off a completed response."""
    attrs: Dict[str, object] = {}
    model = _get(response, "model")
    if model:
        # The response model is what the invoice is written against. An alias
        # like "gpt-4o" resolves to a dated snapshot, and the snapshot is what
        # is billed.
        attrs[_wire.RESPONSE_MODEL] = str(model)

    attrs.update(extract_usage(_get(response, "usage")).attributes())
    return attrs


def _include_usage(kwargs: Dict[str, Any]) -> bool:
    options = kwargs.get("stream_options") or {}
    if isinstance(options, dict):
        return bool(options.get("include_usage"))
    return bool(getattr(options, "include_usage", False))


def _warn_streaming_once() -> None:
    """Warn, once, about the streaming call that reports no usage.

    We deliberately do not set ``stream_options.include_usage`` ourselves.
    Doing so adds a final chunk with an empty ``choices`` array to the stream
    the customer is iterating, and silently changing the shape of their
    response to improve our telemetry is not a trade we get to make for them.
    """
    global _warned_about_streaming
    if _warned_about_streaming:
        return
    _warned_about_streaming = True
    logger.warning(
        "aicost: a streaming OpenAI call was made without "
        'stream_options={"include_usage": True}. OpenAI reports no token counts '
        "for these calls, so their cost cannot be computed and they will appear "
        "as unknown rather than as zero."
    )


def _get(obj: Any, name: str) -> Any:
    """Read a field from a pydantic model or a plain dict."""
    if obj is None:
        return None
    if isinstance(obj, dict):
        return obj.get(name)
    return getattr(obj, name, None)


def _resolve_target() -> Optional[Any]:
    try:
        from openai.resources.chat import completions  # type: ignore[import-not-found]
    except Exception:  # noqa: BLE001 - openai is an optional dependency
        return None
    return completions


class StreamCollector:
    """Accumulates what a streamed response reveals about its own cost.

    OpenAI sends usage in one extra chunk *after* the chunk carrying
    ``finish_reason``, and only when ``include_usage`` was requested. That
    chunk has an empty ``choices`` array, so a consumer that stops at
    ``finish_reason`` never sees it.
    """

    def __init__(self) -> None:
        self._usage: Any = None
        self.response_model: Optional[str] = None

    def feed(self, chunk: Any) -> None:
        model = _get(chunk, "model")
        if model:
            self.response_model = str(model)
        usage = _get(chunk, "usage")
        if usage is not None:
            self._usage = usage

    def usage(self) -> Usage:
        if self._usage is None:
            return Usage(source=_wire.SOURCE_ABSENT)
        return extract_usage(self._usage)

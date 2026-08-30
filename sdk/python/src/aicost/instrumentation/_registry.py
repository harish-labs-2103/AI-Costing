"""Detects installed provider clients and wraps them.

Monkey-patching is not the elegant option; it is the only one that works
without asking a customer to change every call site. The rules that make it
safe are enforced here rather than trusted to each adapter:

* Patch once. A second ``init()`` must not produce two spans per call.
* Never swallow the customer's exception, and never raise our own into their
  request path. An observability library that breaks the application it
  observes gets removed on the first incident.
* Keep the original callable so ``uninstall()`` genuinely restores it, which is
  what makes the SDK safe to enable and disable in a test suite.
"""

from __future__ import annotations

import contextlib
import functools
import importlib
import logging
from dataclasses import dataclass
from typing import Any, Callable, Dict, List, Optional, Tuple

from .. import _version, _wire, context
from ..redaction import Redactor
from . import anthropic as anthropic_adapter
from . import openai as openai_adapter

logger = logging.getLogger("aicost.instrumentation")


@dataclass(frozen=True)
class Adapter:
    """How to wrap one provider client."""

    name: str
    module: str
    classes: Tuple[str, ...]
    method: str
    request_attributes: Callable[[Dict[str, Any]], Dict[str, object]]
    response_attributes: Callable[[Any], Dict[str, object]]
    collector: Callable[[], Any]


ADAPTERS: Tuple[Adapter, ...] = (
    Adapter(
        name="openai",
        module="openai.resources.chat.completions",
        classes=("Completions", "AsyncCompletions"),
        method="create",
        request_attributes=openai_adapter.request_attributes,
        response_attributes=openai_adapter.response_attributes,
        collector=openai_adapter.StreamCollector,
    ),
    Adapter(
        name="anthropic",
        module="anthropic.resources.messages",
        classes=("Messages", "AsyncMessages"),
        method="create",
        request_attributes=anthropic_adapter.request_attributes,
        response_attributes=anthropic_adapter.response_attributes,
        collector=anthropic_adapter.StreamCollector,
    ),
)

# (class, method) -> original callable
_patched: Dict[Tuple[Any, str], Callable[..., Any]] = {}


def install(tracer: Any, redactor: Redactor) -> List[str]:
    """Wrap every provider client that is importable. Returns their names."""
    installed: List[str] = []
    for adapter in ADAPTERS:
        try:
            module = importlib.import_module(adapter.module)
        except Exception:  # noqa: BLE001 - provider libraries are optional
            continue

        wrapped_any = False
        for class_name in adapter.classes:
            target = getattr(module, class_name, None)
            if target is None:
                continue
            if (target, adapter.method) in _patched:
                wrapped_any = True
                continue

            original = getattr(target, adapter.method, None)
            if original is None:
                continue

            _patched[(target, adapter.method)] = original
            setattr(target, adapter.method, _wrap(original, adapter, tracer, redactor))
            wrapped_any = True

        if wrapped_any:
            installed.append(adapter.name)
            logger.debug("aicost instrumented %s", adapter.name)

    return installed


def uninstall() -> None:
    """Restore every patched method."""
    for (target, method), original in list(_patched.items()):
        setattr(target, method, original)
        del _patched[(target, method)]


def installed() -> List[str]:
    return sorted({cls.__module__.split(".")[0] for cls, _ in _patched})


def _wrap(original: Callable[..., Any], adapter: Adapter, tracer: Any, redactor: Redactor) -> Callable[..., Any]:
    is_async = _looks_async(original)

    if is_async:

        @functools.wraps(original)
        async def async_wrapper(*args: Any, **kwargs: Any) -> Any:
            span = _start_span(tracer, adapter, kwargs)
            if span is None:
                return await original(*args, **kwargs)
            try:
                result = await original(*args, **kwargs)
            except BaseException as exc:
                _fail(span, exc)
                raise
            return _finish(span, adapter, result, kwargs)

        return async_wrapper

    @functools.wraps(original)
    def wrapper(*args: Any, **kwargs: Any) -> Any:
        span = _start_span(tracer, adapter, kwargs)
        if span is None:
            return original(*args, **kwargs)
        try:
            result = original(*args, **kwargs)
        except BaseException as exc:
            _fail(span, exc)
            raise
        return _finish(span, adapter, result, kwargs)

    return wrapper


def _start_span(tracer: Any, adapter: Adapter, kwargs: Dict[str, Any]) -> Optional[Any]:
    """Open a span, or return None if instrumentation must stand aside.

    Any failure here returns None so the wrapper falls through to the
    unmodified call. A cost SDK that can break a customer's inference request
    is worse than no cost SDK.
    """
    try:
        model = kwargs.get("model", "")
        span = tracer.start_span(f"chat {model}" if model else "chat")
        span.set_attributes(
            {
                **adapter.request_attributes(kwargs),
                **context.current().attributes(),
                _wire.SDK_VERSION: _version.__version__,
                _wire.WIRE_VERSION_KEY: _version.WIRE_VERSION,
            }
        )
        return span
    except Exception:
        logger.debug("aicost failed to start a span", exc_info=True)
        return None


def _finish(span: Any, adapter: Adapter, result: Any, kwargs: Dict[str, Any]) -> Any:
    """Record the response and end the span, or hand back a traced stream."""
    try:
        if kwargs.get("stream", False):
            return _TracedStream(result, span, adapter)
        span.set_attributes(adapter.response_attributes(result))
        span.end()
    except Exception:
        logger.debug("aicost failed to record a response", exc_info=True)
        _end_quietly(span)
    return result


def _fail(span: Any, exc: BaseException) -> None:
    with contextlib.suppress(Exception):
        span.set_attribute("error.type", type(exc).__name__)
        span.set_status(_error_status(exc))
    _end_quietly(span)


def _error_status(exc: BaseException) -> Any:
    from opentelemetry.trace import Status, StatusCode

    return Status(StatusCode.ERROR, str(exc)[:256])


def _end_quietly(span: Any) -> None:
    # A span that cannot be ended is not worth raising into a customer's
    # request path over.
    with contextlib.suppress(Exception):
        span.end()


def _looks_async(func: Callable[..., Any]) -> bool:
    import inspect

    return inspect.iscoroutinefunction(func) or inspect.iscoroutinefunction(
        getattr(func, "__wrapped__", None)
    )


class _TracedStream:
    """Proxies a streaming response so the span ends when the stream does.

    A streamed call is not finished when the method returns — it is finished
    when the last chunk arrives, and the token counts only exist at that point.
    Ending the span on return would record every streaming call as costing
    nothing, which is most calls in production.

    Everything not overridden is delegated, so the customer's code sees the
    provider's own object.
    """

    def __init__(self, stream: Any, span: Any, adapter: Adapter) -> None:
        self._stream = stream
        self._span = span
        self._adapter = adapter
        self._collector = adapter.collector()
        self._ended = False

    def __getattr__(self, name: str) -> Any:
        return getattr(self._stream, name)

    def __iter__(self) -> "_TracedStream":
        self._iter = iter(self._stream)
        return self

    def __next__(self) -> Any:
        try:
            chunk = next(self._iter)
        except StopIteration:
            self._end()
            raise
        except BaseException as exc:
            _fail(self._span, exc)
            self._ended = True
            raise
        self._collector.feed(chunk)
        return chunk

    def __aiter__(self) -> "_TracedStream":
        self._aiter = self._stream.__aiter__()
        return self

    async def __anext__(self) -> Any:
        try:
            chunk = await self._aiter.__anext__()
        except StopAsyncIteration:
            self._end()
            raise
        except BaseException as exc:
            _fail(self._span, exc)
            self._ended = True
            raise
        self._collector.feed(chunk)
        return chunk

    def __enter__(self) -> "_TracedStream":
        self._stream.__enter__()
        return self

    def __exit__(self, *exc_info: Any) -> Any:
        self._end()
        return self._stream.__exit__(*exc_info)

    async def __aenter__(self) -> "_TracedStream":
        await self._stream.__aenter__()
        return self

    async def __aexit__(self, *exc_info: Any) -> Any:
        self._end()
        return await self._stream.__aexit__(*exc_info)

    def close(self) -> Any:
        # A stream abandoned part-way still cost money for what it produced.
        self._end()
        return self._stream.close()

    def _end(self) -> None:
        if self._ended:
            return
        self._ended = True
        try:
            usage = self._collector.usage()
            attrs: Dict[str, object] = dict(usage.attributes())
            if getattr(self._collector, "response_model", None):
                attrs[_wire.RESPONSE_MODEL] = self._collector.response_model
            self._span.set_attributes(attrs)
        except Exception:
            logger.debug("aicost failed to record stream usage", exc_info=True)
        _end_quietly(self._span)

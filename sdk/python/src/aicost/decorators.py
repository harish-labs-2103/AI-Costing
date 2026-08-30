"""``@agent`` and ``@workflow``.

Attribution has to be captured where the developer already writes a function
boundary. Asking them to thread a context object through every call site is how
attribution ends up applied to the first LLM call and nothing else.
"""

from __future__ import annotations

import functools
import inspect
import uuid
from typing import Any, Callable, Dict, Optional, TypeVar, cast

from . import context

F = TypeVar("F", bound=Callable[..., Any])


def agent(name: Optional[str] = None, **fields: object) -> Callable[[F], F]:
    """Attribute every model call inside the function to an agent.

    Works on sync, async and generator functions. Generators are wrapped so the
    baggage is in effect while the body runs, not merely while the generator is
    constructed — an agent that streams its output would otherwise lose its
    attribution the moment it yielded.
    """
    return _decorator("agent_id", name, fields)


def workflow(name: Optional[str] = None, **fields: object) -> Callable[[F], F]:
    """Attribute every model call inside the function to a workflow.

    A run id is generated when one is not already in scope, so the calls made
    by one execution of a multi-step workflow can be summed back into a single
    figure — the question customers actually ask.
    """

    def decorate(func: F) -> F:
        return _wrap(func, "workflow_id", name or func.__name__, {**fields, "_ensure_run_id": True})

    return decorate


def _decorator(field: str, name: Optional[str], fields: Dict[str, object]) -> Callable[[F], F]:
    def decorate(func: F) -> F:
        return _wrap(func, field, name or func.__name__, fields)

    return decorate


def _wrap(func: F, field: str, value: str, fields: Dict[str, object]) -> F:
    ensure_run_id = bool(fields.pop("_ensure_run_id", False))

    def build_scope() -> Dict[str, object]:
        scoped = {field: value, **fields}
        if ensure_run_id and not context.current().run_id:
            scoped["run_id"] = uuid.uuid4().hex
        return scoped

    if inspect.isasyncgenfunction(func):

        @functools.wraps(func)
        async def async_gen_wrapper(*args: Any, **kwargs: Any) -> Any:
            with context.scope(**build_scope()):
                async for item in func(*args, **kwargs):
                    yield item

        return cast(F, async_gen_wrapper)

    if inspect.iscoroutinefunction(func):

        @functools.wraps(func)
        async def async_wrapper(*args: Any, **kwargs: Any) -> Any:
            with context.scope(**build_scope()):
                return await func(*args, **kwargs)

        return cast(F, async_wrapper)

    if inspect.isgeneratorfunction(func):

        @functools.wraps(func)
        def gen_wrapper(*args: Any, **kwargs: Any) -> Any:
            with context.scope(**build_scope()):
                yield from func(*args, **kwargs)

        return cast(F, gen_wrapper)

    @functools.wraps(func)
    def wrapper(*args: Any, **kwargs: Any) -> Any:
        with context.scope(**build_scope()):
            return func(*args, **kwargs)

    return cast(F, wrapper)

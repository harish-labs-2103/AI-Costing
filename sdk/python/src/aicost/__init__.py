"""aicost — cost attribution for AI applications.

Two lines to adopt::

    import aicost
    aicost.init(api_key="...", endpoint="https://api.aicost.dev")

Everything below this module is private. The names re-exported here are the
whole supported surface, and they are the only things covered by the backward
compatibility promise: customers pin this package and cannot be forced to
upgrade, so anything importable becomes something we have to keep working.
"""

from __future__ import annotations

import atexit
import logging
from typing import TYPE_CHECKING, List, Optional

from ._version import WIRE_VERSION, __version__
from .config import Config, ConfigError
from .context import Baggage, current, scope, set_context
from .decorators import agent, workflow
from .redaction import FULL, HASHED, METADATA, Redactor
from .scoring import (
    BOOLEAN,
    CATEGORICAL,
    HEURISTIC,
    HUMAN,
    MODEL,
    NUMERIC,
    Score,
    ScoringError,
    record,
    score,
)

if TYPE_CHECKING:  # import cost is paid only by type checkers, not at import time
    from opentelemetry.sdk.trace import TracerProvider

    from .export.buffer import BoundedBuffer

__all__ = [
    "init",
    "shutdown",
    "flush",
    "agent",
    "workflow",
    "scope",
    "set_context",
    "current",
    "Baggage",
    "Config",
    "ConfigError",
    "Redactor",
    "METADATA",
    "HASHED",
    "FULL",
    "score",
    "record",
    "Score",
    "ScoringError",
    "NUMERIC",
    "BOOLEAN",
    "CATEGORICAL",
    "HUMAN",
    "MODEL",
    "HEURISTIC",
    "dropped_spans",
    "__version__",
    "WIRE_VERSION",
]

logger = logging.getLogger("aicost")

_config: Optional[Config] = None
_buffer: Optional["BoundedBuffer"] = None
_provider: Optional["TracerProvider"] = None
_installed: List[str] = []


def init(**options: object) -> Config:
    """Configure the SDK and instrument every installed provider client.

    Idempotent. Calling it twice returns the existing configuration rather than
    double-instrumenting: frameworks call setup hooks more than once, and two
    spans per model call would double every number in the dashboard.
    """
    global _config, _buffer, _provider, _installed

    if _config is not None:
        logger.debug("aicost.init() called again; keeping the existing configuration")
        return _config

    config = Config.from_env(**options)
    if config.disabled:
        logger.info("aicost is disabled; no spans will be recorded")
        _config = config
        return config

    from .export.otlp import build_provider
    from .instrumentation import install

    provider, buffer = build_provider(config)
    tracer = provider.get_tracer("aicost", __version__)

    redactor = Redactor(mode=config.redaction_mode, salt=config.tenant_id or config.service_name)
    installed = install(tracer, redactor)

    _config, _provider, _buffer, _installed = config, provider, buffer, installed

    if not installed:
        logger.warning(
            "aicost found no supported provider client to instrument. "
            "Install and import your provider SDK before calling aicost.init()."
        )

    atexit.register(shutdown)
    return config


def flush(timeout_millis: int = 30_000) -> bool:
    """Export everything currently buffered. Returns whether it drained."""
    if _buffer is None:
        return True
    return _buffer.force_flush(timeout_millis)


def shutdown() -> None:
    """Flush, stop the exporter, and remove instrumentation."""
    global _config, _buffer, _provider, _installed

    if _buffer is not None:
        _buffer.shutdown()

    if _installed:
        from .instrumentation import uninstall

        uninstall()

    _config, _buffer, _provider, _installed = None, None, None, []


def _config_or_raise() -> Config:
    """The active configuration, or a clear error.

    Recording scores needs an endpoint and a key. Failing here names the actual
    problem — init() was never called — rather than surfacing as a connection
    error against the default localhost endpoint.
    """
    if _config is None:
        raise ScoringError("aicost: init() must be called before recording scores")
    return _config


def dropped_spans() -> int:
    """Spans discarded because the export buffer was full.

    Exposed on the public surface deliberately. If this is non-zero the
    customer's dashboard is under-reporting their spend, and that has to be
    something they can see for themselves rather than something only we can.
    """
    if _buffer is None:
        return 0
    return int(_buffer.dropped)

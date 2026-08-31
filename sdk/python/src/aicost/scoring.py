"""Recording quality alongside cost.

Two shapes, because two things are true.

A check that runs inside the same request — a schema validation, a refusal
detector, a length guard — already knows its verdict while the span is open,
and making it round-trip to the server would be pointless ceremony. Those go on
the span itself via :func:`score`.

Anything asynchronous — an LLM judge, a human rating, a nightly regression
suite — cannot. It arrives seconds, minutes or hours later, when the span is
long closed. Those are posted against a trace id via :func:`record`.
"""

from __future__ import annotations

import json
import logging
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any, Dict, Optional, Sequence, Union

from . import _wire

logger = logging.getLogger("aicost.scoring")

NUMERIC = "numeric"
BOOLEAN = "boolean"
CATEGORICAL = "categorical"

HUMAN = "human"
MODEL = "model"
HEURISTIC = "heuristic"

ScoreValue = Union[float, int, bool, str]


def score(
    name: str,
    value: ScoreValue,
    *,
    kind: Optional[str] = None,
    source: str = HEURISTIC,
) -> None:
    """Attach a score to the model call currently in progress.

    Call it inside an instrumented function, while the provider call's span is
    still open::

        answer = client.chat.completions.create(...)
        aicost.score("schema_valid", is_valid(answer), source="heuristic")

    Silently does nothing when there is no active span. A check that runs
    outside a model call has nothing to attach to, and raising there would turn
    a telemetry gap into an application error.
    """
    from opentelemetry import trace as otel_trace

    # The whole body is guarded, not just the writes. Looking up the current
    # span and reading its context can raise too — a custom tracer provider, a
    # partially torn-down SDK during shutdown — and a quality annotation must
    # never be the reason a customer's inference request fails.
    try:
        span = otel_trace.get_current_span()
        if span is None or not span.get_span_context().is_valid:
            logger.debug("aicost.score(%r) called with no active span; ignored", name)
            return

        resolved_kind = kind or _infer_kind(value)
        key = _wire.SCORE_PREFIX + name

        if resolved_kind == CATEGORICAL:
            span.set_attribute(key, str(value))
        elif resolved_kind == BOOLEAN:
            span.set_attribute(key, "true" if value else "false")
        else:
            span.set_attribute(key, str(float(value)))

        span.set_attribute(key + _wire.SCORE_KIND_SUFFIX, resolved_kind)
        span.set_attribute(key + _wire.SCORE_SOURCE_SUFFIX, source)
    except Exception:
        logger.debug("aicost.score(%r) failed", name, exc_info=True)


@dataclass
class Score:
    """A score for a call or run that has already finished."""

    trace_id: str
    name: str
    value: ScoreValue = 0.0

    # Omit for a score about a whole run rather than one call. A human rating
    # the outcome of a five-step agent cannot name the span they judged.
    span_id: Optional[str] = None

    kind: Optional[str] = None
    source: str = MODEL
    comment: str = ""

    def payload(self) -> Dict[str, Any]:
        kind = self.kind or _infer_kind(self.value)
        body: Dict[str, Any] = {
            "trace_id": self.trace_id,
            "name": self.name,
            "kind": kind,
            "source": self.source,
        }
        if self.span_id:
            body["span_id"] = self.span_id
        if self.comment:
            body["comment"] = self.comment

        if kind == CATEGORICAL:
            body["category"] = str(self.value)
        elif kind == BOOLEAN:
            body["value"] = 1.0 if self.value else 0.0
        else:
            body["value"] = float(self.value)
        return body


def record(scores: Sequence[Score], *, timeout: float = 10.0) -> int:
    """Post scores for calls that have already finished. Returns the count accepted.

    Synchronous and blocking, unlike span export. Evaluation runs in a judge
    loop or an offline job where the caller wants to know the write landed —
    the fire-and-forget buffer that is right for spans on a request path is
    wrong here.
    """
    from . import _config_or_raise

    config = _config_or_raise()
    if not scores:
        return 0

    body = json.dumps({"scores": [s.payload() for s in scores]}).encode("utf-8")
    request = urllib.request.Request(
        _scores_endpoint(config.endpoint),
        data=body,
        method="POST",
        headers={"Content-Type": "application/json", **config.headers()},
    )

    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            payload = json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", "replace")[:512]
        raise ScoringError(f"aicost: recording scores failed with {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise ScoringError(f"aicost: could not reach {config.endpoint}: {exc.reason}") from exc

    rejected = int(payload.get("rejected", 0))
    if rejected:
        logger.warning("aicost: %d of %d scores were rejected as malformed", rejected, len(scores))
    return int(payload.get("accepted", 0))


class ScoringError(RuntimeError):
    """Recording scores failed. Raised rather than swallowed: a caller running
    an evaluation job wants to know its results did not land."""


def _scores_endpoint(base: str) -> str:
    base = base.rstrip("/")
    if base.endswith("/v1/scores"):
        return base
    return f"{base}/v1/scores"


def _infer_kind(value: ScoreValue) -> str:
    # bool before int: bool is a subclass of int in Python, and checking int
    # first would classify every pass/fail as numeric and lose the pass rate.
    if isinstance(value, bool):
        return BOOLEAN
    if isinstance(value, (int, float)):
        return NUMERIC
    return CATEGORICAL


__all__ = ["score", "record", "Score", "ScoringError",
           "NUMERIC", "BOOLEAN", "CATEGORICAL", "HUMAN", "MODEL", "HEURISTIC"]



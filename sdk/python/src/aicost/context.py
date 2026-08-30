"""Attribution baggage: who this call belongs to.

Held in :mod:`contextvars` so it propagates through async tasks and thread
pools the way a request-scoped value should, and so two concurrent agent runs
in the same process cannot read each other's attribution.
"""

from __future__ import annotations

import contextvars
from contextlib import contextmanager
from dataclasses import dataclass, field, replace
from typing import Dict, Iterator, Optional

from . import _wire

MAX_LABELS = 16
MAX_LABEL_KEY_LEN = 64
MAX_LABEL_VALUE_LEN = 256


@dataclass(frozen=True)
class Baggage:
    """Attribution for the current scope."""

    agent_id: str = ""
    workflow_id: str = ""
    run_id: str = ""
    customer_id: str = ""
    feature: str = ""
    user_id: str = ""
    labels: Dict[str, str] = field(default_factory=dict)

    def attributes(self) -> Dict[str, str]:
        """Render as span attributes, omitting anything unset.

        Empty values are omitted rather than written as "". An empty-string
        agent id would become a real bucket in the dashboard that aggregates
        every unattributed call and looks like an agent named nothing.
        """
        attrs: Dict[str, str] = {}
        for key, value in (
            (_wire.AGENT_ID, self.agent_id),
            (_wire.WORKFLOW_ID, self.workflow_id),
            (_wire.RUN_ID, self.run_id),
            (_wire.CUSTOMER_ID, self.customer_id),
            (_wire.FEATURE, self.feature),
            (_wire.USER_ID, self.user_id),
        ):
            if value:
                attrs[key] = value

        for name, value in list(self.labels.items())[:MAX_LABELS]:
            if not name or not value:
                continue
            attrs[_wire.LABEL_PREFIX + name[:MAX_LABEL_KEY_LEN]] = value[:MAX_LABEL_VALUE_LEN]
        return attrs


# The default is a shared frozen Baggage. Nothing in this package mutates a
# Baggage or its label dict in place — every update goes through
# dataclasses.replace and builds a new dict — so the sharing is safe.
_baggage: contextvars.ContextVar[Baggage] = contextvars.ContextVar(
    "aicost_baggage", default=Baggage()  # noqa: B039 - see the note above
)


def current() -> Baggage:
    """The baggage in effect for this task or thread."""
    return _baggage.get()


def set_context(**fields: object) -> "contextvars.Token[Baggage]":
    """Merge fields into the current baggage for the rest of this context.

    Returns the token so a caller can restore the previous value. Most code
    should prefer :func:`scope`, which cannot leak.
    """
    return _baggage.set(_merged(current(), fields))


def reset(token: "contextvars.Token[Baggage]") -> None:
    _baggage.reset(token)


@contextmanager
def scope(**fields: object) -> Iterator[Baggage]:
    """Apply baggage for the duration of a block.

    ``with aicost.scope(customer_id="cust-42"):`` — the value is restored on
    exit even if the block raises, which is what stops one failed request from
    mis-attributing every subsequent call on the same worker.
    """
    token = set_context(**fields)
    try:
        yield current()
    finally:
        reset(token)


def _merged(base: Baggage, fields: Dict[str, object]) -> Baggage:
    labels: Optional[Dict[str, str]] = None
    updates: Dict[str, object] = {}

    for key, value in fields.items():
        if value is None:
            continue
        if key == "labels":
            if not isinstance(value, dict):
                raise TypeError("labels must be a dict of str to str")
            labels = {**base.labels, **{str(k): str(v) for k, v in value.items()}}
            continue
        if not hasattr(base, key):
            raise TypeError(f"unknown attribution field {key!r}")
        updates[key] = str(value)

    if labels is not None:
        updates["labels"] = labels
    return replace(base, **updates)  # type: ignore[arg-type]

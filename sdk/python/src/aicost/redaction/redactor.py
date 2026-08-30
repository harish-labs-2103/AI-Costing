"""Redaction, applied before egress. Never on the server.

The ordering matters more than the patterns do: this runs inside the customer's
process, before a span is handed to the exporter. A redaction step that ran
server-side would mean the raw prompt already crossed the network, and no
amount of scrubbing afterwards makes that untrue for the customer's compliance
team.
"""

from __future__ import annotations

import hashlib
import re
from typing import Dict, Optional

from . import patterns

# Modes, least to most revealing.
METADATA = "metadata"
"""Default. No prompt or completion content leaves the process at all — only
token counts, model, timing and attribution. This is the only mode that is
safe by construction, and it is the default because most customers who ask for
content capture have not yet asked their own legal team."""

HASHED = "hashed"
"""Content is replaced by a salted digest. Enough to tell whether two calls
sent the same prompt — which is what prompt-caching and deduplication analysis
need — without carrying the text."""

FULL = "full"
"""Content is captured with pattern redaction applied. Opt-in, per deployment,
and never the default."""

MODES = (METADATA, HASHED, FULL)

MAX_CONTENT_CHARS = 4_096


class Redactor:
    """Applies a redaction mode to text destined for a span."""

    def __init__(self, mode: str = METADATA, salt: str = "") -> None:
        if mode not in MODES:
            raise ValueError(f"mode must be one of {MODES}, got {mode!r}")
        self._mode = mode
        self._salt = salt.encode("utf-8")

    @property
    def mode(self) -> str:
        return self._mode

    @property
    def captures_content(self) -> bool:
        return self._mode != METADATA

    def apply(self, text: Optional[str]) -> Optional[str]:
        """Return the value safe to attach to a span, or None to omit it."""
        if text is None or self._mode == METADATA:
            return None
        if self._mode == HASHED:
            return self.digest(text)
        return self.scrub(text)[:MAX_CONTENT_CHARS]

    def digest(self, text: str) -> str:
        """A salted digest. Salted so that a stolen span store cannot be
        rainbow-tabled back to the short, guessable prompts customers send."""
        h = hashlib.sha256()
        h.update(self._salt)
        h.update(text.encode("utf-8"))
        return "sha256:" + h.hexdigest()

    @staticmethod
    def scrub(text: str) -> str:
        """Apply every pattern rule."""
        out = text
        for name, pattern, replacement in patterns.RULES:
            if name == "card":
                out = pattern.sub(_card_replacer, out)
                continue
            out = pattern.sub(replacement, out)
        return out

    def attributes(self, prompt: Optional[str] = None, completion: Optional[str] = None) -> Dict[str, str]:
        """Render content attributes for a span, if the mode allows any."""
        attrs: Dict[str, str] = {}
        redacted_prompt = self.apply(prompt)
        redacted_completion = self.apply(completion)
        if redacted_prompt is not None:
            attrs["aicost.prompt"] = redacted_prompt
        if redacted_completion is not None:
            attrs["aicost.completion"] = redacted_completion
        return attrs


def _card_replacer(match: "re.Match[str]") -> str:
    raw = str(match.group(0))
    digits = "".join(ch for ch in raw if ch.isdigit())
    if 13 <= len(digits) <= 19 and patterns.luhn(digits):
        return "[card]"
    return raw

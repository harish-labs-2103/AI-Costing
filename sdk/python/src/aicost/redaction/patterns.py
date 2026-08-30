"""Patterns for values that must never leave a customer's process.

Deliberately conservative and deliberately incomplete. A pattern that is too
broad mangles legitimate content; one that is too narrow leaks. Neither risk is
acceptable as the *only* defence, which is why the default mode captures no
prompt content at all and these patterns exist for the modes that do.
"""

from __future__ import annotations

import re
from typing import List, Pattern, Tuple

# (name, pattern, replacement)
_RULES: List[Tuple[str, Pattern[str], str]] = [
    (
        "email",
        re.compile(r"\b[\w.%+-]+@[\w.-]+\.[A-Za-z]{2,}\b"),
        "[email]",
    ),
    (
        # 13-19 digits with optional separators. Luhn is checked separately so
        # that order numbers and long identifiers are not mistaken for cards.
        "card",
        re.compile(r"\b(?:\d[ -]*?){13,19}\b"),
        "[card]",
    ),
    (
        "us_ssn",
        re.compile(r"\b\d{3}-\d{2}-\d{4}\b"),
        "[ssn]",
    ),
    (
        # Provider API keys. These turn up in prompts constantly — someone
        # pastes a curl command into a chat and it lands in a trace forever.
        "api_key",
        re.compile(r"\b(?:sk-[A-Za-z0-9_-]{16,}|sk-ant-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16})\b"),
        "[api_key]",
    ),
    (
        "bearer_token",
        re.compile(r"\bBearer\s+[A-Za-z0-9._~+/=-]{16,}", re.IGNORECASE),
        "Bearer [token]",
    ),
    (
        "jwt",
        re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b"),
        "[jwt]",
    ),
    (
        "ipv4",
        re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b"),
        "[ip]",
    ),
    (
        # E.164 only. Anything looser matches dates, order numbers and version
        # strings, and a redactor that mangles ordinary text gets switched off.
        # The trailing guard is (?!\d) rather than (?![\w.]) so a number at the
        # end of a sentence is still caught.
        "phone_e164",
        re.compile(r"(?<![\w+])\+\d{7,15}(?!\d)"),
        "[phone]",
    ),
]

RULES = tuple(_RULES)


def luhn(digits: str) -> bool:
    """Luhn check, used to avoid redacting long numbers that are not cards."""
    total = 0
    parity = len(digits) % 2
    for index, char in enumerate(digits):
        value = ord(char) - 48
        if index % 2 == parity:
            value *= 2
            if value > 9:
                value -= 9
        total += value
    return total % 10 == 0

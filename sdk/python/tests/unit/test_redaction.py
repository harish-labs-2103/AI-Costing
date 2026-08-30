from aicost.redaction import FULL, HASHED, METADATA, Redactor


def test_metadata_mode_captures_no_content_at_all():
    r = Redactor(METADATA)
    assert r.apply("my secret prompt") is None
    assert r.attributes(prompt="p", completion="c") == {}
    assert not r.captures_content


def test_hashed_mode_is_stable_and_does_not_reveal_the_text():
    r = Redactor(HASHED, salt="tenant-acme")
    first = r.apply("the same prompt")
    second = r.apply("the same prompt")

    assert first == second                       # comparable across calls
    assert "the same prompt" not in first        # but not readable
    assert first.startswith("sha256:")


def test_hash_is_salted_per_deployment():
    a = Redactor(HASHED, salt="acme").apply("x")
    b = Redactor(HASHED, salt="globex").apply("x")
    # Unsalted, a stolen span store could be rainbow-tabled back to the short,
    # guessable prompts customers actually send.
    assert a != b


def test_full_mode_scrubs_secrets_and_personal_data():
    r = Redactor(FULL)
    text = (
        "Contact alice@example.com or call +447700900123. "
        "Key sk-abcdefghijklmnopqrstuvwx and card 4111 1111 1111 1111. "
        "Server 10.0.3.14 rejected it."
    )
    out = r.apply(text)

    for secret in ("alice@example.com", "+447700900123", "sk-abcdefghijklmnopqrstuvwx",
                   "4111 1111 1111 1111", "10.0.3.14"):
        assert secret not in out
    for marker in ("[email]", "[phone]", "[api_key]", "[card]", "[ip]"):
        assert marker in out


def test_full_mode_leaves_ordinary_long_numbers_alone():
    # Order numbers and identifiers are not credit cards. A redactor that
    # mangles legitimate content gets turned off, which helps nobody.
    out = Redactor(FULL).apply("Order 1234567890123456 shipped")
    assert "1234567890123456" in out


def test_full_mode_truncates_very_long_content():
    out = Redactor(FULL).apply("x" * 100_000)
    assert len(out) == 4_096


def test_invalid_mode_is_rejected_at_construction():
    try:
        Redactor("everything")
    except ValueError as exc:
        assert "metadata" in str(exc)
    else:
        raise AssertionError("an unknown redaction mode must not be accepted")

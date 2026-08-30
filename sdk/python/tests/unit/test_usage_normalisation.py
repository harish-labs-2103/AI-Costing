"""The provider quirks that decide whether a bill is right.

These tests carry the same fixtures as the Go server's `internal/span`. If the
two ever disagree the customer sees one number in the dashboard and a different
one on their invoice, and there is no third source of truth to appeal to.
"""

from aicost import _wire
from aicost.instrumentation import anthropic, openai


class Obj:
    """Stand-in for a provider SDK's pydantic response object."""

    def __init__(self, **fields):
        for key, value in fields.items():
            setattr(self, key, value)


def test_openai_subtracts_cached_tokens_from_the_prompt():
    # prompt_tokens is the whole prompt; cached_tokens is the discounted part
    # of it. Billing the full prompt at input rate AND the cached tokens at
    # cache rate charges twice for the same tokens.
    usage = openai.extract_usage(
        Obj(
            prompt_tokens=12_000,
            completion_tokens=1_024,
            prompt_tokens_details=Obj(cached_tokens=10_240),
            completion_tokens_details=Obj(reasoning_tokens=0),
        )
    )
    assert usage.input_tokens == 1_760
    assert usage.cache_read_tokens == 10_240
    assert usage.output_tokens == 1_024
    assert usage.source == _wire.SOURCE_REPORTED


def test_openai_reasoning_is_inside_output_not_added_to_it():
    usage = openai.extract_usage(
        Obj(
            prompt_tokens=100,
            completion_tokens=1_000,
            prompt_tokens_details=None,
            completion_tokens_details=Obj(reasoning_tokens=900),
        )
    )
    assert usage.output_tokens == 1_000
    assert usage.reasoning_tokens == 900


def test_openai_absent_usage_is_not_zero():
    usage = openai.extract_usage(None)
    assert usage.source == _wire.SOURCE_ABSENT
    assert not usage.known
    # The token keys are omitted entirely, so the server cannot mistake an
    # unreported call for a free one.
    attrs = usage.attributes()
    assert _wire.USAGE_INPUT_TOKENS not in attrs
    assert attrs[_wire.USAGE_SOURCE] == _wire.SOURCE_ABSENT


def test_openai_accepts_plain_dicts():
    usage = openai.extract_usage(
        {
            "prompt_tokens": 500,
            "completion_tokens": 100,
            "prompt_tokens_details": {"cached_tokens": 200},
        }
    )
    assert usage.input_tokens == 300
    assert usage.cache_read_tokens == 200


def test_openai_impossible_cache_count_does_not_produce_a_credit():
    usage = openai.extract_usage({"prompt_tokens": 100, "completion_tokens": 10,
                                  "prompt_tokens_details": {"cached_tokens": 150}})
    assert usage.input_tokens >= 0
    assert usage.source == _wire.SOURCE_ESTIMATED


def test_anthropic_cache_tokens_are_additive_not_subtractive():
    # Anthropic's input_tokens already excludes both cache classes — the
    # opposite of OpenAI. Subtracting here under-bills every cached call.
    usage = anthropic.extract_usage(
        {
            "input_tokens": 350,
            "output_tokens": 1_200,
            "cache_creation_input_tokens": 8_000,
            "cache_read_input_tokens": 24_000,
        }
    )
    assert usage.input_tokens == 350
    assert usage.cache_write_tokens == 8_000
    assert usage.cache_read_tokens == 24_000


def test_anthropic_stream_takes_input_from_start_and_output_from_delta():
    # message_start's output_tokens is a placeholder; message_delta carries the
    # final cumulative count, not an increment.
    usage = anthropic.merge_stream_usage(
        message_start={"input_tokens": 900, "output_tokens": 1, "cache_read_input_tokens": 4_096},
        message_delta={"output_tokens": 612},
    )
    assert usage.input_tokens == 900
    assert usage.cache_read_tokens == 4_096
    assert usage.output_tokens == 612


def test_anthropic_stream_collector_folds_the_event_sequence():
    collector = anthropic.StreamCollector()
    collector.feed(
        {
            "type": "message_start",
            "message": {
                "model": "claude-sonnet-4-20250514",
                "usage": {"input_tokens": 900, "output_tokens": 1, "cache_read_input_tokens": 4_096},
            },
        }
    )
    collector.feed({"type": "content_block_delta", "delta": {"text": "hello"}})
    collector.feed({"type": "message_delta", "usage": {"output_tokens": 612}})

    usage = collector.usage()
    assert usage.output_tokens == 612
    assert usage.input_tokens == 900
    assert collector.response_model == "claude-sonnet-4-20250514"


def test_openai_stream_collector_reads_the_trailing_usage_chunk():
    collector = openai.StreamCollector()
    collector.feed({"model": "gpt-4o-2024-08-06", "choices": [{"delta": {"content": "hi"}}], "usage": None})
    collector.feed({"model": "gpt-4o-2024-08-06", "choices": [{"finish_reason": "stop"}], "usage": None})
    # The usage chunk arrives after finish_reason, with an empty choices array.
    collector.feed(
        {
            "model": "gpt-4o-2024-08-06",
            "choices": [],
            "usage": {"prompt_tokens": 1_000, "completion_tokens": 500,
                      "prompt_tokens_details": {"cached_tokens": 0}},
        }
    )

    usage = collector.usage()
    assert usage.input_tokens == 1_000
    assert usage.output_tokens == 500
    assert collector.response_model == "gpt-4o-2024-08-06"


def test_openai_stream_without_include_usage_reports_absent():
    collector = openai.StreamCollector()
    collector.feed({"model": "gpt-4o", "choices": [{"delta": {"content": "hi"}}]})
    collector.feed({"model": "gpt-4o", "choices": [{"finish_reason": "stop"}]})

    assert collector.usage().source == _wire.SOURCE_ABSENT

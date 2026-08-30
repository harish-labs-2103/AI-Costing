"""Wire format v1 is frozen.

Customers pin this package and run versions of it that are 18 months old. Every
attribute name below is being emitted right now by a deployment nobody can
upgrade, and the server has to keep enriching those spans correctly.

Renaming a key here does not break a test somewhere else — it silently zeroes
out the cost data of every customer still on the old SDK, and nothing in
either system reports an error. That is what this file exists to prevent.

Adding a key is safe. Removing or renaming one requires a new WIRE_VERSION and
a server-side case for the old one.
"""

import pytest

from aicost import WIRE_VERSION, _wire
from aicost.context import Baggage

# The frozen v1 attribute set. Do not edit an existing line.
V1_KEYS = {
    "system": "gen_ai.system",
    "operation_name": "gen_ai.operation.name",
    "request_model": "gen_ai.request.model",
    "response_model": "gen_ai.response.model",
    "usage_input_tokens": "gen_ai.usage.input_tokens",
    "usage_output_tokens": "gen_ai.usage.output_tokens",
    "usage_cache_read": "gen_ai.usage.cache_read_input_tokens",
    "usage_cache_creation": "gen_ai.usage.cache_creation_input_tokens",
    "usage_reasoning": "gen_ai.usage.reasoning_tokens",
    "tenant_id": "aicost.tenant_id",
    "agent_id": "aicost.agent_id",
    "workflow_id": "aicost.workflow_id",
    "run_id": "aicost.run_id",
    "customer_id": "aicost.customer_id",
    "environment": "aicost.environment",
    "feature": "aicost.feature",
    "user_id": "aicost.user_id",
    "streaming": "aicost.streaming",
    "usage_source": "aicost.usage.source",
    "sdk_version": "aicost.sdk.version",
}

V1_LABEL_PREFIX = "aicost.label."
V1_USAGE_SOURCES = {"reported", "estimated", "absent"}


@pytest.mark.parametrize("attr,expected", sorted(V1_KEYS.items()))
def test_v1_attribute_names_are_unchanged(attr, expected):
    assert getattr(_wire, attr.upper()) == expected


def test_v1_label_prefix_is_unchanged():
    assert _wire.LABEL_PREFIX == V1_LABEL_PREFIX


def test_v1_usage_source_values_are_unchanged():
    assert {_wire.SOURCE_REPORTED, _wire.SOURCE_ESTIMATED, _wire.SOURCE_ABSENT} == V1_USAGE_SOURCES


def test_wire_version_is_still_one():
    # If this fails, the change under review is a wire format change. That is
    # allowed — but it needs a server-side case for v1 spans first, because
    # v1 SDKs will keep sending them for years.
    assert WIRE_VERSION == 1


def test_absent_usage_omits_token_keys_rather_than_writing_zero():
    attrs = _wire.Usage(source=_wire.SOURCE_ABSENT).attributes()
    assert _wire.USAGE_INPUT_TOKENS not in attrs
    assert _wire.USAGE_OUTPUT_TOKENS not in attrs
    assert attrs[_wire.USAGE_SOURCE] == "absent"


def test_reported_usage_emits_the_v1_shape():
    attrs = _wire.Usage(
        input_tokens=1_760,
        output_tokens=1_024,
        cache_read_tokens=10_240,
        source=_wire.SOURCE_REPORTED,
    ).attributes()

    assert attrs == {
        "gen_ai.usage.input_tokens": 1_760,
        "gen_ai.usage.output_tokens": 1_024,
        "gen_ai.usage.cache_read_input_tokens": 10_240,
        "aicost.usage.source": "reported",
    }


def test_baggage_emits_the_v1_attribution_shape():
    attrs = Baggage(
        agent_id="research",
        workflow_id="quarterly-report",
        run_id="run-1",
        customer_id="cust-42",
        labels={"team": "platform"},
    ).attributes()

    assert attrs == {
        "aicost.agent_id": "research",
        "aicost.workflow_id": "quarterly-report",
        "aicost.run_id": "run-1",
        "aicost.customer_id": "cust-42",
        "aicost.label.team": "platform",
    }

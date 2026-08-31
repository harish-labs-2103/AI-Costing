"""The wire contract: attribute names and the normalised usage shape.

This module is the single place the span format is defined. It is private, but
it is the most public thing in the package — every one of these strings is a
contract with a server the customer does not control and cannot upgrade in
lockstep.

Changing a key here breaks cost data for every deployed version of this SDK
that is still running. Adding one is safe; renaming one is not. The compat
suite in ``tests/compat`` exists to make that impossible to do by accident.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Dict, Optional

# OpenTelemetry GenAI semantic conventions.
SYSTEM = "gen_ai.system"
OPERATION_NAME = "gen_ai.operation.name"
REQUEST_MODEL = "gen_ai.request.model"
RESPONSE_MODEL = "gen_ai.response.model"

USAGE_INPUT_TOKENS = "gen_ai.usage.input_tokens"
USAGE_OUTPUT_TOKENS = "gen_ai.usage.output_tokens"
USAGE_CACHE_READ = "gen_ai.usage.cache_read_input_tokens"
USAGE_CACHE_CREATION = "gen_ai.usage.cache_creation_input_tokens"
USAGE_REASONING = "gen_ai.usage.reasoning_tokens"

CLOUD_REGION = "cloud.region"

# The aicost namespace: attribution and provenance.
TENANT_ID = "aicost.tenant_id"
AGENT_ID = "aicost.agent_id"
WORKFLOW_ID = "aicost.workflow_id"
RUN_ID = "aicost.run_id"
CUSTOMER_ID = "aicost.customer_id"
ENVIRONMENT = "aicost.environment"
FEATURE = "aicost.feature"
USER_ID = "aicost.user_id"
LABEL_PREFIX = "aicost.label."

# Quality scores carried on the span itself, for checks that run inside the
# same request and already know their verdict when the span closes.
SCORE_PREFIX = "aicost.score."
SCORE_KIND_SUFFIX = ".kind"
SCORE_SOURCE_SUFFIX = ".source"

STREAMING = "aicost.streaming"
USAGE_SOURCE = "aicost.usage.source"
SDK_VERSION = "aicost.sdk.version"
WIRE_VERSION_KEY = "aicost.wire.version"

# Usage provenance. "absent" and a count of zero are different facts, and the
# server must be able to tell them apart.
SOURCE_REPORTED = "reported"
SOURCE_ESTIMATED = "estimated"
SOURCE_ABSENT = "absent"


@dataclass(frozen=True)
class Usage:
    """Normalised token accounting.

    Every provider is mapped onto this shape here, in the SDK, rather than on
    the server. Two reasons: the provider response is only available here in
    full, and normalising once at the edge means the server never needs a
    conditional per provider per SDK version.

    Rules, identical to the server's:

    * ``input_tokens`` excludes cached reads and cache writes. OpenAI's
      ``prompt_tokens`` includes cached tokens and Anthropic's
      ``input_tokens`` does not; both are normalised to uncached input.
    * ``output_tokens`` includes ``reasoning_tokens``. Reasoning is billed as
      output; counting it twice inflates every reasoning-model call.
    * ``source`` distinguishes reported, estimated and absent.
    """

    input_tokens: int = 0
    output_tokens: int = 0
    cache_read_tokens: int = 0
    cache_write_tokens: int = 0
    reasoning_tokens: int = 0
    source: str = SOURCE_ABSENT

    @property
    def known(self) -> bool:
        return self.source == SOURCE_REPORTED

    def attributes(self) -> Dict[str, object]:
        """Render as span attributes.

        When usage is absent the token keys are omitted entirely rather than
        written as zero. A zero the server cannot distinguish from a real zero
        is a call that silently prices as free.
        """
        attrs: Dict[str, object] = {USAGE_SOURCE: self.source}
        if not self.known and self.source != SOURCE_ESTIMATED:
            return attrs

        attrs[USAGE_INPUT_TOKENS] = self.input_tokens
        attrs[USAGE_OUTPUT_TOKENS] = self.output_tokens
        if self.cache_read_tokens:
            attrs[USAGE_CACHE_READ] = self.cache_read_tokens
        if self.cache_write_tokens:
            attrs[USAGE_CACHE_CREATION] = self.cache_write_tokens
        if self.reasoning_tokens:
            attrs[USAGE_REASONING] = self.reasoning_tokens
        return attrs


ABSENT = Usage()


def coerce_int(value: Optional[Any]) -> int:
    """Read a token count defensively.

    Provider SDKs return ints, but a mocked client, a proxy, or a future field
    can hand back ``None`` or a string. A TypeError raised inside our
    instrumentation would surface as a crash in the customer's request path,
    and no cost feature is worth that.
    """
    if value is None:
        return 0
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


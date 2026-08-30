# aicost — Python SDK

Cost attribution for AI applications. OpenTelemetry-native.

```bash
pip install aicost
```

```python
import aicost
from openai import OpenAI

aicost.init(api_key="ak_...", endpoint="https://api.aicost.dev")

client = OpenAI()

@aicost.agent("research")
def research(question: str) -> str:
    response = client.chat.completions.create(
        model="gpt-4o",
        messages=[{"role": "user", "content": question}],
    )
    return response.choices[0].message.content
```

Every model call inside `research` is attributed to that agent and priced
against the rate card that was in force when the call happened.

## What is captured

Token counts, model, region, timing, and attribution. **No prompt or completion
content by default.** `redaction_mode` controls that:

| Mode | Behaviour |
|---|---|
| `metadata` *(default)* | No content leaves the process. |
| `hashed` | Content replaced by a salted digest — enough to compare calls, not to read them. |
| `full` | Content captured with pattern redaction applied. Opt-in. |

Redaction runs **before** anything is exported, inside your process. Nothing
scrubs content server-side, because by then it has already crossed the network.

## Attribution

```python
@aicost.workflow("quarterly-report")      # groups a multi-step run
@aicost.agent("summariser")               # attributes the calls inside
async def summarise(doc): ...

with aicost.scope(customer_id="cust-42"): # per-customer cost of goods sold
    await summarise(doc)
```

Attribution lives in `contextvars`, so it follows async tasks and thread pools
and cannot leak between concurrent runs.

## Streaming

OpenAI reports **no token counts** for a streaming call unless you pass
`stream_options={"include_usage": True}`. The SDK does not set this for you —
it adds a chunk to the stream your own code iterates, and changing the shape of
your response to improve our telemetry is not our call to make.

Without it, those calls are recorded as **unknown cost**, never as zero. A
warning is logged once per process.

Anthropic streaming is handled automatically: input tokens come from
`message_start` and the final output count from `message_delta`.

## Failure behaviour

- The export buffer is bounded and never blocks your request path.
- Spans dropped because the buffer was full are counted; read
  `aicost.dropped_spans()`.
- Instrumentation never raises into your code. If anything in the SDK fails,
  the underlying provider call proceeds unwrapped.
- `AICOST_DISABLED=true` turns the SDK into a no-op without a code change.

## Configuration

| Environment variable | Default |
|---|---|
| `AICOST_ENDPOINT` | `http://localhost:8080` |
| `AICOST_API_KEY` | — |
| `AICOST_ENVIRONMENT` | `development` |
| `AICOST_REDACTION_MODE` | `metadata` |
| `AICOST_QUEUE_SIZE` | `10000` |
| `AICOST_DISABLED` | `false` |

Explicit arguments to `init()` win over the environment.

## Compatibility

`WIRE_VERSION` is the span format. It moves only when the attributes change in
a way the server must know about, and the server keeps enriching every version
ever shipped — `tests/compat/` is what enforces that.

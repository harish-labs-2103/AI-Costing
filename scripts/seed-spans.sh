#!/usr/bin/env bash
# Post a handful of OTLP spans to the local stack so the dashboard has
# something in it.
#
# OTLP/JSON rather than protobuf so this stays a shell script with no build
# step — the intake accepts both.

set -euo pipefail

ENDPOINT="${AICOST_ENDPOINT:-http://localhost:18080}"
API_KEY="${AICOST_API_KEY:-dev-ingest-key}"

now_nanos() { python3 -c 'import time; print(int(time.time()*1e9))'; }

send() {
  # The provider is per model, not a constant. Labelling an Anthropic model as
  # openai resolves against a rate card that has no such entry, and the span is
  # correctly stored as unpriced — which looks like a platform bug to anyone
  # running `make seed` to see the product work for the first time.
  local provider="$1" model="$2" agent="$3" customer="$4" input="$5" output="$6" cached="$7" minutes_ago="$8"
  local end start
  end=$(python3 -c "import time; print(int((time.time()-$minutes_ago*60)*1e9))")
  start=$((end - 900000000))
  local trace span
  trace=$(openssl rand -hex 16)
  span=$(openssl rand -hex 8)

  curl -sS -o /dev/null -w "  %{http_code}  $model  $agent\n" \
    -X POST "$ENDPOINT/v1/traces" \
    -H "Content-Type: application/json" \
    -H "Authorization: Bearer $API_KEY" \
    -d @- <<JSON
{
  "resourceSpans": [{
    "resource": {"attributes": [
      {"key": "service.name", "value": {"stringValue": "seed"}},
      {"key": "aicost.environment", "value": {"stringValue": "production"}}
    ]},
    "scopeSpans": [{
      "spans": [{
        "traceId": "$trace",
        "spanId": "$span",
        "name": "chat $model",
        "kind": 3,
        "startTimeUnixNano": "$start",
        "endTimeUnixNano": "$end",
        "attributes": [
          {"key": "gen_ai.system", "value": {"stringValue": "$provider"}},
          {"key": "gen_ai.operation.name", "value": {"stringValue": "chat"}},
          {"key": "gen_ai.request.model", "value": {"stringValue": "$model"}},
          {"key": "gen_ai.response.model", "value": {"stringValue": "$model"}},
          {"key": "gen_ai.usage.input_tokens", "value": {"intValue": "$input"}},
          {"key": "gen_ai.usage.output_tokens", "value": {"intValue": "$output"}},
          {"key": "gen_ai.usage.cache_read_input_tokens", "value": {"intValue": "$cached"}},
          {"key": "aicost.agent_id", "value": {"stringValue": "$agent"}},
          {"key": "aicost.customer_id", "value": {"stringValue": "$customer"}}
        ],
        "status": {"code": 1}
      }]
    }]
  }]
}
JSON
}

echo "seeding $ENDPOINT"
for i in $(seq 1 12); do
  send "openai"    "gpt-4o-2024-08-06"        "research"  "cust-1" $((2000 + RANDOM % 4000)) $((300 + RANDOM % 700)) $((RANDOM % 2000)) $((i * 7))
  send "openai"    "gpt-4o-mini-2024-07-18"   "summarise" "cust-2" $((800 + RANDOM % 1200))  $((100 + RANDOM % 300)) 0 $((i * 11))
  send "anthropic" "claude-sonnet-4-20250514" "review"    "cust-1" $((1500 + RANDOM % 2500)) $((200 + RANDOM % 500)) 0 $((i * 5))
done

echo
echo "done. open http://localhost:13000"

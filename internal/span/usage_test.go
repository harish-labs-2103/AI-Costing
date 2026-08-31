package span

import (
	"errors"
	"strings"
	"testing"
)

func TestParseOpenAIUsage_SubtractsCachedFromPrompt(t *testing.T) {
	// prompt_tokens is the whole prompt; cached_tokens is the discounted
	// portion of it. Billing the full prompt at input rate AND the cached
	// tokens at cache rate charges the customer twice for the same tokens.
	body := []byte(`{
	  "usage": {
	    "prompt_tokens": 1000,
	    "completion_tokens": 250,
	    "total_tokens": 1250,
	    "prompt_tokens_details": {"cached_tokens": 800},
	    "completion_tokens_details": {"reasoning_tokens": 100}
	  }
	}`)

	u, err := ParseOpenAIUsage(body)
	if err != nil {
		t.Fatalf("ParseOpenAIUsage: %v", err)
	}
	if u.InputTokens != 200 {
		t.Errorf("InputTokens = %d, want 200 (1000 prompt - 800 cached)", u.InputTokens)
	}
	if u.CacheReadTokens != 800 {
		t.Errorf("CacheReadTokens = %d, want 800", u.CacheReadTokens)
	}
	if u.OutputTokens != 250 {
		t.Errorf("OutputTokens = %d, want 250 (reasoning is included, not added)", u.OutputTokens)
	}
	if u.ReasoningTokens != 100 {
		t.Errorf("ReasoningTokens = %d, want 100", u.ReasoningTokens)
	}
	if u.Source != UsageReported {
		t.Errorf("Source = %q, want %q", u.Source, UsageReported)
	}
}

func TestParseOpenAIUsage_StreamingWithoutIncludeUsage(t *testing.T) {
	// The trap. stream=true without stream_options.include_usage yields a
	// perfectly valid final chunk carrying usage: null. Reporting zero cost
	// here is how a tool silently loses most of a production bill.
	body := []byte(`{
	  "id": "chatcmpl-123",
	  "object": "chat.completion.chunk",
	  "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
	  "usage": null
	}`)

	u, err := ParseOpenAIUsage(body)
	if !errors.Is(err, ErrUsageAbsent) {
		t.Fatalf("error = %v, want ErrUsageAbsent", err)
	}
	if u.Source != UsageAbsent {
		t.Errorf("Source = %q, want %q", u.Source, UsageAbsent)
	}
	if u.Known() {
		t.Error("Known() = true for an absent usage object; unknown must not read as zero")
	}
}

func TestParseOpenAIUsage_CachedExceedingPromptIsRejected(t *testing.T) {
	body := []byte(`{"usage":{"prompt_tokens":100,"completion_tokens":10,
	  "prompt_tokens_details":{"cached_tokens":150}}}`)
	if _, err := ParseOpenAIUsage(body); err == nil {
		t.Fatal("want error when cached_tokens exceed prompt_tokens, got nil")
	}
}

func TestParseAnthropicUsage_CacheTokensAreAdditive(t *testing.T) {
	// Anthropic's input_tokens already excludes cache reads and writes.
	// Subtracting them here — the habit carried over from OpenAI — under-bills.
	body := []byte(`{
	  "usage": {
	    "input_tokens": 120,
	    "output_tokens": 400,
	    "cache_creation_input_tokens": 2000,
	    "cache_read_input_tokens": 8000
	  }
	}`)

	u, err := ParseAnthropicUsage(body)
	if err != nil {
		t.Fatalf("ParseAnthropicUsage: %v", err)
	}
	if u.InputTokens != 120 {
		t.Errorf("InputTokens = %d, want 120 (unchanged; cache classes are separate)", u.InputTokens)
	}
	if u.CacheWriteTokens != 2000 {
		t.Errorf("CacheWriteTokens = %d, want 2000", u.CacheWriteTokens)
	}
	if u.CacheReadTokens != 8000 {
		t.Errorf("CacheReadTokens = %d, want 8000", u.CacheReadTokens)
	}
}

func TestParseAnthropicUsage_StreamingDeltaIsCumulative(t *testing.T) {
	// message_start carries input and a placeholder output count;
	// message_delta carries the FINAL cumulative output. Taking output from
	// message_start bills 1 token; summing every delta bills it many times.
	body := []byte(`{
	  "type": "message",
	  "message": {"usage": {"input_tokens": 900, "output_tokens": 1,
	                        "cache_read_input_tokens": 4096}},
	  "message_delta": {"usage": {"output_tokens": 612}}
	}`)

	u, err := ParseAnthropicUsage(body)
	if err != nil {
		t.Fatalf("ParseAnthropicUsage: %v", err)
	}
	if u.InputTokens != 900 {
		t.Errorf("InputTokens = %d, want 900 (from message_start)", u.InputTokens)
	}
	if u.CacheReadTokens != 4096 {
		t.Errorf("CacheReadTokens = %d, want 4096 (from message_start)", u.CacheReadTokens)
	}
	if u.OutputTokens != 612 {
		t.Errorf("OutputTokens = %d, want 612 (final cumulative from message_delta)", u.OutputTokens)
	}
}

func TestParseBedrockUsage_StreamMetadataEvent(t *testing.T) {
	body := []byte(`{"metadata":{"usage":{"inputTokens":1500,"outputTokens":300,
	  "cacheReadInputTokens":256}}}`)

	u, err := ParseBedrockUsage(body)
	if err != nil {
		t.Fatalf("ParseBedrockUsage: %v", err)
	}
	if u.InputTokens != 1500 || u.OutputTokens != 300 || u.CacheReadTokens != 256 {
		t.Errorf("got %+v, want input=1500 output=300 cacheRead=256", u)
	}
}

func TestParseBedrockUsage_NoUsageAnywhere(t *testing.T) {
	body := []byte(`{"contentBlockDelta":{"delta":{"text":"hello"}}}`)
	if _, err := ParseBedrockUsage(body); !errors.Is(err, ErrUsageAbsent) {
		t.Fatalf("error = %v, want ErrUsageAbsent", err)
	}
}

func TestParseUsage_UnknownProvider(t *testing.T) {
	if _, err := ParseUsage(ProviderUnknown, []byte(`{}`)); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("error = %v, want ErrUnknownProvider", err)
	}
}

func TestUsageValidate_ReasoningCannotExceedOutput(t *testing.T) {
	u := Usage{OutputTokens: 10, ReasoningTokens: 40, Source: UsageReported}
	if err := u.Validate(); err == nil {
		t.Fatal("want error when reasoning exceeds output, got nil")
	}
}

func TestApplyAttributes_NormalisesProviderAndUsage(t *testing.T) {
	var s Span
	s.ApplyAttributes(map[string]string{
		AttrSystem:            "aws_bedrock",
		AttrOperationName:     "chat",
		AttrRequestModel:      "claude-sonnet-4",
		AttrResponseModel:     "anthropic.claude-sonnet-4-20250514-v1:0",
		AttrCloudRegion:       "us-east-1",
		AttrStreaming:         "true",
		AttrUsageInputTokens:  "1200",
		AttrUsageOutputTokens: "340",
		AttrUsageCacheRead:    "2048",
		"aicost.tenant_id":    "acme",
	})

	if s.Provider != ProviderBedrock {
		t.Errorf("Provider = %q, want %q", s.Provider, ProviderBedrock)
	}
	if s.BillingModel() != "anthropic.claude-sonnet-4-20250514-v1:0" {
		t.Errorf("BillingModel() = %q, want the response model", s.BillingModel())
	}
	if !s.Streaming {
		t.Error("Streaming = false, want true")
	}
	if s.Usage.InputTokens != 1200 || s.Usage.CacheReadTokens != 2048 {
		t.Errorf("Usage = %+v, want input=1200 cacheRead=2048", s.Usage)
	}
	if s.Usage.Source != UsageReported {
		t.Errorf("Usage.Source = %q, want %q", s.Usage.Source, UsageReported)
	}
	if v, ok := s.Attribute("aicost.tenant_id"); !ok || v != "acme" {
		t.Error("unrecognised attributes must be preserved for attribution")
	}
}

func TestApplyAttributes_NoTokenKeysMeansAbsentNotZero(t *testing.T) {
	var s Span
	s.ApplyAttributes(map[string]string{
		AttrSystem:       "openai",
		AttrRequestModel: "gpt-4o",
	})
	if s.Usage.Source != UsageAbsent {
		t.Errorf("Usage.Source = %q, want %q", s.Usage.Source, UsageAbsent)
	}
}

func TestParseProvider_KeepsCustomNames(t *testing.T) {
	// Customers run self-hosted models, fine-tunes and internal gateways.
	// Discarding the provider name made their spans unattributable to a host
	// and their pricing unaddressable.
	for _, name := range []string{"acme-internal", "vllm", "together.ai", "my_gateway", "ollama"} {
		if got := ParseProvider(name); string(got) != name {
			t.Errorf("ParseProvider(%q) = %q, want it preserved", name, got)
		}
		if !ParseProvider(name).Custom() {
			t.Errorf("%q should report as a custom provider", name)
		}
	}
}

func TestParseProvider_BuiltInsStillCanonicalise(t *testing.T) {
	if got := ParseProvider("aws_bedrock"); got != ProviderBedrock {
		t.Errorf("ParseProvider(aws_bedrock) = %q, want %q", got, ProviderBedrock)
	}
	if ParseProvider("openai").Custom() {
		t.Error("openai is built in, not custom; reconciliation depends on the distinction")
	}
}

func TestParseProvider_RejectsValuesThatShouldNotReachAColumn(t *testing.T) {
	// The value lands in a pricing key, a LowCardinality dictionary and a JSON
	// response. None of those want arbitrary bytes.
	for _, bad := range []string{
		"",
		"   ",
		"9lives", // must start with a letter
		"has space",
		"semi;colon",
		"quote'injection",
		"newline\nvalue",
		strings.Repeat("a", MaxProviderLen+1),
	} {
		if got := ParseProvider(bad); got != ProviderUnknown {
			t.Errorf("ParseProvider(%q) = %q, want it rejected", bad, got)
		}
	}
}

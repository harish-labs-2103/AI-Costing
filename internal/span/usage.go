package span

import (
	"encoding/json"
	"errors"
	"fmt"
)

// UsageSource records how a token count was obtained. It exists because
// "0 tokens" and "the provider did not tell us" are different facts, and
// collapsing them is how a dashboard silently under-reports spend.
type UsageSource string

const (
	// UsageReported: the provider returned a usage object and we parsed it.
	UsageReported UsageSource = "reported"
	// UsageAbsent: no usage was available. Cost for this span is unknown,
	// not zero. Downstream must mark it, not bill it.
	UsageAbsent UsageSource = "absent"
	// UsageEstimated: counts were derived locally (tokeniser or heuristic).
	// Reconciliation treats these as low-confidence.
	UsageEstimated UsageSource = "estimated"
)

// Sentinel errors owned by this package.
var (
	ErrUsageAbsent     = errors.New("span: provider returned no usage")
	ErrUnknownProvider = errors.New("span: no usage parser for provider")
	ErrNegativeTokens  = errors.New("span: negative token count")
)

// Usage is the normalised token accounting for one call.
//
// Normalisation contract — every provider is mapped onto these rules, because
// the cost calculator must not carry provider conditionals:
//
//   - InputTokens excludes anything served from or written to cache. Providers
//     disagree here: OpenAI's prompt_tokens INCLUDES cached tokens, Anthropic's
//     input_tokens EXCLUDES them. Both are normalised to "uncached input".
//   - CacheReadTokens and CacheWriteTokens are separate classes because they
//     are separate line items on the invoice (typically 0.1x and 1.25x input).
//   - OutputTokens INCLUDES ReasoningTokens. Reasoning tokens are billed as
//     output; they are tracked separately for reporting only. Adding them to
//     the total again double-charges every o-series call.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64

	// ReasoningTokens is a subset of OutputTokens, not an addition to it.
	ReasoningTokens int64

	Source UsageSource
}

// TotalTokens is for display only. Never price against it — the classes have
// different rates.
func (u Usage) TotalTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Known reports whether the provider actually told us the token counts.
func (u Usage) Known() bool { return u.Source == UsageReported }

// Validate rejects impossible accounting.
func (u Usage) Validate() error {
	for name, v := range map[string]int64{
		"input": u.InputTokens, "output": u.OutputTokens,
		"cache_read": u.CacheReadTokens, "cache_write": u.CacheWriteTokens,
		"reasoning": u.ReasoningTokens,
	} {
		if v < 0 {
			return fmt.Errorf("%w: %s=%d", ErrNegativeTokens, name, v)
		}
	}
	if u.ReasoningTokens > u.OutputTokens {
		return fmt.Errorf("span: reasoning tokens (%d) exceed output tokens (%d); reasoning is a subset of output",
			u.ReasoningTokens, u.OutputTokens)
	}
	return nil
}

// ParseUsage reads a raw provider response body into normalised Usage.
//
// Callers get (Usage{Source: UsageAbsent}, ErrUsageAbsent) when the payload is
// well-formed but carries no usage — the streaming case. That is a valid,
// expected outcome, not a parse failure, and it must stay distinguishable from
// a malformed body.
func ParseUsage(p Provider, body []byte) (Usage, error) {
	switch p {
	case ProviderOpenAI, ProviderAzureOpenAI:
		return ParseOpenAIUsage(body)
	case ProviderAnthropic:
		return ParseAnthropicUsage(body)
	case ProviderBedrock:
		return ParseBedrockUsage(body)
	default:
		return Usage{Source: UsageAbsent}, fmt.Errorf("%w: %q", ErrUnknownProvider, p)
	}
}

// --- OpenAI -----------------------------------------------------------------

type openAIResponse struct {
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		TotalTokens      int64 `json:"total_tokens"`

		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
			AudioTokens  int64 `json:"audio_tokens"`
		} `json:"prompt_tokens_details"`

		CompletionTokensDetails *struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
			AudioTokens     int64 `json:"audio_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

// ParseOpenAIUsage normalises an OpenAI (or Azure OpenAI) chat completion body.
//
// The streaming trap: with stream=true, OpenAI omits the usage object entirely
// unless the caller passed stream_options={"include_usage": true}. The final
// chunk before [DONE] looks perfectly valid and has usage: null. Treating that
// as zero tokens is the single most common way an AI cost tool under-reports —
// streaming is the default in production, so the error is not a rounding
// artefact, it is most of the bill.
//
// Second trap: prompt_tokens is the TOTAL prompt, cached tokens included. The
// uncached input that bills at full rate is prompt_tokens - cached_tokens.
func ParseOpenAIUsage(body []byte) (Usage, error) {
	var r openAIResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return Usage{Source: UsageAbsent}, fmt.Errorf("span: parse openai usage: %w", err)
	}
	if r.Usage == nil {
		return Usage{Source: UsageAbsent}, ErrUsageAbsent
	}

	var cached, reasoning int64
	if d := r.Usage.PromptTokensDetails; d != nil {
		cached = d.CachedTokens
	}
	if d := r.Usage.CompletionTokensDetails; d != nil {
		reasoning = d.ReasoningTokens
	}

	input := r.Usage.PromptTokens - cached
	if input < 0 {
		// Defensive: a provider bug here would otherwise produce a credit.
		return Usage{Source: UsageAbsent}, fmt.Errorf(
			"span: openai cached_tokens (%d) exceed prompt_tokens (%d)", cached, r.Usage.PromptTokens)
	}

	u := Usage{
		InputTokens:     input,
		OutputTokens:    r.Usage.CompletionTokens,
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
		Source:          UsageReported,
	}
	return u, u.Validate()
}

// --- Anthropic --------------------------------------------------------------

type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type anthropicResponse struct {
	// Non-streaming message.
	Usage *anthropicUsage `json:"usage"`

	// Streaming: the SDK is expected to fold the event sequence into this
	// shape before handing it over. message_start carries input tokens and a
	// provisional output count; message_delta carries the FINAL cumulative
	// output count, not an increment. Summing message_delta usage across
	// events over-counts output on every long response.
	Type    string `json:"type"`
	Message *struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	MessageDelta *struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message_delta"`
}

// ParseAnthropicUsage normalises an Anthropic Messages API body, non-streaming
// or the folded streaming envelope.
//
// Anthropic's input_tokens EXCLUDES both cache_creation_input_tokens and
// cache_read_input_tokens, the opposite of OpenAI. Subtracting cache reads
// here — the instinct carried over from the OpenAI adapter — under-bills every
// cached call.
func ParseAnthropicUsage(body []byte) (Usage, error) {
	var r anthropicResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return Usage{Source: UsageAbsent}, fmt.Errorf("span: parse anthropic usage: %w", err)
	}

	base := r.Usage
	if base == nil && r.Message != nil {
		base = r.Message.Usage
	}
	if base == nil && r.MessageDelta != nil {
		base = r.MessageDelta.Usage
	}
	if base == nil {
		return Usage{Source: UsageAbsent}, ErrUsageAbsent
	}

	u := Usage{
		InputTokens:      base.InputTokens,
		OutputTokens:     base.OutputTokens,
		CacheReadTokens:  base.CacheReadInputTokens,
		CacheWriteTokens: base.CacheCreationInputTokens,
		Source:           UsageReported,
	}

	// message_start reports output_tokens as a placeholder (usually 1..4) and
	// message_delta reports the real total. When both are present the delta
	// wins for output while message_start owns input, because message_delta
	// omits input entirely.
	if r.Message != nil && r.Message.Usage != nil && r.MessageDelta != nil && r.MessageDelta.Usage != nil {
		u.InputTokens = r.Message.Usage.InputTokens
		u.CacheReadTokens = r.Message.Usage.CacheReadInputTokens
		u.CacheWriteTokens = r.Message.Usage.CacheCreationInputTokens
		u.OutputTokens = r.MessageDelta.Usage.OutputTokens
	}

	return u, u.Validate()
}

// --- Bedrock ----------------------------------------------------------------

type bedrockResponse struct {
	Usage *struct {
		InputTokens           int64 `json:"inputTokens"`
		OutputTokens          int64 `json:"outputTokens"`
		TotalTokens           int64 `json:"totalTokens"`
		CacheReadInputTokens  int64 `json:"cacheReadInputTokens"`
		CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	} `json:"usage"`

	// ConverseStream delivers usage only on the trailing metadata event.
	Metadata *struct {
		Usage *struct {
			InputTokens           int64 `json:"inputTokens"`
			OutputTokens          int64 `json:"outputTokens"`
			CacheReadInputTokens  int64 `json:"cacheReadInputTokens"`
			CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
		} `json:"usage"`
	} `json:"metadata"`
}

// ParseBedrockUsage normalises a Bedrock Converse or ConverseStream body.
//
// Bedrock uses camelCase where the native APIs use snake_case, and on
// ConverseStream the usage lives on the final `metadata` event — a consumer
// that stops reading at the last contentBlockDelta gets nothing.
//
// Like Anthropic, inputTokens excludes cache tokens.
func ParseBedrockUsage(body []byte) (Usage, error) {
	var r bedrockResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return Usage{Source: UsageAbsent}, fmt.Errorf("span: parse bedrock usage: %w", err)
	}

	if r.Usage != nil {
		u := Usage{
			InputTokens:      r.Usage.InputTokens,
			OutputTokens:     r.Usage.OutputTokens,
			CacheReadTokens:  r.Usage.CacheReadInputTokens,
			CacheWriteTokens: r.Usage.CacheWriteInputTokens,
			Source:           UsageReported,
		}
		return u, u.Validate()
	}
	if r.Metadata != nil && r.Metadata.Usage != nil {
		m := r.Metadata.Usage
		u := Usage{
			InputTokens:      m.InputTokens,
			OutputTokens:     m.OutputTokens,
			CacheReadTokens:  m.CacheReadInputTokens,
			CacheWriteTokens: m.CacheWriteInputTokens,
			Source:           UsageReported,
		}
		return u, u.Validate()
	}
	return Usage{Source: UsageAbsent}, ErrUsageAbsent
}

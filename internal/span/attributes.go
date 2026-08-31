package span

import (
	"strconv"
	"strings"
)

// OpenTelemetry GenAI semantic convention keys. These are the wire contract
// with every SDK — ours and third-party instrumentation alike — so they are
// named constants rather than string literals scattered through the receiver.
const (
	AttrSystem        = "gen_ai.system"
	AttrOperationName = "gen_ai.operation.name"
	AttrRequestModel  = "gen_ai.request.model"
	AttrResponseModel = "gen_ai.response.model"

	AttrUsageInputTokens  = "gen_ai.usage.input_tokens"
	AttrUsageOutputTokens = "gen_ai.usage.output_tokens"

	// Cache and reasoning classes are not in the stable convention yet, but
	// every provider bills for them. These are the keys the ecosystem has
	// converged on; the legacy aliases below are still emitted by older SDKs.
	AttrUsageCacheRead     = "gen_ai.usage.cache_read_input_tokens"
	AttrUsageCacheCreation = "gen_ai.usage.cache_creation_input_tokens"
	AttrUsageReasoning     = "gen_ai.usage.reasoning_tokens"

	AttrLegacyPromptTokens     = "gen_ai.usage.prompt_tokens"
	AttrLegacyCompletionTokens = "gen_ai.usage.completion_tokens"

	// Deployment location. Bedrock and Azure price the same model differently
	// per region, so a missing region is a pricing ambiguity, not a detail.
	AttrCloudRegion = "cloud.region"
	AttrAWSRegion   = "aws.region"
	AttrServerAddr  = "server.address"

	// Our own namespace, emitted by the aicost SDK.
	AttrStreaming   = "aicost.streaming"
	AttrUsageSource = "aicost.usage.source"
	AttrSDKVersion  = "aicost.sdk.version"
)

// canonicalProvider maps the aliases that real instrumentation emits onto our
// Provider values. Third-party libraries disagree on spelling; the disagreement
// is resolved once, here, rather than in every consumer.
var canonicalProvider = map[string]Provider{
	"openai":          ProviderOpenAI,
	"openai.chat":     ProviderOpenAI,
	"anthropic":       ProviderAnthropic,
	"aws.bedrock":     ProviderBedrock,
	"aws_bedrock":     ProviderBedrock,
	"bedrock":         ProviderBedrock,
	"amazon.bedrock":  ProviderBedrock,
	"azure.ai.openai": ProviderAzureOpenAI,
	"az.ai.openai":    ProviderAzureOpenAI,
	"azure_openai":    ProviderAzureOpenAI,
	"gcp.gemini":      ProviderGemini,
	"gcp.vertex_ai":   ProviderGemini,
	"vertex_ai":       ProviderGemini,
	"google.gemini":   ProviderGemini,
}

// MaxProviderLen bounds a custom provider name. Provider is stored in a
// LowCardinality column, so the value is part of a dictionary that lives in
// memory on every query.
const MaxProviderLen = 64

// ParseProvider resolves a gen_ai.system value to a Provider.
//
// A value that is not a known alias is kept as-is rather than discarded.
// Customers run self-hosted models, fine-tunes and internal gateways, and
// their spans carry a provider name we have never seen — "acme-internal",
// "vllm", "together". Returning unknown for those threw away the only
// identifier distinguishing one internal model host from another, and made
// their pricing unaddressable.
//
// Custom names are constrained rather than trusted: lowercased, bounded, and
// restricted to a conservative charset. The value reaches a pricing key, a
// LowCardinality column and a JSON response, and none of those want arbitrary
// bytes.
func ParseProvider(s string) Provider {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "" {
		return ProviderUnknown
	}
	if p, ok := canonicalProvider[v]; ok {
		return p
	}
	if !validCustomProvider(v) {
		return ProviderUnknown
	}
	return Provider(v)
}

// Custom reports whether p is a customer-defined provider rather than one of
// the built-in adapters. Reconciliation against a provider's own billing API
// is only possible for the built-ins.
func (p Provider) Custom() bool {
	if p == ProviderUnknown {
		return false
	}
	_, builtin := canonicalProvider[string(p)]
	return !builtin
}

func validCustomProvider(v string) bool {
	if len(v) > MaxProviderLen {
		return false
	}
	// Must start with a letter, so a name can never be read as a number and
	// can never be empty-ish.
	if v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

var canonicalOperation = map[string]Operation{
	"chat":             OperationChat,
	"chat.completions": OperationChat,
	"embeddings":       OperationEmbedding,
	"embedding":        OperationEmbedding,
	"text_completion":  OperationCompletion,
	"completion":       OperationCompletion,
}

// ParseOperation resolves a gen_ai.operation.name value.
func ParseOperation(s string) Operation {
	if o, ok := canonicalOperation[strings.ToLower(strings.TrimSpace(s))]; ok {
		return o
	}
	return OperationUnknown
}

// ApplyAttributes fills the semantic-convention fields of s from attrs and
// keeps every attribute in s.Attributes.
//
// Attributes are never dropped: attribution baggage, customer dimensions and
// anything a future feature needs are all read back out of the same map. The
// receiver owns identity and timing; this owns meaning.
func (s *Span) ApplyAttributes(attrs map[string]string) {
	if s.Attributes == nil {
		s.Attributes = make(map[string]string, len(attrs))
	}
	for k, v := range attrs {
		s.Attributes[k] = v
	}

	if v, ok := attrs[AttrSystem]; ok {
		s.Provider = ParseProvider(v)
	}
	if v, ok := attrs[AttrOperationName]; ok {
		s.Operation = ParseOperation(v)
	}
	if v, ok := attrs[AttrRequestModel]; ok {
		s.RequestModel = strings.TrimSpace(v)
	}
	if v, ok := attrs[AttrResponseModel]; ok {
		s.ResponseModel = strings.TrimSpace(v)
	}

	if r := firstNonEmpty(attrs[AttrCloudRegion], attrs[AttrAWSRegion]); r != "" {
		s.Region = r
	}
	if v, ok := attrs[AttrStreaming]; ok {
		s.Streaming, _ = strconv.ParseBool(v)
	}

	s.Usage = usageFromAttributes(attrs)
}

// usageFromAttributes reads token counts already normalised by the SDK.
//
// The SDK is responsible for applying the provider normalisation rules in
// usage.go before emitting, so this is a straight read. Where the SDK could not
// determine usage — the unset stream_options case — it omits the keys entirely
// and the source is absent, which is a different fact from zero.
func usageFromAttributes(attrs map[string]string) Usage {
	in, inOK := atoi64(attrs[AttrUsageInputTokens])
	if !inOK {
		in, inOK = atoi64(attrs[AttrLegacyPromptTokens])
	}
	out, outOK := atoi64(attrs[AttrUsageOutputTokens])
	if !outOK {
		out, outOK = atoi64(attrs[AttrLegacyCompletionTokens])
	}
	cacheRead, crOK := atoi64(attrs[AttrUsageCacheRead])
	cacheWrite, cwOK := atoi64(attrs[AttrUsageCacheCreation])
	reasoning, _ := atoi64(attrs[AttrUsageReasoning])

	u := Usage{
		InputTokens:      in,
		OutputTokens:     out,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		ReasoningTokens:  reasoning,
		Source:           UsageAbsent,
	}
	if inOK || outOK || crOK || cwOK {
		u.Source = UsageReported
	}
	// An SDK that estimated counts locally says so explicitly; we never infer
	// confidence we were not given.
	if src := attrs[AttrUsageSource]; src != "" {
		switch UsageSource(src) {
		case UsageReported, UsageEstimated, UsageAbsent:
			u.Source = UsageSource(src)
		}
	}
	return u
}

func atoi64(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// Some instrumentation emits token counts as floats ("1024.0").
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return 0, false
		}
		return int64(f), true
	}
	return v, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

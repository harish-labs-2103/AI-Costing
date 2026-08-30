package attribution

import (
	"errors"
	"strings"
	"testing"

	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

func TestFromSpan_ReadsAicostNamespace(t *testing.T) {
	s := span.Span{TraceID: "trace-1", Attributes: map[string]string{
		KeyTenantID:            "acme",
		KeyAgentID:             "research-agent",
		KeyWorkflowID:          "quarterly-report",
		KeyCustomerID:          "cust-42",
		KeyEnvironment:         "production",
		LabelPrefix + "team":   "platform",
		LabelPrefix + "region": "emea",
	}}

	b := FromSpan(s)
	if b.TenantID != "acme" || b.AgentID != "research-agent" || b.CustomerID != "cust-42" {
		t.Fatalf("got %+v", b)
	}
	if b.Labels["team"] != "platform" || b.Labels["region"] != "emea" {
		t.Errorf("labels = %v", b.Labels)
	}
}

func TestFromSpan_AcceptsThirdPartyAttributeSpellings(t *testing.T) {
	// Customers arrive with existing OTel instrumentation. Requiring them to
	// re-tag every span before they can see a number is how a trial dies.
	s := span.Span{TraceID: "trace-2", Attributes: map[string]string{
		"tenant.id":                   "globex",
		"gen_ai.agent.name":           "summariser",
		"deployment.environment.name": "staging",
		"enduser.id":                  "sha256:abc",
	}}

	b := FromSpan(s)
	if b.TenantID != "globex" {
		t.Errorf("TenantID = %q, want globex", b.TenantID)
	}
	if b.AgentID != "summariser" {
		t.Errorf("AgentID = %q, want summariser", b.AgentID)
	}
	if b.Environment != "staging" {
		t.Errorf("Environment = %q, want staging", b.Environment)
	}
	if b.UserID != "sha256:abc" {
		t.Errorf("UserID = %q", b.UserID)
	}
}

func TestFromSpan_FallsBackToTraceIDForRun(t *testing.T) {
	b := FromSpan(span.Span{TraceID: "0af7651916cd43dd", Attributes: map[string]string{
		KeyTenantID: "acme",
	}})
	if b.RunID != "0af7651916cd43dd" {
		t.Errorf("RunID = %q, want the trace id so multi-step runs still group", b.RunID)
	}
}

func TestValidate_TenantIsRequired(t *testing.T) {
	if err := (Baggage{AgentID: "a"}).Validate(); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("error = %v, want ErrNoTenant", err)
	}
}

func TestValidate_LabelCardinalityIsCapped(t *testing.T) {
	b := Baggage{TenantID: "acme", Labels: map[string]string{}}
	for i := 0; i < MaxLabels+1; i++ {
		b.Labels[string(rune('a'+i))+"key"] = "v"
	}
	if err := b.Validate(); !errors.Is(err, ErrTooManyLabels) {
		t.Fatalf("error = %v, want ErrTooManyLabels", err)
	}
}

func TestFromSpan_TruncatesOversizedLabels(t *testing.T) {
	long := strings.Repeat("x", MaxLabelValueLen+50)
	b := FromSpan(span.Span{TraceID: "t", Attributes: map[string]string{
		KeyTenantID:          "acme",
		LabelPrefix + "note": long,
	}})
	if got := len(b.Labels["note"]); got != MaxLabelValueLen {
		t.Errorf("label length = %d, want %d", got, MaxLabelValueLen)
	}
}

func TestPath_SkipsGapsInsteadOfInventingNodes(t *testing.T) {
	b := Baggage{TenantID: "acme", AgentID: "agent-1", RunID: "run-9"}
	got := b.PathKey()
	want := "tenant:acme/agent:agent-1/run:run-9"
	if got != want {
		t.Errorf("PathKey() = %q, want %q", got, want)
	}
	if _, ok := b.Rollup(LevelWorkflow); ok {
		t.Error("a span with no workflow must not contribute to a workflow total")
	}
}

func TestParseLevel(t *testing.T) {
	if l, ok := ParseLevel("Agent"); !ok || l != LevelAgent {
		t.Errorf("ParseLevel(Agent) = %q, %v", l, ok)
	}
	if _, ok := ParseLevel("sql-injection"); ok {
		t.Error("unknown group-by dimensions must be rejected, not passed to the query builder")
	}
}

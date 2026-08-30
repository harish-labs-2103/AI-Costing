// Package attribution answers "whose cost is this".
//
// A number without an owner is not actionable. The whole product proposition
// is that a spend figure can be pushed down to a tenant, a workflow, an agent
// and an end customer, so extraction happens once here rather than being
// re-derived by every query.
package attribution

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// Attribute keys. The aicost.* namespace is what our SDK emits; the
// alternates are what OpenTelemetry baggage propagation and common
// third-party instrumentation produce, and supporting them is the difference
// between working with a customer's existing tracing and demanding they
// rewrite it.
const (
	KeyTenantID    = "aicost.tenant_id"
	KeyAgentID     = "aicost.agent_id"
	KeyWorkflowID  = "aicost.workflow_id"
	KeyRunID       = "aicost.run_id"
	KeyCustomerID  = "aicost.customer_id"
	KeyEnvironment = "aicost.environment"
	KeyFeature     = "aicost.feature"
	KeyUserID      = "aicost.user_id"

	// LabelPrefix marks free-form dimensions. Everything under it is a
	// ClickHouse map column, not a new physical column.
	LabelPrefix = "aicost.label."
)

var alternates = map[string][]string{
	KeyTenantID:    {"tenant.id", "tenant_id", "enduser.org_id"},
	KeyAgentID:     {"agent.id", "gen_ai.agent.id", "gen_ai.agent.name"},
	KeyWorkflowID:  {"workflow.id", "workflow_id", "gen_ai.conversation.id"},
	KeyRunID:       {"run.id", "trace.run_id"},
	KeyCustomerID:  {"customer.id", "customer_id"},
	KeyEnvironment: {"deployment.environment.name", "deployment.environment", "env"},
	KeyUserID:      {"enduser.id", "user.id"},
}

// Cardinality caps. Unbounded label keys are how an analytical store gets
// killed by one customer looping a UUID into a dimension; the cap is enforced
// at intake, where it is still cheap to reject, rather than at query time.
const (
	MaxLabels        = 16
	MaxLabelKeyLen   = 64
	MaxLabelValueLen = 256
	MaxIdentifierLen = 128
)

// Sentinel errors owned by this package.
var (
	ErrNoTenant       = errors.New("attribution: span has no tenant")
	ErrTooManyLabels  = errors.New("attribution: label cardinality exceeded")
	ErrIdentifierLong = errors.New("attribution: identifier too long")
)

// Baggage is the ownership of one span.
type Baggage struct {
	// TenantID is the isolation boundary. Every read path filters on it and
	// every write path requires it; a span without one cannot be stored,
	// because there is no safe tenant to show it to.
	TenantID string

	AgentID     string
	WorkflowID  string
	RunID       string
	CustomerID  string
	Environment string
	Feature     string

	// UserID is expected to arrive already hashed by the SDK. Nothing here
	// un-hashes it; this package never sees raw end-user identity.
	UserID string

	Labels map[string]string
}

// FromSpan extracts baggage from a span's attributes.
//
// Extraction is total: it never fails, so that a mis-instrumented span is
// still stored and still visible. Validate is the separate, explicit gate on
// whether it may be attributed to a tenant.
func FromSpan(s span.Span) Baggage {
	b := Baggage{
		TenantID:    lookup(s.Attributes, KeyTenantID),
		AgentID:     lookup(s.Attributes, KeyAgentID),
		WorkflowID:  lookup(s.Attributes, KeyWorkflowID),
		RunID:       lookup(s.Attributes, KeyRunID),
		CustomerID:  lookup(s.Attributes, KeyCustomerID),
		Environment: lookup(s.Attributes, KeyEnvironment),
		Feature:     lookup(s.Attributes, KeyFeature),
		UserID:      lookup(s.Attributes, KeyUserID),
	}

	// The trace id is the last-resort run identifier. Without it, spend on a
	// multi-step agent run cannot be grouped back into one number, which is
	// the question customers actually ask.
	if b.RunID == "" {
		b.RunID = s.TraceID
	}

	for k, v := range s.Attributes {
		if !strings.HasPrefix(k, LabelPrefix) {
			continue
		}
		name := strings.TrimPrefix(k, LabelPrefix)
		if name == "" || v == "" {
			continue
		}
		if b.Labels == nil {
			b.Labels = make(map[string]string)
		}
		b.Labels[truncate(name, MaxLabelKeyLen)] = truncate(v, MaxLabelValueLen)
	}
	return b
}

// Validate is the storage gate.
func (b Baggage) Validate() error {
	if b.TenantID == "" {
		return ErrNoTenant
	}
	for field, v := range map[string]string{
		"tenant_id": b.TenantID, "agent_id": b.AgentID, "workflow_id": b.WorkflowID,
		"run_id": b.RunID, "customer_id": b.CustomerID,
	} {
		if len(v) > MaxIdentifierLen {
			return fmt.Errorf("%w: %s is %d bytes", ErrIdentifierLong, field, len(v))
		}
	}
	if len(b.Labels) > MaxLabels {
		return fmt.Errorf("%w: %d labels, limit %d", ErrTooManyLabels, len(b.Labels), MaxLabels)
	}
	return nil
}

// LabelKeys returns label keys in a stable order, for deterministic writes.
func (b Baggage) LabelKeys() []string {
	keys := make([]string, 0, len(b.Labels))
	for k := range b.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func lookup(attrs map[string]string, key string) string {
	if v := strings.TrimSpace(attrs[key]); v != "" {
		return v
	}
	for _, alt := range alternates[key] {
		if v := strings.TrimSpace(attrs[alt]); v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

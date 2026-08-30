package attribution

import "strings"

// Level is a rung on the attribution hierarchy. Rollups are defined here once
// so that the enricher, the query service and the UI cannot disagree about
// what "cost by agent" means.
type Level string

const (
	LevelTenant   Level = "tenant"
	LevelCustomer Level = "customer"
	LevelWorkflow Level = "workflow"
	LevelAgent    Level = "agent"
	LevelRun      Level = "run"
)

// Hierarchy is the containment order, broadest first.
//
// Customer sits directly under tenant rather than under workflow: the same end
// customer is served by many workflows, and per-customer COGS — the question
// that justifies the purchase — must sum across all of them.
var Hierarchy = []Level{LevelTenant, LevelCustomer, LevelWorkflow, LevelAgent, LevelRun}

// Value returns the identifier at a level, and whether it is set.
func (b Baggage) Value(l Level) (string, bool) {
	var v string
	switch l {
	case LevelTenant:
		v = b.TenantID
	case LevelCustomer:
		v = b.CustomerID
	case LevelWorkflow:
		v = b.WorkflowID
	case LevelAgent:
		v = b.AgentID
	case LevelRun:
		v = b.RunID
	}
	return v, v != ""
}

// Path is the populated hierarchy for this span, broadest first.
//
// Gaps are skipped, not filled with a placeholder. A span with a tenant and an
// agent but no workflow rolls up as tenant > agent; inventing an "unknown"
// workflow node would create a bucket that aggregates unrelated spend and
// looks like a real workflow in the UI.
func (b Baggage) Path() []string {
	out := make([]string, 0, len(Hierarchy))
	for _, l := range Hierarchy {
		if v, ok := b.Value(l); ok {
			out = append(out, string(l)+":"+v)
		}
	}
	return out
}

// PathKey is Path joined for use as a grouping key.
func (b Baggage) PathKey() string { return strings.Join(b.Path(), "/") }

// Rollup returns the identifier a span contributes to at a level, plus whether
// it contributes at all. A span with no workflow contributes to no workflow
// total — it is not silently folded into a catch-all.
func (b Baggage) Rollup(l Level) (string, bool) { return b.Value(l) }

// ParseLevel resolves a query-side group-by dimension.
func ParseLevel(s string) (Level, bool) {
	l := Level(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range Hierarchy {
		if l == known {
			return l, true
		}
	}
	return "", false
}

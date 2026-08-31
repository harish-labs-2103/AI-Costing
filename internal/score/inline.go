package score

import (
	"strings"
	"time"
)

// AttrPrefix marks a score carried on the span itself.
//
// Two ingest shapes exist because two things are true. A heuristic that runs
// inside the same request — a schema check, a refusal detector, a length
// guard — already knows its verdict when the span closes, and making it POST
// separately would be pointless ceremony. Anything asynchronous, which is most
// real evaluation, has to arrive later against a trace id.
const AttrPrefix = "aicost.score."

// AttrKindSuffix and AttrSourceSuffix qualify an inline score:
//
//	aicost.score.helpfulness        = "0.82"
//	aicost.score.helpfulness.kind   = "numeric"
//	aicost.score.helpfulness.source = "model"
const (
	AttrKindSuffix   = ".kind"
	AttrSourceSuffix = ".source"
)

// FromAttributes extracts scores a span carried inline.
//
// Malformed entries are skipped rather than failing the span. A bad score
// attribute must never cost the cost data on the same span: the spend is real
// whether or not the judge that annotated it emitted a parseable number.
func FromAttributes(tenantID, traceID, spanID string, attrs map[string]string, observedAt time.Time) []Score {
	var out []Score

	for key, raw := range attrs {
		if !strings.HasPrefix(key, AttrPrefix) {
			continue
		}
		name := strings.TrimPrefix(key, AttrPrefix)
		// Skip the qualifiers; they are read alongside their score, not as
		// scores of their own.
		if strings.HasSuffix(name, AttrKindSuffix) || strings.HasSuffix(name, AttrSourceSuffix) {
			continue
		}
		if name == "" {
			continue
		}

		kind, err := ParseKind(attrs[key+AttrKindSuffix])
		if err != nil {
			continue
		}

		s := Score{
			TenantID:   tenantID,
			TraceID:    traceID,
			SpanID:     spanID,
			Name:       name,
			Kind:       kind,
			Source:     ParseSource(attrs[key+AttrSourceSuffix]),
			ObservedAt: observedAt,
		}

		if kind == KindCategorical {
			s.Category = raw
		} else {
			value, err := ParseValue(raw)
			if err != nil {
				continue
			}
			s.Value = value
		}

		s = s.Normalise(observedAt)
		if s.Validate() != nil {
			continue
		}
		out = append(out, s)
	}
	return out
}

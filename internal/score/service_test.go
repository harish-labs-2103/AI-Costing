package score

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fakeStore struct {
	written []Score
	groups  []Group
	names   []NameInfo
	err     error
	gotQ    Query
}

func (f *fakeStore) WriteScores(_ context.Context, s []Score) error {
	if f.err != nil {
		return f.err
	}
	f.written = append(f.written, s...)
	return nil
}
func (f *fakeStore) Quality(_ context.Context, q Query) ([]Group, error) {
	f.gotQ = q
	return f.groups, nil
}
func (f *fakeStore) ScoreNames(context.Context, string, time.Time, time.Time) ([]NameInfo, error) {
	return f.names, nil
}

func newSvc() (*Service, *fakeStore) {
	store := &fakeStore{}
	svc := NewService(store, quiet())
	svc.now = func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
	return svc, store
}

func TestRecord_TenantComesFromTheKeyNotThePayload(t *testing.T) {
	// A caller who can name the tenant a score belongs to can write into
	// another customer's quality data.
	svc, store := newSvc()

	_, _, err := svc.Record(context.Background(), "acme", []Score{
		{TenantID: "victim", TraceID: "t1", SpanID: "s1", Name: "helpfulness", Kind: KindNumeric, Value: 0.9},
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if store.written[0].TenantID != "acme" {
		t.Fatalf("TenantID = %q, want acme", store.written[0].TenantID)
	}
}

func TestRecord_OneBadScoreDoesNotSinkTheBatch(t *testing.T) {
	svc, store := newSvc()

	accepted, rejected, err := svc.Record(context.Background(), "acme", []Score{
		{TraceID: "t1", Name: "helpfulness", Kind: KindNumeric, Value: 0.9},
		{TraceID: "", Name: "helpfulness", Kind: KindNumeric, Value: 0.5}, // no target
		{TraceID: "t3", Name: "BAD NAME!", Kind: KindNumeric, Value: 0.5},
		{TraceID: "t4", Name: "passed", Kind: KindBoolean, Value: 1},
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if accepted != 2 || rejected != 2 {
		t.Fatalf("accepted=%d rejected=%d, want 2 and 2", accepted, rejected)
	}
	if len(store.written) != 2 {
		t.Fatalf("wrote %d scores", len(store.written))
	}
}

func TestRecord_BooleanMustBeZeroOrOne(t *testing.T) {
	// Booleans are stored as 1/0 so an average over a set is its pass rate.
	// A 0.5 in that column silently corrupts the rate.
	svc, _ := newSvc()
	accepted, rejected, err := svc.Record(context.Background(), "acme", []Score{
		{TraceID: "t1", Name: "passed", Kind: KindBoolean, Value: 0.5},
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if accepted != 0 || rejected != 1 {
		t.Fatalf("accepted=%d rejected=%d, want the 0.5 refused", accepted, rejected)
	}
}

func TestRecord_CategoricalNeedsACategory(t *testing.T) {
	svc, _ := newSvc()
	accepted, _, _ := svc.Record(context.Background(), "acme", []Score{
		{TraceID: "t1", Name: "verdict", Kind: KindCategorical},
	})
	if accepted != 0 {
		t.Fatal("a categorical score with no category must be refused")
	}
}

func TestRecord_ScoreMayTargetARunRatherThanASpan(t *testing.T) {
	// A human rating a five-step agent outcome cannot name the span they
	// judged; only the trace exists as a target.
	svc, store := newSvc()
	accepted, _, err := svc.Record(context.Background(), "acme", []Score{
		{TraceID: "run-trace", Name: "user_rating", Kind: KindNumeric, Value: 4, Source: SourceHuman},
	})
	if err != nil || accepted != 1 {
		t.Fatalf("accepted=%d err=%v", accepted, err)
	}
	if store.written[0].SpanID != "" {
		t.Error("a run-level score must not invent a span id")
	}
}

func TestRecord_RejectsAnOversizedBatch(t *testing.T) {
	svc, _ := newSvc()
	big := make([]Score, MaxBatch+1)
	if _, _, err := svc.Record(context.Background(), "acme", big); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("error = %v, want ErrBatchTooLarge", err)
	}
}

func TestScoreID_IsStableSoAReRunCorrectsRatherThanDuplicates(t *testing.T) {
	// The table is a ReplacingMergeTree keyed on this. Two rows for the same
	// judgement would both land in the average and halve it.
	a := Score{TenantID: "acme", TraceID: "t", SpanID: "s", Name: "helpfulness", Value: 0.4}
	b := Score{TenantID: "acme", TraceID: "t", SpanID: "s", Name: "helpfulness", Value: 0.9}
	if a.ID() != b.ID() {
		t.Fatalf("%q != %q; a re-scored judgement must replace its predecessor", a.ID(), b.ID())
	}
}

func TestQuery_RejectsAnUnknownDimensionRatherThanPassingItToSQL(t *testing.T) {
	q := Query{TenantID: "acme", Name: "helpfulness", Dimension: "model; DROP TABLE spans"}
	if err := q.Normalise(); !errors.Is(err, ErrBadDimension) {
		t.Fatalf("error = %v, want ErrBadDimension", err)
	}
}

func TestQuery_RequiresAScoreName(t *testing.T) {
	// Averaging every score name together would mix a 0..1 helpfulness with a
	// 1..5 user rating into a number that means nothing.
	q := Query{TenantID: "acme"}
	if err := q.Normalise(); !errors.Is(err, ErrNoName) {
		t.Fatalf("error = %v, want ErrNoName", err)
	}
}

func TestQuality_NormalisesBeforeReachingTheStore(t *testing.T) {
	svc, store := newSvc()
	if _, err := svc.Quality(context.Background(), Query{TenantID: "acme", Name: "helpfulness"}); err != nil {
		t.Fatalf("Quality: %v", err)
	}
	if store.gotQ.Limit == 0 || store.gotQ.Dimension == "" || store.gotQ.From.IsZero() {
		t.Fatalf("store received an un-normalised query: %+v", store.gotQ)
	}
}

func TestCostPerPoint(t *testing.T) {
	g := Group{ScoredSpans: 10, MeanScore: 0.5, CostNanos: 100_000_000}
	got, ok := g.CostPerPoint()
	if !ok {
		t.Fatal("want a cost per point for a positive mean")
	}
	// 100,000,000 nanos over 5 points of quality.
	if got != 20_000_000 {
		t.Errorf("CostPerPoint = %d, want 20000000", got)
	}
}

func TestCostPerPoint_UndefinedRatherThanInfinite(t *testing.T) {
	// Cost divided by a zero score is not "infinitely expensive"; it is a
	// question the data cannot answer, and a number invites sorting by it.
	for _, g := range []Group{
		{ScoredSpans: 10, MeanScore: 0, CostNanos: 100},
		{ScoredSpans: 0, MeanScore: 1, CostNanos: 100},
		{ScoredSpans: 10, MeanScore: -1, CostNanos: 100},
	} {
		if _, ok := g.CostPerPoint(); ok {
			t.Errorf("%+v should not produce a cost per point", g)
		}
	}
}

func TestFromAttributes_ExtractsInlineScores(t *testing.T) {
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	got := FromAttributes("acme", "trace-1", "span-1", map[string]string{
		"aicost.score.helpfulness":        "0.82",
		"aicost.score.helpfulness.kind":   "numeric",
		"aicost.score.helpfulness.source": "model",
		"aicost.score.schema_valid":       "pass",
		"aicost.score.schema_valid.kind":  "boolean",
		"aicost.score.verdict":            "refused",
		"aicost.score.verdict.kind":       "categorical",
		"gen_ai.system":                   "openai", // not a score
	}, at)

	if len(got) != 3 {
		t.Fatalf("extracted %d scores, want 3: %+v", len(got), got)
	}

	byName := map[string]Score{}
	for _, s := range got {
		byName[s.Name] = s
	}
	if byName["helpfulness"].Value != 0.82 || byName["helpfulness"].Source != SourceModel {
		t.Errorf("helpfulness = %+v", byName["helpfulness"])
	}
	if byName["schema_valid"].Value != 1 {
		t.Errorf("'pass' should read as 1, got %v", byName["schema_valid"].Value)
	}
	if byName["verdict"].Category != "refused" {
		t.Errorf("verdict category = %q", byName["verdict"].Category)
	}
}

func TestFromAttributes_SkipsMalformedRatherThanFailingTheSpan(t *testing.T) {
	// The spend on a span is real whether or not the judge that annotated it
	// emitted a parseable number.
	at := time.Now().UTC()
	got := FromAttributes("acme", "trace-1", "span-1", map[string]string{
		"aicost.score.good": "0.5",
		"aicost.score.bad":  "not-a-number",
		"aicost.score.":     "0.1",
	}, at)

	if len(got) != 1 || got[0].Name != "good" {
		t.Fatalf("got %+v, want only the parseable score", got)
	}
}

func TestParseValue_AcceptsWordsHeuristicsActuallyEmit(t *testing.T) {
	for in, want := range map[string]float64{
		"true": 1, "pass": 1, "yes": 1,
		"false": 0, "fail": 0, "no": 0,
		"0.75": 0.75, "1": 1,
	} {
		got, err := ParseValue(in)
		if err != nil || got != want {
			t.Errorf("ParseValue(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseValue("maybe"); !errors.Is(err, ErrBadValue) {
		t.Errorf("error = %v, want ErrBadValue", err)
	}
}

func TestKindAverageable(t *testing.T) {
	// The mean of "approved" and "refused" is not a number. A UI that renders
	// it as 0.0% tells the reader the model scored zero when nothing was
	// measured on that scale at all.
	if !KindNumeric.Averageable() || !KindBoolean.Averageable() {
		t.Error("numeric and boolean scores average")
	}
	if KindCategorical.Averageable() {
		t.Error("categorical scores must not be presented as averageable")
	}
}

func TestNames_CarriesTheKindSoCallersCannotMisreadTheMean(t *testing.T) {
	svc, store := newSvc()
	store.names = []NameInfo{
		{Name: "helpfulness", Kind: KindNumeric},
		{Name: "verdict", Kind: KindCategorical},
	}

	got, err := svc.Names(context.Background(), "acme", time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(got) != 2 || got[1].Averageable() {
		t.Fatalf("got %+v; the categorical name must report as not averageable", got)
	}
}

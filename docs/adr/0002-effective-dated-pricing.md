# 2. Prices are effective-dated and never mutated

**Status:** Accepted
**Date:** 2026-08-30

## Context

Providers change prices. OpenAI halved GPT-4o input pricing in August 2024;
Anthropic has introduced new cache classes with their own rates. A rate card is
not a current value, it is a history.

The straightforward implementation stores one row per model and updates it when
the price changes.

Three things break under that design:

1. **Replay stops reproducing.** We recompute cost from stored spans — to fix a
   pricing bug, to backfill a new dimension, to answer a dispute. A span from
   July recomputed in September against a September rate gets a different
   answer than the invoice the customer already paid.
2. **Reconciliation becomes meaningless.** Comparing our figure to the
   provider's bill requires pricing each call at the rate in force when it was
   made. With mutation, the comparison drifts by exactly the size of every
   price change in the period.
3. **Enterprise contracts are not the public rate.** A negotiated rate applies
   from a start date and often expires. One current price per model cannot
   express that at all.

## Decision

`prices` rows carry `effective_from` and a nullable `effective_to`, forming a
half-open interval `[from, to)`. A price change closes the current row and
inserts a new one. Nothing updates a rate in place.

Half-open, not closed: at the instant of a change, exactly one row matches.
Closed intervals match both, and which one wins then depends on iteration
order — a cost figure that changes between two runs of the same query.

Postgres enforces non-overlap with an exclusion constraint over
`(provider, model, region, validity)` rather than trusting every future admin
path to check. The in-process cache re-validates on load and rejects an
overlapping snapshot wholesale, keeping the previous one.

Resolution is by span timestamp, never by wall clock.

## Consequences

**Good.** Replay is deterministic: the same span always prices the same way.
Reconciliation against a provider invoice is meaningful. Contract pricing is
the same mechanism as public pricing, with a different `source`. A disputed
line item traces to the exact row and its provenance.

**Bad.** The rate card only grows. Lookups scan a model's periods rather than
hitting one row — mitigated by holding the whole card in memory, which is
affordable at a few thousand rows and would not be at a few million.

**Operationally.** Getting a price wrong is now a two-step correction: close
the bad period and open a corrected one, then replay the affected spans. That
is more work than an UPDATE, and it is the only version of the work that leaves
an auditable trail.

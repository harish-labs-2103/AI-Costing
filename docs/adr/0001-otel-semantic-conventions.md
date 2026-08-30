# 1. Build on OpenTelemetry GenAI semantic conventions

**Status:** Accepted
**Date:** 2026-08-30

## Context

We need spans describing model calls: which provider, which model, how many
tokens of which kind, and who the call belongs to. There are two ways to get
them.

A proprietary ingest format would let us define exactly the fields we want,
version them on our own schedule, and avoid tracking a convention that is still
partly experimental.

The alternative is to consume OpenTelemetry, and specifically the `gen_ai.*`
semantic conventions.

The relevant fact about our customers is that the spans already exist. Anyone
running an agent in production is running OpenTelemetry, or a framework that
emits it — LangChain, LangGraph, LlamaIndex and CrewAI all do. They already
operate a collector.

## Decision

The ingest contract is OTLP, and the attribute names are the OpenTelemetry
GenAI semantic conventions. Where the convention has no field for something
that is billed — cache reads, cache writes, reasoning tokens — we use the keys
the ecosystem has converged on, and our own `aicost.*` namespace for
attribution and provenance.

Provider spellings are normalised on arrival: `aws_bedrock`, `bedrock` and
`amazon.bedrock` all mean the same provider, and the disagreement is resolved
once, in `internal/span/attributes.go`.

## Consequences

**Good.** A customer points an existing collector at us and sees data, with no
second instrumentation to install and maintain. Third-party instrumentation we
did not write produces spans we can price. Our SDK is a convenience rather than
a requirement, which removes the largest objection in a security review.

**Bad.** We inherit the convention's instability. `gen_ai.*` has already
renamed fields once, and we carry the legacy aliases forever because customers
run old SDK versions. Some things we care about are simply not in the
convention, so part of our schema is our own invention and will need
reconciling if the convention later disagrees with our choice.

**Also.** We cannot fix bad instrumentation upstream. When a framework reports
`prompt_tokens` where it means something else, the correction lives in our
normalisation layer and needs a fixture proving it.

## Alternatives considered

*Proprietary ingest API.* Cleanest schema, and dead on arrival: it asks every
customer to instrument twice.

*Provider billing APIs only.* Accurate to the cent, and a day late with no
attribution below the account level. It cannot answer "which agent spent this",
which is the question being paid for. Kept for reconciliation, not for the
primary path.

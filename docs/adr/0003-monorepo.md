# 3. One repository, many deployable binaries

**Status:** Accepted
**Date:** 2026-08-30

## Context

The system spans three languages and, at production scale, seven or more
services. They share one domain model: spans, pricing, attribution. A change to
how a cached token is priced touches the enricher, the reconciler, the replay
job and the SDK's normalisation.

Split per service, that change becomes a coordinated release across four
repositories with a window during which two of them disagree about what a token
costs. In a cost product, "two services disagreed for six hours" is a data
corruption incident, not a deployment inconvenience.

## Decision

One repository. Multiple independently deployable binaries under `cmd/`, one
version of the domain types under `internal/`.

This is not permission to couple things. The boundaries in section 5 of the
repository structure exist so that any service can be extracted later by moving
one `internal/` subtree and its `cmd/` entry point, with no other edits. They
are enforced by `depguard` in CI, not by convention.

The Python SDK is the exception that proves the rule: it lives here for
development but versions and releases independently, because customers pin it
and cannot be forced to upgrade.

## Consequences

**Good.** A pricing change is one commit, one review, one CI run, and it is
impossible to merge a version-skewed pair. Refactoring across a service
boundary is a normal edit. New engineers get one checkout.

**Bad.** CI must be path-aware or every push runs everything. The repository
grows a mixed toolchain — Go, Python, Node — and a developer touching one needs
`make` to hide the other two. Access control is all-or-nothing, which matters
if we ever need to restrict who can read one component.

**When to split.** When a component acquires both a different release cadence
and a different consumer. The Python SDK already qualifies and is treated
accordingly. Nothing else does yet.

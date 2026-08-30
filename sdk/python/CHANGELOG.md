# Changelog

All notable changes to the `aicost` Python SDK.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this package follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Customers pin this package and cannot be forced to upgrade. A breaking change
to the emitted span format is therefore not merely a major version — it is a
change the server has to keep supporting indefinitely, and it needs a new
`WIRE_VERSION` and a case in `tests/compat/`.

## [Unreleased]

## [0.1.0] — MVP

### Added
- `aicost.init()`, `flush()`, `shutdown()`, `dropped_spans()`.
- `@agent` and `@workflow` decorators, and `aicost.scope()` for
  request-scoped attribution. Sync, async and generator functions supported.
- OpenAI and Anthropic instrumentation, streaming included.
- Usage normalisation: uncached input, cache reads and cache writes as
  separate classes, reasoning tokens counted inside output rather than
  alongside it.
- Redaction with `metadata`, `hashed` and `full` modes, applied before export.
- Bounded, non-blocking, drop-counting export buffer.
- Wire format v1, pinned by the compatibility suite.

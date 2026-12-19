# ADR 0001: Vertical slice uses fake providers with a real SSRF-safe fetcher

- Status: accepted
- Date: 2026-12-19

## Context

PLAN.md requires replaceable provider interfaces for Mistral, Staan.AI, and
urlscan.io, and forbids tests from contacting real external providers. The
core vertical slice must run end to end without credentials.

## Decision

- All external providers sit behind Go interfaces (`llm.Provider`,
  `search.Provider`, `reputation.LookupProvider`,
  `reputation.PublisherProvider`) with deterministic fake implementations
  selected by `PROVIDERS=fake` (the default).
- The HTTP fetcher is the **real** SSRF-safe implementation in both
  development and tests-of-record; pipeline integration tests inject a fake
  `PageFetcher` at the interface boundary instead of weakening SSRF rules.
- Real provider adapters are out of scope for this slice; `PROVIDERS=real`
  fails fast rather than silently degrading.

## Consequences

- The stack runs end to end locally with zero secrets.
- Classification, caching, cooldown, and queue behavior are tested against
  real PostgreSQL with programmed page fixtures.
- Live runs fetch real submitted URLs; fake search candidates
  (`evidence-N.example.org`) intentionally fail DNS and exercise per-source
  failure handling.

## Alternatives considered

- Mocking the fetcher everywhere: rejected — it would leave the SSRF boundary
  untested in the slice.
- Requiring real API keys for local runs: rejected — raises the barrier and
  risks accidental external calls from tests.

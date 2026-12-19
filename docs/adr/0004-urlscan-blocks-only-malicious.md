# ADR 0004: urlscan.io gate blocks only explicit malicious verdicts

- Status: accepted
- Date: 2026-12-19

## Context

PLAN.md §5.2 originally recommended failing closed when domain reputation is
unknown. With a real urlscan.io API key configured, "unknown" covers three
very different situations: absent data (urlscan.io has no scans for the
domain), lookup errors, and rate limits.

Live measurement against the production API showed why the distinction
matters: most large news domains have hundreds to thousands of scans
(euronews.com 1305, bbc.co.uk 4116), but legitimate small sites frequently
have none (federacja-anarchistyczna.pl: 0). Under fail-closed, every
submission of a small or young domain would be blocked with
`reputation_unknown` — absence of scans is not evidence of maliciousness,
and the product's purpose is analyzing arbitrary user-submitted articles.

## Decision

- **Only an explicit malicious/unsafe verdict blocks** automatic fetching
  (`reputation_unsafe`, before any target contact).
- **Unknown reputation proceeds with a prominent server-side warning** on
  every fetch: absent data, lookup errors, and rate limits all map to
  unknown (never to safe), and the pipeline logs a warning with host and
  analysis id. Raw provider errors are never logged (they may embed
  sensitive query strings).
- The per-domain verdict cache keeps its 24h TTL for positive verdicts;
  unknown verdicts are re-checked on every analysis (PLAN.md: cache
  positive reputation only).
- The `AllowUnknownReputation` development escape hatch is removed — the
  policy is now uniform, so no special dev mode exists. When no API key is
  configured, the worker wires a `NoopLookup` (always unknown) and logs a
  startup warning that reputation checks are disabled.
- An audited manual-review path for unsafe verdicts remains a requirement.

## Consequences

- Small sites with no urlscan.io presence can be analyzed; explicitly
  malicious domains are still blocked before any contact.
- A urlscan.io outage or rate limit no longer blocks all new analyses; the
  tradeoff is that reputation evidence is silently absent in those windows
  (mitigated by the per-fetch warning log).
- PLAN.md §5.2 and the integration tests were updated in the same change:
  unknown-proceeds, error-proceeds, and unsafe-blocks are each covered.

# ADR 0005: Publisher favicons served same-origin via a sandboxed endpoint

- Status: accepted
- Date: 2026-12-20

## Context

The publisher-reputation card rendered a generic globe icon. Real site icons
were desired (matching the design mockup). Options considered:

- **Frontend-direct** `<img src="https://{domain}/favicon.ico">`: blocked by
  the app's own CSP (`img-src 'self' data:`), fails for sites without a root
  favicon (federacja-anarchistyczna.pl returns 404), and makes every viewer's
  browser contact the publisher directly.
- **Third-party favicon services** (Google/DuckDuckGo): leaks every analyzed
  domain to a third party — rejected on privacy grounds.
- **Backend endpoint**: consistent with the project's rule that all target
  contact goes through the SSRF-safe fetcher.

## Decision

- **`GET /api/publishers/{domain}/favicon`** (`internal/favicon` service,
  wired in `cmd/api`). Resolution order: `https://{domain}/favicon.ico`,
  then icon links discovered in the homepage HTML `<link rel="icon"|
  "shortcut icon"|"apple-touch-icon">` (apple-touch-icon preferred for its
  higher resolution; relative hrefs resolved; at most 3 candidates).
- **Allowlist**: only domains already known to the database (previously
  analyzed publishers) and not consent-denied — including registrable-level
  denials so subdomain hopping cannot bypass the blacklist. Unknown or
  invalid domains (including IP literals) are rejected with zero fetches, so
  the endpoint cannot be abused as an open fetching proxy.
- **Fetch safety**: icons are fetched through the same protected transport
  as articles (pinned public IPs, redirect inspection, protocol limits) with
  an image-only content-type allowlist (new `WithAllowedContentTypes`
  fetcher option) and a 256 KiB body cap. Responses are validated as real
  images, with magic-byte sniffing when servers misstate content types.
- **Serving safety**: icon bytes are third-party content served from our
  origin. The handler overrides the global CSP with
  `default-src 'none'; sandbox` plus `X-Content-Type-Options: nosniff`, so
  script can never execute even on direct navigation to an SVG icon; `<img>`
  usage is unaffected and allowed by the global `img-src 'self'`.
- **Caching**: in-memory, bounded (512 entries); positive 7 days, negative
  1 hour; browsers get `Cache-Control: public, max-age=86400`.
- **Frontend**: `PublisherFavicon` renders the same-origin image with empty
  alt (decorative; the domain name is adjacent text), `loading="lazy"`,
  `referrerPolicy="no-referrer"`, and falls back to the globe icon on error.

## Consequences

- Real publisher icons render for all sites, including those without a root
  favicon.ico (verified live: federacja-anarchistyczna.pl resolves a 180×180
  apple-touch-icon via HTML discovery).
- One server-side fetch per domain per TTL instead of per viewer; no
  third-party involved; no new browser-side requests to publisher domains.
- The endpoint inherits the API's rate-limit middleware (currently a
  pass-through stub); a production deployment should add per-IP limiting.

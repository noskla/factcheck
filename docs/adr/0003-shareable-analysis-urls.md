# ADR 0003: Shareable analysis URLs via History API

- Status: accepted
- Date: 2026-12-19

## Context

The React app kept all state in memory: the address bar never changed, so an
assessment could not be shared, bookmarked, or recovered on refresh. The app
has a single flow (submit → progress → result), so a full router dependency
would be disproportionate.

## Decision

- **Path scheme** (`web/src/router.ts`): `/` is the landing page (URL input +
  front-end-only history); `/analysis/<id>` is one analysis — cached result,
  live progress, or rejection. A tiny pathname parser plus `pushState`
  helpers replace a router library.
- **URL follows state**: submitting, clicking a history entry, or starting a
  rescan (which supersedes the record with a new id) pushes `/analysis/<id>`.
  The sidebar "Analyze article" button and submit errors return to `/`.
- **URL drives state**: on first load and on `popstate` (browser
  back/forward), the app loads the analysis named in the URL via the existing
  `GET /api/analyses/{id}` — never starting a new scan — and follows live
  progress over the WebSocket when the analysis is still queued/running.
  A ref guard prevents StrictMode's double effect invocation from loading
  twice.
- **No backend change**: analysis ids are opaque and already authorized for
  reading; the URL carries no article URL or other data. The backend remains
  authoritative for cache state, cooldowns, and results.
- **Serving requirement**: whatever serves the production build must fall
  back to `index.html` for unknown paths (SPA fallback) so deep links survive
  a refresh. Vite dev and `vite preview` do this by default; a production
  static server (nginx, Caddy, S3, …) needs an equivalent one-line rule.

## Consequences

- Assessments are shareable and survive refresh; back/forward navigate
  between the landing page and analyses.
- Analyses opened from a shared link are not added to the local history:
  the frontend-only history keys entries by article URL, which the backend
  deliberately does not return (canonical hashes only).

# factcheck

Evidence-based article assessment with traceable sources. Paste an article
URL; the system verifies it is safe and permitted to access, gathers evidence,
and produces a structured assessment via Mistral AI. It does not claim to
discover absolute truth — results are interpretive metadata with sources,
conflicting evidence, and uncertainty.

This repository implements the **core vertical slice** of `docs/PLAN.md`:
submit → canonicalize → cache lookup → persistent queue → single worker →
classification → evidence → validated Mistral result → cache, plus the
14-day user-initiated rescan cooldown and negative caching of rejections.

## Stack

- **Backend:** Go (modular monolith, `cmd/api` + `cmd/worker`)
- **Database:** PostgreSQL 16 (versioned migrations in `migrations/`)
- **Frontend:** React + TypeScript (Vite) in `web/`
- **Progress:** WebSocket with scoped single-use tickets and sequenced events
- **Providers:** replaceable Go interfaces; deterministic fakes by default
  (Mistral, Staan.AI search, urlscan.io reputation, publisher leaning)

## Quick start

Requirements: Go 1.23+, Node 20+, Docker (for PostgreSQL).

```bash
# 1. Database
docker run -d --name factcheck-db \
  -e POSTGRES_USER=factcheck -e POSTGRES_PASSWORD=factcheck \
  -e POSTGRES_DB=factcheck -p 5432:5432 postgres:16

# 2. Backend (two terminals; migrations run automatically on startup)
export DATABASE_URL="postgres://factcheck:factcheck@localhost:5432/factcheck?sslmode=disable"
go run ./cmd/api       # http://localhost:8080
go run ./cmd/worker    # single worker, fake providers by default

# 3. Frontend
cd web && npm ci && npm run dev   # http://localhost:5173 (proxies /api and /ws)
```

The worker defaults to `PROVIDERS=fake`: deterministic local providers, no API
keys needed. The SSRF-safe fetcher is real — submitted URLs are actually
fetched after passing public-IP, scheme, and blocklist checks.

#
## Accounts, 2FA, and daily quotas

The API now has user accounts with three roles and per-UTC-day analysis
quotas (PLAN.md §9b, docs/adr/0006):

| Identity | Daily quota |
| --- | --- |
| Anonymous (IP + browser-ID cookie, both HMAC-hashed) | 3 |
| `normal` (self-registered) | 30 |
| `unlimited` / `admin` (operator-created) | unlimited |

Only submissions that start or attach to real work consume quota; cache hits
are free. Over-limit submissions receive `429` with `quota_limit`,
`quota_used`, and `quota_reset_at`.

- **Auth**: argon2id passwords, server-side sessions (opaque token in an
  HttpOnly/Secure/SameSite=Lax cookie, only SHA-256 hashes stored), TOTP
  two-factor authentication (RFC 6238, mandatory for admin capabilities)
  with single-use recovery codes, brute-force lockouts, and uniform login
  responses.
- **Required env**: `AUTH_SECRET_KEY` (base64 of 32 random bytes;
  `openssl rand -base64 32`) — the API refuses to start without it. See
  `.env.example`.
- **Operator CLI** (prompts for the password with hidden input):

```bash
go run ./cmd/api -create-user you@example.com -role admin
go run ./cmd/api -create-user friend@example.com -role unlimited
go run ./cmd/api -reset-password you@example.com
```

No SMTP provider is configured, so there is no email verification or
self-service password reset yet; the operator CLI covers account recovery.

## Real providers

Copy `.env.example` to `.env` and fill in keys, then run with
`PROVIDERS=real`. Both commands load `.env` automatically (existing
environment variables take precedence, so `PROVIDERS=real go run ./cmd/worker`
overrides the file without editing it).

- **Mistral** (`MISTRAL_API_KEY`, optional `MISTRAL_MODEL`): Chat Completions
  with a strict `json_schema` response format. The Go backend still validates
  every field before persistence; malformed output is retried (bounded) and
  never shown as success. Both string and array-chunk content forms are
  handled.
- **Staan.AI** (`STAAN_AI_API_KEY`, optional `STAAN_MARKET`): web search;
  every candidate still passes the same per-source SSRF/consent checks.
- **urlscan.io** (`URLSCAN_IO_API_KEY`): lookup-only reputation gate (never
  submits targets). When the key is absent in real mode, the worker enables a
  **development-only fail-open** policy that logs a prominent warning on every
  fetch — never deploy without a reputation provider.
- **Publisher reputation**: no provider configured yet, so it displays
  `unknown` rather than an invented label.

## Verification

```bash
# Go: format, vet, unit tests, integration tests (needs test database)
go fmt ./... && go vet ./... && go build ./...
go test ./internal/...
FACTCHECK_TEST_DATABASE_URL="postgres://factcheck:factcheck@localhost:5432/factcheck_test?sslmode=disable" \
  go test ./tests/ -v
# Race detector (needs a C compiler; runs in CI):
CGO_ENABLED=1 go test -race ./...

# Frontend
cd web
npm run typecheck && npm run test:run && npm run build
```

## API

| Endpoint | Purpose |
| --- | --- |
| `POST /api/analyses` | Validate + canonicalize; return cached success/rejection, attach to active work, or enqueue (`200` cache, `202` queued) |
| `GET /api/analyses/{id}` | Authorized snapshot: progress, final result, or stored rejection |
| `POST /api/analyses/{id}/reanalyze` | User-requested rescan, only at/after server-computed `rescan_available_at` (`425` early, zero external calls) |
| `POST /api/analyses/{id}/ws-ticket` | Short-lived single-use scoped WebSocket ticket |
| `GET /ws?ticket=…` | WebSocket progress (snapshot + sequenced live events) |
| `GET /healthz` / `GET /readyz` | Liveness / readiness (DB) probes |

Every cached response includes `rescan_available_at` (server-computed as
`scanned_at`/`attempted_at` + 14 days). Successful responses include
`scanned_at` (UTC, minute precision); rejections include `status: rejected`,
a reason code, safe message, and `attempted_at` — never fabricated scores.

## Key guarantees (tested)

- Cache hits (success and negative) perform **zero** target, search,
  reputation, and Mistral requests.
- Paywall / unavailable / unprocessable / non-article URLs persist a terminal
  rejection; ordinary resubmission returns it without rescanning.
- Infrastructure failures are `failed`, never negative-cached.
- One active job per canonical URL (database partial unique index +
  transactional claiming with `FOR UPDATE SKIP LOCKED`).
- The 100-source cap is enforced in Go before fetching or sending source 101.
- Mistral output is strictly validated (unknown fields rejected, ranges and
  enums checked) with bounded retries; malformed output is never persisted.
- Rescan cooldown is enforced server-side with an injectable clock; early or
  tampered requests are rejected with `rescan_available_at`.
- SSRF: every DNS answer validated, address pinned during connect, redirects
  revalidated, non-public ranges (incl. cloud metadata) blocked.

## Content extraction and evidence quality

Articles are recovered with a layered extractor (`internal/analysis/extract.go`)
that compares semantic HTML, JSON-LD `articleBody`, and embedded framework
state JSON (Next.js `__NEXT_DATA__` / Apollo `content.blocks[]`), keeping the
dominant clean body. This handles server-rendered, structured-data, and
client-rendered (SPA) sites. Evidence candidates are filtered to independent,
topically relevant, article-type URLs (`internal/sources/filter.go`): the
submitted article's own domain, section/listing pages, and unrelated results
are excluded. Source descriptions/quotes are intentionally not displayed —
auto-extracted excerpts were inaccurate.

A development tool renders the extraction/classification for a real URL:

```bash
go run ./cmd/debug "https://example.com/article"
```

## Project layout

See `AGENTS.md` for the repository map and engineering rules, and
`docs/PLAN.md` for the full product specification. Architecture decisions are
recorded in `docs/adr/`.

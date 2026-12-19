# AGENTS.md

## Scope and sources of truth

- Read `PLAN.md` before changing behavior. It owns product requirements, acceptance criteria, and data semantics.
- This file owns engineering workflow and implementation constraints. Reference `PLAN.md` for required behavior instead of restating it in other documents.
- Inspect current files before editing, preserve unrelated changes, and use targeted edits. Record architectural decisions in `docs/adr/` instead of duplicating them across documents.
- Change requirements only when explicitly requested. Update `PLAN.md` and the affected tests in the same change.

## Repository map

| Path | Engineering boundary |
| --- | --- |
| `cmd/api` | API and WebSocket composition root |
| `cmd/worker` | Single-worker composition root |
| `internal/analysis` | Pipeline orchestration |
| `internal/domains`, `internal/articles`, `internal/sources` | Domain policy, canonical cache keys, and evidence selection |
| `internal/fetcher` | Only package permitted to contact submitted or discovered target URLs |
| `internal/storage` | PostgreSQL repositories, queries, and transactions |
| `internal/queue` | Persistent job state and locking |
| `internal/reputation`, `internal/search`, `internal/llm` | External-provider adapters |
| `internal/websocket` | Tickets, subscriptions, and event delivery |
| `migrations` | Versioned PostgreSQL migrations |
| `web` | React and TypeScript application |
| `tests` | Integration and end-to-end suites |
| `.github/workflows` | Executable CI specification |

Keep `cmd` limited to wiring. Business logic must not import from `cmd`, and `internal` packages must not import `web`.

## Local commands

Use these commands locally. Add the referenced npm scripts when scaffolding `web/package.json`.

```bash
# Go: format, static checks, tests, and compilation
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
go build ./...

# PostgreSQL: run against a disposable development database
migrate -path migrations -database "$DATABASE_URL" up

# Frontend: run from web/
npm ci
npm run typecheck
npm run lint
npm test -- --run
npm run build
npm run test:e2e
```

Use the pinned Go, Node.js, PostgreSQL, and migration-tool versions declared by the repository. Run down migrations only against disposable databases.

## Go development rules

- Inject clocks, resolvers, dialers, HTTP clients, repositories, and provider clients through constructors. Do not use global mutable dependencies.
- Propagate `context.Context` through request, queue, fetch, and provider calls. Set explicit deadlines and wrap errors with `%w`; use typed errors for expected rejection and retry decisions.
- Keep provider interfaces in the consuming package. Mistral, Staan.AI, and urlscan.io adapters must be replaceable without changing pipeline code.
- Route URL parsing, normalization, and hashing through one canonicalization service. Enforce cache, rejection, and active-job uniqueness with database constraints and transactions, not check-then-act logic alone.
- Declare `MaxSourcesPerAnalysis` and `UserRescanCooldown` once in Go. Expose their derived values through API responses; do not redeclare them in prompts, TypeScript, or test expectations.
- Decode Mistral output into a dedicated DTO, reject unknown fields, and validate all ranges and enums before persistence. Keep public API DTOs separate from provider DTOs.
- Use `time.Time` in UTC and inject the clock in eligibility logic. Keep operational timestamps at full precision and derive user-facing minute values at the defined boundary.

## Security and persistence rules

- The fetcher dialer must pin validated IPs, inspect every DNS answer and redirect, enforce protocol/port/content/size/time limits, and block non-public address ranges.
- Keep reputation, robots.txt, TDM, page-refusal, and paywall checks inside the fetch boundary. Denied content must not leave that boundary for AI processing. Tests may inject fakes but must not disable production checks.
- Use parameterized SQL and explicit transaction boundaries. Persist results, rejections, sources, and state transitions atomically; preserve history by superseding records rather than deleting them.
- Add migrations for every schema change. Enforce status, score, bias, rejection, timestamp, and uniqueness rules with database constraints.
- Store full URLs and article text only where `PLAN.md` permits them. Use canonical hashes where full-URL retention is prohibited.
- Require WSS outside loopback development. Validate scoped tickets, Origin, Host, and analysis authorization; bound message sizes, connection rates, buffers, and read/write time. Events must be sequenced and safe for reconnect snapshots.
- Keep credentials in server-side secret storage. Redact credentials, tokens, sensitive query strings, raw provider errors, and denied content from logs, metrics, events, and client responses.

## React and TypeScript rules

- Enable strict TypeScript checking. Keep API DTOs in one module and UI state transitions in one explicit state machine per flow.
- Treat the backend as authoritative for cache state, rescan eligibility, source limits, and timestamps. Render `rescan_available_at`; do not calculate cooldown eligibility in the browser.
- Keep user-facing copy in one content module. Use semantic `<time>` and button elements, visible disabled reasons, `aria-live="polite"`, keyboard-accessible controls, and reduced-motion support.
- Do not use `dangerouslySetInnerHTML` for article or provider content. Render untrusted values as text and maintain the Content Security Policy.
- Reconnect WebSockets with bounded backoff and apply incoming event sequence numbers idempotently.

## Testing rules

- Co-locate Go unit tests as `_test.go` files. Use table-driven cases and fake providers, clocks, resolvers, and dialers. Add a regression test with every bug fix.
- Run integration tests against disposable PostgreSQL instances. Cover migration upgrades and rollbacks, concurrent submissions, transaction rollback, cache and rejection hits, rescan boundaries, and source-limit enforcement.
- Use Vitest and React Testing Library for component states and fake timers. Use Playwright with fake providers for browser flows and automated accessibility checks.
- Never contact real articles or external providers from unit, integration, CI, or default end-to-end tests. Manual provider verification requires explicit authorization and an isolated environment.
- Treat failed or skipped required tests as blocking. Do not weaken assertions, production safeguards, or CI checks to make a change pass.

## Git, CI, and agent workflow

- Use short-lived branches and small, buildable commits. Each commit contains one logical change and its affected tests; use conventional commit messages.
- Open a pull request against protected `main`. Require all checks above, adding a formatting diff check and using disposable infrastructure where needed, plus dependency scanning, secret scanning, and SAST. Keep job definitions only in `.github/workflows`.
- Update CI, migrations, API contracts, and command documentation in the same change whenever their interfaces change.
- Run the narrowest relevant tests during development, then all affected suites before reporting completion. Report changed files, verification commands, and any unrun checks.
- Do not deploy, modify shared infrastructure, rotate credentials, or run destructive database commands without explicit authorization.
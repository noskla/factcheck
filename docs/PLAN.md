# factcheck Implementation Plan

## 1. Purpose and scope

Build **factcheck**, a full-stack application that accepts an article URL, verifies that it is safe and permitted to access, gathers evidence, and uses Mistral AI to produce a structured assessment of the article.

The user-facing flow is:

1. Paste an article URL.
2. Receive a cached successful result or a stored rejection immediately when one exists.
3. Otherwise, join the persistent analysis queue or attach to an already running analysis of the same URL.
4. Watch subtle, secure WebSocket progress updates.
5. Receive either the structured assessment with its original scan time and an article-edit disclaimer, or a clear rejection reason with the last attempt time.
6. On a cached page, use the **Rescan article** button when the 14-day waiting period has elapsed. The button is visible but disabled before then, and no rescan happens automatically.

### Core stack

- **Database:** PostgreSQL, using the latest stable supported major version selected at implementation time.
- **Backend:** Go, using the latest stable supported release selected at implementation time.
- **Frontend:** TypeScript and React, using current stable releases selected at implementation time.
- **AI:** Mistral AI API with strict structured-output validation.
- **Search:** Staan.AI API behind a replaceable Go provider interface.
- **URL reputation:** urlscan.io lookup API behind a replaceable Go provider interface.
- **Version control:** Git with small, logical commits.
- **CI:** GitHub Actions with mandatory unit tests on every pull request and every push to the protected main branch.

Pin exact dependency versions in `go.mod`, the JavaScript lockfile, container images, and CI. Do not use floating `latest` tags.

### Important product principle

The system must not claim to discover an absolute, objectively unbiased truth. It should produce an **evidence-based assessment with traceable sources, conflicting evidence, and uncertainty**. Political-bias labels and publisher-reputation labels are interpretive metadata, not proof that an article is true or false.

## 2. Required AI result contract

Mistral must return only one valid JSON object, with no Markdown or explanatory text:

```json
{
  "category": "politics",
  "misinformation_level": 0,
  "manipulation_level": 0,
  "bias": false
}
```

| Field | Validation | Meaning |
| --- | --- | --- |
| `category` | Non-empty lowercase snake_case string | Topic such as `politics`, `economy`, `sociology`, `technology`, `health`, or `science` |
| `misinformation_level` | Integer from 0 to 100 | Severity and support for false, unsupported, partially true, or decontextualized claims |
| `manipulation_level` | Integer from 0 to 100 | Deceptive framing, selective omission, emotional manipulation, or manipulated media |
| `bias` | `-2`, `-1`, `0`, `1`, `2`, or `false` | Article tone: far-left, left-wing, center, right-wing, far-right, or not politically applicable |

The Go backend must validate the schema, field types, ranges, and category format before persisting a result. A malformed response must not be shown as a successful analysis. Use a bounded retry for transient API or formatting failures.

The public API may wrap this object with analysis metadata, the original scan timestamp, and sources, but the Mistral result itself must retain the exact shape above. When a URL is terminally rejected, the API returns a rejection status, reason, safe message, and attempt timestamp instead of fabricated category or score fields.

## 3. High-level architecture

Use a modular monolith with separate API and worker entry points. This keeps the first release operable without unnecessary distributed-system complexity while preserving clear boundaries.

```text
factcheck/
├── cmd/
│   ├── api/                 # HTTP API and WebSocket server
│   └── worker/              # Single analysis worker
├── internal/
│   ├── analysis/            # Pipeline orchestration and result validation
│   ├── articles/            # Canonical URLs, cache, and article records
│   ├── domains/             # Permanent domain and consent records
│   ├── fetcher/             # SSRF-safe HTTP and policy discovery
│   ├── queue/               # PostgreSQL-backed queue
│   ├── reputation/          # urlscan.io and publisher reputation providers
│   ├── search/              # Staan.AI provider interface
│   ├── llm/                 # Mistral provider and JSON validation
│   ├── sources/             # Source selection and evidence records
│   ├── websocket/           # Tickets, subscriptions, and progress events
│   └── storage/             # PostgreSQL repositories and transactions
├── migrations/              # Versioned SQL migrations
├── web/                     # React and TypeScript frontend
├── tests/                   # Integration and end-to-end tests
├── .github/workflows/       # CI workflows
├── PLAN.md
├── README.md
├── .env.example
└── .gitignore
```

### Component responsibilities

| Component | Responsibility |
| --- | --- |
| React frontend | URL submission, successful/rejected cache display, 14-day rescan button and cooldown, queue state, accessible progress, scan timestamps, edit disclaimer, and source display |
| Go API | Validation, canonicalization, successful and rejection cache lookup, server-enforced rescan eligibility, queue deduplication, scoped WebSocket tickets, and result retrieval |
| Go worker | One analysis at a time, policy enforcement, page classification, source gathering, Mistral calls, and persistence |
| PostgreSQL | Permanent domain/article metadata, queue state, results, rejections, scan timestamps, sources, and resumable progress events |
| Mistral AI | Classification and evidence synthesis only after deterministic safety and consent checks |
| Staan.AI | Web search through a server-side adapter with quotas, timeouts, and retries |
| urlscan.io | Server-side reputation lookup before contacting a previously unapproved target |

### Built-in analysis tools

Expose two application-controlled tool interfaces to the analysis orchestrator:

- `open_url`: performs all security and consent checks, fetches an approved document, extracts its main content, and returns normalized evidence.
- `search_staan`: searches Staan.AI and returns normalized candidate sources without bypassing later per-source checks.

Verify current Mistral tool-calling and structured-output capabilities during the initial technical spike. Mistral-built-in tools may be used only if the same deterministic Go guardrails cannot be bypassed. Otherwise, keep tool execution in Go and provide Mistral only with approved evidence. The AI prompt must never be responsible for enforcing safety, consent, or source limits.

## 4. Request and analysis pipeline

1. **Validate syntax:** Apply a conservative URL regex as a secondary check, then parse with Go's `net/url`.
2. **Canonicalize:** Normalize scheme and host casing, IDNA hostnames, default ports, fragments, and known tracking parameters without changing meaningful query parameters.
3. **Check local blocks:** Reject a locally blacklisted domain before any network request.
4. **Deduplicate active work:** If the canonical URL is queued or running, attach the new session to the existing analysis instead of creating another job. This takes precedence over an older cache entry during explicit reanalysis.
5. **Check successful and rejection caches:** When no active job exists, return the latest successful cached analysis or an active stored rejection immediately. Include the original scan or attempt timestamp. Either cache hit performs no target, search, reputation, or Mistral request.
6. **Enqueue:** Persist a new job and return its opaque analysis ID, status, and a scoped WebSocket ticket.
7. **Check domain reputation:** Look up the domain with urlscan.io before contacting the target. Do not automatically submit the target to urlscan.io, because that would itself initiate third-party contact.
8. **Enforce network safety:** Validate DNS answers, connect through an SSRF-safe dialer, and revalidate every redirect.
9. **Discover access policy:** Evaluate robots.txt, TDM reservation signals, HTTP headers, and article-level automated/AI-processing refusals.
10. **Fetch and classify the submitted page:** Detect paywalls, unavailable resources, unsupported or unprocessable content, and pages that are not articles. Use deterministic HTTP and extraction signals first. Never bypass a paywall or other access control.
11. **Record a terminal rejection when applicable:** Persist the reason, safe public message, and attempt timestamp, then broadcast the rejection. Later ordinary submissions must use this negative-cache record instead of rescanning.
12. **Check publisher reputation:** For a processable article, record independent publisher political-leaning assessments and their evidence separately from article-level scores.
13. **Gather evidence:** Search Staan.AI, deduplicate and rank candidates, then apply the same URL, reputation, SSRF, robots, and TDM checks to every source.
14. **Analyze:** Build an immutable evidence bundle and call Mistral with the strict JSON contract.
15. **Persist and publish:** Save the result, source list, and minute-precision scan timestamp in one transaction, or save the terminal rejection atomically. Broadcast the final event.

If an article-level refusal is detectable only in HTML, a minimal policy-discovery request is unavoidable. Limit it to the bytes required for policy detection, discard the content, make no further requests, and never send that content to Mistral or another AI provider.

### 4.1 Terminal URL rejections and negative caching

Classify URL-specific failures explicitly. A rejection means that no reliable assessment was produced; it is not evidence of misinformation and must not receive category, misinformation, manipulation, or bias scores.

| Reason code | Example causes | Required behavior |
| --- | --- | --- |
| `paywall_or_login_required` | Subscriber metadata, payment wall, authentication wall, or an approved response that contains no accessible article body | Do not bypass the control, do not analyze a teaser as the full article, and store the rejection |
| `unavailable` | DNS failure, connection failure, timeout, `404`, `410`, or persistent `5xx` after bounded retries | Retry only transient cases within the original job, then store a terminal rejection when retries are exhausted |
| `unprocessable` | Unsupported content type, malformed document, empty extraction, excessive size, or unreadable article structure | Record the safe reason category without exposing raw parser or network errors |
| `not_an_article` | Homepage, search page, login page, error page, random text, binary file, social feed, or other non-article content | Use deterministic page signals first and approved extracted text for Mistral classification only when needed, then store the rejection. Explicit article declarations (`og:type=article`, JSON-LD `Article`/`NewsArticle`/`BlogPosting`) override heuristic listing/title signals — SPA news pages carry heavy link chrome — but never override hard checks (HTTP status, paywall, binary content, minimum prose) |
| `insufficient_evidence` | Fewer than `MinReadSourcesForVerdict` independent sources could actually be read (fetched and yielding usable text) after searching all query angles | Store the rejection with the read/minimum counts as technical detail; never produce a verdict on insufficient evidence |

Negative-cache rules:

- Persist every terminal URL-specific rejection with its canonical URL hash, reason code, safe public message, internal diagnostic category, attempt timestamp, and originating analysis ID.
- Before enqueueing or making any external request, look up an active rejection by canonical URL hash. A match returns the stored rejection and performs zero target, search, reputation, and Mistral requests.
- Apply this to paywalled, unavailable, unprocessable, and non-article URLs. Ordinary resubmission must not automatically rescan them, even when the original reason might later change.
- Allow only an explicit, rate-limited reanalysis action after the 14-day cooldown from `attempted_at` to supersede a rejection. Preserve the old record and create a new analysis rather than deleting history. Security and consent blocks cannot be overridden by this button.
- Where domain policy prohibits permanent full-URL storage, store only the canonical URL hash and non-content rejection metadata. Never retain denied article content.
- Record unexpected Mistral, Staan.AI, database, or other infrastructure outages as `failed`, not as URL-specific rejections. These system failures must not poison the URL's negative cache and may be retried.

### 4.2 Scan timestamps and edited articles

- Store `scanned_at` for a successful analysis and `attempted_at` for a terminal rejection as UTC PostgreSQL `timestamptz` values truncated to minute precision before persistence.
- Return timestamps in RFC 3339 and display them to the minute in the user's locale and timezone, with an explicit timezone or UTC offset. A cached result always shows the original scan time, not the time the cache was read.
- Display this disclaimer next to every successful result, including cached results:

> This analysis reflects the article as it was available at the scan time shown. The article may have been modified, moved, or removed since then.

- Store the submitted article's content hash when available. An eligible explicit reanalysis creates a new analysis row and scan timestamp, compares the new hash with earlier scans, and never silently overwrites the previous result.
- For a rejected URL, display the last attempt time and explain that ordinary resubmission returns the stored rejection unless the user explicitly requests reanalysis after the 14-day cooldown.

### 4.3 User-initiated rescan after two weeks

Declare the cooldown in Go so the API, worker, and tests share one authoritative value:

```go
const UserRescanCooldown = 14 * 24 * time.Hour
```

Rescan rules:

- Whenever a cached page is returned after the user provides a URL, render a **Rescan article** button and return `rescan_available_at` with the cache response.
- For a successful cache entry, eligibility begins at `scanned_at + UserRescanCooldown`. For a cached rejection, it begins at `attempted_at + UserRescanCooldown`. Calculate the instant on the backend using the server's UTC clock, equivalent to 336 hours, and never trust a client-supplied timestamp.
- Before eligibility, show the button disabled with accessible text such as "Rescan available at" followed by the localized date and time. At or after eligibility, enable the button. An optional countdown must not be the only way to understand the state.
- Do not rescan automatically when two weeks elapse. Ordinary URL resubmission returns the existing cache both before and after the cooldown and never resets the timer. Only the button starts a user-requested rescan.
- On click, the backend must recheck authorization, rate limits, server time, cooldown eligibility, local domain blocks, and active work. Reject early or tampered requests with `rescan_available_at` and zero external calls. A security or consent block must not show an enabled rescan button or be overridden.
- An accepted click supersedes an active rejection where applicable, enqueues exactly one job, and issues a WebSocket ticket. Repeated clicks and other sessions attach to that job rather than creating duplicates.
- Disable the button while the rescan is queued or running and show the existing subtle progress. Keep the previous result visible and clearly labeled with its original scan time and edit disclaimer until the new attempt finishes.
- A new successful `scanned_at` or terminal `attempted_at` starts a new 14-day cooldown. Preserve earlier scans and continue to show changed-content indicators when hashes differ.

## 5. Security and consent requirements

### 5.1 URL validation and SSRF prevention

A regex alone is not a SSRF defense. The Go fetcher must implement all of the following:

- Allow only approved schemes, preferably HTTPS only for the first release.
- Reject embedded credentials, unexpected ports, malformed hostnames, local suffixes, and non-HTTP schemes.
- Normalize internationalized hostnames before comparison.
- Reject loopback, private, link-local, multicast, unspecified, reserved, and otherwise non-public IPv4 and IPv6 destinations.
- Validate every A and AAAA answer, not just the first answer.
- Pin the validated address during connection while preserving the correct Host header and TLS SNI, preventing DNS rebinding between validation and connection.
- Revalidate every redirect destination and apply a small redirect limit. Never allow a redirect to bypass a domain blacklist or consent decision.
- Enforce connection, TLS, header, total-request, and response-body deadlines.
- Limit response bytes and accept only supported content types. Decompress defensively with strict compressed-size limits.
- Add a default-deny egress firewall or proxy as defense in depth, including protection for cloud metadata addresses.
- Make the resolver, dialer, and fetcher injectable so hostile-network cases can be unit tested without real external requests.

### 5.2 urlscan.io reputation gate

- Perform a server-side lookup before the first target contact for each unapproved domain.
- Store the provider, verdict, score where available, response metadata, and check timestamp.
- Treat lookup errors, rate limits, and absent data as **unknown**, not safe.
- **Policy (product decision, 2026-12-19; see docs/adr/0004):** only an explicit malicious/unsafe verdict blocks automatic fetching (`reputation_unsafe`). Unknown reputation — absent data, lookup errors, or rate limits — proceeds with a prominent server-side warning on every fetch, because urlscan.io has no scans for most small sites and absent data is not evidence of maliciousness. An audited manual-review path remains required for unsafe verdicts.
- Cache positive reputation only for a defined TTL. Recheck after expiry or when the security policy version changes.
- Never expose the urlscan.io API key to the browser.

### 5.3 robots.txt, TDM, and AI-processing refusal

Use an explicit consent state such as `unknown`, `allowed`, or `denied`. A single boolean cannot represent an unchecked domain.

- Evaluate the robots.txt group applicable to the application's identified user agent, including path rules and relevant crawl constraints.
- Detect supported TDM reservation mechanisms, including relevant HTTP headers and document metadata.
- Detect explicit page-level refusal of automated processing or AI training/analysis where technically identifiable.
- Record the exact directive, detection location, policy snapshot hash, and check time.
- On refusal, set the domain to `denied`, populate its blacklist reason and timestamp, discard fetched content, and make zero Mistral calls.
- Apply the blacklist at the registrable-domain level so alternating subdomains cannot bypass it. Retain host-specific policy evidence.
- Apply the same checks to every evidence source, not only the submitted article.
- Provide an audited manual-review process because a page-specific directive can be broader when enforced as a domain-wide blacklist.

Political leaning alone must never cause a block. Blocks are for security, safety, or access-policy reasons.

### 5.4 Publisher political-leaning reputation

- Use a replaceable provider interface and, where possible, compare multiple independent reputation sources.
- Research must go beyond a generic description: surface the publisher's ownership and parent company, funding model, political or governmental ties of its owners/executives/funders, and notable controversies or independent bias ratings — including details that appear deep inside a source, not only its lead.
- Store the label, rationale or methodology reference, evidence URL, provider, confidence, and last-checked time.
- Display `unknown` or `conflicting` when evidence is absent or inconsistent.
- Keep publisher reputation visually and analytically separate from the article's own bias and misinformation scores.
- Never allow Mistral to invent a publisher reputation without supporting evidence.

## 6. Source gathering and the 100-source limit

Declare the limit in Go, close to the pipeline orchestration:

```go
const MaxSourcesPerAnalysis = 100
```

Enforcement rules:

- Count unique canonical evidence documents, including the submitted article when it is fetched as evidence.
- Enforce the limit in source selection, fetching, evidence-bundle construction, and persistence.
- Never rely on Mistral or a prompt to obey the limit.
- Deduplicate canonical URLs before counting so tracking parameters cannot multiply the budget.
- Stop before fetching or sending source 101 to Mistral.
- Add tests for 0, 1, 100, and 101 candidates, plus duplicate URLs and redirect aliases.
- Combine the source cap with per-job time, byte, token, and external-API cost budgets.
- Prefer primary sources, original reporting, reliable reference material, and credible contradicting evidence. Do not pad the bundle to reach 100 sources.
- Search several complementary query angles (topic, title, key terms) per analysis: a single query caps out at the provider's per-query result limit, so multiple angles are required for thorough research. Merge and deduplicate candidates across angles.
- Evidence sources do not need to be articles: profile pages, company sites, reference pages, and content-section pages (category/tag/author/archive) are valid evidence — information can be discovered anywhere. Only utility/security URLs (login, cart, account, API endpoints, feeds, sitemaps) are pre-filtered. Sources must still pass the same safety checks (reachable, not paywalled, readable text) at fetch time; the article-type restriction applies only to the submitted URL.
- Declare the minimum number of independently read sources required before a verdict in Go (`MinReadSourcesForVerdict`); below it, reject as `insufficient_evidence` instead of producing an unreliable verdict. The submitted article itself never counts toward the minimum.

The backend stores the exact evidence-bundle hash and source IDs used for each decision, making the result reproducible and auditable.

## 7. PostgreSQL data model

Use versioned, reversible migrations and UTC timestamps.

### `domains`

One permanent row per canonical domain, with:

- Opaque ID, canonical host, and registrable domain.
- Current urlscan.io verdict, score where available, and last-checked time.
- Consent state, blacklist reason, blacklisted time, and policy version.
- Current publisher-reputation summary.
- Created and updated timestamps.

### `domain_policy_history`

Append-only robots.txt, TDM, header, and page-refusal observations, including directive type, host, path scope, source, snapshot hash, and detection time.

### `domain_reputation_history`

Append-only urlscan.io and publisher-reputation observations. Keep provider raw responses in JSONB only when needed and subject to a documented retention policy.

### `articles`

One row per approved, contacted canonical article URL:

- Domain foreign key.
- Full canonical URL and a unique SHA-256 canonical-URL hash.
- First and last contacted times.
- Current successful analysis reference.

Create permanent full-URL article records only after reputation and consent checks are positive, including approved URLs that later reject as paywalled, unprocessable, or non-article pages. If preflight denies a domain or full-URL storage is otherwise prohibited, erase any temporary queued URL payload and retain only the permanent domain record plus a canonical URL hash in `url_rejections` when needed for negative caching. Never retain denied article content.

### `analyses`

- Domain foreign key for every attempt and an article foreign key where an approved article exists.
- Canonical URL hash for every attempt, including attempts that cannot create an approved article record. Store the full canonical URL only where domain policy permits it.
- Status: `queued`, `running`, `succeeded`, `rejected`, `failed`, or `blocked`.
- Queue fields: attempts, available time, locked time, and safe error code.
- `scanned_at` for successful analyses and `attempted_at` for terminal rejections, both UTC and truncated to minute precision. Retain full-precision start and completion timestamps separately for operations.
- Derive `rescan_available_at` on the backend as `scanned_at + UserRescanCooldown` or `attempted_at + UserRescanCooldown`. Return it with cached responses but never accept eligibility or timestamps from the client.
- Nullable result fields: category, misinformation level, manipulation level, and bias. These must remain null for rejected attempts.
- Represent `bias: false` distinctly from `bias: 0`, using a nullable bias value plus an applicability flag or an equivalent constrained representation.
- Rejection reason code and safe public message where applicable, plus internal diagnostic metadata that is never exposed directly.
- Submitted-article content hash, evidence-bundle hash, analyzer version, and reanalysis linkage to earlier attempts.

Add check constraints for score ranges, bias values, required successful-result fields, and required rejection reasons. Add a partial unique index that permits only one queued or running job per canonical URL hash, plus an index on `(article_id, scanned_at DESC)` for scan history.

### `url_rejections`

- Domain and originating-analysis foreign keys.
- Canonical URL hash, reason code, safe public message, internal diagnostic category, and minute-precision `attempted_at`.
- Optional submitted-article content hash when one was lawfully obtained.
- `created_at` and `superseded_at`. A partial unique index allows only one active rejection per canonical URL hash where `superseded_at` is null.
- Full canonical URL only when domain policy permits it. Otherwise retain only the hash and non-content metadata.
- Eligible explicit reanalysis after the 14-day cooldown marks the active rejection superseded and preserves it as history. A later failure creates a new rejection row and a new cooldown.

### `analysis_sources`

- Analysis and source-domain foreign keys.
- Approved source article reference and canonical URL where storage is permitted.
- Selection position, fetch status, content hash, and retrieval time.
- `used_in_decision` flag and evidence role such as `supporting`, `contradicting`, or `context`.
- Optional short, rights-reviewed excerpts rather than full copied article text.

### `analysis_events`

Monotonically sequenced progress events per analysis for WebSocket reconnect and snapshot recovery. Include event type, safe JSON payload, and creation time.

### Cache behavior

- Look up the latest successful analysis and any active `url_rejections` record by canonical URL hash before enqueueing or external contact.
- Return `scanned_at`, `analyzer_version`, and `rescan_available_at` for successful cache hits. Return `attempted_at`, the rejection reason, its safe message, and `rescan_available_at` for negative-cache hits.
- Never treat failed, blocked, or rejected jobs as successful cache entries. Terminal URL-specific rejections instead act as negative-cache entries.
- A negative-cache hit returns the stored rejection without rescanning, including for previously unavailable or paywalled URLs.
- If a domain has subsequently been denied, do not serve cached article content; show the blocked state instead.
- Allow user-initiated reanalysis only through the cached-page button after the applicable 14-day cooldown, with authorization and rate limits still enforced. Ordinary resubmission never bypasses or resets either cache, and reaching the cooldown never starts an automatic scan. Mark an earlier rejection superseded where applicable and preserve all earlier scans.

## 8. Queue and duplicate-session behavior

- Use PostgreSQL as the authoritative queue so restarts do not lose work.
- Run exactly one worker in the first release, satisfying the requirement to analyze one URL at a time.
- Use transactional state transitions and row locking. Document how `FOR UPDATE SKIP LOCKED` or advisory locks will support additional workers later.
- Enforce one active job per canonical URL with both application logic and a database unique index.
- When another session submits the same URL, return the existing analysis ID and issue that session its own scoped WebSocket ticket.
- Maintain a subscription registry keyed by analysis ID, not by browser session, so all attached sessions receive the same progress.
- Recover stale running jobs on worker startup using explicit lease expiration.
- Retry transient network failures within the original job using exponential backoff, jitter, and a maximum attempt count. Security and consent denials are not retryable.
- When retries for a URL-specific availability failure are exhausted, persist a terminal `unavailable` rejection and its negative-cache record. Later ordinary submissions do not rescan it.
- Record infrastructure failures as `failed` without creating a URL-specific negative-cache entry. Record every other terminal state safely rather than retrying forever.

## 9. Secure WebSocket progress

### Connection security

- Require WSS in production. Allow plain WS only for loopback development.
- Issue a short-lived, single-use ticket bound to one analysis ID and one subscriber. Reconnects obtain a new ticket through a rate-limited endpoint.
- Validate the ticket, Origin, Host, and authorized analysis during upgrade. Bind tickets to the user session when authentication is present.
- Never place long-lived credentials or API keys in WebSocket URLs.
- Use secure cookies, CSRF protection for ticket issuance, strict CSP, HSTS, and an Origin allowlist.
- Make the WebSocket server-triggered only. Clients may subscribe or reconnect but may not invoke arbitrary backend tools.

### DoS and abuse guardrails

- Per-IP and per-account submission rates, connection rates, and concurrent-connection limits.
- Global and per-domain queue-depth limits, with explicit overload responses.
- HTTP body-size limits and server timeouts.
- WebSocket message-size limits, read/write deadlines, idle timeouts, and ping/pong handling.
- Bounded outbound buffers and a defined slow-consumer policy that disconnects rather than exhausting memory.
- Optional CAPTCHA or step-up verification after suspicious submission patterns.
- Reverse-proxy connection and request limits in addition to application limits.

### Progress events

Send a snapshot on connection, then sequenced events such as:

```json
{
  "type": "progress",
  "analysis_id": "opaque-id",
  "sequence": 42,
  "phase": "analyzing_sources",
  "completed_sources": 12,
  "source_limit": 100,
  "current_source": {
    "host": "example.org",
    "display_url": "https://example.org/article"
  }
}
```

Phases should include `validating`, `checking_reputation`, `checking_access_policy`, `classifying_page`, `searching`, `analyzing_sources`, `synthesizing`, `completed`, `rejected`, `blocked`, and `failed`.

Terminal `completed` events include `scanned_at` and the new `rescan_available_at`. Terminal `rejected` events include the reason code, safe message, `attempted_at`, and the new `rescan_available_at`. A later negative-cache hit returns the same stored terminal state without creating a new scan.

Remove credentials, sensitive query strings, internal addresses, stack traces, raw parser details, and raw provider errors from events. Use reconnect backoff and the last received sequence number to resume without duplicate display.

## 9b. User accounts, roles, and daily quotas

Added 2026-12-20 (product decision; see docs/adr/0006).

### Roles and quotas

| Role | Daily analysis quota | Notes |
| --- | --- | --- |
| Anonymous (unauthenticated) | 3 | Counted against **both** the IP address and an opaque first-party browser-ID cookie (both stored only as HMAC hashes). A request is allowed only while **both** counters are under the limit; clearing cookies or changing IP alone does not reset the other counter. This is a soft abuse limit, not a hard identity boundary. |
| `normal` | 30 | Self-registered accounts. |
| `unlimited` | none | Created by an operator via CLI. |
| `admin` | none | Operator-created; **TOTP 2FA mandatory** before any admin capability; administrator panel comes later. |

- The quota window is the **UTC calendar day**; `reset_at` (next UTC midnight) is returned with limit responses.
- **Only real work counts**: a submission that starts or attaches to analysis work (`202` queued/running) and eligible rescans consume one unit. Cache hits and stored rejections (`200`) are free. Invalid URLs (`400`) are free.
- Charging is atomic (single `INSERT … ON CONFLICT … DO UPDATE … RETURNING` per subject, in one transaction for the anonymous dual counter) so concurrent submissions cannot bypass the limit; exceeding submissions are rolled back and receive `429` with `quota_limit`, `quota_used`, and `quota_reset_at`.
- Quotas are enforced in `internal/analysis` at the exact points where work is created or attached — never in HTTP handlers.

### Accounts and authentication

- **Registration is open** (email + password). No SMTP provider is configured yet, so there is **no email verification and no password reset**; the auth package is structured so SMTP flows (verification, reset) can be enabled later by configuration alone. Users who forget their password are locked out — operators can reset via CLI.
- **Passwords**: argon2id (OWASP parameters), minimum 12 characters, maximum 128. Hashes never leave the server; passwords are never logged.
- **Sessions**: server-side. Opaque 256-bit random token in an `HttpOnly; Secure; SameSite=Lax` cookie (Secure relaxed only for loopback development); only the SHA-256 hash is stored in PostgreSQL, with absolute expiry (30 days) and revocation on logout, password change, or operator disable. Session tokens are never logged.
- **Two-factor authentication**: TOTP (RFC 6238, SHA-1, 30-second step, 6 digits, ±1 step drift) via authenticator apps. Optional for `normal`/`unlimited`, **mandatory for `admin`** capabilities. Secrets are encrypted at rest (AES-256-GCM, key from `AUTH_SECRET_KEY` env) and never logged. Enabling shows 10 single-use recovery codes exactly once; they are stored SHA-256-hashed. Login with 2FA uses a short-lived (5-minute), single-use pending token; at most 5 code attempts per pending token.
- **Brute-force protection**: auth endpoints are rate-limited per IP (sliding window) and failed logins per account trigger a temporary lockout; TOTP attempts are bounded per pending token. Login responses are uniform (no account-existence oracle).
- **Browser identity**: first-party opaque random browser-ID cookie (`HttpOnly; SameSite=Lax`, 1 year) set on first contact; IP addresses are never stored raw — only HMAC-SHA256 hashes keyed by `AUTH_SECRET_KEY`.
- **WebSocket tickets** bind to the account session when authenticated (`u:<user-id>` scope) and to the browser ID otherwise (`a:<hash>` scope), per section 9.
- **Analysis results remain publicly readable by opaque ID** (shareable links, section 11); authentication gates *creating work*, not *reading results*.
- The first admin and any `unlimited` accounts are created with the operator CLI (`cmd/api -create-user`), which prompts for the password with hidden input; credentials never appear in env files or process listings.
- An administrator panel is explicitly **out of scope** for this change; only the role, its quota, and the mandatory-2FA gate are implemented, with an authorization helper ready for the panel.

## 10. React frontend

Implement an explicit UI state machine:

```text
idle → validating → cached_success
                 → cached_rejection
                 → queued → running → completed
                                    ├→ rejected
                                    ├→ blocked
                                    └→ failed
```

The `cached_success` and `cached_rejection` states each have `cooldown`, `rescan_available`, and `rescanning` substates.

Requirements:

- A simple, accessible URL form with client-side validation that does not replace backend validation.
- Clear cached-success, cached-rejection, queued, running, completed, rejected, blocked, and failed states.
- On every cached page returned after URL submission, render a **Rescan article** button. Before `rescan_available_at`, keep it disabled and show the localized availability date and time. At or after that instant, enable it. While a rescan is queued or running, disable it and show progress. Never start a rescan automatically or reset the cooldown through ordinary resubmission.
- A rejection panel with the safe reason, last attempt time, and no fabricated scores. Explain that ordinary resubmission returns the stored rejection and offer explicit reanalysis only when authorized and the 14-day cooldown has elapsed.
- Subtle progress using a small spinner, current phase, and source count. Do not show a fabricated percentage when total work is unknown.
- Use `aria-live="polite"` and respect reduced-motion preferences.
- Reconnect automatically with bounded exponential backoff.
- Render scores with short explanations and links to the stored evidence sources.
- Show publisher reputation separately from article-level results.
- Display `scanned_at` in a semantic `<time>` element, formatted to the minute in the user's timezone with the timezone or UTC offset visible. Cached results always retain the original scan time.
- Display this disclaimer adjacent to every successful result: "This analysis reflects the article as it was available at the scan time shown. The article may have been modified, moved, or removed since then."
- After an eligible rescan, show the new scan time, start a new 14-day cooldown, and, when hashes differ, display a noticeable indication that the article content changed. Preserve access to earlier scans.
- Render untrusted text as text, never injected HTML. Sanitize any future rich-text rendering and maintain a strict CSP.
- Never expose provider API keys, raw diagnostics, internal errors, or other users' analysis tickets.

## 11. HTTP API outline

| Endpoint | Purpose |
| --- | --- |
| `POST /api/analyses` | Validate and canonicalize a URL; return a cached success or rejection, attach to active work, or enqueue it |
| `GET /api/analyses/{id}` | Return an authorized snapshot, progress state, final result, or stored rejection |
| `POST /api/analyses/{id}/reanalyze` | Enqueue a user-requested rescan only at or after the server-computed 14-day `rescan_available_at`, with authorization, rate limits, domain-block checks, and active-job deduplication |
| `POST /api/analyses/{id}/ws-ticket` | Issue a short-lived scoped WebSocket ticket with strict rate limits |
| `GET /ws` | Upgrade an authorized WebSocket connection |
| `POST /api/auth/register` | Create a `normal` account (email + password) and start a session |
| `POST /api/auth/login` | Password login; returns a short-lived pending token when TOTP is enabled |
| `POST /api/auth/totp` | Complete a pending login with a TOTP or recovery code |
| `POST /api/auth/logout` | Revoke the current session |
| `GET /api/auth/me` | Current identity, role, 2FA state, and today's quota usage |
| `POST /api/auth/totp/setup` | Begin TOTP enrollment (returns secret + otpauth URI) |
| `POST /api/auth/totp/enable` | Verify the first code, enable TOTP, return one-time recovery codes |
| `POST /api/auth/totp/disable` | Disable TOTP (password or code required) |
| `POST /api/auth/password` | Change password (current password required); revokes other sessions |
| `GET /healthz` | Liveness probe without external dependencies |
| `GET /readyz` | Readiness probe including database connectivity |

Use `200` for an immediately returned cached success or stored rejection and `202` for queued, already running, or eligible user-requested rescan work. Every cached response includes `rescan_available_at`. Successful responses include `scanned_at`; rejection responses include `status: rejected`, a reason code, safe message, and `attempted_at`. Early or tampered rescan requests receive a safe eligibility error containing `rescan_available_at` and cause zero external calls. Use opaque, unguessable IDs and authorize every status, reanalysis, and ticket request.

## 12. Testing strategy

### Backend unit tests

Mandatory coverage for:

- URL regex, parsing, canonicalization, IDNA, tracking parameters, successful-cache keys, and negative-cache keys.
- Minute-precision UTC timestamp truncation, RFC 3339 serialization, and preservation of the original `scanned_at` on cache hits.
- Rescan eligibility with an injectable clock immediately before, exactly at, and after 14 days, using `scanned_at` for successes and `attempted_at` for rejections.
- Server-side rejection of early rescan requests and client timestamp tampering, cooldown reset after a new terminal attempt, and proof that eligibility never triggers an automatic scan.
- Paywall, unavailable, unprocessable, and non-article classification, including safe public messages and the prohibition on scores for rejected pages.
- Every SSRF address class, DNS rebinding, redirect-based bypass, and invalid scheme.
- robots.txt and TDM parsing, including conflicting and malformed directives.
- Domain blacklist enforcement before network and Mistral calls.
- urlscan.io unknown, error, safe, and unsafe responses.
- The 100-source boundary and deduplication.
- Mistral JSON schema, score ranges, bias values, malformed output, and retries.
- Queue deduplication, lease recovery, and retry classification.
- WebSocket ticket scope, Origin checks, connection limits, and event sequencing.

### Integration tests

Use a real PostgreSQL test database and local fake providers:

- migrations apply and roll back safely, including rejection constraints and partial unique indexes;
- successful and negative-cache hits cause zero external calls;
- each paywall, unavailable, unprocessable, and non-article fixture persists its reason and minute-precision attempt timestamp;
- a second submission of each rejected URL returns the same rejection with zero target, search, reputation, and Mistral calls;
- transient unavailable fixtures exhaust only the configured retries before becoming negatively cached;
- infrastructure failures remain `failed` and do not create negative-cache entries;
- eligible explicit reanalysis after 14 days supersedes a rejection without deleting it and creates a new scan history row;
- rescan requests immediately before the cooldown boundary are rejected with `rescan_available_at` and zero external calls, while requests exactly at the boundary are accepted;
- ordinary resubmission after the cooldown still returns the cache without external calls and does not reset the timer or start an automatic scan;
- repeated rescan clicks and multiple sessions create one job, and each new terminal success or rejection starts a new 14-day cooldown;
- concurrent submissions create one job and multiple subscribers;
- denied domains cause zero analysis fetches and zero Mistral calls;
- source 101 is never fetched or included in the evidence bundle;
- results, rejections, timestamps, and sources commit atomically;
- worker restart does not lose or duplicate completed work;
- WebSocket clients receive snapshots and resumable events, including terminal rejection events.

Use injectable network interfaces or a test-only approved local fixture. Never weaken production SSRF rules to make tests pass.

### Frontend and end-to-end tests

- Vitest and React Testing Library for form states, every rejection reason, result rendering, reconnect behavior, and explicit reanalysis.
- Timestamp tests proving minute precision, visible timezone information, and unchanged original scan times on cached results.
- Cached-page button tests using fake timers for disabled cooldown, accessible availability text, enabled state at exactly 14 days, disabled rescanning state, and cooldown reset after completion.
- Assertion that the article-edit disclaimer is visible beside every successful result and that rejected pages show no scores.
- Playwright for submit, successful and negative caches, duplicate sessions, progress, blocked, rejected, failure, cooldown-boundary, button-driven rescan, and reanalysis flows.
- Automated accessibility checks for labels, focus, announcements, timestamp semantics, and reduced motion.

## 13. Git and GitHub Actions CI

### Git workflow

- Protect `main` and require pull requests with green CI.
- Use short-lived feature branches and small vertical slices.
- Make one logical change per commit, with its tests in the same commit whenever possible.
- Keep every commit buildable. Do not accumulate an entire phase before committing.
- Use clear messages such as `feat: add SSRF-safe redirect validation` and `test: cover source limit boundary`.
- Never commit secrets, provider responses containing credentials, or real user data.
- Record significant architecture choices in short ADRs under `docs/adr/`.

### Required CI jobs

1. **Backend:** formatting check, `go vet`, unit tests with the race detector, and build.
2. **Frontend:** clean lockfile install, TypeScript checking, linting, unit tests, and production build.
3. **Database:** migration and PostgreSQL integration tests.
4. **End to end:** Playwright against local fake providers.
5. **Security:** dependency review, vulnerability scanning, secret scanning, and CodeQL or equivalent SAST for Go and TypeScript.
6. **Artifacts:** build and scan the production container image when containerization is introduced.

Branch protection must require the unit-test jobs and prevent merging when required checks fail or are skipped.

## 14. Phased implementation plan

### Phase 0: Technical spikes and threat model

- Confirm current Mistral structured-output and tool-calling behavior.
- Confirm Staan.AI authentication, search semantics, quotas, and terms.
- Confirm urlscan.io lookup behavior, rate limits, and the meaning of unavailable reputation data.
- Document supported robots.txt and TDM signals and the minimal policy-discovery request.
- Produce a SSRF, DoS, privacy, and abuse threat model.
- Select and pin all stable language, framework, and database versions.

**Done when:** each external provider has a small proven adapter or a documented blocker, and all security decisions have owners and test cases.

### Phase 1: Repository and CI foundation

- Initialize Git, module/workspace structure, formatting, linting, and `.env.example`.
- Add React and Go health endpoints.
- Add initial unit tests and all required GitHub Actions jobs.
- Protect the main branch.

**Done when:** a minimal change can pass CI end to end and a deliberately failing unit test blocks merging.

### Phase 2: Domain safety and consent

- Implement canonicalization, permanent domain records, and reputation history.
- Implement urlscan.io gating and SSRF-safe fetching.
- Implement robots.txt, TDM, refusal detection, and domain blacklisting.
- Prove with mocks that denied content never reaches Mistral.

**Done when:** hostile URL tests and consent tests pass, including redirects, DNS answers, and source fetches.

### Phase 3: Cache, rejections, and persistent queue

- Add article, analysis, and `url_rejections` tables, constraints, scan timestamps, and migrations.
- Implement successful-cache and negative-cache responses, server-computed `rescan_available_at`, the 14-day cooldown, and active-job deduplication.
- Implement the single worker, leases, bounded retries, terminal rejections, and button-initiated reanalysis after eligibility.
- Test cooldown boundaries, ordinary resubmission before and after eligibility, two concurrent sessions, repeated rescan clicks, and repeated submissions of every rejected URL.

**Done when:** cache hits and early rescan requests perform no external calls, only eligible button requests enqueue work, duplicate submissions create exactly one running job, and every rescan preserves prior history and starts a new cooldown.

### Phase 4: Evidence and Mistral analysis

- Add paywall, availability, processability, and article-type classification with persisted terminal rejections.
- Add Staan.AI search, source ranking, deduplication, and the Go-enforced source cap.
- Add approved-content extraction, content hashes, and immutable evidence bundles.
- Add Mistral structured output, backend validation, minute-precision `scanned_at`, result persistence, and source linkage.
- Add publisher reputation as separate evidence metadata.

**Done when:** a fake end-to-end analysis returns valid JSON with its scan time, stores its evidence sources, never exceeds 100 sources, and routes every rejection fixture to the negative cache instead of producing scores.

### Phase 5: Secure live progress

- Add scoped WebSocket tickets, Origin validation, connection limits, and event sequencing.
- Broadcast queue, policy, source, synthesis, and terminal events to all attached sessions.
- Add reconnect snapshots and backpressure handling.

**Done when:** multiple sessions follow one analysis and unauthorized, malformed, or abusive connections are rejected without affecting the worker.

### Phase 6: React user experience

- Build the URL form, state machine, subtle progress display, result view, rejection panel, cached-page **Rescan article** button, and source list.
- Add successful and negative caches, cooldown and enabled button states, duplicate-session, blocked, rejection, failure, and eligible rescan flows.
- Display original scan timestamps to the minute, localized `rescan_available_at`, the article-edit disclaimer, last attempt times, and changed-content indicators.
- Complete unit, end-to-end, fake-timer cooldown, and accessibility tests.

**Done when:** a user can understand what is happening, when the article was scanned, that it may since have changed, when the rescan button becomes available, and that nothing is rescanned automatically.

### Phase 7: Production hardening

- Complete threat-model remediations, load tests, failure drills, and dependency scanning.
- Add structured logs, metrics, tracing, alerts, PostgreSQL backups, and restore tests.
- Redact URLs and tokens in logs and verify secret handling.
- Deploy to staging, run a small controlled acceptance suite, and document rollback.

**Done when:** the release checklist and all critical acceptance tests pass in staging.

## 15. Observability and operations

- Structured logs with analysis IDs, but redacted query strings, tokens, cookies, and sensitive URLs.
- Metrics for queue depth, job duration, successful and negative-cache hits, rescan button requests, early cooldown rejections, rejection reasons, source counts, provider latency, Mistral failures, and WebSocket connections.
- Alerts for queue saturation, repeated provider failures, consent-policy errors, and abnormal connection counts.
- PostgreSQL point-in-time recovery, monitored backups, and regular restore exercises.
- Expand/contract migrations for compatible rolling changes.
- Document provider cost controls because 100 sources per job can otherwise create significant search, bandwidth, and AI usage.

## 16. Decisions to confirm during Phase 0

1. **Unknown reputation:** Recommended behavior is to fail closed for automatic fetching and offer manual review.
2. **Domain-wide refusal:** Confirm that any page-level refusal should blacklist the entire registrable domain, as requested, and define the audited appeal process.
3. **Publisher reputation:** Select independent providers and a conflict-resolution policy before displaying labels.
4. **Anonymous abuse:** Decide whether the MVP is public and anonymous or requires accounts. Public submission needs stronger IP-based limits and anti-automation controls.
5. **Retention:** Permanent domain, approved-article, scan-history, and rejection metadata is required, but full article text should not be stored by default. Where full-URL storage is prohibited, retain only the canonical hash needed for negative caching. Review privacy, copyright, deletion, and legal obligations before launch.
6. **Provider capabilities:** If Mistral-built-in tools cannot enforce the Go guardrails, use Go-mediated tools rather than weakening security.
7. **User-initiated rescan:** The cached-page button is visible but disabled until 14 days after `scanned_at` or `attempted_at`. Decide who may use it after eligibility, require authorization where accounts exist, and enforce the cooldown, rate limits, and domain blocks on the backend. Ordinary resubmission must never reset the timer or trigger an automatic scan.

## 17. Release definition of done

- [ ] A cached successful result or stored rejection returns before queueing or external analysis.
- [ ] Paywall, unavailable, unprocessable, and non-article URLs persist their reason and attempt time; ordinary resubmission causes zero target, search, reputation, and Mistral requests.
- [ ] Infrastructure failures are not incorrectly stored as URL-specific rejections.
- [ ] Two sessions submitting the same active URL share one job and both see progress.
- [ ] Only one URL is analyzed at a time by the worker.
- [ ] Every domain is stored permanently with reputation and consent metadata.
- [ ] Approved full article URLs, decisions, and evidence sources are stored separately.
- [ ] Denied domains receive no further analysis requests and trigger zero Mistral calls.
- [ ] urlscan.io and SSRF checks occur before unapproved target contact.
- [ ] Every redirect and evidence source passes the same safety and consent checks.
- [ ] The Go-enforced 100-source limit has boundary tests proving source 101 is untouched.
- [ ] Mistral output always validates against the required JSON schema.
- [ ] Publisher political reputation is stored and displayed separately from article scores.
- [ ] Every successful result displays its original UTC-recorded scan time to the minute with visible timezone information, including on cache hits.
- [ ] Every successful result displays the disclaimer that the article may have been modified, moved, or removed since the scan.
- [ ] Every cached page returned after URL submission shows a **Rescan article** button, disabled with a localized availability time before 14 days and enabled at or after the boundary.
- [ ] The backend rejects early or tampered rescan requests with zero external calls; ordinary resubmission never resets the cooldown or triggers an automatic scan.
- [ ] An eligible rescan preserves earlier scans, can supersede a rejection, identifies changed content when hashes differ, and starts a new 14-day cooldown.
- [ ] WSS tickets, Origin checks, rate limits, message limits, and backpressure are tested.
- [ ] Frontend progress is subtle, accessible, and reconnectable.
- [ ] Unit tests are mandatory and all required GitHub Actions checks pass.
- [ ] Git history consists of small, buildable, logically scoped commits.
- [ ] Backup restoration, secret redaction, and incident rollback have been rehearsed.
- [ ] Anonymous submissions are limited to 3 per UTC day against both IP and browser-ID counters, with atomic charging and `429` + `quota_reset_at` on excess.
- [ ] `normal` accounts are limited to 30 per UTC day; `unlimited` and `admin` are not limited; cache hits never consume quota.
- [ ] Passwords are argon2id-hashed, sessions are opaque server-side tokens stored only as hashes, and TOTP secrets are encrypted at rest; none appear in logs.
- [ ] TOTP login, recovery codes, brute-force lockouts, and mandatory admin 2FA are tested, including attempt bounds.
- [ ] Auth endpoints are rate-limited and return uniform login responses (no account-existence oracle).
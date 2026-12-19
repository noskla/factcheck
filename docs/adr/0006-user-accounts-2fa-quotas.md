# ADR 0006: User accounts, TOTP 2FA, roles, and daily quotas

- Status: accepted
- Date: 2026-12-20

## Context

The app had no authentication: request identity was an `fc_subscriber` cookie
falling back to a random UUID per request, used only for WebSocket ticket
scoping. The product decision (2026-12-20) adds accounts with three roles and
daily analysis quotas, plus two-factor authentication.

## Decisions (all confirmed with the product owner)

1. **Roles and quotas**: anonymous 3/UTC-day, `normal` 30/UTC-day,
   `unlimited` and `admin` unlimited. Anonymous counting uses **both** the IP
   address and an opaque first-party browser-ID cookie (HMAC-hashed at rest);
   a request is allowed only while both counters are under the limit. Real
   browser fingerprinting (canvas/WebGL) was rejected as invasive and
   GDPR-problematic for an EU-hosted site; the cookie+IP combination is an
   honest *soft* limit — determined abuse can still rotate both.
2. **What counts**: only submissions that start or attach to real work
   (`202`) and eligible rescans. Cache hits and stored rejections are free.
   Charging is atomic in SQL (single upsert per subject, one transaction for
   the anonymous dual counter) and enforced inside `internal/analysis` at the
   exact work-creation points — never in HTTP handlers.
3. **2FA**: TOTP (RFC 6238) with authenticator apps, ±1 step drift, 5
   attempts per 5-minute single-use pending token, plus 10 single-use
   recovery codes shown once at enrollment. **Mandatory for admin
   capabilities**, optional for other roles. Email/SMS codes rejected (no
   SMTP provider; weaker than TOTP).
4. **Sessions**: server-side, opaque 256-bit token in an
   `HttpOnly; Secure; SameSite=Lax` cookie; only SHA-256 hashes stored in
   PostgreSQL; 30-day absolute expiry; revocation on logout/password
   change/disable. JWTs rejected (no revocation, bearer-token misuse risk).
5. **Passwords**: argon2id, min 12 / max 128 chars.
6. **Registration**: open (email + password). **No SMTP provider exists**, so
   no email verification and no password reset for now; the package is
   structured so SMTP flows can be enabled later by configuration alone.
   Operator CLI (`cmd/api -create-user`, hidden password prompt) creates
   admins/unlimited users and can reset passwords.
7. **Secrets**: `AUTH_SECRET_KEY` (env, 32 bytes base64) keys AES-256-GCM
   encryption of TOTP secrets at rest and HMAC hashing of IPs/browser IDs.
   Session/pending/recovery tokens are stored only as SHA-256 hashes.
   Nothing credential-shaped is ever logged.
8. **Brute force**: per-IP sliding-window rate limit on auth endpoints,
   per-account failed-login lockout, bounded TOTP attempts, uniform login
   responses (no account-existence oracle).
9. **Reading vs creating**: analysis results stay publicly readable by
   opaque ID (shareable links remain a feature); auth gates *creating work*.
10. **Admin panel**: explicitly out of scope; only the role, quota, and
    mandatory-2FA gate plus a `RequireAdmin` helper are built.

## Consequences

- Every submission now resolves an identity (session user or anonymous
  IP+browser); the anonymous quota changes the public usage model — heavy
  anonymous users must register.
- Local development needs an `AUTH_SECRET_KEY` in `.env` and an operator
  account for testing beyond 3 analyses/day.
- In-memory brute-force counters and pending-login tokens are per-process;
  a multi-instance deployment would need a shared store (noted for later).
- Without SMTP, forgotten passwords require operator CLI reset.

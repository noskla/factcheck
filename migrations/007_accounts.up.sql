-- User accounts, sessions, TOTP 2FA, recovery codes, and daily quota counters.
-- IDs are generated in Go (google/uuid), consistent with the existing schema.

CREATE TABLE users (
    id            UUID PRIMARY KEY,
    email         TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL CHECK (role IN ('normal', 'unlimited', 'admin')),
    totp_secret   BYTEA,                      -- AES-256-GCM encrypted base32 secret
    totp_enabled  BOOLEAN NOT NULL DEFAULT false,
    disabled_at   TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX users_email_lower_key ON users (lower(email));

CREATE TABLE sessions (
    id         UUID PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,          -- SHA-256 of the opaque cookie token
    ip_hash    TEXT,                          -- HMAC of the creation IP, never raw
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);

CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expiry_idx ON sessions (expires_at) WHERE revoked_at IS NULL;

CREATE TABLE recovery_codes (
    id         UUID PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash  TEXT NOT NULL,                 -- SHA-256 of the single-use code
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX recovery_codes_user_idx ON recovery_codes (user_id);

-- Daily quota counters. subject_type 'ip' and 'browser' serve anonymous
-- callers (both must stay under the limit); 'user' serves registered ones.
-- subject_hash is an HMAC-SHA256 keyed by AUTH_SECRET_KEY, never a raw value.
CREATE TABLE quota_usage (
    subject_type TEXT NOT NULL CHECK (subject_type IN ('ip', 'browser', 'user')),
    subject_hash TEXT NOT NULL,
    day          DATE NOT NULL,
    count        INTEGER NOT NULL DEFAULT 0 CHECK (count >= 0),
    PRIMARY KEY (subject_type, subject_hash, day)
);

-- 001_init.up.sql
-- Core schema for factcheck vertical slice.

CREATE TABLE domains (
    id                  UUID PRIMARY KEY,
    canonical_host      TEXT NOT NULL UNIQUE,
    registrable_domain  TEXT NOT NULL,
    reputation_verdict  TEXT NOT NULL DEFAULT 'unknown',
    reputation_score    INTEGER,
    reputation_checked_at TIMESTAMPTZ,
    consent_state       TEXT NOT NULL DEFAULT 'unknown'
                        CHECK (consent_state IN ('unknown', 'allowed', 'denied')),
    blacklist_reason    TEXT,
    blacklisted_at      TIMESTAMPTZ,
    policy_version      INTEGER NOT NULL DEFAULT 1,
    publisher_leaning   TEXT NOT NULL DEFAULT 'unknown',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE domain_policy_history (
    id              BIGSERIAL PRIMARY KEY,
    domain_id       UUID NOT NULL REFERENCES domains(id),
    directive_type  TEXT NOT NULL,
    host            TEXT NOT NULL,
    path_scope      TEXT,
    source          TEXT NOT NULL,
    snapshot_hash   TEXT NOT NULL,
    detail          TEXT,
    detected_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE articles (
    id                  UUID PRIMARY KEY,
    domain_id           UUID NOT NULL REFERENCES domains(id),
    canonical_url       TEXT NOT NULL,
    canonical_url_hash  TEXT NOT NULL UNIQUE,
    first_contacted_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_contacted_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    current_analysis_id UUID
);

CREATE TABLE analyses (
    id                  UUID PRIMARY KEY,
    domain_id           UUID NOT NULL REFERENCES domains(id),
    article_id          UUID REFERENCES articles(id),
    canonical_url_hash  TEXT NOT NULL,
    canonical_url       TEXT,
    status              TEXT NOT NULL DEFAULT 'queued'
                        CHECK (status IN ('queued', 'running', 'succeeded', 'rejected', 'failed', 'blocked')),
    attempts            INTEGER NOT NULL DEFAULT 0,
    available_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    locked_at           TIMESTAMPTZ,
    lock_expires_at     TIMESTAMPTZ,
    error_code          TEXT,
    scanned_at          TIMESTAMPTZ,
    attempted_at        TIMESTAMPTZ,
    started_at          TIMESTAMPTZ,
    completed_at        TIMESTAMPTZ,
    category            TEXT,
    misinformation_level INTEGER CHECK (misinformation_level BETWEEN 0 AND 100),
    manipulation_level  INTEGER CHECK (manipulation_level BETWEEN 0 AND 100),
    bias_value          INTEGER CHECK (bias_value IN (-2, -1, 0, 1, 2)),
    bias_applicable     BOOLEAN NOT NULL DEFAULT false,
    rejection_reason    TEXT,
    rejection_message   TEXT,
    content_hash        TEXT,
    evidence_bundle_hash TEXT,
    analyzer_version    TEXT NOT NULL DEFAULT '1',
    rescan_of           UUID REFERENCES analyses(id),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT successful_result_fields CHECK (
        status <> 'succeeded' OR (
            scanned_at IS NOT NULL
            AND category IS NOT NULL AND category <> ''
            AND misinformation_level IS NOT NULL
            AND manipulation_level IS NOT NULL
            AND (bias_applicable AND bias_value IS NOT NULL OR NOT bias_applicable AND bias_value IS NULL)
        )
    ),
    CONSTRAINT rejected_fields CHECK (
        status <> 'rejected' OR (
            attempted_at IS NOT NULL
            AND rejection_reason IS NOT NULL
            AND rejection_message IS NOT NULL
            AND category IS NULL
            AND misinformation_level IS NULL
            AND manipulation_level IS NULL
            AND bias_value IS NULL
        )
    )
);

-- Only one queued or running job per canonical URL hash.
CREATE UNIQUE INDEX analyses_one_active_per_url ON analyses (canonical_url_hash)
    WHERE status IN ('queued', 'running');

CREATE INDEX analyses_article_history ON analyses (article_id, scanned_at DESC);

CREATE TABLE url_rejections (
    id                  UUID PRIMARY KEY,
    domain_id           UUID NOT NULL REFERENCES domains(id),
    analysis_id         UUID NOT NULL REFERENCES analyses(id),
    canonical_url_hash  TEXT NOT NULL,
    canonical_url       TEXT,
    reason_code         TEXT NOT NULL,
    safe_message        TEXT NOT NULL,
    diagnostic_category TEXT,
    content_hash        TEXT,
    attempted_at        TIMESTAMPTZ NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    superseded_at       TIMESTAMPTZ
);

-- Only one active (non-superseded) rejection per canonical URL hash.
CREATE UNIQUE INDEX url_rejections_one_active ON url_rejections (canonical_url_hash)
    WHERE superseded_at IS NULL;

CREATE TABLE analysis_sources (
    id                  UUID PRIMARY KEY,
    analysis_id         UUID NOT NULL REFERENCES analyses(id),
    source_domain_id    UUID REFERENCES domains(id),
    article_id          UUID REFERENCES articles(id),
    canonical_url       TEXT NOT NULL,
    canonical_url_hash  TEXT NOT NULL,
    position            INTEGER NOT NULL,
    fetch_status        TEXT NOT NULL DEFAULT 'pending',
    content_hash        TEXT,
    retrieved_at        TIMESTAMPTZ,
    used_in_decision    BOOLEAN NOT NULL DEFAULT false,
    evidence_role       TEXT NOT NULL DEFAULT 'context'
                        CHECK (evidence_role IN ('supporting', 'contradicting', 'context')),
    excerpt             TEXT
);

CREATE INDEX analysis_sources_analysis ON analysis_sources (analysis_id, position);

CREATE TABLE analysis_events (
    id          BIGSERIAL PRIMARY KEY,
    analysis_id UUID NOT NULL REFERENCES analyses(id),
    sequence    INTEGER NOT NULL,
    event_type  TEXT NOT NULL,
    payload     JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (analysis_id, sequence)
);

CREATE INDEX analysis_events_analysis ON analysis_events (analysis_id, sequence);

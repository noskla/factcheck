-- 004_publisher_reputation.up.sql
-- Persist the full grounded publisher-reputation research, not just a leaning
-- label: a one-sentence description, the evidence source, provider, confidence,
-- and when it was last researched (so research runs once per domain, not per
-- analysis). Text columns default to '' (empty = not yet researched);
-- publisher_checked_at stays NULL until the first research completes.
ALTER TABLE domains ADD COLUMN publisher_description  TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN publisher_evidence_url TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN publisher_provider     TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN publisher_confidence   TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN publisher_checked_at   TIMESTAMPTZ;

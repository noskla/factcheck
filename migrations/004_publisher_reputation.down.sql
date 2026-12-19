-- 004_publisher_reputation.down.sql
ALTER TABLE domains DROP COLUMN IF EXISTS publisher_description;
ALTER TABLE domains DROP COLUMN IF EXISTS publisher_evidence_url;
ALTER TABLE domains DROP COLUMN IF EXISTS publisher_provider;
ALTER TABLE domains DROP COLUMN IF EXISTS publisher_confidence;
ALTER TABLE domains DROP COLUMN IF EXISTS publisher_checked_at;

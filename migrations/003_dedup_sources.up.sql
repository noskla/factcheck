-- 003_dedup_sources.up.sql
-- Evidence sources must be unique per analysis. A re-run of an analysis
-- (crash/lease recovery) previously inserted the same sources again.

-- Remove exact-duplicate rows (same analysis + canonical URL), keeping one.
DELETE FROM analysis_sources a
USING analysis_sources b
WHERE a.analysis_id = b.analysis_id
  AND a.canonical_url_hash = b.canonical_url_hash
  AND a.id > b.id;

-- Enforce uniqueness at the database level so duplicates cannot be inserted.
CREATE UNIQUE INDEX analysis_sources_one_per_url
    ON analysis_sources (analysis_id, canonical_url_hash);

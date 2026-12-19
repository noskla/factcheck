-- 002_add_rationale.up.sql
-- Add a short AI-generated rationale explaining the assessment scores.
-- Nullable: results analyzed before this column existed have no rationale.
ALTER TABLE analyses ADD COLUMN rationale TEXT;

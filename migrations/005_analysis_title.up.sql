-- 005_analysis_title.up.sql
-- Persist the extracted article title so the UI can show it as the result
-- heading (previously extracted during analysis but never stored/returned).
ALTER TABLE analyses ADD COLUMN title TEXT;

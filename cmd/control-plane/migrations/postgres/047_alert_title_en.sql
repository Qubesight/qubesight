-- QubeSight (047): the English of the alert title and summary. Detectors produce the alert in two languages; while the UI language is English
-- these columns are shown. An empty value (old rows, old version) falls back to the Turkish title; the English title of old rows
-- is derived at read time from known patterns (assurance_alert_i18n.go).
-- It only adds (expand-only): the old version neither reads nor writes these columns.
ALTER TABLE alerts ADD COLUMN IF NOT EXISTS title_en TEXT NOT NULL DEFAULT '';
ALTER TABLE alerts ADD COLUMN IF NOT EXISTS summary_en TEXT NOT NULL DEFAULT '';

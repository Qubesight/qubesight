-- 2.0.125: The automation scheduler runs once per round in the cluster (round request), the run record says which node evaluated,
-- and the raw log JSON (statement text included) that leaked into the item key in 2.0.124 is cleaned. All can be re-run.

ALTER TABLE automation_runs ADD COLUMN IF NOT EXISTS node TEXT NOT NULL DEFAULT '';
ALTER TABLE automation_settings ADD COLUMN IF NOT EXISTS last_tick_at TIMESTAMPTZ;

-- A real change record key is a short, plain identifier (CHG0010421, PROJ-123, INC/2026/7). It is not raw log JSON or statement text:
-- empty those (item counts, object names and times stay).
UPDATE automation_items SET change_key = ''
 WHERE change_key <> '' AND change_key !~ '^[A-Za-z0-9._:/#-]{1,64}$';

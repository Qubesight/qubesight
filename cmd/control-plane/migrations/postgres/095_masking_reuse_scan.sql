-- 2.0.139: Reusing the scan user when applying masking (per data source, off by default). When on, write operations are done with the scan
-- credential; the separate saved masking credential is not deleted but is not used. Design: docs/MASKING_DRIVERS_2.0.139.md section 6.
ALTER TABLE scan_targets ADD COLUMN IF NOT EXISTS masking_reuse_scan BOOLEAN NOT NULL DEFAULT FALSE;

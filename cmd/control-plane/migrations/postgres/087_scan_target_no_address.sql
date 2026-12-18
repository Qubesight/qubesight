-- 2.0.129: Databases seen from CloudWatch Logs (an RDS/Aurora log group, a self-managed server on EC2) are listed as scan targets
-- without an address ("address and credential required"): host stays empty, the administrator enters the endpoint. So that there can be several targets with an empty address
-- the (engine, address, port) uniqueness applies only to rows with an address. Can be re-run.
DROP INDEX IF EXISTS idx_scan_targets_endpoint;
CREATE UNIQUE INDEX IF NOT EXISTS idx_scan_targets_endpoint ON scan_targets (engine, host, port) WHERE host <> '';

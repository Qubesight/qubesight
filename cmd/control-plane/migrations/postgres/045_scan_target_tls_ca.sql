-- QubeSight (045): TLS CA certificate per sensitive data scan target (SEC-02 review). The verify mode verifies the server certificate with this CA (PEM; for in-house
-- or self-signed CAs); if empty the control plane's system trust store is used. The prefer/require modes do not verify the certificate
-- (the connection is encrypted but open to a man in the middle) and do not use the CA.
-- It only adds (expand-only): the old version does not read this column, an empty text is the old behaviour.
ALTER TABLE scan_targets ADD COLUMN IF NOT EXISTS tls_ca_pem TEXT NOT NULL DEFAULT '';

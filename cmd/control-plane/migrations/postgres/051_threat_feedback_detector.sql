-- QubeSight (051): false positive exceptions also apply to detection categories (Dashboards -> Security: XSS, SQL injection, schema
-- tampering ... pattern detections). kind = 'detector': rule_id is the detection key (e.g. xss), entity is the db user (empty: for everyone),
-- template_hash is ClickHouse normalizedQueryHash(sql_query) (the digest of the SQL with values turned into ?).
-- It only widens the constraint: the old version reads the new type but does not match it with signals (harmless).
ALTER TABLE threat_signal_feedback DROP CONSTRAINT IF EXISTS threat_signal_feedback_kind_check;
ALTER TABLE threat_signal_feedback ADD CONSTRAINT threat_signal_feedback_kind_check CHECK (kind IN ('new_template', 'rule', 'detector'));

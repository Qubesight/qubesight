-- Guardium Data Archive Restore (Plan B) — per-file state (environment settings are in PostgreSQL: guardium_restore_envs)
CREATE TABLE IF NOT EXISTS guardium_restore_files (
	env_id String,
	file_name String,
	file_path String DEFAULT '',
	device String,
	data_date Date,
	format_version UInt32,
	size_bytes UInt64 DEFAULT 0,
	status LowCardinality(String) DEFAULT 'discovered',
	sessions UInt64 DEFAULT 0,
	sqls UInt64 DEFAULT 0,
	duplicates UInt64 DEFAULT 0,
	last_error String DEFAULT '',
	restored_at DateTime DEFAULT toDateTime(0),
	restore_duration_sec UInt32 DEFAULT 0,
	updated_at DateTime DEFAULT now()
) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (env_id, file_name);


CREATE TABLE IF NOT EXISTS global_db_activity_logs
(
    log_id UUID DEFAULT generateUUIDv4(),
    -- record signature computed from all 23 Guardium parameters (SHA-256 hex);
    -- the dedup identity log_id is derived from this signature
    signature_hash String,
    -- Source of the row: live:<collector-ip>, backfill:<ip>, restore:<device-name>; not part of the signature
    source LowCardinality(String),
    -- Enriched Architectural Metadata --
    received_at DateTime64(3),
    log_source String,
    query_category String,
    affected_tables Array(String),
    affected_columns Array(String),
    risk_score UInt8 DEFAULT 0,
    sql_hash String,
    -- Parsed Guardium JSON Keys --
    sql_timestamp DateTime64(3),
    rule_id String,
    rule_description LowCardinality(String),
    severity String,
    violation_id String,
    client_ip LowCardinality(String),
    analyzed_client_ip LowCardinality(String),
    client_port LowCardinality(String),
    client_hostname LowCardinality(String),
    client_mac String,
    server_ip LowCardinality(String),
    sender_ip LowCardinality(String),
    server_port LowCardinality(String),
    server_hostname LowCardinality(String),
    server_type String,
    service_name LowCardinality(String),
    app_user_name LowCardinality(String),
    source_program LowCardinality(String),
    program LowCardinality(String),
    process_id String,
    db_user LowCardinality(String),
    current_db_user LowCardinality(String),
    os_user LowCardinality(String),
    end_user LowCardinality(String),
    cics_user String,
    db_name LowCardinality(String),
    db_protocol String,
    db_protocol_version LowCardinality(String),
    network_protocol String,
    session_id String,
    session_start String,
    session_start_mills String,
    session_end String,
    session_ignored LowCardinality(String),
    request_type String,
    sql_query String CODEC(ZSTD(3)),
    sql_no_value String CODEC(ZSTD(3)),
    verb LowCardinality(String),
    construct_id String,
    classification String,
    category String,
    objects String CODEC(ZSTD(3)),
    object_type String,
    response_time String,
    records_affected String,
    response_length String,
    returned_data_count String,
    succeeded String,
    error String CODEC(ZSTD(3)),
    compressed_uid_chain String CODEC(ZSTD(3)),
    uid_chain String CODEC(ZSTD(3)),
    app_event_type String,
    event_date String,
    event_value_num String,
    event_value_str String,
    authorization_code String,
    bind_var_val String CODEC(ZSTD(3)),
    client_acctng String,
    client_applname String,
    client_wrkstn String,
    ims_part_area String,
    unit_of_work String,
    subject_tag String,
    vendor String,
    product String,
    version LowCardinality(String),
    -- Store raw JSON payload for debugging if needed --
    raw_payload String CODEC(ZSTD(3)),
    -- Alarm template keys that map to no column (correlation alert values, custom keys added by the customer): key names as in the template, values as a JSON object; empty if none --
    additional_info String CODEC(ZSTD(3)),
    -- 1 if verb/object was resolved during restore (the query does not do joinGet) --
    meta_resolved UInt8 DEFAULT 0,
    -- Skip index for lookup by session id (report search, Mindmap, session detail) (2.0.105) --
    INDEX idx_session_id session_id TYPE bloom_filter GRANULARITY 4
)
ENGINE = ReplacingMergeTree(received_at)
PARTITION BY toYYYYMM(sql_timestamp)
ORDER BY (sql_timestamp, log_id)
TTL toDateTime(received_at) + INTERVAL 7 DAY TO VOLUME 'cold'
SETTINGS storage_policy = 'tiered_s3_storage';

CREATE TABLE IF NOT EXISTS unparsed_logs_queue
(
    log_id UUID DEFAULT generateUUIDv4(),
    event_time DateTime64(3),
    source String,
    raw_payload String
)
ENGINE = MergeTree()
PARTITION BY toYYYYMM(event_time)
ORDER BY event_time
TTL toDateTime(event_time) + INTERVAL 14 DAY TO VOLUME 'cold'
SETTINGS storage_policy = 'tiered_s3_storage';

-- Guardium Central Manager settings are in PostgreSQL (guardium_cm_settings).

CREATE TABLE IF NOT EXISTS guardium_stap_health
(
    timestamp DateTime,
    cm_ip String DEFAULT '',
    stap_host String,
    collector_host String,
    status String, -- 'Active', 'Inactive'
    version String,
    os_type String,
    ktap_status String,
    raw_json String
)
ENGINE = MergeTree()
PARTITION BY toYYYYMM(timestamp)
ORDER BY (timestamp, stap_host);

CREATE TABLE IF NOT EXISTS guardium_mu_health
(
    timestamp DateTime,
    cm_ip String DEFAULT '',
    mu_host String,
    mu_ip String DEFAULT '',
    status String, -- 'Online', 'Offline'
    unit_type String DEFAULT '',
    version String,
    parent_collector_host String DEFAULT '',
    raw_json String
)
ENGINE = MergeTree()
PARTITION BY toYYYYMM(timestamp)
ORDER BY (timestamp, mu_host);


-- Guardium synchronised report definitions
CREATE TABLE IF NOT EXISTS guardium_reports (
    report_name String,
    description String DEFAULT '',
    category String DEFAULT '',
    is_qubesight UInt8 DEFAULT 0,
    sync_status LowCardinality(String) DEFAULT 'synced',
    last_sync_at DateTime DEFAULT now(),
    created_at DateTime DEFAULT now(),
    updated_at DateTime DEFAULT now()
) ENGINE = ReplacingMergeTree(updated_at)
PRIMARY KEY (report_name)
ORDER BY (report_name);

-- Exact report counts are persisted as snapshots. A new time window or filter
-- gets a background recount; the previous nearby snapshot is labelled stale.
CREATE TABLE IF NOT EXISTS report_count_snapshots (
    scope_key FixedString(64),
    exact_key FixedString(64),
    from_utc String,
    to_utc String,
    total_count UInt64,
    counted_at DateTime64(3) DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(counted_at)
ORDER BY (scope_key, exact_key)
TTL toDateTime(counted_at) + INTERVAL 1 DAY DELETE;

-- Guardium synchronised policies
CREATE TABLE IF NOT EXISTS guardium_policies (
    id Int64,
    policy_name String,
    policy_level String DEFAULT '',
    policy_category String DEFAULT '',
    selective_audit_trail String DEFAULT 'false',
    rules_on_flat String DEFAULT 'false',
    log_flat String DEFAULT 'false',
    is_installed UInt8 DEFAULT 0,
    installed_appliances Array(String) DEFAULT [],
    rules_count UInt32 DEFAULT 0,
    sync_status LowCardinality(String) DEFAULT 'synced',
    last_sync_at DateTime DEFAULT now(),
    created_at DateTime DEFAULT now(),
    updated_at DateTime DEFAULT now()
) ENGINE = ReplacingMergeTree(updated_at)
PRIMARY KEY (policy_name)
ORDER BY (policy_name);

-- Guardium synchronised policy rules
CREATE TABLE IF NOT EXISTS guardium_policy_rules (
    policy_name String,
    policy_id Int64,
    rule_id Int64,
    rule_description String,
    rule_order UInt32 DEFAULT 0,
    sync_status LowCardinality(String) DEFAULT 'synced',
    last_sync_at DateTime DEFAULT now(),
    created_at DateTime DEFAULT now(),
    updated_at DateTime DEFAULT now()
) ENGINE = ReplacingMergeTree(updated_at)
PRIMARY KEY (policy_name, rule_id)
ORDER BY (policy_name, rule_id);

-- Activity pre-aggregates: dashboard and report count queries stay
-- Legacy V1 retained for rollback. Current reads use activity_stats_v2 and
-- activity_stats_dim_v2, installed/backfilled by control-plane
-- internal/db/activity_stats.go before serving requests. Do not rename these
-- tables to V2: sum states cannot be converted into distinct event-ID states.
-- independent of the raw table size (for the 100TB scale).
-- Time columns are String (ISO): in this installation CH 24.3.18 distributes DateTime-keyed
-- INSERT...SELECT+GROUP BY rows into wrong buckets; String-keyed
-- writing was verified. ISO String comparison is equivalent to chronological ordering.
-- V1 activity_stats / activity_stats_dim tables were removed; the V2 state tables
-- (activity_*_states_v2) are installed by internal/db/activity_stats.go.

-- hour_sql = hour bucket of the event time (sql_timestamp); dashboard windows
-- are computed by the Timestamp column (not received_at).
-- mv_activity_stats_dim: the V1 view was removed (no read used it and it spent ~1 s of server CPU for every insert).

-- Settings (ingest/system policies, groups, integrations, report parameters, sync history) are in PostgreSQL;
-- ClickHouse holds only the incoming data and what derives from it.

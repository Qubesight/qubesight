-- 2.0.139: Source clusters (active / passive members) and the ingest heartbeat (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md Parts A and B, AM3/AM4/AM5).
-- Cluster: the nodes of the same logical database (SQL Server Always On, a Windows failover cluster, a standby server). A passive member does not produce a "source silent"
-- alarm; the cluster gives a single alarm only when all its members are silent. The member name is the entity name of source health (the server IP, if none the server name,
-- if none the source). An entity is in at most one cluster.

CREATE TABLE IF NOT EXISTS source_clusters (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    note TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS source_cluster_members (
    cluster_id BIGINT NOT NULL REFERENCES source_clusters(id) ON DELETE CASCADE,
    asset TEXT NOT NULL,
    PRIMARY KEY (cluster_id, asset),
    UNIQUE (asset)
);

-- The last known active member (failover detection). pending_*: the candidate for the new active member and in how many consecutive evaluations it was seen (AM3; flapping protection).
CREATE TABLE IF NOT EXISTS source_cluster_state (
    cluster_id BIGINT PRIMARY KEY REFERENCES source_clusters(id) ON DELETE CASCADE,
    active_asset TEXT NOT NULL DEFAULT '',
    since TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    previous_asset TEXT NOT NULL DEFAULT '',
    pending_asset TEXT NOT NULL DEFAULT '',
    pending_count INTEGER NOT NULL DEFAULT 0
);

-- Ingest heartbeat targets. There is NO credential: the login deliberately fails (user qubesightheartbeat, a random password on every attempt,
-- stored nowhere and not written to the log). Off by default; the administrator turns it on per source.
CREATE TABLE IF NOT EXISTS heartbeat_targets (
    id BIGSERIAL PRIMARY KEY,
    asset TEXT NOT NULL,
    engine TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    service TEXT NOT NULL DEFAULT '',
    tls TEXT NOT NULL DEFAULT 'prefer',
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    interval_minutes INTEGER NOT NULL DEFAULT 20 CHECK (interval_minutes BETWEEN 5 AND 120),
    cluster_id BIGINT NULL REFERENCES source_clusters(id) ON DELETE SET NULL,
    last_attempt_at TIMESTAMPTZ,
    last_attempt_result TEXT NOT NULL DEFAULT '',     -- auth_failed | unreachable | unexpected_success | other
    last_seen_at TIMESTAMPTZ,                         -- the last heartbeat RECORD (written by the worker)
    last_error TEXT NOT NULL DEFAULT '',
    heartbeat_seen BIGINT NOT NULL DEFAULT 0,         -- the number of recognised heartbeat records (AM4; the worker increments)
    consecutive_unreachable INTEGER NOT NULL DEFAULT 0,
    enabled_at TIMESTAMPTZ,                           -- the last turn-on moment: the "no record arrived" period does not start before this
    last_answered_at TIMESTAMPTZ,                     -- the database's last response (auth_failed)
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (engine, host, port)
);
CREATE INDEX IF NOT EXISTS heartbeat_targets_asset_idx ON heartbeat_targets (asset);

-- AM5: the built-in ingest rule login_heartbeat is seeded ON (it matches only QubeSight's own attempt). The customer's choice is preserved.
INSERT INTO ingest_builtin_rules (id, enabled) VALUES ('login_heartbeat', TRUE) ON CONFLICT (id) DO NOTHING;

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/chmut"
	clickhousedb "github.com/qubesight/control-plane/internal/db"
)

const CurrentClickHouseSchemaVersion uint32 = 1

var (
	ErrClickHouseConnection        = errors.New("clickhouse connection failed")
	ErrClickHouseAuthentication    = errors.New("clickhouse authentication failed")
	ErrClickHouseTLS               = errors.New("clickhouse TLS validation failed")
	ErrClickHouseDDL               = errors.New("clickhouse DDL failed")
	ErrClickHouseCluster           = errors.New("clickhouse cluster is unavailable")
	ErrClickHouseSchemaConflict    = errors.New("clickhouse schema conflict")
	ErrClickHouseVersionConflict   = errors.New("clickhouse schema version conflict")
	ErrClickHouseRuntimeCredential = errors.New("clickhouse runtime credential is required")
)

type ClickHouseProbeResult struct {
	Reachable      bool     `json:"reachable"`
	Endpoint       string   `json:"endpoint"`
	Port           int      `json:"port"`
	TLS            bool     `json:"tls"`
	Version        string   `json:"version,omitempty"`
	ClusterMode    bool     `json:"cluster_mode"`
	Clusters       []string `json:"clusters,omitempty"`
	DatabaseExists bool     `json:"database_exists"`
	ExistingTables []string `json:"existing_tables,omitempty"`
	Message        string   `json:"message"`
}

type ClickHouseProvisionResult struct {
	Success            bool          `json:"success"`
	Database           string        `json:"database"`
	DatabaseCreated    bool          `json:"database_created"`
	TablesCreated      []string      `json:"tables_created"`
	RuntimeUserCreated bool          `json:"runtime_user_created"`
	DBASQLScript       string        `json:"dba_sql_script,omitempty"`
	Version            string        `json:"version,omitempty"`
	Duration           time.Duration `json:"duration"`
}

type canonicalClickHouseTable struct {
	Name            string
	DDL             string
	RequiredColumns map[string]string
}

// CanonicalClickHouseTables is append-only provisioning metadata. Existing
// tables are checked for compatible required columns and are never replaced.
var CanonicalClickHouseTables = []canonicalClickHouseTable{
	{
		Name: "global_db_activity_logs",
		DDL: `CREATE TABLE IF NOT EXISTS %s.global_db_activity_logs
(
    log_id UUID DEFAULT generateUUIDv4(),
    signature_hash String,
    source LowCardinality(String),
    received_at DateTime64(3) DEFAULT now64(3),
    log_source String,
    query_category String,
    affected_tables Array(String),
    affected_columns Array(String),
    risk_score UInt8 DEFAULT 0,
    sql_hash String,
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
    raw_payload String CODEC(ZSTD(3)),
    additional_info String CODEC(ZSTD(3)),
    meta_resolved UInt8 DEFAULT 0,
    INDEX idx_session_id session_id TYPE bloom_filter GRANULARITY 4
) ENGINE = ReplacingMergeTree(received_at)
PARTITION BY toYYYYMM(sql_timestamp)
ORDER BY (sql_timestamp, log_id);`,
		RequiredColumns: map[string]string{
			"log_id": "UUID", "signature_hash": "String", "received_at": "DateTime64(3)",
			"sql_timestamp": "DateTime64(3)", "request_type": "String", "sql_query": "String", "succeeded": "String",
		},
	},
	{
		Name: "guardium_restore_files",
		DDL: `CREATE TABLE IF NOT EXISTS %s.guardium_restore_files (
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
) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (env_id, file_name);`,
		RequiredColumns: map[string]string{"env_id": "String", "file_name": "String", "status": "LowCardinality(String)"},
	},
	{
		// Report count snapshots (api/report_count_snapshots.go). The restricted (SELECT/INSERT only) working account cannot create the table itself: it must also be in the DBA package
		// (deploy/offline/clickhouse_ddl_v2.sql already contained it; the generator was missing it, and TestSETUP03_DBASQLPackage tests that the two are equal).
		Name: "report_count_snapshots",
		DDL: `CREATE TABLE IF NOT EXISTS %s.report_count_snapshots (
    scope_key FixedString(64), exact_key FixedString(64),
    from_utc String, to_utc String, total_count UInt64,
    counted_at DateTime64(3) DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(counted_at)
ORDER BY (scope_key, exact_key)
TTL toDateTime(counted_at) + INTERVAL 1 DAY DELETE;`,
		RequiredColumns: map[string]string{"scope_key": "FixedString(64)", "exact_key": "FixedString(64)", "total_count": "UInt64"},
	},
}

func normalizeClickHouseProvisionSpec(spec ClickHouseSpec) (ClickHouseSpec, error) {
	spec.Endpoint = strings.TrimSpace(spec.Endpoint)
	spec.Database = strings.TrimSpace(spec.Database)
	spec.Username = strings.TrimSpace(spec.Username)
	spec.RuntimeUsername = strings.TrimSpace(spec.RuntimeUsername)
	spec.ClusterName = strings.TrimSpace(spec.ClusterName)
	spec.CACertPath = strings.TrimSpace(spec.CACertPath)
	spec.TLSServerName = strings.TrimSpace(spec.TLSServerName)
	if spec.Database == "" {
		spec.Database = "qubesight"
	}
	if spec.Username == "" {
		spec.Username = "default"
	}
	if spec.RuntimeUsername == "" {
		spec.RuntimeUsername = "qubesight_app"
	}
	if spec.NativePort <= 0 {
		spec.NativePort = 9000
	}
	if spec.NativePort > 65535 {
		return spec, errors.New("clickhouse native port must be between 1 and 65535")
	}
	for label, value := range map[string]string{
		"database": spec.Database, "provisioning username": spec.Username, "runtime username": spec.RuntimeUsername,
	} {
		if !identifierPattern.MatchString(value) {
			return spec, fmt.Errorf("invalid clickhouse %s: %q", label, value)
		}
	}
	if spec.ClusterName != "" && !identifierPattern.MatchString(spec.ClusterName) {
		return spec, fmt.Errorf("invalid clickhouse cluster name: %q", spec.ClusterName)
	}
	if spec.Endpoint != "" && !validIPOrHostRegex.MatchString(spec.Endpoint) {
		return spec, fmt.Errorf("invalid clickhouse endpoint: %q", spec.Endpoint)
	}
	if spec.CACertPath != "" && !spec.TLS {
		return spec, fmt.Errorf("%w: a custom CA requires TLS", ErrClickHouseTLS)
	}
	return spec, nil
}

func clickHouseTLSConfig(spec ClickHouseSpec) (*tls.Config, error) {
	if !spec.TLS {
		return nil, nil
	}
	serverName := spec.TLSServerName
	if serverName == "" {
		serverName = spec.Endpoint
	}
	config := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if spec.CACertPath == "" {
		return config, nil
	}
	pem, err := os.ReadFile(spec.CACertPath)
	if err != nil {
		return nil, fmt.Errorf("%w: custom CA cannot be read", ErrClickHouseTLS)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%w: custom CA is not valid PEM", ErrClickHouseTLS)
	}
	config.RootCAs = pool
	return config, nil
}

// provisionCtx bounds the wait of an ON CLUSTER statement on the other hosts (distributed_ddl_task_timeout: server default 180 s, a profile can make it infinite) by the time the
// installer's context still has; a statement without ON CLUSTER is sent as it is.
func provisionCtx(ctx context.Context, statement string) context.Context {
	if !chmut.OnClusterDDL(statement) {
		return ctx
	}
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"distributed_ddl_task_timeout": chmut.ClusterDDLTimeoutSec(ctx)}))
}

func openClickHouseConnection(spec ClickHouseSpec) (driver.Conn, error) {
	tlsConfig, err := clickHouseTLSConfig(spec)
	if err != nil {
		return nil, err
	}
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr:        []string{fmt.Sprintf("%s:%d", spec.Endpoint, spec.NativePort)},
		Auth:        clickhouse.Auth{Database: "default", Username: spec.Username, Password: spec.Password},
		TLS:         tlsConfig,
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: client initialization failed", ErrClickHouseConnection)
	}
	return conn, nil
}

func classifyClickHouseConnectionError(spec ClickHouseSpec, err error) error {
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "authentication") || strings.Contains(message, "password") || strings.Contains(message, "code: 516") {
		return fmt.Errorf("%w: credentials were rejected", ErrClickHouseAuthentication)
	}
	if spec.TLS && (strings.Contains(message, "certificate") || strings.Contains(message, "tls") || strings.Contains(message, "x509")) {
		return fmt.Errorf("%w: certificate or handshake was rejected", ErrClickHouseTLS)
	}
	return fmt.Errorf("%w: endpoint is unavailable", ErrClickHouseConnection)
}

// ProbeClickHouse authenticates and queries server facts. A successful TCP
// handshake alone is never treated as a successful ClickHouse probe.
func ProbeClickHouse(ctx context.Context, input ClickHouseSpec) (*ClickHouseProbeResult, error) {
	spec, err := normalizeClickHouseProvisionSpec(input)
	if err != nil {
		return nil, err
	}
	if spec.Endpoint == "" {
		return nil, fmt.Errorf("%w: endpoint is required", ErrClickHouseConnection)
	}
	result := &ClickHouseProbeResult{Endpoint: spec.Endpoint, Port: spec.NativePort, TLS: spec.TLS}
	conn, err := openClickHouseConnection(spec)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	if err := conn.Ping(ctx); err != nil {
		return result, classifyClickHouseConnectionError(spec, err)
	}
	result.Reachable = true
	if err := conn.QueryRow(ctx, "SELECT version()").Scan(&result.Version); err != nil {
		return result, fmt.Errorf("%w: version query was rejected", ErrClickHouseConnection)
	}
	rows, err := conn.Query(ctx, "SELECT DISTINCT cluster FROM system.clusters ORDER BY cluster")
	if err != nil {
		return result, fmt.Errorf("%w: cluster metadata query was rejected", ErrClickHouseConnection)
	}
	for rows.Next() {
		var cluster string
		if err := rows.Scan(&cluster); err != nil {
			rows.Close()
			return result, fmt.Errorf("%w: invalid cluster metadata response", ErrClickHouseConnection)
		}
		result.Clusters = append(result.Clusters, cluster)
	}
	if err := rows.Close(); err != nil {
		return result, fmt.Errorf("%w: cluster metadata stream failed", ErrClickHouseConnection)
	}
	result.ClusterMode = len(result.Clusters) > 0
	if spec.ClusterName != "" && !containsString(result.Clusters, spec.ClusterName) {
		return result, fmt.Errorf("%w: configured cluster %q was not reported by the server", ErrClickHouseCluster, spec.ClusterName)
	}
	var databaseCount uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM system.databases WHERE name = ?", spec.Database).Scan(&databaseCount); err != nil {
		return result, fmt.Errorf("%w: database metadata query was rejected", ErrClickHouseConnection)
	}
	result.DatabaseExists = databaseCount == 1
	if result.DatabaseExists {
		rows, err = conn.Query(ctx, "SELECT name FROM system.tables WHERE database = ? ORDER BY name", spec.Database)
		if err != nil {
			return result, fmt.Errorf("%w: table metadata query was rejected", ErrClickHouseConnection)
		}
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				rows.Close()
				return result, fmt.Errorf("%w: invalid table metadata response", ErrClickHouseConnection)
			}
			result.ExistingTables = append(result.ExistingTables, table)
		}
		if err := rows.Close(); err != nil {
			return result, fmt.Errorf("%w: table metadata stream failed", ErrClickHouseConnection)
		}
	}
	result.Message = fmt.Sprintf("ClickHouse %s authenticated at %s:%d", result.Version, spec.Endpoint, spec.NativePort)
	return result, nil
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// GenerateClickHouseDDL creates append-only, idempotent schema DDL.
func GenerateClickHouseDDL(database, clusterName string) ([]string, error) {
	if database == "" {
		database = "qubesight"
	}
	if !identifierPattern.MatchString(database) {
		return nil, fmt.Errorf("invalid clickhouse database name: %q", database)
	}
	if clusterName != "" && !identifierPattern.MatchString(clusterName) {
		return nil, fmt.Errorf("invalid clickhouse cluster name: %q", clusterName)
	}
	clusterClause := ""
	if clusterName != "" {
		clusterClause = " ON CLUSTER " + clusterName
	}
	statements := []string{
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s%s;", database, clusterClause),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.qubesight_schema_migrations%s (
    version UInt32,
    name String,
    applied_at DateTime64(3) DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(applied_at)
ORDER BY version;`, database, clusterClause),
	}
	for _, table := range CanonicalClickHouseTables {
		ddl := fmt.Sprintf(table.DDL, database)
		if clusterClause != "" {
			target := fmt.Sprintf("%s.%s", database, table.Name)
			ddl = strings.Replace(ddl, target, target+clusterClause, 1)
		}
		statements = append(statements, ddl)
	}
	statements = append(statements, clickhousedb.ActivityAggregateDDL(database, clusterName)...)
	// Session events and statement metrics (2.0.101): tables + the session events view.
	statements = append(statements, clickhousedb.SessionMetricsDDL(database, clusterName)...)
	// These statements are also shipped as one clickhouse-client --multiquery
	// init file. Ensure every source, including reusable runtime DDL helpers,
	// has an explicit statement boundary so adjacent CREATE statements cannot
	// be parsed as one invalid query during first boot.
	for i, statement := range statements {
		statement = strings.TrimSpace(statement)
		statements[i] = strings.TrimRight(statement, ";") + ";"
	}
	return statements, nil
}

func clickHouseStringLiteral(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "'", "\\'")
	return "'" + value + "'"
}

func GenerateDBASQLPackage(spec ClickHouseSpec) (string, error) {
	normalized, err := normalizeClickHouseProvisionSpec(spec)
	if err != nil {
		return "", err
	}
	statements, err := GenerateClickHouseDDL(normalized.Database, normalized.ClusterName)
	if err != nil {
		return "", err
	}
	var builder strings.Builder
	builder.WriteString("-- Qubesight Enterprise ClickHouse schema package v2\n")
	builder.WriteString("-- Append-only: existing databases and tables are never dropped or replaced.\n")
	builder.WriteString(fmt.Sprintf("-- Target database: %s\n", normalized.Database))
	if normalized.ClusterName != "" {
		builder.WriteString(fmt.Sprintf("-- Target cluster: %s\n", normalized.ClusterName))
	}
	builder.WriteString("\n")
	for _, statement := range statements {
		builder.WriteString(statement)
		builder.WriteString("\n\n")
	}
	builder.WriteString(fmt.Sprintf("INSERT INTO %s.qubesight_schema_migrations (version, name)\n", normalized.Database))
	builder.WriteString(fmt.Sprintf("SELECT %d, 'setup03_initial' WHERE NOT EXISTS (SELECT 1 FROM %s.qubesight_schema_migrations FINAL WHERE version = %d);\n\n", CurrentClickHouseSchemaVersion, normalized.Database, CurrentClickHouseSchemaVersion))
	builder.WriteString("-- Create the dedicated runtime account through the DBA secret workflow.\n")
	builder.WriteString(fmt.Sprintf("-- CREATE USER IF NOT EXISTS %s IDENTIFIED WITH sha256_password BY '<runtime-secret>';\n", normalized.RuntimeUsername))
	builder.WriteString(fmt.Sprintf("-- GRANT SELECT, INSERT ON %s.* TO %s;\n", normalized.Database, normalized.RuntimeUsername))
	return builder.String(), nil
}

func generateRuntimeUserDDL(spec ClickHouseSpec) []string {
	return []string{
		fmt.Sprintf("CREATE USER IF NOT EXISTS %s IDENTIFIED WITH sha256_password BY %s", spec.RuntimeUsername, clickHouseStringLiteral(spec.RuntimePassword)),
		fmt.Sprintf("GRANT SELECT, INSERT ON %s.* TO %s", spec.Database, spec.RuntimeUsername),
	}
}

func verifyClickHouseRuntimeCredential(ctx context.Context, spec ClickHouseSpec) error {
	tlsConfig, err := clickHouseTLSConfig(spec)
	if err != nil {
		return err
	}
	runtimeConn, err := clickhouse.Open(&clickhouse.Options{
		Addr:        []string{fmt.Sprintf("%s:%d", spec.Endpoint, spec.NativePort)},
		Auth:        clickhouse.Auth{Database: spec.Database, Username: spec.RuntimeUsername, Password: spec.RuntimePassword},
		TLS:         tlsConfig,
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("%w: runtime client initialization failed", ErrClickHouseRuntimeCredential)
	}
	defer runtimeConn.Close()
	if err := runtimeConn.Ping(ctx); err != nil {
		return fmt.Errorf("%w: existing runtime account has a conflicting secret or insufficient access", ErrClickHouseRuntimeCredential)
	}
	return nil
}

func writeProvisioningFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func validateExistingTable(ctx context.Context, conn driver.Conn, database string, table canonicalClickHouseTable) error {
	rows, err := conn.Query(ctx, "SELECT name, type FROM system.columns WHERE database = ? AND table = ?", database, table.Name)
	if err != nil {
		return fmt.Errorf("%w: cannot inspect %s.%s", ErrClickHouseSchemaConflict, database, table.Name)
	}
	defer rows.Close()
	actual := make(map[string]string)
	for rows.Next() {
		var name, columnType string
		if err := rows.Scan(&name, &columnType); err != nil {
			return fmt.Errorf("%w: invalid column metadata for %s.%s", ErrClickHouseSchemaConflict, database, table.Name)
		}
		actual[name] = columnType
	}
	for name, wantedType := range table.RequiredColumns {
		if actual[name] != wantedType {
			return fmt.Errorf("%w: %s.%s column %s has type %q, expected %q", ErrClickHouseSchemaConflict, database, table.Name, name, actual[name], wantedType)
		}
	}
	return nil
}

// ProvisionClickHouse exports the DBA fallback package in every mode. Bundled
// mode prepares private init SQL; existing mode executes and verifies live DDL.
func ProvisionClickHouse(ctx context.Context, input ClickHouseSpec, exportDir string) (*ClickHouseProvisionResult, error) {
	started := time.Now()
	spec, err := normalizeClickHouseProvisionSpec(input)
	if err != nil {
		return nil, err
	}
	result := &ClickHouseProvisionResult{Database: spec.Database}
	packageSQL, err := GenerateDBASQLPackage(spec)
	if err != nil {
		return nil, err
	}
	if exportDir != "" {
		packagePath := filepath.Join(exportDir, "clickhouse_ddl_v2.sql")
		if err := writeProvisioningFile(packagePath, []byte(packageSQL), 0644); err != nil {
			return nil, fmt.Errorf("failed to write DBA SQL package: %w", err)
		}
		result.DBASQLScript = packagePath
	}
	if spec.Mode != ClickHouseExisting {
		if spec.RuntimePassword != "" && exportDir != "" {
			privateSQL := strings.Join(generateRuntimeUserDDL(spec), ";\n") + ";\n"
			if err := writeProvisioningFile(filepath.Join(exportDir, "clickhouse_runtime_user.sql"), []byte(privateSQL), 0600); err != nil {
				return nil, fmt.Errorf("failed to write private runtime user SQL: %w", err)
			}
		}
		result.Success = true
		result.Duration = time.Since(started)
		return result, nil
	}
	if spec.RuntimePassword == "" {
		return nil, fmt.Errorf("%w for %s", ErrClickHouseRuntimeCredential, spec.RuntimeUsername)
	}
	probe, err := ProbeClickHouse(ctx, spec)
	if err != nil {
		return nil, err
	}
	result.Version = probe.Version
	result.DatabaseCreated = !probe.DatabaseExists
	conn, err := openClickHouseConnection(spec)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	statements, err := GenerateClickHouseDDL(spec.Database, spec.ClusterName)
	if err != nil {
		return nil, err
	}
	for _, statement := range statements[:2] {
		if err := conn.Exec(provisionCtx(ctx, statement), statement); err != nil {
			return nil, fmt.Errorf("%w: namespace or migration ledger was rejected", ErrClickHouseDDL)
		}
	}
	var maxVersion uint32
	if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT coalesce(max(version), 0) FROM %s.qubesight_schema_migrations FINAL", spec.Database)).Scan(&maxVersion); err != nil {
		return nil, fmt.Errorf("%w: migration ledger is incompatible", ErrClickHouseSchemaConflict)
	}
	if maxVersion > CurrentClickHouseSchemaVersion {
		return nil, fmt.Errorf("%w: database version %d is newer than installer version %d", ErrClickHouseVersionConflict, maxVersion, CurrentClickHouseSchemaVersion)
	}
	for _, table := range CanonicalClickHouseTables {
		if containsString(probe.ExistingTables, table.Name) {
			if err := validateExistingTable(ctx, conn, spec.Database, table); err != nil {
				return nil, err
			}
		}
	}
	canonicalStart := 2
	canonicalEnd := canonicalStart + len(CanonicalClickHouseTables)
	for i, statement := range statements[canonicalStart:canonicalEnd] {
		if err := conn.Exec(provisionCtx(ctx, statement), statement); err != nil {
			return nil, fmt.Errorf("%w: table %s was rejected", ErrClickHouseDDL, CanonicalClickHouseTables[i].Name)
		}
		if !containsString(probe.ExistingTables, CanonicalClickHouseTables[i].Name) {
			result.TablesCreated = append(result.TablesCreated, CanonicalClickHouseTables[i].Name)
		}
	}
	for _, statement := range statements[canonicalEnd:] {
		if err := conn.Exec(provisionCtx(ctx, statement), statement); err != nil {
			return nil, fmt.Errorf("%w: aggregate schema statement was rejected", ErrClickHouseDDL)
		}
	}
	for _, table := range CanonicalClickHouseTables {
		if err := validateExistingTable(ctx, conn, spec.Database, table); err != nil {
			return nil, err
		}
	}
	migration := fmt.Sprintf("INSERT INTO %s.qubesight_schema_migrations (version, name) SELECT %d, 'setup03_initial' WHERE NOT EXISTS (SELECT 1 FROM %s.qubesight_schema_migrations FINAL WHERE version = %d)", spec.Database, CurrentClickHouseSchemaVersion, spec.Database, CurrentClickHouseSchemaVersion)
	if err := conn.Exec(ctx, migration); err != nil {
		return nil, fmt.Errorf("%w: migration checkpoint was rejected", ErrClickHouseDDL)
	}
	var runtimeUsersBefore uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM system.users WHERE name = ?", spec.RuntimeUsername).Scan(&runtimeUsersBefore); err != nil {
		return nil, fmt.Errorf("%w: dedicated runtime account could not be inspected", ErrClickHouseDDL)
	}
	// Never grant privileges to an account merely because its name collides with
	// the requested runtime account. Prove ownership with the requested secret
	// before changing an existing principal.
	if runtimeUsersBefore > 0 {
		if err := verifyClickHouseRuntimeCredential(ctx, spec); err != nil {
			return nil, err
		}
	}
	for _, statement := range generateRuntimeUserDDL(spec) {
		if err := conn.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("%w: dedicated runtime account could not be prepared; use the exported DBA package", ErrClickHouseDDL)
		}
	}
	var runtimeUsers uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM system.users WHERE name = ?", spec.RuntimeUsername).Scan(&runtimeUsers); err != nil || runtimeUsers != 1 {
		return nil, fmt.Errorf("%w: dedicated runtime account verification failed", ErrClickHouseDDL)
	}
	if err := verifyClickHouseRuntimeCredential(ctx, spec); err != nil {
		return nil, err
	}
	result.RuntimeUserCreated = runtimeUsersBefore == 0
	result.Success = true
	result.Duration = time.Since(started)
	sort.Strings(result.TablesCreated)
	return result, nil
}

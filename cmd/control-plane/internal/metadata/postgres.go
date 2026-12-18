// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/pgdsn"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	postgresmigrations "github.com/qubesight/control-plane/migrations/postgres"
)

// ReloadHook is a callback function invoked with the new *sql.DB pool upon credential reload/reconnect.
type ReloadHook func(ctx context.Context, newDB *sql.DB) error

// PostgresRepository is the PostgreSQL-based metadata repository implementation.
type PostgresRepository struct {
	mu             sync.RWMutex
	db             *sql.DB
	dsn            string
	secretFilePath string
	reloadHooks    []ReloadHook
}

// NewPostgresRepository creates a repository with an existing *sql.DB connection.
func NewPostgresRepository(db *sql.DB) *PostgresRepository {
	return &PostgresRepository{db: db}
}

// NewPostgresRepositoryFromDSN opens a new Postgres pool with a connection string.
func NewPostgresRepositoryFromDSN(dsn string) (*PostgresRepository, error) {
	db, err := sql.Open("postgres", pgdsn.Normalize(dsn))
	if err != nil {
		return nil, fmt.Errorf("postgres bağlantısı açılamadı: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	return &PostgresRepository{db: db, dsn: dsn}, nil
}

// OnReload registers a callback hook to be notified when the DB pool is reloaded.
func (p *PostgresRepository) OnReload(hook ReloadHook) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reloadHooks = append(p.reloadHooks, hook)
}

// SetSecretFilePath sets the secret file path for runtime credential reload.
func (p *PostgresRepository) SetSecretFilePath(path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secretFilePath = path
}

type migrationStep struct {
	Version  int
	Name     string
	Filename string
}

var migrations = []migrationStep{
	{Version: 1, Name: "initial_metadata", Filename: "001_initial_metadata.sql"},
	{Version: 2, Name: "offline_licenses", Filename: "002_licenses.sql"},
	{Version: 3, Name: "marketplace_metering", Filename: "003_marketplace_metering.sql"},
	{Version: 4, Name: "auth_and_jobs", Filename: "004_auth_and_jobs.sql"},
	{Version: 5, Name: "settings_leases_and_sync", Filename: "005_settings_leases_and_sync.sql"},
	{Version: 6, Name: "guardium_cli_password", Filename: "006_guardium_cli_password.sql"},
	{Version: 7, Name: "smtp_settings_columns", Filename: "007_smtp_settings_columns.sql"},
	{Version: 8, Name: "report_catalog", Filename: "008_report_catalog.sql"},
	{Version: 9, Name: "groups", Filename: "009_groups.sql"},
	{Version: 10, Name: "scheduled_jobs", Filename: "010_scheduled_jobs.sql"},
	{Version: 11, Name: "scheduled_job_recurrence", Filename: "011_scheduled_job_recurrence.sql"},
	{Version: 12, Name: "assurance_core", Filename: "012_assurance_core.sql"},
	{Version: 13, Name: "sensitive_catalog", Filename: "013_sensitive_catalog.sql"},
	{Version: 14, Name: "identity_governance", Filename: "014_identity_governance.sql"},
	{Version: 15, Name: "integrity_ledger", Filename: "015_integrity_ledger.sql"}, // removes 028 (replaced by the cold tier)
	{Version: 16, Name: "backup_dr", Filename: "016_backup_dr.sql"},
	{Version: 17, Name: "jsonb_null_repair", Filename: "017_jsonb_null_repair.sql"},
	{Version: 18, Name: "sensitive_scan", Filename: "018_sensitive_scan.sql"},
	{Version: 19, Name: "log_discovery", Filename: "019_log_discovery.sql"},
	{Version: 20, Name: "outbox_claimed_at", Filename: "020_outbox_claimed_at.sql"},
	{Version: 21, Name: "guardium_ignore", Filename: "021_guardium_ignore.sql"},
	{Version: 22, Name: "guardium_ignore_hardening", Filename: "022_guardium_ignore_hardening.sql"},
	{Version: 23, Name: "sso_flow", Filename: "023_sso_flow.sql"},
	{Version: 24, Name: "mfa", Filename: "024_mfa.sql"},
	{Version: 25, Name: "drill_schema", Filename: "025_drill_schema.sql"},
	{Version: 26, Name: "cluster_nodes", Filename: "026_cluster_nodes.sql"},
	{Version: 27, Name: "cluster_node_jobs", Filename: "027_cluster_node_jobs.sql"},
	{Version: 28, Name: "cold_tier", Filename: "028_cold_tier.sql"},
	{Version: 29, Name: "cold_daily", Filename: "029_cold_daily.sql"},
	{Version: 30, Name: "cold_versions", Filename: "030_cold_versions.sql"},
	{Version: 31, Name: "ingest_policies", Filename: "031_ingest_policies.sql"},
	{Version: 32, Name: "cloud_integrations", Filename: "032_cloud_integrations.sql"},
	{Version: 33, Name: "system_policies", Filename: "033_system_policies.sql"},
	{Version: 34, Name: "guardium_restore_envs_snmp", Filename: "034_guardium_restore_envs_snmp.sql"},
	{Version: 35, Name: "report_saved_params", Filename: "035_report_saved_params.sql"},
	{Version: 36, Name: "guardium_cm_settings_api", Filename: "036_guardium_cm_settings_api.sql"},
	{Version: 37, Name: "backup_keys", Filename: "037_backup_keys.sql"},
	{Version: 38, Name: "cold_store_events_ack", Filename: "038_cold_store_events_ack.sql"},
	{Version: 39, Name: "ingest_source_seen", Filename: "039_ingest_source_seen.sql"},
	{Version: 40, Name: "backup_log_copies", Filename: "040_backup_log_copies.sql"},
	{Version: 41, Name: "cluster_node_job_history", Filename: "041_cluster_node_job_history.sql"},
	{Version: 42, Name: "cluster_node_last_seen", Filename: "042_cluster_node_last_seen.sql"},
	{Version: 43, Name: "alert_rule_mail_recipients", Filename: "043_alert_rule_mail_recipients.sql"},
	{Version: 44, Name: "guardium_ssh_host_keys", Filename: "044_guardium_ssh_host_keys.sql"},
	{Version: 45, Name: "scan_target_tls_ca", Filename: "045_scan_target_tls_ca.sql"},
	{Version: 46, Name: "report_deliveries", Filename: "046_report_deliveries.sql"},
	{Version: 47, Name: "alert_title_en", Filename: "047_alert_title_en.sql"},
	{Version: 48, Name: "notification_language", Filename: "048_notification_language.sql"},
	{Version: 49, Name: "threat_analysis", Filename: "049_threat_analysis.sql"},
	{Version: 50, Name: "threat_signal_feedback", Filename: "050_threat_signal_feedback.sql"},
	{Version: 51, Name: "threat_feedback_detector", Filename: "051_threat_feedback_detector.sql"},
	{Version: 52, Name: "sensitive_rule_exceptions", Filename: "052_sensitive_rule_exceptions.sql"},
	{Version: 53, Name: "cold_withdrawn_rows", Filename: "053_cold_withdrawn_rows.sql"},
	{Version: 54, Name: "scan_target_no_auth", Filename: "054_scan_target_no_auth.sql"},
	{Version: 55, Name: "sensitive_groups", Filename: "055_sensitive_groups.sql"},
	{Version: 56, Name: "notification_templates", Filename: "056_notification_templates.sql"},
	{Version: 57, Name: "evidence_packs", Filename: "057_evidence_packs.sql"},
	{Version: 58, Name: "outbox_created_index", Filename: "058_outbox_created_index.sql"},
	{Version: 59, Name: "noise_qs_summarize", Filename: "059_noise_qs_summarize.sql"},
	{Version: 60, Name: "update_channel", Filename: "060_update_channel.sql"},
	{Version: 61, Name: "ingest_builtin_rules", Filename: "061_ingest_builtin_rules.sql"},
	{Version: 62, Name: "pipeline_drop_counts", Filename: "062_pipeline_drop_counts.sql"},
	{Version: 63, Name: "cloudwatch_logs", Filename: "063_cloudwatch_logs.sql"},
	{Version: 64, Name: "cloudwatch_logs_handled", Filename: "064_cloudwatch_logs_handled.sql"},
	{Version: 65, Name: "ingest_session_gate_mask", Filename: "065_ingest_session_gate_mask.sql"},
	{Version: 66, Name: "siem_forwarders", Filename: "066_siem_forwarders.sql"},
	{Version: 67, Name: "llm_providers", Filename: "067_llm_providers.sql"},
	{Version: 68, Name: "api_keys", Filename: "068_api_keys.sql"},
	{Version: 69, Name: "change_reconciliation", Filename: "069_change_reconciliation.sql"},
	{Version: 70, Name: "llm_provider_auth", Filename: "070_llm_provider_auth.sql"},
	{Version: 71, Name: "ai_change_proposals", Filename: "071_ai_change_proposals.sql"},
	{Version: 72, Name: "assistant_sessions", Filename: "072_assistant_sessions.sql"},
	{Version: 73, Name: "group_false_positives", Filename: "073_group_false_positives.sql"},
	{Version: 74, Name: "sensitive_ai_review", Filename: "074_sensitive_ai_review.sql"},
	{Version: 75, Name: "masking", Filename: "075_masking.sql"},
	{Version: 76, Name: "account_directory", Filename: "076_account_directory.sql"},
	{Version: 77, Name: "person_tickets", Filename: "077_person_tickets.sql"},
	{Version: 78, Name: "person_ticket_replies", Filename: "078_person_ticket_replies.sql"},
	{Version: 79, Name: "compliance_runs", Filename: "079_compliance_runs.sql"},
	{Version: 80, Name: "ldap_lookup", Filename: "080_ldap_lookup.sql"},
	{Version: 81, Name: "directory_db_sync", Filename: "081_directory_db_sync.sql"},
	{Version: 82, Name: "ai_jobs", Filename: "082_ai_jobs.sql"},
	{Version: 83, Name: "compliance_evidence_bundle", Filename: "083_compliance_evidence_bundle.sql"},
	{Version: 84, Name: "report_alerts", Filename: "084_report_alerts.sql"},
	{Version: 85, Name: "automations", Filename: "085_automations.sql"},
	{Version: 86, Name: "automation_node_tick", Filename: "086_automation_node_tick.sql"},
	{Version: 87, Name: "scan_target_no_address", Filename: "087_scan_target_no_address.sql"},
	{Version: 88, Name: "cold_late_rows", Filename: "088_cold_late_rows.sql"},
	{Version: 89, Name: "cold_late_review", Filename: "089_cold_late_review.sql"},
	{Version: 90, Name: "cold_quarantine", Filename: "090_cold_quarantine.sql"},
	{Version: 91, Name: "cold_review4", Filename: "091_cold_review4.sql"},
	{Version: 92, Name: "cloudwatch_logs_history", Filename: "092_cloudwatch_logs_history.sql"},
	{Version: 93, Name: "agents", Filename: "093_agents.sql"},
	{Version: 94, Name: "source_clusters_heartbeat", Filename: "094_source_clusters_heartbeat.sql"},
	{Version: 95, Name: "masking_reuse_scan", Filename: "095_masking_reuse_scan.sql"},
	{Version: 96, Name: "entitlements", Filename: "096_entitlements.sql"},
	{Version: 97, Name: "report_alert_conditions", Filename: "097_report_alert_conditions.sql"},
	{Version: 98, Name: "flows", Filename: "098_flows.sql"},
	{Version: 99, Name: "user_preferences", Filename: "099_user_preferences.sql"},
	{Version: 100, Name: "cold_day_verification", Filename: "100_cold_day_verification.sql"},
	{Version: 101, Name: "cold_table_proof", Filename: "101_cold_table_proof.sql"},
	{Version: 102, Name: "report_aliases", Filename: "102_report_aliases.sql"},
	{Version: 103, Name: "reserved_2140", Filename: "103_reserved_2140.sql"},
	{Version: 104, Name: "cold_store_moves", Filename: "104_cold_store_moves.sql"},
	{Version: 105, Name: "reserved_2140_b", Filename: "105_reserved_2140.sql"},
	{Version: 106, Name: "cold_archive_followups", Filename: "106_cold_archive_followups.sql"},
	{Version: 107, Name: "ingest_offset_marks", Filename: "107_ingest_offset_marks.sql"},
}

// migrationLockKey serializes schema migrations across control-plane instances that start at the same time
// (a blue/green update boots the new replica while the old one is still running).
const migrationLockKey int64 = 0x51534d4947524154 // "QSMIGRAT"

// MigrationReport describes what a Migrate call did.
type MigrationReport struct {
	Before  int   `json:"before"`
	After   int   `json:"after"`
	Applied []int `json:"applied"`
}

// LatestMigration is the highest migration version this build knows.
func LatestMigration() int { return migrations[len(migrations)-1].Version }

func (p *PostgresRepository) getDB() (*sql.DB, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.db == nil {
		return nil, errors.New("veritabanı bağlantısı yok")
	}
	return p.db, nil
}

// schemaCurrent returns true if the schema_migrations table exists and every known migration has been applied.
// It needs only the SELECT privilege: if the admin role (control-plane) prepared the schema, the least-privileged runtime role
// without DDL privileges (qubesight_app; worker) can connect to the same schema without problems.
func (p *PostgresRepository) schemaCurrent(ctx context.Context, db *sql.DB) (bool, error) {
	var registered sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT to_regclass('schema_migrations')::text").Scan(&registered); err != nil {
		return false, err
	}
	if !registered.Valid {
		return false, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	applied := make(map[int]bool)
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return false, err
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, m := range migrations {
		if !applied[m.Version] {
			return false, nil
		}
	}
	return true, nil
}

// Init prepares the database schema with atomic transactions from the embedded SQL files under migrations/postgres.
// If the schema is already current it runs no DDL at all (even CREATE TABLE IF NOT EXISTS gives "permission denied" for a role
// without CREATE on the public schema, so it is skipped in that case).
func (p *PostgresRepository) Init(ctx context.Context) error {
	_, err := p.Migrate(ctx)
	return err
}

// maxApplied returns the highest applied migration version (0 when none or when the table does not exist).
func maxApplied(ctx context.Context, db *sql.DB) (int, error) {
	var registered sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT to_regclass('schema_migrations')::text").Scan(&registered); err != nil {
		return 0, err
	}
	if !registered.Valid {
		return 0, nil
	}
	var v sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&v); err != nil {
		return 0, err
	}
	return int(v.Int64), nil
}

// Migrate applies the pending migrations and reports them. Pending work is serialized by a PostgreSQL advisory
// lock so two instances starting together cannot run the same migration concurrently; the second one waits and then
// finds nothing left to do. When the schema is already current no lock and no DDL is needed.
func (p *PostgresRepository) Migrate(ctx context.Context) (MigrationReport, error) {
	var report MigrationReport
	db, err := p.getDB()
	if err != nil {
		return report, err
	}

	if current, checkErr := p.schemaCurrent(ctx, db); checkErr == nil && current {
		v, _ := maxApplied(ctx, db)
		report.Before, report.After = v, v
		return report, nil
	}

	// Hold the lock on one dedicated connection for the whole run.
	conn, err := db.Conn(ctx)
	if err != nil {
		return report, fmt.Errorf("migration bağlantısı alınamadı: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrationLockKey); err != nil {
		return report, fmt.Errorf("migration kilidi alınamadı: %w", err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockKey); err != nil {
			// A connection that may still hold the lock must not go back to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	// 1. schema_migrations tablosunu garanti et
	ensureTableDDL := `
	CREATE TABLE IF NOT EXISTS schema_migrations (
		version INT PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`
	if _, err := db.ExecContext(ctx, ensureTableDDL); err != nil {
		return report, fmt.Errorf("schema_migrations tablosu hazırlanamadı: %w", err)
	}

	// 2. Read the applied migrations (after taking the lock: another waiting process may have finished the job)
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations ORDER BY version ASC")
	if err != nil {
		return report, fmt.Errorf("uygulanmış geçişler sorgulanamadı: %w", err)
	}
	applied := make(map[int]bool)
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return report, fmt.Errorf("geçiş sürümü okunamadı: %w", err)
		}
		applied[v] = true
		if v > report.Before {
			report.Before = v
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, fmt.Errorf("geçiş satır hatası: %w", err)
	}
	rows.Close()

	// 3. Run the migrations that have not been applied, in order, inside an atomic transaction
	report.After = report.Before
	for _, m := range migrations {
		if applied[m.Version] {
			continue
		}

		sqlBytes, err := postgresmigrations.MigrationFS.ReadFile(m.Filename)
		if err != nil {
			return report, fmt.Errorf("geçiş dosyası %s okunamadı: %w", m.Filename, err)
		}

		if err := p.applyMigrationTx(ctx, m.Version, m.Name, string(sqlBytes)); err != nil {
			return report, fmt.Errorf("geçiş %d (%s) uygulanamadı: %w", m.Version, m.Name, err)
		}
		report.Applied = append(report.Applied, m.Version)
		if m.Version > report.After {
			report.After = m.Version
		}
	}
	return report, nil
}

func (p *PostgresRepository) applyMigrationTx(ctx context.Context, version int, name string, sqlScript string) error {
	db, err := p.getDB()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("işlem (tx) başlatılamadı: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, sqlScript); err != nil {
		return fmt.Errorf("geçiş SQL çalıştırılamadı: %w", err)
	}

	// The version record is written inside the transaction only, before the transaction commits.
	// If the transaction fails it is rolled back and the version is NEVER recorded.
	recordSQL := "INSERT INTO schema_migrations (version, name, applied_at) VALUES ($1, $2, NOW()) ON CONFLICT (version) DO NOTHING"
	if _, err := tx.ExecContext(ctx, recordSQL, version, name); err != nil {
		return fmt.Errorf("geçiş sürümü kaydedilemedi: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("işlem (tx) commit edilemedi: %w", err)
	}
	return nil
}

func (p *PostgresRepository) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.db != nil {
		return p.db.Close()
	}
	return nil
}

func (p *PostgresRepository) Ping(ctx context.Context) error {
	p.mu.RLock()
	db := p.db
	p.mu.RUnlock()
	if db == nil {
		return errors.New("veritabanı bağlantısı yok")
	}
	return db.PingContext(ctx)
}

func (p *PostgresRepository) DB() *sql.DB {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.db
}

// ReconnectWithDSN opens a new connection pool with updated DSN, tests connectivity,
// atomically swaps the pool, and drains/closes the previous pool.
func (p *PostgresRepository) ReconnectWithDSN(ctx context.Context, newDSN string) error {
	newDB, err := sql.Open("postgres", pgdsn.Normalize(newDSN))
	if err != nil {
		return fmt.Errorf("yeni postgres bağlantısı açılamadı: %w", err)
	}
	newDB.SetMaxOpenConns(25)
	newDB.SetMaxIdleConns(5)
	newDB.SetConnMaxLifetime(5 * time.Minute)

	if err := newDB.PingContext(ctx); err != nil {
		_ = newDB.Close()
		return fmt.Errorf("yeni postgres havuzu ping başarısız: %w", err)
	}

	p.mu.Lock()
	oldDB := p.db
	p.db = newDB
	p.dsn = newDSN
	hooks := make([]ReloadHook, len(p.reloadHooks))
	copy(hooks, p.reloadHooks)
	p.mu.Unlock()

	for _, hook := range hooks {
		if hook != nil {
			_ = hook(ctx, newDB)
		}
	}

	if oldDB != nil {
		go func(toClose *sql.DB) {
			time.Sleep(1 * time.Second)
			_ = toClose.Close()
		}(oldDB)
	}
	return nil
}

// replacePasswordInDSN swaps the password in either a postgres:// URI or key=value DSN string.
func replacePasswordInDSN(dsn string, newPass string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		user := u.User.Username()
		u.User = url.UserPassword(user, newPass)
		return u.String(), nil
	}

	// Key-value pairs: host=... user=... password=... (the value may be quoted: multi-host DSNs in cluster mode are quoted).
	quoted := "password='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(newPass) + "'"
	re := regexp.MustCompile(`password=(?:'(?:[^'\\]|\\.)*'|\S+)`)
	if re.MatchString(dsn) {
		return re.ReplaceAllLiteralString(dsn, quoted), nil
	}
	return dsn + " " + quoted, nil
}

// ReloadCredentials re-reads the runtime secret file and reconnects the pool with new credentials.
func (p *PostgresRepository) ReloadCredentials(ctx context.Context, secretPath string) error {
	p.mu.RLock()
	activeDSN := p.dsn
	if secretPath == "" {
		secretPath = p.secretFilePath
	}
	p.mu.RUnlock()

	if secretPath == "" {
		secretPath = os.Getenv("POSTGRES_PASSWORD_FILE")
		if secretPath == "" {
			secretPath = os.Getenv("POSTGRES_APP_PASSWORD_FILE")
		}
		if secretPath == "" {
			secretDir := os.Getenv("SECRETS_DIR")
			if secretDir == "" {
				secretDir = "./secrets"
			}
			secretPath = filepath.Join(secretDir, "postgres_app_password")
		}
	}

	content, err := os.ReadFile(secretPath)
	if err != nil {
		return fmt.Errorf("rotasyonlu parola dosyası okunamadı (%s): %w", secretPath, err)
	}
	newPass := strings.TrimSpace(string(content))

	newDSN, err := replacePasswordInDSN(activeDSN, newPass)
	if err != nil {
		return fmt.Errorf("DSN parola güncelleme hatası: %w", err)
	}

	return p.ReconnectWithDSN(ctx, newDSN)
}

func (p *PostgresRepository) RegisterAsset(ctx context.Context, a *Asset) error {
	if a == nil {
		return ErrInvalidPayload
	}
	if !IsValidSourceType(a.SourceType) {
		return ErrInvalidSource
	}

	if a.ID == "" {
		a.ID = "ast-" + uuid.NewString()[:8]
	}

	tagsJSON, err := json.Marshal(a.Tags)
	if err != nil {
		tagsJSON = []byte("[]")
	}

	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	if a.Status == "" {
		a.Status = "active"
	}
	if a.Environment == "" {
		a.Environment = "production"
	}

	query := `
		INSERT INTO metadata_assets (
			id, name, source_type, source_id, engine, host, port, db_name, environment, tags, status, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`
	db, err := p.getDB()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, query,
		a.ID, a.Name, a.SourceType, a.SourceID, a.Engine, a.Host, a.Port, a.DBName,
		a.Environment, string(tagsJSON), a.Status, a.CreatedAt, a.UpdatedAt,
	)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "unique constraint") {
			return ErrDuplicateKey
		}
		return err
	}
	return nil
}

func (p *PostgresRepository) GetAsset(ctx context.Context, id string) (*Asset, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT id, name, source_type, source_id, engine, host, port, db_name, environment, tags, status, created_at, updated_at
		FROM metadata_assets
		WHERE id = $1
	`
	var a Asset
	var tagsRaw string
	err = db.QueryRowContext(ctx, query, id).Scan(
		&a.ID, &a.Name, &a.SourceType, &a.SourceID, &a.Engine, &a.Host, &a.Port, &a.DBName,
		&a.Environment, &tagsRaw, &a.Status, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(tagsRaw), &a.Tags)
	return &a, nil
}

func (p *PostgresRepository) ListAssets(ctx context.Context, filter AssetFilter) ([]Asset, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	var whereClauses []string
	var args []interface{}
	argIdx := 1

	if filter.SourceType != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("source_type = $%d", argIdx))
		args = append(args, filter.SourceType)
		argIdx++
	}
	if filter.SourceID != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("source_id = $%d", argIdx))
		args = append(args, filter.SourceID)
		argIdx++
	}
	if filter.Engine != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("engine = $%d", argIdx))
		args = append(args, filter.Engine)
		argIdx++
	}
	if filter.Environment != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("environment = $%d", argIdx))
		args = append(args, filter.Environment)
		argIdx++
	}
	if filter.Status != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, filter.Status)
		argIdx++
	}
	if filter.Search != "" {
		searchPattern := "%" + strings.ToLower(filter.Search) + "%"
		whereClauses = append(whereClauses, fmt.Sprintf("(LOWER(name) LIKE $%d OR LOWER(host) LIKE $%d OR LOWER(db_name) LIKE $%d)", argIdx, argIdx, argIdx))
		args = append(args, searchPattern)
		argIdx++
	}

	whereSQL := ""
	if len(whereClauses) > 0 {
		whereSQL = "WHERE " + strings.Join(whereClauses, " AND ")
	}

	limitSQL := ""
	if filter.Limit > 0 {
		limitSQL = fmt.Sprintf("LIMIT %d", filter.Limit)
	}
	if filter.Offset > 0 {
		limitSQL += fmt.Sprintf(" OFFSET %d", filter.Offset)
	}

	query := fmt.Sprintf(`
		SELECT id, name, source_type, source_id, engine, host, port, db_name, environment, tags, status, created_at, updated_at
		FROM metadata_assets
		%s
		ORDER BY created_at DESC
		%s
	`, whereSQL, limitSQL)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var assets []Asset
	for rows.Next() {
		var a Asset
		var tagsRaw string
		if err := rows.Scan(
			&a.ID, &a.Name, &a.SourceType, &a.SourceID, &a.Engine, &a.Host, &a.Port, &a.DBName,
			&a.Environment, &tagsRaw, &a.Status, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tagsRaw), &a.Tags)
		assets = append(assets, a)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return assets, nil
}

func (p *PostgresRepository) UpdateAsset(ctx context.Context, a *Asset) error {
	if a == nil || a.ID == "" {
		return ErrInvalidPayload
	}
	if !IsValidSourceType(a.SourceType) {
		return ErrInvalidSource
	}

	tagsJSON, err := json.Marshal(a.Tags)
	if err != nil {
		tagsJSON = []byte("[]")
	}
	a.UpdatedAt = time.Now().UTC()

	query := `
		UPDATE metadata_assets SET
			name = $1, source_type = $2, source_id = $3, engine = $4,
			host = $5, port = $6, db_name = $7, environment = $8,
			tags = $9, status = $10, updated_at = $11
		WHERE id = $12
	`
	db, err := p.getDB()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, query,
		a.Name, a.SourceType, a.SourceID, a.Engine,
		a.Host, a.Port, a.DBName, a.Environment,
		string(tagsJSON), a.Status, a.UpdatedAt, a.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresRepository) DeleteAsset(ctx context.Context, id string) error {
	db, err := p.getDB()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, "DELETE FROM metadata_assets WHERE id = $1", id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountMonitoredDatabases is the number of monitored databases counted in the license: database servers whose activity was seen in the logs within the last windowDays days
// (engine + address + port; the target list that the sensitive-data scan discovers from the logs, scan_targets). Whether the scan is on or off does not
// change the count: log monitoring is independent of the scan. Returns 0 if the table does not exist (a very old schema).
func (p *PostgresRepository) CountMonitoredDatabases(ctx context.Context, windowDays int) (int, error) {
	db, err := p.getDB()
	if err != nil {
		return 0, err
	}
	var n int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM scan_targets WHERE last_seen >= NOW() - make_interval(days => $1)`, windowDays).Scan(&n)
	if err != nil && strings.Contains(err.Error(), "scan_targets") && strings.Contains(err.Error(), "does not exist") {
		return 0, nil
	}
	return n, err
}

func (p *PostgresRepository) SaveCheckpoint(ctx context.Context, cp *Checkpoint) error {
	if cp == nil || cp.SourceID == "" {
		return ErrInvalidPayload
	}
	db, err := p.getDB()
	if err != nil {
		return err
	}
	cp.UpdatedAt = time.Now().UTC()

	query := `
		INSERT INTO metadata_checkpoints (
			source_id, stream_or_topic, partition_or_shard, sequence_number, offset_pos, consumer_id, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (source_id, stream_or_topic, partition_or_shard)
		DO UPDATE SET
			sequence_number = EXCLUDED.sequence_number,
			offset_pos = EXCLUDED.offset_pos,
			consumer_id = EXCLUDED.consumer_id,
			updated_at = EXCLUDED.updated_at
	`
	_, err = db.ExecContext(ctx, query,
		cp.SourceID, cp.StreamOrTopic, cp.PartitionOrShard,
		cp.SequenceNumber, cp.Offset, cp.ConsumerID, cp.UpdatedAt,
	)
	return err
}

func (p *PostgresRepository) GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*Checkpoint, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT source_id, stream_or_topic, partition_or_shard, sequence_number, offset_pos, consumer_id, updated_at
		FROM metadata_checkpoints
		WHERE source_id = $1 AND stream_or_topic = $2 AND partition_or_shard = $3
	`
	var cp Checkpoint
	err = db.QueryRowContext(ctx, query, sourceID, streamOrTopic, partitionOrShard).Scan(
		&cp.SourceID, &cp.StreamOrTopic, &cp.PartitionOrShard,
		&cp.SequenceNumber, &cp.Offset, &cp.ConsumerID, &cp.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &cp, nil
}

func (p *PostgresRepository) SaveQuarantine(ctx context.Context, q *QuarantinedEvent) error {
	if q == nil || q.RawPayload == "" {
		return ErrInvalidPayload
	}
	db, err := p.getDB()
	if err != nil {
		return err
	}
	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}

	query := `
		INSERT INTO metadata_quarantine (
			id, source_type, source_id, raw_payload, raw_hash, error_detail, parser_version, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	// Text fields are made acceptable to PostgreSQL (see pgText); raw_hash stays as the digest of the original bytes.
	_, err = db.ExecContext(ctx, query,
		q.ID, pgText(q.SourceType), pgText(q.SourceID), pgText(q.RawPayload), q.RawHash, pgText(q.ErrorDetail), q.ParserVersion, q.CreatedAt,
	)
	return err
}

func (p *PostgresRepository) GetQuarantine(ctx context.Context, id string) (*QuarantinedEvent, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT id, source_type, source_id, raw_payload, raw_hash, error_detail, parser_version, created_at
		FROM metadata_quarantine
		WHERE id = $1
	`
	var q QuarantinedEvent
	err = db.QueryRowContext(ctx, query, id).Scan(
		&q.ID, &q.SourceType, &q.SourceID, &q.RawPayload, &q.RawHash, &q.ErrorDetail, &q.ParserVersion, &q.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &q, nil
}

func (p *PostgresRepository) ListQuarantine(ctx context.Context, limit, offset int) ([]QuarantinedEvent, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	limitSQL := "LIMIT 100"
	if limit > 0 {
		limitSQL = fmt.Sprintf("LIMIT %d", limit)
	}
	if offset > 0 {
		limitSQL += fmt.Sprintf(" OFFSET %d", offset)
	}

	query := fmt.Sprintf(`
		SELECT id, source_type, source_id, raw_payload, raw_hash, error_detail, parser_version, created_at
		FROM metadata_quarantine
		ORDER BY created_at DESC
		%s
	`, limitSQL)

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []QuarantinedEvent
	for rows.Next() {
		var q QuarantinedEvent
		if err := rows.Scan(
			&q.ID, &q.SourceType, &q.SourceID, &q.RawPayload, &q.RawHash, &q.ErrorDetail, &q.ParserVersion, &q.CreatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, q)
	}
	return list, rows.Err()
}

func (p *PostgresRepository) SaveLicense(ctx context.Context, lic *StoredLicense) error {
	if lic == nil || lic.LicenseID == "" {
		return ErrInvalidPayload
	}
	db, err := p.getDB()
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Deactivate any existing active license
	if _, err := tx.ExecContext(ctx, "UPDATE metadata_licenses SET is_active = false WHERE is_active = true"); err != nil {
		return err
	}

	claims := lic.ClaimsJSON
	if claims == "" {
		claims = "{}"
	}

	query := `
		INSERT INTO metadata_licenses (
			license_id, customer_id, edition, raw_token, claims_json, is_active, issued_at, not_before, expires_at, created_at
		) VALUES ($1, $2, $3, $4, $5::jsonb, true, $6, $7, $8, NOW())
		ON CONFLICT (license_id) DO UPDATE SET
			is_active = true,
			raw_token = EXCLUDED.raw_token,
			claims_json = EXCLUDED.claims_json,
			expires_at = EXCLUDED.expires_at
	`
	if _, err := tx.ExecContext(ctx, query,
		lic.LicenseID, lic.CustomerID, lic.Edition, lic.RawToken, claims, lic.IssuedAt, lic.NotBefore, lic.ExpiresAt,
	); err != nil {
		return err
	}

	return tx.Commit()
}

func (p *PostgresRepository) GetActiveLicense(ctx context.Context) (*StoredLicense, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT license_id, customer_id, edition, raw_token, claims_json::text, is_active, issued_at, not_before, expires_at, created_at
		FROM metadata_licenses
		WHERE is_active = true
		ORDER BY created_at DESC
		LIMIT 1
	`
	row := db.QueryRowContext(ctx, query)
	var lic StoredLicense
	if err := row.Scan(
		&lic.LicenseID, &lic.CustomerID, &lic.Edition, &lic.RawToken, &lic.ClaimsJSON, &lic.IsActive, &lic.IssuedAt, &lic.NotBefore, &lic.ExpiresAt, &lic.CreatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &lic, nil
}

func (p *PostgresRepository) SaveLicenseAudit(ctx context.Context, audit *LicenseAuditEntry) error {
	if audit == nil {
		return ErrInvalidPayload
	}
	db, err := p.getDB()
	if err != nil {
		return err
	}
	id := audit.ID
	if id == "" {
		id = "aud-" + uuid.NewString()[:8]
	}

	query := `
		INSERT INTO metadata_license_audit (id, license_id, action, actor, details, created_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
	`
	_, err = db.ExecContext(ctx, query, id, audit.LicenseID, audit.Action, audit.Actor, audit.Details)
	return err
}

func (p *PostgresRepository) ListLicenseAudit(ctx context.Context, limit int) ([]LicenseAuditEntry, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	limitSQL := "LIMIT 100"
	if limit > 0 {
		limitSQL = fmt.Sprintf("LIMIT %d", limit)
	}

	query := fmt.Sprintf(`
		SELECT id, license_id, action, actor, details, created_at
		FROM metadata_license_audit
		ORDER BY created_at DESC
		%s
	`, limitSQL)

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []LicenseAuditEntry
	for rows.Next() {
		var a LicenseAuditEntry
		if err := rows.Scan(&a.ID, &a.LicenseID, &a.Action, &a.Actor, &a.Details, &a.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func (p *PostgresRepository) RecordSystemTime(ctx context.Context, now time.Time) (time.Time, error) {
	db, err := p.getDB()
	if err != nil {
		return time.Time{}, err
	}
	// Read existing last_seen_time
	var prev time.Time
	err = db.QueryRowContext(ctx, "SELECT last_seen_time FROM metadata_system_clock WHERE clock_key = 'system'").Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}

	// Upsert new time
	upsert := `
		INSERT INTO metadata_system_clock (clock_key, last_seen_time, updated_at)
		VALUES ('system', $1, NOW())
		ON CONFLICT (clock_key) DO UPDATE SET
			last_seen_time = GREATEST(metadata_system_clock.last_seen_time, EXCLUDED.last_seen_time),
			updated_at = NOW()
	`
	_, err = db.ExecContext(ctx, upsert, now)
	return prev, err
}

func (p *PostgresRepository) SaveMeteringRecord(ctx context.Context, record *MarketplaceMeteringRecord) error {
	if record == nil || record.RecordID == "" {
		return ErrInvalidPayload
	}
	db, err := p.getDB()
	if err != nil {
		return err
	}

	query := `
		INSERT INTO metadata_marketplace_metering (
			record_id, provider, subscription_id, dimension, quantity, record_timestamp, delivered, attempts, last_error, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW())
		ON CONFLICT (record_id) DO UPDATE SET
			quantity = EXCLUDED.quantity,
			attempts = EXCLUDED.attempts,
			last_error = EXCLUDED.last_error
	`
	_, err = db.ExecContext(ctx, query,
		record.RecordID, record.Provider, record.SubscriptionID, record.Dimension,
		record.Quantity, record.RecordTimestamp, record.Delivered, record.Attempts, record.LastError,
	)
	return err
}

func (p *PostgresRepository) GetMeteringRecord(ctx context.Context, recordID string) (*MarketplaceMeteringRecord, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT record_id, provider, subscription_id, dimension, quantity, record_timestamp, delivered, delivered_at, attempts, last_error, created_at
		FROM metadata_marketplace_metering
		WHERE record_id = $1
	`
	var r MarketplaceMeteringRecord
	var delAt sql.NullTime
	err = db.QueryRowContext(ctx, query, recordID).Scan(
		&r.RecordID, &r.Provider, &r.SubscriptionID, &r.Dimension, &r.Quantity, &r.RecordTimestamp,
		&r.Delivered, &delAt, &r.Attempts, &r.LastError, &r.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if delAt.Valid {
		r.DeliveredAt = &delAt.Time
	}
	return &r, nil
}

func (p *PostgresRepository) ListUndeliveredMeteringRecords(ctx context.Context, limit int) ([]MarketplaceMeteringRecord, error) {
	db, err := p.getDB()
	if err != nil {
		return nil, err
	}
	limitSQL := "LIMIT 100"
	if limit > 0 {
		limitSQL = fmt.Sprintf("LIMIT %d", limit)
	}

	query := fmt.Sprintf(`
		SELECT record_id, provider, subscription_id, dimension, quantity, record_timestamp, delivered, delivered_at, attempts, last_error, created_at
		FROM metadata_marketplace_metering
		WHERE delivered = false
		ORDER BY created_at ASC
		%s
	`, limitSQL)

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []MarketplaceMeteringRecord
	for rows.Next() {
		var r MarketplaceMeteringRecord
		var delAt sql.NullTime
		if err := rows.Scan(
			&r.RecordID, &r.Provider, &r.SubscriptionID, &r.Dimension, &r.Quantity, &r.RecordTimestamp,
			&r.Delivered, &delAt, &r.Attempts, &r.LastError, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		if delAt.Valid {
			r.DeliveredAt = &delAt.Time
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (p *PostgresRepository) MarkMeteringRecordDelivered(ctx context.Context, recordID string, deliveredAt time.Time) error {
	db, err := p.getDB()
	if err != nil {
		return err
	}
	query := `
		UPDATE metadata_marketplace_metering
		SET delivered = true, delivered_at = $1
		WHERE record_id = $2
	`
	res, err := db.ExecContext(ctx, query, deliveredAt, recordID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresRepository) UpdateMeteringRecordAttempt(ctx context.Context, recordID string, lastError string) error {
	db, err := p.getDB()
	if err != nil {
		return err
	}
	query := `
		UPDATE metadata_marketplace_metering
		SET attempts = attempts + 1, last_error = $1
		WHERE record_id = $2
	`
	res, err := db.ExecContext(ctx, query, lastError, recordID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

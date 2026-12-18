// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/pgdsn"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	DefaultMetadataHost = "metadata-db"
	DefaultMetadataPort = "5432"
	DefaultMetadataDB   = "qubesight_metadata"

	// Roles
	DefaultAdminUser   = "qubesight_admin"
	DefaultRuntimeUser = "qubesight_app"

	// Standard Secret Paths
	DefaultAdminSecretPath   = "./secrets/metadata_db_password"
	DefaultRuntimeSecretPath = "./secrets/metadata_db_app_password"

	// Upgrade Advisory Lock ID to prevent parallel upgrades
	UpgradeAdvisoryLockKey = 9876543210
)

var (
	validRoleNameRegex = regexp.MustCompile(`^[a-zA-Z0-9_]{1,63}$`)
	dsnURIPassword     = regexp.MustCompile(`://([^:]+):([^@]+)@`)
	dsnKVPassword      = regexp.MustCompile(`password=([^ ]+)`)
)

// findPgDump locates the pg_dump binary from PG_DUMP_PATH, PATH, or standard installation paths.
func findPgDump() (string, error) {
	if p := os.Getenv("PG_DUMP_PATH"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath("pg_dump"); err == nil {
		return p, nil
	}
	candidates := []string{
		"/opt/homebrew/opt/libpq/bin/pg_dump",
		"/usr/local/opt/libpq/bin/pg_dump",
		"/opt/homebrew/bin/pg_dump",
		"/usr/local/bin/pg_dump",
		"/usr/bin/pg_dump",
		"/usr/lib/postgresql/16/bin/pg_dump",
		"/usr/lib/postgresql/15/bin/pg_dump",
		"/usr/lib/postgresql/17/bin/pg_dump",
		"/usr/lib/postgresql/14/bin/pg_dump",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", errors.New("postgresql client tool 'pg_dump' is required for full backup but was not found; install postgresql-client or configure PG_DUMP_PATH")
}

// findPsql locates the psql binary from PSQL_PATH, PATH, or standard installation paths.
func findPsql() (string, error) {
	if p := os.Getenv("PSQL_PATH"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath("psql"); err == nil {
		return p, nil
	}
	candidates := []string{
		"/opt/homebrew/opt/libpq/bin/psql",
		"/usr/local/opt/libpq/bin/psql",
		"/opt/homebrew/bin/psql",
		"/usr/local/bin/psql",
		"/usr/bin/psql",
		"/usr/lib/postgresql/16/bin/psql",
		"/usr/lib/postgresql/15/bin/psql",
		"/usr/lib/postgresql/17/bin/psql",
		"/usr/lib/postgresql/14/bin/psql",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", errors.New("postgresql client tool 'psql' is required for full restore but was not found; install postgresql-client or configure PSQL_PATH")
}

// MetadataConfig holds PostgreSQL metadata database configuration.
type MetadataConfig struct {
	Host              string `json:"host"`
	Port              string `json:"port"`
	Database          string `json:"database"`
	AdminUser         string `json:"admin_user"`
	AdminPassword     string `json:"-"`
	AdminSecretFile   string `json:"admin_secret_file,omitempty"`
	RuntimeUser       string `json:"runtime_user"`
	RuntimePassword   string `json:"-"`
	RuntimeSecretFile string `json:"runtime_secret_file,omitempty"`
	SSLMode           string `json:"sslmode"`
}

// DefaultMetadataConfig loads configuration from environment variables or defaults.
// It loads passwords from secret files if set, ensuring secrets are never hardcoded.
func DefaultMetadataConfig() (*MetadataConfig, error) {
	cfg := &MetadataConfig{
		Host:              os.Getenv("POSTGRES_HOST"),
		Port:              os.Getenv("POSTGRES_PORT"),
		Database:          os.Getenv("POSTGRES_DB"),
		AdminUser:         os.Getenv("POSTGRES_ADMIN_USER"),
		AdminSecretFile:   os.Getenv("POSTGRES_ADMIN_PASSWORD_FILE"),
		RuntimeUser:       os.Getenv("POSTGRES_RUNTIME_USER"),
		RuntimeSecretFile: os.Getenv("POSTGRES_RUNTIME_PASSWORD_FILE"),
		SSLMode:           os.Getenv("POSTGRES_SSLMODE"),
	}

	if cfg.Host == "" {
		cfg.Host = DefaultMetadataHost
	}
	if cfg.Port == "" {
		cfg.Port = DefaultMetadataPort
	}
	if cfg.Database == "" {
		cfg.Database = DefaultMetadataDB
	}
	if cfg.AdminUser == "" {
		if u := os.Getenv("POSTGRES_USER"); u != "" {
			cfg.AdminUser = u
		} else {
			cfg.AdminUser = DefaultAdminUser
		}
	}
	if cfg.RuntimeUser == "" {
		cfg.RuntimeUser = DefaultRuntimeUser
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = inheritedSSLMode()
	}

	// Password file precedence
	if cfg.AdminSecretFile == "" {
		if pf := os.Getenv("POSTGRES_PASSWORD_FILE"); pf != "" {
			cfg.AdminSecretFile = pf
		} else {
			cfg.AdminSecretFile = DefaultAdminSecretPath
		}
	}
	if cfg.RuntimeSecretFile == "" {
		cfg.RuntimeSecretFile = DefaultRuntimeSecretPath
	}

	// Read admin password
	if p, err := ReadSecretFromFile(cfg.AdminSecretFile); err == nil {
		cfg.AdminPassword = p
	} else if p := os.Getenv("POSTGRES_PASSWORD"); p != "" {
		cfg.AdminPassword = p
	}

	// Read runtime password
	if p, err := ReadSecretFromFile(cfg.RuntimeSecretFile); err == nil {
		cfg.RuntimePassword = p
	} else if cfg.AdminPassword != "" {
		// Fallback to admin password if dedicated runtime secret is not configured
		cfg.RuntimePassword = cfg.AdminPassword
	}

	return cfg, nil
}

// MetadataRuntimeDSNFromEnv resolves the least-privileged metadata DSN for a service that must not hold the
// administrator credential (the worker). An explicit POSTGRES_METADATA_DSN wins; otherwise the DSN is built from
// the same POSTGRES_HOST / POSTGRES_PORT / POSTGRES_DB / POSTGRES_RUNTIME_USER / POSTGRES_RUNTIME_PASSWORD_FILE
// settings the control plane uses, so a compose deployment keeps passwords in secret files instead of environment
// values. It returns "" when no PostgreSQL settings are present at all.
func MetadataRuntimeDSNFromEnv() string {
	if dsn := strings.TrimSpace(os.Getenv("POSTGRES_METADATA_DSN")); dsn != "" {
		return dsn
	}
	configured := false
	for _, key := range []string{"POSTGRES_HOST", "POSTGRES_PASSWORD_FILE", "POSTGRES_PASSWORD", "POSTGRES_RUNTIME_PASSWORD_FILE"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			configured = true
			break
		}
	}
	if !configured {
		return ""
	}
	cfg, err := DefaultMetadataConfig()
	if err != nil || cfg == nil {
		return ""
	}
	return cfg.RuntimeDSN()
}

// RuntimeDSN returns the connection string for normal application queries (DML only, non-superuser).
func (c *MetadataConfig) RuntimeDSN() string {
	user := c.RuntimeUser
	if user == "" {
		user = c.AdminUser
	}
	pass := c.RuntimePassword
	if pass == "" {
		pass = c.AdminPassword
	}
	return c.dsn(user, pass)
}

// AdminDSN returns the connection string for administrative/migration operations (DDL).
func (c *MetadataConfig) AdminDSN() string {
	return c.dsn(c.AdminUser, c.AdminPassword)
}

// inheritedSSLMode: if POSTGRES_SSLMODE is not given, the sslmode of the DSN used by the running service (POSTGRES_ADMIN_DSN, otherwise POSTGRES_METADATA_DSN)
// is taken; this way setup commands run in the same container (e.g. `setup backup-postgres`) connect with the same encryption as the service.
// Since verify-ca/verify-full depend on their own sslrootcert, it is taken as "require" (if a cluster CA exists, dsn() upgrades it to verify-ca again).
// If neither exists, the old default: disable.
func inheritedSSLMode() string {
	for _, k := range []string{"POSTGRES_ADMIN_DSN", "POSTGRES_METADATA_DSN"} {
		switch m := pgdsn.SSLMode(os.Getenv(k)); m {
		case "":
			continue
		case "verify-ca", "verify-full":
			return "require"
		default:
			return m
		}
	}
	return "disable"
}

// dsn produces today's URL format on a single server. In cluster mode POSTGRES_HOST can be several servers separated by commas
// (e.g. "pg-a,pg-b"; POSTGRES_PORT is a single value or a list in the same order): then the key=value format and target_session_attrs=read-write
// are used, the driver (lib/pq) tries them in order and connects only to the writable primary. So when the PostgreSQL primary moves to another node
// (automatic promotion), the application connects to the new primary without any configuration change.
// The result goes through pgdsn.Normalize: if cluster TLS is on (QUBESIGHT_PG_TLS_CA), sslmode=verify-ca + the cluster CA is used like the service;
// setup commands (including pg_dump/psql) do not get a "no encryption" error with a pg_hba that enforces hostssl.
func (c *MetadataConfig) dsn(user, pass string) string {
	return pgdsn.Normalize(c.rawDSN(user, pass))
}

func (c *MetadataConfig) rawDSN(user, pass string) string {
	hosts := splitList(c.Host)
	if len(hosts) <= 1 {
		return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=%s",
			url.QueryEscape(user),
			url.QueryEscape(pass),
			c.Host,
			c.Port,
			c.Database,
			c.SSLMode,
		)
	}
	ports := splitList(c.Port)
	if len(ports) != len(hosts) {
		p := DefaultMetadataPort
		if len(ports) > 0 {
			p = ports[0]
		}
		ports = make([]string, len(hosts))
		for i := range ports {
			ports[i] = p
		}
	}
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s target_session_attrs=read-write connect_timeout=5",
		kvQuote(strings.Join(hosts, ",")), kvQuote(strings.Join(ports, ",")), kvQuote(user), kvQuote(pass), kvQuote(c.Database), kvQuote(c.SSLMode))
}

// toolHostLookup: name resolution for the child process DSN (tests replace it). net.DefaultResolver queries all name
// servers if dnsfanout.Install is installed.
var toolHostLookup = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// AdminToolDSN is AdminDSN for libpq child processes such as pg_dump/psql: servers given as names are resolved to IPs with this process's resolver and
// added as hostaddr. Why: the container image is Alpine (musl); musl queries all name servers at once and accepts the first "no such name"
// answer. In a container attached to multiple networks on Podman CNI (or if an external name server is also listed) this means random failure
// ("split DNS"); Go processes are unaffected thanks to dnsfanout but child processes are affected. host is kept (sslmode=verify-full and
// messages use it). If a name cannot be resolved, the DSN is returned unchanged (libpq tries by itself).
func (c *MetadataConfig) AdminToolDSN(ctx context.Context) string {
	dsn := c.AdminDSN()
	hosts := splitList(c.Host)
	if len(hosts) == 0 {
		return dsn
	}
	addrs := make([]string, len(hosts))
	named := false
	for i, h := range hosts {
		if strings.HasPrefix(h, "/") {
			return dsn // unix socket: no name resolution
		}
		if ip := strings.Trim(h, "[]"); net.ParseIP(ip) != nil {
			addrs[i] = ip
			continue
		}
		named = true
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err := toolHostLookup(lctx, h)
		cancel()
		if err != nil || len(ips) == 0 {
			return dsn
		}
		addrs[i] = preferIPv4(ips)
	}
	if !named {
		return dsn
	}
	if len(hosts) == 1 {
		return dsn + "&hostaddr=" + url.QueryEscape(addrs[0])
	}
	return dsn + " hostaddr=" + kvQuote(strings.Join(addrs, ","))
}

func preferIPv4(ips []string) string {
	for _, ip := range ips {
		if p := net.ParseIP(ip); p != nil && p.To4() != nil {
			return ip
		}
	}
	return ips[0]
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// kvQuote wraps the value in single quotes for the libpq key=value format (\ and ' are escaped).
func kvQuote(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// MaskDSN replaces plaintext passwords in connection strings with "***" to prevent credential leakage in logs or diagnostics.
func MaskDSN(dsn string) string {
	if dsn == "" {
		return ""
	}
	// Mask URL style credentials: postgres://user:password@host... -> postgres://user:***@host...
	masked := dsnURIPassword.ReplaceAllString(dsn, "://${1}:***@")
	// Mask key-value style credentials: password=xyz -> password=***
	masked = dsnKVPassword.ReplaceAllString(masked, "password=***")
	return masked
}

// RotateRolePassword securely changes the password for a given database role and updates the secret file.
// It creates a backup journal file (.bak), writes without pre-truncating (preserving inode for Docker bind mounts),
// and automatically rolls back the database password and restores the file from the journal if any step fails.
func RotateRolePassword(ctx context.Context, adminDSN, roleName, newPassword, secretFilePath string) error {
	if !validRoleNameRegex.MatchString(roleName) {
		return fmt.Errorf("invalid role name: %q", roleName)
	}
	if len(newPassword) < 8 {
		return errors.New("new password is too short")
	}

	var oldPassword string
	var tmpPath string
	var bakPath string

	if secretFilePath != "" {
		targetDir := filepath.Dir(secretFilePath)
		if err := os.MkdirAll(targetDir, DefaultSecretDirPerm); err != nil {
			return fmt.Errorf("failed to create secret directory %s: %w", targetDir, err)
		}

		// Read existing secret to allow rollback if file write fails after DB ALTER ROLE
		if existing, err := os.ReadFile(secretFilePath); err == nil {
			oldPassword = strings.TrimSpace(string(existing))
			// Create journal backup file (.bak) before making any changes
			bakPath = secretFilePath + ".bak"
			if bakErr := os.WriteFile(bakPath, existing, DefaultSecretFilePerm); bakErr != nil {
				return fmt.Errorf("failed to create secret journal backup %s: %w", bakPath, bakErr)
			}
		}

		// Create temp file on the SAME filesystem as target to guarantee atomic operations
		tmpFile, err := os.CreateTemp(targetDir, ".rotate-*.tmp")
		if err != nil {
			if bakPath != "" {
				_ = os.Remove(bakPath)
			}
			return fmt.Errorf("failed to create temp file on secret filesystem %s: %w", targetDir, err)
		}
		tmpPath = tmpFile.Name()
		if _, err := tmpFile.WriteString(newPassword + "\n"); err != nil {
			tmpFile.Close()
			_ = os.Remove(tmpPath)
			if bakPath != "" {
				_ = os.Remove(bakPath)
			}
			return fmt.Errorf("failed to write new secret to temp file: %w", err)
		}
		if err := tmpFile.Sync(); err != nil {
			tmpFile.Close()
			_ = os.Remove(tmpPath)
			if bakPath != "" {
				_ = os.Remove(bakPath)
			}
			return fmt.Errorf("failed to sync temp file: %w", err)
		}
		tmpFile.Close()
		_ = os.Chmod(tmpPath, DefaultSecretFilePerm)
	}

	db, err := sql.Open("postgres", pgdsn.Normalize(adminDSN))
	if err != nil {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		if bakPath != "" {
			_ = os.Remove(bakPath)
		}
		return fmt.Errorf("failed to connect with admin credentials: %w", err)
	}
	defer db.Close()

	if err := db.PingContext(ctx); err != nil {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		if bakPath != "" {
			_ = os.Remove(bakPath)
		}
		return fmt.Errorf("database unreachable: %w", err)
	}

	// 1. Alter role password in PostgreSQL
	escapedPass := strings.ReplaceAll(newPassword, "'", "''")
	alterQuery := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", roleName, escapedPass)

	if _, err := db.ExecContext(ctx, alterQuery); err != nil {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		if bakPath != "" {
			_ = os.Remove(bakPath)
		}
		return fmt.Errorf("failed to alter role password in database: %w", err)
	}

	// 2. Update secret file
	if secretFilePath != "" {
		var writeErr error
		if _, statErr := os.Stat(secretFilePath); statErr == nil {
			// In Docker, bind-mounted files attach to an inode.
			// To preserve the existing inode for container mounts, overwrite existing files in-place
			// using O_RDWR (WITHOUT O_TRUNC!) so file content is never lost if write fails.
			f, oErr := os.OpenFile(secretFilePath, os.O_RDWR, DefaultSecretFilePerm)
			if oErr != nil {
				writeErr = oErr
			} else {
				payload := []byte(newPassword + "\n")
				if _, wErr := f.WriteAt(payload, 0); wErr != nil {
					writeErr = wErr
				} else if tErr := f.Truncate(int64(len(payload))); tErr != nil {
					writeErr = tErr
				} else if sErr := f.Sync(); sErr != nil {
					writeErr = sErr
				}
				if cErr := f.Close(); cErr != nil && writeErr == nil {
					writeErr = cErr
				}
			}
			_ = os.Remove(tmpPath)
		} else {
			writeErr = os.Rename(tmpPath, secretFilePath)
		}

		if writeErr != nil {
			// CRITICAL: File update failed after DB was altered.
			// Restore file content from journal backup
			if bakPath != "" {
				if bakData, rErr := os.ReadFile(bakPath); rErr == nil {
					_ = os.WriteFile(secretFilePath, bakData, DefaultSecretFilePerm)
				}
			}
			// Roll back database role password to oldPassword if available
			if oldPassword != "" {
				escapedOld := strings.ReplaceAll(oldPassword, "'", "''")
				rollbackQuery := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", roleName, escapedOld)
				if _, rbErr := db.ExecContext(ctx, rollbackQuery); rbErr != nil {
					return fmt.Errorf("CRITICAL: secret file write failed (%v) AND database password rollback failed (%v); role %s password is out of sync", writeErr, rbErr, roleName)
				}
				return fmt.Errorf("failed to write secret file %s (%v); database password was successfully rolled back to previous secret and secret file was restored from journal", secretFilePath, writeErr)
			}
			return fmt.Errorf("failed to write secret file %s (%v); database password was changed but secret file could not be updated", secretFilePath, writeErr)
		}

		// Rotation completed successfully: clean up backup journal
		if bakPath != "" {
			_ = os.Remove(bakPath)
		}
	}

	return nil
}

// BackupManifest represents the cryptographic and structural metadata for a metadata backup.
type BackupManifest struct {
	Timestamp      time.Time         `json:"timestamp"`
	Database       string            `json:"database"`
	DumpFile       string            `json:"dump_file"`
	SHA256Checksum string            `json:"sha256_checksum"`
	Version        string            `json:"version"`
	SecretFiles    map[string]string `json:"secret_files,omitempty"`
	RecoveryKeys   map[string]string `json:"recovery_keys,omitempty"`
	IncludesSchema bool              `json:"includes_schema"`
	IncludesData   bool              `json:"includes_data"`
	IncludesGrants bool              `json:"includes_grants"`
}

// writeSecretFilePreservingInode writes secret data to destPath with 0600 permissions,
// modifying existing files in-place to preserve their inode (essential for Docker bind-mounts).
func writeSecretFilePreservingInode(destPath string, payload []byte) error {
	targetDir := filepath.Dir(destPath)
	if err := os.MkdirAll(targetDir, DefaultSecretDirPerm); err != nil {
		return fmt.Errorf("failed to create secret directory %s: %w", targetDir, err)
	}

	if _, statErr := os.Stat(destPath); statErr == nil {
		f, oErr := os.OpenFile(destPath, os.O_RDWR, DefaultSecretFilePerm)
		if oErr != nil {
			return oErr
		}
		defer f.Close()

		if _, wErr := f.WriteAt(payload, 0); wErr != nil {
			return wErr
		}
		if tErr := f.Truncate(int64(len(payload))); tErr != nil {
			return tErr
		}
		if sErr := f.Sync(); sErr != nil {
			return sErr
		}
		return nil
	}

	return os.WriteFile(destPath, payload, DefaultSecretFilePerm)
}

// ComputeFileSHA256 computes the hexadecimal SHA-256 hash of a file.
func ComputeFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, 32*1024)
	for {
		n, rErr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if rErr != nil {
			break
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// BackupMetadata creates a complete, consistent dump of the PostgreSQL metadata database
// (schema, tables, sequences, constraints, data, and role privileges), computes SHA-256 checksums,
// backs up recovery secrets securely (0600 permissions), and writes a tamper-evident BackupManifest.
func BackupMetadata(ctx context.Context, cfg *MetadataConfig, targetDir, version string) (*BackupManifest, error) {
	if cfg == nil {
		return nil, errors.New("nil metadata config")
	}
	if targetDir == "" {
		targetDir = "./backups"
	}
	if err := os.MkdirAll(targetDir, DefaultSecretDirPerm); err != nil {
		return nil, fmt.Errorf("failed to create backup dir: %w", err)
	}

	pgDumpPath, err := findPgDump()
	if err != nil {
		return nil, fmt.Errorf("backup failed: %w", err)
	}

	timestamp := time.Now().UTC()
	dumpFileName := fmt.Sprintf("metadata_backup_%s_%d.sql", cfg.Database, timestamp.Unix())
	dumpFilePath := filepath.Join(targetDir, dumpFileName)

	// Dump full schema, data, sequences, constraints, and privileges
	cmd := exec.CommandContext(ctx, pgDumpPath,
		"--dbname="+cfg.AdminToolDSN(ctx),
		"--clean",
		"--if-exists",
		"--no-owner",
		"-f", dumpFilePath,
	)
	if out, cmdErr := cmd.CombinedOutput(); cmdErr != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("backup failed: pg_dump failed (%v: %s)", cmdErr, strings.TrimSpace(string(out)))
	}

	// Prepend schema reset block to ensure any objects created after backup are cleanly removed on restore
	schemaResetBlock := `
-- Qubesight Schema Clean Invariant
DROP SCHEMA IF EXISTS public CASCADE;
CREATE SCHEMA public;
GRANT ALL ON SCHEMA public TO qubesight_admin;
GRANT USAGE ON SCHEMA public TO qubesight_app;
`

	// Append explicit role grant block to guarantee role privilege separation on restore
	grantBlock := `
-- Explicit Qubesight Role Permissions Contract
GRANT ALL ON SCHEMA public TO qubesight_admin;
GRANT USAGE ON SCHEMA public TO qubesight_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO qubesight_app;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;
`
	dumpData, err := os.ReadFile(dumpFilePath)
	if err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to read dump file: %w", err)
	}

	// PostgreSQL 16 does not support transaction_timeout (added in PG 17).
	// Newer pg_dump client tools emit "SET transaction_timeout = ...;".
	// Comment it out to maintain cross-version compatibility on PG 16 servers.
	cleanedDump := strings.ReplaceAll(string(dumpData), "SET transaction_timeout", "-- SET transaction_timeout")
	finalDump := schemaResetBlock + "\n" + cleanedDump + "\n" + grantBlock

	if err := os.WriteFile(dumpFilePath, []byte(finalDump), DefaultSecretFilePerm); err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to finalize dump file: %w", err)
	}

	checksum, err := ComputeFileSHA256(dumpFilePath)
	if err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to compute backup checksum: %w", err)
	}

	if version == "" {
		version = "1.0.0"
	}

	manifest := &BackupManifest{
		Timestamp:      timestamp,
		Database:       cfg.Database,
		DumpFile:       dumpFileName,
		SHA256Checksum: checksum,
		Version:        version,
		SecretFiles:    make(map[string]string),
		RecoveryKeys:   make(map[string]string),
		IncludesSchema: true,
		IncludesData:   true,
		IncludesGrants: true,
	}

	// Backup secret/key files required for recovery (protected with 0600 file / 0700 dir perms)
	backupSecretsDir := filepath.Join(targetDir, "secrets")
	if err := os.MkdirAll(backupSecretsDir, DefaultSecretDirPerm); err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to create backup secrets directory: %w", err)
	}

	secretSources := []string{}
	if cfg.AdminSecretFile != "" {
		secretSources = append(secretSources, cfg.AdminSecretFile)
	}
	if cfg.RuntimeSecretFile != "" && cfg.RuntimeSecretFile != cfg.AdminSecretFile {
		secretSources = append(secretSources, cfg.RuntimeSecretFile)
	}

	// Discover any additional recovery/key files in the secrets directory
	if cfg.AdminSecretFile != "" {
		secretsDir := filepath.Dir(cfg.AdminSecretFile)
		if entries, err := os.ReadDir(secretsDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !strings.HasSuffix(e.Name(), ".tmp") && !strings.HasSuffix(e.Name(), ".bak") {
					p := filepath.Join(secretsDir, e.Name())
					found := false
					for _, s := range secretSources {
						if s == p {
							found = true
							break
						}
					}
					if !found {
						secretSources = append(secretSources, p)
					}
				}
			}
		}
	}

	if len(secretSources) == 0 {
		_ = os.Remove(dumpFilePath)
		return nil, errors.New("backup contract violation: no secret or recovery key files configured for backup")
	}

	for _, sf := range secretSources {
		data, readErr := os.ReadFile(sf)
		if readErr != nil {
			_ = os.Remove(dumpFilePath)
			return nil, fmt.Errorf("backup contract violation: required secret file %s cannot be read: %w", sf, readErr)
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			_ = os.Remove(dumpFilePath)
			return nil, fmt.Errorf("backup contract violation: required secret file %s is empty", sf)
		}
		baseName := filepath.Base(sf)
		targetSecPath := filepath.Join(backupSecretsDir, baseName)
		if err := os.WriteFile(targetSecPath, data, DefaultSecretFilePerm); err != nil {
			_ = os.Remove(dumpFilePath)
			return nil, fmt.Errorf("failed to write secret file %s to backup: %w", targetSecPath, err)
		}
		h := sha256.Sum256(data)
		hashStr := hex.EncodeToString(h[:])
		relKey := filepath.Join("secrets", baseName)

		lowerName := strings.ToLower(baseName)
		isRecoveryKey := strings.Contains(lowerName, "recovery") ||
			strings.Contains(lowerName, "jwt") ||
			strings.Contains(lowerName, "encryption") ||
			strings.HasSuffix(lowerName, ".key")

		if isRecoveryKey {
			manifest.RecoveryKeys[relKey] = hashStr
		} else {
			manifest.SecretFiles[relKey] = hashStr
		}
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to marshal backup manifest: %w", err)
	}

	manifestPath := filepath.Join(targetDir, "qubesight_metadata_manifest.json")
	if err := os.WriteFile(manifestPath, manifestBytes, DefaultSecretFilePerm); err != nil {
		_ = os.Remove(dumpFilePath)
		return nil, fmt.Errorf("failed to write backup manifest: %w", err)
	}

	return manifest, nil
}

// RestoreOptions configures specific restore behavior.
type RestoreOptions struct {
	SkipAppWriteGrant bool // If true, application write privileges are not granted, preserving maintenance lock.
}

// RestoreMetadata restores the metadata database from a dump file specified in manifestPath,
// validating SHA-256 checksums against tampering before restoration.
// It executes restore inside an atomic single transaction to prevent partial target DB modifications.
func RestoreMetadata(ctx context.Context, cfg *MetadataConfig, manifestPath string) error {
	return RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{})
}

// RestoreMetadataWithOptions restores the metadata database with custom options,
// supporting consistent DB password synchronization, separate recovery key handling,
// and staged writes with compensating rollback if secret file write fails.
func RestoreMetadataWithOptions(ctx context.Context, cfg *MetadataConfig, manifestPath string, opts RestoreOptions) error {
	if cfg == nil {
		return errors.New("nil metadata config")
	}
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("failed to read backup manifest: %w", err)
	}

	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("invalid backup manifest JSON: %w", err)
	}

	baseDir := filepath.Dir(manifestPath)
	dumpFilePath := filepath.Join(baseDir, manifest.DumpFile)
	if _, err := os.Stat(dumpFilePath); err != nil {
		return fmt.Errorf("backup dump file not found: %s", dumpFilePath)
	}

	computedChecksum, err := ComputeFileSHA256(dumpFilePath)
	if err != nil {
		return fmt.Errorf("failed to compute dump file checksum: %w", err)
	}

	if computedChecksum != manifest.SHA256Checksum {
		return fmt.Errorf("checksum verification failed (tampered or corrupted backup): manifest=%s, actual=%s",
			manifest.SHA256Checksum, computedChecksum)
	}

	// 1. Verify checksums of DB secret files and recovery keys separately
	for relPath, expectedHash := range manifest.SecretFiles {
		secPath := filepath.Join(baseDir, relPath)
		secHash, hErr := ComputeFileSHA256(secPath)
		if hErr != nil {
			return fmt.Errorf("checksum verification failed: backup secret file missing or unreadable (%s): %w", relPath, hErr)
		}
		if secHash != expectedHash {
			return fmt.Errorf("checksum verification failed (tampered secret file %s): manifest=%s, actual=%s",
				relPath, expectedHash, secHash)
		}
	}

	for relPath, expectedHash := range manifest.RecoveryKeys {
		keyPath := filepath.Join(baseDir, relPath)
		keyHash, hErr := ComputeFileSHA256(keyPath)
		if hErr != nil {
			return fmt.Errorf("checksum verification failed: backup recovery key file missing or unreadable (%s): %w", relPath, hErr)
		}
		if keyHash != expectedHash {
			return fmt.Errorf("checksum verification failed (tampered recovery key file %s): manifest=%s, actual=%s",
				relPath, expectedHash, keyHash)
		}
	}

	// 2. Resolve destination secret file paths and read content
	type secretToRestore struct {
		destPath string
		data     []byte
	}
	var secretsToApply []secretToRestore
	var restoredAdminPass string
	var restoredAppPass string

	// Explicit, deterministic mapping for DB credentials from manifest.SecretFiles ONLY
	adminSecretBase := ""
	if cfg.AdminSecretFile != "" {
		adminSecretBase = filepath.Base(cfg.AdminSecretFile)
	}
	runtimeSecretBase := ""
	if cfg.RuntimeSecretFile != "" {
		runtimeSecretBase = filepath.Base(cfg.RuntimeSecretFile)
	}

	for relPath := range manifest.SecretFiles {
		srcSec := filepath.Join(baseDir, relPath)
		secData, readErr := os.ReadFile(srcSec)
		if readErr != nil {
			return fmt.Errorf("failed to read restored secret file %s: %w", srcSec, readErr)
		}
		baseName := filepath.Base(relPath)
		var destPath string

		// Deterministic mapping to database role credentials
		if (adminSecretBase != "" && baseName == adminSecretBase) || baseName == "metadata_db_admin_password.txt" || baseName == "metadata_db_admin_password" || baseName == "postgres_admin_password" {
			if cfg.AdminSecretFile != "" {
				destPath = cfg.AdminSecretFile
			} else {
				destPath = filepath.Join(baseDir, "restored_secrets", baseName)
			}
			restoredAdminPass = strings.TrimSpace(string(secData))
		} else if (runtimeSecretBase != "" && baseName == runtimeSecretBase) || baseName == "metadata_db_app_password.txt" || baseName == "metadata_db_app_password" || baseName == "postgres_app_password" {
			if cfg.RuntimeSecretFile != "" {
				destPath = cfg.RuntimeSecretFile
			} else {
				destPath = filepath.Join(baseDir, "restored_secrets", baseName)
			}
			restoredAppPass = strings.TrimSpace(string(secData))
		} else {
			if cfg.AdminSecretFile != "" {
				destPath = filepath.Join(filepath.Dir(cfg.AdminSecretFile), baseName)
			} else if cfg.RuntimeSecretFile != "" {
				destPath = filepath.Join(filepath.Dir(cfg.RuntimeSecretFile), baseName)
			}
		}

		if destPath != "" {
			secretsToApply = append(secretsToApply, secretToRestore{
				destPath: destPath,
				data:     secData,
			})
		}
	}

	// Non-database recovery keys (e.g. JWT signing keys, SSH keys, disk encryption keys)
	// are restored to their filesystem locations, but NEVER interpreted as database role passwords.
	for relPath := range manifest.RecoveryKeys {
		srcKey := filepath.Join(baseDir, relPath)
		keyData, readErr := os.ReadFile(srcKey)
		if readErr != nil {
			return fmt.Errorf("failed to read restored recovery key file %s: %w", srcKey, readErr)
		}
		baseName := filepath.Base(relPath)
		var destPath string
		if cfg.AdminSecretFile != "" {
			destPath = filepath.Join(filepath.Dir(cfg.AdminSecretFile), baseName)
		} else if cfg.RuntimeSecretFile != "" {
			destPath = filepath.Join(filepath.Dir(cfg.RuntimeSecretFile), baseName)
		}
		if destPath != "" {
			secretsToApply = append(secretsToApply, secretToRestore{
				destPath: destPath,
				data:     keyData,
			})
		}
	}

	// 3. Stage 1: Snapshot existing files to memory and test-write to .tmp files BEFORE touching database
	existingSnapshots := make(map[string][]byte)
	var stagedTmpFiles []string
	defer func() {
		for _, tmp := range stagedTmpFiles {
			_ = os.Remove(tmp)
		}
	}()

	for _, s := range secretsToApply {
		if existing, err := os.ReadFile(s.destPath); err == nil {
			existingSnapshots[s.destPath] = existing
		}
		dir := filepath.Dir(s.destPath)
		if err := os.MkdirAll(dir, DefaultSecretDirPerm); err != nil {
			return fmt.Errorf("failed to prepare directory %s for secret staging: %w", dir, err)
		}
		tmpFile, err := os.CreateTemp(dir, ".restore-*.tmp")
		if err != nil {
			return fmt.Errorf("secret staging failed (cannot create temp file in %s): %w", dir, err)
		}
		tmpName := tmpFile.Name()
		stagedTmpFiles = append(stagedTmpFiles, tmpName)
		if _, err := tmpFile.Write(s.data); err != nil {
			tmpFile.Close()
			return fmt.Errorf("secret staging failed (cannot write temp file %s): %w", tmpName, err)
		}
		if err := tmpFile.Sync(); err != nil {
			tmpFile.Close()
			return fmt.Errorf("secret staging failed (cannot sync temp file %s): %w", tmpName, err)
		}
		tmpFile.Close()
	}

	// 4. Strict psql requirement (fail-closed, no fallback)
	psqlPath, psqlErr := findPsql()
	if psqlErr != nil {
		return fmt.Errorf("postgresql client tool 'psql' is required for atomic restore but was not found: %w", psqlErr)
	}

	// Prepare restore script: if SkipAppWriteGrant is true, enforce write blocking BEFORE transaction commit
	psqlRestoreFile := dumpFilePath
	if opts.SkipAppWriteGrant {
		// Do NOT filter or delete any lines from the dump file. Modifying lines could corrupt table data
		// (e.g. COPY blocks containing SQL statements or queries mentioning GRANT or UPDATE).
		// Instead, append the REVOKE block to the end of the script before commit.
		// In psql --single-transaction, statements are executed sequentially within a single transaction:
		// any GRANTs in the dump are superseded by the end-of-transaction REVOKE, guaranteeing that
		// at the moment of commit, qubesight_app has zero write privileges.
		dumpBytes, err := os.ReadFile(dumpFilePath)
		if err != nil {
			return fmt.Errorf("failed to read dump file for maintenance preparation: %w", err)
		}
		appendLockSQL := "\n\n-- Pre-commit maintenance write lock: enforced within the restore transaction before commit\n" +
			"REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON ALL TABLES IN SCHEMA public FROM qubesight_app;\n" +
			"ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLES FROM qubesight_app;\n" +
			"GRANT ALL ON SCHEMA public TO qubesight_admin;\n" +
			"GRANT USAGE ON SCHEMA public TO qubesight_app;\n" +
			"GRANT SELECT ON ALL TABLES IN SCHEMA public TO qubesight_app;\n" +
			"GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;\n"

		tmpRestore, err := os.CreateTemp("", "qubesight_maint_restore_*.sql")
		if err != nil {
			return fmt.Errorf("failed to create temporary maintenance restore script: %w", err)
		}
		defer os.Remove(tmpRestore.Name())
		if _, err := tmpRestore.Write(dumpBytes); err != nil {
			tmpRestore.Close()
			return fmt.Errorf("failed to write original dump data to maintenance restore script: %w", err)
		}
		if _, err := tmpRestore.WriteString(appendLockSQL); err != nil {
			tmpRestore.Close()
			return fmt.Errorf("failed to append maintenance lock DDL to restore script: %w", err)
		}
		tmpRestore.Close()
		psqlRestoreFile = tmpRestore.Name()
	}

	// Enforce single-transaction: rolls back entirely on error, preventing partial changes
	cmd := exec.CommandContext(ctx, psqlPath,
		"--dbname="+cfg.AdminToolDSN(ctx),
		"-v", "ON_ERROR_STOP=1",
		"--single-transaction",
		"-f", psqlRestoreFile,
	)
	if out, cmdErr := cmd.CombinedOutput(); cmdErr != nil {
		return fmt.Errorf("psql restore failed: %v, output: %s", cmdErr, strings.TrimSpace(string(out)))
	}

	// 5. Synchronize PostgreSQL role passwords with restored secrets
	adminDB, dbErr := sql.Open("postgres", cfg.AdminDSN())
	if dbErr != nil {
		return fmt.Errorf("failed to connect with admin credentials for role synchronization: %w", dbErr)
	}
	defer adminDB.Close()

	if err := adminDB.PingContext(ctx); err != nil {
		return fmt.Errorf("admin db unreachable for role synchronization: %w", err)
	}

	oldAdminPass := cfg.AdminPassword
	oldAppPass := cfg.RuntimePassword

	var roleSyncQueries []string
	if restoredAppPass != "" && cfg.RuntimeUser != "" {
		escapedApp := strings.ReplaceAll(restoredAppPass, "'", "''")
		roleSyncQueries = append(roleSyncQueries, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.RuntimeUser, escapedApp))
	}
	if restoredAdminPass != "" && cfg.AdminUser != "" {
		escapedAdmin := strings.ReplaceAll(restoredAdminPass, "'", "''")
		roleSyncQueries = append(roleSyncQueries, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.AdminUser, escapedAdmin))
	}

	if len(roleSyncQueries) > 0 {
		combinedQuery := strings.Join(roleSyncQueries, " ")
		if _, err := adminDB.ExecContext(ctx, combinedQuery); err != nil {
			// Rollback any partial role update back to old credentials and verify
			var rollErrs []string
			if oldAppPass != "" && cfg.RuntimeUser != "" {
				escapedOldApp := strings.ReplaceAll(oldAppPass, "'", "''")
				if _, rErr := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.RuntimeUser, escapedOldApp)); rErr != nil {
					rollErrs = append(rollErrs, fmt.Sprintf("app role compensation error: %v", rErr))
				}
			}
			if oldAdminPass != "" && cfg.AdminUser != "" {
				escapedOldAdmin := strings.ReplaceAll(oldAdminPass, "'", "''")
				if _, rErr := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.AdminUser, escapedOldAdmin)); rErr != nil {
					rollErrs = append(rollErrs, fmt.Sprintf("admin role compensation error: %v", rErr))
				}
			}
			if len(rollErrs) > 0 {
				return fmt.Errorf("role password synchronization failed (%v) AND compensating rollback failed: %s; role passwords and secrets are desynchronized", err, strings.Join(rollErrs, "; "))
			}
			return fmt.Errorf("failed to synchronize role passwords: %w", err)
		}
		if restoredAppPass != "" {
			cfg.RuntimePassword = restoredAppPass
		}
		if restoredAdminPass != "" {
			cfg.AdminPassword = restoredAdminPass
		}
	}

	// 6. Commit secret files to destination paths (preserving inodes)
	var writeErr error
	for _, s := range secretsToApply {
		if err := writeSecretFilePreservingInode(s.destPath, s.data); err != nil {
			writeErr = err
			break
		}
	}

	if writeErr != nil {
		// Compensating rollback: role passwords and secret files must stay consistent!
		var compErrs []string
		if oldAppPass != "" && cfg.RuntimeUser != "" {
			escapedOldApp := strings.ReplaceAll(oldAppPass, "'", "''")
			if _, rErr := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.RuntimeUser, escapedOldApp)); rErr != nil {
				compErrs = append(compErrs, fmt.Sprintf("failed to revert %s: %v", cfg.RuntimeUser, rErr))
			} else {
				cfg.RuntimePassword = oldAppPass
			}
		}
		if oldAdminPass != "" && cfg.AdminUser != "" {
			escapedOldAdmin := strings.ReplaceAll(oldAdminPass, "'", "''")
			if _, rErr := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.AdminUser, escapedOldAdmin)); rErr != nil {
				compErrs = append(compErrs, fmt.Sprintf("failed to revert %s: %v", cfg.AdminUser, rErr))
			} else {
				cfg.AdminPassword = oldAdminPass
			}
		}

		// Restore any written files back from snapshots, joining all snapshot restore errors
		for dest, snap := range existingSnapshots {
			if snapErr := writeSecretFilePreservingInode(dest, snap); snapErr != nil {
				compErrs = append(compErrs, fmt.Sprintf("failed to restore file snapshot for %s: %v", dest, snapErr))
			}
		}

		// Read actual passwords currently present on disk to verify true disk-to-db consistency
		diskAdminPass := oldAdminPass
		if cfg.AdminSecretFile != "" {
			if data, rErr := os.ReadFile(cfg.AdminSecretFile); rErr == nil {
				diskAdminPass = strings.TrimSpace(string(data))
			} else {
				compErrs = append(compErrs, fmt.Sprintf("failed to read admin secret file %s after rollback: %v", cfg.AdminSecretFile, rErr))
			}
		}
		diskAppPass := oldAppPass
		if cfg.RuntimeSecretFile != "" {
			if data, rErr := os.ReadFile(cfg.RuntimeSecretFile); rErr == nil {
				diskAppPass = strings.TrimSpace(string(data))
			} else {
				compErrs = append(compErrs, fmt.Sprintf("failed to read runtime secret file %s after rollback: %v", cfg.RuntimeSecretFile, rErr))
			}
		}

		// Strictly verify compensation by testing connections with disk-read credentials for BOTH admin and app roles
		if diskAdminPass != "" && cfg.AdminUser != "" {
			verifyAdminCfg := *cfg
			verifyAdminCfg.AdminPassword = diskAdminPass
			if testAdminDB, tErr := sql.Open("postgres", verifyAdminCfg.AdminDSN()); tErr == nil {
				if pErr := testAdminDB.PingContext(ctx); pErr != nil {
					compErrs = append(compErrs, fmt.Sprintf("admin connection verification failed with disk password: %v", pErr))
				}
				testAdminDB.Close()
			} else {
				compErrs = append(compErrs, fmt.Sprintf("failed to open admin db for rollback verification: %v", tErr))
			}
		}

		if diskAppPass != "" && cfg.RuntimeUser != "" {
			verifyAppCfg := *cfg
			verifyAppCfg.RuntimePassword = diskAppPass
			if testAppDB, tErr := sql.Open("postgres", verifyAppCfg.RuntimeDSN()); tErr == nil {
				if pErr := testAppDB.PingContext(ctx); pErr != nil {
					compErrs = append(compErrs, fmt.Sprintf("app connection verification failed with disk password: %v", pErr))
				}
				testAppDB.Close()
			} else {
				compErrs = append(compErrs, fmt.Sprintf("failed to open app db for rollback verification: %v", tErr))
			}
		}

		if len(compErrs) > 0 {
			return fmt.Errorf("FATAL: secret file write failed (%v) AND compensating rollback failed: %s; role passwords and disk secrets are desynchronized", writeErr, strings.Join(compErrs, "; "))
		}

		return fmt.Errorf("secret file write failed (%v); successfully rolled back database role passwords to previous credentials and verified consistency", writeErr)
	}

	// 7. Role Privileges Contract
	if !opts.SkipAppWriteGrant {
		if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
			return fmt.Errorf("failed to grant application privileges: %w", err)
		}
	} else {
		// Strictly verify that qubesight_app has ZERO write privileges on any table
		var writeCount int
		qErr := adminDB.QueryRowContext(ctx, `
			SELECT count(*) FROM information_schema.role_table_grants
			WHERE grantee = 'qubesight_app' AND privilege_type IN ('INSERT', 'UPDATE', 'DELETE', 'TRUNCATE');
		`).Scan(&writeCount)
		if qErr != nil {
			return fmt.Errorf("failed to verify application write lock: %w", qErr)
		}
		if writeCount > 0 {
			return fmt.Errorf("security violation: qubesight_app retains %d write privilege grants despite maintenance lock", writeCount)
		}
	}

	return nil
}

// parseMigrationFilename extracts integer version and descriptive name from a migration filename.
// Example: "001_initial_metadata.sql" -> version 1, name "initial_metadata".
func parseMigrationFilename(filename string) (int, string, error) {
	if !strings.HasSuffix(filename, ".sql") {
		return 0, "", fmt.Errorf("migration file %s does not end in .sql", filename)
	}
	clean := strings.TrimSuffix(filename, ".sql")
	parts := strings.SplitN(clean, "_", 2)
	if len(parts) < 2 {
		return 0, "", fmt.Errorf("migration file %s must have format <version>_<name>.sql", filename)
	}
	ver, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, "", fmt.Errorf("invalid version number in %s: %w", filename, err)
	}
	return ver, parts[1], nil
}

type migrationFileStep struct {
	version  int
	name     string
	filename string
}

type tableBaseline struct {
	Columns     []string
	Constraints []string
	RowCount    int64
	DataHash    string
}

type baselineState struct {
	AppliedMigrations map[int]string
	Tables            map[string]tableBaseline
	Sequences         map[string]int64
}

// captureBaselineState queries the database to record schema_migrations, all tables, columns,
// constraints, row counts, data hashes, and sequences for strict rollback verification.
func captureBaselineState(ctx context.Context, db *sql.DB) (*baselineState, error) {
	bs := &baselineState{
		AppliedMigrations: make(map[int]string),
		Tables:            make(map[string]tableBaseline),
		Sequences:         make(map[string]int64),
	}

	// 1. Applied migrations
	rows, err := db.QueryContext(ctx, "SELECT version, name FROM schema_migrations ORDER BY version ASC")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var v int
			var n string
			if err := rows.Scan(&v, &n); err == nil {
				bs.AppliedMigrations[v] = n
			}
		}
	}

	// 2. Tables in public schema
	tRows, err := db.QueryContext(ctx, `
		SELECT table_name
		FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE'
		ORDER BY table_name ASC;
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to query baseline tables: %w", err)
	}
	defer tRows.Close()

	var tableNames []string
	for tRows.Next() {
		var t string
		if err := tRows.Scan(&t); err == nil && t != "schema_migrations" {
			tableNames = append(tableNames, t)
		}
	}

	for _, tbl := range tableNames {
		tblInfo := tableBaseline{}

		// Columns
		colRows, err := db.QueryContext(ctx, `
			SELECT column_name, data_type, is_nullable
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1
			ORDER BY ordinal_position ASC;
		`, tbl)
		if err == nil {
			for colRows.Next() {
				var cn, dt, in string
				if err := colRows.Scan(&cn, &dt, &in); err == nil {
					tblInfo.Columns = append(tblInfo.Columns, fmt.Sprintf("%s:%s:%s", cn, dt, in))
				}
			}
			colRows.Close()
		}

		// Constraints
		conRows, err := db.QueryContext(ctx, `
			SELECT constraint_name, constraint_type
			FROM information_schema.table_constraints
			WHERE table_schema = 'public' AND table_name = $1
			ORDER BY constraint_name ASC;
		`, tbl)
		if err == nil {
			syntheticNotNull := regexp.MustCompile(`^\d+_\d+.*_not_null$`)
			for conRows.Next() {
				var cn, ct string
				if err := conRows.Scan(&cn, &ct); err == nil {
					if syntheticNotNull.MatchString(cn) {
						// Skip synthetic OID-dependent NOT NULL check constraint names;
						// nullability is already strictly verified via column definitions.
						continue
					}
					tblInfo.Constraints = append(tblInfo.Constraints, fmt.Sprintf("%s:%s", cn, ct))
				}
			}
			conRows.Close()
		}

		// Row count
		_ = db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM public.%s", pq.QuoteIdentifier(tbl))).Scan(&tblInfo.RowCount)

		// Data hash: deterministic MD5 of all rows
		hashQuery := fmt.Sprintf("SELECT COALESCE(md5(string_agg(t::text, ',' ORDER BY t::text)), 'empty') FROM (SELECT * FROM public.%s) t", pq.QuoteIdentifier(tbl))
		_ = db.QueryRowContext(ctx, hashQuery).Scan(&tblInfo.DataHash)

		bs.Tables[tbl] = tblInfo
	}

	// 3. Sequences
	sRows, err := db.QueryContext(ctx, `
		SELECT sequence_name
		FROM information_schema.sequences
		WHERE sequence_schema = 'public'
		ORDER BY sequence_name ASC;
	`)
	if err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var s string
			if err := sRows.Scan(&s); err == nil {
				var lastVal int64
				_ = db.QueryRowContext(ctx, fmt.Sprintf("SELECT last_value FROM public.%s", pq.QuoteIdentifier(s))).Scan(&lastVal)
				bs.Sequences[s] = lastVal
			}
		}
	}

	return bs, nil
}

// verifyRollbackState queries schema_migrations, tables, columns, constraints, data hashes,
// and sequences to strictly verify that database state matches pre-upgrade baseline exactly.
func verifyRollbackState(ctx context.Context, db *sql.DB, base *baselineState) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("database unreachable during rollback verification: %w", err)
	}

	current, err := captureBaselineState(ctx, db)
	if err != nil {
		return fmt.Errorf("failed to capture current state during rollback verification: %w", err)
	}

	// 1. Verify schema_migrations
	for v, n := range current.AppliedMigrations {
		baseName, exists := base.AppliedMigrations[v]
		if !exists {
			return fmt.Errorf("rollback verification failed: unapplied migration %d (%s) remains in schema_migrations", v, n)
		}
		if baseName != n {
			return fmt.Errorf("rollback verification failed: migration %d has mismatched name %q (expected %q)", v, n, baseName)
		}
	}
	for v, n := range base.AppliedMigrations {
		if _, exists := current.AppliedMigrations[v]; !exists {
			return fmt.Errorf("rollback verification failed: baseline migration %d (%s) missing from schema_migrations", v, n)
		}
	}

	// 2. Verify table list
	for t := range current.Tables {
		if _, exists := base.Tables[t]; !exists {
			return fmt.Errorf("rollback verification failed: extra table %s left after rollback", t)
		}
	}
	for t := range base.Tables {
		if _, exists := current.Tables[t]; !exists {
			return fmt.Errorf("rollback verification failed: baseline table %s missing after rollback", t)
		}
	}

	// 3. Verify columns, constraints, row count, and data hash for each table
	for t, baseTbl := range base.Tables {
		currTbl := current.Tables[t]

		// Columns
		if len(currTbl.Columns) != len(baseTbl.Columns) {
			return fmt.Errorf("rollback verification failed: table %s column count mismatch (expected %d, got %d)", t, len(baseTbl.Columns), len(currTbl.Columns))
		}
		for i := range baseTbl.Columns {
			if currTbl.Columns[i] != baseTbl.Columns[i] {
				return fmt.Errorf("rollback verification failed: table %s column mismatch (%s vs %s)", t, currTbl.Columns[i], baseTbl.Columns[i])
			}
		}

		// Constraints
		if len(currTbl.Constraints) != len(baseTbl.Constraints) {
			return fmt.Errorf("rollback verification failed: table %s constraint count mismatch (expected %d, got %d)", t, len(baseTbl.Constraints), len(currTbl.Constraints))
		}
		for i := range baseTbl.Constraints {
			if currTbl.Constraints[i] != baseTbl.Constraints[i] {
				return fmt.Errorf("rollback verification failed: table %s constraint mismatch (%s vs %s)", t, currTbl.Constraints[i], baseTbl.Constraints[i])
			}
		}

		// Row count
		if currTbl.RowCount != baseTbl.RowCount {
			return fmt.Errorf("rollback verification failed: table %s row count mismatch (expected %d, got %d)", t, baseTbl.RowCount, currTbl.RowCount)
		}

		// Data hash
		if currTbl.DataHash != baseTbl.DataHash {
			return fmt.Errorf("rollback verification failed: table %s data hash mismatch (data modified after rollback)", t)
		}
	}

	// 4. Verify sequences
	for s, baseVal := range base.Sequences {
		currVal, exists := current.Sequences[s]
		if !exists {
			return fmt.Errorf("rollback verification failed: baseline sequence %s missing after rollback", s)
		}
		if currVal != baseVal {
			return fmt.Errorf("rollback verification failed: sequence %s last_value mismatch (expected %d, got %d)", s, baseVal, currVal)
		}
	}
	for s := range current.Sequences {
		if _, exists := base.Sequences[s]; !exists {
			return fmt.Errorf("rollback verification failed: extra sequence %s left after rollback", s)
		}
	}

	return nil
}

// RestoreApplicationPrivileges restores write and sequence permissions to qubesight_app,
// lifting maintenance write lock.
func RestoreApplicationPrivileges(ctx context.Context, adminDSN string) error {
	db, err := sql.Open("postgres", pgdsn.Normalize(adminDSN))
	if err != nil {
		return fmt.Errorf("failed to connect for privilege restoration: %w", err)
	}
	defer db.Close()

	stmts := []string{
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO qubesight_app;",
		"GRANT USAGE ON SCHEMA public TO qubesight_app;",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO qubesight_app;",
		"GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;",
	}
	var errs []string
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", stmt, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("privilege restoration encountered errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

// DBQueryExecutor executes SQL queries within a context (satisfied by *sql.Conn, *sql.DB, *sql.Tx, etc.).
type DBQueryExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// RevokeApplicationWritePrivileges establishes maintenance write lock by revoking DML from qubesight_app.
func RevokeApplicationWritePrivileges(ctx context.Context, conn DBQueryExecutor) error {
	if _, err := conn.ExecContext(ctx, "REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON ALL TABLES IN SCHEMA public FROM qubesight_app;"); err != nil {
		return fmt.Errorf("failed to revoke application table write permissions: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLES FROM qubesight_app;"); err != nil {
		return fmt.Errorf("failed to revoke application default write privileges: %w", err)
	}
	return nil
}

// UpgradeMetadata applies incremental PostgreSQL schema migrations, ensuring a pre-upgrade
// backup is created beforehand, protecting against concurrent upgrades and writes via dedicated
// advisory lock and maintenance window privilege revocation, and strictly verifying that database
// state (tables, data, constraints, sequences, migrations) is fully restored if any migration fails.
func UpgradeMetadata(ctx context.Context, cfg *MetadataConfig, migrationsDir string) (newlyApplied []string, finalErr error) {
	if cfg == nil {
		return nil, errors.New("nil metadata config")
	}

	db, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	defer db.Close()

	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("database unreachable for upgrade: %w", err)
	}

	// 0. Hold advisory lock on a DEDICATED connection to prevent lock loss across pool queries
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to allocate dedicated connection for upgrade: %w", err)
	}
	defer conn.Close()

	var lockAcquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", UpgradeAdvisoryLockKey).Scan(&lockAcquired); err != nil {
		return nil, fmt.Errorf("failed to test upgrade advisory lock: %w", err)
	}
	if !lockAcquired {
		return nil, errors.New("upgrade already in progress: parallel upgrade prevented by advisory lock")
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", UpgradeAdvisoryLockKey)
	}()

	// Register privilege restoration: only executed if allowPrivilegeRestore is true.
	// If an upgrade fails and rollback or verification fails, write access remains locked to prevent corruption.
	var allowPrivilegeRestore = false
	var privilegeRestoreErr error
	defer func() {
		if !allowPrivilegeRestore {
			log.Printf("[upgrade] CRITICAL: maintenance write lock PRESERVED on qubesight_app due to upgrade or rollback failure. Run 'qubesight-setup maintenance-unlock' after manual resolution.")
			return
		}
		if rErr := RestoreApplicationPrivileges(context.Background(), cfg.AdminDSN()); rErr != nil {
			log.Printf("[upgrade] WARNING: failed to restore application write privileges: %v", rErr)
			privilegeRestoreErr = fmt.Errorf("maintenance privilege restoration failed: %w", rErr)
			if finalErr == nil {
				finalErr = privilegeRestoreErr
			} else {
				finalErr = fmt.Errorf("%w; cleanup failed: %v", finalErr, privilegeRestoreErr)
			}
		}
	}()

	// 0b. Maintenance window: revoke DML on existing tables AND alter default privileges so new tables are protected
	if err := RevokeApplicationWritePrivileges(ctx, conn); err != nil {
		if cErr := RestoreApplicationPrivileges(context.Background(), cfg.AdminDSN()); cErr != nil {
			return nil, fmt.Errorf("maintenance write lock failed: %w; subsequent cleanup also failed: %v", err, cErr)
		}
		return nil, fmt.Errorf("maintenance write lock failed: %w", err)
	}

	// 1. Ensure shared schema_migrations tracking table (shared schema: version INT PRIMARY KEY, name VARCHAR(255) NOT NULL)
	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INT PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to ensure schema_migrations table: %w", err)
	}

	// 2. Discover and parse migration files
	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read migrations dir: %w", err)
	}

	var steps []migrationFileStep
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && !strings.Contains(e.Name(), ".down.") {
			ver, name, pErr := parseMigrationFilename(e.Name())
			if pErr != nil {
				return nil, fmt.Errorf("failed to parse migration file %s: %w", e.Name(), pErr)
			}
			steps = append(steps, migrationFileStep{version: ver, name: name, filename: e.Name()})
		}
	}
	sort.Slice(steps, func(i, j int) bool {
		return steps[i].version < steps[j].version
	})

	// 3. Read already applied migrations
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("failed to query applied migrations: %w", err)
	}
	defer rows.Close()

	appliedMap := make(map[int]bool)
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err == nil {
			appliedMap[v] = true
		}
	}

	var pending []migrationFileStep
	for _, s := range steps {
		if !appliedMap[s.version] {
			pending = append(pending, s)
		}
	}

	if len(pending) == 0 {
		allowPrivilegeRestore = true
		return nil, nil // Already up to date
	}

	// Capture comprehensive baseline state before running any migrations
	baseline, err := captureBaselineState(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("failed to capture pre-upgrade baseline: %w", err)
	}

	// 4. Create Pre-Upgrade Backup
	backupDir := filepath.Join(os.TempDir(), fmt.Sprintf("qubesight_upgrade_backup_%d", time.Now().Unix()))
	_, backupErr := BackupMetadata(ctx, cfg, backupDir, "pre-upgrade")
	if backupErr != nil {
		allowPrivilegeRestore = true
		return nil, fmt.Errorf("pre-upgrade backup failed, aborting upgrade: %w", backupErr)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// 5. Apply pending migrations sequentially with maintenance lock preserved during rollback & verification
	rollbackAndVerify := func(failedMig string, failureReason error) ([]string, error) {
		// Skip granting app write privileges so concurrent app writes cannot interfere during verification
		restoreErr := RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{SkipAppWriteGrant: true})
		if restoreErr != nil {
			// Rollback restore failed: do NOT unlock! allowPrivilegeRestore stays false
			return newlyApplied, fmt.Errorf("migration %s execution failed (%v) AND automated rollback restore also failed: %w", failedMig, failureReason, restoreErr)
		}
		verifyErr := verifyRollbackState(ctx, db, baseline)
		if verifyErr != nil {
			// Verification failed: do NOT unlock! allowPrivilegeRestore stays false
			return newlyApplied, fmt.Errorf("migration %s execution failed (%v) AND rollback verification failed: %w", failedMig, failureReason, verifyErr)
		}
		// Rollback restore AND verification SUCCEEDED: now it is safe to restore privileges
		allowPrivilegeRestore = true
		return newlyApplied, fmt.Errorf("migration %s execution failed (%v); rollback executed and verified from pre-upgrade backup", failedMig, failureReason)
	}

	for _, step := range pending {
		filePath := filepath.Join(migrationsDir, step.filename)
		content, err := os.ReadFile(filePath)
		if err != nil {
			return rollbackAndVerify(step.filename, err)
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return rollbackAndVerify(step.filename, err)
		}

		if _, err := tx.ExecContext(ctx, string(content)); err != nil {
			_ = tx.Rollback()
			return rollbackAndVerify(step.filename, err)
		}

		recordSQL := "INSERT INTO schema_migrations (version, name, applied_at) VALUES ($1, $2, NOW()) ON CONFLICT (version) DO NOTHING"
		if _, err := tx.ExecContext(ctx, recordSQL, step.version, step.name); err != nil {
			_ = tx.Rollback()
			return rollbackAndVerify(step.filename, err)
		}

		if err := tx.Commit(); err != nil {
			return rollbackAndVerify(step.filename, err)
		}

		newlyApplied = append(newlyApplied, step.filename)
	}

	allowPrivilegeRestore = true
	return newlyApplied, nil
}

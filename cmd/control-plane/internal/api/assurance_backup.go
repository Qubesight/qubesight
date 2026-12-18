// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/cloudcreds"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/s3lite"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Backup: QubeSight metadata (PostgreSQL) is written as an encrypted logical backup to the local disk and optionally to an S3-compatible store
// (MinIO/S3); every backup is verified at once (decryption, SHA-256, row counts, the self-audit and ledger chains INSIDE the backup itself)
// and a restore rehearsal into a temporary schema is done periodically (measured RTO). ClickHouse data is taken to S3 with the server's
// BACKUP command. Every run produces a record and a self-audit event.

const backupAdvisoryLock = 7770003

// S3Target is the S3-compatible target setting (the secret key is encrypted in storage).
type S3Target struct {
	Enabled      bool   `json:"enabled"`
	Endpoint     string `json:"endpoint"`
	CHEndpoint   string `json:"clickhouse_endpoint"` // address the ClickHouse server will reach (endpoint if empty)
	Region       string `json:"region"`
	Bucket       string `json:"bucket"`
	Prefix       string `json:"prefix"`
	AccessKey    string `json:"access_key"`
	SecretKey    string `json:"secret_key,omitempty"`
	SecretKeyEnc string `json:"secret_key_enc,omitempty"`
	PathStyle    bool   `json:"path_style"`
	// IAM: keyless, access with the server's cloud identity (AWS instance role). Derived only when the locked store was set up with the cloud identity.
	IAM bool `json:"iam,omitempty"`
}

// CHTarget is the ClickHouse backup setting.
type CHTarget struct {
	Enabled bool     `json:"enabled"`
	Scope   string   `json:"scope"` // config | tables | database
	Tables  []string `json:"tables"`
	// Incremental: between full backups only the changed data parts are uploaded (differential backup: each depends on the last full backup).
	Incremental bool `json:"incremental"`
	// FullEveryDays: in incremental mode, the number of days within which a new full backup is taken at the latest.
	FullEveryDays int `json:"full_every_days"`
}

// SFTPTarget is the SFTP target of the backup location: the settings backup, the ClickHouse backup and the daily copies of the activity logs go here (the password and
// private key are encrypted in storage; HostKey is the server's approved SHA256 fingerprint).
type SFTPTarget struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	User          string `json:"user"`
	Password      string `json:"password,omitempty"`
	PasswordEnc   string `json:"password_enc,omitempty"`
	PrivateKey    string `json:"private_key,omitempty"`
	PrivateKeyEnc string `json:"private_key_enc,omitempty"`
	Path          string `json:"path"`
	HostKey       string `json:"host_key"`
}

// Backup location methods (BackupConfig.Method).
const (
	BackupMethodMinIO = backupdest.MethodMinIO // aktivite verisinin kilitli deposu
	BackupMethodSFTP  = backupdest.MethodSFTP  // herhangi bir Linux sunucusu
)

// DefaultPGLockDays: the default lock period of the settings backup in the locked store.
const DefaultPGLockDays = 30

// BackupConfig is the backup policy.
type BackupConfig struct {
	Enabled           bool     `json:"enabled"`
	ScheduleMode      string   `json:"schedule_mode"` // daily | interval
	DailyAt           string   `json:"daily_at"`      // "02:30" (server time zone or Timezone)
	IntervalHours     int      `json:"interval_hours"`
	Timezone          string   `json:"timezone"`
	RetentionCount    int      `json:"retention_count"`
	RetentionDays     int      `json:"retention_days"`
	LocalDir          string   `json:"local_dir"`
	S3                S3Target `json:"s3"`
	ClickHouse        CHTarget `json:"clickhouse"`
	RPOHours          int      `json:"rpo_hours"`   // the longest allowed backup age
	RTOMinutes        int      `json:"rto_minutes"` // target recovery time
	VerifyAfterBackup bool     `json:"verify_after_backup"`
	DrillIntervalDays int      `json:"drill_interval_days"` // restore rehearsal interval (0: off)
	// Method: where the settings backup is written besides the local copy: minio (locked store) | sftp | "" (local disk only).
	Method string `json:"method"`
	// PGLockDays: in the minio method, the COMPLIANCE lock period (days) of each backup file.
	PGLockDays int        `json:"pg_lock_days"`
	SFTP       SFTPTarget `json:"sftp"`

	// chExclude: tables not included in the ClickHouse backup (not saved; determined by chConfig). When the backup location is the locked store the activity table is not
	// included in the backup: its backup is the locked files in the cold tier, and it is refilled from there in a disaster.
	chExclude []string
	// s3CAPEM: the CA that signed the S3 endpoint's certificate (not stored here; chConfig copies it from the archive store setting, Config.CAPEM).
	// s3Client verifies with the system roots plus this CA.
	s3CAPEM string
}

// DefaultBackupConfig is the default backup policy (daily, 14 backups, verified). The method and lock period given at install
// (QUBESIGHT_BACKUP_METHOD, QUBESIGHT_BACKUP_LOCK_DAYS) become the default when the setting has never been saved.
func DefaultBackupConfig() BackupConfig {
	lock := DefaultPGLockDays
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("QUBESIGHT_BACKUP_LOCK_DAYS"))); err == nil && n >= 1 && n <= 3650 {
		lock = n
	}
	method := strings.TrimSpace(os.Getenv("QUBESIGHT_BACKUP_METHOD"))
	if method != BackupMethodMinIO && method != BackupMethodSFTP {
		method = ""
	}
	return BackupConfig{Enabled: true, ScheduleMode: "daily", DailyAt: "02:30", IntervalHours: 24, RetentionCount: 14, RetentionDays: 30,
		LocalDir: envOr("BACKUP_DIR", filepath.Join("data", "backups")), S3: S3Target{Prefix: "qubesight", PathStyle: true},
		ClickHouse: CHTarget{Scope: "config", Tables: []string{}, FullEveryDays: 7}, RPOHours: 26, RTOMinutes: 120, VerifyAfterBackup: true, DrillIntervalDays: 30,
		Method: method, PGLockDays: lock, SFTP: SFTPTarget{Port: 22}}
}

// Validate checks the setting.
func (c BackupConfig) Validate() error {
	switch c.ScheduleMode {
	case "daily":
		if _, err := time.Parse("15:04", c.DailyAt); err != nil {
			return errL("günlük saat HH:MM biçiminde olmalı", "the daily time must be in HH:MM format")
		}
	case "interval":
		if c.IntervalHours < 1 || c.IntervalHours > 24*14 {
			return errL("aralık 1-336 saat olmalı", "the interval must be 1-336 hours")
		}
	default:
		return errL("zamanlama modu daily ya da interval olmalı", "the schedule mode must be daily or interval")
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return errL("geçersiz saat dilimi", "invalid time zone")
		}
	}
	if c.RetentionCount < 1 || c.RetentionCount > 365 || c.RetentionDays < 1 || c.RetentionDays > 3650 {
		return errL("saklama: en az 1 yedek / 1 gün olmalı", "retention: must be at least 1 backup / 1 day")
	}
	if strings.TrimSpace(c.LocalDir) == "" {
		return errors.New("yerel yedek dizini zorunlu")
	}
	if c.RPOHours < 1 || c.RTOMinutes < 1 {
		return errL("RPO ve RTO hedefleri pozitif olmalı", "RPO and RTO targets must be positive")
	}
	if c.S3.Enabled {
		if c.S3.Endpoint == "" || c.S3.Bucket == "" || c.S3.AccessKey == "" {
			return errL("S3 hedefi için uç nokta, kova ve erişim anahtarı zorunlu", "an endpoint, bucket and access key are required for the S3 target")
		}
	}
	switch c.Method {
	case "":
	case BackupMethodMinIO:
		if c.PGLockDays < 1 || c.PGLockDays > 3650 {
			return errL("yedek kilit süresi 1 ile 3650 gün arasında olmalı", "the backup lock period must be between 1 and 3650 days")
		}
	case BackupMethodSFTP:
		t := c.SFTP
		cfg := backupdest.SFTPConfig{Host: t.Host, Port: t.Port, User: t.User, Password: "x", Path: t.Path, HostKey: t.HostKey}
		if err := cfg.Validate(); err != nil {
			return err
		}
		if !strings.HasPrefix(strings.TrimSpace(t.HostKey), "SHA256:") {
			return errL("SFTP sunucusunun anahtarını onaylayın (Bağlantıyı sına → parmak izini onayla)", "confirm the SFTP server's key (Test connection → confirm fingerprint)")
		}
	default:
		return errL("yedek yeri yöntemi minio ya da sftp olmalı", "the backup location method must be minio or sftp")
	}
	if c.ClickHouse.Enabled {
		if !c.S3.Enabled && c.Method == "" {
			return errL("ClickHouse yedeği için bir yedek yeri (kilitli depo ya da SFTP) ya da S3 hedefi gerekli", "a ClickHouse backup needs a backup location (locked store or SFTP) or an S3 target")
		}
		if c.ClickHouse.Incremental && (c.ClickHouse.FullEveryDays < 1 || c.ClickHouse.FullEveryDays > 90) {
			return errL("artımlı yedekte tam yedek aralığı 1-90 gün olmalı", "with incremental backups the full backup interval must be 1-90 days")
		}
		switch c.ClickHouse.Scope {
		case "config", "database":
		case "tables":
			if len(c.ClickHouse.Tables) == 0 {
				return errL("tablo listesi boş", "the table list is empty")
			}
		default:
			return errL("ClickHouse kapsamı config, tables ya da database olmalı", "the ClickHouse scope must be config, tables or database")
		}
	}
	return nil
}

const settingBackupConfig = "backup_config"

// BackupService runs the backup, verification and rehearsal jobs.
// drillSchema is the persistent schema of the restore rehearsal (migration 025: owned by the working account).
const drillSchema = "qs_drill"

type BackupService struct {
	a       *Assurance
	mu      sync.Mutex
	runMu   sync.Mutex // a single run in the same process
	drillMu sync.Mutex // a single rehearsal in the same rehearsal schema
	// chVerifyMu: a single full ClickHouse verification at a time (the temporary database needs disk).
	chVerifyMu sync.Mutex
	// verifyDiskLimit: the disk limit (percent) of the full verification in tests; if 0, 5 points below the disk protection's threshold.
	verifyDiskLimit float64
	logger          *log.Logger
	// For tests: injection of the time and the S3 client.
	now func() time.Time
	// startedAt: the moment the service started. If there is no backup password the scheduled backup waits for the first defaultKeyGrace (the installer gives the password last).
	startedAt time.Time
	// life: the service's life context (Start; protected by mu). The "Back up now" job stops when the control-plane shuts down, not when the request ends.
	life context.Context
	// nowBeforeStage: test hook; "Back up now" calls it before each stage. nowTimes: wait times shortened in tests (nil: the default).
	nowBeforeStage func(stage string)
	nowTimes       *backupNowTimings
	// nowLogsRound: test hook; one round of the "Back up now" log copy stage (nil: offsiteLogsRound).
	nowLogsRound func(ctx context.Context) (OffsiteLogsState, error)
}

// The run did not start because another backup run is in progress (in this process or in another control-plane replica). "Back up now" waits in this case.
var (
	errBackupBusy      = errL("başka bir yedek koşusu sürüyor", "another backup run is in progress")
	errBackupBusyOther = errL("başka bir süreç yedek alıyor", "another process is taking a backup")
)

func isBackupBusy(err error) bool {
	return errors.Is(err, errBackupBusy) || errors.Is(err, errBackupBusyOther)
}

// defaultKeyGrace: how long the scheduled backup waits after first start when there is no backup password. The installer gives the password when the services are healthy;
// if the first backup were taken meanwhile with the default password, the escrow of the server keys (the key definition) would be sealed with a publicly known password and written to
// the backup location (cannot be deleted in the locked store).
const defaultKeyGrace = 10 * time.Minute

// NewBackupService creates the service.
func NewBackupService(a *Assurance) *BackupService {
	return &BackupService{a: a, now: time.Now}
}

func (s *BackupService) db() *sql.DB { return s.a.pg() }

// legacyLocalDir is the default backup directory of old versions: it becomes /app/data/backups in the container and is deleted when the image
// changes with a patch. The persistent volume is given with BACKUP_DIR.
var legacyLocalDir = filepath.Join("data", "backups")

// resolveLocalDir corrects the saved local backup directory: if BACKUP_DIR is defined and the saved directory is empty or the old relative
// default (the record was saved without the setting ever being changed) BACKUP_DIR is used. Another directory the administrator
// chose deliberately is not touched.
func resolveLocalDir(stored string) string {
	env := strings.TrimSpace(os.Getenv("BACKUP_DIR"))
	if env == "" {
		return stored
	}
	if t := strings.TrimSpace(stored); t == "" || filepath.Clean(t) == legacyLocalDir {
		return env
	}
	return stored
}

// Config returns the saved policy (the default if none).
func (s *BackupService) Config(ctx context.Context) BackupConfig {
	c := DefaultBackupConfig()
	if db := s.db(); db != nil {
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingBackupConfig).Scan(&raw); err == nil {
			var stored BackupConfig
			if json.Unmarshal(raw, &stored) == nil && stored.ScheduleMode != "" {
				c = stored
				if c.ClickHouse.Tables == nil {
					c.ClickHouse.Tables = []string{}
				}
				if c.ClickHouse.FullEveryDays == 0 { // a setting saved before the field was added
					c.ClickHouse.FullEveryDays = 7
				}
				if c.PGLockDays == 0 {
					c.PGLockDays = DefaultPGLockDays
				}
				if c.SFTP.Port == 0 {
					c.SFTP.Port = 22
				}
				c.LocalDir = resolveLocalDir(c.LocalDir)
			}
		}
	}
	return c
}

// Configured says whether the policy was explicitly saved.
// seedInstallConfig: the backup location chosen at install (.env: QUBESIGHT_BACKUP_METHOD, QUBESIGHT_BACKUP_LOCK_DAYS) is written to PostgreSQL once if the setting was never
// saved. If the setting stays in .env only that server sees it: in a cluster the UI opened on another node from the virtual IP showed "no backup location
// selected" (lab, Oct 26). The ClickHouse backup is also enabled (except the activity table; incremental in the locked store, a full one weekly).
func (s *BackupService) seedInstallConfig(ctx context.Context) {
	if s.db() == nil || s.Configured(ctx) {
		return
	}
	c := DefaultBackupConfig()
	if c.Method == "" {
		return // no backup location was selected at install (or this server is not the install itself)
	}
	// The ClickHouse backup is enabled in every backup location; the activity table goes into none (not in the locked store or the SFTP log copies).
	c.ClickHouse = CHTarget{Enabled: true, Scope: "database", Tables: []string{}, Incremental: c.Method == BackupMethodMinIO, FullEveryDays: 7}
	if err := s.SaveConfig(ctx, c); err != nil {
		log.Printf("[backup] could not save the installation's backup setting: %v", err)
		return
	}
	log.Printf("[backup] the installation's backup setting was saved to PostgreSQL: backup location %s, lock %d days, ClickHouse backup %v", c.Method, c.PGLockDays, c.ClickHouse.Enabled)
}

func (s *BackupService) Configured(ctx context.Context) bool {
	if db := s.db(); db != nil {
		var n int
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM system_settings WHERE key = $1`, settingBackupConfig).Scan(&n)
		return n > 0
	}
	return false
}

// SaveConfig validates and saves the policy (the secret key is encrypted; if left empty the existing one is kept).
func (s *BackupService) SaveConfig(ctx context.Context, c BackupConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	defer s.a.forgetStores()
	db := s.db()
	if db == nil {
		return errNoDB
	}
	cur := s.Config(ctx)
	if c.Method == BackupMethodMinIO && s.a.ColdTier != nil {
		if cc, _, err := s.a.ColdTier.Config(ctx); err != nil || !cc.Enabled() {
			return errL("kilitli depo (soğuk katman) devre dışı: önce Veri ve Yedekleme → Saklama → Sıcak / soğuk depolama’dan açın ya da SFTP seçin", "the locked store (cold tier) is disabled: first enable it under Data and Backup → Retention → Hot / cold storage, or choose SFTP")
		}
	}
	if c.S3.SecretKey != "" {
		enc, err := secrets.Encrypt(c.S3.SecretKey)
		if err != nil {
			return err
		}
		c.S3.SecretKeyEnc = enc
	} else if c.S3.SecretKeyEnc == "" {
		c.S3.SecretKeyEnc = cur.S3.SecretKeyEnc
	}
	c.S3.SecretKey = ""
	// SFTP secrets: a new value is encrypted; if left empty (with the same server/user) the saved value is kept.
	sameSFTP := c.SFTP.Host == cur.SFTP.Host && c.SFTP.User == cur.SFTP.User
	for _, f := range []struct {
		plain, enc *string
		curEnc     string
	}{{&c.SFTP.Password, &c.SFTP.PasswordEnc, cur.SFTP.PasswordEnc}, {&c.SFTP.PrivateKey, &c.SFTP.PrivateKeyEnc, cur.SFTP.PrivateKeyEnc}} {
		switch {
		case strings.TrimSpace(*f.plain) != "":
			enc, err := secrets.Encrypt(*f.plain)
			if err != nil {
				return err
			}
			*f.enc = enc
		case *f.enc == "" && sameSFTP:
			*f.enc = f.curEnc
		case !sameSFTP:
			*f.enc = ""
		}
		*f.plain = ""
	}
	if c.Method == BackupMethodSFTP && c.SFTP.PasswordEnc == "" && c.SFTP.PrivateKeyEnc == "" {
		return errL("SFTP için parola ya da özel anahtar gerekli", "SFTP needs a password or a private key")
	}
	b, _ := json.Marshal(c)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingBackupConfig, string(b))
	return err
}

func (c BackupConfig) location() *time.Location {
	if c.Timezone != "" {
		if l, err := time.LoadLocation(c.Timezone); err == nil {
			return l
		}
	}
	return time.Local
}

// effectiveTimezone: the name of the time zone the schedule actually uses (the server's time zone if the setting is empty or invalid).
func (c BackupConfig) effectiveTimezone() string {
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err == nil {
			return c.Timezone
		}
	}
	return systemTimeZoneName()
}

// systemTimeZoneName is the name of time.Local (time.Local.String() says only "Local"). By Go's rule: the TZ environment variable if defined
// (UTC if empty or not loadable), otherwise the zone /etc/localtime points to; if that is missing too, UTC. If the name is not found, the abbreviation and the UTC offset.
func systemTimeZoneName() string {
	if tz, ok := os.LookupEnv("TZ"); ok {
		tz = strings.TrimPrefix(strings.TrimSpace(tz), ":")
		if tz == "" {
			return "UTC"
		}
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
		return "UTC"
	}
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.LastIndex(p, "zoneinfo/"); i >= 0 && i+len("zoneinfo/") < len(p) {
			return p[i+len("zoneinfo/"):]
		}
	} else if os.IsNotExist(err) {
		return "UTC"
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	name, off := time.Now().Zone()
	if off == 0 {
		return "UTC"
	}
	sign := "+"
	if off < 0 {
		sign, off = "-", -off
	}
	return fmt.Sprintf("%s (UTC%s%02d:%02d)", name, sign, off/3600, off%3600/60)
}

func (c BackupConfig) s3Client() (*s3lite.Client, error) {
	if !c.S3.Enabled {
		return nil, errL("S3 hedefi etkin değil", "the S3 target is not enabled")
	}
	hc, err := coldtier.S3HTTPClient(c.S3.Endpoint, c.s3CAPEM)
	if err != nil {
		return nil, err
	}
	if c.S3.IAM {
		src, err := cloudcreds.AWS(c.S3.Region)
		if err != nil {
			return nil, fmt.Errorf("bulut kimliği (örnek rolü) alınamadı: %w", err)
		}
		return &s3lite.Client{Endpoint: c.S3.Endpoint, Region: c.S3.Region, PathStyle: c.S3.PathStyle, HTTP: hc, Creds: func(ctx context.Context) (string, string, string, error) {
			v, err := src(ctx)
			return v.AccessKey, v.SecretKey, v.SessionToken, err
		}}, nil
	}
	secret, err := secrets.Decrypt(c.S3.SecretKeyEnc)
	if err != nil {
		return nil, fmt.Errorf("S3 gizli anahtarı çözülemedi: %w", err)
	}
	return &s3lite.Client{Endpoint: c.S3.Endpoint, Region: c.S3.Region, AccessKey: c.S3.AccessKey, SecretKey: secret, PathStyle: c.S3.PathStyle, HTTP: hc}, nil
}

func (c BackupConfig) s3Key(parts ...string) string {
	p := strings.Trim(c.S3.Prefix, "/")
	all := []string{}
	if p != "" {
		all = append(all, p)
	}
	all = append(all, parts...)
	return strings.Join(all, "/")
}

// backupKey is the archive encryption key (BACKUP_ENCRYPTION_KEY, derived from GUARDIUM_SECRET_KEY if absent).
func backupKey() []byte {
	if v := os.Getenv("BACKUP_ENCRYPTION_KEY"); v != "" {
		return backup.KeyFromSecret([]byte(v))
	}
	return backup.KeyFromSecret(secrets.SharedKey())
}

// backupReadKeys are the keys tried when READING a backup: the current key and the server keys from before key rotation (BACKUP_LEGACY_SECRETS,
// old GUARDIUM_SECRET_KEY values separated by commas; the development key in the code too, only if written here explicitly). The right key is chosen from the id
// in the archive header. The development key is NOT accepted automatically: archive encryption is also proof that "we took this backup";
// if a publicly known key were always accepted a forged backup could pass verification and restore.
func backupReadKeys() [][]byte {
	keys := [][]byte{backupKey()}
	for _, v := range strings.Split(os.Getenv("BACKUP_LEGACY_SECRETS"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			k := sha256.Sum256([]byte(v))
			keys = append(keys, backup.KeyFromSecret(k[:]))
		}
	}
	return keys
}

// ---- zamanlama ----

// NextDue computes the time of the next scheduled backup (relative to the start of the last run; immediately if there has never been a run).
func NextDue(c BackupConfig, lastStart time.Time, now time.Time) time.Time {
	if !c.Enabled {
		return time.Time{}
	}
	if lastStart.IsZero() {
		return now
	}
	switch c.ScheduleMode {
	case "interval":
		return lastStart.Add(time.Duration(c.IntervalHours) * time.Hour)
	default:
		loc := c.location()
		hm, _ := time.Parse("15:04", c.DailyAt)
		n := now.In(loc)
		today := time.Date(n.Year(), n.Month(), n.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
		// The latest scheduled moment (today or yesterday).
		sched := today
		if sched.After(n) {
			sched = today.AddDate(0, 0, -1)
		}
		if lastStart.Before(sched) {
			return sched // missed or due: immediately
		}
		return sched.AddDate(0, 0, 1)
	}
}

// ---- run record ----

// BackupRun is a backup run.
type BackupRun struct {
	ID            int64            `json:"id"`
	Kind          string           `json:"kind"`
	Trigger       string           `json:"trigger"`
	StartedAt     time.Time        `json:"started_at"`
	FinishedAt    *time.Time       `json:"finished_at"`
	Status        string           `json:"status"`
	Error         string           `json:"error"`
	ErrorEN       string           `json:"error_en,omitempty"` // derived on read (backup_now_i18n.go)
	FileName      string           `json:"file_name"`
	SizeBytes     int64            `json:"size_bytes"`
	SHA256        string           `json:"sha256"`
	Tables        int              `json:"tables"`
	Rows          int64            `json:"rows"`
	Destinations  []map[string]any `json:"destinations"`
	Detail        map[string]any   `json:"detail"`
	VerifiedAt    *time.Time       `json:"verified_at"`
	VerifyOK      *bool            `json:"verify_ok"`
	VerifySummary map[string]any   `json:"verify_summary"`
	PerformedBy   string           `json:"performed_by"`
	DurationSec   float64          `json:"duration_seconds"`
	// LocalPresent: whether the PostgreSQL backup's file is in the local backup directory (verification and rehearsal read this file;
	// if it was deleted by the retention period the buttons are not shown). Absent for ClickHouse runs (the backup is in the object store).
	LocalPresent *bool `json:"local_present,omitempty"`
}

// markLocal marks whether the local file of PostgreSQL runs still exists.
func markLocal(cfg BackupConfig, runs []BackupRun) {
	for i := range runs {
		r := &runs[i]
		if r.Kind != "postgres" || r.Status != "success" {
			continue
		}
		ok := false
		if r.FileName != "" {
			if st, err := os.Stat(joinPath(cfg.LocalDir, r.FileName)); err == nil && st.Mode().IsRegular() {
				ok = true
			}
		}
		r.LocalPresent = &ok
	}
}

// staleRunAge: a run that stays "running" longer than this counts as interrupted (the process died, the container restarted...).
// Even the largest ClickHouse full backup finishes within this time; another node's running run in a cluster is not closed by mistake.
const staleRunAge = 24 * time.Hour

// closeStaleRuns closes "running" runs older than staleRunAge as failed with an "interrupted" error;
// returns the number of runs closed. Called at startup and in every one-minute round.
func (s *BackupService) closeStaleRuns(ctx context.Context) int64 {
	db := s.db()
	if db == nil {
		return 0
	}
	now := s.now().UTC()
	res, err := db.ExecContext(ctx, `UPDATE backup_runs SET status = 'failed', finished_at = $1,
		error = CASE WHEN error = '' THEN $2 ELSE error END,
		detail = detail || '{"interrupted": true}'::jsonb
		WHERE status = 'running' AND started_at < $3`,
		now, "Koşu yarıda kaldı: süreç tamamlanmadan durdu (yeniden başlatma ya da çökme). Yedek oluşmadı; bir sonraki koşu yeniden dener.", now.Add(-staleRunAge))
	if err != nil {
		log.Printf("[backup] could not close the interrupted runs: %v", err)
		return 0
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		log.Printf("[backup] %d interrupted backup runs closed as failed", n)
	}
	return n
}

const runCols = `id, kind, trigger, started_at, finished_at, status, error, file_name, size_bytes, sha256, tables, rows, destinations, detail, verified_at, verify_ok, verify_summary, performed_by`

func scanRun(sc interface{ Scan(...any) error }) (BackupRun, error) {
	var r BackupRun
	var fin, ver sql.NullTime
	var ok sql.NullBool
	var dest, det, vs []byte
	if err := sc.Scan(&r.ID, &r.Kind, &r.Trigger, &r.StartedAt, &fin, &r.Status, &r.Error, &r.FileName, &r.SizeBytes, &r.SHA256, &r.Tables, &r.Rows, &dest, &det, &ver, &ok, &vs, &r.PerformedBy); err != nil {
		return r, err
	}
	// The sha256 column is CHAR(64): if there is no digest (a ClickHouse folder backup) it returns 64 spaces; counted as empty text.
	r.SHA256 = strings.TrimSpace(r.SHA256)
	r.StartedAt = r.StartedAt.UTC()
	if fin.Valid {
		t := fin.Time.UTC()
		r.FinishedAt = &t
		r.DurationSec = t.Sub(r.StartedAt).Seconds()
	}
	if ver.Valid {
		t := ver.Time.UTC()
		r.VerifiedAt = &t
	}
	if ok.Valid {
		b := ok.Bool
		r.VerifyOK = &b
	}
	_ = json.Unmarshal(dest, &r.Destinations)
	_ = json.Unmarshal(det, &r.Detail)
	_ = json.Unmarshal(vs, &r.VerifySummary)
	r.ErrorEN = backupRunTextEN(r.Error)
	for _, k := range []string{"problem", "method"} {
		if tr, ok := r.VerifySummary[k].(string); ok {
			if en := backupRunTextEN(tr); en != "" {
				r.VerifySummary[k+"_en"] = en
			}
		}
	}
	if r.Destinations == nil {
		r.Destinations = []map[string]any{}
	}
	return r, nil
}

// Runs returns the latest backup runs.
func (s *BackupService) Runs(ctx context.Context, kind string, limit int) ([]BackupRun, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q, args := `SELECT `+runCols+` FROM backup_runs`, []any{}
	if kind != "" {
		q += ` WHERE kind = $1`
		args = append(args, kind)
	}
	q += fmt.Sprintf(` ORDER BY id DESC LIMIT %d`, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BackupRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRun returns a run.
func (s *BackupService) GetRun(ctx context.Context, id int64) (BackupRun, error) {
	db := s.db()
	if db == nil {
		return BackupRun{}, errNoDB
	}
	return scanRun(db.QueryRowContext(ctx, `SELECT `+runCols+` FROM backup_runs WHERE id = $1`, id))
}

func (s *BackupService) startRun(ctx context.Context, kind, trigger, by string) (int64, error) {
	var id int64
	err := s.db().QueryRowContext(ctx, `INSERT INTO backup_runs (kind, trigger, started_at, status, performed_by) VALUES ($1,$2,$3,'running',$4) RETURNING id`, kind, trigger, s.now().UTC(), by).Scan(&id)
	return id, err
}

type runResult struct {
	file         string
	size         int64
	sum          string
	tables       int
	rows         int64
	destinations []map[string]any
	detail       map[string]any
}

func (s *BackupService) finishRun(ctx context.Context, id int64, res runResult, runErr error) {
	status, errText := "success", ""
	if runErr != nil {
		status, errText = "failed", trunc(runErr.Error(), 2000)
	}
	dest, _ := json.Marshal(res.destinations)
	if res.destinations == nil {
		dest = []byte("[]")
	}
	det, _ := json.Marshal(res.detail)
	if res.detail == nil {
		det = []byte("{}")
	}
	_, err := s.db().ExecContext(ctx, `UPDATE backup_runs SET finished_at = $2, status = $3, error = $4, file_name = $5, size_bytes = $6, sha256 = $7, tables = $8, rows = $9, destinations = $10, detail = $11 WHERE id = $1`,
		id, s.now().UTC(), status, errText, res.file, res.size, res.sum, res.tables, res.rows, string(dest), string(det))
	if err != nil {
		log.Printf("[backup] could not update the run record: %v", err)
	}
}

// runBookkeepingTimeout is the time given to the last write of the run record (state, verification).
const runBookkeepingTimeout = 15 * time.Second

// runBookkeepingCtx gives a context DETACHED from the job context for run record writes: when the backup request is cancelled or expires
// (tab closed, stage timeout) the final state is still written; otherwise the record would stay "running" for 24 hours (closeStaleRuns).
func runBookkeepingCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), runBookkeepingTimeout)
}

// closeRun writes the final state of the run and returns the record; both are done in a context detached from the job context.
func (s *BackupService) closeRun(ctx context.Context, id int64, res runResult, runErr error) BackupRun {
	fctx, cancel := runBookkeepingCtx(ctx)
	defer cancel()
	s.finishRun(fctx, id, res, runErr)
	run, err := s.GetRun(fctx, id)
	if err != nil {
		log.Printf("[backup] could not read the run record (#%d): %v", id, err)
	}
	return run
}

func (s *BackupService) setVerification(ctx context.Context, id int64, ok bool, summary map[string]any) {
	b, _ := json.Marshal(summary)
	vctx, cancel := runBookkeepingCtx(ctx)
	defer cancel()
	if _, err := s.db().ExecContext(vctx, `UPDATE backup_runs SET verified_at = $2, verify_ok = $3, verify_summary = $4 WHERE id = $1`, id, s.now().UTC(), ok, string(b)); err != nil {
		log.Printf("[backup] could not write the verification result (#%d): %v", id, err)
	}
}

// ---- PostgreSQL backup ----

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// RunPostgres takes a PostgreSQL backup: local file -> verification -> S3 copy -> retention.
func (s *BackupService) RunPostgres(ctx context.Context, trigger, by string) (BackupRun, error) {
	db := s.db()
	if db == nil {
		return BackupRun{}, errNoDB
	}
	if !s.runMu.TryLock() {
		return BackupRun{}, errBackupBusy
	}
	defer s.runMu.Unlock()
	// With multiple replicas only one should take a backup. The lock is taken with clusterTryLock: if the lock request fails or cannot be released
	// the session is not returned to the pool locked, it is discarded (otherwise every later backup would fail with errBackupBusyOther).
	release, got, err := clusterTryLock(ctx, db, backupAdvisoryLock)
	if err != nil {
		return BackupRun{}, err
	} else if !got {
		return BackupRun{}, errBackupBusyOther
	}
	defer release()

	cfg := s.Config(ctx)
	id, err := s.startRun(ctx, "postgres", trigger, by)
	if err != nil {
		return BackupRun{}, err
	}
	var res runResult
	runErr := func() error {
		key, desc, keyOK, err := s.writeKey(ctx)
		if err != nil {
			return fmt.Errorf("yedek anahtarı: %w", err)
		}
		if err := os.MkdirAll(cfg.LocalDir, 0o700); err != nil {
			return fmt.Errorf("yedek dizini oluşturulamadı: %w", err)
		}
		name := fmt.Sprintf("qubesight-pg-%s.qsb", s.now().UTC().Format("20060102-150405"))
		// The file name is written to the run record BEFORE the export: the backup contains its own run as "running" and its name; on return from a disaster
		// (FinishDisasterRestore) the run of the backup returned from is found by this name and closed as "successful".
		if _, err := db.ExecContext(ctx, `UPDATE backup_runs SET file_name = $2 WHERE id = $1`, id, name); err != nil {
			return fmt.Errorf("koşu kaydı güncellenemedi: %w", err)
		}
		final := filepath.Join(cfg.LocalDir, name)
		part := final + ".part"
		f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		man, _, err := backup.Export(ctx, db, f, key, backup.ExportOptions{Software: "qubesight-control-plane", Version: BuildVersion, Heads: s.chainHeads})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(part)
			return fmt.Errorf("dışa aktarma: %w", err)
		}
		if err := os.Rename(part, final); err != nil {
			return err
		}
		sum, size, err := fileSHA256(final)
		if err != nil {
			return err
		}
		res = runResult{file: name, size: size, sum: sum, tables: len(man.Tables), rows: man.Rows,
			detail: map[string]any{"chain_heads": man.Heads, "pg_version": man.PGVersion, "database": man.Database, "created_at": man.CreatedAt.Format(time.RFC3339),
				"key_id": backup.KeyID(key), "passphrase": keyOK, "default_passphrase": desc.Default}}
		res.destinations = append(res.destinations, map[string]any{"type": "local", "path": final, "ok": true, "bytes": size})
		// Prove at once that the backup can be read (taking a backup without verifying it is not a backup).
		if cfg.VerifyAfterBackup {
			vr, verr := s.VerifyFile(ctx, final)
			ok := verr == nil && vr.OK
			s.setVerification(ctx, id, ok, vr.Summary())
			res.detail["verified"] = ok
			if !ok {
				if verr != nil {
					return fmt.Errorf("yedek doğrulaması başarısız: %w", verr)
				}
				return fmt.Errorf("yedek doğrulaması başarısız: %s", strings.Join(vr.Problems, "; "))
			}
		}
		// Backup location (locked store or SFTP): the encrypted file and the key definition (password salt + server keys sealed with the password).
		if cfg.Method != "" {
			if err := s.putToDestination(ctx, cfg, &res, final, name, size, key, desc, keyOK); err != nil {
				return err
			}
		}
		// Remote copy (a separate location for DR).
		if cfg.S3.Enabled {
			cl, err := cfg.s3Client()
			if err != nil {
				res.destinations = append(res.destinations, map[string]any{"type": "s3", "ok": false, "error": err.Error()})
				return err
			}
			key := cfg.s3Key("postgres", name)
			if err := s.putFile(ctx, cl, cfg.S3.Bucket, key, final, sum, size); err != nil {
				res.destinations = append(res.destinations, map[string]any{"type": "s3", "ok": false, "error": err.Error(), "bucket": cfg.S3.Bucket, "key": key})
				return fmt.Errorf("S3 kopyası: %w", err)
			}
			res.destinations = append(res.destinations, map[string]any{"type": "s3", "ok": true, "endpoint": cfg.S3.Endpoint, "bucket": cfg.S3.Bucket, "key": key, "bytes": size})
		}
		s.applyRetention(ctx, cfg, name)
		s.destinationRetention(ctx, cfg, name)
		return nil
	}()
	run := s.closeRun(ctx, id, res, runErr)
	s.emitBackupEvent(run, runErr)
	return run, runErr
}

func (s *BackupService) putFile(ctx context.Context, cl *s3lite.Client, bucket, key, path, sum string, size int64) error {
	if err := cl.EnsureBucket(ctx, bucket); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := cl.Put(ctx, bucket, key, f, size, sum); err != nil {
		return err
	}
	o, err := cl.Head(ctx, bucket, key)
	if err != nil {
		return fmt.Errorf("yükleme doğrulanamadı: %w", err)
	}
	if o.Size != size {
		return fmt.Errorf("uzak boyut %d, yerel %d", o.Size, size)
	}
	return nil
}

// actorRole is the role of the backup/drill audit record: "system" or the real role of the account that started the backup (auth_users). Previously it always wrote "user"
// for a user; the audit list showed the administrator as "admin - User". If the role cannot be read it stays "user".
func (s *BackupService) actorRole(by string) string {
	if by == "system" || by == "" {
		return "system"
	}
	if s.a == nil || s.a.GM == nil {
		return "user"
	}
	if db := s.db(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var role string
		if err := db.QueryRowContext(ctx, `SELECT role FROM auth_users WHERE LOWER(username) = LOWER($1)`, by).Scan(&role); err == nil && role != "" {
			return role
		}
	}
	return "user"
}

func (s *BackupService) emitBackupEvent(r BackupRun, runErr error) {
	action, outcome, sev := "backup_completed", "success", "info"
	if runErr != nil {
		action, outcome, sev = "backup_failed", "failure", "high"
	}
	details := map[string]any{"run_id": r.ID, "kind": r.Kind, "trigger": r.Trigger, "file": r.FileName, "bytes": r.SizeBytes, "sha256": r.SHA256, "tables": r.Tables, "rows": r.Rows,
		"destinations": r.Destinations, "verified": r.VerifyOK, "duration_s": r.DurationSec}
	if runErr != nil {
		details["error"] = trunc(runErr.Error(), 500)
	}
	if h, ok := r.Detail["chain_heads"]; ok {
		details["chain_heads"] = h
	}
	by := r.PerformedBy
	s.a.Audit.Enqueue(AuditEvent{Category: AuditCatBackup, Action: action, Outcome: outcome, Severity: sev, Actor: by, ActorRole: s.actorRole(by),
		AuthMethod: map[bool]string{true: "system", false: "session"}[by == "system"], TargetType: "backup", TargetID: fmt.Sprint(r.ID), Details: details})
}

// chainHeads are the chain heads at the time of the backup (within the same snapshot).
func (s *BackupService) chainHeads(ctx context.Context, tx *sql.Tx) map[string]backup.ChainHead {
	heads := map[string]backup.ChainHead{}
	for name, q := range map[string]string{"audit": `SELECT seq, row_hash FROM audit_events ORDER BY seq DESC LIMIT 1`} {
		var h backup.ChainHead
		if err := tx.QueryRowContext(ctx, q).Scan(&h.Seq, &h.Hash); err == nil {
			heads[name] = h
		}
	}
	return heads
}

// applyRetention prunes the local and remote backups according to the retention policy (never touches the latest successful backup).
func (s *BackupService) applyRetention(ctx context.Context, cfg BackupConfig, keep string) {
	cutoff := s.now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	entries, err := os.ReadDir(cfg.LocalDir)
	if err == nil {
		type fe struct {
			name string
			mod  time.Time
		}
		var files []fe
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "qubesight-pg-") && strings.HasSuffix(e.Name(), ".qsb") {
				if info, err := e.Info(); err == nil {
					files = append(files, fe{e.Name(), info.ModTime()})
				}
			}
		}
		sort.Slice(files, func(i, j int) bool { return files[i].name > files[j].name }) // names are timestamped: from new to old
		for i, f := range files {
			if f.name == keep {
				continue
			}
			if i >= cfg.RetentionCount || f.mod.Before(cutoff) {
				_ = os.Remove(filepath.Join(cfg.LocalDir, f.name))
			}
		}
	}
	if cfg.S3.Enabled {
		cl, err := cfg.s3Client()
		if err != nil {
			return
		}
		objs, err := cl.List(ctx, cfg.S3.Bucket, cfg.s3Key("postgres")+"/")
		if err != nil {
			return
		}
		sort.Slice(objs, func(i, j int) bool { return objs[i].Key > objs[j].Key })
		for i, o := range objs {
			if strings.HasSuffix(o.Key, "/"+keep) {
				continue
			}
			if i >= cfg.RetentionCount || (!o.LastModified.IsZero() && o.LastModified.Before(cutoff)) {
				_ = cl.Delete(ctx, cfg.S3.Bucket, o.Key)
			}
		}
	}
}

// ---- verification and restore rehearsal ----

// VerifyReport is the verification result of a backup.
type VerifyReport struct {
	OK              bool             `json:"ok"`
	Problems        []string         `json:"problems"`
	Tables          int              `json:"tables"`
	Rows            int64            `json:"rows"`
	AuditChain      *chainSummary    `json:"audit_chain,omitempty"`
	HeadMatchesLive map[string]bool  `json:"head_matches_live,omitempty"`
	KeysMatch       bool             `json:"keys_in_backup_known_live"`
	DurationMS      int64            `json:"duration_ms"`
	Manifest        *backup.Manifest `json:"-"`
}

type chainSummary struct {
	Rows     int64  `json:"rows"`
	OK       bool   `json:"ok"`
	Reason   string `json:"reason,omitempty"`
	FirstBad int64  `json:"first_bad_seq,omitempty"`
	HeadSeq  int64  `json:"head_seq"`
	HeadHash string `json:"head_hash"`
}

// Summary is a short summary for the record.
func (v VerifyReport) Summary() map[string]any {
	return map[string]any{"ok": v.OK, "problems": v.Problems, "tables": v.Tables, "rows": v.Rows, "audit_chain": v.AuditChain, "head_matches_live": v.HeadMatchesLive, "duration_ms": v.DurationMS}
}

// VerifyFile fully verifies a local backup file.
func (s *BackupService) VerifyFile(ctx context.Context, path string) (VerifyReport, error) {
	f, err := os.Open(path)
	if err != nil {
		return VerifyReport{Problems: []string{err.Error()}}, err
	}
	defer f.Close()
	return s.verifyReader(ctx, f)
}

func (s *BackupService) verifyReader(ctx context.Context, r io.Reader) (VerifyReport, error) {
	started := time.Now()
	vr := VerifyReport{Problems: []string{}}
	bc := newBackupChain()
	r, key := backup.PickKey(r, s.readKeys(ctx)...)
	rep, err := backup.Verify(r, key, bc)
	if err != nil {
		vr.Problems = append(vr.Problems, err.Error())
		return vr, err
	}
	vr.Manifest = rep.Manifest
	vr.Tables, vr.Rows = rep.TablesChecked, rep.RowsChecked
	vr.Problems = append(vr.Problems, rep.Problems...)
	s.finishChainChecks(ctx, &vr, bc)
	vr.OK = len(vr.Problems) == 0
	vr.DurationMS = time.Since(started).Milliseconds()
	return vr, nil
}

func (s *BackupService) finishChainChecks(ctx context.Context, vr *VerifyReport, bc *backupChain) {
	vr.AuditChain = bc.summary()
	if a := vr.AuditChain; a != nil && !a.OK {
		vr.Problems = append(vr.Problems, "yedekteki denetim kaydı zinciri bozuk: "+a.Reason)
	}
	// Are the keys in the backup compatible with the live system's trusted keys?
	vr.KeysMatch = true
	if live, err := s.a.Audit.TrustedKeys(ctx); err == nil {
		for id := range bc.keys {
			if _, ok := live[id]; !ok {
				vr.KeysMatch = false
				vr.Problems = append(vr.Problems, "yedekteki imza anahtarı canlı sistemde tanınmıyor: "+id)
			}
		}
	}
	// Is the backup's chain head consistent with the live chain's history? (the backup must be a prefix of the live history)
	if vr.Manifest != nil && s.db() != nil {
		vr.HeadMatchesLive = map[string]bool{}
		for name, q := range map[string]string{"audit": `SELECT row_hash FROM audit_events WHERE seq = $1`} {
			h, ok := vr.Manifest.Heads[name]
			if !ok {
				continue
			}
			var live string
			if err := s.db().QueryRowContext(ctx, q, h.Seq).Scan(&live); err != nil {
				vr.HeadMatchesLive[name] = false
				vr.Problems = append(vr.Problems, fmt.Sprintf("%s zinciri: yedeğin başı (seq %d) canlı sistemde bulunamadı", name, h.Seq))
				continue
			}
			vr.HeadMatchesLive[name] = live == h.Hash
			if live != h.Hash {
				vr.Problems = append(vr.Problems, fmt.Sprintf("%s zinciri: yedeğin başı canlı zincirle uyuşmuyor (seq %d)", name, h.Seq))
			}
		}
	}
}

// DrillResult is the result of the restore rehearsal.
type DrillResult struct {
	BackupRunID   int64          `json:"backup_run_id"`
	OK            bool           `json:"ok"`
	Problems      []string       `json:"problems"`
	Tables        int            `json:"tables"`
	Rows          int64          `json:"rows"`
	DurationSec   float64        `json:"duration_seconds"`
	RowsPerSecond float64        `json:"rows_per_second"`
	RPOMinutes    float64        `json:"measured_rpo_minutes"`
	Verify        map[string]any `json:"verify"`
	DrillID       int64          `json:"drill_id"`
}

// drillVerifyBlock is the drill's inner "verify" block (2.0.140): it must agree with the outer result. If the restore did not finish, chain verification never ran:
// "ok" is not written; "skipped" and its reason (TR + EN) are. There is never an unexplained ok:false. If it ran, ok is true only when there is no issue at all.
func drillVerifyBlock(vr *VerifyReport, restoreErr error) map[string]any {
	if restoreErr != nil || vr == nil {
		why, whyEN := "geri yükleme tamamlanamadığı için çalışmadı", "did not run because the restore did not complete"
		if restoreErr != nil {
			why += ": " + restoreErr.Error()
			whyEN += ": " + restoreErr.Error()
		}
		return map[string]any{"skipped": true, "reason": why, "reason_en": whyEN, "problems": []string{}}
	}
	if vr.Problems == nil {
		vr.Problems = []string{}
	}
	vr.OK = len(vr.Problems) == 0
	return vr.Summary()
}

// RunRestoreDrill restores the latest successful PostgreSQL backup (or the given run) into a temporary schema, verifies it and
// measures the time; the result becomes a DR drill record. Production data is not touched.
func (s *BackupService) RunRestoreDrill(ctx context.Context, runID int64, by string) (DrillResult, error) {
	db := s.db()
	if db == nil {
		return DrillResult{}, errNoDB
	}
	cfg := s.Config(ctx)
	var run BackupRun
	var err error
	if runID > 0 {
		run, err = s.GetRun(ctx, runID)
	} else {
		runs, rerr := s.Runs(ctx, "postgres", 50)
		err = rerr
		for _, r := range runs {
			if r.Status == "success" && r.FileName != "" {
				run = r
				break
			}
		}
		if run.ID == 0 && err == nil {
			err = errL("geri yükleme provası için başarılı bir PostgreSQL yedeği yok", "there is no successful PostgreSQL backup for a restore drill")
		}
	}
	if err != nil {
		return DrillResult{}, err
	}
	path := filepath.Join(cfg.LocalDir, run.FileName)
	f, err := os.Open(path)
	if err != nil {
		return DrillResult{}, fmt.Errorf("yedek dosyası açılamadı (%s): %w", path, err)
	}
	defer f.Close()
	res := DrillResult{BackupRunID: run.ID, Problems: []string{}}
	bc := newBackupChain()
	// The rehearsal restores into the persistent qs_drill schema (owned by the working account) created at install with the administrator account: the least-privileged working
	// account cannot create a schema in the database (on a clean install the rehearsal therefore always failed). If the schema does not exist (an old installation, a custom role name)
	// it falls back to the old path, creating a temporary schema.
	schema, reuse := drillSchema, true
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)`, drillSchema).Scan(&exists); err != nil || !exists {
		schema, reuse = fmt.Sprintf("qs_drill_%d", s.now().UnixNano()%1_000_000_000), false
	}
	s.drillMu.Lock() // so that two rehearsals in the same schema do not overlap
	defer s.drillMu.Unlock()
	// The schema is shared by the whole cluster: a rehearsal on another node (a manual request while the scheduled one runs) would drop this one's tables
	// (dropTablesIn at the start, the deferred drop at the end) and every count would fail with "relation qs_drill.<table> does not exist".
	releaseDrill, gotDrill, lerr := clusterTryLock(ctx, db, lockRestoreDrill)
	if lerr != nil {
		return DrillResult{}, lerr
	}
	if !gotDrill {
		return DrillResult{}, errL("başka bir düğümde geri yükleme provası zaten çalışıyor; bitince tekrar deneyin", "a restore drill is already running on another node; try again when it finishes")
	}
	defer releaseDrill()
	started := time.Now()
	fr, key := backup.PickKey(f, s.readKeys(ctx)...)
	rep, rerr := backup.Restore(ctx, db, fr, key, backup.RestoreOptions{Schema: schema, ReuseSchema: reuse, DropAfter: true, BatchSize: 1000, Handler: bc})
	res.DurationSec = time.Since(started).Seconds()
	if rerr != nil {
		res.Problems = append(res.Problems, rerr.Error())
		res.Verify = drillVerifyBlock(nil, rerr)
	} else {
		res.Tables, res.Rows, res.RowsPerSecond = rep.RestoredTables, rep.RestoredRows, rep.RowsPerSecond
		// The inner verify block also carries the restore issues: inner ok = outer ok (same issue list).
		vr := VerifyReport{Manifest: rep.Manifest, Problems: append([]string{}, rep.Problems...), Tables: rep.RestoredTables, Rows: rep.RestoredRows}
		s.finishChainChecks(ctx, &vr, bc)
		vr.DurationMS = time.Since(started).Milliseconds()
		res.Problems = append(res.Problems, vr.Problems...)
		res.Verify = drillVerifyBlock(&vr, nil)
	}
	res.OK = len(res.Problems) == 0
	res.RPOMinutes = s.now().Sub(run.StartedAt).Minutes()
	result := "pass"
	if !res.OK {
		result = "fail"
	}
	detail, _ := json.Marshal(map[string]any{"schema": schema, "rows": res.Rows, "tables": res.Tables, "rows_per_second": res.RowsPerSecond, "problems": res.Problems, "file": run.FileName})
	scope := drillScopePG(run.FileName, res.Tables, int64(res.Rows), res.OK).TR // the English is produced from the detail when read (autoDrillScope)
	_ = db.QueryRowContext(ctx, `INSERT INTO dr_drills (drill_type, source, performed_at, performed_by, scope, result, measured_rto_minutes, measured_rpo_minutes, backup_run_id, notes, detail)
		VALUES ('restore','auto',NOW(),$1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, by, scope, result, round2(res.DurationSec/60), round2(res.RPOMinutes), run.ID,
		strings.Join(res.Problems, "; "), string(detail)).Scan(&res.DrillID)
	sev, outcome := "info", "success"
	if !res.OK {
		sev, outcome = "high", "failure"
	}
	s.a.Audit.Enqueue(AuditEvent{Category: AuditCatBackup, Action: "restore_drill", Outcome: outcome, Severity: sev, Actor: by, ActorRole: s.actorRole(by),
		AuthMethod: map[bool]string{true: "system", false: "session"}[by == "system"], TargetType: "backup", TargetID: fmt.Sprint(run.ID),
		Details: map[string]any{"backup_run_id": run.ID, "ok": res.OK, "rto_seconds": round2(res.DurationSec), "rows": res.Rows, "tables": res.Tables, "problems": res.Problems, "drill_id": res.DrillID}})
	return res, nil
}

func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }

// ---- scheduler ----

// Tick runs the backups and rehearsals that are due (called once a minute).
func (s *BackupService) Tick(ctx context.Context) {
	cfg := s.Config(ctx)
	if !cfg.Enabled || s.db() == nil {
		return
	}
	// Half-restored data is not backed up (the newest backup would replace the full backup in the locked store).
	if restoreHold(ctx, s.db(), "scheduled backup") {
		return
	}
	if coldWriterHold(ctx, s.db(), "scheduled backup") {
		return
	}
	// Single replica: the "when was the last backup" read and the run are under the lock; when the other replica takes the lock it sees the new run.
	release, ok, err := clusterTryLock(ctx, s.db(), lockBackupTick)
	if err != nil || !ok {
		return
	}
	defer release()
	// The "Back up now" job holds the lock in its own session; if the session drops (the PostgreSQL primary changed) the lock is briefly free but the job continues:
	// while there is a job whose record is being refreshed the nightly backup and rehearsal do not start (a second full ClickHouse backup would run at the same time as the job's).
	if s.backupNowActive(ctx) != nil {
		return
	}
	if !s.startedAt.IsZero() && s.now().Sub(s.startedAt) < defaultKeyGrace {
		if st, err := s.KeyStatus(ctx); err != nil || !st.Set {
			return // the installer may not have given the backup password yet
		}
	}
	now := s.now()
	var last time.Time
	_ = s.db().QueryRowContext(ctx, `SELECT coalesce(max(started_at), 'epoch'::timestamptz) FROM backup_runs WHERE kind = 'postgres' AND trigger = 'schedule'`).Scan(&last)
	if last.Unix() <= 0 {
		last = time.Time{}
	}
	due := NextDue(cfg, last, now)
	retry := false
	if due.IsZero() || due.After(now) {
		// 2.0.140: if the scheduled backup failed because the store was unreachable it is retried every hour without waiting for the next night; after the first success the usual schedule resumes.
		retry = s.retryUnreachableDue(ctx, now)
	}
	if retry || (!due.IsZero() && !due.After(now)) {
		if retry {
			log.Printf("[backup] the last scheduled backup failed because the store was unreachable: hourly retry")
		}
		if _, err := s.RunPostgres(ctx, "schedule", "system"); err != nil {
			log.Printf("[backup] scheduled backup: %v", err)
		}
		if cfg.ClickHouse.Enabled {
			if _, err := s.RunClickHouse(ctx, "schedule", "system"); err != nil {
				log.Printf("[backup] scheduled ClickHouse backup: %v", err)
			}
		}
	}
	// Periodic restore rehearsal.
	if cfg.DrillIntervalDays > 0 {
		var lastDrill time.Time
		_ = s.db().QueryRowContext(ctx, `SELECT coalesce(max(performed_at), 'epoch'::timestamptz) FROM dr_drills WHERE drill_type = 'restore' AND source = 'auto'`).Scan(&lastDrill)
		var haveBackup int
		_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM backup_runs WHERE kind = 'postgres' AND status = 'success'`).Scan(&haveBackup)
		if haveBackup > 0 && now.Sub(lastDrill) > time.Duration(cfg.DrillIntervalDays)*24*time.Hour {
			if _, err := s.RunRestoreDrill(ctx, 0, "system"); err != nil {
				log.Printf("[backup] scheduled restore drill: %v", err)
			}
		}
	}
}

// backupStoreUnreachable: whether the error text says the backup location/store is unreachable (network, name resolution, timeout, closed store).
func backupStoreUnreachable(errText string) bool {
	e := strings.ToLower(errText)
	for _, k := range []string{"ulaşılamıyor", "unreachable", "i/o timeout", "no such host", "connection refused", "dial tcp", "deadline exceeded", "zaman aşımı", "timeout", "connection reset", "name resolution"} {
		if strings.Contains(e, k) {
			return true
		}
	}
	return false
}

// retryUnreachableDue: true if the latest SCHEDULED PostgreSQL backup failed because the store was unreachable and an hour has passed. The tick runs under the cluster lock and the last run
// is read inside the lock: two replicas do not start the same retry; when a successful run becomes the latest run the retry ends (no double backup).
func (s *BackupService) retryUnreachableDue(ctx context.Context, now time.Time) bool {
	var status, errText string
	var started time.Time
	err := s.db().QueryRowContext(ctx, `SELECT status, error, started_at FROM backup_runs WHERE kind = 'postgres' AND trigger = 'schedule' ORDER BY started_at DESC LIMIT 1`).Scan(&status, &errText, &started)
	if err != nil || status != "failed" || !backupStoreUnreachable(errText) {
		return false
	}
	return now.Sub(started) >= time.Hour
}

// Start starts the scheduler.
func (s *BackupService) Start(ctx context.Context) {
	s.mu.Lock()
	s.life = ctx
	s.mu.Unlock()
	go func() {
		s.startedAt = s.now()
		s.seedInstallConfig(ctx)
		s.startOffsiteLogs(ctx)
		s.recoverInterruptedVerifies(ctx)
		s.closeStaleRuns(ctx)
		first := time.After(2 * time.Minute) // after the startup load
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-first:
				s.Tick(ctx)
			case <-t.C:
				s.closeStaleRuns(ctx)
				s.closeInterruptedBackupNow(ctx)
				s.Tick(ctx)
			}
		}
	}()
}

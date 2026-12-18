// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	dbstore "github.com/qubesight/control-plane/internal/db"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/go-sql-driver/mysql"
	"github.com/qubesight/control-plane/internal/jobs"
	"golang.org/x/crypto/ssh"
)

// Guardium Data Archive Restore ("Plan B"): PGP-encrypted Guardium archive files
// are decrypted on the Qubesight side, imported into a helper MySQL 8.4 instance
// as InnoDB transportable tablespaces, transformed into the same NDJSON shape the
// live report ingestion produces, and written to ClickHouse through the existing
// dedup/insert pipeline. Guardium appliances are never touched.

// --- Environment settings (one row per Guardium environment / CM) ---

type GuardiumRestoreEnv struct {
	EnvID                string    `json:"env_id"`
	Name                 string    `json:"name"`
	SourceType           string    `json:"source_type"`
	ArchiveHost          string    `json:"archive_host"`
	ArchivePort          int       `json:"archive_port"`
	SSHUser              string    `json:"ssh_user"`
	SSHPasswordSet       bool      `json:"ssh_password_set"`
	ArchivePath          string    `json:"archive_path"`
	ArchivePaths         []string  `json:"archive_paths"`
	SharedSecretSet      bool      `json:"shared_secret_set"`
	SharedSecretCount    int       `json:"shared_secret_count"`
	SMBShare             string    `json:"smb_share"`
	SMBDomain            string    `json:"smb_domain"`
	AutoRestoreEnabled   bool      `json:"auto_restore_enabled"`
	AutoRestoreHour      int       `json:"auto_restore_hour"`
	AutoRestoreMinute    int       `json:"auto_restore_minute"`
	AutoRestoreFrequency string    `json:"auto_restore_frequency"`
	AutoRestoreWeekdays  []int     `json:"auto_restore_weekdays"`
	AutoRestoreMonthDay  int       `json:"auto_restore_month_day"`
	LastAutoRestoreDate  time.Time `json:"last_auto_restore_date"`
	// Relation with the CM record: which Central Manager this archive environment belongs to.
	// All collectors use the same archive server; device separation
	// is made from the file name (guardiumArchiveNameRe).
	LinkedCM  string    `json:"linked_cm"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type GuardiumRestoreEnvFull struct {
	GuardiumRestoreEnv
	SSHPasswordEnc string `json:"-"`
	// Old single-secret column; now written only for compatibility (fed with the first
	// element), migrated to a list on the read side.
	SharedSecretEnc string `json:"-"`
	// All secrets (base64 encrypted values joined with newlines).
	SharedSecretsRaw string `json:"-"`
	// The secret verified on a file during the scan.
	ActiveSecretEnc string `json:"-"`
	// Newline-joined path list in the database
	ArchivePathsRaw string `json:"-"`
}

// secretList returns the environment's encrypted secret list; if the new column is empty
// the old single-secret column is used as a one-element list.
func (e *GuardiumRestoreEnvFull) secretList() []string {
	out := make([]string, 0)
	for _, s := range strings.Split(e.SharedSecretsRaw, "\n") {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 && e.SharedSecretEnc != "" {
		out = append(out, e.SharedSecretEnc)
	}
	return out
}

// pathList returns all archive directories defined for the environment; if the new column is empty
// the old single-path column is used as a one-element list.
func (e *GuardiumRestoreEnvFull) pathList() []string {
	out := make([]string, 0)
	if len(e.ArchivePaths) > 0 {
		for _, p := range e.ArchivePaths {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 && e.ArchivePathsRaw != "" {
		for _, p := range strings.Split(e.ArchivePathsRaw, "\n") {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 && strings.TrimSpace(e.ArchivePath) != "" {
		out = append(out, strings.TrimSpace(e.ArchivePath))
	}
	seen := make(map[string]bool)
	res := make([]string, 0, len(out))
	for _, p := range out {
		if !seen[p] {
			seen[p] = true
			res = append(res, p)
		}
	}
	return res
}

type GuardiumRestoreFile struct {
	EnvID              string    `json:"env_id"`
	FileName           string    `json:"file_name"`
	FilePath           string    `json:"file_path"`
	Device             string    `json:"device"`
	DataDate           time.Time `json:"data_date"`
	FormatVersion      uint32    `json:"format_version"`
	SizeBytes          uint64    `json:"size_bytes"`
	Status             string    `json:"status"`
	Sessions           uint64    `json:"sessions"`
	SQLs               uint64    `json:"sqls"`
	Duplicates         uint64    `json:"duplicates"`
	LastError          string    `json:"last_error"`
	RestoredAt         time.Time `json:"restored_at"`
	RestoreDurationSec uint32    `json:"restore_duration_sec"`
	IgnoredSamples     string    `json:"ignored_samples,omitempty"`
	// HasSamples: the list response does not carry the sample texts (up to 50 KB per file);
	// samples are fetched for a single file with ?file_name=...&include_samples=1.
	HasSamples bool      `json:"has_samples"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type IgnoredRecordSample struct {
	// Candidate (read from the archive) record parameters
	HashHex          string `json:"hash_hex"`
	LogID            string `json:"log_id"`
	SignaturePayload string `json:"signature_payload"`
	SessionID        string `json:"session_id"`
	Time             string `json:"time"`
	SQLQuery         string `json:"sql_query"`
	Verb             string `json:"verb"`
	DBUser           string `json:"db_user"`
	DBName           string `json:"db_name"`
	ClientIP         string `json:"client_ip"`
	ServerIP         string `json:"server_ip"`
	ServiceName      string `json:"service_name"`
	SourceProgram    string `json:"source_program"`
	OSUser           string `json:"os_user"`
	ClientHostname   string `json:"client_hostname"`
	SessionStart     string `json:"session_start"`
	SessionEnd       string `json:"session_end"`
	Succeeded        string `json:"succeeded"`
	RuleDesc         string `json:"rule_desc"`
	Objects          string `json:"objects"`
	RequestType      string `json:"request_type"`
	Reason           string `json:"reason"`
	// ReasonEN is the English version of Reason (shown when the UI is in English; empty in old records).
	ReasonEN string `json:"reason_en,omitempty"`

	// Diagnostics: column-by-column comparison of the new (skipped) and the existing record
	Key                string              `json:"key,omitempty"`
	Verdict            string              `json:"verdict,omitempty"` // identical | different
	ExistingSourceFile string              `json:"existing_source_file,omitempty"`
	Columns            []IgnoredColumnDiff `json:"columns,omitempty"`
	// All columns: the existing row in the table and the raw row in the archive (new, skipped)
	ExistingRow []IgnoredKV `json:"existing_row,omitempty"`
	ArchiveRow  []IgnoredKV `json:"archive_row,omitempty"`
	// Raw comparison: archive row <-> the existing row in the mirror (ga_*), in the same column order
	RawCompare []IgnoredColumnDiff `json:"raw_compare,omitempty"`
	// The GDM_ACCESS dimension row that ACCESS_ID points to (from the mirror)
	AccessRow []IgnoredKV `json:"access_row,omitempty"`
	// Archive info: the file the new record came from and the file the existing record came from (with data dates)
	NewFile          string `json:"new_file,omitempty"`
	NewFileDate      string `json:"new_file_date,omitempty"`
	ExistingFileDate string `json:"existing_file_date,omitempty"`

	// The existing original record in ClickHouse
	ExistingLogID         string `json:"existing_log_id,omitempty"`
	ExistingSignatureHash string `json:"existing_signature_hash,omitempty"`
	ExistingSource        string `json:"existing_source,omitempty"`
	ExistingReceivedAt    string `json:"existing_received_at,omitempty"`
	ExistingTime          string `json:"existing_time,omitempty"`
	ExistingSQL           string `json:"existing_sql,omitempty"`
	ExistingClientIP      string `json:"existing_client_ip,omitempty"`
	ExistingServerIP      string `json:"existing_server_ip,omitempty"`
	ExistingDBUser        string `json:"existing_db_user,omitempty"`
	ExistingDBName        string `json:"existing_db_name,omitempty"`
	ExistingServiceName   string `json:"existing_service_name,omitempty"`
	ExistingSourceProgram string `json:"existing_source_program,omitempty"`
	ExistingSessionID     string `json:"existing_session_id,omitempty"`
	ExistingSessionStart  string `json:"existing_session_start,omitempty"`
	ExistingSucceeded     string `json:"existing_succeeded,omitempty"`
	ExistingRuleDesc      string `json:"existing_rule_desc,omitempty"`
	ExistingRequestType   string `json:"existing_request_type,omitempty"`
}

type GuardiumRestoreProgress struct {
	EnvID                string                `json:"env_id"`
	IsRunning            bool                  `json:"is_running"`
	CurrentFile          string                `json:"current_file"`
	CurrentStage         string                `json:"current_stage"`
	FilesTotal           int                   `json:"files_total"`
	FilesDone            int                   `json:"files_done"`
	TotalSessions        uint64                `json:"total_sessions"`
	TotalSQLs            uint64                `json:"total_sqls"`
	CurrentFileTotalSQLs uint64                `json:"current_file_total_sqls,omitempty"`
	CurrentFileSQLs      uint64                `json:"current_file_sqls,omitempty"`
	LastError            string                `json:"last_error"`
	UpdatedAt            time.Time             `json:"updated_at"`
	IgnoredSamples       []IgnoredRecordSample `json:"ignored_samples,omitempty"`
	IgnoredStats         *IgnoredStats         `json:"ignored_stats,omitempty"`
	CurrentFileDate      string                `json:"current_file_date,omitempty"`
	// Remote: the job is not on this worker, it runs on another node's worker in cluster mode; progress is read from the job record (PostgreSQL).
	// In that case the session/SQL split is not known, only the total event count (EventsProcessed) and the file counts exist.
	Remote          bool   `json:"remote,omitempty"`
	RemoteWorker    string `json:"remote_worker,omitempty"`
	EventsProcessed uint64 `json:"events_processed,omitempty"`
}

var (
	restoreRunLock      sync.Mutex
	restoreCancel       context.CancelFunc
	restoreActive       bool
	restoreStopping     bool
	restoreDoneChan     chan struct{}
	restoreUserCancel   atomic.Bool
	restoreProgressMtx  sync.RWMutex
	restoreProgress     GuardiumRestoreProgress
	restoreJobStore     jobs.Store = jobs.NewMemoryJobStore()
	restoreQuotaLimiter            = jobs.NewRestoreQuotaLimiter(1, 50*time.Millisecond)

	restoreWorkerIDOnce sync.Once
	restoreWorkerID     string
)

func getRestoreWorkerID() string {
	if restoreWorkerID != "" {
		return restoreWorkerID
	}
	restoreWorkerIDOnce.Do(func() {
		if envID := os.Getenv("WORKER_INSTANCE_ID"); envID != "" {
			restoreWorkerID = envID
			return
		}
		host, _ := os.Hostname()
		if host == "" {
			host = "worker"
		}
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		restoreWorkerID = fmt.Sprintf("restore-worker-%s-%d-%s", host, os.Getpid(), hex.EncodeToString(b))
	})
	return restoreWorkerID
}

func getMinFreeScratchBytes() uint64 {
	if s := os.Getenv("RESTORE_MIN_FREE_DISK_BYTES"); s != "" {
		if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return jobs.DefaultMinDiskFreeBytes
}

func GetRestoreJobStore() jobs.Store {
	return restoreJobStore
}

func SetRestoreJobStore(s jobs.Store) {
	if s != nil {
		restoreJobStore = s
	}
}

// Archive filename: 740226-collector5.corp.example-w20260903.115241-d2026-09-02.agg.120.tar.gz.enc
var guardiumArchiveNameRe = regexp.MustCompile(`^(\d+)-([A-Za-z0-9](?:[A-Za-z0-9_.-]*[A-Za-z0-9])?)-w(\d{8})\.(\d{6})-d(\d{4})-(\d{2})-(\d{2})\.([a-z]+)\.(\d+)\.tar\.gz\.enc$`)

// Source tables needed to rebuild Sessions + Full SQL and preserve Guardium's verb.
var guardiumRestoreTables = []string{"GDM_SESSION", "GDM_ACCESS", "GDM_CONSTRUCT_INSTANCE", "GDM_CONSTRUCT_TEXT", "GDM_OBJECT", "GDM_SENTENCE"}

var guardiumRestoreTableSet = func() map[string]bool {
	s := make(map[string]bool, len(guardiumRestoreTables))
	for _, t := range guardiumRestoreTables {
		s[t] = true
	}
	return s
}()

func getRestoreGpgBinary() string {
	if b := os.Getenv("RESTORE_GPG_BINARY"); b != "" {
		return b
	}
	return "gpg"
}

// cleanRestoreWorkDirFiles cleans up tablespace and temporary extraction files in the given scratch work dir.
func cleanRestoreWorkDirFiles(workDir string) {
	if workDir == "" {
		return
	}
	for _, t := range guardiumRestoreTables {
		_ = os.Remove(filepath.Join(workDir, t+".ibd"))
		_ = os.Remove(filepath.Join(workDir, t+".MYD"))
		_ = os.Remove(filepath.Join(workDir, t+".cfg"))
	}
	if leftovers, _ := filepath.Glob(filepath.Join(workDir, "GDM_*")); len(leftovers) > 0 {
		for _, f := range leftovers {
			_ = os.Remove(f)
		}
	}
	for _, pat := range []string{"*.ibd", "*.cfg"} {
		if all, _ := filepath.Glob(filepath.Join(workDir, pat)); len(all) > 0 {
			for _, f := range all {
				_ = os.Remove(f)
			}
		}
	}
	_ = os.Remove(filepath.Join(workDir, "tmp_db_schema.sql"))
}

var (
	activeRestoreAttemptsMu sync.RWMutex
	activeRestoreAttempts   = make(map[string]bool)
)

// withJobCoordinatorLock coordinates attempt creation, locking, and stale attempt cleanup
// across processes using an exclusive advisory lock on .coordinator.lock inside jobDir.
func withJobCoordinatorLock(jobDir string, fn func() error) error {
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		return err
	}
	coordLockPath := filepath.Join(jobDir, ".coordinator.lock")
	fd, err := syscall.Open(coordLockPath, syscall.O_CREAT|syscall.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open coordinator lock %s failed: %w", coordLockPath, err)
	}
	defer syscall.Close(fd)

	// Block until exclusive coordinator lock is acquired across processes
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return fmt.Errorf("acquire coordinator lock %s failed: %w", coordLockPath, err)
	}
	defer func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
	}()

	return fn()
}

// createAndLockAttemptDir coordinates attempt directory creation and locking under the job's
// inter-process coordinator lock. The attempt directory and .active.lock are created and
// locked atomically so other processes cannot observe an unlocked directory during creation.
// preFlockHook is instance-scoped test-only observability; production passes nil. If Open or
// Flock fails, or if the hook injects an error, it returns an error without swallowing it.
func createAndLockAttemptDir(jobDir, attemptID, attemptDir string, preFlockHook func(stage string, attemptDir string) error) (unlock func(), err error) {
	var activeLockFD int = -1
	var activeLocked bool

	coordErr := withJobCoordinatorLock(jobDir, func() error {
		// Clean up any stale attempts in jobDir while holding coordinator lock
		cleanStaleJobAttemptsLocked(jobDir, attemptID)

		if err := os.MkdirAll(attemptDir, 0755); err != nil {
			return fmt.Errorf("create attempt dir failed: %w", err)
		}

		lockPath := filepath.Join(attemptDir, ".active.lock")
		fd, openErr := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR, 0600)
		if openErr != nil {
			_ = os.RemoveAll(attemptDir)
			return fmt.Errorf("failed to open active lock %s: %w", lockPath, openErr)
		}

		// Instance-scoped test hook (e.g. controlled pause or error injection);
		// nil in production.
		if preFlockHook != nil {
			if hookErr := preFlockHook("pre_flock", attemptDir); hookErr != nil {
				_ = syscall.Close(fd)
				_ = os.RemoveAll(attemptDir)
				return fmt.Errorf("hook error before flock: %w", hookErr)
			}
		}

		if lockErr := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); lockErr != nil {
			_ = syscall.Close(fd)
			_ = os.RemoveAll(attemptDir)
			return fmt.Errorf("failed to acquire exclusive active lock on %s: %w", lockPath, lockErr)
		}

		activeLockFD = fd
		activeLocked = true

		activeRestoreAttemptsMu.Lock()
		activeRestoreAttempts[attemptID] = true
		activeRestoreAttempts[attemptDir] = true
		activeRestoreAttemptsMu.Unlock()

		return nil
	})

	if coordErr != nil {
		return nil, coordErr
	}

	unlock = func() {
		activeRestoreAttemptsMu.Lock()
		delete(activeRestoreAttempts, attemptID)
		delete(activeRestoreAttempts, attemptDir)
		activeRestoreAttemptsMu.Unlock()

		if activeLockFD >= 0 {
			if activeLocked {
				_ = syscall.Flock(activeLockFD, syscall.LOCK_UN)
			}
			_ = syscall.Close(activeLockFD)
		}
		_ = os.Remove(filepath.Join(attemptDir, ".active.lock"))
	}

	return unlock, nil
}

// cleanStaleJobAttemptsLocked cleans stale attempts while caller holds the coordinator lock.
// It acquires an exclusive non-blocking lock on .active.lock and KEEPS IT LOCKED throughout
// os.RemoveAll(attemptDir), ensuring the lock is not released prematurely before deletion completes.
func cleanStaleJobAttemptsLocked(jobDir, currentAttemptID string) {
	entries, err := os.ReadDir(jobDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		attemptName := entry.Name()
		if currentAttemptID != "" && attemptName == currentAttemptID {
			continue
		}
		attemptDir := filepath.Join(jobDir, attemptName)

		activeRestoreAttemptsMu.RLock()
		inMemActive := activeRestoreAttempts[attemptName] || activeRestoreAttempts[attemptDir]
		activeRestoreAttemptsMu.RUnlock()
		if inMemActive {
			continue
		}

		lockPath := filepath.Join(attemptDir, ".active.lock")
		if _, err := os.Stat(lockPath); os.IsNotExist(err) {
			if fi, sErr := os.Stat(attemptDir); sErr == nil {
				if time.Since(fi.ModTime()) < 2*time.Second {
					continue
				}
			}
			_ = os.RemoveAll(attemptDir)
			continue
		}

		fd, err := syscall.Open(lockPath, syscall.O_RDWR, 0600)
		if err != nil {
			if os.IsNotExist(err) {
				_ = os.RemoveAll(attemptDir)
			}
			continue
		}

		// Try to acquire non-blocking exclusive flock
		if lockErr := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); lockErr != nil {
			// Lock held by active worker process! Do NOT touch!
			_ = syscall.Close(fd)
			continue
		}

		// CRITICAL (Codex P1): HOLD LOCK DURING DELETION until os.RemoveAll finishes
		log.Printf("[restore] cleaning up: old/killed worker scratch directory: %s", attemptDir)
		_ = os.RemoveAll(attemptDir)

		// After deletion is complete, unlock and close
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = syscall.Close(fd)
	}
}

// cleanStaleJobAttempts coordinates cleanup under the job coordinator lock.
func cleanStaleJobAttempts(jobDir, currentAttemptID string) {
	_ = withJobCoordinatorLock(jobDir, func() error {
		cleanStaleJobAttemptsLocked(jobDir, currentAttemptID)
		return nil
	})
}

// cleanStaleRestoreWorkDirs scans the base work dir and removes orphaned job attempt directories
// left behind by killed workers across all environments, preserving active workers.
func cleanStaleRestoreWorkDirs() {
	workDir := guardiumRestoreWorkDir()
	envEntries, err := os.ReadDir(workDir)
	if err != nil {
		return
	}
	for _, envEntry := range envEntries {
		if !envEntry.IsDir() {
			continue
		}
		envPath := filepath.Join(workDir, envEntry.Name())
		jobEntries, jErr := os.ReadDir(envPath)
		if jErr != nil {
			continue
		}
		for _, jobEntry := range jobEntries {
			if !jobEntry.IsDir() {
				continue
			}
			jobPath := filepath.Join(envPath, jobEntry.Name())
			cleanStaleJobAttempts(jobPath, "")
			if empty, _ := isDirEmpty(jobPath); empty {
				_ = os.Remove(jobPath)
			}
		}
		if empty, _ := isDirEmpty(envPath); empty {
			_ = os.Remove(envPath)
		}
	}
}

// isDirEmpty returns true if a directory contains zero entries.
// If the directory only contains .coordinator.lock, it checks whether the lock
// can be acquired exclusively (non-blocking). If no other process is holding
// the coordinator lock and there are no other entries, .coordinator.lock is safely
// unlinked under lock so jobDir and envDir can be pruned without accumulating scratch dirs.
func isDirEmpty(path string) (bool, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return true, nil
	}
	if len(entries) == 1 && entries[0].Name() == ".coordinator.lock" {
		coordLockPath := filepath.Join(path, ".coordinator.lock")
		fd, err := syscall.Open(coordLockPath, syscall.O_RDWR, 0600)
		if err != nil {
			return false, err
		}
		// Attempt non-blocking exclusive flock. If another process is holding the coordinator lock,
		// flock returns an error (EWOULDBLOCK / EAGAIN) and we do NOT consider the directory empty.
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = syscall.Close(fd)
			return false, nil
		}
		// Double check while holding exclusive lock that no new entries were created in the meantime
		reEntries, err := os.ReadDir(path)
		if err != nil || len(reEntries) != 1 || reEntries[0].Name() != ".coordinator.lock" {
			_ = syscall.Flock(fd, syscall.LOCK_UN)
			_ = syscall.Close(fd)
			return false, nil
		}
		_ = os.Remove(coordLockPath)
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = syscall.Close(fd)
		return true, nil
	}
	return false, nil
}

// Persistent access dimension accumulated across restored archives. ACCESS_ID
// is a content hash stable across days, so rows first seen in an early archive
// still resolve entity fields for sessions in later ones.
var guardiumAccessDimDDL = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS AGG_TMP.GDM_ACCESS_DIM (
  %s,
  PRIMARY KEY (ACCESS_ID)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb3 ROW_FORMAT=DYNAMIC;`, guardiumRestoreColumns["GDM_ACCESS"])

// Session->ACCESS_ID map accumulated alongside the dimension; the post-run
// backfill joins it against GDM_ACCESS_DIM to enrich rows retroactively.
const guardiumSessionMapDDL = `
CREATE TABLE IF NOT EXISTS AGG_TMP.GDM_SESSION_MAP (
  SESSION_ID bigint NOT NULL,
  ACCESS_ID varchar(40) NOT NULL DEFAULT '',
  DB_NAME varchar(255) NOT NULL DEFAULT '',
  SENDER_IP varchar(50) NOT NULL DEFAULT '',
  SESSION_START datetime DEFAULT NULL,
  CLIENT_PORT varchar(30) NOT NULL DEFAULT '',
  SERVER_PORT varchar(10) NOT NULL DEFAULT '',
  SESSION_END datetime DEFAULT NULL,
  IGNORED_FLAG varchar(3) NOT NULL DEFAULT '',
  SERVER_TYPE varchar(30) NOT NULL DEFAULT '',
  SESSION_START_MILLIS varchar(30) NOT NULL DEFAULT '',
  PROCESS_ID varchar(255) NOT NULL DEFAULT '',
  UID_CHAIN_COMPRESSED mediumtext,
  PRIMARY KEY (SESSION_ID)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb3 ROW_FORMAT=DYNAMIC;`

// Index-free / auto-increment-free DDL matching the archived (AGG_TMP) table
// layout discovered on-device; tablespaces import without their .cfg files.
const guardiumRestoreDDL = `
CREATE DATABASE IF NOT EXISTS AGG_TMP;
`

const guardiumRestoreTableDDL = `
CREATE TABLE IF NOT EXISTS AGG_TMP.%s (
  %s
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb3 ROW_FORMAT=DYNAMIC;
`

var guardiumRestoreColumns = map[string]string{
	"GDM_SESSION": `  G_ID bigint NOT NULL DEFAULT '0',
  SESSION_ID bigint NOT NULL,
  OLD_SESSION_ID bigint DEFAULT NULL,
  ACCESS_ID varchar(40) NOT NULL DEFAULT '',
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  SESSION_START datetime NOT NULL DEFAULT '0000-00-00 00:00:00',
  DB_NAME varchar(255) NOT NULL DEFAULT '',
  SESSION_END datetime DEFAULT NULL,
  CLIENT_PORT varchar(30) NOT NULL DEFAULT '',
  SERVER_PORT varchar(10) NOT NULL DEFAULT '',
  TTL tinyint DEFAULT NULL,
  SESSION_INFO varchar(255) NOT NULL DEFAULT '',
  INACTIVE_FLAG int NOT NULL DEFAULT '0',
  COUNT int NOT NULL DEFAULT '1',
  IGNORED_FLAG tinyint NOT NULL DEFAULT '0',
  IGNORED_SINCE datetime DEFAULT NULL,
  SESSION_EVENT_INFO varchar(255) DEFAULT NULL,
  UID_CHAIN mediumtext,
  TERMINAL_ID varchar(255) DEFAULT NULL,
  PROCESS_ID varchar(255) DEFAULT NULL,
  UID_CHAIN_COMPRESSED mediumtext,
  FAILOVER_TIMESTAMP datetime DEFAULT NULL,
  MILLIS bigint NOT NULL DEFAULT '-1',
  REQUIRED_UID_CHAIN_FROM_PARENT int NOT NULL DEFAULT '0',
  ORIGINAL_TIMEZONE varchar(8) DEFAULT NULL,
  ENCRYPTION_TYPE varchar(6) NOT NULL DEFAULT '',
  FAILOVER_FLAG int DEFAULT NULL,
  LAST_USED datetime DEFAULT NULL,
  LOGIN_SUCCEEDED int NOT NULL DEFAULT '1',
  SENDER_IP varchar(50) NOT NULL DEFAULT '',
  COLLECTOR_ID int NOT NULL DEFAULT '-1',
  SESSION_KEY bigint NOT NULL DEFAULT '0',
  CALLER_ID smallint NOT NULL DEFAULT '4',
  INSP_ENGINE_ID bigint NOT NULL DEFAULT '0',
  CHAR_ENCODING varchar(50) NOT NULL DEFAULT '',
  INSP_ENGINE_NAME varchar(255) NOT NULL DEFAULT '',
  PRIORITY_QUEUE_STATUS smallint NOT NULL DEFAULT '0',
  SESSION_ENCRYPTED int NOT NULL DEFAULT '0',
  TRUST_LEVEL tinyint NOT NULL DEFAULT '-1'`,

	"GDM_ACCESS": `  ACCESS_ID varchar(40) NOT NULL DEFAULT '',
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  SERVER_TYPE varchar(30) NOT NULL DEFAULT '',
  SERVER_OS varchar(100) NOT NULL DEFAULT '',
  CLIENT_OS varchar(100) NOT NULL DEFAULT '',
  CLIENT_IP varchar(50) NOT NULL DEFAULT '',
  SERVER_IP varchar(50) NOT NULL DEFAULT '',
  NET_PROTOCOL varchar(20) NOT NULL DEFAULT '',
  DB_PROTOCOL varchar(20) NOT NULL DEFAULT '',
  DB_PROTOCOL_VERSION varchar(30) NOT NULL DEFAULT '',
  DB_USER varchar(255) NOT NULL DEFAULT '',
  OS_USER varchar(255) NOT NULL DEFAULT '',
  SOURCE_PROGRAM varchar(255) NOT NULL DEFAULT '',
  CLIENT_MAC varchar(17) NOT NULL DEFAULT '',
  CLIENT_HOSTNAME varchar(255) NOT NULL DEFAULT '',
  SERVER_HOSTNAME varchar(255) NOT NULL DEFAULT '',
  SERVER_DESCRIPTION mediumtext,
  SERVICE_NAME varchar(80) DEFAULT '',
  ENCRYPTION_TYPE varchar(6) NOT NULL DEFAULT '',
  KEY_VALUE varchar(32) DEFAULT '',
  ANALYZED_CLIENT_IP varchar(50) DEFAULT NULL,
  LAST_USED datetime DEFAULT NULL,
  IPV6_FLAG int NOT NULL DEFAULT '0'`,

	"GDM_CONSTRUCT_INSTANCE": `  INSTANCE_ID bigint NOT NULL,
  PERIOD_START datetime NOT NULL DEFAULT '0000-00-00 00:00:00',
  PERIOD_END datetime NOT NULL DEFAULT '0000-00-00 00:00:00',
  SESSION_ID bigint NOT NULL DEFAULT '0',
  CONSTRUCT_ID varchar(40) NOT NULL DEFAULT '',
  PREVIOUS_CONSTRUCT_ID varchar(40) NOT NULL DEFAULT '0',
  COUNT int NOT NULL DEFAULT '0',
  APP_USER_NAME varchar(240) NOT NULL DEFAULT '',
  APP_EVENT_ID bigint NOT NULL DEFAULT '0',
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  AVG_EXECUTION_TIME int DEFAULT '1',
  COUNT_FAILED int NOT NULL DEFAULT '0',
  RECORDS_AFFECTED int NOT NULL DEFAULT '-1',
  INGRESS_KBYTE_COUNT int DEFAULT '0',
  EGRESS_KBYTE_COUNT int DEFAULT '0',
  AVG_EXECUTION_ACK_TIME int DEFAULT '1',
  ORIGINAL_TIMEZONE varchar(8) DEFAULT NULL,
  JOB_INFO_ID varchar(255) DEFAULT NULL,
  TIMESTAMP_MICROSEC bigint DEFAULT NULL,
  COLLECTOR_ID int NOT NULL DEFAULT '-1',
  TIME_SEQUENCE mediumtext,
  RESPONSE_LENGTH bigint NOT NULL DEFAULT '-1'`,

	"GDM_CONSTRUCT_TEXT": `  CONSTRUCT_TEXT_ID bigint NOT NULL,
  INSTANCE_ID bigint NOT NULL DEFAULT '0',
  FULL_SQL mediumtext,
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  RESPONSE_TIME int NOT NULL DEFAULT '0',
  STATEMENT_TYPE int NOT NULL DEFAULT '0',
  SUCCESS int NOT NULL DEFAULT '1',
  RECORDS_AFFECTED int NOT NULL DEFAULT '-1',
  RETURNED_DATA mediumtext,
  ACCESS_RULE_DESC varchar(255) DEFAULT '',
  RETURNED_DATA_COUNT int NOT NULL DEFAULT '0',
  BIND_VARIABLES_VALUES mediumtext,
  STATUS int NOT NULL DEFAULT '2',
  ACK_RESPONSE_TIME int NOT NULL DEFAULT '0',
  ORIGINAL_TIMEZONE varchar(8) DEFAULT NULL,
  SESSION_ID bigint NOT NULL DEFAULT '0',
  PREP_STATEMENT_ID bigint DEFAULT NULL,
  TIMESTAMP_MICROSEC bigint DEFAULT NULL,
  EXTRA_INFO mediumtext,
  COLLECTOR_ID int NOT NULL DEFAULT '-1',
  RESPONSE_LENGTH bigint NOT NULL DEFAULT '-1'`,

	"GDM_OBJECT": `  OBJECT_ID varchar(40) NOT NULL DEFAULT '',
  SENTENCE_ID varchar(40) NOT NULL DEFAULT '',
  CONSTRUCT_ID varchar(40) NOT NULL DEFAULT '',
  OBJECT_SCHEMA varchar(30) NOT NULL DEFAULT '',
  OBJECT_NAME varchar(255) NOT NULL DEFAULT '',
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  OBJECT_TYPE varchar(50) DEFAULT NULL,
  LAST_USED datetime DEFAULT NULL`,

	"GDM_SENTENCE": `  SENTENCE_ID varchar(40) NOT NULL DEFAULT '',
  CONSTRUCT_ID varchar(40) NOT NULL DEFAULT '',
  VERB varchar(40) NOT NULL DEFAULT '',
  DEPTH int NOT NULL DEFAULT '0',
  PARENT_SENTENCE_ID varchar(40) NOT NULL DEFAULT '',
  TIMESTAMP timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  LAST_USED datetime DEFAULT NULL`,
}

func guardiumRestoreMySQLDSN() string {
	dsn := os.Getenv("RESTORE_MYSQL_DSN")
	if dsn == "" {
		// The password is not embedded in code: the installation provides RESTORE_MYSQL_DSN. If missing it is built only from RESTORE_MYSQL_ROOT_PASSWORD (if that is missing too it
		// tries without a password and MySQL rejects it; a fixed default password would be a known door).
		dsn = "root:" + os.Getenv("RESTORE_MYSQL_ROOT_PASSWORD") + "@tcp(guardium-restore-mysql:3306)/?charset=utf8mb4&parseTime=true&sql_mode=%27%27"
	}
	// MySQL 8+ syntax error prevention: if sql_mode is empty or missing quotes (e.g. sql_mode= or sql_mode=&),
	// the go-sql-driver generates "SET sql_mode=;" which fails with Error 1064.
	if strings.HasSuffix(dsn, "sql_mode=") {
		dsn = dsn + "%27%27"
	} else if strings.Contains(dsn, "sql_mode=&") {
		dsn = strings.Replace(dsn, "sql_mode=&", "sql_mode=%27%27&", 1)
	}
	return dsn
}

// Directory inside the control-plane container that is bind-mounted to the
// restore MySQL server's /var/lib/mysql (shared volume). Tablespace files must
// be placed inside the server's datadir for IMPORT TABLESPACE.
func guardiumRestoreMySQLDataDir() string {
	if v := os.Getenv("RESTORE_MYSQL_DATADIR"); v != "" {
		return v
	}
	return "/var/lib/guardium-restore-mysql"
}

func guardiumRestoreWorkDir() string {
	if v := os.Getenv("RESTORE_WORKDIR"); v != "" {
		return v
	}
	return "/tmp/guardium-restore"
}

// RecoverInterruptedRestores runs once at process start: rows left in
// "restoring" by a previous process (restart/crash mid-file) are reset to
// "discovered" so they get picked up again by the next job.
func (gm *GuardiumManager) RecoverInterruptedRestores() {
	cleanStaleRestoreWorkDirs()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := gm.ensureRestoreTables(ctx); err != nil {
		return
	}
	// Only run legacy orphan reset if no durable job store is configured.
	// When a durable job store is present, recovery operations are strictly scoped
	// to the lease-holding job and that job's selected files, so another worker's
	// active job files in ClickHouse are never disturbed.
	if restoreJobStore == nil {
		rows, err := gm.Repo.Conn.Query(ctx, `
			SELECT env_id, file_name, file_path, device, data_date, format_version, size_bytes
			FROM guardium_restore_files FINAL WHERE status = 'restoring'`)
		if err == nil {
			orphans := make([]GuardiumRestoreFile, 0, 4)
			for rows.Next() {
				var f GuardiumRestoreFile
				if rows.Scan(&f.EnvID, &f.FileName, &f.FilePath, &f.Device, &f.DataDate, &f.FormatVersion, &f.SizeBytes) == nil {
					orphans = append(orphans, f)
				}
			}
			rows.Close()
			for _, f := range orphans {
				f.Status = "discovered"
				f.LastError = ""
				if uErr := gm.upsertRestoreFileState(ctx, f); uErr != nil {
					log.Printf("[restore-recover] %s: could not save the file state 'discovered': %v", f.FileName, uErr)
				}
			}
			if len(orphans) > 0 {
				log.Printf("↩ %d half-finished restore rows were set back to 'discovered' (service restart recovery)", len(orphans))
			}
		}
	}

	// CORE-03: Discovery and automatic resumption of interrupted resumable durable jobs
	if restoreJobStore != nil {
		resumables, err := restoreJobStore.FindResumableJobs(ctx, jobs.TypeRestore)
		if err != nil {
			log.Printf("[restore-recover] error while querying the hung restore jobs (fail-closed): %v", err)
			return
		}
		if len(resumables) > 0 {
			log.Printf("↩ %d hung durable restore jobs detected (recovery)", len(resumables))
			for _, rj := range resumables {
				envID := rj.Metadata["env_id"]
				if envID == "" {
					continue
				}
				env, envErr := gm.getRestoreEnvByID(ctx, envID)
				if envErr != nil {
					log.Printf("[restore-recover] environment %s not found: %v", envID, envErr)
					continue
				}
				var sshPass string
				var pErr error
				if normalizeArchiveSourceType(env.SourceType) != ArchiveSourceLocal {
					sshPass, pErr = decryptPassword(env.SSHPasswordEnc)
				}
				secret, sErr := restoreSecretFor(env)
				if pErr != nil || sErr != nil {
					log.Printf("[restore-recover] environment %s: could not decrypt the secret: %v / %v", envID, pErr, sErr)
					continue
				}

				restoreRunLock.Lock()
				if restoreActive || restoreStopping {
					restoreRunLock.Unlock()
					log.Printf("[restore-recover] a restore is already active; %s skipped", rj.ID)
					break
				}
				restoreActive = true
				restoreStopping = false
				restoreUserCancel.Store(false)
				restoreDoneChan = make(chan struct{})
				doneCh := restoreDoneChan
				jobCtx, jobCancel := context.WithCancel(gm.BaseContext())
				restoreCancel = jobCancel
				restoreRunLock.Unlock()

				log.Printf("↩ [restore-recover] resuming the hung job automatically: %s (env: %s)", rj.ID, envID)
				go func() {
					defer close(doneCh)
					gm.runRestoreJob(jobCtx, env, sshPass, secret, nil)
				}()
				break // Only one restore at a time
			}
		}
	}
}

// StartRestoreRecoveryLoop runs recovery immediately and then periodically checks for
// interrupted restore jobs (e.g. when worker rapidly restarts and must wait for previous lease to expire).
func (gm *GuardiumManager) StartRestoreRecoveryLoop() {
	go func() {
		gm.RecoverInterruptedRestores()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		baseCtx := gm.BaseContext()
		for {
			select {
			case <-baseCtx.Done():
				return
			case <-ticker.C:
				restoreRunLock.Lock()
				isActive := restoreActive || restoreStopping
				restoreRunLock.Unlock()
				if !isActive {
					gm.RecoverInterruptedRestores()
				}
			}
		}
	}()
}

func setRestoreProgress(mutate func(p *GuardiumRestoreProgress)) {
	restoreProgressMtx.Lock()
	defer restoreProgressMtx.Unlock()
	mutate(&restoreProgress)
	restoreProgress.UpdatedAt = time.Now()
}

func getRestoreProgress() GuardiumRestoreProgress {
	restoreProgressMtx.RLock()
	defer restoreProgressMtx.RUnlock()
	return restoreProgress
}

// --- SSH to the archive server (plain Linux box, no PTY needed) ---

// createArchiveSSHClient connects to the archive server of the restore environment. The host key is checked with the rules in guardium_ssh_hostkey.go;
// no password is sent for an unapproved or changed key.
func (gm *GuardiumManager) createArchiveSSHClient(ctx context.Context, env *GuardiumRestoreEnvFull, password string, tr sshTrust) (*ssh.Client, error) {
	tr.Purpose = sshPurposeArchive
	return gm.dialGuardiumSSH(ctx, tr, env.ArchiveHost, env.ArchivePort, env.SSHUser, password)
}

func sshRunOutput(client *ssh.Client, command string) (string, error) {
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	out, err := session.CombinedOutput(command)
	return string(out), err
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// --- Archive filename parsing ---

type parsedArchiveName struct {
	Seq       uint64
	Device    string
	DataDate  time.Time
	FmtVer    uint32
	IsArchive bool
}

func parseGuardiumArchiveName(name string) (parsedArchiveName, bool) {
	m := guardiumArchiveNameRe.FindStringSubmatch(name)
	if m == nil {
		return parsedArchiveName{}, false
	}
	date, err := time.Parse("2006-01-02", m[5]+"-"+m[6]+"-"+m[7])
	if err != nil {
		return parsedArchiveName{}, false
	}
	var seq uint64
	fmt.Sscanf(m[1], "%d", &seq)
	var ver uint32
	fmt.Sscanf(m[9], "%d", &ver)
	return parsedArchiveName{Seq: seq, Device: m[2], DataDate: date, FmtVer: ver, IsArchive: strings.EqualFold(m[8], "agg")}, true
}

// --- ClickHouse persistence ---

func (gm *GuardiumManager) ensureRestoreTables(ctx context.Context) error {
	if gm.restoreTablesReady.Load() {
		return nil
	}
	gm.restoreTablesMu.Lock()
	defer gm.restoreTablesMu.Unlock()
	if gm.restoreTablesReady.Load() {
		return nil
	}
	if err := gm.createRestoreTables(ctx); err != nil {
		return err
	}
	gm.restoreTablesReady.Store(true)
	return nil
}

func (gm *GuardiumManager) createRestoreTables(ctx context.Context) error {
	// Last restore selection: so that "Continue" can resume where it left off (best effort; if there is no DDL permission
	// the continue feature is off, the restore is not affected).
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_restore_selection (
		env_id String, files Array(String), saved_at DateTime DEFAULT now()
	) ENGINE = ReplacingMergeTree(saved_at) ORDER BY env_id`); err != nil {
		log.Printf("[restore] could not create the selection table (Resume is disabled): %v", err)
	}
	// The archive environments themselves are in PostgreSQL (guardium_restore_envs); only the file/progress records stay in ClickHouse.
	if err := gm.Repo.Conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS guardium_restore_files (
			env_id String,
			file_name String,
			file_path String DEFAULT '',
			device String,
			data_date Date,
			format_version UInt32,
			size_bytes UInt64,
			status LowCardinality(String) DEFAULT 'discovered',
			sessions UInt64 DEFAULT 0,
			sqls UInt64 DEFAULT 0,
			duplicates UInt64 DEFAULT 0,
			last_error String DEFAULT '',
			restored_at DateTime DEFAULT toDateTime(0),
			restore_duration_sec UInt32 DEFAULT 0,
			ignored_samples String DEFAULT '',
			updated_at DateTime DEFAULT now()
		) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (env_id, file_name)`); err != nil {
		return err
	}
	// add the column that was not in earlier installations (idempotent)
	if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_files ADD COLUMN IF NOT EXISTS duplicates UInt64 DEFAULT 0"); err != nil {
		return err
	}
	if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_files ADD COLUMN IF NOT EXISTS file_path String DEFAULT ''"); err != nil {
		return err
	}
	if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_files ADD COLUMN IF NOT EXISTS restore_duration_sec UInt32 DEFAULT 0"); err != nil {
		return err
	}
	if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_files ADD COLUMN IF NOT EXISTS ignored_samples String DEFAULT ''"); err != nil {
		return err
	}
	// Dedup is now in the main table (ReplacingMergeTree); the old hash table was removed.
	_ = gm.Repo.Conn.Exec(ctx, "DROP TABLE IF EXISTS guardium_ingest_hashes SYNC")
	return nil
}

func (gm *GuardiumManager) getRestoreEnvs(ctx context.Context) ([]GuardiumRestoreEnvFull, error) {
	// The file/progress tables (ClickHouse) are prepared for readers; the environment list does not depend on ClickHouse.
	if gm.Repo != nil && gm.Repo.Conn != nil {
		if err := gm.ensureRestoreTables(ctx); err != nil {
			log.Printf("[restore-envs] could not prepare the ClickHouse restore tables: %v", err)
		}
	}
	pg := gm.getDB()
	if pg == nil {
		return nil, errNoConfigDB
	}
	rows, err := pg.QueryContext(ctx, `
		SELECT env_id, name, source_type, archive_host, archive_port, ssh_user, ssh_password_enc, archive_path, shared_secret_enc,
		       smb_share, smb_domain, auto_restore_enabled, auto_restore_hour, last_auto_restore_date, linked_cm,
		       shared_secrets_enc, active_secret_enc, archive_paths, created_at, updated_at
		FROM guardium_restore_envs ORDER BY created_at, env_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	envs := make([]GuardiumRestoreEnvFull, 0)
	for rows.Next() {
		var e GuardiumRestoreEnvFull
		var port, autoHour int
		var autoEn bool
		if err := rows.Scan(&e.EnvID, &e.Name, &e.SourceType, &e.ArchiveHost, &port, &e.SSHUser, &e.SSHPasswordEnc, &e.ArchivePath, &e.SharedSecretEnc,
			&e.SMBShare, &e.SMBDomain, &autoEn, &autoHour, &e.LastAutoRestoreDate, &e.LinkedCM,
			&e.SharedSecretsRaw, &e.ActiveSecretEnc, &e.ArchivePathsRaw, &e.CreatedAt, &e.UpdatedAt); err != nil {
			log.Printf("[restore-envs] rows.Scan error: %v", err)
		} else {
			e.ArchivePort = port
			e.SSHPasswordSet = e.SSHPasswordEnc != ""
			secrets := e.secretList()
			e.SharedSecretSet = len(secrets) > 0
			e.SharedSecretCount = len(secrets)
			e.ArchivePaths = e.pathList()
			e.AutoRestoreEnabled = autoEn
			e.AutoRestoreHour = autoHour
			e.AutoRestoreMinute = 0
			e.AutoRestoreFrequency = "daily"
			e.AutoRestoreWeekdays = []int{1, 2, 3, 4, 5, 6, 7}
			e.AutoRestoreMonthDay = 1
			envs = append(envs, e)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := gm.mergeRestoreSchedules(ctx, envs); err != nil {
		return nil, err
	}
	return envs, nil
}

// setRestoreActiveSecret records the verified shared secret as the environment's active secret (best effort).
func (gm *GuardiumManager) setRestoreActiveSecret(ctx context.Context, envID, enc string) {
	pg := gm.getDB()
	if pg == nil {
		return
	}
	if _, err := pg.ExecContext(ctx, `UPDATE guardium_restore_envs SET active_secret_enc = $1, updated_at = NOW() WHERE env_id = $2`, enc, envID); err != nil {
		log.Printf("[restore-envs] could not save the active secret (%s): %v", envID, err)
	}
}

func (gm *GuardiumManager) getRestoreEnvByID(ctx context.Context, envID string) (*GuardiumRestoreEnvFull, error) {
	envs, err := gm.getRestoreEnvs(ctx)
	if err != nil {
		return nil, err
	}
	for i := range envs {
		if envs[i].EnvID == envID {
			return &envs[i], nil
		}
	}
	return nil, errLf("ortam bulunamadı: %s", "environment not found: %s", envID)
}

func (gm *GuardiumManager) upsertRestoreFileState(ctx context.Context, f GuardiumRestoreFile) error {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return nil
	}
	return gm.Repo.Conn.Exec(ctx, `
		INSERT INTO guardium_restore_files
		(env_id, file_name, file_path, device, data_date, format_version, size_bytes, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, ignored_samples, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, now())`,
		f.EnvID, f.FileName, f.FilePath, f.Device, f.DataDate, f.FormatVersion, f.SizeBytes, f.Status, f.Sessions, f.SQLs, f.Duplicates, f.LastError, f.RestoredAt, f.RestoreDurationSec, f.IgnoredSamples)
}

// --- Archive listing (scan) ---

// verifySharedSecret, the verification step of the scan flow: picks the smallest
// of the archives found and does a gpg decrypt + gzip header test with each shared secret.
// The whole file is not downloaded - the gzip header (first ~10 bytes) is read,
// with a wrong secret gpg errors and closes the stream. Returns the list
// index of the matching secret; if none matches it returns a descriptive error.
// testFileDecryption tries the given passwords on a single file.
func (gm *GuardiumManager) testFileDecryption(ctx context.Context, conn *archiveConnection, gpgPath string, f GuardiumRestoreFile, plain []string) (int, error) {
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}

	var stream io.ReadCloser
	var err error
	for retry := 0; retry < 3; retry++ {
		stream, err = conn.openFile(f.FileName, f.FilePath)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}
		return -1, fmt.Errorf("dosya açılamadı (%s): %w", f.FileName, err)
	}

	headerBytes, readErr := io.ReadAll(io.LimitReader(stream, 65536))
	stream.Close()
	if readErr != nil && len(headerBytes) == 0 {
		return -1, fmt.Errorf("dosya okunamadı (%s): %w", f.FileName, readErr)
	}

	// 1. Is it already unencrypted gzip?
	if len(headerBytes) >= 2 && headerBytes[0] == 0x1f && headerBytes[1] == 0x8b {
		if !allowPlainGzipArchives() {
			return -1, fmt.Errorf("%s: %w", f.FileName, errPlainArchiveRefused)
		}
		if gz, gzErr := gzip.NewReader(bytes.NewReader(headerBytes)); gzErr == nil {
			gz.Close()
			return 0, nil
		}
	}

	// 2. Only a message encrypted with a shared secret can match one: a bare OpenPGP literal packet (`gpg --store`) is printed by gpg
	// whatever the passphrase, so it would otherwise "match" secret #1.
	if err := requireSymmetricEncryptedStart(headerBytes); err != nil {
		return -1, fmt.Errorf("%s: %w", f.FileName, err)
	}

	var lastErrs []string
	for i, pass := range plain {
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}

		tryCtx, tryCancel := context.WithTimeout(ctx, 2*time.Second)
		cmd, closeSecret, status, err := gpgDecryptCommand(tryCtx, gpgPath, pass)
		if err != nil {
			tryCancel()
			return -1, err
		}
		defer closeSecret()
		cmd.Stdin = bytes.NewReader(headerBytes)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, pipeErr := cmd.StdoutPipe()
		if pipeErr != nil {
			tryCancel()
			return -1, pipeErr
		}
		if startErr := cmd.Start(); startErr != nil {
			tryCancel()
			return -1, startErr
		}
		status.Started()

		gz, gzErr := gzip.NewReader(stdout)
		// The plaintext must come from a real decryption (BEGIN_DECRYPTION before PLAINTEXT): a symmetric-key packet followed by
		// plain literal data is printed without decrypting anything.
		if gzErr == nil && !status.BeganDecryption(time.Second) {
			gz.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			tryCancel()
			return -1, fmt.Errorf("%s: %w", f.FileName, errArchiveNotEncrypted)
		}
		if gzErr == nil {
			gz.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			tryCancel()
			return i, nil
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		tryCancel()

		if ctx.Err() != nil {
			return -1, ctx.Err()
		}

		desc := fmt.Sprintf("#%d", i+1)
		if pass == "" {
			desc = "boş secret"
		}
		gpgErr := strings.TrimSpace(stderr.String())
		if gpgErr != "" {
			lastErrs = append(lastErrs, fmt.Sprintf("%s: %v (gpg: %s)", desc, gzErr, gpgErr))
		} else {
			lastErrs = append(lastErrs, fmt.Sprintf("%s: %v", desc, gzErr))
		}
	}
	return -1, fmt.Errorf("%d shared secret denendi (boş secret dahil), %s üzerinde hiçbiri doğrulanamadı — %s",
		len(plain), f.FileName, strings.Join(lastErrs, "; "))
}

type GuardiumScanProgress struct {
	EnvID          string    `json:"env_id"`
	Running        bool      `json:"running"`
	Phase          string    `json:"phase"` // "idle", "discovering", "verifying", "done", "cancelled", "error"
	TotalFiles     int       `json:"total_files"`
	TestedFiles    int       `json:"tested_files"`
	AvailableCount int       `json:"available_count"`
	ErrorCount     int       `json:"error_count"`
	CurrentFile    string    `json:"current_file"`
	LastError      string    `json:"last_error,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// FinishedAt and Result are filled at the end of the scan; if the scan request returned with 202
	// the UI reads the result from here (except the file list, the same fields as the scan response).
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Result     map[string]interface{} `json:"result,omitempty"`
}

var (
	scanProgressMu   sync.RWMutex
	scanProgressData GuardiumScanProgress
)

func setScanProgress(p GuardiumScanProgress) {
	scanProgressMu.Lock()
	p.UpdatedAt = time.Now()
	scanProgressData = p
	scanProgressMu.Unlock()
}

func updateScanProgress(fn func(p *GuardiumScanProgress)) {
	scanProgressMu.Lock()
	fn(&scanProgressData)
	scanProgressData.UpdatedAt = time.Now()
	scanProgressMu.Unlock()
}

func getScanProgress() GuardiumScanProgress {
	scanProgressMu.RLock()
	defer scanProgressMu.RUnlock()
	return scanProgressData
}

type verifySecretResult struct {
	verifiedIndex     int
	verifiedDevice    string
	mismatchedDevices []string
	errors            map[string]string
	availableCount    int
	errorCount        int
	testedCount       int
}

func (gm *GuardiumManager) saveRestoreFilesBatch(ctx context.Context, envID string, files []GuardiumRestoreFile) error {
	if len(files) == 0 {
		return nil
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
		INSERT INTO guardium_restore_files
		(env_id, file_name, file_path, device, data_date, format_version, size_bytes, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, updated_at)`)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, f := range files {
		restoredAt := f.RestoredAt
		if restoredAt.IsZero() {
			restoredAt = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		if err := batch.Append(
			f.EnvID, f.FileName, f.FilePath, f.Device, f.DataDate, f.FormatVersion,
			f.SizeBytes, f.Status, f.Sessions, f.SQLs, f.Duplicates,
			f.LastError, restoredAt, f.RestoreDurationSec, now); err != nil {
			batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// verifySharedSecrets tests all files in the environment (status != 'done') one by one with parallel
// workers. For each file the secrets are tried; successful ones become 'available',
// failed ones 'error'. The password that succeeded per device is kept in memory
// and tried first on later files (a performance optimization).
// Progress is written in real time to scanProgressData and ClickHouse.
// retestErrorsKey asks for files that previously got an error in the scan to be retried.
type retestErrorsKey struct{}

// retestErrorsSinceKey (time.Time): the failed files of data days newer than (and including) this date are retried. Automatic restore uses this:
// so that a temporary error (gpg race, network, a bug in an old version) does not permanently leave a day's archive out; old failed files are not downloaded again every day.
type retestErrorsSinceKey struct{}

func (gm *GuardiumManager) verifySharedSecrets(ctx context.Context, env *GuardiumRestoreEnvFull, sshPass string, files []GuardiumRestoreFile) (verifySecretResult, error) {
	res := verifySecretResult{
		verifiedIndex: -1,
		errors:        make(map[string]string),
	}
	encList := env.secretList()
	if len(files) == 0 {
		return res, nil
	}
	plain := make([]string, 0, len(encList)+1)
	for _, e := range encList {
		p, err := decryptPassword(e)
		if err != nil {
			continue
		}
		if p != "" {
			plain = append(plain, p)
		}
	}
	hasEmpty := false
	for _, p := range plain {
		if p == "" {
			hasEmpty = true
			break
		}
	}
	if !hasEmpty {
		plain = append(plain, "")
	}

	gpgBin := getRestoreGpgBinary()
	gpgPath, err := exec.LookPath(gpgBin)
	if err != nil {
		return res, fmt.Errorf("gpg bulunamadı (%s): %w", gpgBin, err)
	}
	conn, err := gm.connectArchive(ctx, env, sshPass, backgroundSSHTrust(sshPurposeArchive))
	if err != nil {
		return res, fmt.Errorf("doğrulama bağlantısı kurulamadı: %w", err)
	}
	defer conn.Close()

	connDone := make(chan struct{})
	defer close(connDone)
	go func() {
		select {
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		case <-connDone:
		}
	}()

	// Incremental verification: only files not yet verified ("discovered") are tested.
	// "available" and "done" are already verified; "error" was tried before and
	// failed, and is retried only if explicitly requested (retest_errors).
	// Previously EVERY file that was not done was downloaded and tried with gpg again on every scan,
	// so the scan took 2+ minutes even when there were no new files.
	retestErrors, _ := ctx.Value(retestErrorsKey{}).(bool)
	retestSince, _ := ctx.Value(retestErrorsSinceKey{}).(time.Time)
	toTestIndices := make([]int, 0, len(files))
	for i := range files {
		switch files[i].Status {
		case "done", "available":
			continue
		case "error":
			if !retestErrors && (retestSince.IsZero() || files[i].DataDate.Before(retestSince)) {
				continue
			}
		}
		toTestIndices = append(toTestIndices, i)
	}

	if len(toTestIndices) == 0 {
		return res, nil
	}

	// Sort the files to be tested from the newest date to the oldest.
	// This way the passwords of current devices are found right in the first files (the affinity cache fills)
	// and later files are decrypted within milliseconds on a single attempt.
	sort.Slice(toTestIndices, func(i, j int) bool {
		idxI, idxJ := toTestIndices[i], toTestIndices[j]
		if !files[idxI].DataDate.Equal(files[idxJ].DataDate) {
			return files[idxI].DataDate.After(files[idxJ].DataDate)
		}
		return files[idxI].FileName > files[idxJ].FileName
	})

	updateScanProgress(func(p *GuardiumScanProgress) {
		p.Phase = "verifying"
		p.TotalFiles = len(toTestIndices)
		p.TestedFiles = 0
		p.AvailableCount = 0
		p.ErrorCount = 0
	})

	// Remember the most recent successful password per device (affinity)
	var devicePrefSecret sync.Map

	type verifyJob struct {
		fileIdx int
	}
	type verifyJobResult struct {
		fileIdx    int
		matchedIdx int
		err        error
	}

	maxWorkers := 8
	if len(toTestIndices) < maxWorkers {
		maxWorkers = len(toTestIndices)
	}

	jobsChan := make(chan verifyJob, maxWorkers*2)
	resultsChan := make(chan verifyJobResult, maxWorkers*2)

	var workerWg sync.WaitGroup
	for w := 0; w < maxWorkers; w++ {
		workerWg.Add(1)
		go func() {
			defer workerWg.Done()
			for job := range jobsChan {
				if ctx.Err() != nil {
					return
				}
				f := files[job.fileIdx]
				dev := f.Device

				// Put the priority password for this device first
				candidates := make([]string, 0, len(plain))
				if prefVal, ok := devicePrefSecret.Load(dev); ok {
					prefPass := prefVal.(string)
					candidates = append(candidates, prefPass)
					for _, p := range plain {
						if p != prefPass {
							candidates = append(candidates, p)
						}
					}
				} else {
					candidates = append(candidates, plain...)
				}

				matchedIdx, testErr := gm.testFileDecryption(ctx, conn, gpgPath, f, candidates)
				realPlainIdx := -1
				if testErr == nil && matchedIdx >= 0 && matchedIdx < len(candidates) {
					matchedPass := candidates[matchedIdx]
					devicePrefSecret.Store(dev, matchedPass)
					for pi, p := range plain {
						if p == matchedPass {
							realPlainIdx = pi
							break
						}
					}
				}

				select {
				case resultsChan <- verifyJobResult{
					fileIdx:    job.fileIdx,
					matchedIdx: realPlainIdx,
					err:        testErr,
				}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	// Besleme goroutine'i
	go func() {
		defer close(jobsChan)
		for _, idx := range toTestIndices {
			select {
			case jobsChan <- verifyJob{fileIdx: idx}:
			case <-ctx.Done():
				return
			}
		}
	}()

	// Helper that closes resultsChan when the workers finish
	go func() {
		workerWg.Wait()
		close(resultsChan)
	}()

	deviceSuccess := make(map[string]int)
	deviceFailure := make(map[string]int)
	deviceLastError := make(map[string]error)

	dirtyBatch := make([]GuardiumRestoreFile, 0, 50)
	flushBatch := func() {
		if len(dirtyBatch) == 0 {
			return
		}
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := gm.saveRestoreFilesBatch(saveCtx, env.EnvID, dirtyBatch); err != nil {
			log.Printf("[restore-scan] batch save error: %v", err)
		}
		saveCancel()
		dirtyBatch = dirtyBatch[:0]
	}

	for r := range resultsChan {
		idx := r.fileIdx
		f := &files[idx]
		res.testedCount++

		if r.matchedIdx >= 0 {
			f.Status = "available"
			f.LastError = ""
			res.availableCount++
			deviceSuccess[f.Device]++

			if res.verifiedIndex < 0 {
				res.verifiedIndex = r.matchedIdx
				res.verifiedDevice = f.Device
			}
		} else {
			f.Status = "error"
			errMsg := fmt.Sprintf("tanımlı %d shared secret'ın hiçbiriyle açılamadı (boş secret dahil, yanlış secret?)", len(plain))
			if r.err != nil {
				errMsg = r.err.Error()
				deviceLastError[f.Device] = r.err
			}
			f.LastError = errMsg
			res.errorCount++
			deviceFailure[f.Device]++
		}

		dirtyBatch = append(dirtyBatch, *f)
		if len(dirtyBatch) >= 50 {
			flushBatch()
		}

		updateScanProgress(func(p *GuardiumScanProgress) {
			p.TestedFiles = res.testedCount
			p.AvailableCount = res.availableCount
			p.ErrorCount = res.errorCount
			p.CurrentFile = f.FileName
		})
	}

	flushBatch()

	// Build the device match summary
	for dev, failCount := range deviceFailure {
		if deviceSuccess[dev] == 0 && failCount > 0 {
			res.mismatchedDevices = append(res.mismatchedDevices, dev)
			if err, ok := deviceLastError[dev]; ok && err != nil {
				res.errors[dev] = err.Error()
			}
		}
	}

	log.Printf("[restore-scan] %s verification finished: %d files tested (%d available, %d error)",
		env.EnvID, res.testedCount, res.availableCount, res.errorCount)

	return res, ctx.Err()
}

// restoreSecretFor selects the secret the restore job will use: first the active
// secret verified in the scan, otherwise the first decryptable secret in the list.
func restoreSecretFor(env *GuardiumRestoreEnvFull) (string, error) {
	if env.ActiveSecretEnc != "" {
		if s, err := decryptPassword(env.ActiveSecretEnc); err == nil {
			return s, nil
		}
	}
	for _, e := range env.secretList() {
		if s, err := decryptPassword(e); err == nil && s != "" {
			return s, nil
		}
	}
	// Even if no secret is defined, the default empty secret is used
	return "", nil
}

// scanArchiveDir connects to the env's source (ssh/sftp/smb/local), lists the
// archive directory and returns all recognizable .agg archives sorted by data date.
func (gm *GuardiumManager) scanArchiveDir(ctx context.Context, env *GuardiumRestoreEnvFull, password string) ([]GuardiumRestoreFile, uint64, error) {
	conn, err := gm.connectArchive(ctx, env, password, backgroundSSHTrust(sshPurposeArchive))
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()

	connDone := make(chan struct{})
	defer close(connDone)
	go func() {
		select {
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		case <-connDone:
		}
	}()

	metas, err := conn.listDir()
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, err
	}

	files := make([]GuardiumRestoreFile, 0)
	var total uint64
	for _, m := range metas {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		parsed, ok := parseGuardiumArchiveName(m.Name)
		if !ok || !parsed.IsArchive {
			continue
		}
		total += m.Size
		files = append(files, GuardiumRestoreFile{
			EnvID: env.EnvID, FileName: m.Name, FilePath: m.Path, Device: parsed.Device, DataDate: parsed.DataDate,
			FormatVersion: parsed.FmtVer, SizeBytes: m.Size, Status: "discovered",
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].DataDate.Before(files[j].DataDate) })
	return files, total, nil
}

// ScanAndRegisterArchiveFiles scans the remote archive directory, merges existing status from ClickHouse,
// batch inserts any newly discovered files into guardium_restore_files, optionally verifies shared secrets,
// and returns all files plus the count of newly inserted files.
func (gm *GuardiumManager) ScanAndRegisterArchiveFiles(ctx context.Context, env *GuardiumRestoreEnvFull, sshPass string, verifySecret bool) ([]GuardiumRestoreFile, int, error) {
	files, _, err := gm.scanArchiveDir(ctx, env, sshPass)
	if err != nil {
		return nil, 0, err
	}

	existingStatus := make(map[string]GuardiumRestoreFile)
	if rows, qErr := gm.Repo.Conn.Query(ctx, `
		SELECT file_name, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, ignored_samples
		FROM guardium_restore_files FINAL WHERE env_id = ?`, env.EnvID); qErr == nil {
		for rows.Next() {
			var fn, st, le, ign string
			var sess, sql, dup uint64
			var restAt time.Time
			var durSec uint32
			if rows.Scan(&fn, &st, &sess, &sql, &dup, &le, &restAt, &durSec, &ign) == nil {
				existingStatus[fn] = GuardiumRestoreFile{
					FileName: fn, Status: st, Sessions: sess, SQLs: sql, Duplicates: dup,
					LastError: le, RestoredAt: restAt, RestoreDurationSec: durSec, IgnoredSamples: ign,
				}
			}
		}
		rows.Close()
	}

	for i := range files {
		if prev, ok := existingStatus[files[i].FileName]; ok {
			if prev.Status == "done" {
				files[i].Status = "done"
				files[i].Sessions = prev.Sessions
				files[i].SQLs = prev.SQLs
				files[i].Duplicates = prev.Duplicates
				files[i].RestoredAt = prev.RestoredAt
				files[i].LastError = prev.LastError
				files[i].RestoreDurationSec = prev.RestoreDurationSec
				files[i].IgnoredSamples = prev.IgnoredSamples
			} else if prev.Status != "" {
				files[i].Status = prev.Status
			}
		}
	}

	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
		INSERT INTO guardium_restore_files
		(env_id, file_name, file_path, device, data_date, format_version, size_bytes, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, updated_at)`)
	if err != nil {
		return nil, 0, fmt.Errorf("batch hazırlanamadı: %w", err)
	}

	inserted := 0
	now := time.Now().UTC()
	for i := range files {
		if ctx.Err() != nil {
			batch.Abort()
			return nil, 0, ctx.Err()
		}
		if _, exists := existingStatus[files[i].FileName]; exists {
			continue
		}
		restoredAt := files[i].RestoredAt
		if restoredAt.IsZero() {
			restoredAt = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		if err := batch.Append(
			files[i].EnvID, files[i].FileName, files[i].FilePath, files[i].Device, files[i].DataDate, files[i].FormatVersion,
			files[i].SizeBytes, "discovered", files[i].Sessions, files[i].SQLs, files[i].Duplicates,
			files[i].LastError, restoredAt, files[i].RestoreDurationSec, now); err != nil {
			batch.Abort()
			return nil, 0, fmt.Errorf("kayıt eklenemedi: %w", err)
		}
		inserted++
	}

	if inserted > 0 {
		if err := batch.Send(); err != nil {
			return nil, 0, fmt.Errorf("tarama sonuçları yazılamadı: %w", err)
		}
	} else {
		batch.Abort()
	}

	if verifySecret && len(files) > 0 && ctx.Err() == nil {
		vres, verr := gm.verifySharedSecrets(ctx, env, sshPass, files)
		if verr != nil {
			log.Printf("[restore-scan] secret verification error (%s): %v", env.EnvID, verr)
		}
		if vres.verifiedIndex >= 0 {
			if encList := env.secretList(); vres.verifiedIndex < len(encList) {
				gm.setRestoreActiveSecret(ctx, env.EnvID, encList[vres.verifiedIndex])
			}
		}
	}

	return files, inserted, nil
}

// --- Restore job engine ---

type restoreJobResult struct {
	sessions       uint64
	sqls           uint64
	duplicates     uint64
	ignoredSamples []IgnoredRecordSample
	ignoredStats   IgnoredStats
}

// decryptAndExtract streams the remote encrypted archive through gpg and
// extracts the needed tablespace files into workDir, enforcing cumulative disk quotas.
// In case of any error or cancellation, any child process is killed and reaped,
// and all temporary extracted files in workDir are cleaned up immediately.
// allowPlainGzipArchives: accepts unencrypted (plain gzip) archives. Default OFF (SEC-05 #9): Guardium archives are gpg-encrypted with the shared secret and
// knowing the secret is the only thing that verifies the origin of the archive; if plain gzip were accepted, someone who can write to the archive directory could feed in a forged historical record without the
// secret. An installation that produces unencrypted archives opens it deliberately with QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES=true.
func allowPlainGzipArchives() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES")), "true")
}

var errPlainArchiveRefused = errors.New("arşiv şifresiz (düz gzip): paylaşılan gizli anahtarla doğrulanamaz, reddedildi (şifresiz arşivleri bilerek kabul etmek için QUBESIGHT_ALLOW_UNENCRYPTED_ARCHIVES=true)")

func decryptAndExtract(ctx context.Context, encrypted io.Reader, passphrase, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (retErr error) {
	var cmd *exec.Cmd
	var createdFiles []string

	defer func() {
		if retErr != nil {
			if cmd != nil && cmd.Process != nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
			// Ownership and lease check: if the lease was lost or ownership was handed over,
			// cleanup is skipped so as not to delete the workspace or files of the new worker that took over.
			if isLeaseLost != nil && isLeaseLost.Load() {
				return
			}
			for _, f := range createdFiles {
				_ = os.Remove(f)
			}
			cleanRestoreWorkDirFiles(workDir)
		}
	}()

	br := bufio.NewReader(encrypted)
	isGzip := false
	if magic, err := br.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		if !allowPlainGzipArchives() {
			return errPlainArchiveRefused
		}
		isGzip = true
	}
	var status *gpgStatus
	if !isGzip {
		head, _ := br.Peek(1024) // enough for an armor header; a shorter archive returns what it has
		if err := requireSymmetricEncryptedStart(head); err != nil {
			return err
		}
	}

	var gz *gzip.Reader
	var stderr bytes.Buffer

	if isGzip {
		var err error
		gz, err = gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("arşiv gzip açılamadı: %w", err)
		}
	} else {
		gpgBin := getRestoreGpgBinary()
		gpgPath, err := exec.LookPath(gpgBin)
		if err != nil {
			return fmt.Errorf("gpg bulunamadı (control-plane imajına gnupg kurulu olmalı): %w", err)
		}
		var closeSecret func()
		cmd, closeSecret, status, err = gpgDecryptCommand(ctx, gpgPath, passphrase)
		if err != nil {
			return err
		}
		defer closeSecret()
		cmd.Stdin = br
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("gpg başlatılamadı: %w", err)
		}
		status.Started()

		// Kill the gpg process immediately if the context is cancelled
		cmdDone := make(chan struct{})
		defer close(cmdDone)
		go func() {
			select {
			case <-ctx.Done():
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
			case <-cmdDone:
			}
		}()

		var gzErr error
		gz, gzErr = gzip.NewReader(stdout)
		if gzErr != nil {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
			gpgErr := strings.TrimSpace(stderr.String())
			if gpgErr != "" {
				return fmt.Errorf("arşiv gzip açılamadı (yanlış shared secret?): %v (gpg: %s)", gzErr, gpgErr)
			}
			return fmt.Errorf("arşiv gzip açılamadı (yanlış shared secret?): %w", gzErr)
		}
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	extracted := 0
	var skippedEntries []string // files in the archive that were not loaded (diagnostics)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("tar okuma hatası: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		// We extract ALL InnoDB tables (.ibd/.cfg) of the archive: all are written to the ClickHouse mirror.
		if !archiveMemberWanted(base) {
			skippedEntries = append(skippedEntries, fmt.Sprintf("%s(%d)", base, hdr.Size))
			continue
		}
		minFree := getMinFreeScratchBytes()
		if diskTracker != nil {
			if _, qErr := diskTracker.Check(); qErr != nil {
				return fmt.Errorf("scratch disk kotası aşıldı (%s): %w", base, qErr)
			}
		} else {
			if _, qErr := jobs.CheckDiskQuota(workDir, minFree); qErr != nil {
				return fmt.Errorf("scratch disk kotası aşıldı (%s): %w", base, qErr)
			}
		}
		targetPath := filepath.Join(workDir, base)
		out, err := os.Create(targetPath)
		if err != nil {
			return err
		}
		createdFiles = append(createdFiles, targetPath)

		var qw io.Writer
		if diskTracker != nil {
			qw = jobs.NewQuotaCheckingWriterWithTracker(out, diskTracker)
		} else {
			qw = jobs.NewQuotaCheckingWriter(out, workDir, minFree)
		}
		if _, err := io.Copy(qw, tr); err != nil {
			out.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%s yazma hatası: %w", base, err)
		}
		out.Close()
		extracted++
	}
	if cmd != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := cmd.Wait(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("gpg decrypt hatası (shared secret yanlış olabilir): %w", err)
		}
		// gpg exits 0 for plain literal data too; the files extracted above are removed by the deferred cleanup when this fails.
		if err := status.Verify(); err != nil {
			return err
		}
	}
	if len(skippedEntries) > 0 {
		log.Printf("[restore] %d files in the archive that were NOT LOADED (name(bytes)): %s", len(skippedEntries), strings.Join(skippedEntries, " "))
	}
	if extracted == 0 {
		return fmt.Errorf("arşivde beklenen GDM tablespace veya veri dosyaları bulunamadı")
	}
	return nil
}

func openRestoreMySQL() (*sql.DB, error) {
	db, err := sql.Open("mysql", guardiumRestoreMySQLDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("restore MySQL sunucusuna bağlanılamadı (servis ayakta mı?): %w", err)
	}
	return db, nil
}

func ensureRestoreSchema(db *sql.DB) error {
	if _, err := db.Exec(guardiumRestoreDDL); err != nil {
		return err
	}
	for _, t := range guardiumRestoreTables {
		stmt := fmt.Sprintf(guardiumRestoreTableDDL, t, guardiumRestoreColumns[t])
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("%s oluşturulamadı: %w", t, err)
		}
	}
	return nil
}

func getTableEngine(ctx context.Context, db *sql.DB, schema, table string) string {
	var engine sql.NullString
	_ = db.QueryRowContext(ctx, "SELECT ENGINE FROM information_schema.tables WHERE TABLE_SCHEMA=? AND TABLE_NAME=?", schema, table).Scan(&engine)
	return engine.String
}

// archiveMemberWanted: whether a file in the archive is extracted to the working directory: all InnoDB table files (.ibd/.cfg),
// all MyISAM data files (.MYD) and the schema file. In old (MyISAM) archives the .MYD of all tables is extracted too: those other than the core 6 tables
// (GDM_EXCEPTION, GUARD_USER_LOGIN, GDM_CONSTRUCT, MESSAGE, AGG_EXPORT_INFO ...) used to be skipped (2026-11-17 lab:
// in the 102 archives of collector2 only 6 tables were in the mirror). The .frm is extracted too: in old MyISAM archives without a schema the table definition is only there
// (internal/mysqlfrm, 2.0.101 E9). .MYI is not needed (the index is rebuilt with REPAIR).
func archiveMemberWanted(base string) bool {
	if base == "tmp_db_schema.sql" {
		return true
	}
	return strings.HasSuffix(base, ".ibd") || strings.HasSuffix(base, ".cfg") || strings.HasSuffix(base, ".MYD") || strings.HasSuffix(base, ".frm")
}

// importTablespaces copies the extracted .ibd or .MYD files into the shared MySQL
// datadir and imports them. Handles both modern InnoDB (.ibd) and older MyISAM (.MYD) archives.
func importTablespaces(ctx context.Context, db *sql.DB, workDir string) error {
	dataDir := filepath.Join(guardiumRestoreMySQLDataDir(), "AGG_TMP")
	if err := os.MkdirAll(dataDir, 0750); err != nil {
		return err
	}
	for _, t := range guardiumRestoreTables {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		os.Remove(filepath.Join(dataDir, t+".cfg"))

		srcIbd := filepath.Join(workDir, t+".ibd")
		srcMyd := filepath.Join(workDir, t+".MYD")

		hasIbd := false
		if _, err := os.Stat(srcIbd); err == nil {
			hasIbd = true
		}
		hasMyd := false
		if _, err := os.Stat(srcMyd); err == nil {
			hasMyd = true
		}

		if !hasIbd && !hasMyd {
			// A partition-only archive has no base tablespace. Never reuse rows or
			// columns left in this staging table by the previous archive.
			if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+t); err != nil {
				return fmt.Errorf("%s eski staging tablosu temizlenemedi: %w", t, err)
			}
			_ = os.Remove(filepath.Join(dataDir, t+".ibd"))
			_ = os.Remove(filepath.Join(dataDir, t+".cfg"))
			stmt := fmt.Sprintf(guardiumRestoreTableDDL, t, guardiumRestoreColumns[t])
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s staging tablosu oluşturulamadı: %w", t, err)
			}
			continue
		}

		if hasMyd {
			// MyISAM flow
			curEngine := getTableEngine(ctx, db, "AGG_TMP", t)
			if !strings.EqualFold(curEngine, "MyISAM") {
				_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+t)
				ddl := fmt.Sprintf("CREATE TABLE AGG_TMP.%s (%s) ENGINE=MyISAM DEFAULT CHARSET=utf8mb3", t, guardiumRestoreColumns[t])
				if _, err := db.ExecContext(ctx, ddl); err != nil {
					return fmt.Errorf("%s MyISAM tablosu oluşturulamadı: %w", t, err)
				}
			}
			dstMyd := filepath.Join(dataDir, t+".MYD")
			dstMyi := filepath.Join(dataDir, t+".MYI")
			os.Remove(dstMyi)
			if err := copyFileWithContext(ctx, srcMyd, dstMyd); err != nil {
				return fmt.Errorf("%s MYD kopyalanamadı: %w", t, err)
			}
			if err := os.Chown(dstMyd, 999, 999); err != nil {
				fmt.Printf("chown uyarısı (%s): %v\n", dstMyd, err)
			}
			os.Chmod(dstMyd, 0660)

			if _, err := db.ExecContext(ctx, "FLUSH TABLES AGG_TMP."+t); err != nil {
				return fmt.Errorf("%s FLUSH hatası: %w", t, err)
			}
			var tblName, op, msgType, msgText string
			_ = db.QueryRowContext(ctx, "REPAIR TABLE AGG_TMP."+t+" USE_FRM").Scan(&tblName, &op, &msgType, &msgText)
		} else {
			// InnoDB flow: always recreate the staging table cleanly
			// so that because of earlier failed or half-finished imports the table does not stay locked in the "Tablespace has been discarded" (Error 1814)
			// or mismatched tablespace ID state.
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+t)
			// Clean up orphaned .ibd and .cfg files that are not in the MySQL Data Dictionary but remain on disk
			// Otherwise CREATE TABLE gives the "Error 1813: Tablespace exists" error!
			_ = os.Remove(filepath.Join(dataDir, t+".ibd"))
			_ = os.Remove(filepath.Join(dataDir, t+".cfg"))

			stmt := fmt.Sprintf(guardiumRestoreTableDDL, t, guardiumRestoreColumns[t])
			sourceDDLUsed := false
			if _, schemaErr := os.Stat(filepath.Join(workDir, "tmp_db_schema.sql")); schemaErr == nil {
				if sourceDDL, ddlErr := archiveCreateTableStmt(filepath.Join(workDir, "tmp_db_schema.sql"), t); ddlErr == nil {
					stmt = strings.Replace(sourceDDL, "CREATE TABLE `"+t+"`", "CREATE TABLE AGG_TMP.`"+t+"`", 1)
					sourceDDLUsed = true
				}
			}
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s oluşturulamadı: %w", t, err)
			}

			if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP."+t+" DISCARD TABLESPACE"); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("%s DISCARD hatası: %w", t, err)
			}
			dst := filepath.Join(dataDir, t+".ibd")
			if err := copyFileWithContext(ctx, srcIbd, dst); err != nil {
				return fmt.Errorf("%s kopyalanamadı: %w", t, err)
			}
			if err := os.Chown(dst, 999, 999); err != nil {
				fmt.Printf("chown uyarısı (%s): %v\n", dst, err)
			}
			os.Chmod(dst, 0640)

			// If the archive has the table's .cfg metadata file, copy it to the MySQL datadir
			srcCfg := filepath.Join(workDir, t+".cfg")
			dstCfg := filepath.Join(dataDir, t+".cfg")
			cfgCopied := false
			if _, err := os.Stat(srcCfg); err == nil {
				if err := copyFileWithContext(ctx, srcCfg, dstCfg); err != nil {
					return fmt.Errorf("%s cfg kopyalanamadı: %w", t, err)
				}
				_ = os.Chown(dstCfg, 999, 999)
				_ = os.Chmod(dstCfg, 0640)
				cfgCopied = true
			}

			if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP."+t+" IMPORT TABLESPACE"); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// Some Guardium exports retain a stale OBJECT_NAME max_prefix in
				// GDM_OBJECT.cfg even though the archive's own DDL has no such index.
				// Only this observed mismatch may retry without the cfg metadata.
				if t != "GDM_OBJECT" || !sourceDDLUsed || !cfgCopied ||
					!strings.Contains(err.Error(), "Column OBJECT_NAME max prefix mismatch") {
					return fmt.Errorf("%s IMPORT hatası: %w", t, err)
				}
				if removeErr := os.Remove(dstCfg); removeErr != nil {
					return fmt.Errorf("%s cfg kaldırılamadı: %w", t, removeErr)
				}
				if _, retryErr := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.GDM_OBJECT IMPORT TABLESPACE"); retryErr != nil {
					return fmt.Errorf("%s cfg olmadan IMPORT hatası: %w (ilk hata: %v)", t, retryErr, err)
				}
				var tableName, operation, messageType, messageText string
				if checkErr := db.QueryRowContext(ctx, "CHECK TABLE AGG_TMP.GDM_OBJECT").Scan(&tableName, &operation, &messageType, &messageText); checkErr != nil {
					return fmt.Errorf("%s import doğrulaması başarısız: %w", t, checkErr)
				}
				if messageType != "status" || messageText != "OK" {
					return fmt.Errorf("%s import doğrulaması başarısız: %s", t, messageText)
				}
				var rowCount uint64
				if countErr := db.QueryRowContext(ctx, "SELECT count(*) FROM AGG_TMP.GDM_OBJECT").Scan(&rowCount); countErr != nil {
					return fmt.Errorf("%s satırları okunamadı: %w", t, countErr)
				}
				log.Printf("[restore] %s: archive cfg max_prefix mismatch; the import was verified with the source DDL without cfg (%d rows)", t, rowCount)
			}
		}
	}

	// Partitioned MyISAM members (e.g. GDM_SESSION_1.MYD)
	myisamMembers, _ := filepath.Glob(filepath.Join(workDir, "GDM_*_[0-9]*.MYD"))
	for _, mSrc := range myisamMembers {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		baseFileName := filepath.Base(mSrc)
		mTable := strings.TrimSuffix(baseFileName, ".MYD")
		// The name comes from the archive and is used as a table name in SQL below: only the real member form (GDM_<TABLE>_<n>,
		// letters/underscores/digits) is accepted, like the .ibd member path does. A crafted name such as
		// "GDM_SESSION_2,mysql.db" or "GDM_SESSION_1 SELECT * FROM mysql.user #" would otherwise be executed as SQL.
		if !myisamPartMemberName.MatchString(mTable) {
			log.Printf("[restore] the MyISAM partition member name in the archive is invalid, skipped: %q", baseFileName)
			continue
		}
		idx := strings.LastIndex(mTable, "_")
		if idx <= 0 {
			continue
		}
		baseTable := mTable[:idx]
		if !guardiumRestoreTableSet[baseTable] {
			continue
		}
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+mTable)
		if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE TABLE AGG_TMP.%s LIKE AGG_TMP.%s", mTable, baseTable)); err != nil {
			return fmt.Errorf("%s MyISAM bölüm tablosu oluşturulamadı: %w", mTable, err)
		}
		dstMyd := filepath.Join(dataDir, mTable+".MYD")
		dstMyi := filepath.Join(dataDir, mTable+".MYI")
		os.Remove(dstMyi)
		if err := copyFileWithContext(ctx, mSrc, dstMyd); err != nil {
			return fmt.Errorf("%s MyISAM bölüm verisi kopyalanamadı: %w", mTable, err)
		}
		_ = os.Chown(dstMyd, 999, 999)
		os.Chmod(dstMyd, 0660)
		if _, err := db.ExecContext(ctx, "FLUSH TABLES AGG_TMP."+mTable); err != nil {
			return fmt.Errorf("%s MyISAM FLUSH hatası: %w", mTable, err)
		}
		var tblName, op, msgType, msgText string
		_ = db.QueryRowContext(ctx, "REPAIR TABLE AGG_TMP."+mTable+" USE_FRM").Scan(&tblName, &op, &msgType, &msgText)
		if _, err := db.ExecContext(ctx, fmt.Sprintf("INSERT INTO AGG_TMP.%s SELECT * FROM AGG_TMP.%s", baseTable, mTable)); err != nil {
			return fmt.Errorf("%s MyISAM bölüm satırları birleştirilemedi: %w", mTable, err)
		}
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+mTable); err != nil {
			return fmt.Errorf("%s MyISAM bölüm tablosu temizlenemedi: %w", mTable, err)
		}
	}

	// Partitioned members (cm1 archives: GDM_SESSION__0.ibd ...). They
	// carry a clustered PK layout, so they get their own table created from
	// the archive's tmp_db_schema.sql and are imported WITH the .cfg file;
	// importing them into the index-free plain table crashes mysqld.
	members, err := filepath.Glob(filepath.Join(workDir, "GDM_*__*.ibd"))
	if err != nil {
		return err
	}
	// Also add the partition members with a single underscore (GDM_SESSION_1.ibd etc.) in old v11 archives
	if singleUnderMembers, _ := filepath.Glob(filepath.Join(workDir, "GDM_*_[0-9]*.ibd")); len(singleUnderMembers) > 0 {
		for _, sm := range singleUnderMembers {
			bName := filepath.Base(sm)
			if !strings.Contains(bName, "__") {
				members = append(members, sm)
			}
		}
	}
	importedAccess := false
	for _, src := range members {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := strings.TrimSuffix(filepath.Base(src), ".ibd")
		var base string
		if idx := strings.Index(name, "__"); idx > 0 {
			base = name[:idx]
		} else if idx := strings.LastIndex(name, "_"); idx > 0 {
			base = name[:idx]
		}
		if !guardiumRestoreTableSet[base] {
			continue
		}
		if !guardiumPartitionMemberName.MatchString(name) {
			// The member name comes from the file name in the archive and enters MySQL statements as an identifier: only the archive's real partition name form (GDM_ACCESS__0, GDM_SESSION_1 ...) is accepted.
			fmt.Printf("[restore] geçersiz bölüm üyesi adı atlandı: %q\n", name)
			continue
		}
		if err := importPartitionTablespace(ctx, db, workDir, dataDir, name, base); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if base == "GDM_ACCESS" {
			importedAccess = true
		}
	}

	// Fold this file's access rows into the persistent dimension. ACCESS_ID is
	// a content hash (client/server/db tuple) stable across days, so sessions
	// from later archives can resolve entity fields against rows first seen in
	// earlier ones - mirroring the appliance's incremental archive behavior.
	if _, err := db.Exec(guardiumAccessDimDDL); err != nil {
		return fmt.Errorf("GDM_ACCESS_DIM oluşturulamadı: %w", err)
	}
	if err := foldAccessIntoDim(db, "GDM_ACCESS"); err != nil {
		return err
	}
	if importedAccess {
		if err := foldAccessIntoDim(db, "GDM_ACCESS__0"); err != nil {
			return err
		}
	}

	// Persistent session->access map so the post-run backfill can resolve
	// entity fields for rows whose ACCESS_ID only entered the dimension with a
	// later archive (enrichment at write time is not retroactive on its own).
	if _, err := db.Exec(guardiumSessionMapDDL); err != nil {
		return fmt.Errorf("GDM_SESSION_MAP oluşturulamadı: %w", err)
	}
	// maps deployed before port/session-end tracking lack the newer columns
	mapEnsureCols := []struct{ name, ddl string }{
		{"CLIENT_PORT", "varchar(30) NOT NULL DEFAULT ''"},
		{"SERVER_PORT", "varchar(10) NOT NULL DEFAULT ''"},
		{"SESSION_END", "datetime DEFAULT NULL"},
		{"IGNORED_FLAG", "varchar(3) NOT NULL DEFAULT ''"},
		{"SERVER_TYPE", "varchar(30) NOT NULL DEFAULT ''"},
		{"SESSION_START_MILLIS", "varchar(30) NOT NULL DEFAULT ''"},
		{"PROCESS_ID", "varchar(255) NOT NULL DEFAULT ''"},
		{"UID_CHAIN_COMPRESSED", "mediumtext"},
	}
	if cols, cErr := tableColumns(db, "GDM_SESSION_MAP"); cErr == nil {
		existing := make(map[string]bool, len(cols))
		for _, c := range cols {
			existing[c] = true
		}
		for _, ec := range mapEnsureCols {
			if existing[ec.name] {
				continue
			}
			if _, aErr := db.Exec("ALTER TABLE AGG_TMP.GDM_SESSION_MAP ADD COLUMN " + ec.name + " " + ec.ddl); aErr != nil {
				return fmt.Errorf("GDM_SESSION_MAP %s sütunu eklenemedi: %w", ec.name, aErr)
			}
		}
	}
	if _, err := db.Exec(`INSERT IGNORE INTO AGG_TMP.GDM_SESSION_MAP (SESSION_ID, ACCESS_ID, DB_NAME, SENDER_IP, SESSION_START, CLIENT_PORT, SERVER_PORT, SESSION_END, IGNORED_FLAG, SESSION_START_MILLIS, PROCESS_ID, UID_CHAIN_COMPRESSED)
		SELECT SESSION_ID, ACCESS_ID, DB_NAME, SENDER_IP, SESSION_START, CLIENT_PORT, SERVER_PORT, SESSION_END, IGNORED_FLAG, MILLIS, PROCESS_ID, UID_CHAIN_COMPRESSED FROM AGG_TMP.GDM_SESSION
		WHERE SESSION_ID IS NOT NULL AND SESSION_ID <> 0 AND ACCESS_ID <> ''`); err != nil {
		return fmt.Errorf("GDM_SESSION_MAP birleştirme hatası: %w", err)
	}
	return nil
}

// guardiumPartitionMemberName: the archive's real partition member name form (the same as partMember in extraction).
var guardiumPartitionMemberName = regexp.MustCompile(`^GDM_[A-Z_]+_{1,2}[0-9]+$`)

// mysqlQuoteColumns turns MySQL column names into a backtick-quoted, comma-separated list (backticks are doubled).
func mysqlQuoteColumns(cols []string) string {
	quoted := make([]string, len(cols))
	for i, col := range cols {
		quoted[i] = "`" + strings.ReplaceAll(col, "`", "``") + "`"
	}
	return strings.Join(quoted, ", ")
}

// deleteDBSQLRowsWithoutClient deletes the DB_SQL rows with an empty client address that belong to the given session ids (before enriched copies are rewritten). Session ids are stored
// EVENT data (it comes from syslog/LEEF, Filebeat, cloud audit or Guardium REST; attacker-influenced): it is NEVER concatenated into the SQL text, it is passed as a parameter bound in chunks.
// (It used to be concatenated as "'" + id + "'": an id containing a quote could widen the condition and delete all rows in the table.)
func (gm *GuardiumManager) deleteDBSQLRowsWithoutClient(ctx context.Context, sessionIDs []string) error {
	const chunk = 500
	for i := 0; i < len(sessionIDs); i += chunk {
		end := i + chunk
		if end > len(sessionIDs) {
			end = len(sessionIDs)
		}
		bumpTableGen() // before the mutation (coldtier_tableread.go)
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE client_ip = '' AND request_type = 'DB_SQL' AND session_id IN (?)", sessionIDs[i:end]); err != nil {
			return err
		}
	}
	return nil
}

// foldAccessIntoDim merges rows of an imported GDM_ACCESS variant into the
// persistent dimension, keyed by ACCESS_ID. Missing tables are a no-op.
func foldAccessIntoDim(db *sql.DB, table string) error {
	var n int
	if err := db.QueryRow("SELECT count(*) FROM information_schema.tables WHERE TABLE_SCHEMA='AGG_TMP' AND TABLE_NAME=?", table).Scan(&n); err != nil || n == 0 {
		return nil
	}
	cols, err := tableColumns(db, table)
	if err != nil {
		return err
	}
	colList := mysqlQuoteColumns(cols) // column names come from the archive's own DDL: backticks are doubled
	if _, err := db.Exec("INSERT INTO AGG_TMP.GDM_ACCESS_DIM (" + colList + ") SELECT " + colList +
		" FROM AGG_TMP." + table +
		" WHERE NOT EXISTS (SELECT 1 FROM AGG_TMP.GDM_ACCESS_DIM d WHERE d.ACCESS_ID = AGG_TMP." + table + ".ACCESS_ID)"); err != nil {
		return fmt.Errorf("GDM_ACCESS_DIM birleştirme hatası (%s): %w", table, err)
	}
	return nil
}

// importPartitionTablespace imports one GDM_*__N tablespace member under its
// real DDL (parsed from the archive's tmp_db_schema.sql) and folds its rows
// into the plain base table the transform reads.
func importPartitionTablespace(ctx context.Context, db *sql.DB, workDir, dataDir, name, base string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The name comes from the file name in the archive and enters the MySQL statements/file paths below as an identifier (second line of defense; the caller validates too).
	if !guardiumPartitionMemberName.MatchString(name) || !guardiumRestoreTableSet[base] {
		return fmt.Errorf("geçersiz bölüm üyesi adı %q", name)
	}
	stmt, err := archiveCreateTableStmt(filepath.Join(workDir, "tmp_db_schema.sql"), name)
	if err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP."+name)
	_ = os.Remove(filepath.Join(dataDir, name+".ibd"))
	_ = os.Remove(filepath.Join(dataDir, name+".cfg"))
	if _, err := db.ExecContext(ctx, strings.Replace(stmt, "CREATE TABLE `"+name+"`", "CREATE TABLE IF NOT EXISTS AGG_TMP.`"+name+"`", 1)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("DDL çalıştırılamadı: %w", err)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP."+name+" DISCARD TABLESPACE"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("DISCARD hatası: %w", err)
	}
	ibd := filepath.Join(dataDir, name+".ibd")
	if err := copyFileWithContext(ctx, filepath.Join(workDir, name+".ibd"), ibd); err != nil {
		return fmt.Errorf(".ibd kopyalanamadı: %w", err)
	}
	// partitioned layout needs its .cfg; a cfg-less import segfaults mysqld
	cfg, err := os.ReadFile(filepath.Join(workDir, name+".cfg"))
	if err != nil {
		return fmt.Errorf(".cfg eksik (arşiv bozuk?): %w", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, name+".cfg"), cfg, 0640); err != nil {
		return err
	}
	for _, f := range []string{ibd, filepath.Join(dataDir, name+".cfg")} {
		if err := os.Chown(f, 999, 999); err != nil {
			fmt.Printf("chown uyarısı (%s): %v\n", f, err)
		}
		os.Chmod(f, 0640)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP."+name+" IMPORT TABLESPACE"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("IMPORT hatası: %w", err)
	}

	cols, err := alignRestoreTableColumns(ctx, db, base, name)
	if err != nil {
		return err
	}
	quotedCols := make([]string, len(cols))
	for i, col := range cols {
		quotedCols[i] = "`" + strings.ReplaceAll(col, "`", "``") + "`"
	}
	colList := strings.Join(quotedCols, ", ")
	if _, err := db.ExecContext(ctx, "INSERT INTO AGG_TMP."+base+" ("+colList+") SELECT "+colList+" FROM AGG_TMP."+name); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("satırlar %s tablosuna aktarılamadı: %w", base, err)
	}
	return nil
}

// alignRestoreTableColumns preserves fields introduced in newer Guardium
// archives before copying partition rows into the index-free staging table.
// SHOW CREATE TABLE supplies MySQL's complete column definition, including
// defaults and collation; a guessed type would silently change archive data.
func alignRestoreTableColumns(ctx context.Context, db *sql.DB, base, member string) ([]string, error) {
	sourceCols, err := tableColumns(db, member)
	if err != nil {
		return nil, err
	}
	if len(sourceCols) == 0 {
		return nil, fmt.Errorf("%s sütunları okunamadı", member)
	}
	baseCols, err := tableColumns(db, base)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(baseCols))
	for _, col := range baseCols {
		existing[col] = true
	}
	missing := make([]string, 0)
	for _, col := range sourceCols {
		if !existing[col] {
			missing = append(missing, col)
		}
	}
	if len(missing) == 0 {
		return sourceCols, nil
	}
	var tableName, createStmt string
	if err := db.QueryRowContext(ctx, "SHOW CREATE TABLE AGG_TMP.`"+strings.ReplaceAll(member, "`", "``")+"`").Scan(&tableName, &createStmt); err != nil {
		return nil, fmt.Errorf("%s kaynak DDL okunamadı: %w", member, err)
	}
	for _, col := range missing {
		prefix := "`" + strings.ReplaceAll(col, "`", "``") + "` "
		definition := ""
		for _, line := range strings.Split(createStmt, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, prefix) {
				definition = strings.TrimSuffix(line, ",")
				break
			}
		}
		if definition == "" {
			return nil, fmt.Errorf("%s sütunu kaynak DDL'de bulunamadı (%s)", col, member)
		}
		if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.`"+strings.ReplaceAll(base, "`", "``")+"` ADD COLUMN "+definition); err != nil {
			return nil, fmt.Errorf("%s sütunu %s tablosuna eklenemedi: %w", col, base, err)
		}
		log.Printf("[restore] %s: archive column %s added to the staging table", base, col)
	}
	return sourceCols, nil
}

// archiveCreateTableStmt pulls the exact CREATE TABLE statement for table from
// the archive's own schema dump, so partitioned imports pass .cfg validation.
func archiveCreateTableStmt(schemaPath, table string) (string, error) {
	f, err := os.Open(schemaPath)
	if err != nil {
		return "", fmt.Errorf("tmp_db_schema.sql okunamadı: %w", err)
	}
	defer f.Close()
	const maxSchemaBytes = 16 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSchemaBytes+1))
	if err != nil || len(data) > maxSchemaBytes {
		return "", fmt.Errorf("archive schema unreadable or exceeds 16 MiB")
	}
	re := regexp.MustCompile("(?s)CREATE TABLE `" + regexp.QuoteMeta(table) + "` \\(.*?\\)\\s*ENGINE[^;]*;")
	m := re.FindString(string(data))
	if m == "" {
		return "", fmt.Errorf("%s için DDL bulunamadı (tmp_db_schema.sql)", table)
	}
	return safeArchiveCreateTable(strings.TrimSuffix(m, ";"), table)
}

func tableColumns(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query("SELECT COLUMN_NAME FROM information_schema.columns WHERE TABLE_SCHEMA='AGG_TMP' AND TABLE_NAME=? ORDER BY ORDINAL_POSITION", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make([]string, 0, 40)
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, nil
}

func copyFileWithContext(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, 1024*1024)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		nr, rerr := in.Read(buf)
		if nr > 0 {
			nw, werr := out.Write(buf[:nr])
			if werr != nil {
				return werr
			}
			if nr != nw {
				return io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return rerr
		}
	}
	return nil
}

func ns(s sql.NullString) string {
	if !s.Valid {
		return ""
	}
	return s.String
}

func nt(t sql.NullTime) string {
	if !t.Valid || t.Time.IsZero() {
		return ""
	}
	return t.Time.UTC().Format("2006-01-02 15:04:05")
}

func boolStr(v sql.NullInt64) string {
	if !v.Valid {
		return ""
	}
	if v.Int64 == 0 {
		return "FALSE"
	}
	return "TRUE"
}

// ignoredFlagText turns the GDM_SESSION.IGNORED_FLAG text (from the map) into the report value: empty -> ", 0 -> No, other -> Yes. If it is already Yes/No it is kept as is.
func ignoredFlagText(v string) string {
	switch strings.TrimSpace(v) {
	case "":
		return ""
	case "Yes", "No":
		return v
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n == 0 {
		return "No"
	}
	return "Yes"
}

// yesNoStr matches the live report's "Session Ignored" values ("Yes"/"No").
func yesNoStr(v sql.NullInt64) string {
	if !v.Valid {
		return ""
	}
	if v.Int64 == 0 {
		return "No"
	}
	return "Yes"
}

func fmtInt64(v sql.NullInt64) string {
	if !v.Valid || v.Int64 < 0 {
		return ""
	}
	return strconv.FormatInt(v.Int64, 10)
}

// recordsAffectedUnset is the case where Records Affected was never in the source (NULL); it is distinct from Guardium's own -1.
const recordsAffectedUnset int64 = math.MinInt64

// fmtRecordsAffected writes Records Affected as in the Guardium report: every value including -1 is text, only NULL is empty.
func fmtRecordsAffected(v int64) string {
	if v == recordsAffectedUnset {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

func fmtIntVal(v int64) string {
	if v < 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

type RestoredSessionInfo struct {
	CachedSessionInfo
	SessionID   string
	HasSQL      bool
	CollectorID int64 // GDM_SESSION.COLLECTOR_ID (log_id key)
	AccessID    string
	OriginalTZ  string
	GID         string
	StartUnix   int64 // GDM_SESSION.SESSION_START (log_id key)
}

func (s *RestoredSessionInfo) toSessionMap() map[string]interface{} {
	return map[string]interface{}{
		"Session Id":           s.SessionID,
		"Session Start":        s.SessionStart,
		"Session End":          s.SessionEnd,
		"Session Ignored":      s.SessionIgnored,
		"Sender IP":            s.SenderIP,
		"Database Name":        s.DBName,
		"Uid Chain":            s.UIDChain,
		"Login Succeeded":      s.LoginSucceeded,
		"Client IP":            s.ClientIP,
		"Server IP":            s.ServerIP,
		"DB User Name":         s.DBUser,
		"OS User":              s.OSUser,
		"Source Program":       s.SourceProgram,
		"Service Name":         s.ServiceName,
		"Client Host Name":     s.ClientHostname,
		"Client Port":          s.ClientPort,
		"Server Port":          s.ServerPort,
		"Server Type":          s.ServerType,
		"Session Start Mills":  s.SessionStartMills,
		"Process ID":           s.ProcessID,
		"Compressed Uid Chain": s.CompressedUIDChain,
		"DB Protocol":          s.DBProtocol,
		"DB Protocol Version":  s.DBProtocolVersion,
		"Network Protocol":     s.NetworkProtocol,
		"Server Host Name":     s.ServerHostname,
		"Client MAC":           s.ClientMAC,
		"Analyzed Client IP":   s.AnalyzedClientIP,
	}
}

// streamMySQLToClickHouse reads imported Guardium tables directly from MySQL using
// a streaming cursor and batches them into ClickHouse without writing intermediate
// NDJSON files to disk. Memory consumption remains strictly bounded under ~150MB
// regardless of whether the archive is 100MB or 5GB.
func (gm *GuardiumManager) streamMySQLToClickHouse(ctx context.Context, db *sql.DB, colIP, origin string) (res restoreJobResult, retErr error) {
	if _, err := db.Exec("SET SESSION group_concat_max_len = 262144"); err != nil {
		return restoreJobResult{}, err
	}

	// 1. Load the sessions into a type-safe struct map (~15MB / 100k sessions)
	sessions := make(map[string]*RestoredSessionInfo)
	sessRows, err := db.QueryContext(ctx, `
		SELECT s.SESSION_ID, s.SESSION_START, s.SENDER_IP, s.DB_NAME, s.LOGIN_SUCCEEDED, s.UID_CHAIN,
		       a.CLIENT_IP, a.SERVER_IP, a.DB_USER, a.OS_USER, a.SOURCE_PROGRAM, a.SERVICE_NAME, a.CLIENT_HOSTNAME,
		       s.CLIENT_PORT, s.SERVER_PORT, s.SESSION_END, s.IGNORED_FLAG, COALESCE(a.SERVER_TYPE, ''),
		       s.MILLIS, s.PROCESS_ID, s.UID_CHAIN_COMPRESSED,
		       a.DB_PROTOCOL, a.DB_PROTOCOL_VERSION, a.NET_PROTOCOL, a.SERVER_HOSTNAME, a.CLIENT_MAC, a.ANALYZED_CLIENT_IP,
		       s.TIMESTAMP, s.COLLECTOR_ID, s.ACCESS_ID, s.ORIGINAL_TIMEZONE, s.G_ID
		FROM AGG_TMP.GDM_SESSION s
		LEFT JOIN AGG_TMP.GDM_ACCESS_DIM a ON a.ACCESS_ID = s.ACCESS_ID`)
	if err != nil {
		return restoreJobResult{}, fmt.Errorf("sessions sorgusu: %w", err)
	}

	for sessRows.Next() {
		var sid sql.NullInt64
		var start, endT, createdAt sql.NullTime
		var sender, dbName, uidChain sql.NullString
		var loginOK, ignFlag sql.NullInt64
		var cip, sip, dbu, osu, prog, svc, chost, cport, sport, stype sql.NullString
		var millis, sessCollector sql.NullInt64
		var sessAccessID, sessTZ, sessGID sql.NullString
		var pid, uidComp, dbProto, dbProtoVer, netProto, sHost, cMac, analyzedIP sql.NullString
		if err := sessRows.Scan(&sid, &start, &sender, &dbName, &loginOK, &uidChain, &cip, &sip, &dbu, &osu, &prog, &svc, &chost, &cport, &sport, &endT, &ignFlag, &stype, &millis, &pid, &uidComp, &dbProto, &dbProtoVer, &netProto, &sHost, &cMac, &analyzedIP, &createdAt, &sessCollector, &sessAccessID, &sessTZ, &sessGID); err != nil {
			sessRows.Close()
			return restoreJobResult{}, err
		}
		sidStr := fmt.Sprintf("%d", sid.Int64)
		sInfo := &RestoredSessionInfo{
			SessionID: sidStr,
			CachedSessionInfo: CachedSessionInfo{
				ClientIP:           ns(cip),
				ServerIP:           ns(sip),
				SenderIP:           ns(sender),
				ClientPort:         ns(cport),
				ServerPort:         ns(sport),
				ServerType:         ns(stype),
				DBUser:             ns(dbu),
				DBName:             ns(dbName),
				ServiceName:        ns(svc),
				SourceProgram:      ns(prog),
				OSUser:             ns(osu),
				ClientHostname:     ns(chost),
				UIDChain:           ns(uidChain),
				SessionStart:       nt(start),
				SessionEnd:         nt(endT),
				SessionTimestamp:   nt(createdAt),
				SessionIgnored:     yesNoStr(ignFlag),
				LoginSucceeded:     boolStr(loginOK),
				SessionStartMills:  fmtInt64(millis),
				ProcessID:          ns(pid),
				CompressedUIDChain: ns(uidComp),
				DBProtocol:         ns(dbProto),
				DBProtocolVersion:  ns(dbProtoVer),
				NetworkProtocol:    ns(netProto),
				ServerHostname:     ns(sHost),
				ClientMAC:          ns(cMac),
				AnalyzedClientIP:   ns(analyzedIP),
			},
		}
		sInfo.CollectorID = sessCollector.Int64
		sInfo.AccessID = ns(sessAccessID)
		sInfo.OriginalTZ = ns(sessTZ)
		sInfo.GID = ns(sessGID)
		if start.Valid {
			sInfo.StartUnix = start.Time.Unix()
		}
		sessions[sidStr] = sInfo
		cacheSessionInfo(colIP, sidStr, &sInfo.CachedSessionInfo)
	}
	if err := sessRows.Err(); err != nil {
		sessRows.Close()
		return restoreJobResult{}, fmt.Errorf("GDM_SESSION okuma tamamlanamadı: %w", err)
	}
	sessRows.Close()
	totalSessions := uint64(len(sessions))

	// 2. Check and pre-fetch the orphaned (cross-day) SQL sessions
	orphanRows, err := db.QueryContext(ctx, `
		SELECT DISTINCT ct.SESSION_ID
		FROM AGG_TMP.GDM_CONSTRUCT_TEXT ct
		LEFT JOIN AGG_TMP.GDM_SESSION s ON s.SESSION_ID = ct.SESSION_ID
		WHERE s.SESSION_ID IS NULL AND ct.SESSION_ID IS NOT NULL`)
	if err != nil {
		return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_TEXT yetim oturum sorgusu: %w", err)
	}
	{
		var missingOrphans []string
		for orphanRows.Next() {
			var osid sql.NullInt64
			if err := orphanRows.Scan(&osid); err != nil {
				orphanRows.Close()
				return restoreJobResult{}, fmt.Errorf("yetim oturum satırı okunamadı: %w", err)
			}
			if osid.Valid {
				osidStr := fmt.Sprintf("%d", osid.Int64)
				if cached := getCachedSessionInfo(colIP, osidStr); cached != nil && cached.ClientIP != "" {
					sessions[osidStr] = &RestoredSessionInfo{
						SessionID:         osidStr,
						CachedSessionInfo: *cached,
					}
				} else {
					missingOrphans = append(missingOrphans, osidStr)
				}
			}
		}
		if err := orphanRows.Err(); err != nil {
			orphanRows.Close()
			return restoreJobResult{}, fmt.Errorf("yetim oturum okuması tamamlanamadı: %w", err)
		}
		orphanRows.Close()

		for i := 0; i < len(missingOrphans); i += 5000 {
			end := i + 5000
			if end > len(missingOrphans) {
				end = len(missingOrphans)
			}
			chunk := missingOrphans[i:end]
			iRows, iErr := gm.Repo.Conn.Query(ctx, `
				SELECT session_id, client_ip, server_ip, sender_ip, client_port, server_port, server_type, db_user, db_name, service_name, source_program, os_user, client_hostname, uid_chain, session_start, session_end, session_ignored,
					session_start_mills, process_id, compressed_uid_chain, db_protocol, db_protocol_version, network_protocol, server_hostname, client_mac, analyzed_client_ip
				FROM global_db_activity_logs
				WHERE session_id IN (?) AND log_source = ? AND client_ip != ''`, chunk, "guardium:"+colIP)
			if iErr == nil {
				for iRows.Next() {
					var sid string
					si := &RestoredSessionInfo{}
					if sErr := iRows.Scan(&sid, &si.ClientIP, &si.ServerIP, &si.SenderIP, &si.ClientPort, &si.ServerPort, &si.ServerType, &si.DBUser, &si.DBName, &si.ServiceName, &si.SourceProgram, &si.OSUser, &si.ClientHostname, &si.UIDChain, &si.SessionStart, &si.SessionEnd, &si.SessionIgnored,
						&si.SessionStartMills, &si.ProcessID, &si.CompressedUIDChain, &si.DBProtocol, &si.DBProtocolVersion, &si.NetworkProtocol, &si.ServerHostname, &si.ClientMAC, &si.AnalyzedClientIP); sErr == nil {
						si.SessionID = sid
						sessions[sid] = si
						cacheSessionInfo(colIP, sid, &si.CachedSessionInfo)
					}
				}
				iRows.Close()
			}
		}
	}

	// 3. Read the SQL rows with a stream cursor and push to ClickHouse in chunks of 10,000
	// Since the GDM_OBJECT and GDM_CONSTRUCT_INSTANCE tables are very small (tens/hundreds of rows)
	// they are loaded into a Go map by CONSTRUCT_ID and INSTANCE_ID; so in the 6.5M-row main query
	// the heavy unindexed LEFT JOIN and filesort disappear completely, and a pure linear streaming cursor runs.
	type objInfo struct {
		objects  string
		objTypes string
	}
	objectsByConstruct := make(map[string]objInfo)
	objRows, oErr := db.QueryContext(ctx, `
		SELECT CONSTRUCT_ID, 
		       GROUP_CONCAT(DISTINCT OBJECT_NAME ORDER BY OBJECT_NAME SEPARATOR ', ') AS objects,
		       GROUP_CONCAT(DISTINCT OBJECT_TYPE ORDER BY OBJECT_TYPE SEPARATOR ', ') AS object_types
		FROM AGG_TMP.GDM_OBJECT
		GROUP BY CONSTRUCT_ID`)
	if oErr == nil {
		for objRows.Next() {
			var cid, oNames, oTypes sql.NullString
			if err := objRows.Scan(&cid, &oNames, &oTypes); err != nil {
				objRows.Close()
				return restoreJobResult{}, fmt.Errorf("GDM_OBJECT satırı okunamadı: %w", err)
			}
			if cid.Valid {
				objectsByConstruct[cid.String] = objInfo{
					objects:  ns(oNames),
					objTypes: ns(oTypes),
				}
			}
		}
		if err := objRows.Err(); err != nil {
			objRows.Close()
			return restoreJobResult{}, fmt.Errorf("GDM_OBJECT okuma tamamlanamadı: %w", err)
		}
		objRows.Close()
	} else {
		return restoreJobResult{}, fmt.Errorf("GDM_OBJECT sorgusu: %w", oErr)
	}

	type constructInstanceInfo struct {
		recordsAffected int64
		responseLength  int64
		appUserName     string
		constructID     string
	}
	instancesByID := make(map[int64]constructInstanceInfo)
	instRows, iErr := db.QueryContext(ctx, `
		SELECT INSTANCE_ID, RECORDS_AFFECTED, RESPONSE_LENGTH, APP_USER_NAME, CONSTRUCT_ID
		FROM AGG_TMP.GDM_CONSTRUCT_INSTANCE`)
	if iErr == nil {
		for instRows.Next() {
			var iid sql.NullInt64
			var recAff, respLen sql.NullInt64
			var appUser, constrID sql.NullString
			if err := instRows.Scan(&iid, &recAff, &respLen, &appUser, &constrID); err != nil {
				instRows.Close()
				return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_INSTANCE satırı okunamadı: %w", err)
			}
			if iid.Valid {
				ra := recordsAffectedUnset
				if recAff.Valid {
					ra = recAff.Int64
				}
				instancesByID[iid.Int64] = constructInstanceInfo{
					recordsAffected: ra,
					responseLength:  respLen.Int64,
					appUserName:     ns(appUser),
					constructID:     ns(constrID),
				}
			}
		}
		if err := instRows.Err(); err != nil {
			instRows.Close()
			return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_INSTANCE okuma tamamlanamadı: %w", err)
		}
		instRows.Close()
	} else {
		return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_INSTANCE sorgusu: %w", iErr)
	}

	var totalSQLsInFile uint64
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM AGG_TMP.GDM_CONSTRUCT_TEXT").Scan(&totalSQLsInFile); err != nil {
		return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_TEXT satır sayısı okunamadı: %w", err)
	}

	progSnapshot := getRestoreProgress()
	baseSQLs := progSnapshot.TotalSQLs
	baseSessions := progSnapshot.TotalSessions

	defer func() {
		if retErr != nil {
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.TotalSQLs = baseSQLs
				p.TotalSessions = baseSessions
				p.CurrentFileSQLs = 0
			})
		}
	}()

	setRestoreProgress(func(p *GuardiumRestoreProgress) {
		p.CurrentStage = "writing"
		p.CurrentFileTotalSQLs = totalSQLsInFile
		p.CurrentFileSQLs = 0
	})
	gm.notifyRestoreStage("clickhouse_stream_start", origin)

	sqlRows, err := db.QueryContext(ctx, `
		SELECT ct.SESSION_ID, ct.FULL_SQL, ct.TIMESTAMP, ct.SUCCESS, ct.ACCESS_RULE_DESC, ct.STATEMENT_TYPE,
		       ct.RESPONSE_TIME, ct.RECORDS_AFFECTED, ct.RESPONSE_LENGTH, ct.RETURNED_DATA_COUNT,
		       ct.BIND_VARIABLES_VALUES, ct.INSTANCE_ID, ct.CONSTRUCT_TEXT_ID, ct.COLLECTOR_ID, ct.ORIGINAL_TIMEZONE
		FROM AGG_TMP.GDM_CONSTRUCT_TEXT ct`)
	if err != nil {
		return restoreJobResult{}, fmt.Errorf("full sql sorgusu: %w", err)
	}

	seenInFile := newLogIDSet()
	var capturedCHIgnored []IgnoredRecordSample
	// 50k: the duplicate check is a single query per batch; small batches
	// caused the hash table to be scanned from the start many times (see getExistingHashes).
	const batchSize = 50000
	candidates := make([]IngestRecordCandidate, 0, batchSize)
	candidateHashes := make([]string, 0, batchSize)
	// If a batch were cut only by row count, rows with large SQL texts (tens of KB/row)
	// would take a single batch to GBs and the worker would die with OOM at the cgroup limit; a byte ceiling is also set.
	candBytes := 0
	keyCollisions := 0
	srcFile, _ := ctx.Value(restoreSourceFileKey{}).(string)
	// To match a Full SQL that has no execution (GDM_CONSTRUCT_INSTANCE) with the Guardium construct by normalized text (guardium_static_meta.go).
	constructKeys := gm.loadConstructKeyIndex(ctx, colIP)
	sqlMatched := 0
	lookupState := &restoreLookupState{startedAt: time.Now(), db: db}
	lookupState.fileName, _ = ctx.Value(restoreSourceFileKey{}).(string)
	ctx = context.WithValue(ctx, restoreLookupKey{}, lookupState)
	lastProgressLog := uint64(0)

	var totalSQLs uint64
	var totalInsertedSQL int
	var totalInsertedSess int
	now := time.Now()

	for sqlRows.Next() {
		var sid sql.NullInt64
		var fullSQL, ruleDesc sql.NullString
		var ts sql.NullTime
		var ok, stType, respTime, recAff, respLen, retCount sql.NullInt64
		var bindVars sql.NullString
		var instanceID, ctTextID, ctCollector sql.NullInt64
		var ctTZ sql.NullString

		if err := sqlRows.Scan(&sid, &fullSQL, &ts, &ok, &ruleDesc, &stType, &respTime, &recAff, &respLen, &retCount, &bindVars, &instanceID, &ctTextID, &ctCollector, &ctTZ); err != nil {
			sqlRows.Close()
			return restoreJobResult{}, err
		}
		totalSQLs++

		sidStr := fmt.Sprintf("%d", sid.Int64)
		sess, hasSess := sessions[sidStr]
		rowAccessID, rowGID := "", ""
		if hasSess {
			rowAccessID, rowGID = sess.AccessID, sess.GID
		}
		if hasSess {
			sess.HasSQL = true
		}

		// STATEMENT_TYPE is not the Guardium Command entity's SQL Verb. Keep
		// the source code in the payload and leave Verb unknown.
		verb := ""
		signatureVerb := ""
		if stType.Valid {
			signatureVerb = guardiumLegacySignatureVerbs[int(stType.Int64)]
		}

		sqlTimeStr := nt(ts)
		var parsedSQLTime time.Time
		sqlMills := ""
		if ts.Valid {
			sqlTimeStr, sqlMills, parsedSQLTime = extractSQLTimestamp(nil, ts.Time.Format("2006-01-02 15:04:05"))
		}

		succeededStr := "TRUE"
		if ok.Valid && ok.Int64 == 0 {
			succeededStr = "FALSE"
		}

		// Guardium's -1 ("not applicable") is a value and is written as "-1" like in the live path; only NULL stays empty (recordsAffectedUnset).
		recAffVal := recordsAffectedUnset
		if recAff.Valid {
			recAffVal = recAff.Int64
		}
		respLenVal := int64(-1)
		if respLen.Valid {
			respLenVal = respLen.Int64
		}
		appUserStr := ""
		constrIDStr := ""

		if instanceID.Valid && instanceID.Int64 != 0 {
			if inst, exists := instancesByID[instanceID.Int64]; exists {
				if recAffVal == recordsAffectedUnset && inst.recordsAffected != recordsAffectedUnset {
					recAffVal = inst.recordsAffected
				}
				if respLenVal == -1 && inst.responseLength != -1 {
					respLenVal = inst.responseLength
				}
				if inst.appUserName != "" {
					appUserStr = inst.appUserName
				}
				if inst.constructID != "" {
					constrIDStr = inst.constructID
				}
			}
		}

		var clientIP, dbUser, dbName, sessStart, sessEnd, serverIP, senderIP, svcName, srcProg, osUser, clientHostname, sessIgnored, uidChain, clientPort, serverPort string
		var serverType, sessStartMills, processID, compUIDChain, dbProto, dbProtoVer, netProto, sHost, cMAC, analyzedIP string
		var loginOK string

		if hasSess {
			loginOK = sess.LoginSucceeded
			clientIP = sess.ClientIP
			dbUser = sess.DBUser
			dbName = sess.DBName
			sessStart = sess.SessionStart
			sessEnd = sess.SessionEnd
			serverIP = sess.ServerIP
			senderIP = sess.SenderIP
			svcName = sess.ServiceName
			srcProg = sess.SourceProgram
			osUser = sess.OSUser
			clientHostname = sess.ClientHostname
			sessIgnored = sess.SessionIgnored
			uidChain = sess.UIDChain
			clientPort = sess.ClientPort
			serverPort = sess.ServerPort
			serverType = sess.ServerType
			sessStartMills = sess.SessionStartMills
			processID = sess.ProcessID
			compUIDChain = sess.CompressedUIDChain
			dbProto = sess.DBProtocol
			dbProtoVer = sess.DBProtocolVersion
			netProto = sess.NetworkProtocol
			sHost = sess.ServerHostname
			cMAC = sess.ClientMAC
			analyzedIP = sess.AnalyzedClientIP
		}

		fullSQLStr := ns(fullSQL)
		ruleDescStr := ns(ruleDesc)
		objNameStr := ""
		objTypesStr := ""
		if constrIDStr != "" {
			if oi, exists := objectsByConstruct[constrIDStr]; exists {
				objNameStr = oi.objects
				objTypesStr = oi.objTypes
			}
		}

		sigIn := GuardiumSignature{
			SessionID:         sidStr,
			Time:              sqlTimeStr,
			FullSQL:           fullSQLStr,
			Verb:              signatureVerb,
			Objects:           objNameStr,
			Succeeded:         succeededStr,
			RuleDesc:          ruleDescStr,
			SQLTimestampMills: sqlMills,
			ClientIP:          clientIP,
			DBUser:            dbUser,
			DBName:            dbName,
			SessionStart:      sessStart,
			SessionEnd:        sessEnd,
			ServerIP:          serverIP,
			SenderIP:          senderIP,
			ServiceName:       svcName,
			SourceProgram:     srcProg,
			OSUser:            osUser,
			ClientHostname:    clientHostname,
			SessionIgnored:    sessIgnored,
			UIDChain:          uidChain,
			ClientPort:        clientPort,
			ServerPort:        serverPort,
			RequestType:       "DB_SQL",
		}
		// The identity is produced from the archive's primary key (CONSTRUCT_TEXT_ID, TIMESTAMP, COLLECTOR_ID);
		// the SHA-256 signature is used only if there is no key or it collides within the file
		// (not expected).
		var hashHex, logID string
		keyed := false
		var keyKind byte
		var keyID, keyTS, keyColl int64
		if ctTextID.Valid && ts.Valid {
			if id, ok := restoreKeyLogID(restoreKindSQL, ctTextID.Int64, ts.Time.Unix(), ctCollector.Int64); ok {
				if seenInFile.occurrence(id) == 0 {
					logID, keyed = id, true
					keyKind, keyID, keyTS, keyColl = restoreKindSQL, ctTextID.Int64, ts.Time.Unix(), ctCollector.Int64
				} else {
					keyCollisions++
				}
			}
		}
		if !keyed {
			hashHex, logID = computeGuardiumLogSignature(sigIn)
			// Exactly the same event in the same session in the same second: the n-th repeat is separated by its sequence number.
			if n := seenInFile.occurrence(logID); n > 0 {
				sigIn.Ordinal = n
				hashHex, logID = computeGuardiumLogSignature(sigIn)
			}
		}

		rawMap := map[string]interface{}{
			"sql": map[string]interface{}{
				"Session Id":              sidStr,
				"Full Sql":                fullSQLStr,
				"Timestamp":               sqlTimeStr,
				"Succeeded":               succeededStr,
				"Access Rule Description": ruleDescStr,
				"Object Name":             objNameStr,
				"Object Type":             objTypesStr,
				"Guardium Statement Type": fmtInt64(stType),
				"Response Time":           fmtInt64(respTime),
				"Records Affected":        fmtRecordsAffected(recAffVal),
				"Response Length":         fmtIntVal(respLenVal),
				"Returned Data Count":     fmtInt64(retCount),
				"Bind Variables Values":   ns(bindVars),
				"App User Name":           appUserStr,
				"Construct ID":            constrIDStr,
			},
		}
		if hasSess {
			rawMap["session"] = sess.toSessionMap()
		} else {
			rawMap["session_id"] = sidStr
		}
		// raw_payload is not written in restore rows: the content is already in the columns; producing
		// JSON per row was both a CPU and an incompressible disk cost.
		_ = rawMap
		var rawBytes []byte

		// If there is no execution the construct is matched with the normalized text of the Full SQL. AFTER the signature (log_id): the object enters the
		// signature of a keyless row, so the identity must not change with the mapping (enrichment re-keying incident, 7 November). Object/verb come in the bulk resolution.
		fieldOrigin := ""
		if constrIDStr == "" {
			if cid := matchConstructBySQL(constructKeys, fullSQLStr); cid != "" {
				constrIDStr = cid
				fieldOrigin = mergeFieldOrigin("", "sqlmatch", []string{"construct_id"})
				if oi, ok := objectsByConstruct[cid]; ok {
					objNameStr, objTypesStr = oi.objects, oi.objTypes
				}
				sqlMatched++
			}
		}

		candidates = append(candidates, IngestRecordCandidate{
			LogID:      logID,
			Hash:       hashHex,
			ReceivedAt: now,
			LogSource:  "guardium:" + colIP,
			Source:     origin,
			SourceFile: srcFile,
			KeyKind:    keyKind, KeyID: keyID, KeyTS: keyTS, KeyCollector: keyColl,
			GID: rowGID, AccessID: rowAccessID, CollectorID: fmt.Sprintf("%d", ctCollector.Int64), OriginalTZ: ns(ctTZ),
			ClientIP:           clientIP,
			ServerIP:           serverIP,
			SenderIP:           senderIP,
			ClientPort:         clientPort,
			ServerPort:         serverPort,
			ServerType:         serverType,
			DBUser:             dbUser,
			DBName:             dbName,
			ServiceName:        svcName,
			SourceProg:         srcProg,
			OSUser:             osUser,
			ClientHostname:     clientHostname,
			UIDChain:           uidChain,
			SessionID:          sidStr,
			SessionStart:       sessStart,
			SessionEnd:         sessEnd,
			SessionIgnored:     sessIgnored,
			Time:               sqlTimeStr,
			TimeMills:          sqlMills,
			SQLTimestamp:       parsedSQLTime,
			SQLQuery:           fullSQLStr,
			Verb:               verb,
			SignatureVerb:      signatureVerb,
			Objects:            objNameStr,
			Succeeded:          succeededStr,
			LoginSucceeded:     loginOK,
			RuleDesc:           ruleDescStr,
			RequestType:        "DB_SQL",
			RawPayload:         string(rawBytes),
			SessionStartMills:  sessStartMills,
			ProcessID:          processID,
			CompressedUIDChain: compUIDChain,
			DBProtocol:         dbProto,
			DBProtocolVersion:  dbProtoVer,
			NetworkProtocol:    netProto,
			ServerHostname:     sHost,
			ClientMAC:          cMAC,
			AnalyzedClientIP:   analyzedIP,
			ResponseTime:       fmtInt64(respTime),
			RecordsAffected:    fmtRecordsAffected(recAffVal),
			ResponseLength:     fmtIntVal(respLenVal),
			ReturnedDataCount:  fmtInt64(retCount),
			BindVarVal:         ns(bindVars),
			AppUserName:        appUserStr,
			ObjectType:         objTypesStr,
			ConstructID:        constrIDStr,
			FieldOrigin:        fieldOrigin,
		})
		candidateHashes = append(candidateHashes, logID)
		candBytes += len(fullSQLStr) + len(objNameStr) + len(bindVars.String) + 800

		if len(candidates) >= batchSize || candBytes >= restoreBatchMaxBytes {
			insSess, insSQL, fErr := gm.flushCandidateBatch(ctx, colIP, origin, candidates, candidateHashes, &capturedCHIgnored)
			if fErr != nil {
				sqlRows.Close()
				return restoreJobResult{}, fErr
			}
			gm.notifyRestoreStage("clickhouse_batch_written", origin)
			totalInsertedSess += insSess
			totalInsertedSQL += insSQL
			candidates = candidates[:0]
			candidateHashes = candidateHashes[:0]
			candBytes = 0

			// Enforce per-batch pacing to guarantee live ingest bandwidth and protect p95 latency
			if err := restoreQuotaLimiter.Throttle(ctx); err != nil {
				sqlRows.Close()
				return restoreJobResult{}, err
			}

			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.CurrentStage = "writing"
				p.CurrentFileTotalSQLs = totalSQLsInFile
				p.CurrentFileSQLs = totalSQLs
				p.TotalSQLs = baseSQLs + uint64(totalInsertedSQL)
				p.TotalSessions = baseSessions + uint64(totalInsertedSess)
			})
			if totalSQLs-lastProgressLog >= 50000 || totalSQLs == totalSQLsInFile {
				lastProgressLog = totalSQLs
				log.Printf("[restore] %s: streaming %d/%d SQL (inserted SQL=%d Sess=%d)...",
					origin, totalSQLs, totalSQLsInFile, totalInsertedSQL, totalInsertedSess)
			}
		}
	}
	if err := sqlRows.Err(); err != nil {
		sqlRows.Close()
		return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_TEXT okuma tamamlanamadı: %w", err)
	}
	sqlRows.Close()
	if totalSQLs != totalSQLsInFile {
		return restoreJobResult{}, fmt.Errorf("GDM_CONSTRUCT_TEXT satır sayısı uyuşmuyor: beklenen %d, okunan %d", totalSQLsInFile, totalSQLs)
	}
	if sqlMatched > 0 {
		log.Printf("[restore-static] %s: %d Full SQL rows without an execution were matched to the Guardium construct by SQL text (match key %d)", colIP, sqlMatched, len(constructKeys))
	}

	if len(candidates) > 0 {
		insSess, insSQL, fErr := gm.flushCandidateBatch(ctx, colIP, origin, candidates, candidateHashes, &capturedCHIgnored)
		if fErr != nil {
			return restoreJobResult{}, fErr
		}
		gm.notifyRestoreStage("clickhouse_batch_written", origin)
		totalInsertedSess += insSess
		totalInsertedSQL += insSQL
		candidates = candidates[:0]
		candidateHashes = candidateHashes[:0]

		if err := restoreQuotaLimiter.Throttle(ctx); err != nil {
			return restoreJobResult{}, err
		}

		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.CurrentStage = "writing"
			p.CurrentFileTotalSQLs = totalSQLsInFile
			p.CurrentFileSQLs = totalSQLs
			p.TotalSQLs = baseSQLs + uint64(totalInsertedSQL)
			p.TotalSessions = baseSessions + uint64(totalInsertedSess)
		})
	}

	// 4. Push the sessions without SQL (SESSION_CONNECT) to ClickHouse
	for sid, sess := range sessions {
		if sess.HasSQL {
			continue
		}
		sessTime, sessMills, parsedSessTime := extractSQLTimestamp(nil, sess.SessionStart)
		// The signature (dedup identity) is computed with the old values derived from SESSION_START;
		// if it changed, records already written in the archive would be counted as "new" again. The event
		// time, however, is taken from the session's real TIMESTAMP if SESSION_START is missing/epoch.
		eventTime, eventMills, eventParsed := effectiveSessionEventTime(sessTime, sessMills, parsedSessTime, sess.SessionTimestamp)
		// SESSION_START is a local time without a time zone; it is converted to the real UTC moment with the ORIGINAL_TIMEZONE in the archive.
		// (The fallback time from TIMESTAMP is already UTC.)
		if !parsedSessTime.IsZero() && parsedSessTime.Year() >= 2000 {
			if off, ok := tzOffsetSeconds(sess.OriginalTZ); ok {
				eventParsed = eventParsed.Add(-time.Duration(off) * time.Second)
			}
		}
		var rawBytes []byte
		sigIn := GuardiumSignature{
			SessionID:         sid,
			Time:              sessTime,
			SQLTimestampMills: sessMills,
			ClientIP:          sess.ClientIP,
			DBUser:            sess.DBUser,
			DBName:            sess.DBName,
			SessionStart:      sess.SessionStart,
			SessionEnd:        sess.SessionEnd,
			ServerIP:          sess.ServerIP,
			SenderIP:          sess.SenderIP,
			ServiceName:       sess.ServiceName,
			SourceProgram:     sess.SourceProgram,
			OSUser:            sess.OSUser,
			ClientHostname:    sess.ClientHostname,
			SessionIgnored:    sess.SessionIgnored,
			UIDChain:          sess.UIDChain,
			ClientPort:        sess.ClientPort,
			ServerPort:        sess.ServerPort,
			RequestType:       "SESSION_CONNECT",
		}
		// The session id comes from the GDM_SESSION key (SESSION_ID, SESSION_START, COLLECTOR_ID).
		var hashHex, logID string
		keyed := false
		var keyKind byte
		var keyID, keyTS, keyColl int64
		if sidNum, perr := strconv.ParseInt(sid, 10, 64); perr == nil {
			if id, ok := restoreKeyLogID(restoreKindSession, sidNum, sess.StartUnix, sess.CollectorID); ok {
				if seenInFile.occurrence(id) == 0 {
					logID, keyed = id, true
					keyKind, keyID, keyTS, keyColl = restoreKindSession, sidNum, sess.StartUnix, sess.CollectorID
				} else {
					keyCollisions++
				}
			}
		}
		if !keyed {
			hashHex, logID = computeGuardiumLogSignature(sigIn)
			if n := seenInFile.occurrence(logID); n > 0 {
				sigIn.Ordinal = n
				hashHex, logID = computeGuardiumLogSignature(sigIn)
			}
		}

		candidates = append(candidates, IngestRecordCandidate{
			LogID:      logID,
			Hash:       hashHex,
			ReceivedAt: now,
			LogSource:  "guardium:" + colIP,
			Source:     origin,
			SourceFile: srcFile,
			KeyKind:    keyKind, KeyID: keyID, KeyTS: keyTS, KeyCollector: keyColl,
			GID: sess.GID, AccessID: sess.AccessID, CollectorID: fmt.Sprintf("%d", sess.CollectorID), OriginalTZ: sess.OriginalTZ,
			ClientIP:           sess.ClientIP,
			ServerIP:           sess.ServerIP,
			SenderIP:           sess.SenderIP,
			ClientPort:         sess.ClientPort,
			ServerPort:         sess.ServerPort,
			ServerType:         sess.ServerType,
			DBUser:             sess.DBUser,
			DBName:             sess.DBName,
			ServiceName:        sess.ServiceName,
			SourceProg:         sess.SourceProgram,
			OSUser:             sess.OSUser,
			ClientHostname:     sess.ClientHostname,
			UIDChain:           sess.UIDChain,
			SessionID:          sid,
			SessionStart:       sess.SessionStart,
			SessionEnd:         sess.SessionEnd,
			SessionIgnored:     sess.SessionIgnored,
			Time:               eventTime,
			TimeMills:          eventMills,
			SQLTimestamp:       eventParsed,
			SQLQuery:           "",
			Verb:               "",
			Objects:            "",
			Succeeded:          sess.LoginSucceeded,
			LoginSucceeded:     sess.LoginSucceeded,
			RuleDesc:           "",
			RequestType:        "SESSION_CONNECT",
			RawPayload:         string(rawBytes),
			SessionStartMills:  sess.SessionStartMills,
			ProcessID:          sess.ProcessID,
			CompressedUIDChain: sess.CompressedUIDChain,
			DBProtocol:         sess.DBProtocol,
			DBProtocolVersion:  sess.DBProtocolVersion,
			NetworkProtocol:    sess.NetworkProtocol,
			ServerHostname:     sess.ServerHostname,
			ClientMAC:          sess.ClientMAC,
			AnalyzedClientIP:   sess.AnalyzedClientIP,
		})
		candidateHashes = append(candidateHashes, logID)

		if len(candidates) >= batchSize {
			insSess, insSQL, fErr := gm.flushCandidateBatch(ctx, colIP, origin, candidates, candidateHashes, &capturedCHIgnored)
			if fErr != nil {
				return restoreJobResult{}, fErr
			}
			totalInsertedSess += insSess
			totalInsertedSQL += insSQL
			candidates = candidates[:0]
			candidateHashes = candidateHashes[:0]

			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.TotalSQLs = baseSQLs + uint64(totalInsertedSQL)
				p.TotalSessions = baseSessions + uint64(totalInsertedSess)
			})
		}
	}

	if len(candidates) > 0 {
		insSess, insSQL, fErr := gm.flushCandidateBatch(ctx, colIP, origin, candidates, candidateHashes, &capturedCHIgnored)
		if fErr != nil {
			return restoreJobResult{}, fErr
		}
		totalInsertedSess += insSess
		totalInsertedSQL += insSQL
		candidates = nil
		candidateHashes = nil

		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.TotalSQLs = baseSQLs + uint64(totalInsertedSQL)
			p.TotalSessions = baseSessions + uint64(totalInsertedSess)
		})
	}

	// Records expected to be written: all SQL rows + sessions without SQL. The fields of sessions that
	// have SQL are embedded in the SQL rows; also, since they are not rows, they are not counted as "duplicate"
	// or "skipped".
	orphanSessions := uint64(0)
	for _, sess := range sessions {
		if !sess.HasSQL {
			orphanSessions++
		}
	}
	duplicates := uint64(0)
	if expected := orphanSessions + totalSQLs; expected > uint64(totalInsertedSess+totalInsertedSQL) {
		duplicates = expected - uint64(totalInsertedSess+totalInsertedSQL)
	}

	// Prioritize the records that exist in ClickHouse (showing in which source and at what time they were written)
	var capturedIgnored []IgnoredRecordSample
	for _, s := range capturedCHIgnored {
		if len(capturedIgnored) < 3 {
			capturedIgnored = append(capturedIgnored, s)
		}
	}

	if keyCollisions > 0 {
		log.Printf("[restore] %s: the primary key clashed within the file for %d records; fell back to the signature", origin, keyCollisions)
	}
	gm.notifyRestoreStage("clickhouse_stream_done", origin)

	return restoreJobResult{
		sessions:       totalSessions,
		sqls:           totalSQLs,
		duplicates:     duplicates,
		ignoredSamples: capturedIgnored,
		ignoredStats:   lookupState.stats,
	}, nil
}

func (gm *GuardiumManager) flushCandidateBatch(ctx context.Context, colIP, origin string, candidates []IngestRecordCandidate, hashes []string, sampleCollector *[]IgnoredRecordSample) (int, int, error) {
	if strings.HasPrefix(origin, "restore:") { // a restore row is added: the cross-request flag scope cache drops (report_flag_columns.go)
		invalidateFlagScope()
		defer invalidateFlagScope()
	}
	if len(candidates) == 0 {
		return 0, 0, nil
	}

	// "Ignored" is meaningful only for exactly the same log written earlier (re-restore of the same archive
	// or another collector/aggregator carrying the same log). There is no separate hash
	// table: the main table is queried in (sql_timestamp, log_id) order. If there were no rows in the file's time
	// window before the restore (first load; the common case) the query is skipped.
	existingMap := map[string]bool{}
	if restoreShouldLookup(ctx, gm, origin, candidates) {
		var err error
		existingMap, err = gm.getExistingLogIDs(ctx, candidates)
		if err != nil {
			return 0, 0, fmt.Errorf("check existing log ids: %w", err)
		}
	}

	liveEnrichMap := make(map[string]bool)
	if strings.HasPrefix(origin, "restore:") && len(existingMap) > 0 {
		var checkHashes []string
		for id := range existingMap {
			checkHashes = append(checkHashes, id)
		}
		var enrichErr error
		liveEnrichMap, enrichErr = gm.getLiveHashesNeedingEnrichment(ctx, checkHashes)
		if enrichErr != nil {
			log.Printf("[restore-enrich] live records query warning: %v", enrichErr)
		}
	}

	if len(existingMap) > 0 && strings.HasPrefix(origin, "restore:") {
		st, _ := ctx.Value(restoreLookupKey{}).(*restoreLookupState)
		// Guardium GDM_SESSION rule: a session whose SESSION_END changed is updated, not skipped.
		for id := range gm.sessionUpdates(ctx, candidates, existingMap) {
			delete(existingMap, id)
			if st != nil {
				st.stats.Updated++
			}
		}
		gm.analyzeIgnored(ctx, st, candidates, existingMap, liveEnrichMap, sampleCollector)
	}

	// Pointer: when 1 KB candidates were copied as values the memmove and GC load ate half
	// of the CPU (profile).
	var toInsert []*IngestRecordCandidate
	enrichedCount := 0

	for ci := range candidates {
		c := &candidates[ci]
		if existingMap[c.LogID] {
			if liveEnrichMap[c.LogID] {
				toInsert = append(toInsert, c)
				enrichedCount++
			}
			continue
		}
		toInsert = append(toInsert, c)
	}

	// Since the received_at of the new record to be added is more recent, the ReplacingMergeTree(received_at) ORDER BY (log_id, sender_ip, session_id, client_ip)
	// table overrides (replaces) the old live
	// record on its own. A synchronous ALTER TABLE DELETE mutations_sync = 1
	// call is unnecessary and locks the disk.
	if enrichedCount > 0 {
		log.Printf("[restore-enrich] enriching and updating %d live log records with all the parameters of the archive (79 columns)...", enrichedCount)
	}

	if len(toInsert) == 0 {
		return 0, 0, nil
	}

	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
		INSERT INTO global_db_activity_logs (
			log_id, received_at, log_source, source, client_ip, server_ip, sender_ip,
			client_port, server_port, server_type,
			db_user, db_name, service_name, source_program, os_user, client_hostname,
			uid_chain, session_id, session_start, session_end, session_ignored, sql_timestamp,
			sql_query, verb, objects, succeeded, rule_description, request_type, raw_payload, signature_hash,
			session_start_mills, process_id, compressed_uid_chain, db_protocol, db_protocol_version, network_protocol, server_hostname, client_mac, analyzed_client_ip,
			response_time, records_affected, response_length, returned_data_count, bind_var_val, app_user_name, object_type, construct_id,
			query_category, affected_columns`+metaInsertColumns()+`
		)`)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare activity logs batch: %w", err)
	}
	defer func() {
		if batch != nil {
			batch.Abort()
		}
	}()

	now := time.Now()
	newSessions := 0
	newSQLs := 0

	// Resolve the verb/object/table info of restore rows now: so that search and
	// sorting do not need joinGet at query time (see guardium_restore_resolve.go).
	// If the resolution fails the rows are written unmarked; the query side keeps completing
	// via the old path.
	resolveMeta := strings.HasPrefix(origin, "restore:") && resolvedMetadataColumns.Load()
	var restoredMeta map[string]restoredMetadata
	if resolveMeta {
		ids := make([]string, 0, len(toInsert))
		seenIDs := make(map[string]struct{}, len(toInsert))
		for _, c := range toInsert {
			if c.ConstructID == "" {
				continue
			}
			if _, dup := seenIDs[c.ConstructID]; !dup {
				seenIDs[c.ConstructID] = struct{}{}
				ids = append(ids, c.ConstructID)
			}
		}
		var rErr error
		restoredMeta, rErr = gm.resolveRestoreMetadata(ctx, strings.TrimPrefix(origin, "restore:"), ids)
		if rErr != nil {
			log.Printf("[restore-resolve] could not resolve the metadata, the rows will be written with query-time resolution: %v", rErr)
			resolveMeta = false
		}
	}

	sqlMeta := sqlMetaCache{}
	for _, c := range toInsert {
		// signature_hash is not written in restore rows: log_id is already the first 16 bytes of the digest;
		// a 64-character random text took up 66% of the main table (uncompressible).
		storedHash := c.Hash
		if strings.HasPrefix(origin, "restore:") {
			storedHash = ""
		}
		var affectedTables []string
		var metaResolved uint8
		if resolveMeta {
			md, found := restoredMeta[c.ConstructID]
			affectedTables = applyRestoredMetadata(c, md, found)
			metaResolved = 1
		}
		// The SQL metadata comes from the same parser as the live path (guardium_restore_sqlmeta.go): category and columns always, tables/objects
		// if Guardium has no object info.
		pm := sqlMeta.get(c.SQLQuery, c.ServerType)
		affectedTables = applyParsedSQLMeta(c, affectedTables, pm)
		if affectedTables == nil {
			affectedTables = []string{}
		}
		affectedColumns := pm.columns
		if affectedColumns == nil {
			affectedColumns = []string{}
		}
		var sqlTs time.Time
		if !c.SQLTimestamp.IsZero() && c.SQLTimestamp.After(time.Unix(0, 0)) {
			sqlTs = c.SQLTimestamp
		} else if !c.ReceivedAt.IsZero() && c.ReceivedAt.After(time.Unix(0, 0)) {
			sqlTs = c.ReceivedAt
		} else {
			sqlTs = now
		}

		rowArgs := []interface{}{
			c.LogID, c.ReceivedAt, c.LogSource, c.Source, c.ClientIP, c.ServerIP, c.SenderIP,
			c.ClientPort, c.ServerPort, c.ServerType,
			c.DBUser, c.DBName, c.ServiceName, c.SourceProg, c.OSUser, c.ClientHostname,
			c.UIDChain, c.SessionID, c.SessionStart, c.SessionEnd, c.SessionIgnored, sqlTs,
			c.SQLQuery, c.Verb, c.Objects, c.Succeeded, c.RuleDesc, c.RequestType, c.RawPayload, storedHash,
			c.SessionStartMills, c.ProcessID, c.CompressedUIDChain, c.DBProtocol, c.DBProtocolVersion, c.NetworkProtocol, c.ServerHostname, c.ClientMAC, c.AnalyzedClientIP,
			c.ResponseTime, c.RecordsAffected, c.ResponseLength, c.ReturnedDataCount, c.BindVarVal, c.AppUserName, c.ObjectType, c.ConstructID,
			pm.category, affectedColumns,
		}
		if resolvedMetadataColumns.Load() {
			rowArgs = append(rowArgs, affectedTables, metaResolved)
		}
		if sourceFileColumn.Load() {
			rowArgs = append(rowArgs, c.SourceFile)
		}
		if fidelityColumnsReady.Load() {
			rowArgs = append(rowArgs, c.AccessID, c.CollectorID, c.OriginalTZ, c.GID, c.LoginSucceeded, c.FieldOrigin)
		}
		if err := batch.Append(rowArgs...); err != nil {
			return 0, 0, fmt.Errorf("append activity logs batch: %w", err)
		}

		if c.RequestType == "DB_SQL" {
			newSQLs++
		} else {
			newSessions++
		}
	}
	gm.notifyRestoreStage("clickhouse_batch_send_start", map[string]interface{}{
		"origin": origin,
		"count":  len(toInsert),
	})
	var sendErr error
	if gm.restoreBatchSendWrapper != nil {
		sendErr = gm.restoreBatchSendWrapper(batch.Send)
	} else {
		sendErr = batch.Send()
	}

	if sendErr != nil {
		gm.notifyRestoreStage("clickhouse_batch_send_error", sendErr)
		return 0, 0, fmt.Errorf("send activity logs batch: %w", sendErr)
	}
	gm.notifyRestoreStage("clickhouse_batch_send_done", map[string]interface{}{
		"origin": origin,
		"count":  len(toInsert),
	})
	batch = nil

	return newSessions, newSQLs, nil
}

var (
	restoreConfigMu          sync.RWMutex
	restoreHeartbeatInterval = 10 * time.Second
	restoreLeaseTTL          = 30 * time.Second
	restoreMaxScratchBytes   uint64
	// restoreArchiveConnector: test seam; if nil the restore job connects with gm.connectArchive (with the background host-key decision).
	restoreArchiveConnector func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error)
	restoreMySQLOpener      = openRestoreMySQL
	restoreArchiveProcessor func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error)
)

func getRestoreHeartbeatInterval() time.Duration {
	restoreConfigMu.RLock()
	defer restoreConfigMu.RUnlock()
	return restoreHeartbeatInterval
}

func getRestoreLeaseTTL() time.Duration {
	restoreConfigMu.RLock()
	defer restoreConfigMu.RUnlock()
	return restoreLeaseTTL
}

func getMaxScratchBytes() uint64 {
	restoreConfigMu.RLock()
	val := restoreMaxScratchBytes
	restoreConfigMu.RUnlock()
	if val > 0 {
		return val
	}
	if s := os.Getenv("RESTORE_MAX_SCRATCH_BYTES"); s != "" {
		if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return jobs.DefaultMaxScratchBytes
}

func (gm *GuardiumManager) notifyRestoreStage(stage string, detail interface{}) {
	if gm.restoreStageHook != nil {
		gm.restoreStageHook(stage, detail)
	}
}

// runRestoreJob processes the selected archive files sequentially.
func (gm *GuardiumManager) runRestoreJob(ctx context.Context, env *GuardiumRestoreEnvFull, sshPassword, sharedSecret string, files []GuardiumRestoreFile) {
	// The aggregate views are paused for the duration of the restore and are built in a
	// single pass when the job ends (including error/cancel); see db.PauseActivityAggregation.
	var pause *dbstore.AggregationPause
	if gm.Repo != nil {
		pause = gm.Repo.PauseActivityAggregation(ctx)
	}
	defer func() {
		resumeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := pause.Resume(resumeCtx); err != nil {
			log.Printf("[restore] could not rebuild the aggregate states: %v", err)
		}
	}()
	gm.runRestoreJobInner(ctx, env, sshPassword, sharedSecret, files)
}

func (gm *GuardiumManager) runRestoreJobInner(ctx context.Context, env *GuardiumRestoreEnvFull, sshPassword, sharedSecret string, files []GuardiumRestoreFile) {
	if err := restoreQuotaLimiter.AcquireSlot(); err != nil {
		log.Printf("[restore] quota exceeded (concurrent restore limit): %v", err)
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.IsRunning = false
			p.LastError = err.Error()
		})
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		restoreRunLock.Unlock()
		return
	}
	workerID := getRestoreWorkerID()
	restoreUserCancel.Store(false)
	var jobID string
	var resumedJob *jobs.Job

	leaseTTL := getRestoreLeaseTTL()
	if leaseTTL <= 0 || !time.Now().UTC().Add(leaseTTL).After(time.Now().UTC()) {
		log.Printf("[restore] invalid restore lease TTL (%v): must be positive and in the future (fail-closed)", leaseTTL)
		restoreQuotaLimiter.ReleaseSlot()
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.IsRunning = false
			p.LastError = jobs.ErrInvalidTTL.Error()
		})
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		restoreRunLock.Unlock()
		return
	}
	heartbeatInterval := getRestoreHeartbeatInterval()
	if heartbeatInterval <= 0 || !time.Now().UTC().Add(heartbeatInterval).After(time.Now().UTC()) {
		log.Printf("[restore] invalid restore heartbeat interval (%v): must be positive and in the future (fail-closed)", heartbeatInterval)
		restoreQuotaLimiter.ReleaseSlot()
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.IsRunning = false
			p.LastError = "heartbeat interval must be positive"
		})
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		restoreRunLock.Unlock()
		return
	}
	if leaseTTL <= heartbeatInterval {
		leaseTTL = heartbeatInterval * 3
	}

	// 1. Check for existing resumable restore job for this environment
	resumables, err := restoreJobStore.FindResumableJobs(ctx, jobs.TypeRestore)
	if err != nil {
		log.Printf("[restore] could not query the hung restore jobs (fail-closed): %v", err)
		restoreQuotaLimiter.ReleaseSlot()
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.IsRunning = false
			p.LastError = "failed to query resumable jobs: " + err.Error()
		})
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		restoreRunLock.Unlock()
		return
	}
	for _, rj := range resumables {
		if rj.Metadata["env_id"] == env.EnvID {
			// Attempt to acquire lease on this existing job
			leased, lErr := restoreJobStore.AcquireLease(ctx, rj.ID, workerID, leaseTTL)
			if lErr == nil {
				log.Printf("[restore] took over the existing hung restore job: %s (owner: %s)", rj.ID, workerID)
				jobID = leased.ID
				resumedJob = leased
				break
			}
			log.Printf("[restore] could not acquire the lease of the existing restore job (%s) (fail-closed): %v", rj.ID, lErr)
			restoreQuotaLimiter.ReleaseSlot()
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				if errors.Is(lErr, jobs.ErrLeaseHeld) {
					p.LastError = "restore job is already running on another worker"
				} else {
					p.LastError = "failed to acquire lease on resumable job: " + lErr.Error()
				}
			})
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreCancel = nil
			restoreRunLock.Unlock()
			return
		}
	}

	var initialDone int
	var resumeCheckpoint string
	if resumedJob != nil {
		initialDone = resumedJob.ItemsDone
		resumeCheckpoint = resumedJob.CheckpointOffset

		// On resume, persist and use as is the job's original selection and paths.
		// Prevent new or different file lists coming from outside from diverting a pending job.
		if rawFiles := resumedJob.Metadata["selected_files"]; rawFiles != "" {
			var persistedFiles []GuardiumRestoreFile
			if err := json.Unmarshal([]byte(rawFiles), &persistedFiles); err == nil && len(persistedFiles) > 0 {
				for i := range persistedFiles {
					if persistedFiles[i].Status == "" {
						for _, ef := range files {
							if ef.FileName == persistedFiles[i].FileName && ef.Status != "" {
								persistedFiles[i].Status = ef.Status
								break
							}
						}
					}
				}
				files = persistedFiles
			} else {
				// Backward compatibility for the old-version string slice format
				var names []string
				if err := json.Unmarshal([]byte(rawFiles), &names); err == nil {
					origFiles := files
					files = make([]GuardiumRestoreFile, 0, len(names))
					for _, n := range names {
						var existingStatus string
						for _, ef := range origFiles {
							if ef.FileName == n {
								existingStatus = ef.Status
								break
							}
						}
						if parsed, ok := parseGuardiumArchiveName(n); ok && parsed.IsArchive {
							files = append(files, GuardiumRestoreFile{
								EnvID: env.EnvID, FileName: n, Device: parsed.Device,
								DataDate: parsed.DataDate, FormatVersion: parsed.FmtVer,
								Status: existingStatus,
							})
						} else {
							files = append(files, GuardiumRestoreFile{EnvID: env.EnvID, FileName: n, Status: existingStatus})
						}
					}
				}
			}
		}
		log.Printf("[restore] %s: took over the hung job; checkpoint=%s, items_done=%d/%d",
			jobID, resumeCheckpoint, initialDone, len(files))
	}

	// 2. If no resumable job acquired, create a new durable job
	if jobID == "" {
		jobID = fmt.Sprintf("restore-%s-%d", env.EnvID, time.Now().UnixNano())
		// Serialize the full GuardiumRestoreFile list (including FilePath, Device etc.)
		filesJSON, _ := json.Marshal(files)

		if err := restoreJobStore.CreateJob(ctx, &jobs.Job{
			ID:         jobID,
			Type:       jobs.TypeRestore,
			Status:     jobs.StatusPending,
			ItemsTotal: len(files),
			Metadata: map[string]string{
				"env_id":         env.EnvID,
				"env_name":       env.Name,
				"selected_files": string(filesJSON),
			},
		}); err != nil {
			log.Printf("[restore] could not create the durable job; the restore was not started: %v", err)
			restoreQuotaLimiter.ReleaseSlot()
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.LastError = "restore job state could not be persisted: " + err.Error()
			})
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreCancel = nil
			restoreRunLock.Unlock()
			return
		}
		if _, err := restoreJobStore.AcquireLease(ctx, jobID, workerID, leaseTTL); err != nil {
			log.Printf("[restore] could not acquire the durable job lease; the restore was not started: %v", err)
			_ = restoreJobStore.FailJob(context.Background(), jobID, workerID, "lease acquisition failed: "+err.Error())
			restoreQuotaLimiter.ReleaseSlot()
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.LastError = "restore job lease could not be acquired: " + err.Error()
			})
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreCancel = nil
			restoreRunLock.Unlock()
			return
		}
	}

	var isLeaseLost atomic.Bool
	var lastExecutionErr error
	heartbeatCtx, heartbeatCancel := context.WithCancel(ctx)
	defer heartbeatCancel()
	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if err := restoreJobStore.RenewLease(heartbeatCtx, jobID, workerID, leaseTTL); err != nil {
					log.Printf("[restore] lease renewal failed (%v); worker aborting restore", err)
					isLeaseLost.Store(true)
					restoreRunLock.Lock()
					if restoreCancel != nil {
						restoreCancel()
					}
					restoreRunLock.Unlock()
					return
				}
			}
		}
	}()

	var done int = initialDone
	defer func() {
		// 1. Durably update store FIRST
		if isLeaseLost.Load() {
			log.Printf("[restore] job %s: the durable store was not updated because the lease was lost", jobID)
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.CurrentStage = "failed"
				p.LastError = "lease lost to another worker"
			})
		} else if restoreUserCancel.Load() {
			log.Printf("[restore] job %s: cancelled by the user", jobID)
			if cErr := restoreJobStore.CancelJob(context.Background(), jobID); cErr != nil {
				log.Printf("[restore] job %s CancelJob error: %v", jobID, cErr)
			}
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.CurrentStage = "cancelled"
				if lastExecutionErr != nil {
					p.LastError = "İşlem durduruldu; cleanup hatası: " + lastExecutionErr.Error()
				} else {
					p.LastError = "İşlem durduruldu"
				}
			})
		} else if ctx.Err() != nil {
			log.Printf("[restore] job %s: interrupted by a service outage/shutdown (left resumable)", jobID)
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.CurrentStage = "interrupted"
				p.LastError = "Servis kesintisi veya kapatma"
			})
		} else if lastExecutionErr != nil || done < len(files) {
			errDesc := "eksik dosya veya restore hatası"
			if lastExecutionErr != nil {
				errDesc = lastExecutionErr.Error()
			}
			log.Printf("[restore] job %s: ended with an error (%s)", jobID, errDesc)
			if fErr := restoreJobStore.FailJob(context.Background(), jobID, workerID, errDesc); fErr != nil {
				log.Printf("[restore] job %s FailJob error: %v", jobID, fErr)
			}
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.CurrentStage = "failed"
				p.LastError = errDesc
			})
		} else {
			if cErr := restoreJobStore.CompleteJob(context.Background(), jobID, workerID); cErr != nil {
				log.Printf("[restore] job %s CompleteJob error: %v", jobID, cErr)
				setRestoreProgress(func(p *GuardiumRestoreProgress) {
					p.IsRunning = false
					p.CurrentStage = "failed"
					p.LastError = "durable job tamamlanamadı: " + cErr.Error()
				})
			} else {
				log.Printf("[restore] job %s completed successfully", jobID)
				setRestoreProgress(func(p *GuardiumRestoreProgress) {
					p.IsRunning = false
					p.CurrentStage = "completed"
					p.LastError = ""
				})
			}
		}

		// 2. Clear running flags ONLY AFTER durable state is finalized
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		restoreRunLock.Unlock()

		// 3. Release quota limiter slot
		restoreQuotaLimiter.ReleaseSlot()
	}()

	// Reconcile already restored files in ClickHouse with durable job state
	// In case worker crashed after writing done state to ClickHouse but before writing progress to PostgreSQL
	reconciledDone := 0
	var lastDoneCheckpoint string
	for i := range files {
		f := &files[i]
		if f.Status == "done" {
			reconciledDone++
			lastDoneCheckpoint = f.FileName
			continue
		}
		if gm != nil && gm.Repo != nil && gm.Repo.Conn != nil {
			var chStatus string
			_ = gm.Repo.Conn.QueryRow(ctx, "SELECT status FROM guardium_restore_files FINAL WHERE env_id = ? AND file_name = ?", env.EnvID, f.FileName).Scan(&chStatus)
			if chStatus == "done" {
				f.Status = "done"
				reconciledDone++
				lastDoneCheckpoint = f.FileName
			}
		}
	}
	if reconciledDone > done {
		log.Printf("[restore] %s: durably completed files reconciled; done %d -> %d (checkpoint: %s)", jobID, done, reconciledDone, lastDoneCheckpoint)
		done = reconciledDone
		if lastDoneCheckpoint != "" {
			if upErr := restoreJobStore.UpdateProgress(ctx, jobID, workerID, "restored", lastDoneCheckpoint, done, len(files), 0, lastDoneCheckpoint); upErr != nil {
				log.Printf("[restore] %s: reconciliation progress update error: %v", jobID, upErr)
				lastExecutionErr = upErr
				if errors.Is(upErr, jobs.ErrJobFinished) || errors.Is(upErr, jobs.ErrLeaseHeld) {
					isLeaseLost.Store(true)
				}
				setRestoreProgress(func(p *GuardiumRestoreProgress) {
					p.LastError = "uzlaştırma checkpoint kaydedilemedi: " + upErr.Error()
				})
				return
			}
		}
	}

	setRestoreProgress(func(p *GuardiumRestoreProgress) {
		p.EnvID = env.EnvID
		p.IsRunning = true
		p.FilesTotal = len(files)
		p.FilesDone = done
		p.TotalSessions = 0
		p.TotalSQLs = 0
		p.CurrentFileTotalSQLs = 0
		p.CurrentFileSQLs = 0
		p.LastError = ""
		p.IgnoredSamples = nil
		p.IgnoredStats = nil
		p.CurrentFileDate = ""
	})

	connect := restoreArchiveConnector
	if connect == nil {
		connect = func(e *GuardiumRestoreEnvFull, p string) (*archiveConnection, error) {
			return gm.connectArchive(ctx, e, p, backgroundSSHTrust(sshPurposeArchive))
		}
	}
	conn, err := connect(env, sshPassword)
	if err != nil {
		lastExecutionErr = err
		setRestoreProgress(func(p *GuardiumRestoreProgress) { p.LastError = err.Error() })
		return
	}
	if conn != nil {
		defer conn.Close()
	}

	// When ctx is cancelled (when Stop is pressed) cut the network connection and the ongoing download immediately
	connClosed := make(chan struct{})
	defer close(connClosed)
	go func() {
		select {
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		case <-connClosed:
		}
	}()

	db, err := restoreMySQLOpener()
	if err != nil {
		lastExecutionErr = err
		setRestoreProgress(func(p *GuardiumRestoreProgress) { p.LastError = err.Error() })
		return
	}
	if db != nil {
		defer db.Close()

		if err := ensureRestoreSchema(db); err != nil {
			lastExecutionErr = err
			setRestoreProgress(func(p *GuardiumRestoreProgress) { p.LastError = "MySQL şema hazırlanamadı: " + err.Error() })
			return
		}
	}

	leaseAttemptID := fmt.Sprintf("%s-%d", workerID, time.Now().UnixNano())
	jobDir := filepath.Join(guardiumRestoreWorkDir(), env.EnvID, jobID)
	workRoot := filepath.Join(jobDir, leaseAttemptID)

	// Inter-process coordinated attempt creation, locking, and stale attempt cleanup (P1 & P2)
	releaseAttemptLock, lockErr := createAndLockAttemptDir(jobDir, leaseAttemptID, workRoot, gm.restoreAttemptLockHook)
	if lockErr != nil {
		log.Printf("[restore] could not create/acquire the attempt lock (fail-closed): %v", lockErr)
		lastExecutionErr = fmt.Errorf("attempt lock acquisition failed: %w", lockErr)
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.LastError = lastExecutionErr.Error()
		})
		return
	}
	defer func() {
		releaseAttemptLock()
		os.RemoveAll(workRoot)
		_ = os.Remove(jobDir)
		_ = os.Remove(filepath.Dir(jobDir))
	}()

	diskTracker := jobs.NewCumulativeDiskTrackerWithLimit(workRoot, getMinFreeScratchBytes(), getMaxScratchBytes())

	for _, f := range files {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if isLeaseLost.Load() {
			return
		}

		// Skip an already completed file (worker restart / resume recovery)
		if f.Status == "done" || (resumeCheckpoint != "" && f.FileName == resumeCheckpoint) {
			continue
		}
		var chStatus string
		if gm != nil && gm.Repo != nil && gm.Repo.Conn != nil {
			_ = gm.Repo.Conn.QueryRow(ctx, "SELECT status FROM guardium_restore_files FINAL WHERE env_id = ? AND file_name = ?", env.EnvID, f.FileName).Scan(&chStatus)
		}
		if chStatus == "done" {
			continue
		}

		// For live ingest and disk safety check the scratch disk quota (with a cumulative tracker)
		if _, qErr := diskTracker.Check(); qErr != nil {
			log.Printf("[restore] disk quota exceeded (%s): %v", workRoot, qErr)
			lastExecutionErr = qErr
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.LastError = qErr.Error()
			})
			return
		}

		// Voluntary quota throttling to protect live ingest and ClickHouse p95 latency
		if err := restoreQuotaLimiter.Throttle(ctx); err != nil {
			lastExecutionErr = err
			return
		}

		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.CurrentFile = f.FileName
			p.CurrentFileDate = f.DataDate.Format("2006-01-02")
			p.CurrentStage = "downloading"
			p.CurrentFileTotalSQLs = 0
			p.CurrentFileSQLs = 0
		})

		fileState := GuardiumRestoreFile{
			EnvID: env.EnvID, FileName: f.FileName, FilePath: f.FilePath, Device: f.Device, DataDate: f.DataDate,
			FormatVersion: f.FormatVersion, SizeBytes: f.SizeBytes, Status: "restoring", Duplicates: 0,
		}
		if uErr := gm.upsertRestoreFileState(ctx, fileState); uErr != nil {
			log.Printf("[restore] %s: could not save the file state 'restoring': %v", f.FileName, uErr)
			lastExecutionErr = fmt.Errorf("dosya durumu 'restoring' kaydedilemedi (%s): %w", f.FileName, uErr)
			setRestoreProgress(func(p *GuardiumRestoreProgress) { p.LastError = lastExecutionErr.Error() })
			return
		}

		baseProgress := getRestoreProgress()
		baseSessions := baseProgress.TotalSessions
		baseSQLs := baseProgress.TotalSQLs

		tStartFile := time.Now()
		res, err := gm.restoreOneArchive(ctx, conn, db, env, sharedSecret, f, workRoot, diskTracker, &isLeaseLost)
		diskTracker.ResetWritten() // the archive's scratch files were cleaned; the quota limits only the instantaneous scratch usage
		durSec := uint32(time.Since(tStartFile).Seconds())
		if durSec == 0 && time.Since(tStartFile) > 0 {
			durSec = 1
		}
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || isLeaseLost.Load() {
				if !isLeaseLost.Load() {
					fileState.Status = "available"
					fileState.LastError = ""
					fileState.RestoreDurationSec = 0
					if uErr := gm.upsertRestoreFileState(context.Background(), fileState); uErr != nil {
						log.Printf("[restore] %s: could not save the file state 'available' (cancellation unwind): %v", f.FileName, uErr)
						lastExecutionErr = fmt.Errorf("cancellation unwind ClickHouse yazma hatası (%s): %w", f.FileName, uErr)
					}
				}
				setRestoreProgress(func(p *GuardiumRestoreProgress) {
					p.TotalSessions = baseSessions
					p.TotalSQLs = baseSQLs
					p.CurrentFileSQLs = 0
					p.CurrentFileTotalSQLs = 0
					if lastExecutionErr != nil {
						p.LastError = lastExecutionErr.Error()
					}
				})
				return
			}
			lastExecutionErr = err
			fileState.Status = "error"
			fileState.LastError = err.Error()
			fileState.RestoreDurationSec = durSec
			if uErr := gm.upsertRestoreFileState(context.Background(), fileState); uErr != nil {
				log.Printf("[restore] %s: could not save the file error state: %v", f.FileName, uErr)
				if lastExecutionErr == nil {
					lastExecutionErr = fmt.Errorf("dosya hata durumu kaydedilemedi (%s): %w", f.FileName, uErr)
				}
			}
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.TotalSessions = baseSessions
				p.TotalSQLs = baseSQLs
				p.CurrentFileSQLs = 0
				p.CurrentFileTotalSQLs = 0
				p.LastError = f.FileName + ": " + err.Error()
			})
			continue
		}

		done++
		fileState.Status = "done"
		fileState.Sessions = res.sessions
		fileState.SQLs = res.sqls
		fileState.Duplicates = res.duplicates
		fileState.RestoredAt = time.Now().UTC()
		fileState.RestoreDurationSec = durSec
		if len(res.ignoredSamples) > 0 || res.ignoredStats.Ignored > 0 {
			// Format: {"stats":{...},"samples":[...]} (old records may be a plain array).
			if sBytes, err := json.Marshal(ignoredPayload{Stats: res.ignoredStats, Samples: res.ignoredSamples}); err == nil {
				fileState.IgnoredSamples = string(sBytes)
			}
		}
		if isLeaseLost.Load() {
			return
		}
		if uErr := gm.upsertRestoreFileState(ctx, fileState); uErr != nil {
			log.Printf("[restore] %s: could not save the file state 'done': %v", f.FileName, uErr)
			lastExecutionErr = fmt.Errorf("dosya tamamlanma durumu kaydedilemedi (%s): %w", f.FileName, uErr)
			setRestoreProgress(func(p *GuardiumRestoreProgress) { p.LastError = lastExecutionErr.Error() })
			return
		}
		if err := restoreJobStore.UpdateProgress(ctx, jobID, workerID, "restored", f.FileName, done, len(files), baseSessions+res.sessions+baseSQLs+res.sqls, f.FileName); err != nil {
			log.Printf("[restore] durable progress update failed: %v", err)
			lastExecutionErr = err
			if errors.Is(err, jobs.ErrJobFinished) || errors.Is(err, jobs.ErrLeaseHeld) {
				isLeaseLost.Store(true)
			}
			return
		}
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.FilesDone = done
			p.TotalSessions = baseSessions + res.sessions
			p.TotalSQLs = baseSQLs + res.sqls
			p.CurrentFileSQLs = res.sqls
			p.CurrentFileTotalSQLs = res.sqls
			if lastExecutionErr == nil {
				p.LastError = ""
			}
			if len(res.ignoredSamples) > 0 {
				p.IgnoredSamples = res.ignoredSamples
			}
			if res.ignoredStats.Ignored > 0 {
				stats := res.ignoredStats
				p.IgnoredStats = &stats
			}
		})
	}

	if done > 0 && lastExecutionErr == nil {
		jobFiles := append([]GuardiumRestoreFile(nil), files...)
		go func() {
			// Sequential: so that two rewrites do not copy the latest version of the same row at the same time (one's change would be lost).
			gm.reresolveAfterRestoreJob(context.Background(), jobFiles)
			gm.completeRestoreSessionFields(context.Background(), "restore", false)
		}()
	}
}

type enrichFields struct {
	clientIP, serverIP, senderIP, clientPort, serverPort, serverType, dbUser, dbName, serviceName, sourceProg, osUser, clientHostname, uidChain, sessionStart, sessionEnd, sessionIgnored string
	sessionStartMills, processID, compressedUIDChain, dbProtocol, dbProtocolVersion, networkProtocol, serverHostname, clientMAC, analyzedClientIP                                         string
	loginSucceeded                                                                                                                                                                        string // TRUE/FALSE (GDM_SESSION.LOGIN_SUCCEEDED or the pulled session)
	collector                                                                                                                                                                             string // device of the pulled session (guardium_sessions); empty for other sources
}

// backfillEnrichment retroactively fills entity fields on DB_SQL rows that
// were written before their session's access row entered the dimension
// (or before the session itself was restored from a later archive).
// Source priority: archive truth (GDM_SESSION_MAP x GDM_ACCESS_DIM) first,
// then any already-enriched ClickHouse row of the same session.
func (gm *GuardiumManager) backfillEnrichment(ctx context.Context) (int, error) {
	victimWhere := gm.backfillVictimCond(ctx)
	// 1. First collect the session_ids of rows that need enrichment (DB_SQL with empty client_ip)
	// If there is no missing row it completes in 5ms without scanning the whole table.
	var victimSids []string
	vSidRows, err := gm.Repo.Conn.Query(ctx, `
		SELECT session_id
		FROM global_db_activity_logs
		WHERE `+victimWhere+`
		GROUP BY session_id
		-- En yeni olaylar önce: çözülemeyen eski adaylar (oturumu hiç arşivlenmemiş) her turda aynı 5000'i doldurup yenileri bekletmesin.
		ORDER BY max(sql_timestamp) DESC
		LIMIT 5000`)
	if err != nil {
		return 0, fmt.Errorf("victim session sorgusu: %w", err)
	}
	for vSidRows.Next() {
		var sid string
		if err := vSidRows.Scan(&sid); err == nil && sid != "" {
			victimSids = append(victimSids, sid)
		}
	}
	vSidRows.Close()

	if len(victimSids) == 0 {
		log.Printf("[backfill] no session found to enrich with missing fields (client/port/server type empty).")
		return 0, nil
	}
	log.Printf("[backfill] looking for enrichment for %d sessions with missing fields...", len(victimSids))

	enrich := make(map[string]*enrichFields)

	// 2. MySQL'deki GDM_SESSION_MAP ve GDM_ACCESS_DIM'den zengin bilgileri al
	if db, err := openRestoreMySQL(); err == nil {
		rows, qErr := db.Query(`
			SELECT m.SESSION_ID, d.CLIENT_IP, d.SERVER_IP, m.SENDER_IP, d.DB_USER, m.DB_NAME, d.SERVICE_NAME, d.SOURCE_PROGRAM, d.OS_USER, d.CLIENT_HOSTNAME,
			       COALESCE(DATE_FORMAT(m.SESSION_START, '%Y-%m-%d %H:%i:%s'), ''), m.CLIENT_PORT, m.SERVER_PORT,
			       COALESCE(DATE_FORMAT(m.SESSION_END, '%Y-%m-%d %H:%i:%s'), ''), COALESCE(m.IGNORED_FLAG, ''),
			       COALESCE(d.SERVER_TYPE, ''),
			       COALESCE(m.SESSION_START_MILLIS, ''), COALESCE(m.PROCESS_ID, ''), COALESCE(m.UID_CHAIN_COMPRESSED, ''),
			       COALESCE(d.DB_PROTOCOL, ''), COALESCE(d.DB_PROTOCOL_VERSION, ''), COALESCE(d.NET_PROTOCOL, ''),
			       COALESCE(d.SERVER_HOSTNAME, ''), COALESCE(d.CLIENT_MAC, ''), COALESCE(d.ANALYZED_CLIENT_IP, '')
			FROM AGG_TMP.GDM_SESSION_MAP m
			JOIN AGG_TMP.GDM_ACCESS_DIM d ON d.ACCESS_ID = m.ACCESS_ID`)
		if qErr == nil {
			for rows.Next() {
				var sid int64
				f := &enrichFields{}
				if err := rows.Scan(&sid, &f.clientIP, &f.serverIP, &f.senderIP, &f.dbUser, &f.dbName, &f.serviceName, &f.sourceProg, &f.osUser, &f.clientHostname, &f.sessionStart, &f.clientPort, &f.serverPort, &f.sessionEnd, &f.sessionIgnored, &f.serverType, &f.sessionStartMills, &f.processID, &f.compressedUIDChain, &f.dbProtocol, &f.dbProtocolVersion, &f.networkProtocol, &f.serverHostname, &f.clientMAC, &f.analyzedClientIP); err == nil {
					// The raw flag (0/1) stays in the map; the report value is the same Yes/No as the live report (a "0" could previously be written to the row).
					f.sessionIgnored = ignoredFlagText(f.sessionIgnored)
					enrich[strconv.FormatInt(sid, 10)] = f
				}
			}
			rows.Close()
		}
		db.Close()
	}

	// 3. Fetch session info from ClickHouse ONLY for victimSids (the whole table is not scanned)
	chRows, err := gm.Repo.Conn.Query(ctx, `
		SELECT session_id, any(client_ip), any(server_ip), any(sender_ip), any(client_port), any(server_port), any(session_end), any(session_ignored), any(db_user), any(db_name), any(service_name), any(source_program), any(os_user), any(client_hostname), any(uid_chain), any(session_start), any(server_type),
		       any(session_start_mills), any(process_id), any(compressed_uid_chain), any(db_protocol), any(db_protocol_version), any(network_protocol), any(server_hostname), any(client_mac), any(analyzed_client_ip),
		       anyIf(`+sessionLoginExpr()+`, `+sessionLoginExpr()+` != '')
		FROM global_db_activity_logs
		WHERE session_id IN (?) AND client_ip != '' AND session_start != ''
		GROUP BY session_id`, victimSids)
	if err == nil {
		for chRows.Next() {
			var sid string
			f := &enrichFields{}
			if err := chRows.Scan(&sid, &f.clientIP, &f.serverIP, &f.senderIP, &f.clientPort, &f.serverPort, &f.sessionEnd, &f.sessionIgnored, &f.dbUser, &f.dbName, &f.serviceName, &f.sourceProg, &f.osUser, &f.clientHostname, &f.uidChain, &f.sessionStart, &f.serverType, &f.sessionStartMills, &f.processID, &f.compressedUIDChain, &f.dbProtocol, &f.dbProtocolVersion, &f.networkProtocol, &f.serverHostname, &f.clientMAC, &f.analyzedClientIP, &f.loginSucceeded); err == nil {
				if _, ok := enrich[sid]; !ok {
					enrich[sid] = f
				}
			}
		}
		chRows.Close()
	}

	// 4. For sessions whose session record never arrived (GDM_SESSION empty in the archive), the error records of the same session (GDM_EXCEPTION mirror).
	excEnrich := gm.exceptionSessionFacts(ctx, victimSids)
	// 5. Sessions pulled from the Guardium REST API (guardium_session_pull.go): take the place of the session record in the archive.
	pulled := gm.pulledSessionFacts(ctx, victimSids)

	if len(enrich) == 0 && len(excEnrich) == 0 && len(pulled) == 0 {
		log.Printf("[backfill] no session source found for the sessions with missing fields.")
		return 0, nil
	}

	sids := make([]string, 0, len(enrich)+len(excEnrich)+len(pulled))
	seenSid := map[string]bool{}
	for sid := range enrich {
		seenSid[sid] = true
		sids = append(sids, sid)
	}
	for sid := range excEnrich {
		if !seenSid[sid] {
			seenSid[sid] = true
			sids = append(sids, sid)
		}
	}
	for sid := range pulled {
		if !seenSid[sid] {
			seenSid[sid] = true
			sids = append(sids, sid)
		}
	}

	totalFixed := 0
	const sidBatch = 5000
	for i := 0; i < len(sids); i += sidBatch {
		end := i + sidBatch
		if end > len(sids) {
			end = len(sids)
		}
		batch := sids[i:end]

		vRows, err := gm.Repo.Conn.Query(ctx, `
			SELECT log_id, log_source, source, session_id, client_ip, server_ip, sender_ip,
			       client_port, server_port, session_end, session_ignored,
			       db_user, db_name, service_name, source_program, os_user, client_hostname, uid_chain,
			       session_start, sql_timestamp, sql_query, verb,
			       objects, succeeded, rule_description, raw_payload, server_type,
			       session_start_mills, process_id, compressed_uid_chain, db_protocol, db_protocol_version, network_protocol, server_hostname, client_mac, analyzed_client_ip,
			       response_time, records_affected, response_length, returned_data_count, bind_var_val, app_user_name, object_type, construct_id,
			       source_file, collector_id, meta_resolved, original_timezone, event_count, access_id, guardium_gid, policy_name, verdict, `+loginColOrEmpty()+`
			FROM global_db_activity_logs
			WHERE `+victimWhere+` AND session_id IN (?)
			  -- Yalnız satırın en son sürümü: birleşmemiş eski (eksik) sürüm, tamamlanmış satırı her turda yeniden yazdırmasın.
			  AND (log_id, received_at) IN (SELECT log_id, max(received_at) FROM global_db_activity_logs WHERE session_id IN (?) GROUP BY log_id)`, batch, batch)
		if err != nil {
			return totalFixed, fmt.Errorf("victim sorgusu: %w", err)
		}

		type victimRow struct {
			oldLogID, logSource, source, sid, clientIP, serverIP, senderIP, clientPort, serverPort, serverType, sessionEnd, sessionIgnored, dbUser, dbName, serviceName, sourceProg, osUser, clientHostname, uidChain,
			sessionStart, sqlTime, timeMills, sqlQuery, verb, objName, succeeded, ruleDesc, rawPayload,
			sessionStartMills, processID, compressedUIDChain, dbProtocol, dbProtocolVersion, networkProtocol, serverHostname, clientMAC, analyzedClientIP,
			responseTime, recordsAffected, responseLength, returnedDataCount, bindVarVal, appUserName, objectType, constructID string
			// Fields preserved on rewrite (previously not written: source file, collector, time zone and meta info were lost).
			sourceFile, collectorID, originalTZ, accessID, guardiumGID, policyName, verdict, loginSucceeded string
			metaResolved                                                                                    uint8
			// The SQL metadata (affected_tables, query_category, affected_columns) and all the other columns are preserved on rewrite:
			// rewriteRowsWithPatches copies the latest version of the row with SELECT g.* REPLACE (2.0.101).
			eventCount   uint32
			sqlTimestamp time.Time
			newSig       GuardiumSignature
		}
		victims := make([]victimRow, 0, 512)
		scanErrs := 0
		var firstScanErr error
		for vRows.Next() {
			v := victimRow{}
			if err := vRows.Scan(&v.oldLogID, &v.logSource, &v.source, &v.sid, &v.clientIP, &v.serverIP, &v.senderIP,
				&v.clientPort, &v.serverPort, &v.sessionEnd, &v.sessionIgnored,
				&v.dbUser, &v.dbName, &v.serviceName, &v.sourceProg, &v.osUser, &v.clientHostname, &v.uidChain,
				&v.sessionStart, &v.sqlTimestamp, &v.sqlQuery, &v.verb,
				&v.objName, &v.succeeded, &v.ruleDesc, &v.rawPayload, &v.serverType,
				&v.sessionStartMills, &v.processID, &v.compressedUIDChain, &v.dbProtocol, &v.dbProtocolVersion, &v.networkProtocol, &v.serverHostname, &v.clientMAC, &v.analyzedClientIP,
				&v.responseTime, &v.recordsAffected, &v.responseLength, &v.returnedDataCount, &v.bindVarVal, &v.appUserName, &v.objectType, &v.constructID,
				&v.sourceFile, &v.collectorID, &v.metaResolved, &v.originalTZ, &v.eventCount, &v.accessID, &v.guardiumGID, &v.policyName, &v.verdict, &v.loginSucceeded); err == nil {
				// time/time_mills are no longer stored; they are regenerated from sql_timestamp for the signature.
				v.sqlTime = v.sqlTimestamp.UTC().Format("2006-01-02 15:04:05")
				v.timeMills = strconv.FormatInt(v.sqlTimestamp.UnixMilli(), 10)
				victims = append(victims, v)
			} else {
				scanErrs++
				if firstScanErr == nil {
					firstScanErr = err
				}
			}
		}
		vRows.Close()
		if scanErrs > 0 {
			log.Printf("[backfill] victim scan: %d/%d rows could not be read, first error: %v", scanErrs, scanErrs+len(victims), firstScanErr)
		}

		type patchedRow struct{ orig, cur victimRow }
		backfillPatch := func(o, c victimRow) map[string]string {
			m := map[string]string{}
			set := func(col, a, b string) {
				if a != b {
					m[col] = b
				}
			}
			set("client_ip", o.clientIP, c.clientIP)
			set("server_ip", o.serverIP, c.serverIP)
			set("sender_ip", o.senderIP, c.senderIP)
			set("client_port", o.clientPort, c.clientPort)
			set("server_port", o.serverPort, c.serverPort)
			set("server_type", o.serverType, c.serverType)
			set("session_end", o.sessionEnd, c.sessionEnd)
			set("session_ignored", o.sessionIgnored, c.sessionIgnored)
			set("db_user", o.dbUser, c.dbUser)
			set("db_name", o.dbName, c.dbName)
			set("service_name", o.serviceName, c.serviceName)
			set("source_program", o.sourceProg, c.sourceProg)
			set("os_user", o.osUser, c.osUser)
			set("client_hostname", o.clientHostname, c.clientHostname)
			set("uid_chain", o.uidChain, c.uidChain)
			set("session_start", o.sessionStart, c.sessionStart)
			set("session_start_mills", o.sessionStartMills, c.sessionStartMills)
			set("process_id", o.processID, c.processID)
			set("compressed_uid_chain", o.compressedUIDChain, c.compressedUIDChain)
			set("db_protocol", o.dbProtocol, c.dbProtocol)
			set("db_protocol_version", o.dbProtocolVersion, c.dbProtocolVersion)
			set("network_protocol", o.networkProtocol, c.networkProtocol)
			set("server_hostname", o.serverHostname, c.serverHostname)
			set("client_mac", o.clientMAC, c.clientMAC)
			set("analyzed_client_ip", o.analyzedClientIP, c.analyzedClientIP)
			set("app_user_name", o.appUserName, c.appUserName)
			if fidelityColumnsReady.Load() {
				set("login_succeeded", o.loginSucceeded, c.loginSucceeded)
			}
			return m
		}
		patched := make([]patchedRow, 0, len(victims))
		skippedWindow := 0
		for _, v := range victims {
			orig := v
			f, ok := enrich[v.sid]
			// The session number alone is not an identity (the same number can be seen on a different day/collector): the event is not touched unless it is within the time range of
			// the session whose info was obtained. 2026-11-07 lab: the client of a session closed on 4 August had been written onto an event of 30 August.
			if ok && !enrichWindowMatches(v.sqlTimestamp, f.sessionStart, f.sessionEnd) {
				skippedWindow++
				ok = false
			}
			if !ok {
				// There is no session record in the archive: the session pulled from the Guardium API (the same device, the single session covering the event time).
				if pf := pickPulledSession(pulled[v.sid], v.sqlTimestamp, strings.TrimPrefix(v.source, "restore:")); pf != nil {
					f, ok = pf, true
				}
			}
			if !ok {
				f = &enrichFields{} // there is no session source: the fills below change nothing
			}
			if v.loginSucceeded == "" {
				v.loginSucceeded = f.loginSucceeded
			}
			if v.clientIP == "" {
				v.clientIP = f.clientIP
			}
			if v.serverIP == "" {
				v.serverIP = f.serverIP
			}
			if v.senderIP == "" {
				v.senderIP = f.senderIP
			}
			if v.clientPort == "" {
				v.clientPort = f.clientPort
			}
			if v.serverPort == "" {
				v.serverPort = f.serverPort
			}
			if v.serverType == "" {
				v.serverType = f.serverType
			}
			if v.sessionEnd == "" {
				v.sessionEnd = f.sessionEnd
			} else if sessionEndRefresh(v.sessionStart, v.sessionEnd, f.sessionStart, f.sessionEnd) {
				// E7: the session closed in the next day's archive; a later end is written for the same session (start exactly the same).
				v.sessionEnd = f.sessionEnd
			}
			if v.sessionIgnored == "" {
				v.sessionIgnored = f.sessionIgnored
			}
			if v.dbUser == "" {
				v.dbUser = f.dbUser
			}
			if v.dbName == "" {
				v.dbName = f.dbName
			}
			if v.serviceName == "" {
				v.serviceName = f.serviceName
			}
			if v.sourceProg == "" {
				v.sourceProg = f.sourceProg
			}
			if v.osUser == "" {
				v.osUser = f.osUser
			}
			if v.clientHostname == "" {
				v.clientHostname = f.clientHostname
			}
			if v.uidChain == "" {
				v.uidChain = f.uidChain
			}
			if v.sessionStart == "" {
				v.sessionStart = f.sessionStart
			}
			if v.sessionStartMills == "" {
				v.sessionStartMills = f.sessionStartMills
			}
			if v.processID == "" {
				v.processID = f.processID
			}
			if v.compressedUIDChain == "" {
				v.compressedUIDChain = f.compressedUIDChain
			}
			if v.dbProtocol == "" {
				v.dbProtocol = f.dbProtocol
			}
			if v.dbProtocolVersion == "" {
				v.dbProtocolVersion = f.dbProtocolVersion
			}
			if v.networkProtocol == "" {
				v.networkProtocol = f.networkProtocol
			}
			if v.serverHostname == "" {
				v.serverHostname = f.serverHostname
			}
			if v.clientMAC == "" {
				v.clientMAC = f.clientMAC
			}
			if v.analyzedClientIP == "" {
				v.analyzedClientIP = f.analyzedClientIP
			}
			// If the session record never arrived (GDM_SESSION empty in the Guardium archive) the error record of the same session carries the client/server address,
			// ports, database user and server type; only empty fields are filled.
			if x, ok := excEnrich[v.sid]; ok && x.matches(v.sqlTimestamp, v.collectorID) {
				x.fill(&v.clientIP, &v.serverIP, &v.clientPort, &v.serverPort, &v.serverType, &v.dbUser, &v.appUserName)
			}
			if v.clientIP == "" {
				continue // nothing usable
			}
			if v == orig {
				continue // no new info: the row is not rewritten (so that the same rows are not rewritten every round)
			}
			newSig := GuardiumSignature{
				SessionID:         v.sid,
				Time:              v.sqlTime,
				FullSQL:           v.sqlQuery,
				Verb:              v.verb,
				Objects:           v.objName,
				Succeeded:         v.succeeded,
				RuleDesc:          v.ruleDesc,
				SQLTimestampMills: v.timeMills,
				ClientIP:          v.clientIP,
				DBUser:            v.dbUser,
				DBName:            v.dbName,
				SessionStart:      v.sessionStart,
				SessionEnd:        v.sessionEnd,
				ServerIP:          v.serverIP,
				SenderIP:          v.senderIP,
				ServiceName:       v.serviceName,
				SourceProgram:     v.sourceProg,
				OSUser:            v.osUser,
				ClientHostname:    v.clientHostname,
				SessionIgnored:    v.sessionIgnored,
				UIDChain:          v.uidChain,
				ClientPort:        v.clientPort,
				ServerPort:        v.serverPort,
				RequestType:       "DB_SQL",
			}
			v.newSig = newSig
			patched = append(patched, patchedRow{orig: orig, cur: v})
		}
		if skippedWindow > 0 {
			log.Printf("[backfill] %d rows skipped: the event is not within the time range of the session that has the info", skippedWindow)
		}
		if len(patched) == 0 {
			continue
		}

		// The identity (log_id) is preserved: since the table is ReplacingMergeTree(received_at) ORDER BY (sql_timestamp, log_id), a row written with the same identity and a newer
		// received_at replaces the old one; no delete is needed. Previously a new identity was produced from the new signature and all the session's rows
		// without a client were deleted: the locked archive held the old identities so verification counted them as "deleted" and the row's source
		// file/collector/time zone/meta info was lost.
		//
		// 2.0.101: only the changed fields are patched and the latest version of the row is copied with all its columns (rewriteRowsWithPatches). Previously
		// the INSERT listed the columns one by one; those not in the list (affected_tables, error, rule_id, severity, query_category, risk_score ...)
		// returned to the default on rewrite.
		patches := make([]rowPatch, 0, len(patched))
		for _, v := range patched {
			p := backfillPatch(v.orig, v.cur)
			if strings.HasPrefix(v.cur.source, "restore:") {
				// No signature is written to a restore row (log_id is already from the archive key; see flushCandidateBatch).
				delete(p, "signature_hash")
			} else {
				newHashHex, _ := computeGuardiumLogSignature(v.cur.newSig)
				p["signature_hash"] = newHashHex
			}
			if len(p) == 0 {
				continue
			}
			patches = append(patches, rowPatch{LogID: v.cur.oldLogID, SQLTimestamp: v.cur.sqlTimestamp, Fields: p})
		}
		if _, err := gm.rewriteRowsWithPatches(ctx, patches, false); err != nil {
			return totalFixed, fmt.Errorf("zenginleştirilmiş satırlar yazılamadı: %w", err)
		}
		totalFixed += len(patched)
	}
	return totalFixed, nil
}

// fetchAndExtractArchive reads the archive file from the source, decrypts it with the defined shared secrets and extracts the table files into workDir.
// While reading, the SHA-256 of the file is taken and recorded as evidence (guardium_restore_proof.go).
func (gm *GuardiumManager) fetchAndExtractArchive(ctx context.Context, conn *archiveConnection, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) error {
	// List of secrets to try: first the verified active secret, then the other secrets in the environment
	candidates := make([]string, 0)
	if sharedSecret != "" {
		candidates = append(candidates, sharedSecret)
	}
	for _, enc := range env.secretList() {
		if s, err := decryptPassword(enc); err == nil && s != "" && s != sharedSecret {
			candidates = append(candidates, s)
		}
	}
	// User request: by default the empty shared secret ("") is also added (the archive may be unencrypted or have an empty secret)
	hasEmpty := false
	for _, c := range candidates {
		if c == "" {
			hasEmpty = true
			break
		}
	}
	if !hasEmpty {
		candidates = append(candidates, "")
	}

	var decErr error
	for idx, pass := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isLeaseLost != nil && isLeaseLost.Load() {
			return jobs.ErrLeaseHeld
		}
		// clean leftovers from a previous file/attempt in this env
		cleanRestoreWorkDirFiles(workDir)

		stream, err := conn.openFile(f.FileName, f.FilePath)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("arşiv dosyası açılamadı: %w", err)
		}

		// If ctx is cancelled close the stream immediately (the remote cat and the download are cut at once)
		streamDone := make(chan struct{})
		go func(s io.Closer) {
			select {
			case <-ctx.Done():
				s.Close()
			case <-streamDone:
			}
		}(stream)

		// Integrity evidence: the SHA-256 is taken over the file from start to end while it is read (the same value as `sha256sum` on the archive server).
		hr := newHashingReader(stream)
		decErr = decryptAndExtract(ctx, hr, pass, workDir, diskTracker, isLeaseLost)
		var fileSum string
		var fileBytes uint64
		var sumErr error
		if decErr == nil {
			fileSum, fileBytes, sumErr = hr.finish()
		}
		close(streamDone)
		closeErr := stream.Close()
		if decErr == nil {
			if closeErr != nil && !errors.Is(closeErr, io.EOF) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("arşiv okuma akışı kapandı: %w", closeErr)
			}
			if sumErr != nil {
				log.Printf("[restore-proof] %s: could not read the end of the file, the hash was not saved: %v", f.FileName, sumErr)
			} else {
				gm.saveRestoreFileProof(ctx, env.EnvID, f.FileName, fileSum, fileBytes, f.SizeBytes)
			}
			break
		}
		if ctx.Err() != nil {
			if isLeaseLost == nil || !isLeaseLost.Load() {
				cleanRestoreWorkDirFiles(workDir)
			}
			return ctx.Err()
		}
		passLabel := fmt.Sprintf("secret #%d", idx+1)
		if pass == "" {
			passLabel = "boş secret"
		}
		log.Printf("[restore] %s: %s failed (%v), trying the other secret if there is one", f.FileName, passLabel, decErr)

		// If it is not a password / decrypt error (GPG accepted the password but a structural archive error was received)
		// return immediately, since trying other passwords would mask the real error.
		isPassErr := strings.Contains(decErr.Error(), "Bad session key") ||
			strings.Contains(decErr.Error(), "yanlış shared secret") ||
			strings.Contains(decErr.Error(), "invalid passphrase") ||
			strings.Contains(decErr.Error(), "gpg decrypt hatası") ||
			strings.Contains(decErr.Error(), "gcry_kdf_derive failed")
		if !isPassErr {
			if isLeaseLost == nil || !isLeaseLost.Load() {
				cleanRestoreWorkDirFiles(workDir)
			}
			return decErr
		}
	}
	if decErr != nil {
		if isLeaseLost == nil || !isLeaseLost.Load() {
			cleanRestoreWorkDirFiles(workDir)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(candidates) > 1 {
			return fmt.Errorf("tanımlı %d shared secret'ın hiçbiriyle açılamadı (boş secret dahil, son hata: %v)", len(candidates), decErr)
		}
		return decErr
	}

	return nil
}

func (gm *GuardiumManager) restoreOneArchive(ctx context.Context, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error) {
	if isLeaseLost != nil && isLeaseLost.Load() {
		return restoreJobResult{}, jobs.ErrLeaseHeld
	}
	if restoreArchiveProcessor != nil {
		return restoreArchiveProcessor(ctx, gm, conn, db, env, sharedSecret, f, workDir, diskTracker, isLeaseLost)
	}
	if err := gm.fetchAndExtractArchive(ctx, conn, env, sharedSecret, f, workDir, diskTracker, isLeaseLost); err != nil {
		return restoreJobResult{}, err
	}

	if ctx.Err() != nil {
		return restoreJobResult{}, ctx.Err()
	}
	setRestoreProgress(func(p *GuardiumRestoreProgress) { p.CurrentStage = "importing" })
	tImp := time.Now()
	if err := importTablespaces(ctx, db, workDir); err != nil {
		return restoreJobResult{}, err
	}
	log.Printf("[restore] %s: mysql import %s", f.FileName, time.Since(tImp).Round(time.Millisecond))

	// Clean the AGG_TMP tables on exit to move cleanly to the next file and not to leave the MySQL disk bloated
	// on error/cancel.
	// IF the lease was lost a new worker (the new owner) may have taken over the job;
	// the old worker's defer block MUST NOT TRUNCATE the new worker's shared MySQL tables!
	defer func() {
		if isLeaseLost != nil && isLeaseLost.Load() {
			log.Printf("[restore] %s: the shared MySQL tables were not TRUNCATEd because the lease was lost (the new worker's staging area is preserved)", f.FileName)
			return
		}
		if db != nil {
			for _, t := range guardiumRestoreTables {
				db.Exec("TRUNCATE TABLE AGG_TMP." + t)
			}
		}
	}()

	if ctx.Err() != nil {
		return restoreJobResult{}, ctx.Err()
	}
	if isLeaseLost != nil && isLeaseLost.Load() {
		return restoreJobResult{}, jobs.ErrLeaseHeld
	}
	tMirror := time.Now()
	extras, extraFailed := importExtraTables(ctx, db, workDir)
	for t, why := range extraFailed {
		log.Printf("[restore-mirror] %s: %s could not be imported (outside the mirror): %s", f.FileName, t, why)
	}
	mirrorTables := append([]string{}, guardiumRestoreTables...)
	mirrorTables = append(mirrorTables, extras...)
	if _, err := gm.mirrorArchiveTables(ctx, db, env.EnvID, f.FileName, mirrorTables); err != nil {
		return restoreJobResult{}, fmt.Errorf("Guardium arşiv tabloları ayna olarak saklanamadı: %w", err)
	}
	log.Printf("[restore] %s: archive mirror %s (core 6 + %d extra tables)", f.FileName, time.Since(tMirror).Round(time.Millisecond), len(extras))
	defer func() {
		if isLeaseLost != nil && isLeaseLost.Load() {
			return
		}
		for _, t := range extras {
			_, _ = db.Exec("DROP TABLE IF EXISTS AGG_TMP.`" + t + "`")
		}
	}()
	tFold := time.Now()
	if err := gm.foldGuardiumObjects(ctx, db, f.Device); err != nil {
		return restoreJobResult{}, fmt.Errorf("Guardium nesne eşlemesi: %w", err)
	}
	if err := gm.foldGuardiumSentences(ctx, db, f.Device); err != nil {
		return restoreJobResult{}, fmt.Errorf("Guardium fiil eşlemesi: %w", err)
	}
	log.Printf("[restore] %s: lookup fold %s", f.FileName, time.Since(tFold).Round(time.Millisecond))
	logArchiveInventory(ctx, db, f.FileName)
	if v, e, a := gm.deriveEventsFromMirror(ctx, f.Device, f.FileName); v+e+a > 0 {
		log.Printf("[restore] %s: the other events in the archive were processed (violation=%d error=%d execution=%d)", f.FileName, v, e, a)
	}
	setRestoreProgress(func(p *GuardiumRestoreProgress) { p.CurrentStage = "writing" })
	// Archive rows are written, live copies are deleted (reconcileAfterRestore): when the file finishes (or is cut short) the report caches drop.
	bumpTableGen() // the restore starts writing to ClickHouse: table mode closes immediately (the watcher is also kept closed because the job is 'running')
	defer InvalidateReportExecCache()
	tStream := time.Now()
	res, err := gm.streamMySQLToClickHouse(context.WithValue(ctx, restoreSourceFileKey{}, f.FileName), db, f.Device, "restore:"+f.Device)
	if err != nil {
		return restoreJobResult{}, fmt.Errorf("ClickHouse streaming yazma: %w", err)
	}
	log.Printf("[restore] %s: streaming clickhouse write %s (sess=%d sql=%d dup=%d)",
		f.FileName, time.Since(tStream).Round(time.Millisecond), res.sessions, res.sqls, res.duplicates)

	// If there is a live (SNMP/LEEF, less detailed) copy of the same event the archive row wins; the live copy is deleted (guardium_live_reconcile.go). An error does not affect the restore.
	gm.reconcileAfterRestore(ctx, f.Device, f.FileName)

	// File verification (Guardium counter <-> read <-> report, column coverage): a mismatch produces an alarm; an error does not affect the restore.
	gm.checkRestoredFile(ctx, env.EnvID, f.FileName)

	return res, nil
}

// --- HTTP handlers ---

func (gm *GuardiumManager) RestoreEnvsHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	if err := gm.ensureRestoreTables(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		envs, err := gm.getRestoreEnvs(ctx)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]GuardiumRestoreEnv, 0, len(envs))
		for _, e := range envs {
			out = append(out, e.GuardiumRestoreEnv)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"envs": out})

	case http.MethodPost:
		var req struct {
			EnvID                string   `json:"env_id"`
			Name                 string   `json:"name"`
			SourceType           string   `json:"source_type"`
			ArchiveHost          string   `json:"archive_host"`
			ArchivePort          int      `json:"archive_port"`
			SSHUser              string   `json:"ssh_user"`
			SSHPassword          string   `json:"ssh_password"`
			ArchivePath          string   `json:"archive_path"`
			ArchivePaths         []string `json:"archive_paths"`
			SharedSecret         string   `json:"shared_secret"`
			SharedSecrets        []string `json:"shared_secrets"`
			ReplaceSecrets       bool     `json:"replace_secrets"`
			SMBShare             string   `json:"smb_share"`
			SMBDomain            string   `json:"smb_domain"`
			AutoRestoreEnabled   bool     `json:"auto_restore_enabled"`
			AutoRestoreHour      int      `json:"auto_restore_hour"`
			AutoRestoreMinute    *int     `json:"auto_restore_minute"`
			AutoRestoreFrequency string   `json:"auto_restore_frequency"`
			AutoRestoreWeekdays  *[]int   `json:"auto_restore_weekdays"`
			AutoRestoreMonthDay  *int     `json:"auto_restore_month_day"`
			LinkedCM             string   `json:"linked_cm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek: ", "invalid request: ", err))
			return
		}
		cleanedPaths := make([]string, 0)
		for _, p := range req.ArchivePaths {
			p = strings.TrimSpace(p)
			if p != "" {
				cleanedPaths = append(cleanedPaths, p)
			}
		}
		if len(cleanedPaths) == 0 && strings.TrimSpace(req.ArchivePath) != "" {
			cleanedPaths = append(cleanedPaths, strings.TrimSpace(req.ArchivePath))
		}
		if req.Name == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("name zorunludur", "name is required"))
			return
		}
		srcType := normalizeArchiveSourceType(req.SourceType)
		// the local source has no host/user/password; required for the others
		if srcType == ArchiveSourceSMB && (req.ArchiveHost == "" || req.SMBShare == "") {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("SMB kaynakta archive_host ve smb_share zorunludur", "archive_host and smb_share are required for an SMB source"))
			return
		}
		if srcType != ArchiveSourceLocal && req.ArchiveHost == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("archive_host zorunludur", "archive_host is required"))
			return
		}
		if req.AutoRestoreHour < 0 || req.AutoRestoreHour > 23 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("auto_restore_hour 0-23 arasında olmalı", "auto_restore_hour must be between 0 and 23"))
			return
		}

		port := req.ArchivePort
		if port <= 0 {
			switch srcType {
			case ArchiveSourceSMB:
				port = 445
			default:
				port = 22
			}
		}

		var envID string
		var encPass, linkedCM string
		encSecrets := make([]string, 0) // encrypted secret list (new value)
		var activeEnc string
		var existing *GuardiumRestoreEnvFull
		now := time.Now().UTC()
		if req.EnvID != "" {
			var err error
			existing, err = gm.getRestoreEnvByID(ctx, req.EnvID)
			if err != nil {
				writeJSONErrorFrom(w, http.StatusNotFound, err)
				return
			}
			envID = existing.EnvID
			encPass = existing.SSHPasswordEnc
			encSecrets = existing.secretList()
			activeEnc = existing.ActiveSecretEnc
			linkedCM = existing.LinkedCM
			if len(cleanedPaths) == 0 {
				cleanedPaths = existing.pathList()
			}
		} else {
			envID = fmt.Sprintf("env-%d", now.UnixNano())
		}
		frequency := req.AutoRestoreFrequency
		if frequency == "" && existing != nil {
			frequency = existing.AutoRestoreFrequency
		}
		if frequency == "" {
			frequency = "daily"
		}
		if frequency != "daily" && frequency != "weekly" && frequency != "monthly" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("auto_restore_frequency geçersiz", "invalid auto_restore_frequency"))
			return
		}
		minute := 0
		if existing != nil {
			minute = existing.AutoRestoreMinute
		}
		if req.AutoRestoreMinute != nil {
			minute = *req.AutoRestoreMinute
		}
		if minute < 0 || minute > 59 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("auto_restore_minute 0-59 arasında olmalı", "auto_restore_minute must be between 0 and 59"))
			return
		}
		weekdays := []int{1, 2, 3, 4, 5, 6, 7}
		if existing != nil && len(existing.AutoRestoreWeekdays) > 0 {
			weekdays = existing.AutoRestoreWeekdays
		}
		if req.AutoRestoreWeekdays != nil {
			weekdays = *req.AutoRestoreWeekdays
		}
		seenWeekdays := make(map[int]bool)
		for _, day := range weekdays {
			if day < 1 || day > 7 || seenWeekdays[day] {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("auto_restore_weekdays 1-7 arasında benzersiz günler içermeli", "auto_restore_weekdays must contain unique days between 1 and 7"))
				return
			}
			seenWeekdays[day] = true
		}
		if frequency == "weekly" && len(weekdays) == 0 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("haftalık zamanlama için en az bir gün seçilmeli", "at least one day must be selected for a weekly schedule"))
			return
		}
		monthDay := 1
		if existing != nil {
			monthDay = existing.AutoRestoreMonthDay
		}
		if req.AutoRestoreMonthDay != nil {
			monthDay = *req.AutoRestoreMonthDay
		}
		if monthDay < 0 || monthDay > 31 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("auto_restore_month_day 0-31 arasında olmalı", "auto_restore_month_day must be between 0 and 31"))
			return
		}
		if len(cleanedPaths) == 0 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("en az bir archive_path zorunludur", "at least one archive_path is required"))
			return
		}
		primaryPath := cleanedPaths[0]
		archivePathsRaw := strings.Join(cleanedPaths, "\n")

		// Change linked_cm only if it came filled; so that the existing relation is not lost when old clients do not
		// send the field.
		if req.LinkedCM != "" {
			linkedCM = req.LinkedCM
		}
		if req.SSHPassword != "" {
			if e, err := encryptPassword(req.SSHPassword); err == nil {
				encPass = e
			}
		}
		// Secret list:
		// If new values were entered:
		// - If ReplaceSecrets is true: the existing list is deleted completely and only the new values are saved.
		// - If ReplaceSecrets is false (default): newly entered secrets are added on top of the existing ones (deduplicated).
		// If no new value was entered the existing encSecrets is kept.
		newPlain := make([]string, 0)
		for _, s := range req.SharedSecrets {
			s = strings.TrimSpace(s)
			if s != "" {
				newPlain = append(newPlain, s)
			}
		}
		if len(newPlain) == 0 && strings.TrimSpace(req.SharedSecret) != "" {
			newPlain = []string{strings.TrimSpace(req.SharedSecret)}
		}

		if len(newPlain) > 0 {
			if req.ReplaceSecrets {
				encSecrets = make([]string, 0, len(newPlain))
				for _, s := range newPlain {
					e, err := encryptPassword(s)
					if err != nil {
						writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("shared secret şifrelenemedi: ", "shared secret could not be encrypted: ", err))
						return
					}
					encSecrets = append(encSecrets, e)
				}
			} else {
				// Append: decrypt the existing passwords and compare, add those that are not duplicates
				existingPlainMap := make(map[string]bool)
				for _, enc := range encSecrets {
					if dec, err := decryptPassword(enc); err == nil && dec != "" {
						existingPlainMap[dec] = true
					}
				}
				for _, s := range newPlain {
					if !existingPlainMap[s] {
						e, err := encryptPassword(s)
						if err != nil {
							writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("shared secret şifrelenemedi: ", "shared secret could not be encrypted: ", err))
							return
						}
						encSecrets = append(encSecrets, e)
						existingPlainMap[s] = true
					}
				}
			}
			activeEnc = ""
		}
		encSecret := ""
		if len(encSecrets) > 0 {
			encSecret = encSecrets[0]
		}
		// The saved archive password is kept only if the endpoint it was entered for (source type, server, port, user) has not changed: otherwise the test, discovery and
		// daily automatic restore would send the saved password to a server chosen by the administrator; if the endpoint changed the password must be entered again.
		if req.SSHPassword == "" && existing != nil && existing.SSHPasswordEnc != "" && srcType != ArchiveSourceLocal &&
			existing.secretEndpoint() != archiveSecretEndpoint(srcType, req.ArchiveHost, port, req.SSHUser, req.SMBDomain) {
			writeJSONErrorLoc(w, http.StatusBadRequest, errArchivePasswordReentry)
			return
		}
		// there is no source password for a local folder; for the others ssh_password is required (shared_secret is optional, it can be empty)
		if srcType != ArchiveSourceLocal && encPass == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("ssh_password zorunludur (ilk kurulumda)", "ssh_password is required (on first setup)"))
			return
		}
		user := req.SSHUser
		if user == "" && srcType != ArchiveSourceLocal {
			user = "root"
		}
		pg := gm.getDB()
		if pg == nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
			return
		}
		if _, err := pg.ExecContext(ctx, `
			INSERT INTO guardium_restore_envs
			(env_id, name, source_type, archive_host, archive_port, ssh_user, ssh_password_enc, archive_path, shared_secret_enc,
			 smb_share, smb_domain, auto_restore_enabled, auto_restore_hour, linked_cm,
			 shared_secrets_enc, active_secret_enc, archive_paths, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, NOW())
			ON CONFLICT (env_id) DO UPDATE SET name = EXCLUDED.name, source_type = EXCLUDED.source_type, archive_host = EXCLUDED.archive_host,
				archive_port = EXCLUDED.archive_port, ssh_user = EXCLUDED.ssh_user, ssh_password_enc = EXCLUDED.ssh_password_enc,
				archive_path = EXCLUDED.archive_path, shared_secret_enc = EXCLUDED.shared_secret_enc, smb_share = EXCLUDED.smb_share,
				smb_domain = EXCLUDED.smb_domain, auto_restore_enabled = EXCLUDED.auto_restore_enabled, auto_restore_hour = EXCLUDED.auto_restore_hour,
				linked_cm = EXCLUDED.linked_cm, shared_secrets_enc = EXCLUDED.shared_secrets_enc, active_secret_enc = EXCLUDED.active_secret_enc,
				archive_paths = EXCLUDED.archive_paths, updated_at = NOW()`,
			envID, req.Name, srcType, req.ArchiveHost, port, user, encPass, primaryPath, encSecret,
			req.SMBShare, req.SMBDomain, req.AutoRestoreEnabled, req.AutoRestoreHour, linkedCM,
			strings.Join(encSecrets, "\n"), activeEnc, archivePathsRaw, now); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if err := gm.saveRestoreSchedule(ctx, envID, req.AutoRestoreEnabled, req.AutoRestoreHour, minute, frequency, weekdays, monthDay); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("restore zamanlaması PostgreSQL'e kaydedilemedi: ", "the restore schedule could not be saved to PostgreSQL: ", err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "env_id": envID})

	case http.MethodDelete:
		envID := r.URL.Query().Get("env_id")
		if envID == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
			return
		}

		// 1. If there is a running restore job KILL it immediately
		restoreRunLock.Lock()
		if restoreCancel != nil {
			restoreCancel()
			restoreCancel = nil
		}
		restoreActive = false
		restoreRunLock.Unlock()

		// 2. Reset the restore progress state immediately so that it does not hang in the UI
		setRestoreProgress(func(p *GuardiumRestoreProgress) {
			p.IsRunning = false
			p.FilesTotal = 0
			p.FilesDone = 0
			p.TotalSessions = 0
			p.TotalSQLs = 0
			p.CurrentFile = ""
			p.CurrentFileDate = ""
			p.CurrentStage = "completed"
			p.LastError = ""
			p.EnvID = ""
		})

		// 3. If there is a running scan CANCEL it immediately
		scanStateMu.Lock()
		if scanRunning && scanCancelFn != nil {
			scanCancelFn()
			scanRunning = false
			scanCancelFn = nil
		}
		scanStateMu.Unlock()

		pg := gm.getDB()
		if pg == nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
			return
		}
		if _, err := pg.ExecContext(ctx, `DELETE FROM guardium_restore_envs WHERE env_id = $1`, envID); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_files DELETE WHERE env_id = ?", envID); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if err := gm.deleteRestoreSchedule(ctx, envID); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("restore zamanlaması PostgreSQL'den silinemedi: ", "the restore schedule could not be deleted from PostgreSQL: ", err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "success"})

	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("desteklenmeyen metod", "unsupported method"))
	}
}

func (gm *GuardiumManager) RestoreTestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		SourceType   string   `json:"source_type"`
		ArchiveHost  string   `json:"archive_host"`
		ArchivePort  int      `json:"archive_port"`
		SSHUser      string   `json:"ssh_user"`
		SSHPassword  string   `json:"ssh_password"`
		ArchivePath  string   `json:"archive_path"`
		ArchivePaths []string `json:"archive_paths"`
		SMBShare     string   `json:"smb_share"`
		SMBDomain    string   `json:"smb_domain"`
		// HostKeyFingerprint: the fingerprint of the archive server SSH host key approved by the administrator.
		HostKeyFingerprint string `json:"host_key_fingerprint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	srcType := normalizeArchiveSourceType(req.SourceType)
	if req.SSHUser == "" && srcType != ArchiveSourceLocal {
		req.SSHUser = "root"
	}
	cleanedPaths := make([]string, 0)
	for _, p := range req.ArchivePaths {
		p = strings.TrimSpace(p)
		if p != "" {
			cleanedPaths = append(cleanedPaths, p)
		}
	}
	if len(cleanedPaths) == 0 && strings.TrimSpace(req.ArchivePath) != "" {
		cleanedPaths = append(cleanedPaths, strings.TrimSpace(req.ArchivePath))
	}
	primaryPath := ""
	if len(cleanedPaths) > 0 {
		primaryPath = cleanedPaths[0]
	}

	env := &GuardiumRestoreEnvFull{GuardiumRestoreEnv: GuardiumRestoreEnv{
		SourceType:   srcType,
		ArchiveHost:  req.ArchiveHost,
		ArchivePort:  req.ArchivePort,
		SSHUser:      req.SSHUser,
		ArchivePath:  primaryPath,
		ArchivePaths: cleanedPaths,
		SMBShare:     req.SMBShare,
		SMBDomain:    req.SMBDomain,
	}}
	start := time.Now()

	// Try the connection + directory access with the real source type.
	conn, err := gm.connectArchive(r.Context(), env, req.SSHPassword, interactiveSSHTrust(r, sshPurposeArchive, req.HostKeyFingerprint))
	if err != nil {
		if writeSSHHostKeyConflict(w, err) {
			return
		}
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Bağlantı hatası: ", "Connection error: ", err))
		return
	}
	defer conn.Close()
	if _, err := conn.listDir(); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, Lf("Bağlantı OK ama dizin erişilemiyor (%s): %v", "Connection OK but the directory is not accessible (%s): %v", primaryPath, err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "connected", "source_type": srcType, "duration_ms": time.Since(start).Milliseconds()})
}

type DiscoveredPathInfo struct {
	Path        string   `json:"path"`
	FileCount   int      `json:"file_count"`
	SampleFiles []string `json:"sample_files"`
}

func (gm *GuardiumManager) RestorePathsDiscoverHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		EnvID       string `json:"env_id"`
		SourceType  string `json:"source_type"`
		ArchiveHost string `json:"archive_host"`
		ArchivePort int    `json:"archive_port"`
		SSHUser     string `json:"ssh_user"`
		SSHPassword string `json:"ssh_password"`
		BasePath    string `json:"base_path"`
		// HostKeyFingerprint: the fingerprint of the archive server SSH host key approved by the administrator.
		HostKeyFingerprint string `json:"host_key_fingerprint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek: ", "invalid request: ", err))
		return
	}

	ctx := r.Context()
	var env GuardiumRestoreEnvFull
	sshPass := req.SSHPassword
	var storedPassEnc, storedEndpoint string // saved password and the endpoint it was entered for (before the changes in the request)

	if req.EnvID != "" {
		existing, err := gm.getRestoreEnvByID(ctx, req.EnvID)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusNotFound, locPrefix("ortam bulunamadı: ", "environment not found: ", err))
			return
		}
		env = *existing
		storedPassEnc, storedEndpoint = env.SSHPasswordEnc, env.secretEndpoint()
	}

	if req.SourceType != "" {
		env.SourceType = req.SourceType
	}
	if req.ArchiveHost != "" {
		env.ArchiveHost = req.ArchiveHost
	}
	if req.ArchivePort > 0 {
		env.ArchivePort = req.ArchivePort
	}
	if req.SSHUser != "" {
		env.SSHUser = req.SSHUser
	}
	if env.ArchivePort <= 0 {
		env.ArchivePort = 22
	}
	if env.SSHUser == "" {
		env.SSHUser = "root"
	}
	if env.SourceType == "" {
		env.SourceType = ArchiveSourceSSH
	}
	// The saved password is sent only to the endpoint it was entered for (source type, server, port, user): if the request changed one of the endpoint parts the password must be
	// entered again; otherwise an administrator could capture the saved archive server password by having it sent to an SSH server of their own choosing.
	if sshPass == "" && storedPassEnc != "" && normalizeArchiveSourceType(env.SourceType) != ArchiveSourceLocal {
		if env.secretEndpoint() != storedEndpoint {
			writeJSONErrorLoc(w, http.StatusBadRequest, errArchivePasswordReentry)
			return
		}
		p, err := decryptPassword(storedPassEnc)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("şifre çözülemedi: ", "decryption failed: ", err))
			return
		}
		sshPass = p
	}

	srcType := normalizeArchiveSourceType(env.SourceType)
	discovered := make([]DiscoveredPathInfo, 0)

	switch srcType {
	case ArchiveSourceLocal:
		base := strings.TrimSpace(req.BasePath)
		var searchBases []string
		if base != "" {
			searchBases = []string{base}
		} else {
			searchBases = []string{"/var/lib/qubesight", "/arsiv", "/archive", "/data", "/backup", "/yedek"}
		}
		dirMap := make(map[string][]string)
		for _, b := range searchBases {
			if _, err := os.Stat(b); err != nil {
				continue
			}
			filepath.Walk(b, func(path string, info os.FileInfo, err error) error {
				if err != nil || info == nil || info.IsDir() {
					return nil
				}
				if strings.HasSuffix(info.Name(), ".tar.gz.enc") {
					dir := filepath.Dir(path)
					dirMap[dir] = append(dirMap[dir], info.Name())
				}
				return nil
			})
		}
		for dir, files := range dirMap {
			samples := files
			if len(samples) > 10 {
				samples = samples[:10]
			}
			discovered = append(discovered, DiscoveredPathInfo{
				Path:        dir,
				FileCount:   len(files),
				SampleFiles: samples,
			})
		}

	case ArchiveSourceSSH, ArchiveSourceSFTP:
		if env.ArchiveHost == "" || sshPass == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("archive_host ve ssh_password zorunludur", "archive_host and ssh_password are required"))
			return
		}
		client, err := gm.createArchiveSSHClient(ctx, &env, sshPass, interactiveSSHTrust(r, sshPurposeArchive, req.HostKeyFingerprint))
		if err != nil {
			if writeSSHHostKeyConflict(w, err) {
				return
			}
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("SSH bağlantısı kurulamadı: ", "SSH connection could not be established: ", err))
			return
		}
		defer client.Close()

		base := strings.TrimSpace(req.BasePath)
		var findCmd string
		if base != "" && base != "/" {
			findCmd = fmt.Sprintf("find %s -maxdepth 6 -type f -name '*tar.gz.enc' 2>/dev/null | head -n 10000", shellQuote(base))
		} else {
			findCmd = "find /arsiv /archive /var /data /backup /yedek /home /opt /root /srv /mnt /tmp -maxdepth 6 -type f -name '*tar.gz.enc' 2>/dev/null | head -n 10000"
		}

		out, err := sshRunOutput(client, findCmd)
		if err != nil {
			log.Printf("[discover-paths] find command error: %v, out: %s", err, out)
		}

		lines := strings.Split(strings.TrimSpace(out), "\n")
		var validLines []string
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" && strings.HasSuffix(l, ".tar.gz.enc") {
				validLines = append(validLines, l)
			}
		}

		// If not found in the common directories search from the root
		if len(validLines) == 0 && (base == "" || base == "/") {
			fallbackCmd := "find / -maxdepth 6 -type f -name '*tar.gz.enc' 2>/dev/null | head -n 10000"
			outFallback, _ := sshRunOutput(client, fallbackCmd)
			for _, l := range strings.Split(strings.TrimSpace(outFallback), "\n") {
				l = strings.TrimSpace(l)
				if l != "" && strings.HasSuffix(l, ".tar.gz.enc") {
					validLines = append(validLines, l)
				}
			}
		}

		dirMap := make(map[string][]string)
		for _, line := range validLines {
			dir := filepath.Dir(line)
			base := filepath.Base(line)
			dirMap[dir] = append(dirMap[dir], base)
		}

		for dir, files := range dirMap {
			samples := files
			if len(samples) > 10 {
				samples = samples[:10]
			}
			discovered = append(discovered, DiscoveredPathInfo{
				Path:        dir,
				FileCount:   len(files),
				SampleFiles: samples,
			})
		}

	default:
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Bu kaynak türü için otomatik path keşfi desteklenmiyor", "Automatic path discovery is not supported for this source type"))
		return
	}

	sort.Slice(discovered, func(i, j int) bool {
		if discovered[i].FileCount != discovered[j].FileCount {
			return discovered[i].FileCount > discovered[j].FileCount
		}
		return discovered[i].Path < discovered[j].Path
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success",
		"paths":  discovered,
	})
}

// The scan runs as a single instance; it can be stopped by the user with cancel.
var (
	scanStateMu  sync.Mutex
	scanCancelFn context.CancelFunc
	scanRunning  bool
	scanGen      uint64
)

// scanSyncWait: if the scan finishes within this time the result returns in the request's response; if not
// the request returns with 202, the scan continues in the background and its result appears at /restore/scan/progress.
// Previously the scan ran with an optional 10-minute limit: on a large archive (2400+
// files) verification was cut midway and the user had to start the scan again.
var scanSyncWait = 45 * time.Second

// scanSafetyCap is only a safety limit against a stuck SSH connection; since verification
// is incremental (see verifySharedSecrets) if it is exceeded a new scan resumes where it left off.
var scanSafetyCap = 6 * time.Hour

type scanOutcome struct {
	status int
	body   map[string]interface{}
}

// So that tests can drive the scan flow without SSH/ClickHouse.
var (
	restoreScanEnv = (*GuardiumManager).getRestoreEnvByID
	restoreScanRun = (*GuardiumManager).runRestoreScan
)

func (gm *GuardiumManager) RestoreScanHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		EnvID        string `json:"env_id"`
		SkipVerify   bool   `json:"skip_verify"`
		Force        bool   `json:"force"`
		RetestErrors bool   `json:"retest_errors"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.EnvID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
		return
	}

	lookupCtx, lookupCancel := context.WithTimeout(r.Context(), 15*time.Second)
	env, err := restoreScanEnv(gm, lookupCtx, req.EnvID)
	lookupCancel()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusNotFound, err)
		return
	}
	var sshPass string
	if normalizeArchiveSourceType(env.SourceType) != ArchiveSourceLocal {
		sshPass, err = decryptPassword(env.SSHPasswordEnc)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("şifre çözülemedi: ", "decryption failed: ", err))
			return
		}
	}

	scanStateMu.Lock()
	if scanRunning {
		if req.Force || req.SkipVerify {
			if scanCancelFn != nil {
				scanCancelFn()
			}
			scanRunning = false
			scanCancelFn = nil
		} else {
			scanStateMu.Unlock()
			writeJSONErrorLoc(w, http.StatusConflict, L("bir tarama zaten sürüyor; vazgeçip tekrar deneyin", "a scan is already running; cancel it and try again"))
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanSafetyCap)
	if req.RetestErrors {
		ctx = context.WithValue(ctx, retestErrorsKey{}, true)
	}
	scanGen++
	gen := scanGen
	scanRunning = true
	scanCancelFn = cancel
	scanStateMu.Unlock()
	setScanProgress(GuardiumScanProgress{
		EnvID:     req.EnvID,
		Running:   true,
		Phase:     "discovering",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
	})

	done := make(chan scanOutcome, 1)
	go func() {
		out := restoreScanRun(gm, ctx, env, sshPass, req.SkipVerify)
		// The final state is read BEFORE cancel(): previously the defer called cancel() first and then looked at
		// ctx.Err(), so every scan that finished successfully appeared "cancelled".
		phase := "done"
		lastErr := ""
		switch {
		case out.body["cancelled"] == true || ctx.Err() != nil:
			phase = "cancelled"
		case out.status >= 400:
			phase = "error"
			lastErr, _ = out.body["error"].(string)
		}
		cancel()
		scanStateMu.Lock()
		current := scanGen == gen
		if current {
			scanRunning = false
			scanCancelFn = nil
		}
		scanStateMu.Unlock()
		// The result of a forcibly restarted scan does not overwrite the progress of the new one.
		if current {
			summary := make(map[string]interface{}, len(out.body))
			for k, v := range out.body {
				if k != "files" {
					summary[k] = v
				}
			}
			updateScanProgress(func(p *GuardiumScanProgress) {
				p.Running = false
				// If the cancel endpoint has already set the state to "cancelled", that is kept.
				if p.Phase != "cancelled" {
					p.Phase = phase
				}
				if lastErr != "" {
					p.LastError = lastErr
				}
				p.Result = summary
				now := time.Now()
				p.FinishedAt = &now
			})
		}
		done <- out
	}()

	select {
	case out := <-done:
		writeJSON(w, out.status, out.body)
	case <-time.After(scanSyncWait):
		writeJSON(w, http.StatusAccepted, map[string]interface{}{
			"status": "running", "async": true, "env_id": req.EnvID,
		})
	case <-r.Context().Done():
		// The client left; the scan continues in the background.
	}
}

// runRestoreScan lists the archive directory, records the new files and verifies the shared secrets.
// The returned body is the response of the scan request and the result summary in the progress.
func (gm *GuardiumManager) runRestoreScan(ctx context.Context, env *GuardiumRestoreEnvFull, sshPass string, skipVerify bool) scanOutcome {
	fail := func(status int, msg Loc) scanOutcome {
		body := map[string]interface{}{"status": "failed", "error": msg.TR, "detail": msg.TR}
		if msg.EN != "" && msg.EN != msg.TR {
			body["error_en"], body["detail_en"] = msg.EN, msg.EN
		}
		return scanOutcome{status, body}
	}
	// The scan only fetches the directory listing (ls); it has nothing to do with decrypt/shared secret
	// - this step is fast.
	files, total, err := gm.scanArchiveDir(ctx, env, sshPass)
	if err != nil {
		if ctx.Err() != nil {
			return scanOutcome{http.StatusOK, map[string]interface{}{"status": "cancelled", "cancelled": true}}
		}
		return fail(http.StatusBadRequest, locOfErr(err))
	}
	cancelledBody := func() scanOutcome {
		return scanOutcome{http.StatusOK, map[string]interface{}{
			"status": "cancelled", "files": files, "total_files": len(files), "total_bytes": total,
			"inserted": 0, "cancelled": true,
		}}
	}
	if ctx.Err() != nil {
		return cancelledBody()
	}

	updateScanProgress(func(p *GuardiumScanProgress) {
		p.TotalFiles = len(files)
		if skipVerify {
			p.Phase = "done"
		} else {
			p.Phase = "verifying"
		}
	})

	// Re-scanning must never reset progress: only register genuinely new
	// files; existing rows (done) preserve their completed metrics.
	existingStatus := make(map[string]GuardiumRestoreFile)
	if rows, qErr := gm.Repo.Conn.Query(ctx, `
		SELECT file_name, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, ignored_samples
		FROM guardium_restore_files FINAL WHERE env_id = ?`, env.EnvID); qErr == nil {
		for rows.Next() {
			var fn, st, le, ign string
			var sess, sql, dup uint64
			var restAt time.Time
			var durSec uint32
			if rows.Scan(&fn, &st, &sess, &sql, &dup, &le, &restAt, &durSec, &ign) == nil {
				existingStatus[fn] = GuardiumRestoreFile{
					FileName: fn, Status: st, Sessions: sess, SQLs: sql, Duplicates: dup,
					LastError: le, RestoredAt: restAt, RestoreDurationSec: durSec, IgnoredSamples: ign,
				}
			}
		}
		rows.Close()
	}

	for i := range files {
		if prev, ok := existingStatus[files[i].FileName]; ok {
			if prev.Status == "done" {
				files[i].Status = "done"
				files[i].Sessions = prev.Sessions
				files[i].SQLs = prev.SQLs
				files[i].Duplicates = prev.Duplicates
				files[i].RestoredAt = prev.RestoredAt
				files[i].LastError = prev.LastError
				files[i].RestoreDurationSec = prev.RestoreDurationSec
				files[i].IgnoredSamples = prev.IgnoredSamples
			} else if prev.Status != "" {
				// available / error / discovered: the previous verification result is kept; verification
				// runs only for files that are still "discovered" (new).
				files[i].Status = prev.Status
				files[i].LastError = prev.LastError
			}
		}
	}

	// New files are written with a SINGLE batch insert - a separate INSERT per file
	// (the old behavior) took minutes on large archive directories.
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `
		INSERT INTO guardium_restore_files
		(env_id, file_name, file_path, device, data_date, format_version, size_bytes, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, updated_at)`)
	if err != nil {
		return fail(http.StatusInternalServerError, locPrefix("batch hazırlanamadı: ", "the batch could not be prepared: ", err))
	}
	inserted := 0
	now := time.Now().UTC()
	for i := range files {
		if ctx.Err() != nil {
			break
		}
		if _, exists := existingStatus[files[i].FileName]; exists {
			continue
		}
		restoredAt := files[i].RestoredAt
		if restoredAt.IsZero() {
			restoredAt = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		if err := batch.Append(
			files[i].EnvID, files[i].FileName, files[i].FilePath, files[i].Device, files[i].DataDate, files[i].FormatVersion,
			files[i].SizeBytes, files[i].Status, files[i].Sessions, files[i].SQLs, files[i].Duplicates,
			files[i].LastError, restoredAt, files[i].RestoreDurationSec, now); err != nil {
			return fail(http.StatusInternalServerError, locPrefix("kayıt eklenemedi: ", "the record could not be added: ", err))
		}
		inserted++
	}
	if ctx.Err() != nil {
		batch.Abort()
		return cancelledBody()
	}
	if inserted > 0 {
		if err := batch.Send(); err != nil {
			return fail(http.StatusInternalServerError, locPrefix("tarama sonuçları yazılamadı: ", "the scan results could not be written: ", err))
		}
	} else {
		batch.Abort()
	}
	secretVerified := false
	secretIndex := -1
	var mismatchedDevices []string
	var verifiedDevice string
	var vres verifySecretResult
	if !skipVerify {
		var verr error
		vres, verr = gm.verifySharedSecrets(ctx, env, sshPass, files)
		if verr != nil {
			log.Printf("[restore-scan] secret verification error (%s): %v", env.EnvID, verr)
		}
		if vres.verifiedIndex >= 0 {
			secretVerified = true
			secretIndex = vres.verifiedIndex
			verifiedDevice = vres.verifiedDevice
			if encList := env.secretList(); vres.verifiedIndex < len(encList) {
				gm.setRestoreActiveSecret(ctx, env.EnvID, encList[vres.verifiedIndex])
			} else {
				gm.setRestoreActiveSecret(ctx, env.EnvID, "")
			}
		}
		mismatchedDevices = vres.mismatchedDevices
	}
	return scanOutcome{http.StatusOK, map[string]interface{}{
		"status": "success", "files": files, "total_files": len(files), "total_bytes": total,
		"inserted": inserted, "cancelled": ctx.Err() != nil,
		"secret_verified":    secretVerified,
		"secret_index":       secretIndex,
		"secret_count":       len(env.secretList()),
		"verified_device":    verifiedDevice,
		"mismatched_devices": mismatchedDevices,
		"available_count":    vres.availableCount,
		"error_count":        vres.errorCount,
		"tested_count":       vres.testedCount,
	}}
}

// RestoreScanCancelHandler cancels the active scan (if any).
// POST /api/v1/guardium/restore/scan/cancel
func (gm *GuardiumManager) RestoreScanCancelHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	scanStateMu.Lock()
	running := scanRunning
	cancelFn := scanCancelFn
	scanRunning = false
	scanCancelFn = nil
	scanStateMu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	updateScanProgress(func(p *GuardiumScanProgress) {
		p.Running = false
		p.Phase = "cancelled"
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "was_running": running})
}

// RestoreScanProgressHandler returns the state and live progress of the active scan.
// GET /api/v1/guardium/restore/scan/progress
func (gm *GuardiumManager) RestoreScanProgressHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	p := getScanProgress()
	json.NewEncoder(w).Encode(p)
}

func (gm *GuardiumManager) RestoreFilesHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := gm.ensureRestoreTables(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	envID := r.URL.Query().Get("env_id")
	device := r.URL.Query().Get("device")
	envPaths := make(map[string]string)
	if envs, err := gm.getRestoreEnvs(ctx); err == nil {
		for _, e := range envs {
			paths := e.pathList()
			if len(paths) > 0 {
				envPaths[e.EnvID] = paths[0]
			}
		}
	}
	fileName := r.URL.Query().Get("file_name")
	// since: only records changed after this moment (inclusive). The UI fetches the full list once
	// and then asks only for the changed ones; the list is not carried again every 3 s.
	var sinceTime time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			sinceTime = t
		}
	}
	includeSamples := r.URL.Query().Get("include_samples") == "1" && fileName != ""
	samplesExpr := "'' AS ignored_samples"
	if includeSamples {
		samplesExpr = "ignored_samples"
	}
	query := `SELECT env_id, file_name, file_path, device, data_date, format_version, size_bytes, status, sessions, sqls, duplicates, last_error, restored_at, restore_duration_sec, ` + samplesExpr + `, updated_at, guardium_restore_files.ignored_samples != '' AS has_samples
		FROM guardium_restore_files FINAL`
	conds := []string{}
	args := []interface{}{}
	if fileName != "" {
		conds = append(conds, "file_name = ?")
		args = append(args, fileName)
	}
	if !sinceTime.IsZero() {
		conds = append(conds, "updated_at >= ?")
		args = append(args, sinceTime.UTC())
	}
	if envID != "" {
		conds = append(conds, "env_id = ?")
		args = append(args, envID)
	}
	if device != "" {
		conds = append(conds, "device = ?")
		args = append(args, device)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY data_date"
	rows, err := gm.Repo.Conn.Query(ctx, query, args...)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()

	files := make([]GuardiumRestoreFile, 0)
	var totalBytes uint64
	for rows.Next() {
		var f GuardiumRestoreFile
		if err := rows.Scan(&f.EnvID, &f.FileName, &f.FilePath, &f.Device, &f.DataDate, &f.FormatVersion, &f.SizeBytes, &f.Status, &f.Sessions, &f.SQLs, &f.Duplicates, &f.LastError, &f.RestoredAt, &f.RestoreDurationSec, &f.IgnoredSamples, &f.UpdatedAt, &f.HasSamples); err == nil {
			if f.FilePath == "" && envPaths[f.EnvID] != "" {
				f.FilePath = envPaths[f.EnvID]
			}
			files = append(files, f)
			totalBytes += f.SizeBytes
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"files": files, "total_files": len(files), "total_bytes": totalBytes, "incremental": !sinceTime.IsZero()})
}

// resetRestoreFiles resets every file of an env back to 'available' so
// a job can re-process everything from scratch. It touches only the file
// states of that environment; the activity table or the data of other sources is not deleted.
func (gm *GuardiumManager) resetRestoreFiles(ctx context.Context, envID string) error {
	if err := gm.ensureRestoreTables(ctx); err != nil {
		return err
	}
	if err := gm.Repo.Conn.Exec(ctx, `
		ALTER TABLE guardium_restore_files UPDATE
			status = 'available', sessions = 0, sqls = 0, duplicates = 0, restore_duration_sec = 0, ignored_samples = '', last_error = '', restored_at = toDateTime(0)
		WHERE env_id = ? AND status != 'error' SETTINGS mutations_sync = 1`, envID); err != nil {
		return fmt.Errorf("durumlar resetlenemedi: %w", err)
	}
	return nil
}

// RestoreFilesDeleteSecretErrorsHandler removes files with shared secret verification errors from guardium_restore_files.
func (gm *GuardiumManager) RestoreFilesDeleteSecretErrorsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST veya DELETE gerekli", "POST or DELETE required"))
		return
	}
	var req struct {
		EnvID string `json:"env_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.EnvID == "" {
		req.EnvID = r.URL.Query().Get("env_id")
	}
	// The environment is required: an empty env_id used to be applied to all environments.
	req.EnvID = strings.TrimSpace(req.EnvID)
	if req.EnvID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli: önce bir ortam seçin", "env_id is required: select an environment first"))
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := gm.ensureRestoreTables(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	var count uint64
	countQuery := `SELECT count() FROM guardium_restore_files FINAL WHERE 
		env_id = ? AND 
		(status = 'secret_error' OR (status = 'error' AND (
			lower(last_error) LIKE '%shared secret%' OR
			lower(last_error) LIKE '%secret%' OR
			lower(last_error) LIKE '%bad session key%' OR
			lower(last_error) LIKE '%decryption failed%' OR
			lower(last_error) LIKE '%decrypt%' OR
			lower(last_error) LIKE '%yanlış secret%' OR
			lower(last_error) LIKE '%şifre%'
		)))`
	_ = gm.Repo.Conn.QueryRow(ctx, countQuery, req.EnvID).Scan(&count)

	deleteQuery := `ALTER TABLE guardium_restore_files DELETE WHERE 
		env_id = ? AND 
		(status = 'secret_error' OR (status = 'error' AND (
			lower(last_error) LIKE '%shared secret%' OR
			lower(last_error) LIKE '%secret%' OR
			lower(last_error) LIKE '%bad session key%' OR
			lower(last_error) LIKE '%decryption failed%' OR
			lower(last_error) LIKE '%decrypt%' OR
			lower(last_error) LIKE '%yanlış secret%' OR
			lower(last_error) LIKE '%şifre%'
		))) SETTINGS mutations_sync = 1`

	if err := gm.Repo.Conn.Exec(ctx, deleteQuery, req.EnvID); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("shared secret hatalı dosyalar silinemedi: ", "files with a wrong shared secret could not be deleted: ", err))
		return
	}

	log.Printf("[restore] env=%s: %d files with a wrong shared secret were removed from the list", req.EnvID, count)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":        "ok",
		"deleted_count": count,
		"message":       fmt.Sprintf("%d adet shared secret hatalı dosya listeden kaldırıldı.", count),
		"message_en":    fmt.Sprintf("%s with a wrong shared secret %s removed from the list.", enCount(count, "file", "files"), pluralWord(count, "was", "were")),
	})
}

func (gm *GuardiumManager) RestoreStartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		EnvID string   `json:"env_id"`
		Files []string `json:"files"`
		Reset bool     `json:"reset"`
		// Old clients could send this flag, which emptied the whole activity table;
		// the feature was removed. So as not to silently do something else,
		// the request is rejected if true comes.
		LegacyClearActivity bool `json:"clear_activity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.EnvID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
		return
	}
	if req.LegacyClearActivity {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("clear_activity artık desteklenmiyor: geri yükleme aktivite verisini silmez", "clear_activity is no longer supported: restore does not delete activity data"))
		return
	}

	leaseTTL := getRestoreLeaseTTL()
	if leaseTTL <= 0 || !time.Now().UTC().Add(leaseTTL).After(time.Now().UTC()) {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz restore lease TTL: ", "invalid restore lease TTL: ", jobs.ErrInvalidTTL))
		return
	}

	remoteCtx, remoteCancel := context.WithTimeout(r.Context(), 5*time.Second)
	remote := remoteRestoreJob(remoteCtx)
	remoteCancel()
	if remote != nil {
		writeJSONErrorLoc(w, http.StatusConflict, L("başka bir küme düğümünde süren bir restore işi var; bitmesini bekleyin ya da durdurun", "a restore job is running on another cluster node; wait for it to finish or stop it"))
		return
	}

	jobCtx, jobCancel := context.WithCancel(gm.BaseContext())

	restoreRunLock.Lock()
	if restoreActive || restoreStopping {
		restoreRunLock.Unlock()
		jobCancel()
		writeJSONErrorLoc(w, http.StatusConflict, L("zaten çalışan veya durdurulmakta olan bir restore işi var", "a restore job is already running or stopping"))
		return
	}
	restoreActive = true
	restoreStopping = false
	restoreUserCancel.Store(false)
	restoreCancel = jobCancel
	restoreDoneChan = make(chan struct{})
	doneCh := restoreDoneChan
	restoreRunLock.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if req.Reset {
		if err := gm.resetRestoreFiles(ctx, req.EnvID); err != nil {
			jobCancel()
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreCancel = nil
			close(doneCh)
			restoreRunLock.Unlock()
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("dosyalar resetlenemedi: ", "files could not be reset: ", err))
			return
		}
	}

	env, err := gm.getRestoreEnvByID(ctx, req.EnvID)
	if err != nil {
		jobCancel()
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		close(doneCh)
		restoreRunLock.Unlock()
		writeJSONErrorFrom(w, http.StatusNotFound, err)
		return
	}

	var sshPass string
	var err1 error
	if normalizeArchiveSourceType(env.SourceType) != ArchiveSourceLocal {
		sshPass, err1 = decryptPassword(env.SSHPasswordEnc)
	}
	secret, err2 := restoreSecretFor(env)
	if err1 != nil || err2 != nil {
		jobCancel()
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		if doneCh != nil {
			close(doneCh)
		}
		restoreRunLock.Unlock()
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("credential çözülemedi", "credential could not be decrypted"))
		return
	}

	// Resolve selected files (validate against known listing; fall back to parse)
	known := make(map[string]GuardiumRestoreFile)
	knownStates := make(map[string]restoreFileState)
	if rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT env_id, file_name, file_path, device, data_date, format_version, size_bytes, status
		FROM guardium_restore_files FINAL WHERE env_id = ?`, env.EnvID); err == nil {
		for rows.Next() {
			var f GuardiumRestoreFile
			var st string
			if rows.Scan(&f.EnvID, &f.FileName, &f.FilePath, &f.Device, &f.DataDate, &f.FormatVersion, &f.SizeBytes, &st) == nil {
				known[f.FileName] = f
				knownStates[f.FileName] = restoreFileState{file: f, status: st}
			}
		}
		rows.Close()
	}
	selected := make([]GuardiumRestoreFile, 0, len(req.Files))
	for _, name := range req.Files {
		if f, ok := known[name]; ok {
			selected = append(selected, f)
			continue
		}
		if parsed, ok := parseGuardiumArchiveName(name); ok && parsed.IsArchive {
			selected = append(selected, GuardiumRestoreFile{
				EnvID: env.EnvID, FileName: name, Device: parsed.Device,
				DataDate: parsed.DataDate, FormatVersion: parsed.FmtVer,
			})
		}
	}
	if len(selected) == 0 {
		jobCancel()
		restoreRunLock.Lock()
		restoreActive = false
		restoreStopping = false
		restoreCancel = nil
		if doneCh != nil {
			close(doneCh)
		}
		restoreRunLock.Unlock()
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçerli arşiv dosyası seçilmedi", "no valid archive file selected"))
		return
	}
	// Start-of-month rule (guardium_static_meta.go): for mid-month days the 1st of that month and of the next month (if not yet restored) is added; Guardium
	// archives the static tables (object, verb, access) in full on the 1st of the month. Resume does not change the original selection.
	var companions []GuardiumRestoreFile
	if r.Header.Get(restoreResumeHeader) == "" {
		companions = monthStartCompanions(selected, knownStates)
		if len(companions) > 0 {
			selected = append(selected, companions...)
			log.Printf("[restore] start-of-month rule: %d companion files queued (%s)", len(companions), companions[0].FileName)
		}
	}
	companionNames := make([]string, 0, len(companions))
	for _, f := range companions {
		companionNames = append(companionNames, f.FileName)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].DataDate.Before(selected[j].DataDate) })
	// On resume the original selection is kept; on a new start the selection is saved.
	if r.Header.Get(restoreResumeHeader) == "" {
		names := make([]string, 0, len(selected))
		for _, f := range selected {
			names = append(names, f.FileName)
		}
		if err := gm.Repo.Conn.Exec(ctx, "INSERT INTO guardium_restore_selection (env_id, files) VALUES (?, ?)", env.EnvID, names); err != nil {
			log.Printf("[restore] could not save the selection (Resume cannot be used): %v", err)
		}
	}

	go func() {
		defer close(doneCh)
		gm.runRestoreJob(jobCtx, env, sshPass, secret, selected)
	}()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "started", "files": len(selected), "companions": companionNames})
}

// activeJobFinder: a job store that can find the running job (whichever worker it is on) (PostgreSQL and the memory store).
type activeJobFinder interface {
	ActiveJob(ctx context.Context, jobType string) (*jobs.Job, error)
}

// remoteRestoreJob returns the restore job whose lease is running not on this worker but on another worker. In cluster mode the other node's worker takes over a job left half-done after a patch or node
// loss; if progress, stop and conflict checks looked only at the local state the UI would show "not running", Stop would not work and a second restore could be started.
func remoteRestoreJob(ctx context.Context) *jobs.Job {
	f, ok := restoreJobStore.(activeJobFinder)
	if !ok {
		return nil
	}
	j, err := f.ActiveJob(ctx, jobs.TypeRestore)
	if err != nil || j == nil || j.OwnerID == getRestoreWorkerID() {
		return nil
	}
	return j
}

func (gm *GuardiumManager) RestoreProgressHandler(w http.ResponseWriter, r *http.Request) {
	p := getRestoreProgress()
	if !p.IsRunning {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		j := remoteRestoreJob(ctx)
		cancel()
		if j != nil {
			p = GuardiumRestoreProgress{
				EnvID: j.Metadata["env_id"], IsRunning: true, CurrentFile: j.CurrentItem, CurrentStage: j.CurrentStage,
				FilesTotal: j.ItemsTotal, FilesDone: j.ItemsDone, UpdatedAt: j.UpdatedAt,
				Remote: true, RemoteWorker: j.OwnerID, EventsProcessed: j.EventsProcessed,
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

func (gm *GuardiumManager) RestoreStopHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	restoreRunLock.Lock()
	if !restoreActive {
		restoreRunLock.Unlock()
		// If the job runs on another node's worker the job record is cancelled: that worker cannot renew its lease and stops within one heartbeat.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if j := remoteRestoreJob(ctx); j != nil {
			if err := restoreJobStore.CancelJob(ctx, j.ID); err != nil {
				writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("başka düğümdeki restore işi durdurulamadı: ", "the restore job on the other node could not be stopped: ", err))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{"status": "stopping", "remote": true})
			return
		}
		writeJSONErrorLoc(w, http.StatusBadRequest, L("çalışan aktif bir restore işi yok", "there is no active restore job running"))
		return
	}
	restoreStopping = true
	restoreUserCancel.Store(true)
	cancel := restoreCancel
	doneCh := restoreDoneChan
	restoreRunLock.Unlock()

	if cancel != nil {
		cancel()
	}

	// Stop started; the state is marked as 'stopping'
	setRestoreProgress(func(p *GuardiumRestoreProgress) {
		p.CurrentStage = "stopping"
		p.LastError = "İşlem durduruluyor"
	})

	// Wait for the background restore job to unwind properly
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.CurrentStage = "cancelled"
				p.LastError = "İşlem durduruldu"
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "stopping"})
}

// Register MySQL driver (import side effect is in mysql package; kept explicit for clarity).
var _ = mysql.MySQLDriver{}
var _ clickhouse.Compression

// logIDSet keeps how many times the log ids in a file were seen, with a 16-byte fixed key;
// since it holds no pointers the GC does not scan this (million-entry) map and it uses ~3x less memory
// than a string key.
type logIDSet struct{ m map[[16]byte]uint32 }

func newLogIDSet() *logIDSet { return &logIDSet{m: make(map[[16]byte]uint32, 1<<16)} }

func logIDKey(id string) [16]byte {
	var k [16]byte
	hexStr := strings.ReplaceAll(id, "-", "")
	if len(hexStr) == 32 {
		if _, err := hex.Decode(k[:], []byte(hexStr)); err == nil {
			return k
		}
	}
	sum := sha256.Sum256([]byte(id))
	copy(k[:], sum[:16])
	return k
}

// occurrence returns how many times the id has been seen in this file (0 on the first sighting).
func (s *logIDSet) occurrence(id string) int {
	k := logIDKey(id)
	n := s.m[k]
	s.m[k] = n + 1
	return int(n)
}

// restoreLookupState determines once, at the first batch, whether a file's "does the log exist" query is needed
// (put in ctx at the start of the stream).
type restoreLookupState struct {
	startedAt time.Time
	decided   bool
	lookup    bool

	// "Ignored" diagnostics (see guardium_restore_ignored.go)
	stats            IgnoredStats
	db               *sql.DB // to read the raw rows of the archive (AGG_TMP)
	fileName         string
	compared         uint64
	sampledIdentical int
	sampledDifferent int
}

type restoreLookupKey struct{}

// restoreSourceFileKey carries the name of the archive file being restored in ctx.
type restoreSourceFileKey struct{}

func restoreShouldLookup(ctx context.Context, gm *GuardiumManager, origin string, candidates []IngestRecordCandidate) bool {
	st, _ := ctx.Value(restoreLookupKey{}).(*restoreLookupState)
	if !strings.HasPrefix(origin, "restore:") || st == nil {
		return true // the live path and calls without state always check
	}
	if st.decided {
		return st.lookup
	}
	st.decided = true
	st.lookup = true // if unsure, check
	if len(candidates) == 0 {
		return st.lookup
	}
	minTs, maxTs := candidates[0].SQLTimestamp, candidates[0].SQLTimestamp
	for i := range candidates {
		if t := candidates[i].SQLTimestamp; t.Before(minTs) {
			minTs = t
		} else if t.After(maxTs) {
			maxTs = t
		}
	}
	var n uint64
	err := gm.Repo.Conn.QueryRow(ctx,
		"SELECT count() FROM global_db_activity_logs WHERE sql_timestamp BETWEEN ? AND ? AND received_at < ?",
		minTs.Add(-48*time.Hour), maxTs.Add(48*time.Hour), st.startedAt).Scan(&n)
	if err == nil && n == 0 {
		st.lookup = false
	}
	return st.lookup
}

// restoreBatchMaxBytes is the approximate raw-data ceiling of a single ClickHouse batch.
const restoreBatchMaxBytes = 24 << 20

// restoreResumeHeader indicates that RestoreResumeHandler called the start handler.
const restoreResumeHeader = "X-QS-Restore-Resume"

// remainingRestoreFiles returns the not yet completed (not done) files of the last selection for env.
func (gm *GuardiumManager) remainingRestoreFiles(ctx context.Context, envID string) (remaining []string, total int, err error) {
	var selection []string
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT files FROM guardium_restore_selection FINAL WHERE env_id = ?", envID).Scan(&selection); err != nil {
		return nil, 0, nil // no selection: nothing to resume
	}
	total = len(selection)
	if total == 0 {
		return nil, 0, nil
	}
	done := make(map[string]bool, total)
	rows, qErr := gm.Repo.Conn.Query(ctx, "SELECT file_name FROM guardium_restore_files FINAL WHERE env_id = ? AND status = 'done' AND file_name IN (?)", envID, selection)
	if qErr != nil {
		return nil, total, qErr
	}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			done[name] = true
		}
	}
	rows.Close()
	for _, name := range selection {
		if !done[name] {
			remaining = append(remaining, name)
		}
	}
	return remaining, total, nil
}

// RestoreResumeHandler: GET ?env_id= -> {remaining,total}; POST {env_id} -> restarts the restore with the remaining
// files of the last selection (to resume a stopped or errored job).
func (gm *GuardiumManager) RestoreResumeHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := gm.ensureRestoreTables(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		envID := r.URL.Query().Get("env_id")
		if envID == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
			return
		}
		remaining, total, err := gm.remainingRestoreFiles(ctx, envID)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"env_id": envID, "remaining": len(remaining), "total": total})
	case http.MethodPost:
		var req struct {
			EnvID string `json:"env_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.EnvID == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
			return
		}
		remaining, _, err := gm.remainingRestoreFiles(ctx, req.EnvID)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if len(remaining) == 0 {
			writeJSONErrorLoc(w, http.StatusConflict, L("devam ettirilecek tamamlanmamış dosya yok", "there are no unfinished files to resume"))
			return
		}
		body, _ := json.Marshal(map[string]interface{}{"env_id": req.EnvID, "files": remaining})
		startReq := r.Clone(r.Context())
		startReq.Body = io.NopCloser(bytes.NewReader(body))
		startReq.ContentLength = int64(len(body))
		startReq.Header.Set(restoreResumeHeader, "1")
		gm.RestoreStartHandler(w, startReq)
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET veya POST gerekli", "GET or POST required"))
	}
}

// logArchiveInventory writes the row counts and event counts of the tables imported from the archive
// to the log: to check that the data we loaded agrees with the event count in Guardium.
// GDM_CONSTRUCT_INSTANCE.COUNT is the total number of executions that ran in a period; GDM_CONSTRUCT_TEXT
// holds only the text rows of the executions recorded as Full SQL.
func logArchiveInventory(ctx context.Context, db *sql.DB, fileName string) {
	type q struct{ name, query string }
	queries := []q{
		{"sessions", "SELECT COUNT(*) FROM AGG_TMP.GDM_SESSION"},
		{"sessions_open(SESSION_END NULL)", "SELECT COUNT(*) FROM AGG_TMP.GDM_SESSION WHERE SESSION_END IS NULL"},
		{"sessions_inactive(INACTIVE_FLAG<>0)", "SELECT COUNT(*) FROM AGG_TMP.GDM_SESSION WHERE INACTIVE_FLAG <> 0"},
		{"access_dim", "SELECT COUNT(*) FROM AGG_TMP.GDM_ACCESS_DIM"},
		{"instances", "SELECT COUNT(*) FROM AGG_TMP.GDM_CONSTRUCT_INSTANCE"},
		{"instances_sum_COUNT", "SELECT COALESCE(SUM(`COUNT`),0) FROM AGG_TMP.GDM_CONSTRUCT_INSTANCE"},
		{"instances_sum_COUNT_FAILED", "SELECT COALESCE(SUM(COUNT_FAILED),0) FROM AGG_TMP.GDM_CONSTRUCT_INSTANCE"},
		{"texts(full_sql_rows)", "SELECT COUNT(*) FROM AGG_TMP.GDM_CONSTRUCT_TEXT"},
		{"texts_failed(SUCCESS=0)", "SELECT COUNT(*) FROM AGG_TMP.GDM_CONSTRUCT_TEXT WHERE SUCCESS = 0"},
		{"objects", "SELECT COUNT(*) FROM AGG_TMP.GDM_OBJECT"},
		{"sentences", "SELECT COUNT(*) FROM AGG_TMP.GDM_SENTENCE"},
	}
	var parts []string
	for _, item := range queries {
		var n int64
		if err := db.QueryRowContext(ctx, item.query).Scan(&n); err != nil {
			parts = append(parts, item.name+"=?")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%d", item.name, n))
	}
	log.Printf("[restore] %s: archive inventory: %s", fileName, strings.Join(parts, " "))
}

// enrichWindowMatches: whether the event's (sql_timestamp, UTC) falls within the time range of the session whose info was obtained. The session start/end
// texts have no time zone (may be Guardium local time): a one-day margin is left. If the start cannot be read it does not count as a match.
// sessionEndRefresh: should the session end in the row be replaced by a later end of the same session arriving afterwards (start text exactly the same and not empty)?
// If the start differs it is another session with the same number (Guardium reuses numbers): not touched.
func sessionEndRefresh(rowStart, rowEnd, srcStart, srcEnd string) bool {
	rowStart, srcStart = strings.TrimSpace(rowStart), strings.TrimSpace(srcStart)
	if rowStart == "" || rowStart != srcStart || strings.TrimSpace(srcEnd) == "" {
		return false
	}
	const layout = "2006-01-02 15:04:05"
	re, err1 := time.ParseInLocation(layout, strings.TrimSpace(rowEnd), time.UTC)
	se, err2 := time.ParseInLocation(layout, strings.TrimSpace(srcEnd), time.UTC)
	return err1 == nil && err2 == nil && se.After(re)
}

func enrichWindowMatches(ts time.Time, sessionStart, sessionEnd string) bool {
	const layout = "2006-01-02 15:04:05"
	const slack = 24 * time.Hour
	start, err := time.ParseInLocation(layout, strings.TrimSpace(sessionStart), time.UTC)
	if err != nil {
		return false
	}
	if ts.Before(start.Add(-slack)) {
		return false
	}
	if e := strings.TrimSpace(sessionEnd); e != "" {
		if end, err := time.ParseInLocation(layout, e, time.UTC); err == nil && ts.After(end.Add(slack)) {
			return false
		}
	}
	return true
}

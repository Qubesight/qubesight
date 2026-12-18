// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/restoremode"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Disaster restore, ClickHouse part. The installer restores PostgreSQL (settings, users, keys) and finishes; the ClickHouse data -
// the newest ClickHouse backup in the locked store, the catalog of blocks written after the PostgreSQL backup and the rows written
// after the ClickHouse backup - comes back in this job, inside the running control plane. The job state lives in PostgreSQL
// (system_settings 'disaster_restore'): while it is pending or running the system is in restore mode (package restoremode).
// An interrupted job (restart, crash) starts again; tables that an earlier attempt restored are not restored twice.

const lockDisasterRestore int64 = 0x5153445253540d0d // "QSDRST": one disaster restore job at a time

// DisasterRestoreState is the persisted job state. Access to the locked store is kept (encrypted) only until the job is done.
type DisasterRestoreState struct {
	Status        string     `json:"status"`
	CreatedAt     time.Time  `json:"created_at"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	Attempts      int        `json:"attempts"`

	Endpoint   string `json:"endpoint,omitempty"` // host:port of the locked store as THIS server reaches it
	Secure     bool   `json:"secure,omitempty"`
	Region     string `json:"region,omitempty"`
	Bucket     string `json:"bucket,omitempty"`
	AccessKey  string `json:"access_key,omitempty"`
	SecretEnc  string `json:"secret_enc,omitempty"`
	CAPEM      string `json:"ca_pem,omitempty"` // public CA certificate of the https endpoint given by the installer
	HotDays    int    `json:"hot_days"`
	NoCHBackup bool   `json:"no_clickhouse_backup,omitempty"`

	Phase        string     `json:"phase,omitempty"` // clickhouse | catalog | rehydrate
	Backup       string     `json:"backup,omitempty"`
	BackupAt     *time.Time `json:"backup_at,omitempty"`
	TablesTotal  int        `json:"tables_total"`
	TablesDone   []string   `json:"tables_done,omitempty"`
	CurrentTable string     `json:"current_table,omitempty"`
	// Progress: what the RESTORE of the current table has read from the backup so far (the record of progressDetail + table, table_no, tables_total); only while a table runs.
	Progress map[string]any `json:"progress,omitempty"`
	Rows     uint64         `json:"rows"`
	Failed   []string       `json:"failed,omitempty"` // "table: error" of the last attempt
	Error    string         `json:"error,omitempty"`
	// LiveSince: the job failed and the system ran normally (ingest wrote live rows) from this moment until an administrator retried it.
	// A retry then never empties the event table (it would delete those live rows): its missing rows come from the locked store
	// instead, without rewriting rows that are already there.
	LiveSince    *time.Time `json:"live_since,omitempty"`
	RehydrateAll bool       `json:"rehydrate_all,omitempty"`

	Catalog   *CatalogReport   `json:"catalog,omitempty"`
	Rehydrate *RehydrateReport `json:"rehydrate,omitempty"`

	// Source: the backup location (minio: the locked store, default | sftp). With SFTP the ClickHouse tables return from the stream backup on SFTP, the activity rows
	// from the locked store if it is reachable, otherwise from the daily log copies on SFTP.
	Source          string             `json:"source,omitempty"`
	Logs            *OffsiteLogRestore `json:"logs,omitempty"`
	LogsDone        string             `json:"logs_done,omitempty"`
	ColdUnreachable string             `json:"cold_unreachable,omitempty"`
	// CHStreamDone: the ClickHouse stream backup on SFTP was read up to its end record and returned all the tables. Only this flag counts the ClickHouse
	// stage as finished (the table count would be short in an attempt left half done).
	CHStreamDone bool `json:"ch_stream_done,omitempty"`
}

// disasterProgressEvery: the state is saved with the running RESTORE's counters at most this often (the table progress saves every 2 s on its own).
const disasterProgressEvery = 5 * time.Second

// disasterColdFallbackAttempt: on a return from SFTP, if the locked store in the restored setting is unreachable from this attempt on, the logs are loaded from the SFTP
// copies (in the earlier ones the job is retried: a temporary network error must not permanently disable the locked store).
const disasterColdFallbackAttempt = 3

// DisasterCHParams is what the installer hands over after the PostgreSQL restore.
type DisasterCHParams struct {
	Endpoint   string
	Secure     bool
	Region     string
	Bucket     string
	AccessKey  string
	SecretKey  string
	HotDays    int // 0: the restored hot-day setting; <0: do not fill from the locked store
	NoCHBackup bool
	Source     string // minio (default) | sftp
	CAPEM      string // the CA of the https endpoint (installer --ca-file; the cluster CA for the witness archive)
}

// disasterRetryWaits: wait before attempt 2, 3, ... ; after the last one the job is failed and restore mode ends.
var disasterRetryWaits = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}

// disasterGrace: before the first attempt touches ClickHouse every process must have seen restore mode (gate cache 5 s, worker 5 s).
var disasterGrace = 15 * time.Second

func loadDisasterRestore(ctx context.Context, db *sql.DB) (DisasterRestoreState, bool, error) {
	var st DisasterRestoreState
	if db == nil {
		return st, false, errNoDB
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, restoremode.SettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, false, err
	}
	return st, true, nil
}

func saveDisasterRestore(ctx context.Context, db *sql.DB, st *DisasterRestoreState) error {
	if db == nil {
		return errNoDB
	}
	st.UpdatedAt = time.Now().UTC()
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, restoremode.SettingKey, string(b))
	restoremode.Invalidate()
	return err
}

// BeginDisasterCHRestore records the ClickHouse part of a disaster restore as pending: restore mode starts now, the job runs in the
// control plane (or in the caller, RunDisasterRestore).
func BeginDisasterCHRestore(ctx context.Context, db *sql.DB, p DisasterCHParams) error {
	st := DisasterRestoreState{Status: restoremode.StatusPending, CreatedAt: time.Now().UTC(), Endpoint: p.Endpoint, Secure: p.Secure,
		Region: p.Region, Bucket: p.Bucket, AccessKey: p.AccessKey, CAPEM: p.CAPEM, HotDays: p.HotDays, NoCHBackup: p.NoCHBackup, Source: p.Source}
	if p.SecretKey != "" {
		enc, err := secrets.Encrypt(p.SecretKey)
		if err != nil {
			return err
		}
		st.SecretEnc = enc
	}
	return saveDisasterRestore(ctx, db, &st)
}

// disasterSource builds the locked-store address: the installer's values first, else the restored cold-tier setting.
func (a *Assurance) disasterSource(ctx context.Context, st DisasterRestoreState) (recovery.S3Source, error) {
	cfg, _, err := a.ColdTier.Config(ctx)
	if err != nil && st.Endpoint == "" {
		return recovery.S3Source{}, err
	}
	endpoint, secure, region, bucket, access, secret := cfg.Endpoint, cfg.Secure, cfg.Region, cfg.Bucket, cfg.AccessKey, cfg.SecretKey
	caPEM := cfg.CAPEM
	if st.Endpoint != "" {
		endpoint, secure = st.Endpoint, st.Secure
		caPEM = st.CAPEM // the installer's address brings its own CA (or none)
	}
	if st.Bucket != "" {
		bucket = st.Bucket
	}
	if st.Region != "" {
		region = st.Region
	}
	if st.AccessKey != "" {
		access = st.AccessKey
		secret = ""
		if st.SecretEnc != "" {
			if secret, err = secrets.Decrypt(st.SecretEnc); err != nil {
				return recovery.S3Source{}, fmt.Errorf("locked store secret cannot be decrypted: %w", err)
			}
		}
	}
	if endpoint == "" || bucket == "" {
		return recovery.S3Source{}, errors.New("locked store address is missing (no installer value and no cold-tier setting)")
	}
	if region == "" {
		region = "us-east-1"
	}
	scheme := "http://"
	if secure {
		scheme = "https://"
	}
	return recovery.S3Source{Endpoint: scheme + endpoint, Region: region, Bucket: bucket,
		Prefix: strings.TrimSuffix(backupdest.BackupPrefix, "/"), AccessKey: access, SecretKey: secret, CAPEM: caPEM}, nil
}

// RunDisasterRestoreAttempt runs one attempt of the pending job. It returns the state after the attempt; ran=false means there was
// nothing to do (no pending job, next attempt not due yet, or another instance runs it).
func (a *Assurance) RunDisasterRestoreAttempt(ctx context.Context) (DisasterRestoreState, bool, error) {
	db := a.GM.getDB()
	st, ok, err := loadDisasterRestore(ctx, db)
	if err != nil || !ok || !restoremode.HoldsWrites(st.Status) {
		return st, false, err
	}
	if st.NextAttemptAt != nil && time.Now().Before(*st.NextAttemptAt) {
		return st, false, nil
	}
	release, locked, err := clusterTryLock(ctx, db, lockDisasterRestore)
	if err != nil || !locked {
		return st, false, err
	}
	defer release()
	// Re-read under the lock: another instance may have finished it meanwhile.
	if st, ok, err = loadDisasterRestore(ctx, db); err != nil || !ok || !restoremode.HoldsWrites(st.Status) {
		return st, false, err
	}
	now := time.Now().UTC()
	first := st.StartedAt == nil
	if first {
		st.StartedAt = &now
	}
	st.Status, st.NextAttemptAt, st.Error, st.Failed = restoremode.StatusRunning, nil, "", nil
	st.Attempts++
	if err := saveDisasterRestore(ctx, db, &st); err != nil {
		return st, true, err
	}
	if first {
		log.Printf("[disaster-restore] restore mode on: ingest, dashboards, alerts, notifications and cold-tier checks wait for the data")
		select {
		case <-ctx.Done():
			return st, true, ctx.Err()
		case <-time.After(disasterGrace):
		}
	}
	attemptErr := a.disasterAttempt(ctx, db, &st)
	if attemptErr == nil {
		done := time.Now().UTC()
		st.Status, st.FinishedAt, st.Phase, st.CurrentTable = restoremode.StatusDone, &done, "", ""
		st.AccessKey, st.SecretEnc = "", ""
		log.Printf("[disaster-restore] done in %s: %d tables, %d rows; restore mode off", done.Sub(*st.StartedAt).Round(time.Second), len(st.TablesDone), st.Rows)
	} else {
		st.Error = attemptErr.Error()
		if ctx.Err() != nil {
			// Shutdown: the job stays pending and starts again with the next process (not counted as a failed attempt).
			st.Status = restoremode.StatusPending
			st.Attempts--
		} else if st.Attempts > len(disasterRetryWaits) {
			fin := time.Now().UTC()
			st.Status, st.FinishedAt = restoremode.StatusFailed, &fin
			log.Printf("[disaster-restore] FAILED after %d attempts, restore mode off: %v", st.Attempts, attemptErr)
		} else {
			next := time.Now().UTC().Add(disasterRetryWaits[st.Attempts-1])
			st.Status, st.NextAttemptAt = restoremode.StatusPending, &next
			log.Printf("[disaster-restore] attempt %d failed, next attempt at %s: %v", st.Attempts, next.Format(time.RFC3339), attemptErr)
		}
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := saveDisasterRestore(saveCtx, db, &st); err != nil {
		return st, true, err
	}
	return st, true, attemptErr
}

func (a *Assurance) disasterAttempt(ctx context.Context, db *sql.DB, st *DisasterRestoreState) error {
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return errors.New("no ClickHouse connection")
	}
	save := func() {
		if err := saveDisasterRestore(ctx, db, st); err != nil && ctx.Err() == nil {
			log.Printf("[disaster-restore] progress not saved: %v", err)
		}
	}
	if st.Source == backupdest.MethodSFTP {
		return a.disasterAttemptSFTP(ctx, st, save)
	}
	if !st.NoCHBackup && (st.Backup == "" || len(st.TablesDone) < st.TablesTotal) {
		st.Phase = "clickhouse"
		save()
		src, err := a.disasterSource(ctx, *st)
		if err != nil {
			return err
		}
		if err := a.disasterRestoreTables(ctx, src, st, save); err != nil {
			return err
		}
	}
	st.Phase, st.CurrentTable = "catalog", ""
	save()
	cat, err := a.ColdTier.CatalogCatchUp(ctx)
	st.Catalog = &cat
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	if st.HotDays >= 0 {
		st.Phase = "rehydrate"
		save()
		var rep RehydrateReport
		if st.BackupAt != nil && !st.RehydrateAll {
			// Rows the locked store received after the ClickHouse backup, whatever their event day (rows already in ClickHouse are
			// not written again).
			rep, err = a.ColdTier.RehydrateReceivedSince(ctx, st.BackupAt.Add(-time.Hour))
		} else {
			rep, err = a.ColdTier.RehydrateHot(ctx, st.HotDays)
		}
		st.Rehydrate = &rep
		if err != nil {
			return fmt.Errorf("filling from the locked store: %w", err)
		}
	}
	return nil
}

// disasterRestoreTables restores the tables of the newest ClickHouse backup that an earlier attempt has not restored.
func (a *Assurance) disasterRestoreTables(ctx context.Context, src recovery.S3Source, st *DisasterRestoreState, save func()) error {
	b, err := recovery.LatestClickHouse(ctx, src)
	if err != nil {
		if strings.Contains(err.Error(), "yedeği yok") {
			log.Printf("[disaster-restore] no ClickHouse backup in the locked store: activity data comes from the locked store only")
			st.NoCHBackup = true
			return nil
		}
		return err
	}
	if st.Backup != "" && st.Backup != b.Folder {
		// A newer backup appeared between attempts: start over with it (tables of the old one are not mixed in).
		st.TablesDone = nil
	}
	sourceDB := ""
	for d, ts := range b.Tables {
		for _, t := range ts {
			if t == "global_db_activity_logs" {
				sourceDB = d
			}
		}
	}
	if sourceDB == "" {
		for d := range b.Tables {
			sourceDB = d
		}
	}
	folder := strings.TrimSuffix(b.Folder, "/")
	folder = folder[strings.LastIndex(folder, "/")+1:]
	at, err := time.Parse("20060102-150405", folder[:min(15, len(folder))])
	if err != nil {
		return fmt.Errorf("time of the ClickHouse backup cannot be read (%s)", b.Folder)
	}
	at = at.UTC()
	list := recovery.FolderTables(b.Tables, sourceDB)
	st.Backup, st.BackupAt, st.TablesTotal = b.Folder, &at, len(list)
	if !slices.Contains(list, coldActivityTbl) && !st.RehydrateAll {
		// When the locked store is the backup location the ClickHouse backup does not contain the activity table (its rows are in the locked files): the hot days are filled from there.
		st.RehydrateAll = true
		log.Printf("[disaster-restore] the ClickHouse backup has no %s: its hot days come from the locked store", coldActivityTbl)
	}
	done := map[string]bool{}
	for _, t := range st.TablesDone {
		done[t] = true
	}
	if st.LiveSince != nil && !done[coldActivityTbl] {
		done[coldActivityTbl] = true
		st.RehydrateAll = true
		log.Printf("[disaster-restore] %s is not emptied (live rows since %s): its missing rows come from the locked store", coldActivityTbl, st.LiveSince.Format(time.RFC3339))
	}
	before := map[string]bool{}
	for t := range done {
		before[t] = true
	}
	log.Printf("[disaster-restore] ClickHouse backup %s: %d tables (%d already restored), source database %s", b.Folder, len(list), len(done), sourceDB)
	lastSave := time.Time{}
	bumpTableGen()                    // the tables start being rewritten: table mode closes instantly
	defer InvalidateReportExecCache() // the restored (even if left half done) tables change the report results
	// The RESTORE of one table can run for hours: it reports what it has read from the backup into the state (shown in the banner and by GET /assurance/restore/status). chbackup calls the
	// callback from the goroutine that runs the restore, the same one that calls Progress below and save, so no lock is needed.
	curNo, curTotal := 0, 0
	var lastProgress time.Time
	rctx := chbackup.WithProgress(ctx, func(p chbackup.Progress) {
		if time.Since(lastProgress) < disasterProgressEvery {
			return
		}
		lastProgress = time.Now()
		d := progressDetail(p)
		d["table"], d["table_no"], d["tables_total"] = st.CurrentTable, curNo, curTotal
		st.Progress = d
		save()
	})
	defer func() { st.Progress = nil }()
	rep, err := recovery.RestoreClickHouseWith(rctx, a.GM.Repo.Conn, src, b, sourceDB, list, recovery.RestoreOptions{
		Done: done,
		Progress: func(current string, i, total int, rows uint64) {
			// The plan leaves out views and other non-data tables of the backup: the plan, not the backup listing, is the total.
			// Otherwise every later attempt would see "not all tables done" and list the whole backup again.
			st.CurrentTable, st.TablesTotal = current, total
			curNo, curTotal, st.Progress, lastProgress = i+1, total, nil, time.Time{}
			if current != "" {
				log.Printf("[disaster-restore] table %d/%d: %s", i+1, total, current)
			}
			if time.Since(lastSave) > 2*time.Second || current == "" {
				lastSave = time.Now()
				save()
			}
		},
	})
	if err != nil {
		return err
	}
	var failed []string
	for _, t := range rep.Tables {
		if t.Error != "" {
			failed = append(failed, t.Table+": "+t.Error)
			delete(done, t.Table)
			continue
		}
		if !before[t.Table] {
			st.Rows += t.Rows
		}
		done[t.Table] = true
	}
	st.TablesDone = st.TablesDone[:0]
	for t := range done {
		st.TablesDone = append(st.TablesDone, t)
	}
	sort.Strings(st.TablesDone)
	st.Failed = failed
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d tables not restored: %s", len(failed), len(list), strings.Join(failed, "; "))
	}
	return nil
}

// startDisasterRestoreJob runs a pending disaster restore (and resumes an interrupted one) in the background.
func (a *Assurance) startDisasterRestoreJob(ctx context.Context) {
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			if _, _, err := a.RunDisasterRestoreAttempt(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, errNoDB) {
				log.Printf("[disaster-restore] %v", err)
			}
			// Recovery from backup in a cluster: the first returning node's cluster job and the "return to my place" requests of the rebuilt servers.
			a.clusterRestoreTick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// RetryDisasterRestore puts a failed job back to pending: only the tables that failed are restored again.
func RetryDisasterRestore(ctx context.Context, db *sql.DB) (DisasterRestoreState, error) {
	st, ok, err := loadDisasterRestore(ctx, db)
	if err != nil {
		return st, err
	}
	if !ok || st.Status != restoremode.StatusFailed {
		return st, errL("yeniden denenecek başarısız bir felaket kurtarma yok", "no failed disaster restore to retry")
	}
	if st.LiveSince == nil {
		st.LiveSince = st.FinishedAt
	}
	st.Status, st.Attempts, st.NextAttemptAt, st.FinishedAt, st.Error = restoremode.StatusPending, 0, nil, nil, ""
	return st, saveDisasterRestore(ctx, db, &st)
}

// disasterRestoreView is what the UI sees (banner on every page, details for administrators). Store access is never returned.
type disasterRestoreView struct {
	Active       bool   `json:"active"`
	Status       string `json:"status"`
	Phase        string `json:"phase,omitempty"`
	TablesDone   int    `json:"tables_done"`
	TablesTotal  int    `json:"tables_total"`
	CurrentTable string `json:"current_table,omitempty"`
	// Progress: the running RESTORE of the current table (files/bytes read, time; table, table_no, tables_total). Only while the restore runs.
	Progress      map[string]any `json:"progress,omitempty"`
	Rows          uint64         `json:"rows"`
	Attempts      int            `json:"attempts"`
	Backup        string         `json:"backup,omitempty"`
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	UpdatedAt     time.Time      `json:"updated_at"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty"`
	NextAttemptAt *time.Time     `json:"next_attempt_at,omitempty"`
	Error         string         `json:"error,omitempty"`
	Failed        []string       `json:"failed,omitempty"`
	CanRetry      bool           `json:"can_retry"`
	// Source: the backup location (minio | sftp). LogFiles/LogDays: those loaded from the log copies on SFTP (the sftp_logs stage).
	Source   string `json:"source,omitempty"`
	LogFiles int    `json:"log_files,omitempty"`
	LogDays  int    `json:"log_days,omitempty"`
}

// viewOfDisasterRestore is the part of the status every signed-in user sees (the administrator's error detail is added by the handler).
func viewOfDisasterRestore(st DisasterRestoreState) disasterRestoreView {
	v := disasterRestoreView{Active: restoremode.HoldsWrites(st.Status), Status: st.Status, Phase: st.Phase, TablesDone: len(st.TablesDone),
		TablesTotal: st.TablesTotal, CurrentTable: st.CurrentTable, Rows: st.Rows, Attempts: st.Attempts, Backup: st.Backup,
		StartedAt: st.StartedAt, UpdatedAt: st.UpdatedAt, FinishedAt: st.FinishedAt, NextAttemptAt: st.NextAttemptAt, Source: st.Source}
	if v.Active {
		v.Progress = st.Progress
	}
	if st.Logs != nil {
		v.LogFiles, v.LogDays = st.Logs.Files, st.Logs.Days
	}
	return v
}

// handleRestoreStatus: GET /api/v1/assurance/restore/status - any signed-in user (the banner); errors only for administrators.
func (a *Assurance) handleRestoreStatus(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
		return
	}
	st, found, err := loadDisasterRestore(r.Context(), a.pg())
	if err != nil && !errors.Is(err, errNoDB) {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, disasterRestoreView{Status: "none"})
		return
	}
	v := viewOfDisasterRestore(st)
	if auth.NormalizeRole(u.Role) == auth.NormalizeRole(auth.RoleAdmin) {
		v.Error, v.Failed, v.CanRetry = st.Error, st.Failed, st.Status == restoremode.StatusFailed
	}
	writeJSON(w, http.StatusOK, v)
}

// handleRestoreRetry: POST /api/v1/assurance/restore/retry - administrator; a failed job restores its failed tables again.
func (a *Assurance) handleRestoreRetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	st, err := RetryDisasterRestore(r.Context(), a.pg())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	a.auditReq(r, AuditCatBackup, "disaster_restore_retry", "success", "disaster_restore", st.Backup, map[string]any{"failed": st.Failed})
	writeJSON(w, http.StatusOK, map[string]any{"status": st.Status})
}

// disasterAttemptSFTP is the ClickHouse part of a restore from an SFTP backup location: the tables of the newest ClickHouse stream backup,
// then the activity rows. When the restored settings have a reachable locked store its catalog and hot days are used (as with MinIO);
// otherwise every daily log copy on the SFTP server is loaded and the hot floor is cleared (there is no locked store to read older days from).
func (a *Assurance) disasterAttemptSFTP(ctx context.Context, st *DisasterRestoreState, save func()) error {
	b := a.Backup
	if b == nil {
		return errors.New("no backup service")
	}
	cfg := b.Config(ctx)
	if cfg.Method != BackupMethodSFTP {
		return errors.New("the restored backup settings do not use an SFTP backup location")
	}
	dest, err := b.backupDestination(ctx, cfg)
	if err != nil {
		return fmt.Errorf("SFTP backup location: %w", err)
	}
	defer dest.Close()
	keys := b.readKeys(ctx)
	if !st.NoCHBackup && !st.CHStreamDone {
		st.Phase = "clickhouse"
		save()
		name := st.Backup
		if name == "" {
			if name, err = latestCHStream(ctx, dest); err != nil {
				return err
			}
		}
		if name == "" {
			log.Printf("[disaster-restore] no ClickHouse backup on the SFTP server: activity data comes from the log copies only")
			st.NoCHBackup = true
		} else {
			base := strings.TrimSuffix(path.Base(name), ".qsc")
			if at, err := time.Parse("20060102-150405", strings.TrimPrefix(base, "qubesight-ch-")); err == nil {
				at = at.UTC()
				st.BackupAt = &at
			}
			st.Backup = name
			done := map[string]bool{}
			for _, t := range st.TablesDone {
				done[t] = true
			}
			problems, err := b.restoreCHStream(ctx, dest, name, keys, done, func(table string, rows uint64) {
				st.CurrentTable, st.Rows = table, st.Rows+rows
				st.TablesDone = append(st.TablesDone, table)
				log.Printf("[disaster-restore] table %s: %d rows", table, rows)
				save()
			})
			st.Failed, st.CurrentTable = problems, ""
			if err != nil {
				st.TablesTotal = max(st.TablesTotal, len(st.TablesDone)+len(problems)+1)
				return err
			}
			st.TablesTotal = len(st.TablesDone) + len(problems)
			if len(problems) > 0 {
				return fmt.Errorf("%d tables not restored: %s", len(problems), strings.Join(problems, "; "))
			}
			st.CHStreamDone = true
		}
	}
	if st.HotDays < 0 {
		return nil
	}
	if cc, _, err := a.ColdTier.Config(ctx); err == nil && cc.Enabled() && st.ColdUnreachable == "" {
		// N3: if the locked store is new/empty, the quarantine objects and late-row records on SFTP are written back TO it (before the catalogue catch-up, since it reads the manifests from the store).
		st.Phase = "catalog" // the stage the UI knows (the strip says "locked store catalogue"); no separate stage name was added
		save()
		if rep, err := b.restoreOffsiteAux(ctx, dest, keys); err != nil {
			if st.Attempts < disasterColdFallbackAttempt {
				return fmt.Errorf("restoring the quarantine and late-record copies into the locked store (attempt %d): %w", st.Attempts, err)
			}
			log.Printf("[disaster-restore] quarantine copies could not be restored into the locked store: %v", err)
			st.Failed = append(st.Failed, "quarantine copies: "+err.Error())
		} else {
			if rep.Files+rep.Manifests+rep.Records > 0 || len(rep.Failed) > 0 {
				log.Printf("[disaster-restore] quarantine copies: %d decisions checked, %d intact, %d files + %d records + %d decision records restored, %d failed", rep.Decisions, rep.Intact, rep.Files, rep.Records, rep.Manifests, len(rep.Failed))
			}
			st.Failed = append(st.Failed, rep.Failed...)
		}
		cat, err := a.ColdTier.CatalogCatchUp(ctx)
		if err == nil {
			st.Catalog = &cat
			st.Phase = "rehydrate"
			save()
			rep, err := a.ColdTier.RehydrateHot(ctx, st.HotDays)
			st.Rehydrate = &rep
			if err != nil {
				return fmt.Errorf("filling from the locked store: %w", err)
			}
			return nil
		}
		if st.Attempts < disasterColdFallbackAttempt {
			return fmt.Errorf("the locked store of the restored settings is not reachable (attempt %d; from attempt %d the SFTP log copies are used): %w", st.Attempts, disasterColdFallbackAttempt, err)
		}
		st.ColdUnreachable = err.Error()
		log.Printf("[disaster-restore] the locked store of the restored settings is not usable (%v): activity data comes from the SFTP log copies", err)
	}
	st.Phase = "sftp_logs"
	save()
	base := OffsiteLogRestore{}
	if st.Logs != nil {
		base = *st.Logs
	}
	rep, err := b.restoreOffsiteLogs(ctx, dest, keys, st.LogsDone, func(r OffsiteLogRestore) {
		st.LogsDone = r.Last
		st.Logs = &OffsiteLogRestore{Files: base.Files + r.Files, Days: base.Days + r.Days, Rows: base.Rows + r.Rows, Last: r.Last, Ranged: base.Ranged + r.Ranged,
			Failed: append(append([]string(nil), base.Failed...), r.Failed...)}
		save()
	})
	if err != nil {
		return err
	}
	if st.Logs != nil && len(st.Logs.Failed) > 0 {
		// Copies that cannot be opened or are corrupt do not stop the job (the other days return); the files that did not return are shown in the state and on the strip.
		st.Failed = append([]string(nil), st.Logs.Failed...)
	}
	if rep.Files == 0 && st.Logs == nil {
		st.Logs = &OffsiteLogRestore{}
	}
	// Every day is in ClickHouse now: no query may look for older months in a locked store.
	if db := b.db(); db != nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingColdFloor)
	}
	return nil
}

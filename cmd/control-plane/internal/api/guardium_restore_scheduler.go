// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Automatic restore is controlled per environment, independently of live ingestion.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"
)

// StartRestoreScheduler runs the archive scan + automatic restore once a day
// according to the env hour setting. The hour window is caught by a 1-minute ticker.
func (gm *GuardiumManager) StartRestoreScheduler() {
	go func() {
		log.Println("[restore-scheduler] started (daily automatic restore according to the env time setting)")
		for {
			time.Sleep(60 * time.Second)
			gm.runRestoreSchedulerTick()
		}
	}()
}

// runScheduledRestoreForEnv, for a single env: scan -> register new files in CH ->
// secret verification -> restore the 'available'/'discovered' files.
func (gm *GuardiumManager) runScheduledRestoreForEnv(ctx context.Context, env *GuardiumRestoreEnvFull) {
	log.Printf("[restore-scheduler] starting the automatic restore for %s (%s) (target time: %02d:%02d)", env.Name, env.EnvID, env.AutoRestoreHour, env.AutoRestoreMinute)

	// If another restore (manual or of a previous env) is running, do not write today's date stamp;
	// let it retry on the next tick (1 minute later).
	restoreRunLock.Lock()
	if restoreActive {
		restoreRunLock.Unlock()
		log.Printf("[restore-scheduler] %s: another restore is in progress, will retry at the next tick", env.EnvID)
		return
	}
	restoreRunLock.Unlock()

	var sshPass string
	if normalizeArchiveSourceType(env.SourceType) != ArchiveSourceLocal {
		pass, err := decryptPassword(env.SSHPasswordEnc)
		if err != nil {
			log.Printf("[restore-scheduler] %s: could not decrypt the password: %v", env.EnvID, err)
			return
		}
		sshPass = pass
	}

	// 1) Scan, registration of new files in ClickHouse and secret verification
	// Failed files of the last 7 data days are retried on every automatic round (not only the "discovered" ones): otherwise a day that failed once is never restored again
	// and the live rows of that day never merge with the archive.
	scanCtx := context.WithValue(ctx, retestErrorsSinceKey{}, time.Now().UTC().AddDate(0, 0, -7).Truncate(24*time.Hour))
	files, inserted, err := gm.ScanAndRegisterArchiveFiles(scanCtx, env, sshPass, true)
	if err != nil {
		log.Printf("[restore-scheduler] %s: scan and file record error: %v", env.EnvID, err)
		return
	}

	// 2) Query the files of this env that are waiting to be restored ('available' or 'discovered')
	ctx2, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	pending, pErr := gm.pendingRestoreFiles(ctx2, env.EnvID)
	cancel()
	if pErr != nil {
		// An unreadable list is not counted as "no new files": if it were, the day-completed stamp would be written and the archives found would wait for the next scheduled day.
		log.Printf("[restore-scheduler] %s: could not read the pending archive list: %v", env.EnvID, pErr)
		if err := gm.recordRestoreScheduleResult(ctx, env, "failed", "bekleyen arşiv listesi okunamadı: "+pErr.Error(), false); err != nil {
			log.Printf("[restore-scheduler] %s: could not write the check record to PostgreSQL: %v", env.EnvID, err)
		}
		return
	}

	if len(pending) == 0 {
		log.Printf("[restore-scheduler] %s: no new archive to restore (%d files scanned, %d newly added)", env.EnvID, len(files), inserted)
		// No files: write the stamp that today's automatic check is completed
		if err := gm.recordRestoreScheduleResult(ctx, env, "no_new_files", "", true); err != nil {
			log.Printf("[restore-scheduler] %s: could not write the check record to PostgreSQL: %v", env.EnvID, err)
		}
		return
	}

	secret, err := restoreSecretFor(env)
	if err != nil {
		log.Printf("[restore-scheduler] %s: could not select the shared secret: %v", env.EnvID, err)
		return
	}

	// 3) Start the restore job (in cluster mode, if a job is running on another node's worker, on the next round after it finishes)
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	remote := remoteRestoreJob(rctx)
	rcancel()
	if remote != nil {
		log.Printf("[restore-scheduler] %s: a restore job is running on another cluster node (%s); the automatic restore was skipped", env.EnvID, remote.ID)
		return
	}
	jobCtx, jobCancel := context.WithCancel(context.Background())
	restoreRunLock.Lock()
	if restoreActive || restoreStopping {
		restoreRunLock.Unlock()
		jobCancel()
		log.Printf("[restore-scheduler] %s: a restore job is already active or being stopped; the automatic restore was skipped", env.EnvID)
		return
	}
	restoreActive = true
	restoreStopping = false
	restoreUserCancel.Store(false)
	restoreCancel = jobCancel
	restoreDoneChan = make(chan struct{})
	doneCh := restoreDoneChan
	restoreRunLock.Unlock()

	log.Printf("[restore-scheduler] %s: automatic restore started for %d new archive files (%d files scanned in total)", env.EnvID, len(pending), len(files))
	go func() {
		defer close(doneCh)
		gm.runRestoreJob(jobCtx, env, sshPass, secret, pendingFiles(env, files, pending))
		progress := getRestoreProgress()
		resultCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if progress.EnvID == env.EnvID && progress.CurrentStage == "completed" && progress.LastError == "" {
			if err := gm.recordRestoreScheduleResult(resultCtx, env, "completed", "", true); err != nil {
				log.Printf("[restore-scheduler] %s: could not write the completion record to PostgreSQL: %v", env.EnvID, err)
			}
		} else {
			if err := gm.recordRestoreScheduleResult(resultCtx, env, "failed", progress.LastError, false); err != nil {
				log.Printf("[restore-scheduler] %s: could not write the error record to PostgreSQL: %v", env.EnvID, err)
			}
		}
	}()
}

// pendingFiles maps the file names selected by the scheduler to the CH records.
func pendingFiles(env *GuardiumRestoreEnvFull, scanned []GuardiumRestoreFile, names []string) []GuardiumRestoreFile {
	byName := make(map[string]GuardiumRestoreFile, len(scanned))
	for _, f := range scanned {
		byName[f.FileName] = f
	}
	out := make([]GuardiumRestoreFile, 0, len(names))
	for _, n := range names {
		if f, ok := byName[n]; ok {
			out = append(out, f)
			continue
		}
		if parsed, ok := parseGuardiumArchiveName(n); ok && parsed.IsArchive {
			out = append(out, GuardiumRestoreFile{
				EnvID: env.EnvID, FileName: n, Device: parsed.Device,
				DataDate: parsed.DataDate, FormatVersion: parsed.FmtVer,
			})
		}
	}
	return out
}

// pendingRestoreFiles returns the files of the environment waiting to be restored ('available' / 'discovered'). A read error (query, row, stream) returns an error.
func (gm *GuardiumManager) pendingRestoreFiles(ctx context.Context, envID string) ([]string, error) {
	rows, err := gm.Repo.Conn.Query(ctx,
		"SELECT file_name FROM guardium_restore_files FINAL WHERE env_id = ? AND status IN ('available', 'discovered') ORDER BY data_date ASC", envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pending := make([]string, 0)
	for rows.Next() {
		var fn string
		if err := rows.Scan(&fn); err != nil {
			return nil, err
		}
		pending = append(pending, fn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pending, nil
}

// RestoreAutoTriggerHandler handles POST /api/v1/guardium/restore/auto/trigger
// Triggers scheduled auto-restore check immediately for a given env_id or all enabled envs.
func (gm *GuardiumManager) RestoreAutoTriggerHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("Yalnızca POST kabul edilir", "Only POST is accepted"))
		return
	}
	var req struct {
		EnvID string `json:"env_id"`
	}
	// The body is optional (empty = all environments with automatic restore enabled); a malformed body does not fall back to "all environments", it is rejected.
	if err := decodeJSONOptional(r, &req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	envs, err := gm.getRestoreEnvs(ctx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	triggered := 0
	for i := range envs {
		env := &envs[i]
		if req.EnvID != "" && env.EnvID != req.EnvID {
			continue
		}
		if !env.AutoRestoreEnabled && req.EnvID == "" {
			continue
		}
		triggered++
		go gm.runScheduledRestoreForEnv(context.Background(), env)
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":     "success",
		"message":    fmt.Sprintf("%d ortam için otomatik restore tetiklendi", triggered),
		"message_en": fmt.Sprintf("Automatic restore triggered for %s", enCount(triggered, "environment", "environments")),
		"triggered":  triggered,
	})
}

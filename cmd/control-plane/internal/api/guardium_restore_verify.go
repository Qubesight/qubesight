// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/jobs"
)

// Re-verification against the archive: a previously restored archive file is re-read from the source, decrypted and opened into a temporary MySQL; every
// row of every table is compared with its counterpart in the ClickHouse mirror. NO data is WRITTEN to ClickHouse: only the proof columns
// are updated. It produces the proof for files restored before the proof feature existed and answers the question "is it still the same today?".
//
// It holds the same lock as restore (restoreActive): no restore or other verification runs at the same time (both use AGG_TMP).

type restoreVerifyState struct {
	Running    bool     `json:"running"`
	EnvID      string   `json:"env_id,omitempty"`
	Files      []string `json:"files,omitempty"`
	FilesDone  int      `json:"files_done"`
	Current    string   `json:"current_file,omitempty"`
	LastError  string   `json:"last_error,omitempty"`
	StartedAt  string   `json:"started_at,omitempty"`
	FinishedAt string   `json:"finished_at,omitempty"`
}

var (
	restoreVerifyMu     sync.Mutex
	restoreVerifyStatus restoreVerifyState
)

func setVerifyState(f func(*restoreVerifyState)) {
	restoreVerifyMu.Lock()
	defer restoreVerifyMu.Unlock()
	f(&restoreVerifyStatus)
}

func getVerifyState() restoreVerifyState {
	restoreVerifyMu.Lock()
	defer restoreVerifyMu.Unlock()
	s := restoreVerifyStatus
	s.Files = append([]string{}, s.Files...)
	return s
}

// RestoreVerifyHandler: GET returns the status; POST {env_id, files} starts the verification in the background.
// /api/v1/guardium/restore/verify
func (gm *GuardiumManager) RestoreVerifyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		json.NewEncoder(w).Encode(getVerifyState())
		return
	}
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET ya da POST kabul edilir", "Only GET or POST is accepted"))
		return
	}
	var req struct {
		EnvID string   `json:"env_id"`
		Files []string `json:"files"`
		// Repair: archive rows missing from the mirror are written from the archive (in a keyless table the file's rows are rewritten from scratch).
		Repair bool `json:"repair"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.EnvID == "" || len(req.Files) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id ve en az bir dosya gerekli", "env_id and at least one file are required"))
		return
	}
	if len(req.Files) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bir seferde en fazla 500 dosya doğrulanır", "at most 500 files can be verified at once"))
		return
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse hazır değil", "ClickHouse is not ready"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	env, err := gm.getRestoreEnvByID(ctx, req.EnvID)
	if err != nil {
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
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("credential çözülemedi", "credential could not be decrypted"))
		return
	}
	// Only files that are known in the list and have been restored are verified.
	want := map[string]bool{}
	for _, f := range req.Files {
		want[f] = true
	}
	var files []GuardiumRestoreFile
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT env_id, file_name, file_path, device, data_date, format_version, size_bytes, status
		FROM guardium_restore_files FINAL WHERE env_id = ? ORDER BY data_date`, env.EnvID)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	for rows.Next() {
		var f GuardiumRestoreFile
		if rows.Scan(&f.EnvID, &f.FileName, &f.FilePath, &f.Device, &f.DataDate, &f.FormatVersion, &f.SizeBytes, &f.Status) == nil && want[f.FileName] && f.Status == "done" {
			files = append(files, f)
		}
	}
	rows.Close()
	if len(files) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("doğrulanacak geri yüklenmiş dosya yok (yalnız tamamlanan dosyalar doğrulanır)", "no restored file to verify (only completed files can be verified)"))
		return
	}

	rctx, rcancel := context.WithTimeout(r.Context(), 5*time.Second)
	remote := remoteRestoreJob(rctx)
	rcancel()
	if remote != nil {
		writeJSONErrorLoc(w, http.StatusConflict, L("başka bir küme düğümünde süren bir restore işi var; bitmesini bekleyin", "a restore job is running on another cluster node; wait for it to finish"))
		return
	}
	jobCtx, jobCancel := context.WithCancel(gm.BaseContext())
	restoreRunLock.Lock()
	if restoreActive || restoreStopping {
		restoreRunLock.Unlock()
		jobCancel()
		writeJSONErrorLoc(w, http.StatusConflict, L("çalışan bir restore ya da doğrulama var; bitmesini bekleyin", "a restore or verification is running; wait for it to finish"))
		return
	}
	restoreActive = true
	restoreStopping = false
	restoreUserCancel.Store(false)
	restoreCancel = jobCancel
	restoreDoneChan = make(chan struct{})
	doneCh := restoreDoneChan
	restoreRunLock.Unlock()

	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.FileName)
	}
	setVerifyState(func(s *restoreVerifyState) {
		*s = restoreVerifyState{Running: true, EnvID: env.EnvID, Files: names, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	})
	go func() {
		defer func() {
			jobCancel()
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreCancel = nil
			close(doneCh)
			restoreRunLock.Unlock()
			setVerifyState(func(s *restoreVerifyState) {
				s.Running = false
				s.Current = ""
				s.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			})
		}()
		gm.runRestoreVerify(jobCtx, env, sshPass, secret, files, req.Repair)
	}()
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "started", "files": len(files)})
}

func (gm *GuardiumManager) runRestoreVerify(ctx context.Context, env *GuardiumRestoreEnvFull, sshPass, secret string, files []GuardiumRestoreFile, repair bool) {
	fail := func(err error) {
		log.Printf("[restore-verify] %s: %v", env.EnvID, err)
		setVerifyState(func(s *restoreVerifyState) { s.LastError = err.Error() })
	}
	connect := restoreArchiveConnector
	if connect == nil {
		connect = func(e *GuardiumRestoreEnvFull, p string) (*archiveConnection, error) {
			return gm.connectArchive(ctx, e, p, backgroundSSHTrust(sshPurposeArchive))
		}
	}
	conn, err := connect(env, sshPass)
	if err != nil {
		fail(fmt.Errorf("arşiv kaynağına bağlanılamadı: %w", err))
		return
	}
	if conn != nil {
		defer conn.Close()
	}
	db, err := restoreMySQLOpener()
	if err != nil {
		fail(err)
		return
	}
	if db == nil {
		fail(fmt.Errorf("geri yükleme MySQL'i yok"))
		return
	}
	defer db.Close()
	if err := ensureRestoreSchema(db); err != nil {
		fail(fmt.Errorf("MySQL şema hazırlanamadı: %w", err))
		return
	}
	workRoot := filepath.Join(guardiumRestoreWorkDir(), env.EnvID, fmt.Sprintf("verify-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(workRoot, 0o700); err != nil {
		fail(err)
		return
	}
	defer os.RemoveAll(workRoot)
	tracker := jobs.NewCumulativeDiskTrackerWithLimit(workRoot, getMinFreeScratchBytes(), getMaxScratchBytes())
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		setVerifyState(func(s *restoreVerifyState) { s.Current = f.FileName })
		t0 := time.Now()
		if err := gm.verifyOneArchive(ctx, conn, db, env, secret, f, workRoot, tracker, repair); err != nil {
			fail(fmt.Errorf("%s: %w", f.FileName, err))
		} else {
			log.Printf("[restore-verify] %s: verified (%s)", f.FileName, time.Since(t0).Round(time.Millisecond))
		}
		setVerifyState(func(s *restoreVerifyState) { s.FilesDone++ })
	}
}

func (gm *GuardiumManager) verifyOneArchive(ctx context.Context, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, secret string, f GuardiumRestoreFile, workDir string, tracker *jobs.CumulativeDiskTracker, repair bool) error {
	defer cleanRestoreWorkDirFiles(workDir)
	if err := gm.fetchAndExtractArchive(ctx, conn, env, secret, f, workDir, tracker, nil); err != nil {
		return err
	}
	if err := importTablespaces(ctx, db, workDir); err != nil {
		return err
	}
	defer func() {
		for _, t := range guardiumRestoreTables {
			_, _ = db.Exec("TRUNCATE TABLE AGG_TMP." + t)
		}
	}()
	extras, failed := importExtraTables(ctx, db, workDir)
	defer func() {
		for _, t := range extras {
			_, _ = db.Exec("DROP TABLE IF EXISTS AGG_TMP.`" + t + "`")
		}
	}()
	for t, why := range failed {
		log.Printf("[restore-verify] %s: %s could not be imported: %s", f.FileName, t, why)
	}
	rawDB, err := sql.Open("mysql", strings.Replace(guardiumRestoreMySQLDSN(), "parseTime=true", "parseTime=false", 1))
	if err != nil {
		return err
	}
	defer rawDB.Close()
	rawDB.SetMaxOpenConns(2)
	if err := gm.ensureMirrorStatsTable(ctx); err != nil {
		return err
	}
	tables := append(append([]string{}, guardiumRestoreTables...), extras...)
	for _, t := range tables {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		mt, err := introspectMirrorTable(ctx, rawDB, t)
		if err != nil {
			log.Printf("[restore-verify] %s %s: %v", f.FileName, t, err)
			continue
		}
		st := gm.verifyMirrorTable(ctx, rawDB, f.FileName, mt, repair)
		gm.saveVerifiedTableProof(ctx, env.EnvID, f.FileName, st)
	}
	return nil
}

// verifyMirrorTable compares all rows of an archive table with the ClickHouse mirror. It does not change the mirror; it only writes the archive
// rows whose content differs to the version store. With repair, rows missing from the mirror are written from the archive.
func (gm *GuardiumManager) verifyMirrorTable(ctx context.Context, db *sql.DB, fileName string, mt *mirrorTable, repair bool) mirrorStat {
	st := mirrorStat{Table: mt.name}
	ch := mirrorCHName(mt.name)
	var exists uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", ch).Scan(&exists)
	if repair {
		// A missing table is created, an old keyless table is migrated to a row key.
		if err := gm.ensureMirrorTable(ctx, mt); err != nil {
			st.ProofError = err.Error()
			return st
		}
		exists = 1
	}
	keyCols := gm.sortingKey(ctx, ch)
	colIdx := make(map[string]int, len(mt.cols))
	for i, c := range mt.cols {
		colIdx[c] = i
	}
	var keyIdx []int
	dedupe := exists > 0 && len(keyCols) > 0
	for _, kc := range keyCols {
		ix, ok := colIdx[kc]
		if !ok {
			dedupe = false
			break
		}
		keyIdx = append(keyIdx, ix)
	}
	rowKeyed := len(keyCols) == 1 && keyCols[0] == "_row_key"
	if exists == 0 || !dedupe {
		archive, err := archiveTableDigest(ctx, db, mt)
		if err != nil {
			st.ProofError = err.Error()
			return st
		}
		st.Read, st.ArchiveDigest = archive.N, archive.Hex()
		var stored rowDigest
		if exists > 0 {
			if stored, err = gm.chRowDigest(ctx, ch, mt.cols, "_archive_file = ?", fileName); err != nil {
				st.ProofError = err.Error()
				return st
			}
		}
		if repair && rowKeyed && archive.N > 0 && stored.Hex() != archive.Hex() {
			// Keyless table: the file's rows are deleted and rewritten from scratch from the archive.
			n, err := gm.rewriteKeylessFromArchive(ctx, db, ch, mt, fileName)
			if err != nil {
				st.ProofError = "onarım: " + err.Error()
				return st
			}
			st.Repaired = n
			if stored, err = gm.chRowDigest(ctx, ch, mt.cols, "_archive_file = ?", fileName); err != nil {
				st.ProofError = err.Error()
				return st
			}
		}
		st.StoredRows, st.StoredDigest = stored.N, stored.Hex()
		if stored.N < archive.N {
			st.Missing = archive.N - stored.N
		}
		return st
	}
	timeIdx := -1
	if mt.timeCol != "" && keyCols[0] == mt.timeCol {
		timeIdx = colIdx[mt.timeCol]
	}
	rows, err := db.QueryContext(ctx, "SELECT * FROM AGG_TMP.`"+mt.name+"`")
	if err != nil {
		st.ProofError = err.Error()
		return st
	}
	defer rows.Close()
	var archive, stored rowDigest
	var batch []mirrorRow
	repairVersion := uint64(time.Now().UnixMilli())
	repairAt := time.Now()
	var seq uint64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		existing, err := gm.existingMirrorRows(ctx, ch, mt, keyCols, keyIdx, timeIdx, batch, true)
		if err != nil {
			return err
		}
		var versions, missing []mirrorRow
		for _, r := range batch {
			ex, ok := existing[r.key]
			if !ok || ex == nil {
				missing = append(missing, r)
				continue
			}
			eh := canonicalRowHash(ex)
			if eh == r.h {
				stored.addHash(eh)
				continue
			}
			if mt.name == "GDM_SESSION" && onlySessionUpdateColsDiffer(mt.cols, r.vals, ex) {
				st.SessionUpdates++ // Guardium rule: a later archive updated the session end time
			} else {
				st.Different++
			}
			versions = append(versions, r)
		}
		if err := gm.saveRowVersions(ctx, mt.name, fileName, mt.cols, versions, "verify"); err != nil {
			return fmt.Errorf("sürüm deposu: %w", err)
		}
		if repair && len(missing) > 0 {
			if err := gm.insertMirrorRows(ctx, ch, mt, missing, fileName, repairAt, repairVersion, rowKeyed, &seq); err != nil {
				return fmt.Errorf("onarım: %w", err)
			}
			st.Repaired += uint64(len(missing))
		} else {
			st.Missing += uint64(len(missing))
		}
		batch = batch[:0]
		return nil
	}
	raw := make([]sql.RawBytes, len(mt.cols))
	dest := make([]interface{}, len(mt.cols))
	for i := range raw {
		dest[i] = &raw[i]
	}
	for rows.Next() {
		if ctx.Err() != nil {
			st.ProofError = ctx.Err().Error()
			return st
		}
		if err := rows.Scan(dest...); err != nil {
			st.ProofError = err.Error()
			return st
		}
		vals := make([]sql.NullString, len(raw))
		for i, b := range raw {
			if b != nil {
				vals[i] = sql.NullString{String: string(b), Valid: true}
			}
		}
		r := mirrorRow{vals: vals, h: canonicalRowHash(vals), key: rowKey(vals, keyIdx)}
		archive.addHash(r.h)
		st.Read++
		batch = append(batch, r)
		if len(batch) >= 20000 {
			if err := flush(); err != nil {
				st.ProofError = err.Error()
				return st
			}
		}
	}
	if err := rows.Err(); err != nil {
		st.ProofError = err.Error()
		return st
	}
	if err := flush(); err != nil {
		st.ProofError = err.Error()
		return st
	}
	// Our side: existing identical rows + copies in the version store + those written during repair (both are read back from ClickHouse).
	if st.Different+st.SessionUpdates > 0 {
		vd, err := gm.versionsDigest(ctx, mt.name, fileName)
		if err != nil {
			st.ProofError = "sürüm deposu: " + err.Error()
			return st
		}
		stored.merge(vd)
	}
	if st.Repaired > 0 {
		rd, err := gm.chRowDigest(ctx, ch, mt.cols, "_archive_file = ? AND _version = ?", fileName, repairVersion)
		if err != nil {
			st.ProofError = err.Error()
			return st
		}
		stored.merge(rd)
		log.Printf("[restore-verify] %s %s: %d rows missing from the mirror were written from the archive", fileName, mt.name, st.Repaired)
	}
	st.ArchiveDigest, st.StoredRows, st.StoredDigest = archive.Hex(), stored.N, stored.Hex()
	if st.ArchiveDigest != st.StoredDigest {
		log.Printf("[restore-verify] %s %s: archive %d rows, ClickHouse %d rows; missing %d, different %d, Guardium update %d", fileName, mt.name, st.Read, st.StoredRows, st.Missing, st.Different, st.SessionUpdates)
	}
	return st
}

// rewriteKeylessFromArchive deletes the file's rows in a keyless mirror table and rewrites them from scratch from the archive.
func (gm *GuardiumManager) rewriteKeylessFromArchive(ctx context.Context, db *sql.DB, ch string, mt *mirrorTable, fileName string) (uint64, error) {
	if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE "+ch+" DELETE WHERE _archive_file = ? SETTINGS mutations_sync = 2", fileName); err != nil {
		return 0, err
	}
	rows, err := db.QueryContext(ctx, "SELECT * FROM AGG_TMP.`"+mt.name+"`")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	raw := make([]sql.RawBytes, len(mt.cols))
	dest := make([]interface{}, len(mt.cols))
	for i := range raw {
		dest[i] = &raw[i]
	}
	var batch []mirrorRow
	var n, seq uint64
	at := time.Now()
	version := uint64(at.UnixMilli())
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return n, err
		}
		vals := make([]sql.NullString, len(raw))
		for i, b := range raw {
			if b != nil {
				vals[i] = sql.NullString{String: string(b), Valid: true}
			}
		}
		batch = append(batch, mirrorRow{vals: vals})
		if len(batch) >= 20000 {
			if err := gm.insertMirrorRows(ctx, ch, mt, batch, fileName, at, version, true, &seq); err != nil {
				return n, err
			}
			n += uint64(len(batch))
			batch = batch[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	if err := gm.insertMirrorRows(ctx, ch, mt, batch, fileName, at, version, true, &seq); err != nil {
		return n, err
	}
	return n + uint64(len(batch)), nil
}

// onlySessionUpdateColsDiffer: do two session rows differ only in the columns that Guardium updates with a later archive?
func onlySessionUpdateColsDiffer(cols []string, a, b []sql.NullString) bool {
	upd := map[string]bool{"TIMESTAMP": true, "SESSION_END": true, "INACTIVE_FLAG": true}
	for i, c := range cols {
		if upd[c] {
			continue
		}
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// saveVerifiedTableProof writes the proof columns of the verification; the read/written/skipped counts of the first restore are preserved.
func (gm *GuardiumManager) saveVerifiedTableProof(ctx context.Context, envID, fileName string, st mirrorStat) {
	var read, ins, ign, upd uint64
	var errText string
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT rows_read, inserted, ignored, updated, error FROM guardium_restore_mirror_stats FINAL
		WHERE env_id = ? AND file_name = ? AND table_name = ?`, envID, fileName, st.Table).Scan(&read, &ins, &ign, &upd, &errText)
	if err != nil { // no summary of the first restore (pre-mirror version): the archive's row count is written
		read, ins, ign, upd, errText = st.Read, 0, 0, 0, ""
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_restore_mirror_stats (env_id, file_name, table_name, rows_read, inserted, ignored, updated, error,
			archive_digest, stored_rows, stored_digest, different, missing, session_updates, repaired, verified_rows, proof_error, verified_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,now64(3),now64(3))`,
		envID, fileName, st.Table, read, ins, ign, upd, errText,
		st.ArchiveDigest, st.StoredRows, st.StoredDigest, st.Different, st.Missing, st.SessionUpdates, st.Repaired, st.Read, st.ProofError); err != nil {
		log.Printf("[restore-verify] %s %s: could not save the proof: %v", fileName, st.Table, err)
	}
}

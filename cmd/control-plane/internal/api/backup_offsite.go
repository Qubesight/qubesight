// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupkey"
	"github.com/qubesight/control-plane/internal/coldtier"
	qsdb "github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/humantime"
)

// Backup location SFTP: the encrypted copy of the activity logs. Since the locked store (cold tier) can only be S3 the logs cannot go to SFTP with ClickHouse's
// s3() function; the product copies:
//
//   - If the locked store is enabled: every daily file that is finalised and sealed (cold_days, the version the product recorded) is read, encrypted with the backup password's key
//     and written as logs/d=<day>/cold-<batch>.parquet.qsb (~2 days delayed; the last days are only in the locked store).
//   - If the locked store is disabled: ClickHouse gives every finalised day (day ended + the Guardium live finalisation period + 2 hours) as Parquet;
//     logs/d=<day>/ch-<n>.parquet.qsb. A day whose count changed in the last 30 days (the Guardium archive brings late rows) is rewritten, the old one is deleted.
//
// The copies are kept for the cold store lock period (cold_years); there is no lock on SFTP (their deletion cannot be prevented) but they are encrypted and authenticated:
// a modified file is noticed when it is opened. In a disaster the files are opened with the password and loaded into ClickHouse (backup_offsite_ch.go
// does the same for ClickHouse's other tables).

const (
	destLogsDir        = "logs/"
	destQuarantineDir  = "quarantine/v1/" // locked quarantine objects (fourth review M1); outside logs/: restore does not load these
	destRecordsDir     = "records/v1/"    // late row persistent records
	offsiteColdEvery   = 10 * time.Minute
	offsiteCHEvery     = time.Hour
	offsiteBudget      = 5 * time.Minute
	offsiteRecheckDays = 30
	settingOffsiteLogs = "offsite_logs_state"
)

// OffsiteLogsState is the state of the log copy (shown in the backup panel).
type OffsiteLogsState struct {
	Dest       string     `json:"dest"`
	Source     string     `json:"source"` // cold: the locked store's daily files | clickhouse: full day from ClickHouse
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
	LastCopyAt *time.Time `json:"last_copy_at,omitempty"`
	FirstDay   string     `json:"first_day,omitempty"`
	LastDay    string     `json:"last_day,omitempty"`
	Days       int        `json:"days"`
	Files      int        `json:"files"`
	Bytes      int64      `json:"bytes"`
	Rows       int64      `json:"rows"`
	Pending    int        `json:"pending"`
	// AuxFiles: the quarantine objects and late row records copied to SFTP (encrypted; counted separately from the day files).
	AuxFiles int    `json:"aux_files"`
	Error    string `json:"error,omitempty"`
	// ErrorEN: derived when the overview is built (never stored).
	ErrorEN string `json:"error_en,omitempty"`
	// Months: in the clickhouse source month -> the part row total at the last audit (an unchanged old month is not scanned again).
	Months map[string]uint64 `json:"months,omitempty"`
	// copied: the number of copies written in this round (not stored). The "Back up now" round stops when progress stops: Pending is not a measure of progress since in the ClickHouse source
	// it counts months and days together.
	copied int
}

// offsiteDestID is the identity of the backup location; when it changes the copies are written to the new location from scratch.
func offsiteDestID(c BackupConfig) string {
	p := c.SFTP.Port
	if p == 0 {
		p = 22
	}
	return fmt.Sprintf("sftp://%s@%s:%d/%s", c.SFTP.User, c.SFTP.Host, p, strings.Trim(c.SFTP.Path, "/"))
}

func (s *BackupService) loadOffsiteState(ctx context.Context) OffsiteLogsState {
	var st OffsiteLogsState
	if db := s.db(); db != nil {
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingOffsiteLogs).Scan(&raw); err == nil {
			_ = json.Unmarshal(raw, &st)
		}
	}
	return st
}

func (s *BackupService) saveOffsiteState(ctx context.Context, st OffsiteLogsState) {
	b, _ := json.Marshal(st)
	if _, err := s.db().ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingOffsiteLogs, string(b)); err != nil {
		log.Printf("[backup] could not save the log copy state: %v", err)
	}
}

// startOffsiteLogs runs the log copy in the background (every 10 minutes in the locked store, hourly in the ClickHouse source).
func (s *BackupService) startOffsiteLogs(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := s.OffsiteLogsTick(ctx, false); err != nil && ctx.Err() == nil {
				log.Printf("[backup] SFTP log copy: %v", err)
			}
		}
	}()
}

// OffsiteLogsTick writes the missing log copies if it is time (or force) and deletes the expired ones.
// ErrOffsiteSkipped: the manually requested round did not run (backup is off, the location is not SFTP, a restore is in progress or another copy is running).
// Busy: the round is running in the background or on another server right now (can be retried shortly). Excluded: by configuration the log
// copy is never made (the backup location is not SFTP; the logs are in the locked store).
type ErrOffsiteSkipped struct {
	Reason   string
	ReasonEN string // the English of Reason (when the UI is in English mode)
	Busy     bool
	Excluded bool
}

func (e *ErrOffsiteSkipped) Error() string { return e.Reason }

// Loc is the bilingual text of the skip reason (writeJSONErrorFrom adds its English as error_en).
func (e *ErrOffsiteSkipped) Loc() auth.LocText {
	if e.ReasonEN == "" {
		return auth.LocText{TR: e.Reason, EN: e.Reason}
	}
	return auth.LocText{TR: e.Reason, EN: e.ReasonEN}
}

// OffsiteLogsTick writes the missing log copies if it is time (or force) and deletes the expired ones. If called with force and it does not run
// *ErrOffsiteSkipped returns (the background round skips silently). The round budget is offsiteBudget; if ctx's time is shorter it is fitted to that.
// It does not run while automatic backup is disabled.
func (s *BackupService) OffsiteLogsTick(ctx context.Context, force bool) (OffsiteLogsState, error) {
	return s.offsiteLogsRound(ctx, force, false)
}

// offsiteLogsRound is OffsiteLogsTick; with anySchedule it runs even if automatic backup is disabled ("Back up now": a manually requested full backup does not depend on
// the schedule).
func (s *BackupService) offsiteLogsRound(ctx context.Context, force, anySchedule bool) (OffsiteLogsState, error) {
	cfg := s.Config(ctx)
	db := s.db()
	skip := func(reason, reasonEN string) (OffsiteLogsState, error) {
		if !force {
			return OffsiteLogsState{}, nil
		}
		st := s.loadOffsiteState(ctx)
		return st, &ErrOffsiteSkipped{Reason: reason, ReasonEN: reasonEN}
	}
	switch {
	case db == nil:
		return skip("PostgreSQL bağlantısı yok", "No PostgreSQL connection")
	case cfg.Method != BackupMethodSFTP:
		st, err := skip("log kopyası yalnız yedek yeri SFTP iken yapılır (kilitli depoda loglar zaten oradadır)",
			"log copies are made only when the backup location is SFTP (with the locked store the logs are already there)")
		if sk, isSkip := err.(*ErrOffsiteSkipped); isSkip {
			sk.Excluded = true
		}
		return st, err
	case !cfg.Enabled && !anySchedule:
		return skip("otomatik yedekleme devre dışı: log kopyası da çalışmaz", "automatic backup is off: log copies do not run either")
	case restoreHold(ctx, db, "SFTP log copy"):
		return skip("felaketten dönüş sürüyor: log kopyası bitince sürer", "disaster recovery is in progress: log copies resume when it finishes")
	case coldWriterHold(ctx, db, "SFTP log copy"):
		return skip("kilitli depo güncelleniyor: log kopyası güncelleme bitince sürer", "the locked store is being updated: log copies resume when the update is done")
	}
	release, ok, err := clusterTryLock(ctx, db, lockOffsiteLogs)
	if err != nil {
		return OffsiteLogsState{}, err
	}
	if !ok {
		st, err := skip("log kopyası şu an başka bir sunucuda ya da arka planda çalışıyor; birkaç dakika sonra durumu yenileyin",
			"a log copy is currently running on another server or in the background; refresh the status in a few minutes")
		if sk, isSkip := err.(*ErrOffsiteSkipped); isSkip {
			sk.Busy = true
		}
		return st, err
	}
	defer release()
	st := s.loadOffsiteState(ctx)
	destID := offsiteDestID(cfg)
	if st.Dest != destID {
		st = OffsiteLogsState{Dest: destID}
	}
	cc := coldtier.Defaults()
	if s.a.ColdTier != nil {
		if c, _, err := s.a.ColdTier.Config(ctx); err == nil {
			cc = c
		}
	}
	source, every := "clickhouse", offsiteCHEvery
	if cc.Enabled() {
		source, every = "cold", offsiteColdEvery
	}
	now := s.now().UTC()
	if !force && st.Source == source && st.LastRunAt != nil && now.Sub(*st.LastRunAt) < every && st.Error == "" {
		return st, nil
	}
	if st.Source != source {
		st.Months = nil
	}
	st.Source, st.LastRunAt = source, &now
	runErr := s.offsiteCopy(ctx, cfg, cc, &st)
	st.Error = ""
	if runErr != nil {
		st.Error = runErr.Error()
	}
	s.offsiteSummary(ctx, &st)
	s.saveOffsiteState(ctx, st)
	return st, runErr
}

func (s *BackupService) offsiteCopy(ctx context.Context, cfg BackupConfig, cc coldtier.Config, st *OffsiteLogsState) error {
	// The copy reads from the locked store: if the store is not visible from this node it does not start ("waiting: the archive is unreachable"); it continues in the next round when the store is visible.
	if derr := s.a.archiveDownErr(ctx); derr != nil {
		return derr
	}
	key, desc, keyOK, err := s.writeKey(ctx)
	if err != nil {
		return fmt.Errorf("yedek anahtarı: %w", err)
	}
	if !keyOK {
		return errors.New("yedek anahtarı yok: loglar sunucu kaybında açılamayacak bir anahtarla kopyalanmaz")
	}
	dest, err := s.backupDestination(ctx, cfg)
	if err != nil {
		return err
	}
	defer dest.Close()
	if err := s.ensureDescriptor(ctx, dest, key, desc); err != nil {
		return err
	}
	deadline := time.Now().Add(offsiteBudget)
	if d, ok := ctx.Deadline(); ok && d.Add(-15*time.Second).Before(deadline) {
		deadline = d.Add(-15 * time.Second) // the manually requested round: so that it fits the browser's timeout, the background continues the rest
	}
	if st.Source == "cold" {
		err = s.offsiteCopyCold(ctx, dest, cc, key, st, deadline)
		// The same job: quarantine objects (the rows of sealed decisions + the record) and late row records are also copied encrypted; tried even if the day file copy errors (it is small).
		// A day file error does NOT hide the auxiliary copy error (N3): if both exist both are reported (otherwise the continuous failure of the quarantine/record copy would stay behind the day file error).
		err = mergeOffsiteErrs(err, s.offsiteCopyAux(ctx, dest, cc, key, st))
	} else {
		err = s.offsiteCopyCH(ctx, dest, cc, key, st, deadline)
	}
	s.offsiteRetention(ctx, dest, st.Dest)
	return err
}

// offsiteCopyAux encrypts the quarantine objects in the locked store (the rows*.parquet + manifest.json of sealed decisions, from the version PINNED when sealed) and the late row persistent records (late-records/)
// with the backup password's key and writes them to SFTP (fourth review M1). These are NOT in the daily files: if the hot month is dropped and the locked store is lost the rows in quarantine remain only in this
// copy. A copied object (dest, key) is not written again. Since the quarantine is not under logs/ loading logs from SFTP to ClickHouse does not load these.
func (s *BackupService) offsiteCopyAux(ctx context.Context, dest backupdest.Destination, cc coldtier.Config, key []byte, st *OffsiteLogsState) error {
	type obj struct{ key, version, destKey string }
	var todo []obj
	have := map[string]bool{}
	hr, err := s.db().QueryContext(ctx, `SELECT object_key FROM backup_aux_copies WHERE dest = $1`, st.Dest)
	if err != nil {
		return err
	}
	for hr.Next() {
		var k string
		if hr.Scan(&k) == nil {
			have[k] = true
		}
	}
	hr.Close()
	qr, err := s.db().QueryContext(ctx, `SELECT id, files, manifest_key, manifest_version FROM cold_late_exceptions WHERE state = 'sealed' ORDER BY id`)
	if err != nil {
		return err
	}
	for qr.Next() {
		var id int64
		var fj []byte
		var mkey, mver string
		if err := qr.Scan(&id, &fj, &mkey, &mver); err != nil {
			qr.Close()
			return err
		}
		var files []ColdQuarantineFile
		_ = json.Unmarshal(fj, &files)
		for _, f := range files {
			if !have[f.Key] {
				todo = append(todo, obj{f.Key, f.Version, fmt.Sprintf("%s%d/%s.qsb", destQuarantineDir, id, path.Base(f.Key))})
			}
		}
		if mkey != "" && !have[mkey] {
			todo = append(todo, obj{mkey, mver, fmt.Sprintf("%s%d/manifest.json.qsb", destQuarantineDir, id)})
		}
	}
	qr.Close()
	rr, err := s.db().QueryContext(ctx, `SELECT object_key FROM cold_late_completions WHERE object_key <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	for rr.Next() {
		var k string
		if rr.Scan(&k) == nil && !have[k] {
			todo = append(todo, obj{k, "", destRecordsDir + path.Base(k) + ".qsb"})
		}
	}
	rr.Close()
	if len(todo) == 0 {
		return nil
	}
	store, err := coldtier.Open(cc)
	if err != nil {
		return err
	}
	keyID := backup.KeyID(key)
	for _, o := range todo {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		src, err := store.Open(ctx, o.key, o.version)
		if err != nil {
			return fmt.Errorf("%s kilitli depodan okunamadı: %w", o.key, err)
		}
		size, sum, err := offsitePut(ctx, dest, key, o.destKey, src)
		src.Close()
		if err != nil {
			return fmt.Errorf("%s SFTP'ye yazılamadı: %w", o.key, err)
		}
		if err := offsiteStillThere(ctx, dest, o.destKey); err != nil {
			return errLf("%s SFTP'ye yazıldı ama geri okunamadı (kopya kaydedilmedi): %w", "%s was written to SFTP but could not be read back (copy not recorded): %w", o.key, err)
		}
		if _, err := s.db().ExecContext(ctx, `INSERT INTO backup_aux_copies (dest, object_key, version, dest_key, bytes, sha256, key_id, copied_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT (dest, object_key) DO UPDATE SET version = EXCLUDED.version, dest_key = EXCLUDED.dest_key, bytes = EXCLUDED.bytes, sha256 = EXCLUDED.sha256, key_id = EXCLUDED.key_id, copied_at = EXCLUDED.copied_at`,
			st.Dest, o.key, o.version, o.destKey, size, sum, keyID, s.now().UTC()); err != nil {
			return err
		}
		now := s.now().UTC()
		st.LastCopyAt = &now
	}
	return nil
}

// ensureDescriptor writes the key definition (salt + server keys sealed with the password) to the backup location: so that the log copies can be opened even without a settings backup.
func (s *BackupService) ensureDescriptor(ctx context.Context, dest backupdest.Destination, key []byte, desc backupkey.Descriptor) error {
	name := backupkey.FileName(desc.KeyID)
	if rc, err := dest.Get(ctx, name); err == nil {
		rc.Close()
		return nil
	} else if !errors.Is(err, backupdest.ErrNotFound) {
		return fmt.Errorf("anahtar tanımı denetlenemedi: %w", err)
	}
	d, err := descriptorWithEscrow(desc, key, BuildVersion)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(d, "", "  ")
	return dest.Put(ctx, name, strings.NewReader(string(b)), int64(len(b)), time.Time{})
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// offsitePut writes src to the backup location encrypting it; returns the size and SHA-256 of the encrypted file.
func offsitePut(ctx context.Context, dest backupdest.Destination, key []byte, destKey string, src io.Reader) (int64, string, error) {
	pr, pw := io.Pipe()
	go func() {
		enc, err := backup.Encrypt(pw, key)
		if err == nil {
			if _, err = io.Copy(enc, src); err == nil {
				err = enc.Close()
			}
		}
		pw.CloseWithError(err)
	}()
	h, cnt := sha256.New(), &countWriter{}
	err := dest.Put(ctx, destKey, io.TeeReader(pr, io.MultiWriter(h, cnt)), -1, time.Time{})
	pr.CloseWithError(errors.New("yazma bitti"))
	return cnt.n, hex.EncodeToString(h.Sum(nil)), err
}

// mergeOffsiteErrs: a day file error does not hide the auxiliary (quarantine/record) copy error; if both exist both are reported (N3).
func mergeOffsiteErrs(dayErr, auxErr error) error {
	switch {
	case auxErr == nil:
		return dayErr
	case dayErr == nil:
		return auxErr
	}
	return errLf("%w; ayrıca karantina/kayıt kopyası: %v", "%w; also the quarantine/record copy: %v", dayErr, auxErr)
}

// offsiteStillThere verifies that the copy written really sits in the backup location by reopening it right after the write and reading its first byte (N3): it moves on to recording only after this.
func offsiteStillThere(ctx context.Context, dest backupdest.Destination, destKey string) error {
	rc, err := dest.Get(ctx, destKey)
	if err != nil {
		return err
	}
	defer rc.Close()
	var b [1]byte
	if _, err := io.ReadFull(rc, b[:]); err != nil {
		return err
	}
	return nil
}

func dayDate(day string) time.Time {
	t, _ := time.Parse("20060102", day)
	return t.UTC()
}

func offsiteRetain(day string, cc coldtier.Config) time.Time {
	years := cc.ColdYears
	if years < 1 {
		years = coldtier.Defaults().ColdYears
	}
	return dayDate(day).AddDate(years, 0, 1)
}

func (s *BackupService) recordCopy(ctx context.Context, destID, day, part, destKey string, rows, size int64, sum, keyID string, retain time.Time) error {
	_, err := s.db().ExecContext(ctx, `INSERT INTO backup_log_copies (dest, day, part, dest_key, rows, bytes, sha256, key_id, copied_at, retain_until)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (dest, day, part) DO UPDATE SET dest_key = EXCLUDED.dest_key, rows = EXCLUDED.rows,
		bytes = EXCLUDED.bytes, sha256 = EXCLUDED.sha256, key_id = EXCLUDED.key_id, copied_at = EXCLUDED.copied_at, retain_until = EXCLUDED.retain_until,
		superseded_at = NULL, deleted_at = NULL`, destID, day, part, destKey, rows, size, sum, keyID, s.now().UTC(), retain)
	return err
}

// offsiteCopyCold copies the ones not on SFTP from the sealed daily files of the locked store.
func (s *BackupService) offsiteCopyCold(ctx context.Context, dest backupdest.Destination, cc coldtier.Config, key []byte, st *OffsiteLogsState, deadline time.Time) error {
	rows, err := s.db().QueryContext(ctx, `SELECT c.day, c.batch, c.data_key, c.data_read_version, c.rows FROM cold_days c
		WHERE c.retain_until IS NOT NULL AND NOT EXISTS (SELECT 1 FROM backup_log_copies b WHERE b.dest = $1 AND b.day = c.day AND b.part = 'cold-' || c.batch)
		ORDER BY c.day, c.batch`, st.Dest)
	if err != nil {
		return err
	}
	type item struct {
		day, dataKey, version string
		batch                 int
		rows                  int64
	}
	var todo []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.day, &it.batch, &it.dataKey, &it.version, &it.rows); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	st.Pending = len(todo)
	if len(todo) == 0 {
		return nil
	}
	store, err := coldtier.Open(cc)
	if err != nil {
		return err
	}
	keyID := backup.KeyID(key)
	for _, it := range todo {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return ctx.Err()
		}
		src, err := store.Open(ctx, it.dataKey, it.version)
		if err != nil {
			return fmt.Errorf("%s günlük dosyası okunamadı: %w", it.day, err)
		}
		part := "cold-" + strconv.Itoa(it.batch)
		destKey := fmt.Sprintf("%sd=%s/%s.parquet.qsb", destLogsDir, it.day, part)
		size, sum, err := offsitePut(ctx, dest, key, destKey, src)
		src.Close()
		if err != nil {
			return fmt.Errorf("%s günü SFTP'ye yazılamadı: %w", it.day, err)
		}
		if err := offsiteStillThere(ctx, dest, destKey); err != nil {
			return errLfLang("%s günü SFTP'ye yazıldı ama geri okunamadı (kopya kaydedilmedi): %w", []any{humantime.Day(it.day, "tr"), err},
				"day %s was written to SFTP but could not be read back (copy not recorded): %w", []any{humantime.Day(it.day, "en"), err})
		}
		if err := s.recordCopy(ctx, st.Dest, it.day, part, destKey, it.rows, size, sum, keyID, offsiteRetain(it.day, cc)); err != nil {
			return err
		}
		now := s.now().UTC()
		st.LastCopyAt = &now
		st.Pending--
		st.copied++
	}
	return nil
}

// activityColumns are the activity table's columns (the same layout as the locked store files).
func (s *BackupService) activityColumns(ctx context.Context) ([]coldCol, error) {
	return loadColdColumns(ctx, &ColdTierService{a: s.a})
}

func (s *BackupService) chHTTP(ctx context.Context) (*qsdb.HTTPClient, error) {
	if !s.a.chReady() {
		return nil, errors.New("ClickHouse bağlantısı yok")
	}
	var database string
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&database); err != nil {
		return nil, err
	}
	return qsdb.NewHTTPClient(database)
}

// offsiteCopyCH takes the days finalised while the locked store is disabled out of ClickHouse and copies them. A day whose count changed (the last 30 days) is rewritten.
func (s *BackupService) offsiteCopyCH(ctx context.Context, dest backupdest.Destination, cc coldtier.Config, key []byte, st *OffsiteLogsState, deadline time.Time) error {
	conn := s.a.GM.Repo.Conn
	hc, err := s.chHTTP(ctx)
	if err != nil {
		return err
	}
	cols, err := s.activityColumns(ctx)
	if err != nil {
		return err
	}
	type copied struct {
		n       int
		rows    int64
		destKey string
	}
	have := map[string]copied{}
	rows, err := s.db().QueryContext(ctx, `SELECT day, part, rows, dest_key FROM backup_log_copies WHERE dest = $1 AND part LIKE 'ch-%' AND superseded_at IS NULL AND deleted_at IS NULL`, st.Dest)
	if err != nil {
		return err
	}
	for rows.Next() {
		var day, part, dk string
		var n int64
		if err := rows.Scan(&day, &part, &n, &dk); err != nil {
			rows.Close()
			return err
		}
		idx, _ := strconv.Atoi(strings.TrimPrefix(part, "ch-"))
		if c, ok := have[day]; !ok || idx > c.n {
			have[day] = copied{n: idx, rows: n, destKey: dk}
		}
	}
	rows.Close()
	// An interrupted stream is visible only through Err; an incomplete "copied" list would lead to an unnecessary re-copy.
	if err := rows.Err(); err != nil {
		return err
	}
	months := map[string]uint64{}
	prows, err := conn.Query(ctx, `SELECT partition, sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table = ? GROUP BY partition ORDER BY partition`, coldActivityTbl)
	if err != nil {
		return err
	}
	var order []string
	for prows.Next() {
		var p string
		var n uint64
		if err := prows.Scan(&p, &n); err != nil {
			prows.Close()
			return err
		}
		months[p] = n
		order = append(order, p)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return err
	}
	if st.Months == nil {
		st.Months = map[string]uint64{}
	}
	now := s.now().UTC()
	settle := now.Add(-time.Duration(cc.LiveFinalizeHours)*time.Hour - coldMergeSettle)
	lastDay := time.Date(settle.Year(), settle.Month(), settle.Day(), 0, 0, 0, 0, time.UTC) // the days before this day are final
	recheck := lastDay.AddDate(0, 0, -offsiteRecheckDays)
	keyID := backup.KeyID(key)
	st.Pending = 0
	for _, m := range order {
		mStart, err := time.Parse("200601", m)
		if err != nil {
			continue
		}
		mEnd := mStart.AddDate(0, 1, 0)
		if !mStart.Before(lastDay) {
			continue
		}
		unchanged := st.Months[m] == months[m]
		if unchanged && !mEnd.After(recheck) {
			continue
		}
		from, to := mStart, mEnd
		if unchanged && recheck.After(from) {
			from = recheck
		}
		if to.After(lastDay) {
			to = lastDay
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			st.Pending++
			continue
		}
		crows, err := conn.Query(ctx, `SELECT toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d, count() FROM `+coldActivityTbl+` FINAL
			WHERE sql_timestamp >= ? AND sql_timestamp < ? GROUP BY d ORDER BY d`, from, to)
		if err != nil {
			return err
		}
		type dayCount struct {
			day string
			n   uint64
		}
		var days []dayCount
		for crows.Next() {
			var dc dayCount
			if err := crows.Scan(&dc.day, &dc.n); err != nil {
				crows.Close()
				return err
			}
			days = append(days, dc)
		}
		crows.Close()
		// If the daily count was interrupted (memory limit, connection loss) the month is not marked "complete" with an incomplete day list:
		// a past month that is marked would never be re-audited in later rounds and its days would never be copied to SFTP.
		if err := crows.Err(); err != nil {
			return err
		}
		complete := true
		for _, dc := range days {
			c, ok := have[dc.day]
			if ok && c.rows == int64(dc.n) {
				continue
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				complete = false
				st.Pending++
				continue
			}
			part := "ch-" + strconv.Itoa(c.n+1)
			destKey := fmt.Sprintf("%sd=%s/%s.parquet.qsb", destLogsDir, dc.day, part)
			q := "SELECT " + coldExportSelect(cols) + " FROM " + coldActivityTbl + " FINAL WHERE toDate(sql_timestamp, 'UTC') = toDate('" +
				dayDate(dc.day).Format("2006-01-02") + "') FORMAT Parquet"
			// wait_end_of_query: ClickHouse completes the response and sends it that way; if the query drops midway the status code is an error (a half file is not written).
			// A row group is at most 100,000 rows; it closes at a block exceeding 64 MB (uncompressed) (wide rows): in a disaster ClickHouse reads the file
			// row group by row group (backup_offsite_fetch.go), memory is bounded by one row group.
			body, err := hc.Query(ctx, q, nil, map[string]string{"wait_end_of_query": "1", "max_threads": "1", "output_format_parquet_row_group_size": "100000",
				"output_format_parquet_row_group_size_bytes": "67108864"})
			if err != nil {
				return fmt.Errorf("%s günü ClickHouse'tan okunamadı: %w", dc.day, err)
			}
			size, sum, err := offsitePut(ctx, dest, key, destKey, body)
			body.Close()
			if err != nil {
				return fmt.Errorf("%s günü SFTP'ye yazılamadı: %w", dc.day, err)
			}
			if err := s.recordCopy(ctx, st.Dest, dc.day, part, destKey, int64(dc.n), size, sum, keyID, offsiteRetain(dc.day, cc)); err != nil {
				return err
			}
			if ok {
				// A new full copy replaces the old one.
				if _, err := s.db().ExecContext(ctx, `UPDATE backup_log_copies SET superseded_at = NOW() WHERE dest = $1 AND day = $2 AND part <> $3 AND part LIKE 'ch-%' AND superseded_at IS NULL`, st.Dest, dc.day, part); err != nil {
					return err
				}
			}
			have[dc.day] = copied{n: c.n + 1, rows: int64(dc.n), destKey: destKey}
			t := s.now().UTC()
			st.LastCopyAt = &t
			st.copied++
		}
		if complete && mEnd.Before(lastDay.AddDate(0, 0, 1)) {
			st.Months[m] = months[m]
		}
	}
	return nil
}

// offsiteRetention deletes the expired and replaced copies from the backup location.
func (s *BackupService) offsiteRetention(ctx context.Context, dest backupdest.Destination, destID string) {
	rows, err := s.db().QueryContext(ctx, `SELECT day, part, dest_key FROM backup_log_copies WHERE dest = $1 AND deleted_at IS NULL AND (retain_until < $2 OR superseded_at IS NOT NULL) LIMIT 500`, destID, s.now().UTC())
	if err != nil {
		return
	}
	type del struct{ day, part, key string }
	var list []del
	for rows.Next() {
		var d del
		if rows.Scan(&d.day, &d.part, &d.key) == nil {
			list = append(list, d)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Printf("[backup] could not read the SFTP retention list: %v", err)
	}
	for _, d := range list {
		if err := dest.Delete(ctx, d.key); err != nil && !errors.Is(err, backupdest.ErrNotFound) {
			log.Printf("[backup] could not delete the SFTP log copy (%s): %v", d.key, err)
			continue
		}
		_, _ = s.db().ExecContext(ctx, `UPDATE backup_log_copies SET deleted_at = NOW() WHERE dest = $1 AND day = $2 AND part = $3`, destID, d.day, d.part)
	}
}

func (s *BackupService) offsiteSummary(ctx context.Context, st *OffsiteLogsState) {
	var first, last sql.NullString
	_ = s.db().QueryRowContext(ctx, `SELECT count(DISTINCT day), count(*), coalesce(sum(bytes), 0), coalesce(sum(rows), 0), min(day), max(day) FROM backup_log_copies
		WHERE dest = $1 AND deleted_at IS NULL AND superseded_at IS NULL`, st.Dest).Scan(&st.Days, &st.Files, &st.Bytes, &st.Rows, &first, &last)
	st.FirstDay, st.LastDay = first.String, last.String
	_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM backup_aux_copies WHERE dest = $1`, st.Dest).Scan(&st.AuxFiles)
}

// ---- in a disaster: from the log copies on SFTP to ClickHouse ----

// OffsiteLogRestore is the result of loading the log copies on SFTP into ClickHouse.
type OffsiteLogRestore struct {
	Files int    `json:"files"`
	Days  int    `json:"days"`
	Rows  uint64 `json:"rows"`
	Last  string `json:"last,omitempty"` // the last file loaded (if it is interrupted it continues from here)
	// Ranged: the (large) copies ClickHouse read range by range with url(); the others were loaded with the HTTP body.
	Ranged int `json:"ranged,omitempty"`
	// Failed: the copies that cannot be opened (another key, corrupt or tampered with) and that cannot be loaded, "file: reason". The job skips them and continues.
	Failed []string `json:"failed,omitempty"`
}

// restoreOffsiteLogs loads all the log copies in the backup location (in day order) into ClickHouse; a row already in ClickHouse is not rewritten.
// If after is given those up to that file are skipped (loaded in the previous attempt). keys: the backup password keys (chosen by the id in the header).
// Copies larger than offsiteRangeMinBytes are read by ClickHouse range by range with url() (backup_offsite_fetch.go; the file is not taken into memory);
// small ones, if the backup location does not offer random access or ClickHouse cannot reach the internal endpoint, are given as the HTTP body (input()).
func (s *BackupService) restoreOffsiteLogs(ctx context.Context, dest backupdest.Destination, keys [][]byte, after string, progress func(OffsiteLogRestore)) (OffsiteLogRestore, error) {
	var rep OffsiteLogRestore
	objs, err := dest.List(ctx, destLogsDir)
	if err != nil {
		return rep, err
	}
	var files []string
	sizes := map[string]int64{}
	for _, o := range objs {
		if strings.HasSuffix(o.Key, ".parquet.qsb") && o.Key > after {
			files = append(files, o.Key)
			sizes[o.Key] = o.Size
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return rep, nil
	}
	hc, err := s.chHTTP(ctx)
	if err != nil {
		return rep, err
	}
	cols, err := s.activityColumns(ctx)
	if err != nil {
		return rep, err
	}
	names, casts, err := s.activityInsertColumns(ctx, cols)
	if err != nil {
		return rep, err
	}
	insertHead := "INSERT INTO " + coldActivityTbl + " (" + strings.Join(names, ", ") + ") SELECT " + strings.Join(casts, ", ") + " FROM "
	structure := strings.ReplaceAll(coldStructure(cols), "'", "\\'")
	var fetch *offsiteFetch // the internal endpoint: opened at the first large copy, closed when loading ends
	ranged := true
	defer func() {
		if fetch != nil {
			fetch.Close()
		}
	}()
	conn := s.a.GM.Repo.Conn
	days := map[string]bool{}
	for _, f := range files {
		day := strings.TrimPrefix(strings.Split(strings.TrimPrefix(f, destLogsDir), "/")[0], "d=")
		if _, err := time.Parse("20060102", day); err != nil {
			continue
		}
		fail := func(reason string) {
			rep.Failed = append(rep.Failed, reason)
			rep.Last = f
			if progress != nil {
				progress(rep)
			}
		}
		date := dayDate(day).Format("2006-01-02")
		var before, afterN uint64
		_ = conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, date).Scan(&before)
		where := " WHERE log_id NOT IN (SELECT toString(log_id) FROM " + coldActivityTbl + " WHERE toDate(sql_timestamp, 'UTC') = toDate('" + date + "'))"
		loaded := false
		if ranged && sizes[f] >= offsiteRangeMinBytes {
			if fetch == nil {
				if fetch, err = startOffsiteFetch(hc.Addr()); err != nil {
					log.Printf("[backup] could not open the internal endpoint, the log copies will be uploaded in the HTTP body: %v", err)
					fetch, ranged = nil, false
				}
			}
			if fetch != nil {
				res, reason, err := s.restoreOffsiteRanged(ctx, hc, fetch, dest, f, keys, insertHead, structure, where)
				if err != nil {
					return rep, err
				}
				switch res {
				case offsiteRangedFailed:
					fail(reason)
					continue
				case offsiteRangedFallback:
					ranged = false // ClickHouse cannot reach the internal endpoint: the remaining files go with the body too
				default:
					loaded = true
					rep.Ranged++
				}
			}
		}
		if !loaded {
			reason, err := s.restoreOffsiteBody(ctx, hc, dest, f, keys, insertHead+"input('"+structure+"')"+where+" FORMAT Parquet")
			if err != nil {
				return rep, err
			}
			if reason != "" {
				fail(reason)
				continue
			}
		}
		_ = conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, date).Scan(&afterN)
		if afterN > before {
			rep.Rows += afterN - before
		}
		rep.Files++
		days[day] = true
		rep.Days, rep.Last = len(days), f
		if progress != nil {
			progress(rep)
		}
	}
	return rep, nil
}

// restoreOffsiteBody decrypts a log copy and gives it to ClickHouse as an HTTP body (ClickHouse takes the whole file into memory to read Parquet;
// for small copies). If err returns the job is retried; failed is why the file was skipped.
func (s *BackupService) restoreOffsiteBody(ctx context.Context, hc *qsdb.HTTPClient, dest backupdest.Destination, f string, keys [][]byte, q string) (failed string, err error) {
	rc, err := dest.Get(ctx, f)
	if err != nil {
		return "", fmt.Errorf("%s okunamadı: %w", f, err) // the backup location is unreachable: retried
	}
	defer rc.Close()
	br, k := backup.PickKey(rc, keys...)
	plain, err := backup.Decrypt(br, k)
	if err != nil {
		return fmt.Sprintf("%s: açılamadı: %v", f, err), nil
	}
	body := &firstErrReader{r: plain}
	err = hc.Exec(ctx, q, bufio.NewReaderSize(body, 1<<20), map[string]string{"input_format_parquet_allow_missing_columns": "1", "max_threads": "1", "max_insert_threads": "1"})
	if err == nil {
		return "", nil
	}
	// A decryption error (a truncated or tampered chunk) is in the file itself; retrying does not change the result.
	if body.err != nil && ctx.Err() == nil && fileCorrupt(body.err) {
		err = &qsdb.HTTPError{Status: 0, Message: body.err.Error()}
	}
	if ctx.Err() != nil || !qsdb.IsHTTPError(err) {
		return "", fmt.Errorf("%s ClickHouse'a yüklenemedi: %w", f, err) // a connection problem: retried
	}
	// ClickHouse rejected the file (corrupt Parquet, a truncated/tampered encrypted chunk): the other days still return.
	return fmt.Sprintf("%s: yüklenemedi: %v", f, err), nil
}

// activityInsertColumns are the columns to be written from the Parquet file to the activity table and their conversions (computed columns are not written).
func (s *BackupService) activityInsertColumns(ctx context.Context, cols []coldCol) (names, casts []string, err error) {
	computed := map[string]bool{}
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind IN ('MATERIALIZED', 'ALIAS')`, coldActivityTbl)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, nil, err
		}
		computed[n] = true
	}
	rows.Close()
	// If the computed column list is left incomplete INSERT tries to write to a computed column: it returns as an error.
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, c := range cols {
		if computed[c.Name] {
			continue
		}
		names = append(names, coldQuote(c.Name))
		switch {
		case c.Type == "UUID":
			casts = append(casts, "toUUID("+coldQuote(c.Name)+")")
		case coldFileType(c.Type) != c.Type:
			casts = append(casts, "CAST("+coldQuote(c.Name)+" AS "+c.Type+")")
		default:
			casts = append(casts, coldQuote(c.Name))
		}
	}
	return names, casts, nil
}

// humanBytes gives the byte count in readable form (1.5 GiB).
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// SetInstallDestination records the backup location chosen at install (the wizard's question; control-plane -set-backup-destination). The SFTP secrets
// are given in plain, SaveConfig encrypts them. The ClickHouse backup is also enabled (except the activity table). A saved backup location is not changed without replace.
func (s *BackupService) SetInstallDestination(ctx context.Context, method string, sftp SFTPTarget, lockDays int, replace bool) (BackupConfig, error) {
	cur := s.Config(ctx)
	if s.Configured(ctx) && cur.Method != "" && !replace {
		return cur, fmt.Errorf("yedek yeri zaten seçilmiş (%s); değiştirmek için Yedekleme ayarları", cur.Method)
	}
	c := cur
	if !s.Configured(ctx) {
		c = DefaultBackupConfig()
	}
	c.Enabled, c.Method = true, method
	if lockDays > 0 {
		c.PGLockDays = lockDays
	}
	if method == BackupMethodSFTP {
		if sftp.Port == 0 {
			sftp.Port = 22
		}
		sftp.PasswordEnc, sftp.PrivateKeyEnc = "", ""
		c.SFTP = sftp
	}
	c.ClickHouse = CHTarget{Enabled: true, Scope: "database", Tables: []string{}, Incremental: method == BackupMethodMinIO, FullEveryDays: 7}
	if err := s.SaveConfig(ctx, c); err != nil {
		return c, err
	}
	return s.Config(ctx), nil
}

// firstErrReader keeps the first error of the stream being read (the HTTP client reading the body wraps the error with its own error).
type firstErrReader struct {
	r   io.Reader
	err error
}

func (f *firstErrReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && f.err == nil {
		f.err = err
	}
	return n, err
}

// fileCorrupt: the decryption error comes from the file itself (another key, a corrupt/tampered chunk, an unrecognised format). A truncated read does not
// count: it looks the same if the SFTP connection breaks midway, the job is retried.
func fileCorrupt(err error) bool {
	if errors.Is(err, backup.ErrWrongKey) || errors.Is(err, backup.ErrCorrupt) {
		return true
	}
	m := err.Error()
	return strings.Contains(m, "kurcalanmış") || strings.Contains(m, "geçersiz parça uzunluğu") || strings.Contains(m, "biçimi tanınmadı")
}

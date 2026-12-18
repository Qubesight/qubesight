// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Duplicate keys in archive days (2.0.140, migration 106: cold_day_dups).
//
// Rule (single definition): an event's identity is (sql_timestamp, log_id); the hot table (ReplacingMergeTree(received_at), ORDER BY sql_timestamp, log_id) keeps the
// NEWEST received_at row of the same key. Archive daily files are locked and never rewritten; the same key can be in two blocks (two received_at)
// (e.g. rows derived by a restore). So every path that READS the archive (report, count, export, proof, restore) counts a duplicate key once:
//   - rows with exactly the same content (except received_at) -> duplicate: once;
//   - rows with different content -> versions: the newest received_at wins (the same result as the table's FINAL).
// Verification and integrity paths (verify, day summary, quarantine) read the raw file: the locked file itself does not change, duplicates stay visible there.
//
// Cost: dedup is applied only to measured duplicate days (cold_day_dups, tied to the file signature); other days are read as today.

// archiveSQLHook: test only; transforms the archive statement before running it (a sim table instead of s3()).
var archiveSQLHook func(string) string

func archSQL(q string) string {
	if archiveSQLHook != nil {
		return archiveSQLHook(q)
	}
	return q
}

// coldDedupSource: reduces the archive source (the coldUnionSource output) to the newest version per key. First a three-column key scan (the newest received_at), then
// only those rows; duplicates with exactly the same received_at are reduced to one with LIMIT 1 BY.
func coldDedupSource(src string) string {
	return "(SELECT * FROM " + src + "\nWHERE (sql_timestamp, log_id, received_at) IN (SELECT sql_timestamp, log_id, max(received_at) FROM " + src +
		" GROUP BY sql_timestamp, log_id)\nLIMIT 1 BY sql_timestamp, log_id)"
}

// archArmSettings: the query-level settings of the archive arms. If there is a deduplicated (duplicate-keyed) day memory is LIMITED (2.0.140 lab round 2, F3): key grouping
// and the LIMIT 1 BY sort spill to disk past this threshold (lab: a day of 6.4 M rows hit ClickHouse's total memory limit and was dropped 58 times), threads limited to 2.
// An archive read without duplicates (raw file) stays without settings.
func archArmSettings(dedup bool) string {
	s := " SETTINGS input_format_parquet_allow_missing_columns = 1"
	if dedup {
		s += ", max_bytes_before_external_group_by = " + fmt.Sprint(dedupExternalBytes) + ", max_bytes_before_external_sort = " + fmt.Sprint(dedupExternalBytes) + ", max_threads = 2"
	}
	return s
}

// dedupExternalBytes: the most bytes deduplication keeps in memory (spills to disk if exceeded).
const dedupExternalBytes = 192 << 20

// dupDay: a measured duplicate day.
type dupDay struct {
	Day           string     `json:"day"` // YYYYMMDD
	RowsTotal     int64      `json:"rows_total"`
	RowsDistinct  int64      `json:"rows_distinct"`
	DupRows       int64      `json:"dup_rows"`
	SameContent   int64      `json:"same_content"`
	Versions      int64      `json:"versions"`
	FirstReceived *time.Time `json:"first_received,omitempty"`
	LastReceived  *time.Time `json:"last_received,omitempty"`
	Cause         string     `json:"cause"`
	CauseEN       string     `json:"cause_en"`
	MeasuredAt    time.Time  `json:"measured_at"`
	MeasuredMS    int        `json:"measured_ms"`
}

// dupDaysAll: the duplicate days whose signature is still valid (day -> record). Empty if there is no record or the files changed: today's behaviour.
func (s *ColdTierService) dupDaysAll(ctx context.Context) (map[string]dupDay, error) {
	out := map[string]dupDay{}
	db := s.db()
	if db == nil {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT day, signature, rows_total, rows_distinct, dup_rows, same_content, versions, first_received, last_received, cause, cause_en, measured_at, measured_ms
		FROM cold_day_dups WHERE dup_rows > 0 ORDER BY day`)
	if err != nil {
		return out, err
	}
	type rec struct {
		d   dupDay
		sig string
	}
	var recs []rec
	var days []string
	for rows.Next() {
		var r rec
		var fr, lr sql.NullTime
		if err := rows.Scan(&r.d.Day, &r.sig, &r.d.RowsTotal, &r.d.RowsDistinct, &r.d.DupRows, &r.d.SameContent, &r.d.Versions, &fr, &lr, &r.d.Cause, &r.d.CauseEN, &r.d.MeasuredAt, &r.d.MeasuredMS); err != nil {
			rows.Close()
			return out, err
		}
		r.d.Day = strings.TrimSpace(r.d.Day)
		if fr.Valid {
			t := fr.Time.UTC()
			r.d.FirstReceived = &t
		}
		if lr.Valid {
			t := lr.Time.UTC()
			r.d.LastReceived = &t
		}
		recs = append(recs, r)
		days = append(days, r.d.Day)
	}
	rows.Close()
	if len(recs) == 0 {
		return out, nil
	}
	sigs, err := daySignatures(ctx, db, days)
	if err != nil {
		return out, err
	}
	for _, r := range recs {
		if sigs[r.d.Day] != "" && sigs[r.d.Day] == r.sig {
			out[r.d.Day] = r.d
		}
	}
	return out, nil
}

// dupDaysIn: the duplicate days in the range [fromDay, toDay].
func (s *ColdTierService) dupDaysIn(ctx context.Context, fromDay, toDay string) map[string]dupDay {
	all, err := s.dupDaysAll(ctx)
	if err != nil || len(all) == 0 {
		return nil
	}
	out := map[string]dupDay{}
	for d, v := range all {
		if d >= fromDay && d <= toDay {
			out[d] = v
		}
	}
	return out
}

// dupKeySQL: the detail of keys that have more than one row in the source (duplicate count, content same/different, oldest/newest received_at, most frequent source file).
// sf: the expression of the source file column if there is one, otherwise empty text.
func dupDetailSQL(src string, cols []coldCol, hasSourceFile bool) string {
	sf := "''"
	if hasSourceFile {
		sf = "toString(source_file)"
	}
	h := coldRowHash(cols)
	return `SELECT toUInt64(sum(c)) AS total_dup, toUInt64(count()) AS dup_keys, toUInt64(sum(c - h)) AS same_content, toUInt64(sum(h - 1)) AS versions, min(mn), max(mx), topK(1)(sf)[1] FROM (
		SELECT sql_timestamp, log_id, count() AS c, uniqExact(` + h + `) AS h, min(received_at) AS mn, max(received_at) AS mx, any(` + sf + `) AS sf FROM ` + src + `
		WHERE (sql_timestamp, log_id) IN (SELECT sql_timestamp, log_id FROM ` + src + ` GROUP BY sql_timestamp, log_id HAVING count() > 1)
		GROUP BY sql_timestamp, log_id)` + archArmSettings(true)
}

// measureDayDups: measures the duplicate keys in the day's files and writes to cold_day_dups (deletes the record if there are no duplicates). Since the files are locked the result
// is valid by signature. Day verification (VerifyDay) calls it when it finds duplicates.
func (s *ColdTierService) measureDayDups(ctx context.Context, day string, fileRows, distinctKeys int64) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	sigs, err := daySignatures(ctx, db, []string{day})
	if err != nil || sigs[day] == "" {
		return errLf("günün arşiv kaydı yok", "the day has no archive record")
	}
	if fileRows <= distinctKeys {
		_, err := db.ExecContext(ctx, `DELETE FROM cold_day_dups WHERE day = $1`, day)
		return err
	}
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() {
		return errLf("arşiv kapalı", "the archive is disabled")
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return archiveDownError(d)
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return err
	}
	files, err := s.coldDayFiles(ctx, day, day, nil)
	if err != nil || len(files) == 0 {
		return errLf("günün dosyaları okunamadı", "the day's files could not be read")
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return err
	}
	hasSF := false
	for _, c := range cols {
		if c.Name == "source_file" {
			hasSF = true
		}
	}
	started := time.Now()
	var totalDup, dupKeys, same, vers uint64
	var mn, mx time.Time
	var topSF string
	if err := s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), archSQL(dupDetailSQL(coldUnionSource(st, files, cols), cols, hasSF))).
		Scan(&totalDup, &dupKeys, &same, &vers, &mn, &mx, &topSF); err != nil {
		return err
	}
	rec := dupDay{Day: day, RowsTotal: fileRows, RowsDistinct: distinctKeys, DupRows: fileRows - distinctKeys, SameContent: int64(same), Versions: int64(vers)}
	rec.Cause, rec.CauseEN = dupCauseText(topSF, mn, mx, rec)
	var fr, lr any
	if !mn.IsZero() && mn.Year() > 1971 {
		fr, lr = mn.UTC(), mx.UTC()
	}
	_, err = db.ExecContext(ctx, `INSERT INTO cold_day_dups (day, signature, rows_total, rows_distinct, dup_rows, same_content, versions, first_received, last_received, cause, cause_en, measured_ms, measured_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW())
		ON CONFLICT (day) DO UPDATE SET signature = EXCLUDED.signature, rows_total = EXCLUDED.rows_total, rows_distinct = EXCLUDED.rows_distinct, dup_rows = EXCLUDED.dup_rows,
		same_content = EXCLUDED.same_content, versions = EXCLUDED.versions, first_received = EXCLUDED.first_received, last_received = EXCLUDED.last_received,
		cause = EXCLUDED.cause, cause_en = EXCLUDED.cause_en, measured_ms = EXCLUDED.measured_ms, measured_at = NOW()`,
		day, sigs[day], rec.RowsTotal, rec.RowsDistinct, rec.DupRows, rec.SameContent, rec.Versions, fr, lr, rec.Cause, rec.CauseEN, int(time.Since(started).Milliseconds()))
	if err == nil {
		s.InvalidateTableProofs(ctx, day) // the archive side measure changed: the proof is rebuilt
		s.queueTableProof([]string{day})
		log.Printf("[cold] day %s: %d duplicate key rows measured (%d same content, %d versions), %.1f s", day, rec.DupRows, rec.SameContent, rec.Versions, time.Since(started).Seconds())
	}
	return err
}

// dupCauseText: the cause of the duplication (evidence-based): if there is a source file name "the same Guardium archive file was processed twice", otherwise generic.
func dupCauseText(sourceFile string, first, last time.Time, d dupDay) (string, string) {
	span := ""
	spanEN := ""
	if !first.IsZero() && first.Year() > 1971 {
		span = fmt.Sprintf(" (%s ve %s)", first.UTC().Format("2006-01-02 15:04"), last.UTC().Format("2006-01-02 15:04"))
		spanEN = fmt.Sprintf(" (%s and %s)", first.UTC().Format("2006-01-02 15:04"), last.UTC().Format("2006-01-02 15:04"))
	}
	kind := ""
	kindEN := ""
	switch {
	case d.Versions == 0:
		kind, kindEN = "satırlar birebir aynı", "the rows are identical"
	case d.SameContent == 0:
		kind, kindEN = "satırların içeriği farklı (en yenisi geçerli)", "the rows differ (the newest wins)"
	default:
		kind, kindEN = "bir kısmı birebir aynı, bir kısmı farklı sürüm", "some rows are identical, some are different versions"
	}
	if sourceFile != "" {
		return fmt.Sprintf("Aynı Guardium arşiv dosyası (%s) iki kez işlendi%s: %s.", sourceFile, span, kind),
			fmt.Sprintf("The same Guardium archive file (%s) was processed twice%s: %s.", sourceFile, spanEN, kindEN)
	}
	return fmt.Sprintf("Aynı olay arşive iki kez alındı%s: %s.", span, kind), fmt.Sprintf("The same event was received into the archive twice%s: %s.", spanEN, kindEN)
}

// dupDaySet: only the day set of duplicate days (report path: a short PG query, signature-checked).
func (s *ColdTierService) dupDaySet(ctx context.Context, fromDay, toDay string) map[string]bool {
	m := s.dupDaysIn(ctx, fromDay, toDay)
	if len(m) == 0 {
		return nil
	}
	out := map[string]bool{}
	for d := range m {
		out[d] = true
	}
	return out
}

// dedupDigest: the deduplicated archive digest of a duplicate day (for proof): "count, sum, xor" (row hash excluding received_at) and the received_at digest.
func (s *ColdTierService) dedupArchiveDigest(ctx context.Context, day string, cols []coldCol) (n, sum, x uint64, rkey string, err error) {
	cfg, _, e := s.Config(ctx)
	if e != nil || !cfg.Enabled() {
		return 0, 0, 0, "", errLf("arşiv kapalı", "the archive is disabled")
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return 0, 0, 0, "", archiveDownError(d)
	}
	st, e := coldtier.Open(cfg)
	if e != nil {
		return 0, 0, 0, "", e
	}
	files, e := s.coldDayFiles(ctx, day, day, nil)
	if e != nil || len(files) == 0 {
		return 0, 0, 0, "", errLf("günün dosyaları okunamadı", "the day's files could not be read")
	}
	ded := coldDedupSource(coldUnionSource(st, files, cols))
	q := `SELECT count(), sum(h), groupBitXor(h), sum(r), groupBitXor(r) FROM (SELECT ` + coldRowHash(cols) + ` AS h, ` + tableRKeyExpr + ` AS r FROM ` + ded +
		`)` + archArmSettings(true)
	var rn, rsum, rx uint64
	if err := s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), archSQL(q)).Scan(&n, &sum, &x, &rsum, &rx); err != nil {
		return 0, 0, 0, "", err
	}
	_ = rn
	return n, sum, x, fmtDigest(n, rsum, rx), nil
}

// dupSweepCandidates: days that have no verification (file rows/distinct key) or whose signature has gone stale.
func (s *ColdTierService) dupSweepCandidates(ctx context.Context) []string {
	db := s.db()
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT trim(day) FROM cold_days ORDER BY 1`)
	if err != nil {
		return nil
	}
	var days []string
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			days = append(days, d)
		}
	}
	rows.Close()
	if len(days) == 0 {
		return nil
	}
	sigs, err := daySignatures(ctx, db, days)
	if err != nil {
		return nil
	}
	have := map[string]string{}
	vr, err := db.QueryContext(ctx, `SELECT trim(day), signature FROM cold_day_verification WHERE dims_version = $1`, dayVerifyDimsVersion)
	if err == nil {
		for vr.Next() {
			var d, sg string
			if vr.Scan(&d, &sg) == nil {
				have[d] = sg
			}
		}
		vr.Close()
	}
	var todo []string
	for _, d := range days {
		if sigs[d] != "" && have[d] != sigs[d] {
			todo = append(todo, d)
		}
	}
	sort.Strings(todo)
	return todo
}

// QueueDupSweep: queues the unmeasured archive days (no record or stale signature) to the background day verifier; if verification finds duplicates it writes the detail.
// The calling process (startup delay + once a day) is throttled: 5 s wait per day in dayVerifyPause.
func (s *ColdTierService) QueueDupSweep(ctx context.Context) int {
	todo := s.dupSweepCandidates(ctx)
	// Days that have a verification but no duplicate detail are completed too.
	if db := s.db(); db != nil {
		rows, err := db.QueryContext(ctx, `SELECT trim(v.day) FROM cold_day_verification v LEFT JOIN cold_day_dups d ON d.day = v.day
			WHERE v.file_rows > v.distinct_keys AND (d.day IS NULL OR d.dup_rows <> v.file_rows - v.distinct_keys)`)
		if err == nil {
			for rows.Next() {
				var d string
				if rows.Scan(&d) == nil {
					todo = append(todo, d)
				}
			}
			rows.Close()
		}
	}
	if len(todo) == 0 {
		return 0
	}
	s.queueDayVerification(uniqStrings(todo))
	return len(todo)
}

// StartDupSweep: at startup (delayed) and once a day.
func (s *ColdTierService) StartDupSweep(ctx context.Context) {
	go func() {
		wait := 3 * time.Minute
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if cfg, _, err := s.Config(ctx); err == nil && cfg.Enabled() {
				if n := s.QueueDupSweep(ctx); n > 0 {
					log.Printf("[cold] %d archive days queued for duplicate key measurement", n)
				}
			}
			wait = 24 * time.Hour
		}
	}()
}

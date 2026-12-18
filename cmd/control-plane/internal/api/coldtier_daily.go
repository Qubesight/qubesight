// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Daily merge. Every 10-minute block is written immediately with the short lock (BlockLockDays); when the event day becomes final (the day ended, Guardium live
// rows are final, no new block arrived for that day in the last hour) that day's block files are merged into a single daily file:
//
//  1. ClickHouse reads the locked block files and writes the daily file (the block files are not touched: the lock does not prevent reading and writing a new file).
//  2. The row digests (count:sum:XOR) of the two sides are compared; if they do not match no record is made (the written version is never read, it goes away when its short lock expires).
//  3. The record in PostgreSQL: the daily file, the source blocks (merged_days), the day's verification entry.
//  4. The locked manifest is written and the daily file's lock is extended to ColdYears years (if cut short the maintenance round retries).
//
// Reports read only the daily files recorded in PostgreSQL and the block files not yet merged, by their explicit names. Block files are deleted only after
// their days are merged and the daily files' long lock is set and their own short locks have expired; the lock of block
// files that would expire before merging is extended (the data is never unlocked for a moment).

const (
	coldMergePerRun  = 40                 // the most days merged in one round
	coldMergeQuiet   = time.Hour          // the last block for that day must have arrived before this (so that late rows are merged together)
	coldMergeSettle  = 2 * time.Hour      // the day's end + the live finalisation time + this margin
	coldKeepAhead    = 7 * 24 * time.Hour // the lock of an unmerged block file is extended if it is shorter than this
	coldMaintPerRun  = 500                // the most blocks in a maintenance round
	settingColdFloor = "cold_hot_floor"   // the day after the last month dropped from the hot tier (YYYYMM)
)

type coldMergeDay struct {
	Day     string
	Sources []coldtier.DailySource
	Rows    []int64 // the total rows of the source blocks (in the same order; used to slice the merge for memory)
}

// mergeEligible returns the days ready to be merged and their source blocks.
func (s *ColdTierService) mergeEligible(ctx context.Context, cfg coldtier.Config, limit int) ([]coldMergeDay, error) {
	now := s.now().UTC()
	settle := time.Duration(cfg.LiveFinalizeHours)*time.Hour + coldMergeSettle
	rows, err := s.db().QueryContext(ctx, `
		SELECT d, array_agg((extract(epoch FROM block_start) * 1000)::bigint ORDER BY block_start, kind), array_agg(kind ORDER BY block_start, kind), array_agg(rows ORDER BY block_start, kind)
		FROM (SELECT block_start, kind, rows, status, unnest(days) AS d, merged_days FROM cold_blocks
			WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)) x
		WHERE NOT (d = ANY(merged_days))
		  AND NOT EXISTS (SELECT 1 FROM cold_day_checks c WHERE c.day = x.d AND c.heal_tried_at IS NOT NULL AND c.heal_tried_at > $4)
		GROUP BY d
		HAVING bool_and(status <> 'pending') AND max(block_start) < $1 AND (to_date(d, 'YYYYMMDD') + interval '1 day') AT TIME ZONE 'UTC' < $2
		ORDER BY d LIMIT $3`, now.Add(-coldMergeQuiet), now.Add(-settle), limit, now.Add(-coldHealRetry))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coldMergeDay
	for rows.Next() {
		var d string
		var blocks pq.Int64Array
		var kinds pq.StringArray
		var nrows pq.Int64Array
		if err := rows.Scan(&d, &blocks, &kinds, &nrows); err != nil {
			return nil, err
		}
		m := coldMergeDay{Day: d}
		for i, b := range blocks {
			m.Sources = append(m.Sources, coldtier.DailySource{Block: time.UnixMilli(b).UTC(), Kind: kinds[i]})
			m.Rows = append(m.Rows, nrows[i])
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// blockRel is the name of a block's day file relative to DataPrefix (without extension).
func blockRel(day string, src coldtier.DailySource) string {
	return fmt.Sprintf("d=%s/%s-%d", day, src.Kind, src.Block.UTC().UnixMilli())
}

// mergeDays merges the ready days; returns the number of days merged. A day's error (comparison, source digest, write) holds that day and is
// written to the record; the sealing of other days does NOT STOP. The first error (if any) returns after all days have been tried.
func (e *coldExporter) mergeDays(ctx context.Context, deadline time.Time) (int, error) {
	days, err := e.s.mergeEligible(ctx, e.cfg, coldMergePerRun)
	if err != nil {
		return 0, err
	}
	done := 0
	var first error
	for _, d := range days {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		if time.Now().After(deadline) {
			break
		}
		if err := e.alive(ctx); err != nil {
			return done, err
		}
		// First the source blocks' files are checked against their digest at transfer time (a file written over is recorded here as an intervention and that day is not merged).
		if err := e.checkSourceDigests(ctx, d.Sources); err != nil {
			e.s.noteDay(ctx, d.Day, locOfErr(err), true)
			if first == nil {
				first = fmt.Errorf("%s günü birleştirilemedi: %w", d.Day, err)
			}
			continue
		}
		// Before sealing: the day's rows in the hot table are compared with the locked files; if there is a difference (it is completed if within the window) the day waits in this round
		// (a day transferred short is not counted "complete").
		held, reason, perr := e.preSealCheck(ctx, d.Day, deadline)
		if perr != nil {
			if e.lostLock(ctx, perr) {
				return done, perr // the lock was lost: not the day's error; no backoff is written, the new owner continues the day immediately
			}
			e.s.noteDay(ctx, d.Day, locOfErr(perr), true)
			if first == nil {
				first = fmt.Errorf("day %s could not be checked before sealing: %w", d.Day, perr)
			}
			continue
		}
		if held {
			// A completion awaiting verification is short: it does not wait for a retry; a day awaiting approval (outside the window) is looked at again at a long interval.
			e.s.noteDay(ctx, d.Day, Loc{TR: "hold: " + reason.TR, EN: "hold: " + reason.EN}, reason == lateReasonAck)
			continue
		}
		if err := e.mergeDay(ctx, d); err != nil {
			if e.lostLock(ctx, err) {
				return done, err
			}
			e.s.noteDay(ctx, d.Day, locOfErr(err), true)
			if first == nil {
				first = fmt.Errorf("%s günü birleştirilemedi: %w", d.Day, err)
			}
			continue
		}
		e.s.noteDay(ctx, d.Day, Loc{}, false)
		done++
	}
	return done, first
}

// noteDay writes the result of a day's merge attempt (an error or a wait reason; empty: clean) to cold_day_checks. backoff: do not retry the same day for a while.
// If there is no record it is created as 'pending': a waiting day counts as "unverified" and prevents the drop from the hot tier.
func (s *ColdTierService) noteDay(ctx context.Context, day string, msg Loc, backoff bool) {
	var tried any
	if backoff {
		tried = s.now().UTC()
	}
	if msg.EN == "" {
		msg.EN = msg.TR
	}
	if msg.TR != "" && backoff {
		log.Printf("[coldtier] day %s: %s", day, msg.TR)
	}
	if _, err := s.db().ExecContext(ctx, `INSERT INTO cold_day_checks (day, status, heal_tried_at, heal_error, heal_error_en) VALUES ($1, 'pending', $2, $3, $4)
		ON CONFLICT (day) DO UPDATE SET heal_tried_at = $2, heal_error = $3, heal_error_en = $4`, day, tried, trunc(msg.TR, 500), trunc(msg.EN, 500)); err != nil {
		log.Printf("[coldtier] could not write the state of day %s: %v", day, err)
	}
}

// coldMergeChunk bounds the sources to be merged for memory: the first sources whose total rows do not exceed coldMergeMaxRows (at least one). The rest are merged in
// later rounds of this day as the second/third daily file. more: there are remaining sources.
func coldMergeChunk(d coldMergeDay) (coldMergeDay, bool) {
	var total int64
	n := 0
	for i := range d.Sources {
		var r int64
		if i < len(d.Rows) {
			r = d.Rows[i]
		}
		if n > 0 && total+r > coldMergeMaxRows {
			break
		}
		total += r
		n++
	}
	if n == len(d.Sources) {
		return d, false
	}
	out := coldMergeDay{Day: d.Day, Sources: d.Sources[:n]}
	if len(d.Rows) >= n {
		out.Rows = d.Rows[:n]
	}
	return out, true
}

func (e *coldExporter) mergeDay(ctx context.Context, d coldMergeDay) error {
	db := e.s.db()
	d, more := coldMergeChunk(d)
	if err := e.checkSourceDigests(ctx, d.Sources); err != nil {
		return err
	}
	var batch int
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(batch), 0) + 1 FROM cold_days WHERE day = $1`, d.Day).Scan(&batch); err != nil {
		return err
	}
	// Sequence: a large day is split into several daily files (more); if a sealed file exists before the sequence's first file the day "had been sealed before".
	series, late := batch, false
	for _, src := range d.Sources {
		if _, isLate := coldtier.BaseKind(src.Kind); isLate {
			late = true
		}
	}
	var prevBatch, prevSeries int
	var prevMore bool
	if err := db.QueryRowContext(ctx, `SELECT batch, series, more FROM cold_days WHERE day = $1 ORDER BY batch DESC LIMIT 1`, d.Day).Scan(&prevBatch, &prevSeries, &prevMore); err == nil && prevMore {
		series = prevSeries
		if series == 0 {
			series = prevBatch
		}
	}
	rels := make([]string, len(d.Sources))
	for i, src := range d.Sources {
		rels[i] = blockRel(d.Day, src)
	}
	source := e.s3Func(coldtier.BraceKeys(coldtier.DataPrefix, rels, ".parquet"), coldStructure(e.cols))
	key := coldtier.DailyKey(d.Day, batch)
	conn := e.s.a.GM.Repo.Conn
	// Copied as a stream (no sorting, single thread, small row groups): a busy day (lab: 6.5 M rows, 7.7 GB text) exceeded the 6 GiB
	// query limit when sorting; this way it stays at 2.7 GiB. Rows are written in block order (arrival time).
	ins := fmt.Sprintf("INSERT INTO FUNCTION %s SELECT %s FROM %s SETTINGS s3_truncate_on_insert = 1, output_format_parquet_compression_method = 'zstd', input_format_parquet_allow_missing_columns = 1, output_format_parquet_row_group_size = 100000, max_threads = 1",
		e.s3Func(key, ""), coldColumnList(e.cols), source)
	// The object is overwritten (s3_truncate_on_insert): retrying with less memory at the memory limit is safe.
	if err := conn.Exec(chmem.Idempotent(ctx), ins); err != nil {
		return err
	}
	want, wantRows, err := e.digestOf(ctx, source)
	if err != nil {
		return fmt.Errorf("blok dosyaları okunamadı: %w", err)
	}
	got, gotRows, err := e.digestOf(ctx, e.s3Func(key, coldStructure(e.cols)))
	if err != nil {
		return fmt.Errorf("günlük dosya okunamadı: %w", err)
	}
	if got != want || gotRows == 0 {
		return fmt.Errorf("günlük dosya blok dosyalarıyla tutmuyor (%s ≠ %s)", got, want)
	}
	colsJSON, _ := json.Marshal(e.cols)
	srcJSON, _ := json.Marshal(d.Sources)
	if err := e.alive(ctx); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest, columns, sources, created_at, created_by, series, more, late)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, NOW(), $8, $9, $10, $11)`, d.Day, batch, key, int64(wantRows), want, string(colsJSON), string(srcJSON), e.node, series, more, late); err != nil {
		return err
	}
	for _, src := range d.Sources {
		if _, err := tx.ExecContext(ctx, `UPDATE cold_blocks SET merged_days = array_append(merged_days, $3::text)
			WHERE block_start = $1 AND kind = $2 AND NOT ($3::text = ANY(merged_days))`, src.Block, src.Kind, d.Day); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_day_checks (day, status) VALUES ($1, 'pending')
		ON CONFLICT (day) DO UPDATE SET status = 'pending', verified_at = NULL, detail = '', violation = NULL`, d.Day); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := e.s.sealDaily(ctx, e.st, e.cfg, d.Day, batch); err != nil {
		return err
	}
	// The last file of the sequence is sealed: the day is immediately put in the table proof queue (proven without anyone querying; coldtier_tableread.go).
	if !more {
		e.s.ProveAfterExport(d.Day)
	}
	// The rebuild of the dashboard summaries is queued ONLY when needed, once after the last file of the sequence: if there is a late row file among the sequence's sources
	// (the summary round may have missed those rows) or the day was already sealed before this sequence started.
	if !more {
		var lateInSeries bool
		if err := db.QueryRowContext(ctx, `SELECT coalesce(bool_or(late), false) FROM cold_days WHERE day = $1 AND batch >= $2`, d.Day, series).Scan(&lateInSeries); err == nil && (lateInSeries || series > 1) {
			e.s.enqueueDashRepair(ctx, d.Day, "cold_late_batch")
		}
	}
	return nil
}

// checkSourceDigests re-digests the source blocks' files once before merging: if it does not match the digest recorded at transfer time
// (the file was hidden or written over and could not be restored) no merge is done and a store intervention is recorded.
func (e *coldExporter) checkSourceDigests(ctx context.Context, srcs []coldtier.DailySource) error {
	db := e.s.db()
	for _, src := range srcs {
		var days pq.StringArray
		var digest string
		var colsRaw []byte
		var checked sql.NullTime
		if err := db.QueryRowContext(ctx, `SELECT days, digest, columns, digest_checked_at FROM cold_blocks WHERE block_start = $1 AND kind = $2`, src.Block, src.Kind).
			Scan(&days, &digest, &colsRaw, &checked); err != nil {
			return err
		}
		if checked.Valid || digest == "" {
			continue
		}
		var cols []coldCol
		if json.Unmarshal(colsRaw, &cols) != nil || len(cols) == 0 {
			cols = e.cols
		}
		q := fmt.Sprintf("SELECT count(), sum(h), groupBitXor(h) FROM (SELECT %s AS h FROM %s)", coldRowHash(cols), e.s3Func(coldFilesGlob(src.Kind, src.Block, days), coldStructure(cols)))
		var n, sum, x uint64
		readErr := e.s.a.GM.Repo.Conn.QueryRow(ctx, q).Scan(&n, &sum, &x)
		got := fmt.Sprintf("%d:%016x:%016x", n, sum, x)
		if readErr == nil && got == digest {
			if _, err := db.ExecContext(ctx, `UPDATE cold_blocks SET digest_checked_at = $3 WHERE block_start = $1 AND kind = $2`, src.Block, src.Kind, e.s.now().UTC()); err != nil {
				return err
			}
			continue
		}
		// Could not be read or the digest does not match: if one of the files has more than one version it was written over (intervention); otherwise a transient read error.
		var changed []string
		for _, d := range days {
			key := coldtier.DataKey(d, src.Block, src.Kind)
			if m, err := e.st.ScanStates(ctx, key); err == nil && m[key] != nil && (m[key].Versions > 1 || m[key].LatestMarker) {
				changed = append(changed, key)
			}
		}
		if readErr != nil && len(changed) == 0 {
			return fmt.Errorf("%s bloğu okunamadı: %w", src.Block.Format(time.RFC3339), readErr)
		}
		for _, key := range changed {
			e.s.storeEvent(ctx, key, "changed", fmt.Sprintf("%s %s bloğunun kilitli dosyasına sonradan yeni sürüm yazılmış; özet aktarım anındakiyle tutmuyor", src.Kind, src.Block.Format(time.RFC3339)), false)
		}
		if len(changed) == 0 {
			e.s.storeEvent(ctx, coldtier.DataKey(days[0], src.Block, src.Kind), "changed", fmt.Sprintf("%s %s bloğunun dosyaları aktarım anındaki özetle tutmuyor (%s ≠ %s)", src.Kind, src.Block.Format(time.RFC3339), got, digest), false)
		}
		return fmt.Errorf("%s bloğunun kilitli dosyaları değişmiş: birleştirme durduruldu (asıl sürüm depoda kilitli)", src.Block.Format(time.RFC3339))
	}
	return nil
}

// digestOf is the row count and digest of an s3() source.
func (e *coldExporter) digestOf(ctx context.Context, src string) (string, uint64, error) {
	q := fmt.Sprintf("SELECT count(), sum(h), groupBitXor(h) FROM (SELECT %s AS h FROM %s) SETTINGS input_format_parquet_allow_missing_columns = 1", coldRowHash(e.cols), src)
	var n, sum, x uint64
	if err := e.s.a.GM.Repo.Conn.QueryRow(ctx, q).Scan(&n, &sum, &x); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%d:%016x:%016x", n, sum, x), n, nil
}

// coldColumnList, the column names (in file schema order).
func coldColumnList(cols []coldCol) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = coldQuote(c.Name)
	}
	return strings.Join(parts, ", ")
}

// sealDaily writes the daily file's manifest and extends the lock of the file and the manifest to ColdYears years.
func (s *ColdTierService) sealDaily(ctx context.Context, st *coldtier.Store, cfg coldtier.Config, day string, batch int) error {
	db := s.db()
	var key, digest, by string
	var rows int64
	var colsRaw, srcRaw []byte
	var created time.Time
	if err := db.QueryRowContext(ctx, `SELECT data_key, rows, digest, columns, sources, created_at, created_by FROM cold_days WHERE day = $1 AND batch = $2`, day, batch).
		Scan(&key, &rows, &digest, &colsRaw, &srcRaw, &created, &by); err != nil {
		return err
	}
	var cols []coldCol
	var srcs []coldtier.DailySource
	_ = json.Unmarshal(colsRaw, &cols)
	_ = json.Unmarshal(srcRaw, &srcs)
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name + ":" + c.Type
	}
	mk := coldtier.DailyManifestKey(day, batch)
	m := coldtier.DailyManifest{Version: 1, Day: day, Batch: batch, Rows: uint64(rows), Columns: names, Digest: digest, Sources: srcs, CreatedAt: created.UTC(),
		Node: by, Product: runningVersion()}
	if ok, err := st.Exists(ctx, mk); err != nil {
		return err
	} else if !ok {
		if err := st.PutJSON(ctx, mk, m); err != nil {
			return fmt.Errorf("günlük manifest yazılamadı: %w", err)
		}
	}
	until := cfg.DailyRetainUntil(created)
	for _, k := range []string{key, mk} {
		if _, err := st.ExtendRetention(ctx, k, until); err != nil {
			return fmt.Errorf("%s kilidi uzatılamadı: %w", k, err)
		}
	}
	// The versions the product wrote are recorded: the maintenance round checks that the version read is one of these (hiding / overwriting).
	dv, err := st.LatestVersion(ctx, key)
	if err != nil {
		return err
	}
	mv, err := st.LatestVersion(ctx, mk)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE cold_days SET retain_until = $3, manifest_key = $4,
		data_version = CASE WHEN data_version = '' THEN $5 ELSE data_version END, data_read_version = CASE WHEN data_read_version = '' THEN $5 ELSE data_read_version END,
		manifest_version = CASE WHEN manifest_version = '' THEN $6 ELSE manifest_version END, manifest_read_version = CASE WHEN manifest_read_version = '' THEN $6 ELSE manifest_read_version END
		WHERE day = $1 AND batch = $2`, day, batch, until, mk, dv, mv)
	return err
}

// storeEvent records an intervention found in the locked store (alarm and critical audit record).
// An intervention that cannot be fixed (stops the merge) is found again every round: it is recorded once a day for the same key and type.
func (s *ColdTierService) storeEvent(ctx context.Context, key, kind, detail string, healed bool) {
	db := s.db()
	if db == nil {
		return
	}
	res, err := db.ExecContext(ctx, `INSERT INTO cold_store_events (at, object_key, kind, detail, healed) SELECT $1::timestamptz, $2::text, $3::text, $4::text, $5::boolean
		WHERE $5::boolean OR NOT EXISTS (SELECT 1 FROM cold_store_events WHERE object_key = $2::text AND kind = $3::text AND NOT healed AND at > $1::timestamptz - interval '1 day')`,
		s.now().UTC(), key, kind, trunc(detail, 500), healed)
	if err != nil {
		log.Printf("[coldtier] could not write the intervention record (%s %s): %v", kind, key, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	{
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_store_tampering", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "critical",
			TargetType: "cold_object", TargetID: key, Details: map[string]any{"kind": kind, "detail": detail, "healed": healed}})
	}
}

// coldSweepPrefixes are the key prefixes the periodic sweep (sweepStore) scans: delete markers over files under them are removed and recorded there ("hidden").
var coldSweepPrefixes = []string{coldtier.DailyPrefix, coldtier.DataPrefix, "manifests/", quarantinePrefix, lateRecordPrefix}

// sweepStore scans the locked store: removes the marker of hidden (delete-marked) files; if the version read of the daily files is not the version the product wrote
// (a new version was written over it) it copies the original version server-side and puts it on top again. Every intervention is recorded.
func (s *ColdTierService) sweepStore(ctx context.Context, st *coldtier.Store) error {
	states := map[string]*coldtier.ObjectState{}
	// late-exceptions/ (quarantine objects + the persistent record of the decision) and late-records/ (persistent records of late rows) are scanned too: the marker of an object hidden with a delete marker is removed (fourth review M4).
	for _, p := range coldSweepPrefixes {
		m, err := st.ScanStates(ctx, p)
		if err != nil {
			return fmt.Errorf("depo taranamadı: %w", err)
		}
		for k, v := range m {
			states[k] = v
		}
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := states[k]
		if !v.LatestMarker {
			continue
		}
		if err := st.RemoveMarkers(ctx, k, v.Markers); err != nil {
			return fmt.Errorf("%s silme işareti kaldırılamadı: %w", k, err)
		}
		if v.Versions == 0 {
			continue // a key whose data is already deleted (lock expired): only the marker is cleaned
		}
		s.storeEvent(ctx, k, "hidden", fmt.Sprintf("dosya silme işaretiyle gizlenmişti; %d işaret kaldırıldı, kilitli sürüm yeniden görünür", len(v.Markers)), true)
		if lv, err := st.LatestVersion(ctx, k); err == nil {
			v.Latest, v.LatestMarker = lv, false
		}
	}
	db := s.db()
	rows, err := db.QueryContext(ctx, `SELECT day, batch, data_key, manifest_key, data_version, data_read_version, manifest_version, manifest_read_version, retain_until
		FROM cold_days WHERE retain_until IS NOT NULL ORDER BY day, batch`)
	if err != nil {
		return err
	}
	type dv struct {
		day                    string
		batch                  int
		dk, mk, dO, dR, mO, mR string
		until                  time.Time
	}
	var list []dv
	for rows.Next() {
		var x dv
		if err := rows.Scan(&x.day, &x.batch, &x.dk, &x.mk, &x.dO, &x.dR, &x.mO, &x.mR, &x.until); err == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	pin := func(key, orig, read string, until time.Time) (string, string, error) {
		v := states[key]
		if v == nil || v.Versions == 0 || v.Latest == "" {
			return orig, read, nil // recorded but not visible in the store: reported as a verification error
		}
		if orig == "" {
			return v.Latest, v.Latest, nil // a record left from earlier versions: the first version seen is taken as the original
		}
		if v.Latest == read || v.Latest == orig {
			return orig, v.Latest, nil
		}
		nv, err := st.RestoreVersion(ctx, key, orig)
		if err != nil {
			return orig, read, fmt.Errorf("%s asıl sürümü geri getirilemedi: %w", key, err)
		}
		// The restored copy is also locked until the original version's lock end (if it were written over again the next round would restore it again).
		if _, err := st.ExtendRetention(ctx, key, until); err != nil {
			return orig, nv, fmt.Errorf("%s geri getirilen sürümün kilidi uzatılamadı: %w", key, err)
		}
		s.storeEvent(ctx, key, "overwritten", fmt.Sprintf("kilitli dosyanın üstüne yeni bir sürüm (%s) yazılmıştı; asıl sürüm (%s) yeniden en üste kopyalandı", v.Latest, orig), true)
		return orig, nv, nil
	}
	for _, x := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		dO, dR, err := pin(x.dk, x.dO, x.dR, x.until)
		if err != nil {
			return err
		}
		mO, mR, err := pin(x.mk, x.mO, x.mR, x.until)
		if err != nil {
			return err
		}
		if dO != x.dO || dR != x.dR || mO != x.mO || mR != x.mR {
			if _, err := db.ExecContext(ctx, `UPDATE cold_days SET data_version = $3, data_read_version = $4, manifest_version = $5, manifest_read_version = $6 WHERE day = $1 AND batch = $2`,
				x.day, x.batch, dO, dR, mO, mR); err != nil {
				return err
			}
		}
	}
	return s.sweepQuarantine(ctx, st, states)
}

// sweepQuarantine protects the pinned version of sealed quarantine objects (files + decision record): if the topmost version differs from the pinned one (a new version was written over it) the original version is copied
// server-side to the top again and the lock is extended to the target; a record whose version is not pinned (old) is pinned with the first version seen. Every intervention is recorded (fourth review M4).
func (s *ColdTierService) sweepQuarantine(ctx context.Context, st *coldtier.Store, states map[string]*coldtier.ObjectState) error {
	db := s.db()
	rows, err := db.QueryContext(ctx, `SELECT id, files, manifest_key, manifest_version, manifest_read_version FROM cold_late_exceptions WHERE state = 'sealed' ORDER BY id`)
	if err != nil {
		return err
	}
	type qx struct {
		id           int64
		files        []ColdQuarantineFile
		mkey, mO, mR string
	}
	var list []qx
	for rows.Next() {
		var x qx
		var fj []byte
		if err := rows.Scan(&x.id, &fj, &x.mkey, &x.mO, &x.mR); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal(fj, &x.files)
		list = append(list, x)
	}
	rows.Close()
	until := st.Config().DailyRetainUntil(time.Now())
	pin := func(key, orig, read string) (string, string, error) {
		v := states[key]
		if v == nil || v.Versions == 0 || v.Latest == "" {
			return orig, read, nil // recorded but not visible in the store: reported as a verification error
		}
		if orig == "" {
			return v.Latest, v.Latest, nil
		}
		if v.Latest == read || v.Latest == orig {
			return orig, v.Latest, nil
		}
		nv, err := st.RestoreVersion(ctx, key, orig)
		if err != nil {
			return orig, read, fmt.Errorf("%s asıl sürümü geri getirilemedi: %w", key, err)
		}
		if _, err := st.ExtendRetention(ctx, key, until); err != nil {
			return orig, nv, fmt.Errorf("%s geri getirilen sürümün kilidi uzatılamadı: %w", key, err)
		}
		s.storeEvent(ctx, key, "overwritten", fmt.Sprintf("kilitli karantina nesnesinin üstüne yeni bir sürüm (%s) yazılmıştı; asıl sürüm (%s) yeniden en üste kopyalandı", v.Latest, orig), true)
		return orig, nv, nil
	}
	for _, x := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		changed := false
		for i := range x.files {
			o, r, err := pin(x.files[i].Key, x.files[i].Version, x.files[i].ReadVersion)
			if err != nil {
				return err
			}
			if o != x.files[i].Version || r != x.files[i].ReadVersion {
				x.files[i].Version, x.files[i].ReadVersion, changed = o, r, true
			}
		}
		mO, mR, err := pin(x.mkey, x.mO, x.mR)
		if err != nil {
			return err
		}
		if changed || mO != x.mO || mR != x.mR {
			fj, _ := json.Marshal(x.files)
			if _, err := db.ExecContext(ctx, `UPDATE cold_late_exceptions SET files = $2::jsonb, manifest_version = $3, manifest_read_version = $4 WHERE id = $1`, x.id, string(fj), mO, mR); err != nil {
				return err
			}
		}
	}
	return nil
}

// maintain is the maintenance round: it completes daily files whose long lock has not been set, extends the lock of unmerged block files before it expires, and
// deletes block files whose days are merged and whose lock has expired.
func (s *ColdTierService) maintain(ctx context.Context, cfg coldtier.Config, st *coldtier.Store, deadline time.Time) error {
	db := s.db()
	// The vault integrity check (when due) first: the sweep below removes stray delete markers, and the check must see them before that. Only once this
	// process has finished setting the store up (tick's Ensure): a round whose tick failed because the store was not ready (a clean install a minute old) must not
	// judge a bucket that does not exist yet (D11).
	if s.storeSetUp(cfg) {
		s.vaultCheckRound(ctx, st)
	}
	if err := s.sweepStore(ctx, st); err != nil {
		return err
	}
	// 1) Interrupted seals.
	rows, err := db.QueryContext(ctx, `SELECT day, batch FROM cold_days WHERE retain_until IS NULL ORDER BY day, batch LIMIT 200`)
	if err != nil {
		return err
	}
	type db2 struct {
		day   string
		batch int
	}
	var unsealed []db2
	for rows.Next() {
		var x db2
		if err := rows.Scan(&x.day, &x.batch); err == nil {
			unsealed = append(unsealed, x)
		}
	}
	rows.Close()
	for _, x := range unsealed {
		if time.Now().After(deadline) {
			return nil
		}
		if err := s.sealDaily(ctx, st, cfg, x.day, x.batch); err != nil {
			return err
		}
	}
	// 2) Block files: lock information, extension, deletion.
	now := s.now().UTC()
	brows, err := db.QueryContext(ctx, `SELECT block_start, kind, days, merged_days, lock_until FROM cold_blocks
		WHERE rows > 0 AND purged_at IS NULL AND (lock_until IS NULL OR lock_until < $1 OR merged_days @> days)
		ORDER BY lock_until NULLS FIRST, block_start LIMIT $2`, now.Add(coldKeepAhead), coldMaintPerRun)
	if err != nil {
		return err
	}
	type blk struct {
		block        time.Time
		kind         string
		days, merged []string
		lock         sql.NullTime
	}
	var list []blk
	for brows.Next() {
		var b blk
		var days, merged pq.StringArray
		if err := brows.Scan(&b.block, &b.kind, &days, &merged, &b.lock); err == nil {
			b.block, b.days, b.merged = b.block.UTC(), days, merged
			list = append(list, b)
		}
	}
	brows.Close()
	for _, b := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return nil
		}
		keys := []string{coldtier.ManifestKey(b.block, b.kind)}
		for _, d := range b.days {
			keys = append(keys, coldtier.DataKey(d, b.block, b.kind))
		}
		lock := b.lock.Time
		if !b.lock.Valid {
			// The lock end is unknown (blocks of earlier versions): it is read from the files, the earliest end is taken.
			lock = time.Time{}
			for _, k := range keys {
				_, u, err := st.Retention(ctx, k)
				if err != nil {
					return fmt.Errorf("%s kilit bilgisi okunamadı: %w", k, err)
				}
				if lock.IsZero() || u.Before(lock) {
					lock = u
				}
			}
			if _, err := db.ExecContext(ctx, `UPDATE cold_blocks SET lock_until = $3 WHERE block_start = $1 AND kind = $2`, b.block, b.kind, lock); err != nil {
				return err
			}
		}
		merged := subset(b.days, b.merged)
		if !merged {
			if lock.Before(now.Add(coldKeepAhead)) {
				until, newLock := now.Add(cfg.BlockLock()), time.Time{}
				for _, k := range keys {
					u, err := st.ExtendRetention(ctx, k, until)
					if err != nil {
						return fmt.Errorf("%s kilidi uzatılamadı: %w", k, err)
					}
					if newLock.IsZero() || u.Before(newLock) {
						newLock = u
					}
				}
				if _, err := db.ExecContext(ctx, `UPDATE cold_blocks SET lock_until = $3 WHERE block_start = $1 AND kind = $2`, b.block, b.kind, newLock); err != nil {
					return err
				}
			}
			continue
		}
		if !lock.Before(now) {
			continue // the short lock has not expired
		}
		var unsealedDays int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM cold_days WHERE day = ANY($1) AND retain_until IS NULL`, pq.Array(b.days)).Scan(&unsealedDays); err != nil {
			return err
		}
		if unsealedDays > 0 {
			continue // a block file is not deleted until the daily file's long lock is set
		}
		for _, k := range keys {
			if _, err := st.RemoveExpired(ctx, k); err != nil {
				// If the store still says locked, the lock end is refreshed; it is retried in the next round.
				if _, u, rerr := st.Retention(ctx, k); rerr == nil && u.After(now) {
					_, _ = db.ExecContext(ctx, `UPDATE cold_blocks SET lock_until = $3 WHERE block_start = $1 AND kind = $2`, b.block, b.kind, u)
					break
				}
				return fmt.Errorf("%s silinemedi: %w", k, err)
			}
		}
		if _, err := db.ExecContext(ctx, `UPDATE cold_blocks SET purged_at = $3 WHERE block_start = $1 AND kind = $2 AND lock_until < $3`, b.block, b.kind, now); err != nil {
			return err
		}
	}
	return nil
}

// subset: every element of a is in b.
func subset(a, b []string) bool {
	m := map[string]bool{}
	for _, x := range b {
		m[x] = true
	}
	for _, x := range a {
		if !m[x] {
			return false
		}
	}
	return true
}

// ---- read source ----

// coldDayFiles are the locked files to read for the event days [fromDay, toDay]: the recorded daily files and the block files not yet merged
// (by their explicit names; a write with no record is never read). The returned patterns are for s3().
// If allowed is not nil only these days are read from the daily files (report pruning, coldtier_prune.go); unmerged block files are always
// read (there are no per-day row counts, pruning is not safe for them).
func (s *ColdTierService) coldDayFiles(ctx context.Context, fromDay, toDay string, allowed map[string]bool) ([]string, error) {
	out, _, _, err := s.coldDayFilesEx(ctx, fromDay, toDay, allowed, nil)
	return out, err
}

// coldDayFilesEx is the extended coldDayFiles: the daily files of the days in exclude are not read (proven days read from the table); it also returns the number of
// daily file days read and the days that have unmerged block files.
func (s *ColdTierService) coldDayFilesEx(ctx context.Context, fromDay, toDay string, allowed, exclude map[string]bool) ([]string, int, map[string]bool, error) {
	out, nDays, err := s.coldDailyBatchFilesEx(ctx, fromDay, toDay, allowed, exclude)
	if err != nil {
		return nil, 0, nil, err
	}
	blockDays := map[string]bool{}
	db := s.db()
	brows, err := db.QueryContext(ctx, `SELECT block_start, kind, d FROM (SELECT block_start, kind, unnest(days) AS d, merged_days FROM cold_blocks
		WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)) x WHERE NOT (d = ANY(merged_days)) AND d >= $1 AND d <= $2 ORDER BY d, block_start, kind`, fromDay, toDay)
	if err != nil {
		return nil, 0, nil, err
	}
	defer brows.Close()
	var rels []string
	for brows.Next() {
		var src coldtier.DailySource
		var d string
		if err := brows.Scan(&src.Block, &src.Kind, &d); err != nil {
			return nil, 0, nil, err
		}
		blockDays[strings.TrimSpace(d)] = true
		rels = append(rels, blockRel(d, src))
	}
	if err := brows.Err(); err != nil {
		return nil, 0, nil, err
	}
	sort.Strings(rels)
	if len(rels) > 0 {
		out = append(out, coldtier.BraceKeys(coldtier.DataPrefix, rels, ".parquet"))
	}
	return out, nDays, blockDays, nil
}

// coldDailyBatchFiles are the recorded daily files of the event days [fromDay, toDay] (patterns grouped by sequence number).
func (s *ColdTierService) coldDailyBatchFiles(ctx context.Context, fromDay, toDay string, allowed map[string]bool) ([]string, error) {
	out, _, err := s.coldDailyBatchFilesEx(ctx, fromDay, toDay, allowed, nil)
	return out, err
}

// coldDailyBatchFilesEx: the days in exclude are skipped; the second value: the number of distinct days read.
func (s *ColdTierService) coldDailyBatchFilesEx(ctx context.Context, fromDay, toDay string, allowed, exclude map[string]bool) ([]string, int, error) {
	db := s.db()
	var out []string
	seen := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT batch, array_agg(day ORDER BY day) FROM cold_days WHERE day >= $1 AND day <= $2 GROUP BY batch ORDER BY batch`, fromDay, toDay)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var batch int
		var days pq.StringArray
		if err := rows.Scan(&batch, &days); err != nil {
			rows.Close()
			return nil, 0, err
		}
		rel := make([]string, 0, len(days))
		for _, d := range days {
			if d = strings.TrimSpace(d); (allowed == nil || allowed[d]) && !exclude[d] {
				seen[d] = true
				rel = append(rel, "d="+d)
			}
		}
		if len(rel) > 0 {
			out = append(out, coldtier.BraceKeys(coldtier.DailyPrefix, rel, fmt.Sprintf("/day-%d.parquet", batch)))
		}
	}
	rows.Close()
	return out, len(seen), rows.Err()
}

// coldUnionSource is the combined read of the patterns (SELECT * ... UNION ALL ...); empty if there are no patterns.
func coldUnionSource(st *coldtier.Store, patterns []string, cols []coldCol) string {
	return coldUnionSourceRange(st, patterns, cols, time.Time{}, time.Time{})
}

// coldUnionSourceRange adds a received_at range filter to each part of coldUnionSource ([from, to); zero time: no filter). In a block-scoped comparison the locked side
// carries only the pairs in the block's range: ALL rows of a large sealed day are not loaded into the set (skipped with Parquet row group statistics).
func coldUnionSourceRange(st *coldtier.Store, patterns []string, cols []coldCol, from, to time.Time) string {
	if len(patterns) == 0 {
		return ""
	}
	filter := ""
	if !from.IsZero() && !to.IsZero() {
		filter = fmt.Sprintf("\nWHERE received_at >= fromUnixTimestamp64Milli(%d) AND received_at < fromUnixTimestamp64Milli(%d)", from.UTC().UnixMilli(), to.UTC().UnixMilli())
	}
	parts := make([]string, len(patterns))
	for i, p := range patterns {
		parts[i] = "SELECT * FROM " + s3FuncFor(st, p, coldStructure(cols)) + filter
	}
	// Each part on its own line: the file patterns contain "{a,b}" and if clickhouse-go sees "{...:...}" in the query text (on a single line) it takes it for a named
	// query parameter and rejects the "?" positional arguments ("unsupported query parameter type"). When the parts were on the same line one
	// part's "{", the next one's "http:" and "}" formed this pattern.
	return "(\n" + strings.Join(parts, "\nUNION ALL\n") + "\n)"
}

// ---- hot tier boundary ----

// NoteHotDrop is called when a month partition is dropped from the activity table: events older than that month are now read only from cold. If a late row
// later arrives for that month (restore of an old archive) the partition is recreated; the boundary does not go back, late rows are read from the locked store.
func (s *ColdTierService) NoteHotDrop(ctx context.Context, month string) {
	t, err := time.Parse("200601", month)
	if err != nil || s.db() == nil {
		return
	}
	s.invalidateHotMeta()
	next := t.AddDate(0, 1, 0).Format("200601")
	b, _ := json.Marshal(next)
	_, _ = s.db().ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = CASE WHEN system_settings.value #>> '{}' < EXCLUDED.value #>> '{}' THEN EXCLUDED.value ELSE system_settings.value END, updated_at = NOW()`,
		settingColdFloor, string(b))
}

// hotFloorMonth is the first month of the hot tier (YYYYMM): the larger of the oldest month in ClickHouse and the day after the last dropped month. If empty the table is empty.
func (s *ColdTierService) hotFloorMonth(ctx context.Context) (string, error) {
	return s.hotFloorMonthWith(ctx, s.oldestHotMonth)
}

// hotFloorMonthWith: the oldest-month reader is supplied (the request path uses the cached one, background jobs the uncached one).
func (s *ColdTierService) hotFloorMonthWith(ctx context.Context, oldest func(context.Context) (string, error)) (string, error) {
	m, err := oldest(ctx)
	if err != nil {
		return "", err
	}
	var raw []byte
	if db := s.db(); db != nil && db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdFloor).Scan(&raw) == nil {
		var floor string
		if json.Unmarshal(raw, &floor) == nil && floor > m && m != "" {
			return floor, nil
		}
	}
	return m, nil
}

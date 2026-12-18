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
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/humantime"
)

// Late-appearing rows (2.0.138).
//
// After a block has closed and been transferred, new rows can appear in ClickHouse within that block's received_at range: received_at is the moment the write statement
// started, while the parts become visible later, either while the statement runs (a restore's 65 s single INSERT) or by replication from another node (lab 2026-12-02: 500+ DownloadPart
// between 14:08 and 14:24). In the lab the 14:00 block was transferred at 14:12:32 with 2,228,582 rows; the range's real rows were 6,452,428 and
// the day 2026-09-07 was sealed with 2.23 M rows (the day was 6.46 M).
//
// PRINCIPLES (docs/IMMUTABLE_ARCHIVE.md "Late-appearing rows"):
//  1. Prevention: a block that reaches the start of an ongoing INSERT (on all nodes) or of parts delayed in the replication queue is not transferred.
//  2. The audit product's archive does not silently take in the "extra" rows. Automatic completion is done ONLY within a limited delay window (coldLateWindow: after the block's
//     transfer) and before the day is sealed; every completion leaves a PERSISTENT record (cold_late_completions + an object in the locked store).
//     Every difference outside the window (a sealed day, old violations) stays an OPEN violation until an administrator's explicit approval ("Complete the archive with N rows").
//  3. The locked copy is not touched: the missing rows are written to separate, their own locked files of type "late"; the daily merge adds them to that day as additional daily files.
//  4. The comparison is by the (log_id, received_at) pair, sliced and memory-limited (coldtier_compare.go). The same row is never written twice: the locked source is
//     all the daily files and the undeleted block files; purged block files are never consulted.
//  5. A completion/comparison error does NOT STOP the sealing of other days; the error is written to the record and is visible in the status/alarm with its reason.

// Limits (tests reduce them).
var (
	coldLateSliceRows int64 = 400_000   // the most rows per late-row file: the memory of a single query stays bounded
	coldMergeMaxRows  int64 = 2_500_000 // the most source rows to be merged into a single daily file (a 6.4 M day is split into several files)
)

const (
	// coldLateWindow: the period after a block's transfer during which late rows can be completed AUTOMATICALLY. Choice: a margin above the replication queue's delayed-part
	// limit (coldPendingMaxAge 2 h + coldReplInsertSlack 15 min = worst case 2 h 15 min). Rows that appear after this are an open violation.
	coldLateWindow       = 3 * time.Hour
	coldLateMaxSlices    = 200              // the most late-row files in one block in one round (80 M rows); the rest in the next round
	coldLateBlocksPerRun = 3                // the most blocks to complete in one round
	coldHealRetry        = 10 * time.Minute // the retry interval of a failed/non-progressing completion (applied before LIMIT in SQL)
	coldPendingMaxAge    = 2 * time.Hour    // a write/delayed part older than this counts as stuck, the boundary does not hold
	coldLongInsert       = 30 * time.Second // a write longer than this counts as "long" (the summary round is protected separately with a 20 s margin)
	coldReplLagAfter     = 90 * time.Second
	coldReplInsertSlack  = 15 * time.Minute // the time a delayed part's write may have lasted (received_at is older than the part's creation)
	coldSlotStale        = 30 * time.Minute // a late-file slot that has stayed "writing" this long is left from a dead round
)

// Record modes (cold_late_completions.mode).
const (
	lateModeAuto         = "auto"
	lateModeAcknowledged = "acknowledged"
	lateModeEarlier      = "earlier_build"
)

// coldLateSettings are the extra query settings when writing late-row files (CPU/memory limited: a background job).
func coldLateSettings(late bool) string {
	if late {
		return ", max_threads = 2, " + coldParquetLoose
	}
	return ""
}

var dayRE = regexp.MustCompile(`^\d{8}$`)

// lateTestHook: error/crash injection for tests (nil in production). Stages: slot-reserved, before-insert, after-file, after-manifest, before-commit, preseal:<day>, heal:<type>-<block>, void:<key>, quarantine-file, quarantine-manifest, quarantine-lock.
var lateTestHook func(stage string) error

func lateHook(stage string) error {
	if lateTestHook != nil {
		return lateTestHook(stage)
	}
	return nil
}

// ---- kilitli kaynak ----

// lateScope is the scope of a completion job: the original block (+ optionally an event day).
type lateScope struct {
	Kind  string    // blk | fin (the original block's type)
	Block time.Time // the start of the original block
	Day   string    // if not empty only this event day (UTC, YYYYMMDD)
}

// lockedSourceFor is the locked copy of an original block's rows: the daily files of those event days + the block's undeleted family files (original + late-row).
// Purged block files are not consulted: their rows are in the daily files; the event days of a purged family member are also added to the days sought in daily files
// (so that a purged late file does not look like "extra" rows). The source is filtered to the block's received_at range (coldUnionSourceRange): the locked side's set carries only the pairs
// in this range, not the whole of a large sealed day. "" if there are no files at all.
func (s *ColdTierService) lockedSourceFor(ctx context.Context, st *coldtier.Store, sc lateScope, days []string, cols []coldCol) (string, error) {
	return s.lockedSourceWith(ctx, st, sc, days, cols, nil)
}

// lockedSourceWith is lockedSourceFor; extraRels: to add the newly written late files (blockRel) that are not yet recorded to the source (to compute the remaining set after the write, L1).
func (s *ColdTierService) lockedSourceWith(ctx context.Context, st *coldtier.Store, sc lateScope, days []string, cols []coldCol, extraRels []string) (string, error) {
	rows, err := s.db().QueryContext(ctx, `SELECT block_start, kind, days, purged_at IS NOT NULL FROM cold_blocks WHERE kind IN ($1, $2) AND block_start >= $3 AND block_start < $4
		AND rows > 0 ORDER BY block_start, kind`, sc.Kind, coldtier.LateKind(sc.Kind), sc.Block, sc.Block.Add(coldtier.BlockDur))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	// The family files (original + hundreds of late slices) are gathered in a SINGLE s3() pattern: the query size grows not with the slice count but with the file name length.
	rels := append([]string{}, extraRels...)
	dayList := append([]string{}, days...)
	for rows.Next() {
		var bs time.Time
		var kind string
		var ds pq.StringArray
		var purged bool
		if err := rows.Scan(&bs, &kind, &ds, &purged); err != nil {
			return "", err
		}
		for _, d := range ds {
			if purged {
				dayList = append(dayList, d)
			} else {
				rels = append(rels, blockRel(d, coldtier.DailySource{Block: bs.UTC(), Kind: kind}))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	rows.Close()
	var patterns []string
	if len(dayList) > 0 {
		dayList = unionDays(dayList, nil)
		dp, err := s.coldDailyBatchFiles(ctx, dayList[0], dayList[len(dayList)-1], dayAllowSet(dayList))
		if err != nil {
			return "", err
		}
		patterns = append(patterns, dp...)
	}
	if len(rels) > 0 {
		sort.Strings(rels)
		patterns = append(patterns, coldtier.BraceKeys(coldtier.DataPrefix, rels, ".parquet"))
	}
	return coldUnionSourceRange(st, patterns, cols, sc.Block, sc.Block.Add(coldtier.BlockDur)), nil
}

// familyRows is the recorded total rows of an original block's family (original + late-row files): the upper bound of the number of pairs the block's locked side will hold in memory.
func (s *ColdTierService) familyRows(ctx context.Context, sc lateScope) uint64 {
	var n sql.NullInt64
	if err := s.db().QueryRowContext(ctx, `SELECT coalesce(sum(rows), 0) FROM cold_blocks WHERE kind IN ($1, $2) AND block_start >= $3 AND block_start < $4`,
		sc.Kind, coldtier.LateKind(sc.Kind), sc.Block, sc.Block.Add(coldtier.BlockDur)).Scan(&n); err != nil || n.Int64 < 0 {
		return 0
	}
	return uint64(n.Int64)
}

func dayAllowSet(days []string) map[string]bool {
	m := make(map[string]bool, len(days))
	for _, d := range days {
		m[d] = true
	}
	return m
}

// ---- write: late-row file ----

var errSlotLost = errors.New("late-file slot is no longer reserved by this run")

// alive verifies that the running process still holds the cluster lock (if no lock or nil in a test: passes).
func (e *coldExporter) alive(ctx context.Context) error {
	if e.lock == nil {
		return nil
	}
	return e.lock.Alive(ctx)
}

// wrapL puts a bilingual prefix before an error and preserves the wrapped error (errors.Is/As work); if the inner error is bilingual each language joins with its own text.
func wrapL(trPrefix, enPrefix string, err error) error {
	inner := locOfErr(err)
	return &locErr{tr: trPrefix + inner.TR, en: enPrefix + inner.EN, cause: err}
}

// lostLock: does the error come from the running process losing the cluster lock (or the slot passing to someone else)? If so the error is not that day's/block's: it is not written to the record, no backoff
// starts; the round ends and the new owner continues the work immediately.
func (e *coldExporter) lostLock(ctx context.Context, err error) bool {
	return errors.Is(err, errSlotLost) || e.alive(ctx) != nil
}

// reserveLateSlot reserves a new file number (ms) for (original block, late type). Slots that were left "writing" earlier are abandoned and (if the manifest was written)
// invalidated with an empty record: so that when an interrupted write is retried the old manifest is not recorded a second time in a catalog setup. If the invalidation fails
// the slot stays void_pending and is retried in later rounds (retryVoids).
func (e *coldExporter) reserveLateSlot(ctx context.Context, base time.Time, lateKind string) (int, error) {
	db := e.s.db()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(ctx, `UPDATE cold_late_slots SET state = 'abandoned', void_pending = TRUE WHERE base_start = $1 AND late_kind = $2 AND state = 'writing' RETURNING off_ms`, base, lateKind)
	if err != nil {
		return 0, err
	}
	var abandoned []int
	for rows.Next() {
		var off int
		if err := rows.Scan(&off); err != nil {
			rows.Close()
			return 0, err
		}
		abandoned = append(abandoned, off)
	}
	rows.Close()
	var maxSlot, maxBlock int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(off_ms), 0) FROM cold_late_slots WHERE base_start = $1 AND late_kind = $2`, base, lateKind).Scan(&maxSlot); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(round(extract(epoch FROM (block_start - $1)) * 1000))::bigint, 0) FROM cold_blocks WHERE kind = $2 AND block_start >= $1 AND block_start < $3`,
		base, lateKind, base.Add(coldtier.BlockDur)).Scan(&maxBlock); err != nil {
		return 0, err
	}
	off := maxSlot
	if maxBlock > off {
		off = maxBlock
	}
	off++
	if off >= int64(coldtier.BlockDur/time.Millisecond) {
		return 0, fmt.Errorf("too many late-row files for block %s", base.Format(time.RFC3339))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_late_slots (base_start, late_kind, off_ms, reserved_by, state) VALUES ($1, $2, $3, $4, 'writing')`, base, lateKind, off, e.node); err != nil {
		return 0, fmt.Errorf("late-file slot could not be reserved (another runner?): %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, a := range abandoned {
		e.voidSlot(ctx, base, lateKind, a)
	}
	return int(off), nil
}

// voidSlot invalidates the abandoned slot's manifest. void_pending is cleared ONLY if the slot is older than coldSlotStale (third review F9): an old runner may write its manifest AFTER the slot check
// but BEFORE/RIGHT AFTER this invalidation; as long as the slot continues to be tracked (retryVoids) that manifest is also covered with an empty record every round.
func (e *coldExporter) voidSlot(ctx context.Context, base time.Time, lateKind string, off int) {
	if err := e.voidLateManifest(ctx, base.Add(time.Duration(off)*time.Millisecond), lateKind); err != nil {
		log.Printf("[coldtier] could not invalidate the abandoned late row manifest (will retry in the next round): %v", err)
		return
	}
	_, _ = e.s.db().ExecContext(ctx, `UPDATE cold_late_slots SET void_pending = FALSE WHERE base_start = $1 AND late_kind = $2 AND off_ms = $3 AND reserved_at < NOW() - make_interval(secs => $4)`,
		base, lateKind, off, coldSlotStale.Seconds())
}

// voidLateManifest: if the abandoned slot's manifest exists in the store it is invalidated with a record with no rows (the locked object is not deleted; the latest version becomes empty). It returns an error: the caller retries.
func (e *coldExporter) voidLateManifest(ctx context.Context, block time.Time, lateKind string) error {
	mk := coldtier.ManifestKey(block, lateKind)
	if err := lateHook("void:" + mk); err != nil {
		return err
	}
	ok, err := e.st.Exists(ctx, mk)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	// If it is already covered with an empty record it is not rewritten (so that it does not produce a new version every round while the slot is tracked).
	var cur coldtier.Manifest
	if found, err := e.st.GetJSON(ctx, mk, &cur); err == nil && found && cur.Rows == 0 && cur.Digest == "abandoned" {
		return nil
	}
	m := coldtier.Manifest{Version: 1, Kind: lateKind, BlockStart: block.UTC(), BlockEnd: block.Add(coldtier.BlockDur).UTC(), Rows: 0, Days: []string{}, Columns: []string{},
		Digest: "abandoned", ExportedAt: e.s.now().UTC(), Node: e.node, Product: runningVersion()}
	return e.st.PutJSON(ctx, mk, m)
}

// retryVoids retries abandoned slots whose manifest could not yet be invalidated.
func (e *coldExporter) retryVoids(ctx context.Context) {
	rows, err := e.s.db().QueryContext(ctx, `SELECT base_start, late_kind, off_ms FROM cold_late_slots WHERE state = 'abandoned' AND void_pending ORDER BY reserved_at LIMIT 50`)
	if err != nil {
		log.Printf("[coldtier] could not read the pending late row manifest invalidations: %v", err)
		return
	}
	type slot struct {
		base time.Time
		kind string
		off  int
	}
	var list []slot
	for rows.Next() {
		var x slot
		if rows.Scan(&x.base, &x.kind, &x.off) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		e.voidSlot(ctx, x.base.UTC(), x.kind, x.off)
	}
}

// reapLateSlots abandons slots that have stayed "writing" for a long time (from a dead round) and invalidates their manifests; retries those that could not be invalidated.
func (e *coldExporter) reapLateSlots(ctx context.Context) error {
	rows, err := e.s.db().QueryContext(ctx, `UPDATE cold_late_slots SET state = 'abandoned', void_pending = TRUE WHERE state = 'writing' AND reserved_at < NOW() - make_interval(secs => $1) RETURNING base_start, late_kind, off_ms`, coldSlotStale.Seconds())
	if err != nil {
		return err
	}
	type slot struct {
		base time.Time
		kind string
		off  int
	}
	var list []slot
	for rows.Next() {
		var x slot
		if err := rows.Scan(&x.base, &x.kind, &x.off); err != nil {
			rows.Close()
			return err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	e.retryVoids(ctx)
	return nil
}

// lateSlice is the result of a written late-row file.
type lateSlice struct {
	Block time.Time // the late file's block_start
	Kind  string    // late | latef
	Rows  int64
	Days  []string
	ID    int64       // persistent record (cold_late_completions.id)
	Tuple tupleDigest // the digest of the (log_id, received_at) pairs in the file
}

// sliceBuild is the condition of the rows to be written to a late-row file. If Cond is empty there are no rows to write.
type sliceBuild struct {
	Cond  string
	Args  []any
	Limit int64 // 0: unlimited
	// ExpectAll: in approval mode the approved digest of the block's remaining (unlocked) set. If the file covers ALL the remainder (row counts equal) its digest must be the SAME as this; if different the job is rejected
	// before the manifest and record are written (row swap between the write and the check: third review F8). nil: not checked.
	ExpectAll *tupleDigest
	// Remainder: the digest of this scope's remaining (unlocked) set with the written file added to the source (extraRels: the blockRel paths of the new file). When given together with ExpectAll, for EVERY slice,
	// before the manifest is written, the remaining set must be exactly the same as ExpectAll minus the file's digest (fourth review L1: even if the file covers only part of the remainder).
	Remainder func(ctx context.Context, extraRels []string) (setStats, error)
}

// sliceSource is called AFTER the slot is reserved: the locked source is rebuilt at this moment (slices locked by another runner are seen; no double write).
type sliceSource func(ctx context.Context) (sliceBuild, error)

// writeOpts are the record fields of writing a late-row file.
type writeOpts struct {
	Mode  string
	AckID int64
	Actor string
	Note  string
}

// writeLateSlice writes the rows matching build's condition to a new late-row file. The order (if cut short every step is safely retried):
//  1. reserve a slot (PostgreSQL) 2. REBUILD the condition 3. write the Parquet 4. read the file back: days/row count/digest are taken from the FILE (a row arriving between counting and writing is not an inconsistency)
//  5. manifest 6. in a single transaction: block record + slot "committed" + persistent record. If there are no rows nothing is recorded (the slot is abandoned).
//
// Fencing: the cluster lock is verified at every step; the slot is also a second gate (when another runner reserves a slot this slot is abandoned, the record transaction here is rejected).
func (e *coldExporter) writeLateSlice(ctx context.Context, sc lateScope, build sliceSource, wo writeOpts) (*lateSlice, error) {
	if err := e.alive(ctx); err != nil {
		return nil, err
	}
	lateKind := coldtier.LateKind(sc.Kind)
	off, err := e.reserveLateSlot(ctx, sc.Block, lateKind)
	if err != nil {
		return nil, err
	}
	lateBlock := sc.Block.Add(time.Duration(off) * time.Millisecond)
	if err := lateHook("slot-reserved"); err != nil {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, err
	}
	sb, err := build(ctx)
	if err != nil {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, err
	}
	if sb.Cond == "" {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, nil
	}
	limit := ""
	if sb.Limit > 0 {
		limit = fmt.Sprintf(" LIMIT %d", sb.Limit)
	}
	if err := lateHook("before-insert"); err != nil { // test seam: the gap between the check (build) and the write
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, err
	}
	conn := e.s.a.GM.Repo.Conn
	ins := fmt.Sprintf("INSERT INTO FUNCTION %s PARTITION BY toString(toYYYYMMDD(sql_timestamp, 'UTC')) SELECT %s FROM %s WHERE %s%s SETTINGS s3_truncate_on_insert = 1, output_format_parquet_compression_method = 'zstd', output_format_parquet_row_group_size = 100000"+coldLateSettings(true),
		e.s3Func(coldtier.DataKeyPattern(lateBlock, lateKind), ""), coldExportSelect(e.cols), coldActivityTbl, sb.Cond, limit)
	// Objects are overwritten (s3_truncate_on_insert) and the key is specific to this attempt: retrying with less memory at the memory limit is safe.
	if err := conn.Exec(chmem.Idempotent(coldCompareCtx(ctx)), ins, sb.Args...); err != nil {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, wrapL("geç satır dosyası yazılamadı: ", "late row file could not be written: ", err)
	}
	// Read the file back: the real days, the row count and the (log_id, received_at) digest.
	days, n, err := e.lateFileDays(ctx, lateKind, lateBlock)
	if err != nil {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, wrapL("geç satır dosyası geri okunamadı: ", "late row file could not be read back: ", err)
	}
	if n == 0 {
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, nil
	}
	if err := lateHook("after-file"); err != nil {
		return nil, err
	}
	digest, fileRows, err := e.fileDigest(ctx, lateKind, lateBlock, days)
	if err != nil {
		return nil, wrapL("geç satır dosyasının özeti okunamadı: ", "late row file digest could not be read: ", err)
	}
	if fileRows != n {
		return nil, errL(fmt.Sprintf("geç satır dosyasında özete göre %s, güne göre %s satır var; eşit olmalıydı", nTR(int64(fileRows)), nTR(int64(n))), fmt.Sprintf("late row file has %s rows by digest and %s by day, expected them to match", nEN(int64(fileRows)), nEN(int64(n))))
	}
	tuple, err := e.lateFileTuple(ctx, lateKind, lateBlock)
	if err != nil {
		return nil, wrapL("geç satır dosyasının ikili özeti okunamadı: ", "late row file tuple digest could not be read: ", err)
	}
	if sb.ExpectAll != nil && sb.Remainder != nil {
		// Each slice: the remaining set with the written file added to the source must be the SAME as the approved set with the file's digest subtracted. Otherwise rows changed between the check and the insert
		// (e.g. approved {A,B,C}; B and C were deleted, X was added: the file {A,X} is 2 rows, does not cover the whole remainder but contains a row not in the approved set): the manifest and record are not written.
		extra := make([]string, 0, len(days))
		for _, d := range days {
			extra = append(extra, blockRel(d, coldtier.DailySource{Block: lateBlock, Kind: lateKind}))
		}
		rem, err := sb.Remainder(ctx, extra)
		if err != nil {
			e.abandonSlot(ctx, sc.Block, lateKind, off)
			return nil, wrapL("yazımdan sonra kalan küme hesaplanamadı: ", "the remainder after the write could not be computed: ", err)
		}
		if want := sb.ExpectAll.sub(tuple); rem.tupleDigest != want {
			e.abandonSlot(ctx, sc.Block, lateKind, off)
			return nil, errLf("yazımdan sonra kalan küme onaylanan kümeden dosya çıkarılmış hâliyle aynı değil (kalan %s, beklenen %s; dosya %s): yazım sırasında satırlar değişti, hiçbir şey kaydedilmedi",
				"the remainder after the write is not the approved set minus the file (remainder %s, expected %s; file %s): rows changed while writing, nothing was recorded", rem.String(), want.String(), tuple.String())
		}
	} else if sb.ExpectAll != nil && uint64(n) == sb.ExpectAll.N && tuple != *sb.ExpectAll {
		// The file covers the whole remainder but its content is not the same as the approved set: the manifest and record are not written (the file is left orphaned; no record points to it).
		e.abandonSlot(ctx, sc.Block, lateKind, off)
		return nil, errLf("yazılan dosyanın özeti onaylanan kümeyle aynı değil (dosya %s, onaylanan %s): yazım sırasında satırlar değişti, hiçbir şey kaydedilmedi",
			"the written file's digest is not the approved set (file %s, approved %s): rows changed while writing, nothing was recorded", tuple.String(), sb.ExpectAll.String())
	}
	if err := e.alive(ctx); err != nil {
		return nil, err
	}
	if err := e.slotStillMine(ctx, sc.Block, lateKind, off); err != nil {
		return nil, err
	}
	colNames := make([]string, len(e.cols))
	for i, c := range e.cols {
		colNames[i] = c.Name + ":" + c.Type
	}
	m := coldtier.Manifest{Version: 1, Kind: lateKind, BlockStart: lateBlock.UTC(), BlockEnd: lateBlock.Add(coldtier.BlockDur).UTC(), Rows: n, Days: days, Columns: colNames,
		Digest: digest, ExportedAt: e.s.now().UTC(), Node: e.node, Product: runningVersion()}
	mk := coldtier.ManifestKey(lateBlock, lateKind)
	if err := e.st.PutJSON(ctx, mk, m); err != nil {
		return nil, wrapL("manifest yazılamadı: ", "manifest could not be written: ", err)
	}
	if err := lateHook("after-manifest"); err != nil {
		return nil, err
	}
	colsJSON, _ := json.Marshal(e.cols)
	lb, _ := json.Marshal([]map[string]any{{"block_start": lateBlock.UTC(), "kind": lateKind, "rows": n}})
	by := wo.Actor
	if by == "" {
		by = "system"
	}
	var ack any
	if wo.AckID > 0 {
		ack = wo.AckID
	}
	if err := lateHook("before-commit"); err != nil {
		return nil, err
	}
	if err := e.alive(ctx); err != nil {
		return nil, err
	}
	tx, err := e.s.db().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx, `UPDATE cold_late_slots SET state = 'committed' WHERE base_start = $1 AND late_kind = $2 AND off_ms = $3 AND state = 'writing'`, sc.Block, lateKind, off)
	if err != nil {
		return nil, err
	}
	if k, _ := res.RowsAffected(); k != 1 {
		return nil, errSlotLost
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, digest, columns, manifest_key, exported_at, exported_by, status)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, NOW(), $8, 'pending')`, lateBlock, lateKind, int64(n), pq.Array(days), digest, string(colsJSON), mk, e.node); err != nil {
		return nil, err
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO cold_late_completions (block_start, kind, days, mode, ack_id, rows, locked_at, locked_by, late_blocks, note, tuple_digest)
		VALUES ($1, $2, $3, $4, $5, $6, NOW(), $7, $8::jsonb, $9, $10) RETURNING id`, sc.Block, sc.Kind, pq.Array(days), wo.Mode, ack, int64(n), by, string(lb), wo.Note, tuple.String()).Scan(&id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &lateSlice{Block: lateBlock, Kind: lateKind, Rows: int64(n), Days: days, ID: id, Tuple: tuple}, nil
}

func (e *coldExporter) abandonSlot(ctx context.Context, base time.Time, lateKind string, off int) {
	_, _ = e.s.db().ExecContext(ctx, `UPDATE cold_late_slots SET state = 'abandoned' WHERE base_start = $1 AND late_kind = $2 AND off_ms = $3 AND state = 'writing'`, base, lateKind, off)
}

// slotStillMine: verifies right before the manifest is written that the slot still belongs to this work ("writing") (if another runner abandoned it nothing is written).
func (e *coldExporter) slotStillMine(ctx context.Context, base time.Time, lateKind string, off int) error {
	var state string
	if err := e.s.db().QueryRowContext(ctx, `SELECT state FROM cold_late_slots WHERE base_start = $1 AND late_kind = $2 AND off_ms = $3`, base, lateKind, off).Scan(&state); err != nil {
		return err
	}
	if state != "writing" {
		return errSlotLost
	}
	return nil
}

// lateFileDays are the real event days and total row count of the written late files (d=*).
func (e *coldExporter) lateFileDays(ctx context.Context, lateKind string, lateBlock time.Time) ([]string, uint64, error) {
	glob := fmt.Sprintf("%sd=*/%s-%d.parquet", coldtier.DataPrefix, lateKind, lateBlock.UTC().UnixMilli())
	q := fmt.Sprintf("SELECT d, count() FROM (SELECT toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d FROM %s) GROUP BY d ORDER BY d", e.s3Func(glob, coldStructure(e.cols)))
	rows, err := e.s.a.GM.Repo.Conn.Query(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var days []string
	var total uint64
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			return nil, 0, err
		}
		days = append(days, d)
		total += n
	}
	return days, total, rows.Err()
}

// lateFileTuple is the digest of the (log_id, received_at) pairs of the written late file (to track how much of the approved set has been locked).
func (e *coldExporter) lateFileTuple(ctx context.Context, lateKind string, lateBlock time.Time) (tupleDigest, error) {
	glob := fmt.Sprintf("%sd=*/%s-%d.parquet", coldtier.DataPrefix, lateKind, lateBlock.UTC().UnixMilli())
	q := fmt.Sprintf("SELECT count(), sum(h), groupBitXor(h) FROM (SELECT %s AS h FROM %s)", coldTupleHashFor(e.cols), e.s3Func(glob, coldStructure(e.cols)))
	var d tupleDigest
	err := e.s.a.GM.Repo.Conn.QueryRow(ctx, q).Scan(&d.N, &d.Sum, &d.Xor)
	return d, err
}

// ---- tamamlama ----

// healResult is the result of a completion run.
type healResult struct {
	Written  int64    // rows written
	Slices   []int64  // persistent records created
	Complete bool     // all unlocked rows were processed in this run (without a timeout/slice limit)
	Skipped  string   // the reason it was not completed (outside the window, sealed day ...), empty: none
	Days     []string // event days processed
}

// healOpts are the mode and approval information of a completion run.
type healOpts struct {
	Mode     string
	AckID    int64
	Actor    string
	Note     string
	Budget   *int64       // approved but not yet locked rows (SHARED among the blocks of one run); nil: unlimited. If it would be exceeded nothing is written.
	Expect   *tupleDigest // in approval mode: the digest this block's unlocked set must carry before each slice (nil: not checked)
	Deadline time.Time
}

// blockScope is the hot-side condition and the event days of a completion/approval scope (healBlock, the approval digest and verification use the same scope).
func (e *coldExporter) blockScope(ctx context.Context, sc lateScope) (cond string, args []any, hotN uint64, hotDays []string, err error) {
	return e.s.blockScopeCond(ctx, e.st, sc)
}

// blockScopeCond is the hot-side condition of a block (and optionally an event day); rows in SEALED quarantine are not included in the condition (known, excluded rows: completion
// does not write them to the archive, verification does not count them as a violation). hotN and hotDays are also computed excluding quarantine.
func (s *ColdTierService) blockScopeCond(ctx context.Context, st *coldtier.Store, sc lateScope) (cond string, args []any, hotN uint64, hotDays []string, err error) {
	cond, args = coldBlockCond(sc.Kind, sc.Block)
	if sc.Day != "" {
		if !dayRE.MatchString(sc.Day) {
			return "", nil, 0, nil, errLf("geçersiz olay günü %q", "invalid event day %q", sc.Day)
		}
		cond += " AND toString(toYYYYMMDD(sql_timestamp, 'UTC')) = '" + sc.Day + "'"
	}
	if cond, err = s.condWithQuarantine(ctx, st, cond, quarantineFilter{From: sc.Block, To: sc.Block.Add(coldtier.BlockDur)}); err != nil {
		return "", nil, 0, nil, err
	}
	err = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count(), arraySort(groupUniqArray(toString(toYYYYMMDD(sql_timestamp, 'UTC')))) FROM `+coldActivityTbl+` WHERE `+cond, args...).Scan(&hotN, &hotDays)
	return cond, args, hotN, hotDays, err
}

// healBlock is the old signature of healBlockOpts (maxRows>0: the approved row count).
func (e *coldExporter) healBlock(ctx context.Context, sc lateScope, mode string, ackID int64, actor string, maxRows int64, deadline time.Time) (healResult, error) {
	o := healOpts{Mode: mode, AckID: ackID, Actor: actor, Deadline: deadline}
	if maxRows > 0 {
		b := maxRows
		o.Budget = &b
	}
	return e.healBlockOpts(ctx, sc, o)
}

// healBlockOpts writes the rows of a block that appeared after the transfer into "late" files and re-verifies the block.
// mode=auto: only within the window and for days not sealed. mode=acknowledged: administrator approval (no window/seal limit; sc.Day or the block scope; Budget: the approved row count,
// more than that is rejected BEFORE locking; Expect: the digest of the approved set, re-checked before each slice). A block that has no transfer record (rows stamped BEFORE the first transferred block)
// is completed only in approval mode.
func (e *coldExporter) healBlockOpts(ctx context.Context, sc lateScope, o healOpts) (healResult, error) {
	var res healResult
	s := e.s
	mode := o.Mode
	var orig coldBlockRow
	var days pq.StringArray
	var colsRaw []byte
	var exportedAt time.Time
	var purged bool
	haveOrig := true
	if err := s.db().QueryRowContext(ctx, `SELECT block_start, kind, rows, days, columns, exported_at, purged_at IS NOT NULL FROM cold_blocks WHERE block_start = $1 AND kind = $2`, sc.Block, sc.Kind).
		Scan(&orig.Block, &orig.Kind, &orig.Rows, &days, &colsRaw, &exportedAt, &purged); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return res, err
		}
		if mode != lateModeAcknowledged {
			res.Skipped = "the block has no export record"
			res.Complete = true
			return res, nil
		}
		haveOrig = false
		orig = coldBlockRow{Block: sc.Block, Kind: sc.Kind}
	}
	orig.Block, orig.Days = orig.Block.UTC(), []string(days)
	if json.Unmarshal(colsRaw, &orig.Cols) != nil || len(orig.Cols) == 0 {
		orig.Cols = e.cols
	}
	if haveOrig && mode == lateModeAuto && s.now().Sub(exportedAt) > coldLateWindow {
		res.Skipped = "outside the lateness window"
		res.Complete = true
		return res, nil
	}
	cond, args, hotN, hotDays, err := e.blockScope(ctx, sc)
	if err != nil {
		return res, err
	}
	if hotN == 0 {
		res.Complete = true
		return res, nil
	}
	// In auto mode the rows of sealed days are not touched (an open violation stays, it asks for administrator approval).
	useDays := hotDays
	if mode == lateModeAuto {
		sealed, err := s.sealedDays(ctx, hotDays)
		if err != nil {
			return res, err
		}
		useDays = useDays[:0:0]
		for _, d := range hotDays {
			if !sealed[d] {
				useDays = append(useDays, d)
			}
		}
		if len(useDays) == 0 {
			res.Skipped = "the event days are already sealed"
			res.Complete = true
			return res, nil
		}
		if len(useDays) < len(hotDays) {
			res.Skipped = "some event days are already sealed"
			cond += " AND toString(toYYYYMMDD(sql_timestamp, 'UTC')) IN ('" + strings.Join(useDays, "','") + "')"
		}
	}
	res.Days = useDays
	// Locked source: the daily files of these days + the block's undeleted family files, filtered to the block's received_at range. In auto mode only days not sealed (useDays):
	// the files of sealed days are never read in that mode. Rebuilt before each slice, after the slot is reserved.
	source := func(ctx context.Context) (string, error) { return s.lockedSourceFor(ctx, e.st, sc, useDays, orig.Cols) }
	src, err := source(ctx)
	if err != nil {
		return res, err
	}
	// The slice count is also derived from the size of the locked side (the block's family): for a block's 10-row day the locked side is millions of pairs (F6).
	ctx = withLockedRows(coldCompareCtx(ctx), s.familyRows(ctx, sc))
	count := hotN
	if len(useDays) < len(hotDays) {
		if count, err = s.hotCount(ctx, cond, args); err != nil {
			return res, err
		}
	}
	parts := slicesFor(ctx, count)
	res.Complete = true
	wo := writeOpts{Mode: mode, AckID: o.AckID, Actor: o.Actor, Note: o.Note}
	for p := uint64(0); p < parts && res.Complete; p++ {
		for {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			if err := e.alive(ctx); err != nil {
				return res, err
			}
			if len(res.Slices) >= coldLateMaxSlices || (len(res.Slices) > 0 && time.Now().After(o.Deadline)) {
				res.Complete = false
				break
			}
			var missing uint64
			if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE `+cond+coldUnlockedCond(src, parts, p)+coldCompareTail(src), args...).Scan(&missing); err != nil {
				return res, err
			}
			if missing == 0 {
				break
			}
			part := p
			build := func(ctx context.Context) (sliceBuild, error) {
				fresh, err := source(ctx)
				if err != nil {
					return sliceBuild{}, err
				}
				if o.Expect != nil {
					// Approved set: the block's unlocked set, once those locked since the approval are removed, must be the SAME as the approved digest (a row swap/insert is rejected).
					st, err := s.unlockedStats(ctx, cond, args, fresh)
					if err != nil {
						return sliceBuild{}, err
					}
					if st.tupleDigest != *o.Expect {
						return sliceBuild{}, errLf("kilitsiz satır kümesi onaylanan kümeyle aynı değil (şimdi %s, onaylanan %s): onaydan sonra satırlar değişti, hiçbir şey kilitlenmedi", "the unlocked row set is not the approved one (now %s, approved %s): rows changed after the confirmation, nothing was locked", st.String(), o.Expect.String())
					}
				}
				pc := cond + coldUnlockedCond(fresh, parts, part)
				var n uint64
				if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE `+pc+coldCompareTail(fresh), args...).Scan(&n); err != nil {
					return sliceBuild{}, err
				}
				if n == 0 {
					return sliceBuild{}, nil
				}
				limit := coldLateSliceRows
				if o.Budget != nil {
					if int64(n) > *o.Budget {
						return sliceBuild{}, errLf("%d kilitsiz satır var ama %d onaylandı: onaydan sonra veri değişti, hiçbir şey kilitlenmedi", "%d unlocked rows now, but %d were approved: the data changed after the confirmation, nothing was locked", n, *o.Budget)
					}
					if *o.Budget < limit {
						limit = *o.Budget
					}
				}
				sb := sliceBuild{Cond: pc, Args: args, Limit: limit}
				if o.Expect != nil {
					ex := *o.Expect
					sb.ExpectAll = &ex
					sb.Remainder = func(ctx context.Context, extra []string) (setStats, error) {
						src2, err := s.lockedSourceWith(ctx, e.st, sc, useDays, orig.Cols, extra)
						if err != nil {
							return setStats{}, err
						}
						return s.unlockedStats(ctx, cond, args, src2)
					}
				}
				return sb, nil
			}
			sl, err := e.writeLateSlice(ctx, sc, build, wo)
			if err != nil {
				return res, err
			}
			if sl == nil {
				break
			}
			res.Written += sl.Rows
			res.Slices = append(res.Slices, sl.ID)
			if o.Budget != nil {
				*o.Budget -= sl.Rows
			}
			if o.Expect != nil {
				*o.Expect = o.Expect.sub(sl.Tuple)
			}
			if src, err = source(ctx); err != nil {
				return res, err
			}
		}
	}
	if res.Written > 0 {
		sev := "warning"
		if mode == lateModeAcknowledged {
			sev = "high"
		}
		log.Printf("[coldtier] block %s %s: the %d rows that appeared after the transfer were written to their own locked files (%s; the original file is unchanged)", sc.Kind, sc.Block.Format(time.RFC3339), res.Written, mode)
		who := o.Actor
		if who == "" {
			who = "system"
		}
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_rows_locked", Actor: who, ActorRole: map[bool]string{true: "admin", false: "system"}[mode == lateModeAcknowledged],
			AuthMethod: map[bool]string{true: "session", false: "system"}[mode == lateModeAcknowledged], Severity: sev,
			TargetType: "cold_block", TargetID: sc.Kind + "-" + sc.Block.Format(time.RFC3339), Details: map[string]any{"rows": res.Written, "mode": mode, "days": res.Days, "ack_id": o.AckID}})
		e.sealLateRecords(ctx)
	}
	if !res.Complete {
		return res, nil // verification is at the end of the slices; the block stays violating meanwhile and continues in the next round
	}
	// Re-verify the block immediately (only if the original block is recorded and not deleted; the violation of a deleted block is tracked in the day check).
	if !haveOrig || purged {
		return res, nil
	}
	oldest, _ := s.hotFloorMonth(ctx)
	if oldest == "" {
		oldest = "999999"
	}
	status, detail, viol, verr := s.verifyBlock(ctx, e.st, orig, oldest)
	if verr != nil {
		return res, nil // verification in the next round; the written files are recorded
	}
	s.recordBlockVerdict(ctx, orig, status, detail, viol)
	return res, nil
}

// sealedDays: days that have a cold_days record (daily file written = sealed).
func (s *ColdTierService) sealedDays(ctx context.Context, days []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(days) == 0 {
		return out, nil
	}
	rows, err := s.db().QueryContext(ctx, `SELECT DISTINCT trim(day) FROM cold_days WHERE day = ANY($1)`, pq.Array(days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out[d] = true
	}
	return out, rows.Err()
}

// ---- round: automatic completion of candidate blocks ----

// healLateRows: completes the blocks within the window where verification found "only added" rows (no deleted/changed). An error stays with one block: the error is written to the record,
// other candidates and day seals continue; the attempt time is applied in SQL BEFORE LIMIT. The count of completed blocks and the first error return. A completion without error but not finished
// is not backed off (a large late set must finish in the 3-hour window).
func (e *coldExporter) healLateRows(ctx context.Context, deadline time.Time) (int, error) {
	if err := e.reapLateSlots(ctx); err != nil {
		log.Printf("[coldtier] could not clean up the abandoned late row slots: %v", err)
	}
	now := e.s.now()
	rows, err := e.s.db().QueryContext(ctx, `SELECT block_start, kind FROM cold_blocks WHERE kind IN ('blk', 'fin') AND purged_at IS NULL AND status = 'violation' AND violation IS NOT NULL
		AND coalesce((violation->>'missing')::bigint, 0) = 0 AND coalesce((violation->>'modified')::bigint, 0) = 0 AND coalesce((violation->>'extra')::bigint, 0) > 0
		AND exported_at >= $1 AND (heal_tried_at IS NULL OR heal_tried_at < $2) ORDER BY block_start LIMIT $3`, now.Add(-coldLateWindow), now.Add(-coldHealRetry), coldLateBlocksPerRun)
	if err != nil {
		return 0, err
	}
	type cand struct {
		block time.Time
		kind  string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.block, &c.kind); err != nil {
			rows.Close()
			return 0, err
		}
		c.block = c.block.UTC()
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	floor, haveFloor, _ := e.s.coldPendingFloor(ctx)
	done := 0
	var first error
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		if err := e.alive(ctx); err != nil {
			return done, err
		}
		if time.Now().After(deadline) {
			break
		}
		if haveFloor && !c.block.Add(coldtier.BlockDur).Before(floor) {
			continue // its rows may still be arriving: completed when the write ends
		}
		var res healResult
		err := lateHook("heal:" + c.kind + "-" + c.block.Format(time.RFC3339))
		if err == nil {
			res, err = e.healBlock(ctx, lateScope{Kind: c.kind, Block: c.block}, lateModeAuto, 0, "system", 0, deadline)
		}
		// If the lock was lost (pg_terminate_backend, failover) the error is not the block's: it is NOT WRITTEN to the record (no heal_error / heal_tried_at, no backoff starts), the round ends, the new owner
		// continues the work immediately. (Lab review 2.0.138: the record used to be written BEFORE this check; the killed session wrote a "driver: bad connection" error and a 10-minute backoff on the block.)
		if err != nil && e.lostLock(ctx, err) {
			return done, err
		}
		// A completion without error but not finished is not backed off: the attempt time is written only on error or when finished (but the violation continues).
		e.s.noteHeal(ctx, "cold_blocks", "block_start = $1 AND kind = $2", []any{c.block, c.kind}, err, err != nil || res.Complete)
		if err != nil {
			if first == nil {
				first = wrapL(fmt.Sprintf("%s bloğu %s tamamlanamadı: ", c.kind, humantime.DateTime(c.block.UTC(), "tr")+" UTC"), fmt.Sprintf("%s block %s could not be completed: ", c.kind, humantime.DateTime(c.block.UTC(), "en")+" UTC"), err)
			}
			continue
		}
		if res.Written > 0 {
			done++
		}
	}
	return done, first
}

// noteHeal writes the error (in two languages) of a completion/comparison attempt and - if tried - its time to the record (for backoff and status). A no-error attempt clears the old error.
func (s *ColdTierService) noteHeal(ctx context.Context, table, where string, args []any, err error, tried bool) {
	msg, msgEN := "", ""
	if err != nil {
		l := locOfErr(err)
		msg, msgEN = trunc(l.TR, 500), trunc(l.EN, 500)
		log.Printf("[coldtier] completion error (%s): %v", table, err)
	}
	n := len(args)
	q := fmt.Sprintf(`UPDATE %s SET heal_tried_at = CASE WHEN $%d THEN $%d ELSE heal_tried_at END, heal_error = $%d, heal_error_en = $%d WHERE %s`, table, n+1, n+2, n+3, n+4, where)
	if _, uerr := s.db().ExecContext(ctx, q, append(args, tried, s.now().UTC(), msg, msgEN)...); uerr != nil {
		log.Printf("[coldtier] could not write the completion record: %v", uerr)
	}
}

// ---- day comparison before sealing ----

// The day's wait reasons (shown in two languages in the status and the alarm).
var (
	lateReasonInsert     = L("bu güne satır ekleyebilecek bir yazım hâlâ sürüyor", "an insert is still running that can add rows to this day")
	lateReasonCompleting = L("geç satırlar tamamlanıyor", "late rows are being completed")
	lateReasonVerify     = L("geç satırlar tamamlandı; doğrulamaları bekleniyor", "late rows were completed; waiting for their verification")
	lateReasonFailed     = L("tamamlama başarısız", "completion failed")
	lateReasonCompare    = L("karşılaştırma başarısız", "comparison failed")
	lateReasonQuarantine = L("karar verildi; satırlar kilitli karantinaya yazılıyor (karantina kilitlenene dek karar geçerli değil)",
		"a decision was made; the rows are being written to the locked quarantine (the decision is not valid until the quarantine is locked)")
	lateReasonAck = L("pencere dışındaki geç satırlar yöneticinin onayını (ya da 'bu satırlar olmadan mühürle' kararını) bekliyor",
		"late rows outside the lateness window wait for an administrator's acknowledgement (or a 'seal without these rows' decision)")
)

// preSealCheck compares the day's hot rows with the locked files (by the pair key) before a day is sealed (merged) for the first time.
// If rows that are not in the locked files are found:
//   - if the block is within the window (day not sealed) the block's late rows are written to their own files and the day WAITS in this round (held=true);
//   - if it is outside the window the day also waits and is recorded as an open violation (it is not locked without administrator approval; the day is not sealed until approval, the block files'
//     lock is extended by the maintenance round, the data is protected). If the administrator made a "Seal without N rows" decision (if the unlocked set's digest is the SAME as the decision) the day is sealed
//     WITHOUT these rows; the violation stays in the persistent record (cold_late_exceptions).
//
// New blocks added to a day that already has a daily file (sealed earlier) do not wait: that day's difference appears in verification as an open violation.
// reason: why the day waited (shown in the status).
func (e *coldExporter) preSealCheck(ctx context.Context, day string, deadline time.Time) (held bool, reason Loc, err error) {
	s := e.s
	if !dayRE.MatchString(day) {
		return false, Loc{}, errLf("geçersiz olay günü %q", "invalid event day %q", day)
	}
	if _, err := time.ParseInLocation("20060102", day, time.UTC); err != nil {
		return false, Loc{}, err
	}
	if err := lateHook("preseal:" + day); err != nil {
		return false, Loc{}, err
	}
	if err := e.alive(ctx); err != nil {
		return false, Loc{}, err
	}
	sealed, err := s.sealedDays(ctx, []string{day})
	if err != nil {
		return false, Loc{}, err
	}
	if sealed[day] {
		return false, Loc{}, nil
	}
	files, err := s.coldDayFiles(ctx, day, day, nil)
	if err != nil {
		return false, Loc{}, err
	}
	if len(files) == 0 {
		return false, Loc{}, nil
	}
	src := coldUnionSource(e.st, files, e.cols)
	blkT, finT := s.exportedThrough(ctx)
	cond, args, err := s.dayScopeCond(ctx, day)
	if err != nil {
		return false, Loc{}, err
	}
	// Rows in sealed quarantine (administrator decision) are known, excluded rows: they cause neither a wait nor a violation, the day is sealed WITHOUT them; the rows stay in the locked quarantine.
	if cond, err = s.condWithQuarantine(ctx, e.st, cond, quarantineFilter{Day: day}); err != nil {
		return true, lateReasonCompare, err
	}
	groups, err := s.groupUnlocked(ctx, cond, args, src, fmt.Sprintf("concat(toString(toUnixTimestamp(toStartOfInterval(received_at, INTERVAL %d MINUTE, 'UTC'))), '|', toString(%s))", coldtier.BlockMinutes, coldLiveCond))
	if err != nil {
		return true, lateReasonCompare, err
	}
	if len(groups) == 0 {
		return false, Loc{}, nil
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	floor, haveFloor, _ := s.coldPendingFloor(ctx)
	healed := 0
	var firstErr error
	openRows := uint64(0)
	for _, k := range keys {
		var unix int64
		var live int
		if _, err := fmt.Sscanf(k, "%d|%d", &unix, &live); err != nil {
			return true, lateReasonCompare, err
		}
		b := time.Unix(unix, 0).UTC()
		kind := coldtier.KindBlock
		if live != 0 {
			kind = coldtier.KindFinal
		}
		if haveFloor && !b.Add(coldtier.BlockDur).Before(floor) {
			held, reason = true, lateReasonInsert
			continue // its rows may still be arriving: completed when the write ends, the day waits
		}
		var exportedAt time.Time
		qerr := s.db().QueryRowContext(ctx, `SELECT exported_at FROM cold_blocks WHERE block_start = $1 AND kind = $2`, b, kind).Scan(&exportedAt)
		if errors.Is(qerr, sql.ErrNoRows) {
			if b.Before(blkT) && live == 0 || b.Before(finT) && live != 0 {
				openRows += groups[k] // rows stamped BEFORE the first transferred block: not in any block, no window: an open violation
			}
			continue // a block not transferred: it gets a normal transfer
		}
		if qerr != nil {
			return true, lateReasonCompare, qerr
		}
		if s.now().Sub(exportedAt) > coldLateWindow {
			openRows += groups[k]
			continue // outside the window: an open violation (recorded below)
		}
		if healed >= coldLateBlocksPerRun || time.Now().After(deadline) {
			held, reason = true, lateReasonCompleting
			continue
		}
		log.Printf("[coldtier] before sealing day %s: block %s %s has %d rows in its range that are not in the locked files; inside the window, completing", day, kind, b.Format(time.RFC3339), groups[k])
		res, herr := e.healBlock(ctx, lateScope{Kind: kind, Block: b, Day: day}, lateModeAuto, 0, "system", 0, deadline)
		healed++
		if herr != nil {
			if e.lostLock(ctx, herr) {
				return true, lateReasonFailed, herr // the lock was lost: the round ends
			}
			if firstErr == nil {
				firstErr = herr
			}
			held, reason = true, lateReasonFailed
			continue
		}
		if res.Written > 0 || !res.Complete {
			held, reason = true, lateReasonVerify
		}
	}
	if openRows > 0 {
		// Rows outside the window: an open violation. The day is not sealed (administrator approval or a "Seal without N rows" decision + sealed quarantine is needed).
		e.recordDayViolation(ctx, day)
		held, reason = true, lateReasonAck
		if n := e.s.pendingExceptionCount(ctx, day); n > 0 {
			reason = lateReasonQuarantine
		}
	}
	return held, reason, firstErr
}

// recordDayViolation verifies the day and writes the result (violation included) to the record; creates the day record if it is absent.
func (e *coldExporter) recordDayViolation(ctx context.Context, day string) {
	s := e.s
	oldest, _ := s.hotFloorMonth(ctx)
	if oldest == "" {
		oldest = "999999"
	}
	modAt := s.hotModAt(ctx, day)
	status, detail, viol, err := s.verifyDay(ctx, e.st, day, oldest)
	if err != nil {
		log.Printf("[coldtier] could not verify day %s: %v", day, err)
		return
	}
	s.recordDayVerdict(ctx, day, status, detail, viol, modAt)
}

// recordBlockVerdict writes the block's verification result to the record (shared with verify). If a block that previously had an "added only" violation comes out without a violation
// (the rows were locked or left the hot table) it is written to the audit trail: the violation is not silently lost. The old completion error of a block that comes out without a violation is also deleted
// (the error alarm is resolved).
func (s *ColdTierService) recordBlockVerdict(ctx context.Context, b coldBlockRow, status, detail string, viol *ColdViolation) {
	var vj any
	if viol != nil {
		raw, _ := json.Marshal(viol)
		vj = string(raw)
	}
	var prevStatus string
	var prevExtra sql.NullInt64
	_ = s.db().QueryRowContext(ctx, `SELECT status, (violation->>'extra')::bigint FROM cold_blocks WHERE block_start = $1 AND kind = $2`, b.Block, b.Kind).Scan(&prevStatus, &prevExtra)
	_, _ = s.db().ExecContext(ctx, `UPDATE cold_blocks SET status = $3, detail = $4, violation = $5::jsonb, verified_at = NOW(),
		heal_error = CASE WHEN $5::jsonb IS NULL THEN '' ELSE heal_error END, heal_error_en = CASE WHEN $5::jsonb IS NULL THEN '' ELSE heal_error_en END
		WHERE block_start = $1 AND kind = $2`, b.Block, b.Kind, status, detail, vj)
	if viol != nil {
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_violation_detected", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "critical",
			TargetType: "cold_block", TargetID: b.Kind + "-" + b.Block.Format(time.RFC3339), Details: map[string]any{"missing": viol.Missing, "modified": viol.Modified, "extra": viol.Extra}})
	} else if prevStatus == "violation" {
		s.noteViolationCleared(ctx, "cold_block", b.Kind+"-"+b.Block.Format(time.RFC3339), prevExtra.Int64)
	}
}

// noteViolationCleared: an open violation closed. The reason for closing (a locked record or the difference going away) is written to the audit trail.
func (s *ColdTierService) noteViolationCleared(ctx context.Context, targetType, targetID string, extra int64) {
	s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_violation_cleared", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "info",
		TargetType: targetType, TargetID: targetID, Details: map[string]any{"extra": extra}})
}

// recheckDay immediately re-verifies a day and writes it to the record.
func (e *coldExporter) recheckDay(ctx context.Context, day string) {
	e.recordDayViolation(ctx, day)
}

// ---- dashboard summaries ----

// enqueueDashRepair queues an event day's (UTC) dashboard summaries for rebuilding (from the locked files; dash_repair.go). The key of the queue day
// is the day in ClickHouse's server time zone (toDate(sql_timestamp)); all the server days that the UTC day covers are queued.
func (s *ColdTierService) enqueueDashRepair(ctx context.Context, day, reason string) {
	t, err := time.ParseInLocation("20060102", day, time.UTC)
	if err != nil || s.a == nil || s.a.GM == nil || s.a.GM.Repo == nil {
		return
	}
	start, end := t.Unix(), t.Add(24*time.Hour-time.Second).Unix()
	if err := s.a.GM.Repo.Conn.Exec(ctx, "INSERT INTO dash_repair_queue SELECT DISTINCT d, now64(3), ? FROM (SELECT arrayJoin([toDate(toDateTime(?)), toDate(toDateTime(?))]) AS d)", reason, start, end); err != nil {
		log.Printf("[coldtier] could not queue the rebuild of the summaries of day %s: %v", day, err)
	}
}

// longInsertRunning: is there an INSERT running on the activity table for longer than coldLongInsert (like a restore's single statement; on all nodes); if so the daily merge waits.
func (s *ColdTierService) longInsertRunning(ctx context.Context) bool {
	src, _ := s.a.GM.processesSource(ctx)
	var n uint64
	err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+src+` WHERE query_kind = 'Insert' AND elapsed >= ? AND elapsed < ?
		AND match(query, '^\\s*INSERT\\s+INTO\\s+([A-Za-z0-9_]+\\.){0,1}global_db_activity_logs\\b')`, int(coldLongInsert/time.Second), int(coldPendingMaxAge/time.Second)).Scan(&n)
	return err == nil && n > 0
}

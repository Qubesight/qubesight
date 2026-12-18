// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Verification: for each block the rows in the locked file are compared with those in ClickHouse by log_id.
//   - missing:  in the file, not in ClickHouse. If the row's month is still in the hot tier it is a violation (deleted); if the month
//               was dropped from the hot tier it is natural (cold_only: the data is only in the locked store).
//   - modified: on both sides, the content (except received_at) differs and there is no newer version written to ClickHouse after it.
//               The same event can be written multiple times (the archives of Guardium's consecutive days contain the same event; Kafka redelivery): the table
//               (ReplacingMergeTree) later reduces them to a single row. If the locked row has a version with the same content or a version written AFTER it,
//               it is consistent (the new version is locked in its own block and verified there).
//   - extra:    a row in ClickHouse that is within the block's time range but not in the file (added later, with a past date).
// The locked file is the record of truth; on a violation the original and current state of the sample rows are shown field by field.
//
// A block is verified with its own file right after it is transferred. When the event day merges, the check moves to the day level: the day's recorded daily files
// (+ block files not yet merged) are compared with that day's ClickHouse rows; the rotating check is over days (365 units a year).

const (
	coldMaxSamples      = 20
	coldDayVerifyPerRun = 10
	// coldParquetLoose: if the schema widened later, columns missing from old files are read with the default value.
	coldParquetLoose = "input_format_parquet_allow_missing_columns = 1"
)

type coldBlockRow struct {
	Block time.Time
	Kind  string
	Rows  int64
	Days  []string
	Cols  []coldCol
}

// verifyScheduled is the scheduled round: with rotate=false only the unverified blocks.
func (s *ColdTierService) verifyScheduled(ctx context.Context, cfg coldtier.Config, rotate bool) (ColdVerifyRun, error) {
	return s.verify(ctx, cfg, "schedule", "system", time.Time{}, time.Time{}, rotate)
}

// Verify checks the unverified blocks and the oldest verified ones (rotating). If from/to is given, only that range.
func (s *ColdTierService) Verify(ctx context.Context, cfg coldtier.Config, trigger, by string, from, to time.Time) (ColdVerifyRun, error) {
	return s.verify(ctx, cfg, trigger, by, from, to, true)
}

func (s *ColdTierService) verify(ctx context.Context, cfg coldtier.Config, trigger, by string, from, to time.Time, rotate bool) (ColdVerifyRun, error) {
	run := ColdVerifyRun{StartedAt: s.now().UTC(), LateRecords: []ColdLateRecord{}, Exceptions: []ColdLateException{}}
	if !cfg.Enabled() || !s.chReady() {
		return run, nil
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return run, err
	}
	blocks, err := s.blocksToVerify(ctx, from, to, rotate)
	if err != nil {
		return run, err
	}
	oldest, _ := s.hotFloorMonth(ctx)
	if oldest == "" {
		oldest = "999999" // hot tier is empty: every row in the locked files is only in cold
	}
	deadline := time.Now().Add(coldExportBudget)
	for _, b := range blocks {
		if err := ctx.Err(); err != nil {
			break
		}
		if trigger == "schedule" && time.Now().After(deadline) {
			break // the remaining blocks in the next round
		}
		status, detail, viol, verr := s.verifyBlock(ctx, st, b, oldest)
		if verr != nil {
			// The store or ClickHouse could not be reached: the block stays "pending", the error is recorded (not counted as a violation).
			run.Error = verr.Error()
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_blocks SET detail = $3 WHERE block_start = $1 AND kind = $2`, b.Block, b.Kind, trunc("doğrulanamadı: "+verr.Error(), 500))
			continue
		}
		run.Blocks++
		if viol != nil {
			run.Violations++
		} else {
			run.OK++
		}
		s.recordBlockVerdict(ctx, b, status, detail, viol)
	}
	days, err := s.daysToVerify(ctx, from, to, rotate)
	if err != nil {
		return run, err
	}
	for _, d := range days {
		if err := ctx.Err(); err != nil {
			break
		}
		if trigger == "schedule" && time.Now().After(deadline) {
			break
		}
		modAt := s.hotModAt(ctx, d)
		status, detail, viol, verr := s.verifyDay(ctx, st, d, oldest)
		if verr != nil {
			run.Error = verr.Error()
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_day_checks SET detail = $2, verify_fails = verify_fails + 1, verify_tried_at = $3 WHERE day = $1`, d, trunc("doğrulanamadı: "+verr.Error(), 500), s.now().UTC())
			continue
		}
		run.Days++
		if viol != nil {
			run.Violations++
		} else {
			run.OK++
		}
		s.recordDayVerdict(ctx, d, status, detail, viol, modAt)
	}
	// If all the rows in quarantine were later taken into the archive the decision becomes "superseded" (the record stays; it does not say "not in the archive").
	if cols, err := loadColdColumns(ctx, s); err == nil {
		s.supersedeArchived(ctx, st, cols)
	}
	run.FinishedAt = s.now().UTC()
	// The verification output explicitly shows the permanent record of rows locked as late rows (automatic / approved / earlier build).
	_ = s.db().QueryRowContext(ctx, `SELECT coalesce(sum(rows), 0) FROM cold_late_completions`).Scan(&run.LateRows)
	if recs, err := s.lateRecords(ctx, "", nil, 50); err == nil {
		run.LateRecords = recs
	}
	// ALL the decisions whose rows were not taken into the archive (put into quarantine) are listed; if the upper limit is exceeded the remaining count is given EXACTLY.
	run.Exceptions = []ColdLateException{}
	if xs, more, err := s.exceptionList(ctx, "", nil, coldExceptionListMax, false); err == nil {
		run.Exceptions, run.ExceptionsMore = xs, more
	}
	run.ExceptionsTotal = s.exceptionTotals(ctx).Total
	if run.Blocks > 0 || run.Days > 0 || run.Error != "" || trigger != "schedule" {
		_, _ = s.db().ExecContext(ctx, `INSERT INTO cold_verify_runs (started_at, finished_at, trigger, performed_by, blocks, ok, violations, error) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			run.StartedAt, run.FinishedAt, trigger, by, run.Blocks, run.OK, run.Violations, run.Error)
	}
	return run, nil
}

func (s *ColdTierService) blocksToVerify(ctx context.Context, from, to time.Time, rotate bool) ([]coldBlockRow, error) {
	var q string
	var args []any
	if !from.IsZero() || !to.IsZero() {
		if to.IsZero() {
			to = s.now()
		}
		q = `SELECT block_start, kind, rows, days, columns FROM cold_blocks WHERE block_start >= $1 AND block_start < $2 AND purged_at IS NULL ORDER BY block_start LIMIT 2000`
		args = []any{from, to}
	} else {
		// First those never verified, then the oldest verified ones (a continuously rotating check). Blocks whose day has merged are checked at the day level.
		q = `SELECT block_start, kind, rows, days, columns FROM cold_blocks WHERE verified_at IS NULL AND purged_at IS NULL ORDER BY block_start LIMIT $1`
		if rotate {
			q = `(` + q + `) UNION ALL (SELECT block_start, kind, rows, days, columns FROM cold_blocks WHERE verified_at IS NOT NULL AND status <> 'cold_only'
				AND purged_at IS NULL AND (cardinality(days) = 0 OR NOT (merged_days @> days)) ORDER BY verified_at LIMIT $1)`
		}
		args = []any{coldVerifyPerRun}
	}
	rows, err := s.db().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coldBlockRow
	for rows.Next() {
		var b coldBlockRow
		var days pq.StringArray
		var cols []byte
		if err := rows.Scan(&b.Block, &b.Kind, &b.Rows, &days, &cols); err != nil {
			return nil, err
		}
		b.Block, b.Days = b.Block.UTC(), []string(days)
		_ = json.Unmarshal(cols, &b.Cols)
		out = append(out, b)
	}
	return out, rows.Err()
}

// daysToVerify is the event days to be checked: first the pending ones, when rotating the oldest checked ones; if a range is given, the days of that range.
func (s *ColdTierService) daysToVerify(ctx context.Context, from, to time.Time, rotate bool) ([]string, error) {
	var q string
	var args []any
	if !from.IsZero() || !to.IsZero() {
		if to.IsZero() {
			to = s.now()
		}
		q = `SELECT day FROM cold_day_checks WHERE day >= $1 AND day <= $2 ORDER BY day LIMIT 400`
		args = []any{from.UTC().Format("20060102"), to.UTC().Format("20060102")}
	} else {
		// Order: (1) days never verified; (2) days whose hot_mod_at is EMPTY, OLDEST day first (after an upgrade every day's hot_mod_at is empty and dropping from the hot tier
		// waits for the days of each month to be re-verified: the oldest month is the next drop candidate, so it is verified first; at most 10 days per round); (3) the oldest verified ones, rotating.
		// L5: a day that keeps failing (verify_fails) is skipped with exponential back-off (5 min x 2^n, at most 6 hours); otherwise the ten oldest failing days would be selected again every round and the following days would never come up.
		ready := ` AND (verify_tried_at IS NULL OR verify_tried_at <= $2::timestamptz - make_interval(secs => LEAST(21600, 300 * power(2, LEAST(verify_fails, 6)))))`
		q = `(SELECT day FROM cold_day_checks WHERE verified_at IS NULL` + ready + ` ORDER BY day LIMIT $1) UNION ALL
			(SELECT day FROM cold_day_checks WHERE verified_at IS NOT NULL AND hot_mod_at IS NULL AND status <> 'cold_only'` + ready + ` ORDER BY day LIMIT $1)`
		if rotate {
			q += ` UNION ALL (SELECT day FROM cold_day_checks WHERE verified_at IS NOT NULL AND hot_mod_at IS NOT NULL AND status <> 'cold_only'` + ready + ` ORDER BY verified_at LIMIT $1)`
		}
		args = []any{coldDayVerifyPerRun, s.now().UTC()}
	}
	rows, err := s.db().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSpace(d))
	}
	return out, rows.Err()
}

// exportedThrough is the moments the blk and fin transfers reached (rows that come before these must be in the locked store).
func (s *ColdTierService) exportedThrough(ctx context.Context) (blk, fin time.Time) {
	var b, f sql.NullTime
	_ = s.db().QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = 'blk'`).Scan(&b)
	_ = s.db().QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = 'fin'`).Scan(&f)
	if b.Valid {
		blk = b.Time.UTC().Add(coldtier.BlockDur)
	}
	if f.Valid {
		fin = f.Time.UTC().Add(coldtier.BlockDur)
	}
	return blk, fin
}

// verifyDay compares an event day's locked files (daily + unmerged block) with that day's ClickHouse rows.
func (s *ColdTierService) verifyDay(ctx context.Context, st *coldtier.Store, day, oldestHot string) (string, string, *ColdViolation, error) {
	dayStart, err := time.ParseInLocation("20060102", day, time.UTC)
	if err != nil {
		return "", "", nil, err
	}
	files, err := s.coldDayFiles(ctx, day, day, nil)
	if err != nil {
		return "", "", nil, err
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return "", "", nil, err
	}
	if len(files) == 0 {
		// A day with no locked file at all: an event day that appeared LATER in a block's range (the block had been transferred empty/merged). If the hot table has rows
		// stamped before the transfer boundary, all of them are "added later" (an open violation, asks for administrator approval); otherwise the record is wrong.
		plain, args, err := s.dayScopeCond(ctx, day)
		if err != nil {
			return "", "", nil, err
		}
		cond, err := s.condWithQuarantine(ctx, st, plain, quarantineFilter{Day: day})
		if err != nil {
			return "", "", nil, err
		}
		us, err := s.unlockedStats(ctx, cond, args, "")
		if err != nil {
			return "", "", nil, err
		}
		extra := us.N
		if extra == 0 {
			if cond != plain {
				// All the day's hot rows are in the sealed quarantine: none is in the archive but all are in the locked record and known.
				if all, err := s.unlockedStats(ctx, plain, args, ""); err == nil && all.N > 0 {
					return "ok", fmt.Sprintf("%s satır arşive alınmadı, kilitli karantinada: yönetici kararı #%s", nTR(int64(all.N)), s.exceptionIDsCovering(ctx, day)), nil, nil
				}
			}
			return "ok", "", nil, nil // the hot table has no transferred row for this day: no locked file is needed
		}
		v := &ColdViolation{BlockStart: dayStart, Kind: "day", DetectedAt: s.now().UTC(), Extra: int64(extra), Digest: us.String(), Days: us.Days}
		v.Samples, _ = s.extraSamples(ctx, cols, cond, args, "")
		s.markNewerVersions(ctx, st, cols, v.Samples)
		if v.Samples == nil {
			v.Samples = []ColdDiffSample{}
		}
		return "violation", fmt.Sprintf("kilitli kopyadan farklı: %d silinmiş, %d değiştirilmiş, %d sonradan eklenmiş satır", 0, 0, extra), v, nil
	}
	conn := s.a.GM.Repo.Conn
	src := coldUnionSource(st, files, cols)
	hash := coldRowHash(cols)
	// Recorded withdrawn rows (cold_withdrawn_rows) are not counted as deleted even if they are not in ClickHouse.
	withdrawn := s.withdrawnIDs(ctx, []string{day})
	q := fmt.Sprintf(coldCompareCTE+`
		SELECT count(), countIf(cg.id = '' AND NOT has(?, toString(f.id)) AND toString(toYYYYMM(toTimeZone(f.ts, timezone()))) >= ?), countIf(cg.id = '' AND toString(toYYYYMM(toTimeZone(f.ts, timezone()))) < ?),
			countIf(cg.id != '' AND NOT has(cg.hs, f.h) AND cg.maxr <= f.r), countIf(cg.id = '' AND has(?, toString(f.id)))
		FROM f LEFT JOIN cg ON f.id = cg.id SETTINGS join_use_nulls = 0, `+coldParquetLoose, hash, src, coldActivityTbl)
	var total, missing, coldOnly, modified, withdrawnN uint64
	if err := conn.QueryRow(feedbackQueryCtx(ctx), q, withdrawn, oldestHot, oldestHot, withdrawn).Scan(&total, &missing, &coldOnly, &modified, &withdrawnN); err != nil {
		return "", "", nil, err
	}
	onlyDaily := true
	for _, f := range files {
		if strings.HasPrefix(f, coldtier.DataPrefix) {
			onlyDaily = false
		}
	}
	if onlyDaily {
		var want int64
		if err := s.db().QueryRowContext(ctx, `SELECT coalesce(sum(rows), 0) FROM cold_days WHERE day = $1`, day).Scan(&want); err != nil {
			return "", "", nil, err
		}
		if total != uint64(want) {
			return "", "", nil, errL(fmt.Sprintf("günlük dosyalarda %s satır okundu, kayıtta %s", nTR(int64(total)), nTR(want)),
				fmt.Sprintf("%s rows read from the daily files, the record says %s", nEN(int64(total)), nEN(want)))
		}
	}
	// Added later: an event of that day that came before the transfer boundary but is neither in the locked files nor in the sealed quarantine.
	plain, args, err := s.dayScopeCond(ctx, day)
	if err != nil {
		return "", "", nil, err
	}
	cond, err := s.condWithQuarantine(ctx, st, plain, quarantineFilter{Day: day})
	if err != nil {
		return "", "", nil, err
	}
	us, err2 := s.unlockedStats(ctx, cond, args, src)
	if err2 != nil {
		return "", "", nil, err2
	}
	extra := us.N
	quarantined := uint64(0)
	if cond != plain {
		// Rows in quarantine are known, excluded rows (not in the archive, in the locked quarantine): their counts appear in the detail.
		if all, err := s.unlockedStats(ctx, plain, args, src); err == nil && all.N > us.N {
			quarantined = all.N - us.N
		}
	}
	if missing == 0 && modified == 0 && extra == 0 {
		note := ""
		if withdrawnN > 0 {
			note = fmt.Sprintf("%s satır kayıtlı geri alındı", nTR(int64(withdrawnN)))
		}
		if quarantined > 0 {
			note = joinNotes(note, fmt.Sprintf("%s satır arşive alınmadı, kilitli karantinada: yönetici kararı #%s", nTR(int64(quarantined)), s.exceptionIDsCovering(ctx, day)))
		}
		if coldOnly == total {
			return "cold_only", "veri yalnız kilitli depoda (sıcak katmandan düşürüldü)", nil, nil
		}
		if coldOnly > 0 {
			return "ok", joinNotes(fmt.Sprintf("%s satır yalnız kilitli depoda", nTR(int64(coldOnly))), note), nil, nil
		}
		return "ok", note, nil, nil
	}
	v := &ColdViolation{BlockStart: dayStart, Kind: "day", DetectedAt: s.now().UTC(), Missing: int64(missing), Modified: int64(modified), Extra: int64(extra)}
	if extra > 0 {
		v.Digest, v.Days = us.String(), us.Days
	}
	b := coldBlockRow{Block: dayStart, Kind: "day", Cols: cols, Days: []string{day}}
	if samples, err := s.diffSamples(ctx, b, src, hash, oldestHot); err == nil {
		v.Samples = samples
	}
	if extra > 0 && len(v.Samples) < coldMaxSamples {
		if ex, err := s.extraSamples(ctx, cols, cond, args, src); err == nil {
			s.markNewerVersions(ctx, st, cols, ex)
			v.Samples = append(v.Samples, ex...)
		}
	}
	if v.Samples == nil {
		v.Samples = []ColdDiffSample{}
	}
	return "violation", fmt.Sprintf("kilitli kopyadan farklı: %d silinmiş, %d değiştirilmiş, %d sonradan eklenmiş satır", missing, modified, extra), v, nil
}

// hotModAt: the moment verification STARTED (ClickHouse clock, rounded to the second). Every part visible before verification started has a modification_time SMALLER than this; a part arriving in the same second
// or later (a late row) is not smaller and the day is counted as stale (hotDropDaysCheck). Because of the one-second resolution a part in the same second is counted as "stale" (the safe direction).
func (s *ColdTierService) hotModAt(ctx context.Context, day string) time.Time {
	return time.Unix(s.a.GM.chNowMs(ctx)/1000, 0).UTC()
}

// recordDayVerdict writes the result of the day verification (creates the record if there is none). If a previously violating day comes out clean it is written to the audit trail: a violation is not lost silently.
func (s *ColdTierService) recordDayVerdict(ctx context.Context, day, status, detail string, viol *ColdViolation, modAt time.Time) {
	var vj any
	if viol != nil {
		raw, _ := json.Marshal(viol)
		vj = string(raw)
	}
	var mod any
	if !modAt.IsZero() {
		mod = modAt.UTC()
	}
	var prev string
	var prevExtra sql.NullInt64
	_ = s.db().QueryRowContext(ctx, `SELECT status, (violation->>'extra')::bigint FROM cold_day_checks WHERE day = $1`, day).Scan(&prev, &prevExtra)
	_, _ = s.db().ExecContext(ctx, `INSERT INTO cold_day_checks (day, status, detail, violation, verified_at, hot_mod_at) VALUES ($1, $2, $3, $4::jsonb, $5, $6)
		ON CONFLICT (day) DO UPDATE SET status = EXCLUDED.status, detail = EXCLUDED.detail, violation = EXCLUDED.violation, verified_at = EXCLUDED.verified_at, hot_mod_at = EXCLUDED.hot_mod_at,
		verify_fails = 0, verify_tried_at = NULL`,
		day, status, detail, vj, s.now().UTC(), mod)
	if viol != nil {
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_violation_detected", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "critical",
			TargetType: "cold_day", TargetID: day, Details: map[string]any{"missing": viol.Missing, "modified": viol.Modified, "extra": viol.Extra}})
	} else if prev == "violation" {
		s.noteViolationCleared(ctx, "cold_day", day, prevExtra.Int64)
	}
}

// oldestHotMonth is the oldest month partition remaining in ClickHouse (YYYYMM; if empty the table is empty).
func (s *ColdTierService) oldestHotMonth(ctx context.Context) (string, error) {
	var m string
	err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT ifNull(min(partition_id), '') FROM system.parts WHERE active AND database = currentDatabase() AND table = ?`, coldActivityTbl).Scan(&m)
	return m, err
}

// hotMetaTTL: the longest lifetime of the metadata cache on the request path (oldest hot month, server time zone). The oldest month is also dropped when the table generation
// (tableStateEpoch: partition drop, restore, proof invalidation, InvalidateReportExecCache) changes and on NoteHotDrop.
const hotMetaTTL = 30 * time.Second

// oldestHotMonthCached: the cached form of oldestHotMonth for the request path. So that every report request does not read system.parts (lab: 5 ms, one
// round trip per request). Background jobs (verification, late rows, rehydrate) use the uncached oldestHotMonth/hotFloorMonth.
func (s *ColdTierService) oldestHotMonthCached(ctx context.Context) (string, error) {
	ep := tableStateEpoch.Load()
	s.metaMu.Lock()
	if s.ohmOK && s.ohmEpoch == ep && time.Since(s.ohmAt) < hotMetaTTL {
		m := s.ohm
		s.metaMu.Unlock()
		return m, nil
	}
	s.metaMu.Unlock()
	m, err := s.oldestHotMonth(ctx)
	if err != nil {
		return "", err
	}
	s.metaMu.Lock()
	s.ohm, s.ohmAt, s.ohmEpoch, s.ohmOK = m, time.Now(), ep, true
	s.metaMu.Unlock()
	return m, nil
}

// invalidateHotMeta: drops the oldest-hot-month cache.
func (s *ColdTierService) invalidateHotMeta() {
	s.metaMu.Lock()
	s.ohmOK = false
	s.metaMu.Unlock()
}

// serverTimezone: the ClickHouse server's time zone (treated as constant for the process lifetime; 30 s cache). "" if it cannot be read (the caller falls back to UTC).
func (s *ColdTierService) serverTimezone(ctx context.Context) string {
	s.metaMu.Lock()
	if s.tzName != "" && time.Since(s.tzAt) < hotMetaTTL {
		tz := s.tzName
		s.metaMu.Unlock()
		return tz
	}
	s.metaMu.Unlock()
	var tz string
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, "SELECT timezone()").Scan(&tz); err != nil || tz == "" {
		return ""
	}
	s.metaMu.Lock()
	s.tzName, s.tzAt = tz, time.Now()
	s.metaMu.Unlock()
	return tz
}

// unlockedForBlock is the summary of the block's unlocked rows (excluding quarantine) and the locked source used. The locked side is filtered to the block's received_at range and the number of slices is derived from its
// size (F6). STAGED read (F7): first only the block's FAMILY files (the original + late rows, not deleted); if no unlocked row remains the sealed daily files are NOT touched at all.
// Only if candidate rows are found, the daily files of those rows' event days are added and it is tried again. Verification, approval and decision see the SAME set.
func (s *ColdTierService) unlockedForBlock(ctx context.Context, st *coldtier.Store, sc lateScope, cols []coldCol, cond string, args []any, hotDays []string) (setStats, string, error) {
	hctx := withLockedRows(ctx, s.familyRows(ctx, sc))
	family, err := s.lockedSourceFor(ctx, st, sc, nil, cols)
	if err != nil {
		return setStats{}, "", err
	}
	us, err := s.unlockedStats(hctx, cond, args, family)
	if err != nil || us.N == 0 {
		return us, family, err
	}
	days := us.Days
	if len(days) >= coldMaxDigestDays {
		days = hotDays // the summary day list was truncated: all days
	}
	if family, err = s.lockedSourceFor(ctx, st, sc, days, cols); err != nil {
		return setStats{}, "", err
	}
	us, err = s.unlockedStats(hctx, cond, args, family)
	return us, family, err
}

// verifyBlock checks a single block.
func (s *ColdTierService) verifyBlock(ctx context.Context, st *coldtier.Store, b coldBlockRow, oldestHot string) (string, string, *ColdViolation, error) {
	conn := s.a.GM.Repo.Conn
	_, isLate := coldtier.BaseKind(b.Kind)
	cond, args := coldBlockCond(b.Kind, b.Block)
	// The original block's locked rows: its own file + the late-row files written for rows that appeared after the transfer + the daily files (of deleted late files and sealed days),
	// filtered to the block's received_at range (coldtier_late.go lockedSourceFor). Heal and approval use the SAME scope.
	family := ""
	var us setStats
	if !isLate {
		sc := lateScope{Kind: b.Kind, Block: b.Block}
		// cond: excluding rows in sealed quarantine (known, excluded rows); hotN/hotDays also exclude quarantine.
		qcond, qargs, hotN, hotDays, err := s.blockScopeCond(ctx, st, sc)
		if err != nil {
			return "", "", nil, err
		}
		cond, args = qcond, qargs
		if hotN > 0 {
			cols := b.Cols
			if len(cols) == 0 {
				if cols, err = loadColdColumns(ctx, s); err != nil {
					return "", "", nil, err
				}
			}
			if us, family, err = s.unlockedForBlock(ctx, st, sc, cols, cond, args, hotDays); err != nil {
				return "", "", nil, err
			}
		}
	}
	if b.Rows == 0 {
		// Empty block: no rows may have been added to that range later (those added do not count if they are locked in late-row files).
		n := us.N
		if n == 0 {
			return "ok", "", nil, nil
		}
		v := &ColdViolation{BlockStart: b.Block, Kind: b.Kind, DetectedAt: s.now().UTC(), Extra: int64(n), Digest: us.String(), Days: us.Days}
		v.Samples, _ = s.extraSamples(ctx, b.Cols, cond, args, family)
		s.markNewerVersions(ctx, st, b.Cols, v.Samples)
		return "violation", fmt.Sprintf("boş aktarılan bloğa sonradan %s satır eklenmiş", nTR(int64(n))), v, nil
	}
	if len(b.Cols) == 0 || len(b.Days) == 0 {
		return "", "", nil, fmt.Errorf("blok kaydında şema/gün bilgisi yok")
	}
	file := s3FuncFor(st, coldFilesGlob(b.Kind, b.Block, b.Days), coldStructure(b.Cols))
	hash := coldRowHash(b.Cols)
	// The month comparison is made with the table partition expression (toYYYYMM, server time zone).
	withdrawn := s.withdrawnIDs(ctx, b.Days)
	q := fmt.Sprintf(coldCompareCTE+`
		SELECT count(), countIf(cg.id = '' AND NOT has(?, toString(f.id)) AND toString(toYYYYMM(toTimeZone(f.ts, timezone()))) >= ?), countIf(cg.id = '' AND toString(toYYYYMM(toTimeZone(f.ts, timezone()))) < ?),
			countIf(cg.id != '' AND NOT has(cg.hs, f.h) AND cg.maxr <= f.r)
		FROM f LEFT JOIN cg ON f.id = cg.id SETTINGS join_use_nulls = 0`, hash, file, coldActivityTbl)
	var total, missing, coldOnly, modified uint64
	if err := conn.QueryRow(feedbackQueryCtx(ctx), q, withdrawn, oldestHot, oldestHot).Scan(&total, &missing, &coldOnly, &modified); err != nil {
		return "", "", nil, err
	}
	if total != uint64(b.Rows) {
		return "", "", nil, errL(fmt.Sprintf("kilitli dosyada %s satır okundu, kayıtta %s", nTR(int64(total)), nTR(int64(b.Rows))),
			fmt.Sprintf("%s rows read from the locked file, the record says %s", nEN(int64(total)), nEN(int64(b.Rows))))
	}
	// The late-row file verifies its own rows; the "added later" check is made in the original block's range (family: file + late-row files).
	// With the (log_id, received_at) pair: a later-appearing new version of an id that has an old version in the locked file also counts as "added".
	extra := us.N
	if missing == 0 && modified == 0 && extra == 0 {
		if coldOnly == total {
			return "cold_only", "veri yalnız kilitli depoda (sıcak katmandan düşürüldü)", nil, nil
		}
		if coldOnly > 0 {
			return "ok", fmt.Sprintf("%s satır yalnız kilitli depoda", nTR(int64(coldOnly))), nil, nil
		}
		return "ok", "", nil, nil
	}
	v := &ColdViolation{BlockStart: b.Block, Kind: b.Kind, DetectedAt: s.now().UTC(), Missing: int64(missing), Modified: int64(modified), Extra: int64(extra)}
	if extra > 0 {
		v.Digest, v.Days = us.String(), us.Days
	}
	samples, err := s.diffSamples(ctx, b, file, hash, oldestHot)
	if err == nil {
		v.Samples = samples
	}
	if extra > 0 && len(v.Samples) < coldMaxSamples {
		if ex, err := s.extraSamples(ctx, b.Cols, cond, args, family); err == nil {
			s.markNewerVersions(ctx, st, b.Cols, ex)
			v.Samples = append(v.Samples, ex...)
		}
	}
	if v.Samples == nil {
		v.Samples = []ColdDiffSample{}
	}
	return "violation", fmt.Sprintf("kilitli kopyadan farklı: %d silinmiş, %d değiştirilmiş, %d sonradan eklenmiş satır", missing, modified, extra), v, nil
}

// diffSamples fetches the original (locked) and current state of deleted/modified sample rows field by field.
func (s *ColdTierService) diffSamples(ctx context.Context, b coldBlockRow, file, hash, oldestHot string) ([]ColdDiffSample, error) {
	conn := s.a.GM.Repo.Conn
	ids := []string{}
	withdrawn := s.withdrawnIDs(ctx, b.Days)
	q := fmt.Sprintf(coldCompareCTE+`
		SELECT DISTINCT f.id FROM f LEFT JOIN cg ON f.id = cg.id
		WHERE (cg.id = '' AND NOT has(?, toString(f.id)) AND toString(toYYYYMM(toTimeZone(f.ts, timezone()))) >= ?) OR (cg.id != '' AND NOT has(cg.hs, f.h) AND cg.maxr <= f.r)
		LIMIT %[4]d SETTINGS join_use_nulls = 0, `+coldParquetLoose, hash, file, coldActivityTbl, coldMaxSamples)
	rows, err := conn.Query(feedbackQueryCtx(ctx), q, withdrawn, oldestHot)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return []ColdDiffSample{}, nil
	}
	orig, err := s.rowsAsText(ctx, b.Cols, "SELECT %s FROM "+file+" WHERE log_id IN (?) SETTINGS "+coldParquetLoose, ids)
	if err != nil {
		return nil, err
	}
	cur, err := s.rowsAsText(ctx, b.Cols, "SELECT %s FROM "+coldActivityTbl+" WHERE toString(log_id) IN (?) ORDER BY received_at DESC LIMIT 1 BY log_id", ids)
	if err != nil {
		return nil, err
	}
	var out []ColdDiffSample
	for _, id := range ids {
		o, c := orig[id], cur[id]
		smp := ColdDiffSample{LogID: id}
		if c == nil {
			smp.Change, smp.Original = "missing", o
		} else {
			smp.Change = "modified"
			smp.Original, smp.Current = map[string]string{}, map[string]string{}
			for k, ov := range o {
				if cv := c[k]; cv != ov && k != "received_at" {
					smp.Original[k], smp.Current[k] = ov, cv
				}
			}
			for _, k := range []string{"log_id", "sql_timestamp"} {
				smp.Original[k], smp.Current[k] = o[k], c[k]
			}
		}
		out = append(out, smp)
	}
	return out, nil
}

// extraSamples fetches sample rows added later to the cond range (without a (log_id, received_at) pair in the locked source); if src is empty, all the rows of the range.
// The slices are walked in order; it stops when enough samples are found (memory is bounded).
func (s *ColdTierService) extraSamples(ctx context.Context, cols []coldCol, cond string, args []any, src string) ([]ColdDiffSample, error) {
	if len(cols) == 0 {
		var err error
		if cols, err = loadColdColumns(ctx, s); err != nil {
			return nil, err
		}
	}
	ctx = coldCompareCtx(ctx)
	parts := uint64(1)
	if src != "" {
		n, err := s.hotCount(ctx, cond, args)
		if err != nil {
			return nil, err
		}
		parts = slicesFor(ctx, n)
	}
	var out []ColdDiffSample
	for p := uint64(0); p < parts && len(out) < coldMaxSamples; p++ {
		q := "SELECT %s FROM " + coldActivityTbl + " WHERE " + cond + strings.ReplaceAll(coldUnlockedCond(src, parts, p), "%", "%%")
		q += fmt.Sprintf(" LIMIT %d SETTINGS %s", coldMaxSamples-len(out), coldParquetLoose)
		cur, err := s.rowsAsTextArgs(ctx, cols, q, args...)
		if err != nil {
			return nil, err
		}
		for id, row := range cur {
			out = append(out, ColdDiffSample{LogID: id, Change: "extra", Current: row})
		}
	}
	return out, nil
}

func coldTextSelect(cols []coldCol) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = "toString(" + coldQuote(c.Name) + ")"
	}
	return strings.Join(parts, ", ")
}

// rowsAsText reads rows as log_id -> (column -> text); it takes a single array argument.
func (s *ColdTierService) rowsAsText(ctx context.Context, cols []coldCol, qfmt string, ids []string) (map[string]map[string]string, error) {
	return s.rowsAsTextArgs(ctx, cols, qfmt, ids)
}

func (s *ColdTierService) rowsAsTextArgs(ctx context.Context, cols []coldCol, qfmt string, args ...any) (map[string]map[string]string, error) {
	q := fmt.Sprintf(qfmt, "["+coldTextSelect(cols)+"]")
	rows, err := s.a.GM.Repo.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	idIdx := 0
	for i, c := range cols {
		if c.Name == "log_id" {
			idIdx = i
		}
	}
	for rows.Next() {
		var vals []string
		if err := rows.Scan(&vals); err != nil {
			return nil, err
		}
		m := map[string]string{}
		for i, c := range cols {
			if i < len(vals) {
				m[c.Name] = vals[i]
			}
		}
		if idIdx < len(vals) {
			out[vals[idIdx]] = m
		}
	}
	return out, rows.Err()
}

// hotInfo is the state of the hot tier.
func (s *ColdTierService) hotInfo(ctx context.Context, cfg coldtier.Config) ColdHotInfo {
	h := ColdHotInfo{HotDays: cfg.HotDays, HotMode: cfg.HotMode, DiskPercent: cfg.HotDiskPercent}
	m, err := s.hotFloorMonth(ctx)
	if err != nil || m == "" {
		return h
	}
	h.OldestMonth = m
	if t, err := time.Parse("200601", m); err == nil {
		h.Cutoff = t.UTC()
		// In disk mode a month is dropped when the disk limit is exceeded, not by number of days (lifecycle round); the day rule is not applied here.
		if cfg.HotMode != coldtier.HotModeDisk && t.AddDate(0, 1, 0).Before(s.now().AddDate(0, 0, -cfg.HotDays)) {
			h.NextDrop = m
			if ok, why := s.HotDropAllowed(ctx, cfg, m); !ok {
				h.Blocked, h.BlockedEN = why, coldTextEN(why)
			}
		}
	}
	return h
}

// HotDropAllowed says that a month partition can be dropped from the hot tier: every row in the partition must have been transferred to the locked store and the
// blocks of those rows must be verified (no violation). If not, it returns the reason. Data is never deleted without being transferred, under any condition.
func (s *ColdTierService) HotDropAllowed(ctx context.Context, cfg coldtier.Config, month string) (bool, string) {
	return s.hotDropAllowed(ctx, cfg, month, false)
}

// hotDropAllowed is HotDropAllowed; with final=true (only right before the DROP, coldtier_dropguard.go), for stable days it additionally re-proves row by row that every hot row is in the archive or in the sealed quarantine
// (expensive: the day's locked set is built; the status screen and the per-minute selection do not run this, the day check + hot_mod_at suffice).
func (s *ColdTierService) hotDropAllowed(ctx context.Context, cfg coldtier.Config, month string, final bool) (bool, string) {
	return firstDropRefusal(s.hotDropChecks(ctx, cfg, month, final, false))
}

// dropCheck is the result of one of the month-drop guards (2.0.140 lab5, B3). hotDropAllowed names the first refusal; -cold-drop-plan lists them all.
type dropCheck struct {
	ID      string // dropGuardNames'teki kimlik
	OK      bool
	Skipped bool   // not evaluated: a guard it depends on refused or could not be read
	Why     string // refusal reason (stored in Turkish; the English comes from coldTextEN); empty when it passed
	Note    string // note of a passed check (e.g. skipped days); Turkish, the English comes from coldTextEN
}

// firstDropRefusal: ilk reddeden denetimin nedeni.
func firstDropRefusal(cs []dropCheck) (bool, string) {
	for _, c := range cs {
		if !c.OK && !c.Skipped {
			return false, c.Why
		}
	}
	return true, ""
}

// Guard ids, in run order.
const (
	dgStoreEnabled   = "store_enabled"
	dgBlocksExported = "blocks_exported"
	dgExportBacklog  = "export_backlog"
	dgLiveFinal      = "guardium_live_final"
	dgBlockStatus    = "block_status"
	dgQuarantineLock = "quarantine_locked"
	dgBlocksMerged   = "blocks_merged"
	dgDayStatus      = "day_status"
	dgLongLock       = "long_lock"
	dgDayChecks      = "day_checks"
	dgRowCount       = "row_count"
	dgQuarantineRows = "quarantine_rows"
)

// hotDropChecks runs the guards of hotDropAllowed in order. all=false: stops at the first refusal (the old behaviour of hotDropAllowed, no extra queries).
// all=true: runs the independent guards after a refusal too; dependent ones are listed as "not evaluated" (Skipped).
func (s *ColdTierService) hotDropChecks(ctx context.Context, cfg coldtier.Config, month string, final, all bool) []dropCheck {
	var cs []dropCheck
	// add: appends the result; whether to go on (it passed, or all).
	add := func(id string, ok bool, why string) bool {
		cs = append(cs, dropCheck{ID: id, OK: ok, Why: why})
		return ok || all
	}
	skip := func(ids ...string) {
		for _, id := range ids {
			cs = append(cs, dropCheck{ID: id, Skipped: true})
		}
	}
	if !cfg.Enabled() || !s.chReady() {
		add(dgStoreEnabled, false, "soğuk katman devre dışı")
		skip(dgBlocksExported, dgExportBacklog, dgLiveFinal, dgBlockStatus, dgQuarantineLock, dgBlocksMerged, dgDayStatus, dgLongLock, dgDayChecks)
		if final {
			skip(dgRowCount, dgQuarantineRows)
		}
		return cs
	}
	add(dgStoreEnabled, true, "")
	db := s.db()
	var blkThrough, finThrough sql.NullTime
	_ = db.QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = 'blk'`).Scan(&blkThrough)
	_ = db.QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = 'fin'`).Scan(&finThrough)
	haveRange := false
	var minRecv, maxRecv time.Time
	if !blkThrough.Valid {
		if !add(dgBlocksExported, false, "henüz aktarılmış blok yok") {
			return cs
		}
		skip(dgExportBacklog, dgLiveFinal, dgBlockStatus, dgQuarantineLock)
	} else {
		add(dgBlocksExported, true, "")
		bt := blkThrough.Time.Add(coldtier.BlockDur)
		ft := time.Time{}
		if finThrough.Valid {
			ft = finThrough.Time.Add(coldtier.BlockDur)
		}
		var notExported, liveNotFinal uint64
		if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT countIf(NOT (`+coldLiveCond+`) AND received_at >= ?), countIf((`+coldLiveCond+`) AND received_at >= ?), min(received_at), max(received_at)
		FROM `+coldActivityTbl+` WHERE _partition_id = ?`, bt, ft, month).Scan(&notExported, &liveNotFinal, &minRecv, &maxRecv); err != nil {
			if !add(dgExportBacklog, false, "ClickHouse okunamadı: "+err.Error()) {
				return cs
			}
			skip(dgLiveFinal, dgBlockStatus, dgQuarantineLock)
		} else {
			haveRange = true
			why := ""
			if notExported > 0 {
				why = fmt.Sprintf("%s satır henüz kilitli depoya aktarılmadı", nTR(int64(notExported)))
			}
			if !add(dgExportBacklog, notExported == 0, why) {
				return cs
			}
			why = ""
			if liveNotFinal > 0 {
				why = fmt.Sprintf("%d Guardium canlı satırı henüz kesinleşmedi", liveNotFinal)
			}
			if !add(dgLiveFinal, liveNotFinal == 0, why) {
				return cs
			}
		}
	}
	// The block_start of late files is the original block's start + N ms: the upper limit of the range is taken up to the END of the last block (not its start).
	if haveRange {
		var bad int64
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM cold_blocks WHERE block_start >= $1 AND block_start < $2 AND ((rows > 0 AND status = 'pending') OR (`+coldBlockViolationOpen+`))`,
			coldtier.BlockStart(minRecv), coldtier.BlockStart(maxRecv).Add(coldtier.BlockDur)).Scan(&bad)
		why := ""
		if bad > 0 {
			why = fmt.Sprintf("bu aya ait %d blok henüz doğrulanmadı ya da ihlalli", bad)
		}
		if !add(dgBlockStatus, bad == 0, why) {
			return cs
		}
	}
	// The month's event days (a day before/after because of the time zone offset) must have merged into daily files and the day check must be clean: a dropped month
	// is read from the daily files in reports.
	mt, err := time.Parse("200601", month)
	if err != nil {
		if !add(dgBlocksMerged, false, "ay okunamadı") {
			return cs
		}
		skip(dgQuarantineLock, dgDayStatus, dgLongLock, dgDayChecks)
		if final {
			skip(dgRowCount, dgQuarantineRows)
		}
		return cs
	}
	d0, d1 := mt.AddDate(0, 0, -1).Format("20060102"), mt.AddDate(0, 1, 0).Format("20060102")
	if haveRange {
		n := s.pendingExceptionsBlockMonth(ctx, d0, d1, coldtier.BlockStart(minRecv), coldtier.BlockStart(maxRecv).Add(coldtier.BlockDur))
		why := ""
		if n > 0 {
			why = fmt.Sprintf("bu ayın %d kararının karantinası henüz kilitli değil (karar geçerli değil)", n)
		}
		if !add(dgQuarantineLock, n == 0, why) {
			return cs
		}
	}
	var unmerged, badDays int64
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT unnest(days) AS d, merged_days FROM cold_blocks WHERE rows > 0 AND NOT (merged_days @> days)) x
		WHERE NOT (d = ANY(merged_days)) AND d >= $1 AND d <= $2`, d0, d1).Scan(&unmerged)
	why := ""
	if unmerged > 0 {
		why = fmt.Sprintf("bu ayın %d blok dosyası henüz günlük dosyaya birleşmedi", unmerged)
	}
	if !add(dgBlocksMerged, unmerged == 0, why) {
		return cs
	}
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM cold_day_checks WHERE day >= $1 AND day <= $2 AND status IN ('pending','violation')`, d0, d1).Scan(&badDays)
	why = ""
	if badDays > 0 {
		why = fmt.Sprintf("bu ayın %d günü henüz doğrulanmadı ya da ihlalli", badDays)
	}
	if !add(dgDayStatus, badDays == 0, why) {
		return cs
	}
	var unsealed int64
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM cold_days WHERE day >= $1 AND day <= $2 AND retain_until IS NULL`, d0, d1).Scan(&unsealed)
	why = ""
	if unsealed > 0 {
		why = fmt.Sprintf("bu ayın %d günlük dosyasının uzun kilidi henüz kurulmadı", unsealed)
	}
	if !add(dgLongLock, unsealed == 0, why) {
		return cs
	}
	return append(cs, s.hotDropDayChecks(ctx, cfg, month, final, all)...)
}

// hotDropDayChecks: EVERY event day that has a hot row in the partition must have a clean day check (ok/cold_only) and must have started AFTER the partition's latest part change (hot_mod_at).
// A day with no day-check record (a new event day that appeared later in an empty/merged block) is counted as "not verified" and is put in the verification queue; a day verified before the partition's last
// change (it may be short-sealed) blocks the drop until it is re-verified. A short or unverified day is never dropped.
// final=true: additionally the row count and the quarantine row proof (with all=false they run when the day check passed; with all=true always).
func (s *ColdTierService) hotDropDayChecks(ctx context.Context, cfg coldtier.Config, month string, final, all bool) []dropCheck {
	var cs []dropCheck
	skipRest := func() {
		if final {
			cs = append(cs, dropCheck{ID: dgRowCount, Skipped: true}, dropCheck{ID: dgQuarantineRows, Skipped: true})
		}
	}
	fail := func(why string) []dropCheck {
		cs = append(cs, dropCheck{ID: dgDayChecks, Why: why})
		skipRest()
		return cs
	}
	conn := s.a.GM.Repo.Conn
	var modAt time.Time
	if err := conn.QueryRow(ctx, `SELECT ifNull(max(modification_time), toDateTime(0)) FROM system.parts WHERE active AND database = currentDatabase() AND table = ? AND partition_id = ?`,
		coldActivityTbl, month).Scan(&modAt); err != nil {
		return fail("ClickHouse okunamadı: " + err.Error())
	}
	rows, err := conn.Query(ctx, `SELECT toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d FROM `+coldActivityTbl+` WHERE _partition_id = ? GROUP BY d`, month)
	if err != nil {
		return fail("ClickHouse okunamadı: " + err.Error())
	}
	var days []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return fail("ClickHouse okunamadı: " + err.Error())
		}
		days = append(days, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fail("ClickHouse okunamadı: " + err.Error())
	}
	if len(days) == 0 {
		cs = append(cs, dropCheck{ID: dgDayChecks, OK: true, Note: "ayın bölümünde sıcak satır yok"})
		if final {
			cs = append(cs, dropCheck{ID: dgRowCount, OK: true}, dropCheck{ID: dgQuarantineRows, OK: true})
		}
		return cs
	}
	have := map[string]struct {
		status string
		hotMod sql.NullTime
	}{}
	crow, err := s.db().QueryContext(ctx, `SELECT trim(day), status, hot_mod_at FROM cold_day_checks WHERE day = ANY($1)`, pq.Array(days))
	if err != nil {
		return fail("PostgreSQL okunamadı: " + err.Error())
	}
	for crow.Next() {
		var d, st string
		var v sql.NullTime
		if err := crow.Scan(&d, &st, &v); err == nil {
			have[d] = struct {
				status string
				hotMod sql.NullTime
			}{st, v}
		}
	}
	crow.Close()
	var missing, stale []string
	for _, d := range days {
		c, ok := have[d]
		switch {
		case !ok:
			missing = append(missing, d)
		case (c.status != "ok" && c.status != "cold_only") || !c.hotMod.Valid || !modAt.Before(c.hotMod.Time):
			stale = append(stale, d)
		}
	}
	dayOK := true
	switch {
	case len(missing) > 0 && dropPlanReadOnly(ctx):
		// The plan (-cold-drop-plan) is read-only (2.0.140 lab round 6, F4): verification is not queued, nothing is written; the refusal reason is "verification has not run".
		cs = append(cs, dropCheck{ID: dgDayChecks, Why: fmt.Sprintf("bu ayın %d olay günü için kilitli kayıt yok (doğrulama çalışmadı, plan hiçbir şeyi sıraya almaz)", len(missing))})
		dayOK = false
	case len(missing) > 0:
		for _, d := range missing {
			_, _ = s.db().ExecContext(ctx, `INSERT INTO cold_day_checks (day, status) VALUES ($1, 'pending') ON CONFLICT (day) DO NOTHING`, d)
		}
		cs = append(cs, dropCheck{ID: dgDayChecks, Why: fmt.Sprintf("bu ayın %d olay günü için kilitli kayıt yok (doğrulama sıraya alındı)", len(missing))})
		dayOK = false
	case len(stale) > 0:
		cs = append(cs, dropCheck{ID: dgDayChecks, Why: fmt.Sprintf("bu ayın %d günü son veri değişikliğinden sonra doğrulanmadı", len(stale))})
		dayOK = false
	default:
		cs = append(cs, dropCheck{ID: dgDayChecks, OK: true})
	}
	// For stable (sealed-quarantine) days: that every hot row is in the archive OR in the sealed quarantine is re-proven row by row right before the drop.
	if !final {
		return cs
	}
	if !dayOK && !all {
		skipRest()
		return cs
	}
	// Independent count check (2.0.140 lab4): even if the day check says "ok", a day whose table has MORE distinct rows than the archive (late-arriving rows not taken into the archive) is rejected before the month is dropped,
	// by day and difference. The comparison is made with the same measure on both sides: table FINAL (one row per key) <-> the row total of the archive daily files.
	ok, why, skipped := s.hotDropRowCountCheckEx(ctx, month, days)
	rc := dropCheck{ID: dgRowCount, OK: ok, Why: why}
	if ok && len(skipped) > 0 {
		rc.Note = fmt.Sprintf("mühürlü karantina kararı olan %d gün satır sayısından atlandı: %s", len(skipped), strings.Join(skipped, ", "))
	}
	cs = append(cs, rc)
	if !ok && !all {
		cs = append(cs, dropCheck{ID: dgQuarantineRows, Skipped: true})
		return cs
	}
	qok, qwhy := s.hotDropQuarantineCheck(ctx, cfg, month, days)
	cs = append(cs, dropCheck{ID: dgQuarantineRows, OK: qok, Why: qwhy})
	return cs
}

// hotDropRowCountCheck: for every event day in the partition the table's distinct (FINAL) row count must NOT EXCEED the archive's row count. A day that exceeds is reported by name and difference; the month is not dropped.
// Days with a sealed quarantine decision are skipped: for them the row-by-row proof (hotDropQuarantineCheck) already says "in the archive or in quarantine". If the partition
// carries only part of the day (when the server time zone is not UTC) the table count reads low: this check rejects only the EXCESS, it produces no false rejection.
func (s *ColdTierService) hotDropRowCountCheck(ctx context.Context, month string, days []string) (bool, string) {
	ok, why, _ := s.hotDropRowCountCheckEx(ctx, month, days)
	return ok, why
}

// hotDropRowCountCheckEx: hotDropRowCountCheck + the days left out of the count (days with a sealed quarantine decision).
func (s *ColdTierService) hotDropRowCountCheckEx(ctx context.Context, month string, days []string) (ok bool, why string, skipped []string) {
	conn := s.a.GM.Repo.Conn
	rows, err := conn.Query(ctx, `SELECT toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d, count() FROM `+coldActivityTbl+` FINAL WHERE _partition_id = ? GROUP BY d ORDER BY d`, month)
	if err != nil {
		return false, "ClickHouse okunamadı: " + err.Error(), nil
	}
	tbl := map[string]uint64{}
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			rows.Close()
			return false, "ClickHouse okunamadı: " + err.Error(), nil
		}
		tbl[d] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, "ClickHouse okunamadı: " + err.Error(), nil
	}
	arch, err := s.archiveDays(ctx, days)
	if err != nil {
		return false, "PostgreSQL okunamadı: " + err.Error(), nil
	}
	skip := map[string]bool{}
	if xr, err := s.db().QueryContext(ctx, `SELECT DISTINCT d FROM cold_late_exceptions x, unnest(x.days) d WHERE x.state = 'sealed' AND x.superseded_at IS NULL AND d = ANY($1)`, pq.Array(days)); err == nil {
		for xr.Next() {
			var d string
			if xr.Scan(&d) == nil {
				skip[strings.TrimSpace(d)] = true
			}
		}
		xr.Close()
	}
	// Days not yet merged into a daily file (2.0.140 lab round 6, F5): no daily file in the archive but pending block files exist. Saying "0 in archive" would be wrong (the data is in the archive,
	// in blocks); the state is reported separately as "not yet sealed, N block files wait for the merge". All these days are also refused by blocks_merged.
	pending := map[string]int{}
	if pr, err := s.db().QueryContext(ctx, `SELECT trim(d), count(*) FROM cold_blocks b, unnest(b.days) d WHERE b.rows > 0 AND NOT (d = ANY(b.merged_days)) AND trim(d) = ANY($1) GROUP BY trim(d)`, pq.Array(days)); err == nil {
		for pr.Next() {
			var d string
			var n int
			if pr.Scan(&d, &n) == nil {
				pending[d] = n
			}
		}
		pr.Close()
	}
	var over, unsealed []string
	var overTotal uint64
	for _, d := range days {
		if skip[d] {
			skipped = append(skipped, d)
			continue
		}
		var an uint64
		a := arch[d]
		if a != nil {
			an = a.n
		}
		if a == nil && pending[d] > 0 && tbl[d] > 0 {
			unsealed = append(unsealed, fmt.Sprintf("%s: %d / %d", d, tbl[d], pending[d]))
			continue
		}
		if tbl[d] > an {
			over = append(over, fmt.Sprintf("%s: %d/%d (+%d)", d, tbl[d], an, tbl[d]-an))
			overTotal += tbl[d] - an
		}
	}
	sort.Strings(skipped)
	if len(over) == 0 && len(unsealed) == 0 {
		return true, "", skipped
	}
	short := func(l []string) string {
		if len(l) > 3 {
			l = l[:3]
		}
		return strings.Join(l, ", ")
	}
	sort.Strings(over)
	sort.Strings(unsealed)
	var parts []string
	if len(over) > 0 {
		parts = append(parts, fmt.Sprintf("tabloda arşivde olmayan satır var (gün: tablo/arşiv (fark)): %s; %d günde toplam %d satır fazla", short(over), len(over), overTotal))
	}
	switch {
	case len(unsealed) > 0 && len(over) > 0:
		parts = append(parts, fmt.Sprintf("henüz günlük dosyaya birleşmemiş %d gün (gün: tablo satırı / bekleyen blok dosyası): %s", len(unsealed), short(unsealed)))
	case len(unsealed) > 0:
		parts = append(parts, fmt.Sprintf("bu ayın %d günü henüz günlük dosyaya birleşmedi, arşivde günlük dosya yok (gün: tablo satırı / bekleyen blok dosyası): %s", len(unsealed), short(unsealed)))
	}
	return false, strings.Join(parts, "; "), skipped
}

// coldCompareCTE: f = the rows of the locked file (id, event time, arrival time, fingerprint); cg = the fingerprints of all versions of the same ids in ClickHouse
// and the newest arrival time. %[1]s is the fingerprint expression, %[2]s the file, %[3]s the table.
const coldCompareCTE = `WITH f AS (SELECT log_id AS id, sql_timestamp AS ts, toUnixTimestamp64Milli(received_at) AS r, %[1]s AS h FROM %[2]s),
		cg AS (SELECT toString(log_id) AS id, groupUniqArray(%[1]s) AS hs, max(toUnixTimestamp64Milli(received_at)) AS maxr FROM %[3]s
			WHERE sql_timestamp >= (SELECT min(ts) FROM f) AND sql_timestamp <= (SELECT max(ts) FROM f) AND toString(log_id) IN (SELECT id FROM f) GROUP BY id)`

func joinNotes(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "; " + b
}

// markNewerVersions marks, among the "extra" sample rows, those whose log_id is already in the archive (with a different received_at): a newer version of the same event (a rewritten row; restore,
// enrichment). The approval dialog shows this as "a newer version of an archived row". Only for the samples (at most 20 ids); the locked side is the files of the samples' event days.
// The error is silent (the mark is informational only; it does not change the violation or the approval).
func (s *ColdTierService) markNewerVersions(ctx context.Context, st *coldtier.Store, cols []coldCol, samples []ColdDiffSample) {
	if len(samples) == 0 || st == nil {
		return
	}
	ids := make([]string, 0, len(samples))
	for _, sm := range samples {
		if sm.Change == "extra" {
			ids = append(ids, sm.LogID)
		}
	}
	if len(ids) == 0 {
		return
	}
	if len(cols) == 0 {
		var err error
		if cols, err = loadColdColumns(ctx, s); err != nil {
			return
		}
	}
	conn := s.a.GM.Repo.Conn
	rows, err := conn.Query(ctx, `SELECT DISTINCT toString(toYYYYMMDD(sql_timestamp, 'UTC')) FROM `+coldActivityTbl+` WHERE toString(log_id) IN (?)`, ids)
	if err != nil {
		return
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
		return
	}
	sort.Strings(days)
	var patterns []string
	for _, d := range days {
		files, err := s.coldDayFiles(ctx, d, d, nil)
		if err != nil {
			return
		}
		patterns = append(patterns, files...)
	}
	src := coldUnionSource(st, patterns, cols)
	if src == "" {
		return
	}
	crow, err := conn.Query(ctx, `SELECT DISTINCT toString(toUUID(log_id)) FROM `+src+` WHERE toString(toUUID(log_id)) IN (?) SETTINGS `+coldParquetLoose, ids)
	if err != nil {
		return
	}
	have := map[string]bool{}
	for crow.Next() {
		var id string
		if crow.Scan(&id) == nil {
			have[id] = true
		}
	}
	crow.Close()
	for i := range samples {
		if samples[i].Change == "extra" && have[strings.ToLower(samples[i].LogID)] {
			samples[i].NewerVersion = true
		}
	}
}
